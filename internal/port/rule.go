package port

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

// RuleID identifies a rule; like every ID here it is opaque.
type RuleID string

// RuleKind is what a rule does to the calls its scope covers.
type RuleKind string

const (
	// RuleAllow lets a covered call run without a card once Auto Review
	// finds no reason to stop it.
	RuleAllow RuleKind = "allow"
	// RuleAskFirst raises a card for every covered call, whatever Auto Review
	// says. It wins over an Allow rule that covers the same call.
	RuleAskFirst RuleKind = "ask_first"
)

// Validate rejects every other kind.
func (k RuleKind) Validate() error {
	switch k {
	case RuleAllow, RuleAskFirst:
		return nil
	default:
		return &InvalidError{Field: "kind", Reason: "must be allow or ask_first"}
	}
}

// MaxRulesPerKind caps the rules an account keeps of each kind, as Grok Bot
// caps them. The built-in rules do not count. An always_allow decision on an
// account that keeps this many Allow rules replaces its oldest one.
const MaxRulesPerKind = 20

// TargetKind says what a call acts on, for rules to match it.
type TargetKind string

const (
	// TargetDomain: a host name, such as the host of a page the browser
	// opens.
	TargetDomain TargetKind = "domain"
	// TargetRecipient: an email address a message goes to.
	TargetRecipient TargetKind = "recipient"
	// TargetPath: an absolute path on the computer.
	TargetPath TargetKind = "path"
)

// CallTarget is where one frozen call acts, in canonical form, so rules
// compare it as bytes:
//
//   - a domain is lowercase ASCII labels of letters, digits and inner
//     hyphens, joined by dots, without a trailing dot; a name outside ASCII
//     is given in its xn-- form;
//   - a recipient is a lowercase address local@domain, its domain as above;
//   - a path is absolute and clean, as path.Clean leaves it.
//
// A call that acts on nothing a rule can name has the zero CallTarget.
// ApprovalCard.Target is the text a person reads; rules never match it.
type CallTarget struct {
	Kind  TargetKind `json:"kind"`
	Value string     `json:"value"`
}

// Validate accepts the zero target and every canonical one.
func (t CallTarget) Validate() error {
	if t == (CallTarget{}) {
		return nil
	}

	if !canonicalTarget(t.Kind, t.Value) {
		return &InvalidError{Field: "target", Reason: "must be a canonical domain, recipient or path"}
	}

	return nil
}

// TargetPattern is the targets a rule covers. The zero pattern covers every
// target, a call without one included. A domain pattern covers the domain
// and every name under it; a recipient pattern is one address, or @ and a
// domain to cover every address at that domain and the names under it; a
// path pattern covers the path and everything beneath it.
type TargetPattern struct {
	Kind  TargetKind `json:"kind,omitempty"`
	Value string     `json:"value,omitempty"`
}

// Validate accepts the zero pattern and the canonical patterns of each kind.
func (p TargetPattern) Validate() error {
	if p == (TargetPattern{}) {
		return nil
	}

	value := p.Value
	if p.Kind == TargetRecipient {
		if domain, ok := strings.CutPrefix(value, "@"); ok {
			value = "any@" + domain
		}
	}

	if !canonicalTarget(p.Kind, value) {
		return &InvalidError{Field: "target", Reason: "must be a canonical domain, recipient, @domain or path"}
	}

	return nil
}

// Covers reports whether p covers t. A valid pattern and a valid target are
// compared; anything else is covered only by the zero pattern.
func (p TargetPattern) Covers(t CallTarget) bool {
	switch {
	case p == (TargetPattern{}):
		return true
	case p.Kind != t.Kind || t.Validate() != nil || p.Validate() != nil:
		return false
	case p.Kind == TargetDomain:
		return underDomain(t.Value, p.Value)
	case p.Kind == TargetRecipient:
		return coversRecipient(p.Value, t.Value)
	default:
		return p.Value == "/" || t.Value == p.Value || strings.HasPrefix(t.Value, p.Value+"/")
	}
}

// coversRecipient reports whether the recipient pattern covers address.
func coversRecipient(pattern, address string) bool {
	if domain, ok := strings.CutPrefix(pattern, "@"); ok {
		_, at, _ := strings.Cut(address, "@")

		return underDomain(at, domain)
	}

	return address == pattern
}

// underDomain reports whether name is domain or a name under it: a suffix
// that starts at a label, so evilexample.com is not under example.com.
func underDomain(name, domain string) bool {
	return name == domain || strings.HasSuffix(name, "."+domain)
}

const (
	maxDomainBytes = 253
	maxLabelBytes  = 63
	maxLocalBytes  = 64
	maxPathBytes   = 4096
)

func canonicalTarget(kind TargetKind, value string) bool {
	switch kind {
	case TargetDomain:
		return canonicalDomain(value)
	case TargetRecipient:
		local, domain, ok := strings.Cut(value, "@")

		return ok && canonicalLocal(local) && canonicalDomain(domain)
	case TargetPath:
		return canonicalPath(value)
	default:
		return false
	}
}

func canonicalPath(s string) bool {
	return len(s) <= maxPathBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.HasPrefix(s, "/") &&
		path.Clean(s) == s
}

// canonicalDomain also refuses a name whose last label holds no letter, such
// as 127.0.0.1, or is 0x and hex digits, such as 0x7f000001 or 127.0.0.0x1:
// a URL parser that follows WHATWG, as Chromium does, reads either as an IPv4
// address, which rules and origins never name as a domain.
func canonicalDomain(s string) bool {
	last := s[strings.LastIndexByte(s, '.')+1:]
	if s == "" || len(s) > maxDomainBytes || !strings.ContainsFunc(last, func(r rune) bool { return 'a' <= r && r <= 'z' }) ||
		hexNumber(last) {
		return false
	}

	for label := range strings.SplitSeq(s, ".") {
		if !canonicalLabel(label) {
			return false
		}
	}

	return true
}

// hexNumber reports whether label is 0x followed by zero or more hex digits,
// a number in a WHATWG host.
func hexNumber(label string) bool {
	digits, ok := strings.CutPrefix(label, "0x")

	return ok && !strings.ContainsFunc(digits, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) })
}

// canonicalLabel accepts 1 to 63 lowercase letters, digits and hyphens, with
// no hyphen at either end.
func canonicalLabel(label string) bool {
	return label != "" && len(label) <= maxLabelBytes && label[0] != '-' && label[len(label)-1] != '-' &&
		!strings.ContainsFunc(label, func(r rune) bool { return !lowerAlnum(r) && r != '-' })
}

// canonicalLocal accepts the dot-atom of RFC 5322 in lowercase: atoms of
// letters, digits and the symbols atext allows, joined by single dots.
func canonicalLocal(s string) bool {
	if s == "" || len(s) > maxLocalBytes {
		return false
	}

	for atom := range strings.SplitSeq(s, ".") {
		if atom == "" || strings.ContainsFunc(atom, func(r rune) bool { return !lowerAlnum(r) && !strings.ContainsRune("!#$%&'*+/=?^_`{|}~-", r) }) {
			return false
		}
	}

	return true
}

func lowerAlnum(r rune) bool {
	return 'a' <= r && r <= 'z' || '0' <= r && r <= '9'
}

// CallScope is what rules know of one frozen call.
type CallScope struct {
	Tool   ToolName
	Effect EffectClass
	Target CallTarget
}

// RuleScope is the calls a rule covers: those of Tool, with Effect, on a
// target Target covers. An empty Tool or Effect covers every tool or effect.
// A scope must name at least one of the three, so no rule covers every call
// by accident.
type RuleScope struct {
	Tool   ToolName      `json:"tool,omitempty"`
	Effect EffectClass   `json:"effect,omitempty"`
	Target TargetPattern `json:"target,omitzero"`
}

const maxToolNameBytes = 64

// Validate reports every invalid part; Classify shows the first.
func (s RuleScope) Validate() error {
	var errs []error

	if s.Tool != "" && (len(s.Tool) > maxToolNameBytes ||
		strings.ContainsFunc(string(s.Tool), func(r rune) bool { return !isASCIIAlnum(r) && r != '_' && r != '-' })) {
		errs = append(errs, &InvalidError{Field: "tool", Reason: fmt.Sprintf("must be a tool name of at most %d letters, digits, '_' and '-'", maxToolNameBytes)})
	}

	switch s.Effect {
	case "", EffectRead, EffectWrite, EffectExternal, EffectGated:
	default:
		errs = append(errs, &InvalidError{Field: "effect", Reason: "must be read, write, external or gated"})
	}

	errs = append(errs, s.Target.Validate())

	if s.Tool == "" && s.Effect == "" && s.Target == (TargetPattern{}) {
		errs = append(errs, &InvalidError{Field: "scope", Reason: "must name a tool, an effect or a target"})
	}

	return errors.Join(errs...)
}

// Covers reports whether s covers the call c.
func (s RuleScope) Covers(c CallScope) bool {
	return (s.Tool == "" || s.Tool == c.Tool) && (s.Effect == "" || s.Effect == c.Effect) && s.Target.Covers(c.Target)
}

// Rule is one rule that decides which of an account's calls ask first, as
// clients list it.
type Rule struct {
	ID    RuleID    `json:"id"`
	Kind  RuleKind  `json:"kind"`
	Scope RuleScope `json:"scope"`
	// Builtin marks one of dalbang's own rules, which every account has and
	// none can change or delete.
	Builtin bool `json:"builtin,omitempty"`
}

// RuleInput is a rule as a person writes it, to create or replace one.
type RuleInput struct {
	Kind  RuleKind
	Scope RuleScope
}

// Validate reports every invalid field; Classify shows the first.
func (in RuleInput) Validate() error {
	return errors.Join(in.Kind.Validate(), in.Scope.Validate())
}

// RuleMatch is what a list of rules says of one call: the kind of the rule
// that decides it and that rule's ID, or the zero RuleMatch when no rule
// covers the call. An Ask-first match names no rule when the call's target
// is not canonical.
type RuleMatch struct {
	Kind RuleKind
	Rule RuleID
}

// MatchRules returns what rules say of the call c. Ask-first wins: the first
// Ask-first rule in order that covers c decides it, and only when none does,
// the first Allow rule that covers it. A call whose target is not canonical
// asks first, naming no rule: no rule can say what such a target covers, so
// it must not slip past an Ask-first rule that covers its canonical form.
func MatchRules(rules []Rule, c CallScope) RuleMatch {
	if c.Target.Validate() != nil {
		return RuleMatch{Kind: RuleAskFirst}
	}

	var allow RuleMatch

	for _, r := range rules {
		if !r.Scope.Covers(c) {
			continue
		}

		if r.Kind == RuleAskFirst {
			return RuleMatch{Kind: RuleAskFirst, Rule: r.ID}
		}

		if r.Kind == RuleAllow && allow == (RuleMatch{}) {
			allow = RuleMatch{Kind: RuleAllow, Rule: r.ID}
		}
	}

	return allow
}

// ReviewVerdict is what Auto Review says of one call.
type ReviewVerdict string

const (
	// ReviewAllow: Auto Review finds no reason to stop the call.
	ReviewAllow ReviewVerdict = "allow"
	// ReviewAsk: the call needs the person's decision on a card.
	ReviewAsk ReviewVerdict = "ask"
	// ReviewDeny: the call must not run; no card is raised.
	ReviewDeny ReviewVerdict = "deny"
)

// AutoReview is the verdict of the review model on one frozen call, with its
// reason in words for a person. A model writes it after reading the call as
// data, its arguments and the card's words, which may carry outside content,
// so the reason is shown as the model's words and never acted on.
type AutoReview struct {
	Verdict ReviewVerdict `json:"verdict"`
	Reason  string        `json:"reason"`
}

const maxReviewReasonRunes = 500

// Validate rejects an unknown verdict and a blank or overlong reason, so a
// malformed answer of the review model never reaches a card.
func (r AutoReview) Validate() error {
	var verdict error

	switch r.Verdict {
	case ReviewAllow, ReviewAsk, ReviewDeny:
	default:
		verdict = &InvalidError{Field: "verdict", Reason: "must be allow, ask or deny"}
	}

	reason := checkText("reason", r.Reason, maxReviewReasonRunes)
	if strings.TrimSpace(r.Reason) == "" {
		reason = &InvalidError{Field: "reason", Reason: "must not be blank"}
	}

	return errors.Join(verdict, reason)
}

// BackgroundCardLifetime is how long a card raised by background work, such
// as a routine or an incoming message, waits before it lapses and denies its
// call. A card raised by a chat request waits MaxChatCardAge.
const BackgroundCardLifetime = 30 * time.Minute

// MaxChatCardAge is how long a card or a Secure Form raised by a chat request
// waits for its person before it lapses, as a background one does: the
// shortest retention period. A task waiting on one has not ended, and the
// retention sweeps skip what a task under way may still use, so a wait
// without an end would hold them off for good.
const MaxChatCardAge = MinRetentionDays * 24 * time.Hour

// Delivery is what a tool that writes a message in the person's name does
// with it. The zero Delivery is DeliverDraft, so an outgoing message is a
// draft by default: it is sent only by a call that says DeliverSend, and
// such a call is EffectGated.
type Delivery uint8

const (
	// DeliverDraft keeps the message as a draft for the person to send.
	DeliverDraft Delivery = iota
	// DeliverSend sends the message.
	DeliverSend
)

// MarshalText encodes d as draft or send.
func (d Delivery) MarshalText() ([]byte, error) {
	switch d {
	case DeliverDraft:
		return []byte("draft"), nil
	case DeliverSend:
		return []byte("send"), nil
	default:
		return nil, fmt.Errorf("delivery %d is neither draft nor send", d)
	}
}

// UnmarshalText decodes draft and send, and nothing else.
func (d *Delivery) UnmarshalText(text []byte) error {
	switch string(text) {
	case "draft":
		*d = DeliverDraft
	case "send":
		*d = DeliverSend
	default:
		return &InvalidError{Field: "delivery", Reason: "must be draft or send"}
	}

	return nil
}

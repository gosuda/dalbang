package port_test

import (
	"encoding/json"
	"errors"
	"math/big"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// labels is a small pool, so generated names collide often and include the
// traps a suffix match falls into: "b" is a suffix of "ab", so b.ab must not
// count as under ab, nor ab under b.
var labels = []string{"a", "b", "ab", "x-y", "xn--3e0b"}

func randomName(r *rand.Rand) string {
	parts := make([]string, 1+r.IntN(3))
	for i := range parts {
		parts[i] = labels[r.IntN(len(labels))]
	}

	return strings.Join(parts, ".")
}

func randomPath(r *rand.Rand) string {
	if r.IntN(8) == 0 {
		return "/"
	}

	parts := make([]string, 1+r.IntN(3))
	for i := range parts {
		parts[i] = []string{"a", "ab", "b", "a.b"}[r.IntN(4)]
	}

	return "/" + strings.Join(parts, "/")
}

// suffixOf reports whether the labels of a end with those of b: the oracle
// for "a is b or under b", which compares whole labels and so needs no
// thought about where a dot falls.
func suffixOf(a, b []string) bool {
	return len(a) >= len(b) && slices.Equal(a[len(a)-len(b):], b)
}

// coversOracle says what TargetPattern.Covers must, from components rather
// than strings.
func coversOracle(p port.TargetPattern, t port.CallTarget) bool {
	switch {
	case p == (port.TargetPattern{}):
		return true
	case p.Kind != t.Kind:
		return false
	case p.Kind == port.TargetDomain:
		return suffixOf(strings.Split(t.Value, "."), strings.Split(p.Value, "."))
	case p.Kind == port.TargetPath:
		under := strings.Split(strings.TrimPrefix(t.Value, "/"), "/")
		top := strings.Split(strings.TrimPrefix(p.Value, "/"), "/")

		return p.Value == "/" || len(under) >= len(top) && slices.Equal(under[:len(top)], top)
	default:
		local, domain, _ := strings.Cut(t.Value, "@")
		pLocal, pDomain, _ := strings.Cut(p.Value, "@")

		if pLocal == "" {
			return suffixOf(strings.Split(domain, "."), strings.Split(pDomain, "."))
		}

		return local == pLocal && domain == pDomain
	}
}

func randomTarget(r *rand.Rand) (port.TargetPattern, port.CallTarget) {
	switch r.IntN(4) {
	case 0:
		return port.TargetPattern{Kind: port.TargetDomain, Value: randomName(r)}, port.CallTarget{Kind: port.TargetDomain, Value: randomName(r)}
	case 1:
		return port.TargetPattern{Kind: port.TargetPath, Value: randomPath(r)}, port.CallTarget{Kind: port.TargetPath, Value: randomPath(r)}
	case 2:
		local := []string{"", "ada", "bo"}[r.IntN(3)]
		pattern := port.TargetPattern{Kind: port.TargetRecipient, Value: local + "@" + randomName(r)}

		return pattern, port.CallTarget{Kind: port.TargetRecipient, Value: []string{"ada", "bo"}[r.IntN(2)] + "@" + randomName(r)}
	default:
		return port.TargetPattern{}, port.CallTarget{Kind: port.TargetDomain, Value: randomName(r)}
	}
}

// TestTargetPattern_Covers_matchesOracle: on many random canonical patterns
// and targets, Covers agrees with a match over whole labels and path
// components, so no pattern covers a name that merely ends with its text.
func TestTargetPattern_Covers_matchesOracle(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))

	for range 20000 {
		p, target := randomTarget(r)
		if err := errors.Join(p.Validate(), target.Validate()); err != nil {
			t.Fatalf("generated %+v and %+v, which fail: %v", p, target, err)
		}

		if got, want := p.Covers(target), coversOracle(p, target); got != want {
			t.Fatalf("%+v covers %+v = %v, want %v", p, target, got, want)
		}
	}
}

// TestTargetPattern_Covers_traps: the cases a string match gets wrong.
func TestTargetPattern_Covers_traps(t *testing.T) {
	domain := func(v string) port.TargetPattern { return port.TargetPattern{Kind: port.TargetDomain, Value: v} }
	path := func(v string) port.TargetPattern { return port.TargetPattern{Kind: port.TargetPath, Value: v} }

	for _, c := range []struct {
		pattern port.TargetPattern
		target  port.CallTarget
		want    bool
	}{
		{domain("example.com"), port.CallTarget{Kind: port.TargetDomain, Value: "evilexample.com"}, false},
		{domain("example.com"), port.CallTarget{Kind: port.TargetDomain, Value: "a.example.com"}, true},
		{domain("example.com"), port.CallTarget{Kind: port.TargetDomain, Value: "example.com.evil.net"}, false},
		{path("/home/ubuntu/.ssh"), port.CallTarget{Kind: port.TargetPath, Value: "/home/ubuntu/.sshd"}, false},
		{path("/home/ubuntu/.ssh"), port.CallTarget{Kind: port.TargetPath, Value: "/home/ubuntu/.ssh/id_ed25519"}, true},
		{path("/workspace"), port.CallTarget{Kind: port.TargetPath, Value: "/workspace/../etc/passwd"}, false},
		{path("/workspace"), port.CallTarget{Kind: port.TargetDomain, Value: "workspace"}, false},
		{port.TargetPattern{Kind: port.TargetRecipient, Value: "@example.com"}, port.CallTarget{Kind: port.TargetRecipient, Value: "bo@evilexample.com"}, false},
		{port.TargetPattern{Kind: port.TargetRecipient, Value: "bo@example.com"}, port.CallTarget{Kind: port.TargetRecipient, Value: "Bo@example.com"}, false},
		{port.TargetPattern{}, port.CallTarget{}, true},
	} {
		if got := c.pattern.Covers(c.target); got != c.want {
			t.Errorf("%+v covers %+v = %v, want %v", c.pattern, c.target, got, c.want)
		}
	}
}

// TestCallTarget_Validate_canonicalOnly: a target in any form but the
// canonical one is refused, since rules compare targets as bytes.
func TestCallTarget_Validate_canonicalOnly(t *testing.T) {
	for _, bad := range []port.CallTarget{
		{Kind: port.TargetDomain, Value: "Example.com"},
		{Kind: port.TargetDomain, Value: "example.com."},
		{Kind: port.TargetDomain, Value: "-a.example.com"},
		{Kind: port.TargetDomain, Value: "a..example.com"},
		{Kind: port.TargetDomain, Value: "bücher.de"},
		{Kind: port.TargetDomain, Value: strings.Repeat("a", 64) + ".com"},
		{Kind: port.TargetPath, Value: "workspace/a"},
		{Kind: port.TargetPath, Value: "/workspace/../etc"},
		{Kind: port.TargetPath, Value: "/workspace/"},
		{Kind: port.TargetPath, Value: "/workspace/a\x00b"},
		{Kind: port.TargetRecipient, Value: "Ada@example.com"},
		{Kind: port.TargetRecipient, Value: "ada..b@example.com"},
		{Kind: port.TargetRecipient, Value: "@example.com"},
		{Kind: "url", Value: "https://example.com"},
		{Value: "/workspace"},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v passed Validate", bad)
		}
	}
}

// whatwgNumber is the oracle for a host label a WHATWG URL parser reads as a
// number, which makes the host an IPv4 address: the IPv4 number parser of the
// URL Standard, with 0x for hex and a leading 0 for octal, built on math/big
// so it shares nothing with the code under test.
func whatwgNumber(label string) bool {
	radix := 10

	switch {
	case strings.HasPrefix(label, "0x") || strings.HasPrefix(label, "0X"):
		label, radix = label[2:], 16
	case len(label) > 1 && label[0] == '0':
		label, radix = label[1:], 8
	}

	if label == "" {
		return true
	}

	_, ok := new(big.Int).SetString(label, radix)

	return ok && !strings.ContainsAny(label, "+-_")
}

// TestCallTarget_Validate_refusesNumericHosts: a domain whose last label a
// browser reads as a number is an IPv4 address, such as 0x7f000001 for
// 127.0.0.1, so it is never a canonical domain and a call on it asks first.
func TestCallTarget_Validate_refusesNumericHosts(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	const alphabet = "0123456789abcdefgxyz-"

	for range 20000 {
		last := make([]byte, 1+r.IntN(6))
		for i := range last {
			last[i] = alphabet[r.IntN(len(alphabet))]
		}

		target := port.CallTarget{Kind: port.TargetDomain, Value: "example." + string(last)}
		if whatwgNumber(string(last)) && target.Validate() == nil {
			t.Fatalf("%q passed Validate, but a browser reads it as an IPv4 address", target.Value)
		}
	}

	for _, host := range []string{"0x7f000001", "127.0.0.0x1", "0xa9.0xfe.0xa9.0xfe", "a.0x"} {
		target := port.CallTarget{Kind: port.TargetDomain, Value: host}
		if target.Validate() == nil {
			t.Errorf("%q passed Validate", host)
		}

		got := port.MatchRules([]port.Rule{{ID: "allow", Kind: port.RuleAllow, Scope: port.RuleScope{Tool: "browser"}}}, port.CallScope{Tool: "browser", Target: target})
		if got != (port.RuleMatch{Kind: port.RuleAskFirst}) {
			t.Errorf("browser on %q matched %+v, want an ask", host, got)
		}
	}
}

// TestRuleScope_Validate: a scope must name something, and each part must be
// well formed.
func TestRuleScope_Validate(t *testing.T) {
	for _, c := range []struct {
		scope port.RuleScope
		valid bool
	}{
		{port.RuleScope{}, false},
		{port.RuleScope{Tool: "write_file"}, true},
		{port.RuleScope{Tool: "Write File"}, false},
		{port.RuleScope{Effect: port.EffectGated}, true},
		{port.RuleScope{Effect: "dangerous"}, false},
		{port.RuleScope{Target: port.TargetPattern{Kind: port.TargetRecipient, Value: "@example.com"}}, true},
		{port.RuleScope{Target: port.TargetPattern{Kind: port.TargetRecipient, Value: "@"}}, false},
	} {
		if err := c.scope.Validate(); (err == nil) != c.valid {
			t.Errorf("%+v: Validate = %v, want valid %v", c.scope, err, c.valid)
		}
	}
}

// TestMatchRules_askFirstWins: on random rule lists, an Ask-first rule that
// covers the call always decides it, and adding Allow rules never changes a
// match that an Ask-first rule made.
func TestMatchRules_askFirstWins(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	tools := []port.ToolName{"", "browser", "fetch"}

	for range 5000 {
		call := port.CallScope{Tool: tools[1+r.IntN(2)], Effect: port.EffectWrite, Target: port.CallTarget{Kind: port.TargetDomain, Value: randomName(r)}}

		var rules []port.Rule
		for i := range r.IntN(6) {
			kind := []port.RuleKind{port.RuleAllow, port.RuleAskFirst}[r.IntN(2)]
			scope := port.RuleScope{Tool: tools[r.IntN(3)], Target: port.TargetPattern{Kind: port.TargetDomain, Value: randomName(r)}}
			rules = append(rules, port.Rule{ID: port.RuleID(rune('a' + i)), Kind: kind, Scope: scope})
		}

		got := port.MatchRules(rules, call)

		firstOf := func(kind port.RuleKind) (port.RuleID, bool) {
			i := slices.IndexFunc(rules, func(rule port.Rule) bool { return rule.Kind == kind && rule.Scope.Covers(call) })
			if i < 0 {
				return "", false
			}

			return rules[i].ID, true
		}

		want := port.RuleMatch{}
		if id, ok := firstOf(port.RuleAllow); ok {
			want = port.RuleMatch{Kind: port.RuleAllow, Rule: id}
		}
		if id, ok := firstOf(port.RuleAskFirst); ok {
			want = port.RuleMatch{Kind: port.RuleAskFirst, Rule: id}
		}

		if got != want {
			t.Fatalf("MatchRules(%+v, %+v) = %+v, want %+v", rules, call, got, want)
		}

		allowAll := port.Rule{ID: "allow-all", Kind: port.RuleAllow, Scope: port.RuleScope{Effect: port.EffectWrite}}
		if want.Kind == port.RuleAskFirst && port.MatchRules(append([]port.Rule{allowAll}, rules...), call) != want {
			t.Fatalf("an Allow rule put first changed the Ask-first match of %+v", call)
		}
	}
}

// TestAutoReview_Validate: a malformed verdict of the review model never
// passes.
func TestAutoReview_Validate(t *testing.T) {
	for _, c := range []struct {
		review port.AutoReview
		valid  bool
	}{
		{port.AutoReview{Verdict: port.ReviewDeny, Reason: "It pays an unknown merchant."}, true},
		{port.AutoReview{Verdict: "maybe", Reason: "Unsure."}, false},
		{port.AutoReview{Verdict: port.ReviewAllow, Reason: " "}, false},
		{port.AutoReview{Verdict: port.ReviewAsk, Reason: strings.Repeat("a", 501)}, false},
		{port.AutoReview{Verdict: port.ReviewAsk, Reason: "a\x1b[31m"}, false},
	} {
		if err := c.review.Validate(); (err == nil) != c.valid {
			t.Errorf("%+v: Validate = %v, want valid %v", c.review, err, c.valid)
		}
	}
}

// TestDelivery_draftByDefault: a tool argument that leaves delivery out is
// a draft, and only "send" sends.
func TestDelivery_draftByDefault(t *testing.T) {
	var args struct {
		Delivery port.Delivery `json:"delivery"`
	}

	if err := json.Unmarshal([]byte(`{}`), &args); err != nil || args.Delivery != port.DeliverDraft {
		t.Errorf("no delivery decodes to %v (%v), want a draft", args.Delivery, err)
	}

	if err := json.Unmarshal([]byte(`{"delivery":"send"}`), &args); err != nil || args.Delivery != port.DeliverSend {
		t.Errorf("delivery send decodes to %v (%v)", args.Delivery, err)
	}

	if err := json.Unmarshal([]byte(`{"delivery":"Send"}`), &args); err == nil {
		t.Error("delivery Send decoded")
	}
}

// TestApprovalDecision_Validate: always_allow carries a valid scope, and
// nothing else carries one.
func TestApprovalDecision_Validate(t *testing.T) {
	scope := &port.RuleScope{Tool: "browser"}

	for _, c := range []struct {
		d     port.ApprovalDecision
		field string
	}{
		{port.ApprovalDecision{Verdict: port.VerdictAllowOnce}, ""},
		{port.ApprovalDecision{Verdict: port.VerdictAlwaysAllow, Scope: scope}, ""},
		{port.ApprovalDecision{Verdict: port.VerdictDeny}, ""},
		{port.ApprovalDecision{Verdict: port.VerdictAlwaysAllow}, "scope"},
		{port.ApprovalDecision{Verdict: port.VerdictAlwaysAllow, Scope: &port.RuleScope{}}, "scope"},
		{port.ApprovalDecision{Verdict: port.VerdictDeny, Scope: scope}, "scope"},
		{port.ApprovalDecision{Verdict: "allow"}, "verdict"},
	} {
		var invalid *port.InvalidError

		err := c.d.Validate()
		if c.field == "" && err != nil || c.field != "" && (!errors.As(err, &invalid) || invalid.Field != c.field) {
			t.Errorf("%+v: Validate = %v, want a failure on %q", c.d, err, c.field)
		}
	}
}

// spoil returns a non-canonical spelling of the canonical target t that
// names the same place, as a model might write it.
func spoil(r *rand.Rand, t port.CallTarget) port.CallTarget {
	if t.Kind == port.TargetPath {
		return port.CallTarget{Kind: t.Kind, Value: []string{"/./", "/a/../", "//"}[r.IntN(3)] + strings.TrimPrefix(t.Value, "/")}
	}

	return port.CallTarget{Kind: t.Kind, Value: []string{strings.ToUpper(t.Value), t.Value + "."}[r.IntN(2)]}
}

// TestMatchRules_nonCanonicalAsks: whatever rules say of a canonical target,
// a non-canonical spelling of it asks first and names no rule, so it never
// slips past an Ask-first rule, nor runs on an Allow rule that could not
// tell what it covers.
func TestMatchRules_nonCanonicalAsks(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))

	for range 5000 {
		pattern, target := randomTarget(r)
		if target.Kind == port.TargetRecipient {
			continue
		}

		rules := []port.Rule{
			{ID: "ask", Kind: port.RuleAskFirst, Scope: port.RuleScope{Tool: "fetch", Target: pattern}},
			{ID: "allow", Kind: port.RuleAllow, Scope: port.RuleScope{Tool: "fetch"}},
		}
		raw := spoil(r, target)

		got := port.MatchRules(rules, port.CallScope{Tool: "fetch", Target: raw})
		if raw.Validate() == nil || got != (port.RuleMatch{Kind: port.RuleAskFirst}) {
			t.Fatalf("%+v (valid %v) under %+v matched %+v, want an ask naming no rule", raw, raw.Validate() == nil, pattern, got)
		}
	}
}

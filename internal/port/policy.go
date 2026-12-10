package port

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// TeamPolicy is what a team's owner sets over its members' computers and
// data. A computer runs under the policy its owner's team had when it
// started; an account in no team runs under DefaultTeamPolicy.
type TeamPolicy struct {
	Network NetworkPolicy `json:"network"`
	// RootCommands lets a bot run a shell command as root on its owner's
	// computer. Each such command asks a person first, whatever the rules
	// and Auto Review say, since guest root reads the screen password and can
	// trace the browser user. Off by default.
	RootCommands bool            `json:"root_commands"`
	Retention    RetentionPolicy `json:"retention"`
	// ActionRecording exports a metadata record of every tool call of the
	// team's bots, how it ended and the decision that allowed or refused it,
	// over OpenTelemetry. Off by default.
	ActionRecording bool `json:"action_recording"`
}

// DefaultTeamPolicy is the policy of a new team and of an account in no
// team: every public destination, no root commands, nothing swept and
// nothing recorded.
var DefaultTeamPolicy = TeamPolicy{Network: NetworkPolicy{Mode: NetworkAllowAll, Rules: []NetworkRule{}}}

// Validate reports every invalid field; Classify shows the first.
func (p TeamPolicy) Validate() error {
	return errors.Join(p.Network.Validate(), p.Retention.Validate())
}

// NetworkMode is which destinations a team's computers reach. In every mode
// a computer reaches no address PublicAddr refuses, but those of the
// operator's LANAllowlist, and sends no UDP past the sandbox's own resolver.
type NetworkMode string

const (
	// NetworkAllowAll reaches every public destination.
	NetworkAllowAll NetworkMode = "allow_all"
	// NetworkDenyListed reaches every public destination but those the
	// rules match.
	NetworkDenyListed NetworkMode = "deny_listed"
	// NetworkDefaultsAndAllowlist reaches DefaultDestinations and those the
	// rules match.
	NetworkDefaultsAndAllowlist NetworkMode = "defaults_and_allowlist"
	// NetworkAllowlistOnly reaches only the destinations the rules match.
	// A computer needs no outside destination to run: the server pulls its
	// image and the sandbox answers its DNS queries.
	NetworkAllowlistOnly NetworkMode = "allowlist_only"
)

// NetworkRule matches destinations: a CIDR prefix such as 203.0.113.0/24
// matches by address; a host name such as example.com matches that name
// alone, and *.example.com every name below example.com but not
// example.com itself. Names compare ignoring ASCII letter case and a
// trailing dot.
type NetworkRule string

// MaxNetworkRules bounds a policy's rules, which the egress path checks on
// every new connection.
const MaxNetworkRules = 200

const (
	maxHostNameBytes  = 253
	maxHostLabelBytes = 63
)

// Validate accepts a prefix in its canonical form or a host name of
// letters, digits and hyphens in two or more dot-separated labels,
// optionally under a leading "*.".
func (r NetworkRule) Validate() error {
	if p, err := netip.ParsePrefix(string(r)); err == nil {
		if p.Masked() != p {
			return &InvalidError{Field: "network.rules", Reason: fmt.Sprintf("%s must be written as %s", r, p.Masked())}
		}

		return nil
	}

	if !validHostName(strings.TrimPrefix(string(r), "*.")) {
		return &InvalidError{Field: "network.rules", Reason: "must be a CIDR prefix such as 203.0.113.0/24, or a host name such as example.com or *.example.com"}
	}

	return nil
}

func validHostName(name string) bool {
	if len(name) > maxHostNameBytes || !strings.Contains(name, ".") {
		return false
	}

	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > maxHostLabelBytes || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.ContainsFunc(label, func(r rune) bool { return !isASCIIAlnum(r) && r != '-' }) {
			return false
		}
	}

	return true
}

// NetworkPolicy is a mode and the rules it reads.
type NetworkPolicy struct {
	Mode  NetworkMode   `json:"mode"`
	Rules []NetworkRule `json:"rules"`
}

// Validate reports an unknown mode, rules under allow_all, which reads
// none, an empty list under allowlist_only, which would reach nothing, and
// every invalid or repeated rule.
func (p NetworkPolicy) Validate() error {
	var errs []error

	switch p.Mode {
	case NetworkAllowAll:
		if len(p.Rules) > 0 {
			errs = append(errs, &InvalidError{Field: "network.rules", Reason: "must be empty under allow_all"})
		}
	case NetworkAllowlistOnly:
		if len(p.Rules) == 0 {
			errs = append(errs, &InvalidError{Field: "network.rules", Reason: "must name at least one destination under allowlist_only"})
		}
	case NetworkDenyListed, NetworkDefaultsAndAllowlist:
	default:
		errs = append(errs, &InvalidError{Field: "network.mode", Reason: "must be allow_all, deny_listed, defaults_and_allowlist or allowlist_only"})
	}

	if len(p.Rules) > MaxNetworkRules {
		errs = append(errs, &InvalidError{Field: "network.rules", Reason: fmt.Sprintf("must hold at most %d rules", MaxNetworkRules)})
	}

	seen := map[NetworkRule]bool{}
	for _, r := range p.Rules {
		if seen[r] {
			errs = append(errs, &InvalidError{Field: "network.rules", Reason: "must name each rule once"})
		}

		seen[r] = true
		errs = append(errs, r.Validate())
	}

	return errors.Join(errs...)
}

// DefaultDestinations are the package registries and code hosts that
// defaults_and_allowlist reaches besides the team's rules, so a bot can
// install software and fetch code under a short list. Launchpad's PPA host
// is among them because the desktop image installs Chromium from a PPA,
// whose index apt-get update reads.
var DefaultDestinations = []NetworkRule{
	"archive.ubuntu.com", "security.ubuntu.com", "ports.ubuntu.com", "ppa.launchpadcontent.net",
	"pypi.org", "files.pythonhosted.org",
	"registry.npmjs.org",
	"proxy.golang.org", "sum.golang.org",
	"crates.io", "index.crates.io", "static.crates.io",
	"github.com", "*.github.com", "*.githubusercontent.com",
}

// Destination is a new guest connection as the egress path sees it. Host is
// the name the connection asked for, from TLS SNI or the HTTP Host header,
// and is set only when the server's own lookup of that name includes Addr,
// so a guest cannot borrow an allowed name for another address; it is
// empty otherwise.
type Destination struct {
	Host string
	Addr netip.Addr
	Port uint16
}

// Admits decides whether a guest connection to d may open under p, with lan
// the operator's list. It is the one decision of the egress path: adapters
// only build d. An address that lan does not reach is refused, and one it
// reaches only by listing it is decided by p's mode as a public one is, so
// allowlist_only still wants a rule of the team's that matches it.
func (p NetworkPolicy) Admits(d Destination, lan LANAllowlist) bool {
	if !lan.Reaches(d.Addr) {
		return false
	}

	switch p.Mode {
	case NetworkAllowAll:
		return true
	case NetworkDenyListed:
		return !matchesAny(p.Rules, d)
	case NetworkDefaultsAndAllowlist:
		return matchesAny(DefaultDestinations, d) || matchesAny(p.Rules, d)
	case NetworkAllowlistOnly:
		return matchesAny(p.Rules, d)
	default:
		return false
	}
}

// ReadsNames reports whether a host rule takes part in p's decisions, so
// the egress path must read the name a connection asks for. With none,
// Admits decides on the address alone, and reading would only delay the
// connection.
func (p NetworkPolicy) ReadsNames() bool {
	return slices.ContainsFunc(p.consulted(), NetworkRule.namesHost)
}

// Names reports whether a host rule of p's decisions matches name. Only
// then can Destination.Host change what Admits decides, so only then must
// the egress path check that name resolves to the connection's address.
func (p NetworkPolicy) Names(name string) bool {
	return matchesAny(p.consulted(), Destination{Host: name})
}

// MayResolve reports whether a guest's DNS query for name may be answered:
// whether p could admit a connection by that name. allow_all admits every
// name and deny_listed every name no host rule matches. The allow modes admit
// a name a host rule matches, and every name once a prefix rule could admit
// the address some name leads to. A refused query reaches no resolver, so
// its labels carry nothing out.
func (p NetworkPolicy) MayResolve(name string) bool {
	switch p.Mode {
	case NetworkAllowAll:
		return true
	case NetworkDenyListed:
		return !matchesAny(p.Rules, Destination{Host: name})
	case NetworkDefaultsAndAllowlist, NetworkAllowlistOnly:
		rules := p.consulted()

		return matchesAny(rules, Destination{Host: name}) || slices.ContainsFunc(rules, func(r NetworkRule) bool { return !r.namesHost() })
	default:
		return false
	}
}

// consulted returns the rules Admits reads under p's mode.
func (p NetworkPolicy) consulted() []NetworkRule {
	switch p.Mode {
	case NetworkDenyListed, NetworkAllowlistOnly:
		return p.Rules
	case NetworkDefaultsAndAllowlist:
		return slices.Concat(DefaultDestinations, p.Rules)
	default:
		return nil
	}
}

// namesHost reports whether r matches by name rather than by prefix.
func (r NetworkRule) namesHost() bool {
	_, err := netip.ParsePrefix(string(r))

	return err != nil
}

func matchesAny(rules []NetworkRule, d Destination) bool {
	return slices.ContainsFunc(rules, func(r NetworkRule) bool { return r.matches(d) })
}

func (r NetworkRule) matches(d Destination) bool {
	if prefix, err := netip.ParsePrefix(string(r)); err == nil {
		return prefix.Contains(d.Addr.Unmap())
	}

	host := strings.ToLower(strings.TrimSuffix(d.Host, "."))
	if host == "" {
		return false
	}

	rule := strings.ToLower(string(r))
	if suffix, ok := strings.CutPrefix(rule, "*."); ok {
		return strings.HasSuffix(host, "."+suffix)
	}

	return host == rule
}

// nonPublic are the ranges netip does not call private but that reach no
// public host: shared address space (carrier-grade NAT, tailnets, cloud
// metadata), benchmarking, which fake-IP proxies hand out, and the NAT64
// and 6to4 ranges that carry an IPv4 address, a private one included.
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
}

// PublicAddr reports whether a reaches a public internet host: a valid
// global unicast address outside the private ranges and nonPublic.
func PublicAddr(a netip.Addr) bool {
	a = a.Unmap()

	return a.IsValid() && a.IsGlobalUnicast() && !a.IsPrivate() &&
		!slices.ContainsFunc(nonPublic, func(p netip.Prefix) bool { return p.Contains(a) })
}

// RetentionPolicy says how long a team keeps what its bots hold; zero keeps
// it for good. Each period is MinRetentionDays to MaxRetentionDays.
type RetentionPolicy struct {
	// MessagesDays sweeps, every day, the transcript messages of the team's
	// members' bots, the messages their channels received that a task took
	// up, the attentions that ended, the images only the dropped messages
	// named, and the events of the bots' streams, older than the period.
	MessagesDays int `json:"messages_days"`
	// ComputersDays destroys a member's computer and its files once no task
	// of any of the member's bots has started, and the computer has not
	// changed state, for the period, and never while a task of the member's
	// is open. A member who never ran a task keeps a computer they use.
	ComputersDays int `json:"computers_days"`
}

const (
	MinRetentionDays = 30
	MaxRetentionDays = 365
)

// Validate accepts zero or a period of 30 to 365 days for each kind.
func (r RetentionPolicy) Validate() error {
	return errors.Join(checkRetention("retention.messages_days", r.MessagesDays),
		checkRetention("retention.computers_days", r.ComputersDays))
}

func checkRetention(field string, days int) error {
	if days != 0 && (days < MinRetentionDays || days > MaxRetentionDays) {
		return &InvalidError{Field: field, Reason: fmt.Sprintf("must be 0 or %d to %d days", MinRetentionDays, MaxRetentionDays)}
	}

	return nil
}

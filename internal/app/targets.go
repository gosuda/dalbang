package app

import (
	"net/url"
	"path"

	"golang.org/x/net/idna"

	"gosuda.org/dalbang/internal/port"
)

// callTarget returns what a call acts on as rules compare it, from raw, the
// call's path or URL: a path cleaned, or the host of an http or https URL in
// lowercase ASCII. Raw text that has no canonical form, such as empty text, a
// relative path, an address by IP or a URL of another scheme, stays as given
// and fails port.CallTarget.Validate, so port.MatchRules makes the call ask
// first.
// A path comes here only as the guest resolved it, with no symbolic link
// left on its way, so a link cannot lead a call past the rule that guards
// where it lands.
func callTarget(kind port.TargetKind, raw string) port.CallTarget {
	switch {
	case kind == port.TargetPath && path.IsAbs(raw):
		raw = path.Clean(raw)
	case kind == port.TargetDomain:
		raw = urlDomain(raw)
	}

	return port.CallTarget{Kind: kind, Value: raw}
}

// urlDomain returns the host of the http or https URL raw in the form IDNA
// lookups use: lowercase, with a name outside ASCII in its xn-- form. Any
// other raw text it returns as given, so two pages without a domain, such as
// file:///a and about:blank, stay apart.
func urlDomain(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return raw
	}

	host, err := idna.Lookup.ToASCII(u.Hostname())
	if err != nil {
		return u.Hostname()
	}

	return host
}

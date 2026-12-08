package app

import (
	"net/url"
	"path"

	"golang.org/x/net/idna"

	"gosuda.org/dalbang/internal/port"
)

// callTarget returns what a call acts on as rules compare it, from raw, the
// call's path or URL: a path cleaned, or the host of a URL in lowercase
// ASCII. Empty raw text names no target. Raw text that has no canonical form,
// such as a relative path or an address by IP, stays as given and fails
// port.CallTarget.Validate, so port.MatchRules makes the call ask first.
//
// shortcut: a path is compared as text, so a symbolic link under an allowed
// directory can lead into one an Ask-first rule guards; Auto Review still
// judges such a call.
func callTarget(kind port.TargetKind, raw string) port.CallTarget {
	switch {
	case raw == "":
		return port.CallTarget{}
	case kind == port.TargetPath && path.IsAbs(raw):
		raw = path.Clean(raw)
	case kind == port.TargetDomain:
		raw = urlDomain(raw)
	}

	return port.CallTarget{Kind: kind, Value: raw}
}

// urlDomain returns the host of the URL raw in the form IDNA lookups use:
// lowercase, with a name outside ASCII in its xn-- form.
func urlDomain(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}

	host, err := idna.Lookup.ToASCII(u.Hostname())
	if err != nil {
		return u.Hostname()
	}

	return host
}

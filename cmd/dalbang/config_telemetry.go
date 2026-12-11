package main

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// telemetry turns on the export of the audit log and Action Recording to
// the operator's OpenTelemetry collector. The headers, which often carry
// the collector's credential, come only from the environment variable
// headers_env names, in the form of OTEL_EXPORTER_OTLP_HEADERS:
// key=value pairs separated by commas, each part percent-encoded.
type telemetry struct {
	// Endpoint is the collector's OTLP/HTTP logs URL, such as
	// https://collector.example.com:4318/v1/logs; empty, nothing is
	// exported.
	Endpoint   string `toml:"endpoint"`
	HeadersEnv string `toml:"headers_env"`
	// headers is what resolve read from HeadersEnv.
	headers map[string]string
}

// settings lists the telemetry keys that an environment variable may set.
func (t *telemetry) settings() []setting {
	return []setting{
		textSetting("telemetry.endpoint", &t.Endpoint),
		textSetting("telemetry.headers_env", &t.HeadersEnv),
	}
}

// resolve checks the endpoint and reads the headers. Its errors never
// quote the headers' value.
func (t *telemetry) resolve(lookupEnv func(string) (string, bool)) error {
	switch {
	case t.Endpoint == "" && t.HeadersEnv != "":
		return fmt.Errorf("telemetry.headers_env (%s) is set but telemetry.endpoint (%s) is not; set the collector's endpoint",
			envName("telemetry.headers_env"), envName("telemetry.endpoint"))
	case t.Endpoint == "":
		return nil
	case !collectorURL(t.Endpoint):
		return fmt.Errorf("telemetry.endpoint (%s) must be the collector's https logs URL, such as https://collector.example.com:4318/v1/logs, "+
			"or an http URL of a loopback host", envName("telemetry.endpoint"))
	case t.HeadersEnv == "":
		return nil
	}

	value, ok := lookupEnv(t.HeadersEnv)
	if !ok || value == "" {
		return fmt.Errorf("telemetry.headers_env names %s, which is not set; set it to the collector's headers as key=value pairs", t.HeadersEnv)
	}

	var err error
	if t.headers, err = parseHeaders(value); err != nil {
		return fmt.Errorf("telemetry.headers_env names %s, whose value %w", t.HeadersEnv, err)
	}

	return nil
}

// collectorURL reports whether endpoint is an https URL, or plain http to a
// loopback host, since the headers can carry a credential.
func collectorURL(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}

	return u.Scheme == "https" || u.Scheme == "http" && loopbackHost(u.Hostname())
}

// parseHeaders reads key=value pairs separated by commas, each key and
// value percent-encoded, as OTEL_EXPORTER_OTLP_HEADERS has them. Its errors
// never quote the value.
func parseHeaders(value string) (map[string]string, error) {
	headers := map[string]string{}
	errMalformed := errors.New("must be key=value pairs separated by commas, each part percent-encoded")

	for pair := range strings.SplitSeq(value, ",") {
		rawKey, rawValue, ok := strings.Cut(pair, "=")
		key, keyErr := url.PathUnescape(strings.TrimSpace(rawKey))
		val, valErr := url.PathUnescape(strings.TrimSpace(rawValue))

		if !ok || key == "" || keyErr != nil || valErr != nil || !httpguts.ValidHeaderFieldName(key) || !httpguts.ValidHeaderFieldValue(val) {
			return nil, errMalformed
		}

		headers[key] = val
	}

	return headers, nil
}

// loopbackHost reports whether host is localhost or a loopback address.
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}

	a, err := netip.ParseAddr(host)

	return err == nil && a.IsLoopback()
}

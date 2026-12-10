// Package otel sends telemetry records to an OpenTelemetry collector as
// OTLP/HTTP logs, in the binary protobuf encoding the OTLP specification
// defines. It owns its encoder, built on protowire: the SDK's exporter
// would bring gRPC along with the collector's generated service, for one
// message of six types.
package otel

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	"gosuda.org/dalbang/internal/port"
)

const (
	requestTimeout = 30 * time.Second
	// maxAnswerBytes caps what is read of the collector's answer.
	maxAnswerBytes = 64 << 10
	// severityInfo is SeverityNumber SEVERITY_NUMBER_INFO.
	severityInfo = 9
	scopeName    = "gosuda.org/dalbang"
)

// Exporter is port.TelemetryExporter over OTLP/HTTP.
type Exporter struct {
	endpoint string
	headers  map[string]string
	version  string
	// transport sends each request once and follows no redirect, which
	// would send the headers on to another host.
	transport http.RoundTripper
}

var _ port.TelemetryExporter = (*Exporter)(nil)

// New returns an Exporter that POSTs to endpoint, the collector's full logs
// URL such as https://collector:4318/v1/logs, with headers on every
// request, through base. version is the service.version of the records.
func New(endpoint string, headers map[string]string, base http.RoundTripper, version string) *Exporter {
	return &Exporter{
		endpoint:  endpoint,
		headers:   maps.Clone(headers),
		version:   version,
		transport: base,
	}
}

// ExportTelemetry sends records in one request. Only a 2xx answer that
// rejects none of them acknowledges them: a partial success fails the
// call, since its rejected records would otherwise be gone without a
// trace.
// An error never quotes the headers or the collector's answer.
func (e *Exporter) ExportTelemetry(ctx context.Context, records []port.TelemetryRecord) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint, bytes.NewReader(encode(records, e.version)))
	if err != nil {
		return fmt.Errorf("build the OTLP request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-protobuf")
	for k, v := range e.headers {
		req.Header.Set(k, v)
	}

	resp, err := e.transport.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("send %d records to the collector: %w", len(records), err)
	}
	defer func() { _ = resp.Body.Close() }()

	if err := acknowledged(resp); err != nil {
		return fmt.Errorf("%d records: %w", len(records), err)
	}

	return nil
}

// acknowledged fails unless resp acknowledges every record it answers: a
// 2xx answer that is empty, or a protobuf body that rejects none.
func acknowledged(resp *http.Response) error {
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))

	switch {
	case err != nil:
		return fmt.Errorf("read the collector's answer: %w", err)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return fmt.Errorf("the collector answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	case len(answer) == 0:
		return nil
	case resp.Header.Get("Content-Type") != "application/x-protobuf":
		return fmt.Errorf("the collector answered in %q, not the protobuf it was sent", resp.Header.Get("Content-Type"))
	}

	rejected, err := rejectedRecords(answer)

	switch {
	case err != nil:
		return fmt.Errorf("the collector's answer: %w", err)
	case rejected > 0:
		return fmt.Errorf("the collector rejected %d of them", rejected)
	default:
		return nil
	}
}

// rejectedRecords reads an ExportLogsServiceResponse: the
// rejected_log_records of its partial_success, zero without one.
func rejectedRecords(answer []byte) (uint64, error) {
	var rejected uint64

	err := walk(answer, func(num protowire.Number, typ protowire.Type, partial []byte) error {
		if num != 1 || typ != protowire.BytesType {
			return nil
		}

		return walk(partial, func(num protowire.Number, typ protowire.Type, v []byte) error {
			if num == 1 && typ == protowire.VarintType {
				rejected, _ = protowire.ConsumeVarint(v)
			}

			return nil
		})
	})

	return rejected, err
}

// walk calls visit with each field of the message m and its value: the
// bytes of a varint, the contents of a length-delimited field. A malformed
// message fails.
func walk(m []byte, visit func(num protowire.Number, typ protowire.Type, value []byte) error) error {
	for len(m) > 0 {
		num, typ, n := protowire.ConsumeTag(m)
		if n < 0 {
			return protowire.ParseError(n)
		}

		m = m[n:]

		size := protowire.ConsumeFieldValue(num, typ, m)
		if size < 0 {
			return protowire.ParseError(size)
		}

		value := m[:size]
		if typ == protowire.BytesType {
			value, _ = protowire.ConsumeBytes(value)
		}

		if err := visit(num, typ, value); err != nil {
			return err
		}

		m = m[size:]
	}

	return nil
}

// encode returns records as an ExportLogsServiceRequest: one ResourceLogs
// of the service dalbang at version, with one ScopeLogs that holds a
// LogRecord for each record, in order.
func encode(records []port.TelemetryRecord, version string) []byte {
	resource := keyValue(nil, 1, "service.name", "dalbang")
	resource = keyValue(resource, 1, "service.version", version)

	scope := protowire.AppendTag(nil, 1, protowire.BytesType)
	scope = protowire.AppendBytes(scope, appendString(appendString(nil, 1, scopeName), 2, version))

	for _, r := range records {
		scope = message(scope, 2, logRecord(r))
	}

	resourceLogs := message(message(nil, 1, resource), 2, scope)

	return message(nil, 1, resourceLogs)
}

// logRecord encodes r as a LogRecord: its time, INFO, its kind as the body
// and the event name, and its fields and attributes as attributes, the
// sequence number an integer, so a collector can drop a record sent twice.
func logRecord(r port.TelemetryRecord) []byte {
	nanos := unsigned(r.Time.UnixNano())

	b := protowire.AppendTag(nil, 1, protowire.Fixed64Type)
	b = protowire.AppendFixed64(b, nanos)
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, severityInfo)
	b = message(b, 5, appendString(nil, 1, string(r.Kind)))

	seq := appendString(nil, 1, "dalbang.event.seq")
	seq = message(seq, 2, protowire.AppendVarint(protowire.AppendTag(nil, 3, protowire.VarintType), unsigned(r.Seq)))
	b = message(b, 6, seq)

	b = keyValue(b, 6, "dalbang.event.stream", r.Stream)
	b = keyValue(b, 6, "dalbang.event.actor", r.Actor)

	if r.Team != "" {
		b = keyValue(b, 6, "dalbang.team.id", string(r.Team))
	}

	for _, k := range slices.Sorted(maps.Keys(r.Attributes)) {
		b = keyValue(b, 6, "dalbang."+k, r.Attributes[k])
	}

	b = protowire.AppendTag(b, 11, protowire.Fixed64Type)
	b = protowire.AppendFixed64(b, nanos)

	return appendString(b, 12, string(r.Kind))
}

// keyValue appends, as field num of b, a KeyValue whose value is the string
// value.
func keyValue(b []byte, num protowire.Number, key, value string) []byte {
	return message(b, num, message(appendString(nil, 1, key), 2, appendString(nil, 1, value)))
}

func message(b []byte, num protowire.Number, m []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(b, num, protowire.BytesType), m)
}

func appendString(b []byte, num protowire.Number, s string) []byte {
	return protowire.AppendString(protowire.AppendTag(b, num, protowire.BytesType), s)
}

// unsigned is n as the unsigned fields of OTLP hold it; no event's time or
// Seq is negative, so none reads as zero.
func unsigned(n int64) uint64 {
	if n < 0 {
		return 0
	}

	return uint64(n)
}

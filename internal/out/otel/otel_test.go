package otel_test

import (
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	commonv1 "go.opentelemetry.io/proto/otlp/common/v1"
	logsv1 "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"gosuda.org/dalbang/internal/out/otel"
	"gosuda.org/dalbang/internal/port"
)

// collector is an OTLP/HTTP logs receiver in the test's process. It
// decodes each body with the OpenTelemetry project's generated types, an
// oracle that shares no code with the encoder: an ExportLogsServiceRequest
// has the wire form of LogsData, whose field 1 is the same resource_logs.
type collector struct {
	status int
	// answer is the body of every answer, an ExportLogsServiceResponse.
	answer []byte

	mu sync.Mutex
	// +checklocks:mu
	got []*logsv1.LogsData
	// +checklocks:mu
	headers []http.Header
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)

	var req logsv1.LogsData
	if err != nil || r.URL.Path != "/v1/logs" || r.Header.Get("Content-Type") != "application/x-protobuf" || proto.Unmarshal(body, &req) != nil {
		w.WriteHeader(http.StatusBadRequest)

		return
	}

	c.mu.Lock()
	c.got = append(c.got, &req)
	c.headers = append(c.headers, r.Header.Clone())
	c.mu.Unlock()

	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(c.status)
	_, _ = w.Write(c.answer)
}

func startCollector(t *testing.T, status int) (*collector, string) {
	t.Helper()

	c := &collector{status: status}
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)

	return c, srv.URL + "/v1/logs"
}

// only returns the one resource of the one request the collector got,
// which must carry authorization and hold one scope.
func (c *collector) only(t *testing.T, authorization string) *logsv1.ResourceLogs {
	t.Helper()

	c.mu.Lock()
	defer c.mu.Unlock()

	if len(c.got) != 1 || c.headers[0].Get("Authorization") != authorization {
		t.Fatalf("the collector got %d requests, want one with the configured header", len(c.got))
	}

	rl := c.got[0].GetResourceLogs()
	if len(rl) != 1 || len(rl[0].GetScopeLogs()) != 1 {
		t.Fatalf("resource logs %v, want one resource with one scope", rl)
	}

	return rl[0]
}

func attributes(kvs []*commonv1.KeyValue) map[string]any {
	out := map[string]any{}
	for _, kv := range kvs {
		switch v := kv.GetValue().GetValue().(type) {
		case *commonv1.AnyValue_StringValue:
			out[kv.GetKey()] = v.StringValue
		case *commonv1.AnyValue_IntValue:
			out[kv.GetKey()] = v.IntValue
		default:
			out[kv.GetKey()] = v
		}
	}

	return out
}

func TestExportTelemetry_sendsOTLPLogs(t *testing.T) {
	c, endpoint := startCollector(t, http.StatusOK)
	token := rand.Text()
	e := otel.New(endpoint, map[string]string{"Authorization": "Bearer " + token}, http.DefaultTransport, "v1.2.3")

	at := time.Date(2026, 12, 10, 9, 30, 0, 123, time.UTC)
	records := []port.TelemetryRecord{
		{Seq: 41, Time: at, Kind: port.KindToolCalled, Stream: "bot/b1", Actor: "bot/b1", Team: "team-1", Attributes: map[string]string{"tool": "shell", "call_id": "c1"}},
		{Seq: 42, Time: at.Add(time.Second), Kind: port.KindSessionStarted, Stream: "session/s1", Actor: "account/a1"},
	}

	if err := e.ExportTelemetry(t.Context(), records); err != nil {
		t.Fatal(err)
	}

	rl := c.only(t, "Bearer "+token)
	if res := attributes(rl.GetResource().GetAttributes()); res["service.name"] != "dalbang" || res["service.version"] != "v1.2.3" {
		t.Errorf("resource %v, want service dalbang v1.2.3", res)
	}

	logs := rl.GetScopeLogs()[0].GetLogRecords()
	if len(logs) != len(records) {
		t.Fatalf("%d log records, want %d", len(logs), len(records))
	}

	want := []map[string]any{
		{"dalbang.event.seq": int64(41), "dalbang.event.stream": "bot/b1", "dalbang.event.actor": "bot/b1", "dalbang.team.id": "team-1", "dalbang.tool": "shell", "dalbang.call_id": "c1"},
		{"dalbang.event.seq": int64(42), "dalbang.event.stream": "session/s1", "dalbang.event.actor": "account/a1"},
	}

	for i, l := range logs {
		wantLogRecord(t, l, records[i], want[i])
	}
}

// wantLogRecord checks that l is r: its time, kind and severity, and
// exactly the attributes want.
func wantLogRecord(t *testing.T, l *logsv1.LogRecord, r port.TelemetryRecord, want map[string]any) {
	t.Helper()

	if l.GetTimeUnixNano() != uint64(r.Time.UnixNano()) || l.GetEventName() != string(r.Kind) ||
		l.GetBody().GetStringValue() != string(r.Kind) || l.GetSeverityNumber() != logsv1.SeverityNumber_SEVERITY_NUMBER_INFO {
		t.Errorf("record %d: %v, want time %v, kind %s at INFO", r.Seq, l, r.Time, r.Kind)
	}

	got := attributes(l.GetAttributes())
	if len(got) != len(want) {
		t.Errorf("record %d: attributes %v, want %v", r.Seq, got, want)
	}

	for k, v := range want {
		if got[k] != v {
			t.Errorf("record %d: attribute %s is %v, want %v", r.Seq, k, got[k], v)
		}
	}
}

func TestExportTelemetry_failsUnlessAcknowledged(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusFound} {
		_, endpoint := startCollector(t, status)
		e := otel.New(endpoint, nil, http.DefaultTransport, "v1")

		if err := e.ExportTelemetry(t.Context(), []port.TelemetryRecord{{Seq: 1, Kind: port.KindSetupClaimed}}); err == nil {
			t.Errorf("an answer %d acknowledged the records", status)
		}
	}

	rejecting, endpoint := startCollector(t, http.StatusOK)
	rejecting.answer = partialSuccess(t, 1)

	if err := otel.New(endpoint, nil, http.DefaultTransport, "v1").ExportTelemetry(t.Context(), []port.TelemetryRecord{{Seq: 1}, {Seq: 2}}); err == nil {
		t.Error("a partial success that rejected a record acknowledged the records")
	}

	accepting, endpoint := startCollector(t, http.StatusOK)
	accepting.answer = partialSuccess(t, 0)

	if err := otel.New(endpoint, nil, http.DefaultTransport, "v1").ExportTelemetry(t.Context(), []port.TelemetryRecord{{Seq: 1}}); err != nil {
		t.Errorf("a partial success that rejected nothing: %v, want the records acknowledged", err)
	}

	for _, status := range []int{http.StatusOK, http.StatusAccepted} {
		_, endpoint := startCollector(t, status)
		if err := otel.New(endpoint, nil, http.DefaultTransport, "v1").ExportTelemetry(t.Context(), []port.TelemetryRecord{{Seq: 1}}); err != nil {
			t.Errorf("an answer %d: %v, want the records acknowledged", status, err)
		}
	}
}

// partialSuccess is an ExportLogsServiceResponse whose partial_success
// rejected n records and says why, written byte by byte from the OTLP
// proto, whose generated service would bring gRPC into the test: field 1,
// a message of rejected_log_records (1, varint) and error_message (2).
func partialSuccess(t *testing.T, n byte) []byte {
	t.Helper()

	if n > 127 {
		t.Fatal("n must fit one varint byte")
	}

	inner := []byte{0x08, n, 0x12, 0x08}
	inner = append(inner, "rejected"...)

	return append([]byte{0x0a, byte(len(inner))}, inner...)
}

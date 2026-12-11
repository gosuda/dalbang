package realtime_test

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"gosuda.org/dalbang/internal/out/realtime"
	"gosuda.org/dalbang/internal/port"
)

// pipeListener is an in-memory network of net.Pipe connections. A synctest
// bubble counts a wait on a pipe as durable, which a wait on a socket is
// not, so the bubble's clock moves past the setup bound at once.
type pipeListener struct {
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })

	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }

func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	server, client := net.Pipe()

	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// pipeRealtime returns a Realtime whose provider takes the socket and the
// session.update, then runs script on the socket, on an in-memory network.
// A pipe does not buffer and the adapter writes the update before it reads, so
// the provider speaks only after it has read the update: realtimeserver, which
// greets first, would leave both ends writing. Call it inside a synctest
// bubble.
func pipeRealtime(t *testing.T, script func(ctx context.Context, ws *websocket.Conn)) *realtime.Realtime {
	t.Helper()

	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()

		ctx := r.Context()
		if _, _, err := ws.Read(ctx); err != nil {
			return
		}

		script(ctx, ws)

		for {
			if _, _, err := ws.Read(ctx); err != nil {
				return
			}
		}
	})

	l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	srv := &http.Server{Handler: provider}
	transport := &http.Transport{DialContext: l.dial}

	var served sync.WaitGroup

	served.Go(func() { _ = srv.Serve(l) })
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		_ = srv.Close()
		served.Wait()
	})

	rt, err := realtime.New(realtime.Config{Model: providers[0].ref, APIKey: rand.Text(), BaseURL: "http://provider.test"})
	if err != nil {
		t.Fatal(err)
	}

	rt.UseTransport(transport)

	return rt
}

// TestDial_unconfirmedSetup: a provider that takes the socket and the
// session.update and never confirms fails Dial as unavailable once the setup
// bound is over, however long the caller would wait.
func TestDial_unconfirmedSetup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := pipeRealtime(t, func(context.Context, *websocket.Conn) {})

		ctx, cancel := context.WithTimeout(t.Context(), 2*realtime.SetupTimeout)
		defer cancel()

		start := time.Now()
		_, err := rt.Dial(ctx, port.RealtimeSetup{})

		if !errors.Is(err, port.ErrUnavailable) {
			t.Errorf("Dial with a setup never confirmed: %v, want unavailable", err)
		}

		if took := time.Since(start); took != realtime.SetupTimeout {
			t.Errorf("Dial gave up after %v, want %v", took, realtime.SetupTimeout)
		}
	})
}

// TestDial_callerEndsDuringSetup: a caller that ends before the setup bound
// gets its own cause, not unavailable, so that a person who left is not
// offered Retry.
func TestDial_callerEndsDuringSetup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := pipeRealtime(t, func(context.Context, *websocket.Conn) {})

		cause := errors.New("the person left")
		ctx, cancel := context.WithCancelCause(t.Context())
		time.AfterFunc(realtime.SetupTimeout/2, func() { cancel(cause) })

		start := time.Now()
		_, err := rt.Dial(ctx, port.RealtimeSetup{})

		if !errors.Is(err, cause) || errors.Is(err, port.ErrUnavailable) {
			t.Errorf("Dial of a caller that left: %v, want its cause", err)
		}

		if took := time.Since(start); took != realtime.SetupTimeout/2 {
			t.Errorf("Dial ended after %v, want %v", took, realtime.SetupTimeout/2)
		}
	})
}

// TestDial_confirmedSessionOutlastsSetupBound: only the wait for the
// confirmation is bound; a session set up in time goes on past it.
func TestDial_confirmedSessionOutlastsSetupBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		speak := make(chan struct{})
		defer close(speak)

		rt := pipeRealtime(t, func(ctx context.Context, ws *websocket.Conn) {
			_ = ws.Write(ctx, websocket.MessageText, []byte(`{"type":"session.updated"}`))

			<-speak

			_ = ws.Write(ctx, websocket.MessageText, []byte(`{"type":"input_audio_buffer.speech_started"}`))
		})

		s, err := rt.Dial(t.Context(), port.RealtimeSetup{})
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		defer s.Close()

		time.Sleep(2 * realtime.SetupTimeout)

		speak <- struct{}{}

		out, err := s.Recv(t.Context())
		if _, ok := out.(port.RealtimeSpeechStarted); err != nil || !ok {
			t.Errorf("Recv after the setup bound: %v, %v, want the person speaking", out, err)
		}
	})
}

package porttest

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

func events(after int64, limit int) func(ctx context.Context, tx port.RepoTx) ([]port.Event, error) {
	return func(ctx context.Context, tx port.RepoTx) ([]port.Event, error) {
		return tx.Events(ctx, after, limit)
	}
}

// checkEventsInCommitOrder: events come back in the order they committed,
// across transactions, each with a Seq above the one before; storage
// assigns Seq and ignores the one an event carries.
func checkEventsInCommitOrder(t *testing.T, repo port.Repo) {
	all := newEvents(5)
	for _, batch := range [][]port.Event{all[:3], all[3:]} {
		commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
			return tx.AppendEvents(ctx, batch...)
		})
	}

	sameEvents(t, read(t, repo, events(0, 10)), all)
}

// checkEventsPage: a reader that resumes after the largest Seq it has seen
// gets the events after it, at most limit of them, and none for a limit that
// is not positive, which SQL reads as no limit at all.
func checkEventsPage(t *testing.T, repo port.Repo) {
	all := newEvents(5)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AppendEvents(ctx, all...)
	})

	stored := read(t, repo, events(0, len(all)))
	sameEvents(t, stored, all)
	sameEvents(t, read(t, repo, events(stored[1].Seq, 2)), all[2:4])
	sameEvents(t, read(t, repo, events(stored[4].Seq, 10)), nil)
	sameEvents(t, read(t, repo, events(0, 0)), nil)
	sameEvents(t, read(t, repo, events(0, -1)), nil)
}

// checkStreamEventsPage: a stream's reader gets that stream's events alone,
// paged as Events pages them.
func checkStreamEventsPage(t *testing.T, repo port.Repo) {
	all := newEvents(6)
	for i := range all {
		if i%2 == 1 {
			all[i].Stream = "bot/bot-dal"
		}
	}

	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AppendEvents(ctx, all...)
	})

	ofBot := func(after int64, limit int) func(ctx context.Context, tx port.RepoTx) ([]port.Event, error) {
		return func(ctx context.Context, tx port.RepoTx) ([]port.Event, error) {
			return tx.StreamEvents(ctx, "bot/bot-dal", after, limit)
		}
	}

	want := []port.Event{all[1], all[3], all[5]}
	stored := read(t, repo, ofBot(0, 10))
	sameEvents(t, stored, want)
	sameEvents(t, read(t, repo, ofBot(stored[0].Seq, 1)), want[1:2])
	sameEvents(t, read(t, repo, ofBot(stored[2].Seq, 10)), nil)
	sameEvents(t, read(t, repo, ofBot(0, 0)), nil)
	sameEvents(t, read(t, repo, ofBot(0, -1)), nil)
}

// checkEventIDConflict: an event ID names one event, so appending it again
// fails, and the failed transaction appends nothing.
func checkEventIDConflict(t *testing.T, repo port.Repo) {
	first := newEvent("evt-a", `{}`)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AppendEvents(ctx, first)
	})

	failsWith(t, repo, port.ErrConflict, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AppendEvents(ctx, newEvent("evt-b", `{}`), newEvent("evt-a", `{"again": true}`))
	})
	sameEvents(t, read(t, repo, events(0, 10)), []port.Event{first})
}

// checkEventPayloadIsJSON: every stored payload is JSON a reader can decode,
// so storage refuses an event whose payload is not, nil included, and with a
// taken ID too.
func checkEventPayloadIsJSON(t *testing.T, repo port.Repo) {
	kept := newEvent("evt-kept", `{}`)
	commit(t, repo, func(ctx context.Context, tx port.RepoTx) error {
		return tx.AppendEvents(ctx, kept)
	})

	withoutPayload := newEvent("evt-without-payload", "")
	withoutPayload.Payload = nil
	for _, e := range []port.Event{withoutPayload, newEvent("evt-cut-short", `{"n": 1`), newEvent(kept.ID, `{"n": 1`)} {
		refused(t, repo, fmt.Sprintf("AppendEvents of %s", e.ID), func(ctx context.Context, tx port.RepoTx) error {
			return tx.AppendEvents(ctx, e)
		})
	}
}

// sameEvents compares all but Seq, which must rise from each event to the
// next.
func sameEvents(t *testing.T, got, want []port.Event) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d", len(got), len(want))
	}

	last := int64(math.MinInt64)
	for _, e := range got {
		if e.Seq <= last {
			t.Errorf("event %s has Seq %d, not above the Seq %d before it", e.ID, e.Seq, last)
		}
		last = e.Seq
	}

	if !slices.EqualFunc(got, want, sameEvent) {
		t.Errorf("events = %s, want %s", describe(got), describe(want))
	}
}

func describe(events []port.Event) string {
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "\n\t%s %s %s v%d at %s by %s: %s", e.ID, e.Stream, e.Kind, e.KindVersion, e.Time, e.Actor, e.Payload)
	}

	return b.String()
}

func sameEvent(got, want port.Event) bool {
	return got.ID == want.ID && got.Stream == want.Stream && got.Kind == want.Kind &&
		got.KindVersion == want.KindVersion && got.Time.Equal(want.Time) && got.Actor == want.Actor &&
		sameJSON(got.Payload, want.Payload)
}

// sameJSON compares payloads as JSON values, since a store may keep them in
// another layout.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}

	return reflect.DeepEqual(x, y)
}

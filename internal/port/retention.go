package port

import (
	"context"
	"time"
)

// TranscriptCut returns how many messages from the start of a transcript a
// retention sweep may drop: the most whose every message was appended
// before before, such that the first message kept, if any, is a user
// message. A kept tool message thus always keeps the call it answers, and
// the kept transcript starts a turn, as a model request needs. appended
// holds the append time of each of msgs.
func TranscriptCut(msgs []Message, appended []time.Time, before time.Time) int {
	cut := 0
	for n := range len(msgs) + 1 {
		if n > 0 && (n > len(appended) || !appended[n-1].Before(before)) {
			break
		}

		if n == len(msgs) || msgs[n].Role == MessageUser {
			cut = n
		}
	}

	return cut
}

// RetentionStore is what the retention sweeps remove besides what the other
// stores delete. These are the only operations that remove a transcript
// message or an event.
type RetentionStore interface {
	// TranscriptAppendTimes returns when each message of bot's transcript
	// was appended, in transcript order: AppendMessages and AppendHeld stamp
	// each message with the time of the append. A message stored before the
	// stamp existed carries the time the database was migrated, so no sweep
	// takes it for older than it can be. A missing bot fails with
	// ErrNotFound.
	TranscriptAppendTimes(ctx context.Context, bot BotID) ([]time.Time, error)

	// KeepTaint sets bot's ReadOutside, as a sweep that drops outside
	// content from its transcript must. A missing bot fails with
	// ErrNotFound.
	KeepTaint(ctx context.Context, bot BotID) error

	// DropTranscriptPrefix removes the first n messages of bot's transcript.
	// An n past its length, or negative, is a storage failure and removes
	// none.
	DropTranscriptPrefix(ctx context.Context, bot BotID, n int) error

	// DropStreamEvents removes the leading run, in Seq order, of stream's
	// events up to Seq upTo whose Time is before before, and returns how
	// many it removed. An event appended after a clock step back can be
	// older than one before it; it goes with a later sweep, so storage reads
	// no more of a stream than the sweep drops. upTo lets the sweep keep
	// what the telemetry export has not read yet.
	DropStreamEvents(ctx context.Context, stream string, before time.Time, upTo int64) (int, error)

	// LastTaskStart returns the latest CreatedAt of a task of any of owner's
	// bots, and fails with ErrNotFound when they have none.
	LastTaskStart(ctx context.Context, owner AccountID) (time.Time, error)
}

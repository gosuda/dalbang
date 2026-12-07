package rfb_test

import (
	"testing"

	"gosuda.org/dalbang/internal/out/rfb"
)

// TestClient_requestsNextUpdate: RFB is pull-based, so after every update the
// client must ask for the next change of the whole desktop; after a resize,
// which discards the picture, it asks for all of it again.
func TestClient_requestsNextUpdate(t *testing.T) {
	steps := flow(noneHandshake(), []step{
		say(fbUpdate(rawRect(rect{0, 0, 1, 1}, [3]byte{1, 2, 3}))),
		hear(lit(3, 1, 0, 0, 0, 0, 0, 8, 0, 6)),
		say(fbUpdate(rectData(rect{0, 0, 4, 3}, wireDesktopSize))),
		hear(lit(3, 0, 0, 0, 0, 0, 0, 4, 0, 3)),
		say(fbUpdate(rawRect(rect{3, 2, 1, 1}, [3]byte{1, 2, 3}))),
		hear(lit(3, 1, 0, 0, 0, 0, 0, 4, 0, 3)),
	})

	end, finish := startScript(t, steps...)
	if _, err := connect(t, end, rfb.Config{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	finish()
}

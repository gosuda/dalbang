package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// pageMark is what a page watch keeps of its last check: the digest of the
// page's watched text, whether its phrase was in it, and whether the check
// failed to read the page.
type pageMark struct {
	Digest  string `json:"digest,omitempty"`
	Has     bool   `json:"has,omitempty"`
	Failing bool   `json:"failing,omitempty"`
}

// linkTarget matches the target of a Markdown link or image: an address
// whose query, such as a cache buster or a session token, can differ on
// every load while the page reads the same.
var linkTarget = regexp.MustCompile(`\]\([^)]*\)`)

// watchedText is the part of a page's Markdown a page watch compares: its
// words, without link and image targets and with every run of white space
// as one space, so markup that changes on every load is not a change.
func watchedText(markdown port.UntrustedText) string {
	return strings.Join(strings.Fields(linkTarget.ReplaceAllString(string(markdown), "]")), " ")
}

// pageChanged reports whether a check that found now, after one that found
// before, is the change c.
func pageChanged(c port.PageChange, before, now pageMark) bool {
	switch c {
	case port.ChangeAppears:
		return !before.Has && now.Has
	case port.ChangeDisappears:
		return before.Has && !now.Has
	default:
		return before.Digest != now.Digest
	}
}

// checkPage fetches the page t of r watches and fires a run with its text
// when it shows the change t names. The first check, and the first after a
// failed one, only mark how the page reads. A failed fetch fails one run,
// and the checks after it stay quiet until a fetch succeeds.
func (a *agent) checkPage(ctx context.Context, r port.Routine, t port.Trigger, s port.PageWatchTrigger) error {
	before, err := readMark[pageMark](t.Cursor.Value)
	if err != nil {
		return err
	}

	now := time.Now()
	page, err := a.readPage(ctx, s)
	mark, f := markPage(page, s), (*firing)(nil)

	switch {
	case err != nil:
		mark = pageMark{Digest: before.Digest, Has: before.Has, Failing: true}
		if !before.Failing {
			f = &firing{trigger: t.ID, actor: routineStream(r.ID), failure: &port.RunFailure{
				Cause: port.RunFailedSource,
				Fix:   fmt.Sprintf("Check that %s loads as a public page. The server could not read it: %v", s.URL, err),
			}}
		}
	case before.Digest != "" && !before.Failing && pageChanged(s.Change, before, mark):
		f = &firing{trigger: t.ID, actor: routineStream(r.ID), input: fmt.Sprintf("The watched page changed.\nURL: %s\nTitle: %s\n\n%s", page.URL, page.Title, page.Markdown)}
	}

	value, err := markValue(mark)
	if err != nil {
		return err
	}

	return a.advance(ctx, check{routine: r, trigger: t, next: port.TriggerCursor{Value: value, CheckedAt: now}, fire: f})
}

func (a *agent) readPage(ctx context.Context, s port.PageWatchTrigger) (port.WebPage, error) {
	if a.web == nil {
		return port.WebPage{}, errNoWeb
	}

	return a.web.Fetch(ctx, s.URL)
}

// markPage is the mark of a check that read page.
func markPage(page port.WebPage, s port.PageWatchTrigger) pageMark {
	text := watchedText(page.Markdown)
	sum := sha256.Sum256([]byte(text))
	phrase := strings.ToLower(watchedText(port.UntrustedText(s.Text)))

	return pageMark{Digest: hex.EncodeToString(sum[:]), Has: phrase != "" && strings.Contains(strings.ToLower(text), phrase)}
}

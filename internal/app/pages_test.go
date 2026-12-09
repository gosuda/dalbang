package app_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

func publishCall(id port.ToolCallID, fields map[string]string) port.ToolCall {
	args := map[string]string{"title": "Weekly report", "format": "markdown", "body": "# Week 49", "access": "private"}
	maps.Copy(args, fields)

	return model.Call(id, "publish_page", args)
}

// pages returns the pages of ada's bots.
func (b *bots) pages() []port.Page {
	b.t.Helper()

	var pages []port.Page

	b.read(func(ctx context.Context, tx port.RepoTx) error {
		var err error

		pages, err = tx.Pages(ctx, b.p.Account.ID)

		return err
	})

	return pages
}

// TestPublishPage_storesTheBotsPage: an untainted turn publishes a page of
// its bot at a fresh ID of the server's shape without a card, then
// replaces it by that ID; a page of another bot is unknown to it.
func TestPublishPage_storesTheBotsPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)

		other, err := b.app.CreateBot(t.Context(), b.p, port.BotSettings{Name: "Other", Model: testModel})
		if err != nil {
			t.Fatalf("CreateBot: %v", err)
		}

		theirs := b.addPage(other.ID, port.AccessLink)

		b.model.Script(model.Calls(publishCall("call-1", nil)), model.Text("Published."))
		b.post("Publish the report")
		synctest.Wait()

		pages := b.pages()
		if len(pages) != 2 {
			t.Fatalf("ada's bots have %d pages, want 2", len(pages))
		}

		mine := pages[slices.IndexFunc(pages, func(pg port.Page) bool { return pg.ID != theirs.ID })]
		if len(b.cards()) != 0 || mine.Bot != b.bot.ID || mine.ID.Validate() != nil || mine.Title != "Weekly report" || mine.Access != port.AccessPrivate {
			t.Fatalf("published %+v with %d cards, want ada's bot's private page at a valid ID without a card", mine, len(b.cards()))
		}

		wantResult(t, b, "call-1", "/p/"+string(mine.ID))

		replace := publishCall("call-2", map[string]string{"page_id": string(mine.ID), "body": "# Week 50", "access": "link"})
		foreign := publishCall("call-3", map[string]string{"page_id": string(theirs.ID), "body": "# Taken"})
		b.model.Script(model.Calls(replace, foreign), model.Text("Done."))
		b.post("Update it")
		synctest.Wait()

		wantReplaced(t, b.pages(), mine, theirs)

		if res, _ := lastResult(b.transcript(), "call-3"); !res.Failed {
			t.Errorf("replacing another bot's page answered %q, want a failure", resultText(res))
		}
	})
}

// wantReplaced fails the test unless pages are mine, replaced by its
// bot's second publish, and theirs, unchanged.
func wantReplaced(t *testing.T, pages []port.Page, mine, theirs port.Page) {
	t.Helper()

	for _, pg := range pages {
		switch pg.ID {
		case mine.ID:
			if pg.Body != "# Week 50" || pg.Access != port.AccessLink || !pg.CreatedAt.Equal(mine.CreatedAt) {
				t.Errorf("the replaced page is %+v", pg)
			}
		case theirs.ID:
			if pg.Body != theirs.Body {
				t.Errorf("the other bot's page became %q", pg.Body)
			}
		default:
			t.Errorf("a page %s appeared", pg.ID)
		}
	}
}

// TestPublishPage_taintedTurnAsks: after the turn read outside content, a
// publish at any access waits on a card and stores nothing until a person
// allows it.
func TestPublishPage_taintedTurnAsks(t *testing.T) {
	for _, access := range []string{"private", "account", "link"} {
		t.Run(access, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Web: hostileWeb{}})
				fetch := model.Call("call-1", "fetch", map[string]string{"url": "https://example.com/page"})
				b.model.Script(model.Calls(fetch, publishCall("call-2", map[string]string{"access": access})), model.Text("Done."))

				b.post("Read the page and publish it")
				synctest.Wait()

				cards := b.cards()
				if len(cards) != 1 || cards[0].Tool != "publish_page" || cards[0].Taint == "" || len(b.pages()) != 0 {
					t.Fatalf("raised %+v and stored %d pages, want one tainted card and no page", cards, len(b.pages()))
				}

				if err := b.app.DecideApproval(t.Context(), b.p, cards[0].ID, port.ApprovalDecision{Verdict: port.VerdictAllowOnce}); err != nil {
					t.Fatalf("DecideApproval: %v", err)
				}

				synctest.Wait()

				if pages := b.pages(); len(pages) != 1 || string(pages[0].Access) != access {
					t.Errorf("after the allow ada has %+v, want one %s page", pages, access)
				}
			})
		})
	}
}

// TestPublishPage_masksVaultValues: a vault value written into a page's
// title or body, as it is or encoded, is masked before the page is stored.
func TestPublishPage_masksVaultValues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		secret := rand.Text()

		if _, err := b.app.CreateVaultItem(t.Context(), b.p, login("Shop", secret)); err != nil {
			t.Fatalf("CreateVaultItem: %v", err)
		}

		body := "Password: " + secret + "\n\nb64: " + base64.StdEncoding.EncodeToString([]byte(secret)) + "\n\nhex: " + hex.EncodeToString([]byte(secret))
		b.model.Script(model.Calls(publishCall("call-1", map[string]string{"title": "Key " + secret, "body": body})), model.Text("Done."))
		b.post("Publish the password")
		synctest.Wait()

		pages := b.pages()
		if len(pages) != 1 {
			t.Fatalf("stored %d pages, want 1", len(pages))
		}

		stored := pages[0].Title + "\n" + string(pages[0].Body)
		for _, form := range leakForms(secret) {
			if strings.Contains(stored, form) {
				t.Errorf("the stored page holds the value as %q", form)
			}
		}

		if !strings.Contains(stored, "Password: [secret]") {
			t.Errorf("the stored page %q does not show the mask", stored)
		}
	})
}

// TestViewPage_access: who may read a page follows its access, by this
// table, and every refusal is an unknown page's answer, as are an unknown
// ID and one of another shape. Only the owner lists and deletes a page.
func TestViewPage_access(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBots(t, nil, 0)
		bob := b.person("bob")
		ctx := t.Context()

		readers := map[port.PageAccess]map[string]bool{
			port.AccessPrivate: {"ada": true},
			port.AccessAccount: {"ada": true, "bob": true},
			port.AccessLink:    {"ada": true, "bob": true, "no one": true},
		}
		viewers := map[string]*port.Principal{"ada": &b.p, "bob": &bob, "no one": nil}

		ids := map[port.PageAccess]port.PageID{}
		got := map[port.PageAccess]map[string]bool{}

		for access := range readers {
			ids[access] = b.addPage(b.bot.ID, access).ID
			got[access] = b.readersOf(viewers, ids[access])
		}

		if !reflect.DeepEqual(got, readers) {
			t.Errorf("the pages were read by %v, want %v", got, readers)
		}

		_, err := b.app.ViewPage(ctx, &b.p, port.NewPageID())
		wantSameRefusal(t, "an unknown page", err)
		_, err = b.app.ViewPage(ctx, &b.p, "../../v1/me")
		wantSameRefusal(t, "an ID of another shape", err)

		if pages, err := b.app.ListPages(ctx, bob); err != nil || len(pages) != 0 {
			t.Errorf("bob lists %+v, %v; want none", pages, err)
		}

		wantSameRefusal(t, "bob deleting ada's page", b.app.DeletePage(ctx, bob, ids[port.AccessLink]))

		if err := b.app.DeletePage(ctx, b.p, ids[port.AccessLink]); err != nil {
			t.Fatalf("DeletePage: %v", err)
		}

		if pages, err := b.app.ListPages(ctx, b.p); err != nil || len(pages) != 2 {
			t.Errorf("after the delete ada lists %+v, %v; want 2 pages", pages, err)
		}
	})
}

// readersOf returns the names of viewers who read page id, and fails the
// test unless every other is refused as for an unknown page.
func (b *bots) readersOf(viewers map[string]*port.Principal, id port.PageID) map[string]bool {
	b.t.Helper()

	read := map[string]bool{}

	for name, viewer := range viewers {
		pg, err := b.app.ViewPage(b.t.Context(), viewer, id)
		if err == nil && pg.ID == id {
			read[name] = true

			continue
		}

		wantSameRefusal(b.t, name+" reading page "+string(id), err)
	}

	return read
}

// addPage stores a page of bot with access and returns it.
func (b *bots) addPage(bot port.BotID, access port.PageAccess) port.Page {
	b.t.Helper()

	pg := port.Page{
		ID: port.NewPageID(), Bot: bot, Title: string(access), Format: port.PageHTML, Body: "<p>Hi</p>", Access: access,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}
	if err := b.repo.Tx(b.t.Context(), func(ctx context.Context, tx port.RepoTx) error { return tx.CreatePage(ctx, pg) }); err != nil {
		b.t.Fatalf("CreatePage: %v", err)
	}

	return pg
}

// wantSameRefusal fails the test unless err is what a client sees of an
// unknown page.
func wantSameRefusal(t *testing.T, what string, err error) {
	t.Helper()

	code, message := port.Classify(err)
	wantCode, wantMessage := port.Classify(port.ErrNotFound)

	if code != wantCode || message != wantMessage {
		t.Errorf("%s: %s %q, want %s %q", what, code, message, wantCode, wantMessage)
	}
}

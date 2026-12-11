package app_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gosuda.org/dalbang/internal/app"
	"gosuda.org/dalbang/internal/fake/computer"
	"gosuda.org/dalbang/internal/fake/model"
	"gosuda.org/dalbang/internal/port"
)

// fillingBrowser is a computer's browser that records each fill, with the
// values it was given, and shows a page that echoes what was filled, as a
// page that greets its user by the name typed in does.
type fillingBrowser struct {
	frontTab

	mu sync.Mutex
	// +checklocks:mu
	fills []filled
}

// filled is one fill as the page received it.
type filled struct {
	origins []port.Origin
	fields  map[string]string
	submit  string
}

func (f *fillingBrowser) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	return f, nil
}

func (f *fillingBrowser) FillForm(_ context.Context, req port.FillRequest) error {
	got := filled{origins: req.Origins, fields: map[string]string{}, submit: req.Submit}
	for _, field := range req.Fields {
		_ = field.Value.Use(func(v []byte) error {
			got.fields[field.Selector] = string(v)

			return nil
		})
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.fills = append(f.fills, got)

	return nil
}

func (f *fillingBrowser) ReadPage(context.Context) (port.BrowserPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var b strings.Builder
	for _, fill := range f.fills {
		for _, v := range fill.fields {
			fmt.Fprintf(&b, "You typed %s. ", v)
		}
	}

	return port.BrowserPage{Tab: shownTab.ID, URL: shownTab.URL, Text: port.UntrustedText(b.String())}, nil
}

func (f *fillingBrowser) recorded() []filled {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.fills)
}

// newVaultBots returns bots whose computer answers Exec with exec and whose
// browser fills as browser records. Make it inside a synctest bubble.
func newVaultBots(t *testing.T, exec func(context.Context, port.ExecSpec) (int, error), browser *fillingBrowser) *bots {
	t.Helper()

	return newBotsOn(t, exec, port.ComputerFunctions, app.Agent{Browsers: browser})
}

func (b *bots) addItem(in port.VaultItemInput) port.VaultItem {
	b.t.Helper()

	item, err := b.app.CreateVaultItem(b.t.Context(), b.p, in)
	if err != nil {
		b.t.Fatalf("CreateVaultItem %s: %v", in.Name, err)
	}

	return item
}

func (b *bots) allow(card port.ApprovalCard) {
	b.t.Helper()

	if err := b.app.DecideApproval(b.t.Context(), b.p, card.ID, port.ApprovalDecision{Verdict: port.VerdictAllowOnce}); err != nil {
		b.t.Fatalf("DecideApproval: %v", err)
	}
}

func login(name port.VaultItemName, password string) port.VaultItemInput {
	return port.VaultItemInput{
		Name: name, Kind: port.VaultLogin, Origins: []port.Origin{"https://shop.example.com"}, Username: "ada@example.com",
		Values: port.VaultValues{port.FieldPassword: port.NewSecret([]byte(password))},
	}
}

// storedItems returns every vault record of the account, task values too.
func storedItems(t *testing.T, repo port.Repo, account port.AccountID) []port.VaultRecord {
	t.Helper()

	var recs []port.VaultRecord

	err := repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
		var err error

		recs, err = tx.VaultItems(ctx, account)

		return err
	})
	if err != nil {
		t.Fatalf("VaultItems: %v", err)
	}

	return recs
}

// wantNothingHolds fails the test when any of what reaches the model, a
// client or storage, the pages the bots published included, holds a secret
// in a form a leak would take.
func wantNothingHolds(t *testing.T, b *bots, secrets ...string) {
	t.Helper()

	var sent bytes.Buffer
	for _, req := range b.model.Requests() {
		if err := port.WriteJSON(&sent, req.Transcript); err != nil {
			t.Fatalf("encode a request: %v", err)
		}

		sent.WriteString(req.Instructions)
	}

	if err := port.WriteJSON(&sent, b.transcript()); err != nil {
		t.Fatalf("encode the transcript: %v", err)
	}

	if err := port.WriteJSON(&sent, b.memory()); err != nil {
		t.Fatalf("encode the memory: %v", err)
	}

	for _, rec := range storedItems(t, b.repo, b.p.Account.ID) {
		if rec.Values.Validate() != nil {
			t.Errorf("item %s is stored without its age seal", rec.Item.Name)
		}

		sent.Write(rec.Values)
	}

	for _, pg := range b.pages() {
		sent.WriteString(pg.Title + "\n" + string(pg.Body))
	}

	wantNoForms(t, "the model requests, the transcript, the memory, the vault and the pages", sent.String(), secrets...)
	wantNoSecrets(t, storedEvents(t, b.repo), secrets)
}

// wantNoForms fails the test when text, what what names, holds a secret in
// a form a leak would take.
func wantNoForms(t *testing.T, what, text string, secrets ...string) {
	t.Helper()

	for _, secret := range secrets {
		for _, form := range leakForms(secret) {
			if strings.Contains(text, form) {
				t.Errorf("%s hold a secret as %q", what, form)
			}
		}
	}
}

// TestVault_valuesAreWriteOnly: an item's values go in and never come out:
// no list, event or stored byte holds them, and the item shows only what a
// person needs to tell items apart.
func TestVault_valuesAreWriteOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVaultBots(t, nil, &fillingBrowser{})
		password, number := rand.Text(), "4111111111114242"

		b.addItem(login("Shop", password))
		b.addItem(port.VaultItemInput{
			Name: "Visa", Kind: port.VaultCard, Origins: []port.Origin{"https://pay.example.com"},
			Values: port.VaultValues{port.FieldCardNumber: port.NewSecret([]byte(number)), port.FieldCardExpiry: port.NewSecret([]byte("12/30"))},
		})

		items, err := b.app.ListVaultItems(t.Context(), b.p)
		if err != nil || len(items) != 2 || items[0].Name != "Shop" || items[1].CardLast4 != "4242" || items[0].Username != "ada@example.com" {
			t.Fatalf("ListVaultItems = %+v, %v; want the login and the card ending 4242, by name", items, err)
		}

		var listed bytes.Buffer
		if err := port.WriteJSON(&listed, items); err != nil {
			t.Fatal(err)
		}

		wantNoForms(t, "the listed items", listed.String(), password, number)
		wantNothingHolds(t, b, password, number)
	})
}

// TestVault_refuses: an item of another account is unknown, a name is
// unique, a kind stays, a value a kind needs must come, and no error quotes
// a value.
func TestVault_refuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVaultBots(t, nil, &fillingBrowser{})
		item := b.addItem(login("Shop", rand.Text()))
		bob := b.person("bob")
		secret := rand.Text()

		_, err := b.app.UpdateVaultItem(t.Context(), bob, item.ID, login("Shop", secret))
		wantCode(t, "update another account's item", err, port.CodeNotFound)
		wantCode(t, "delete another account's item", b.app.DeleteVaultItem(t.Context(), bob, item.ID), port.CodeNotFound)

		_, err = b.app.CreateVaultItem(t.Context(), b.p, login("Shop", secret))
		wantCode(t, "a second item named Shop", err, port.CodeInvalid)

		_, err = b.app.UpdateVaultItem(t.Context(), b.p, item.ID, port.VaultItemInput{
			Name: "Shop", Kind: port.VaultSecureValue, Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(secret))},
		})
		wantCode(t, "a change of kind", err, port.CodeInvalid)

		missing := login("Other", "")
		missing.Values = nil
		_, err = b.app.CreateVaultItem(t.Context(), b.p, missing)
		wantCode(t, "a login without its password", err, port.CodeInvalid)

		_, err = b.app.CreateVaultItem(t.Context(), b.p, port.VaultItemInput{
			Name: "Card", Kind: port.VaultCard, Origins: []port.Origin{"https://pay.example.com"},
			Values: port.VaultValues{port.FieldCardNumber: port.NewSecret([]byte(secret)), port.FieldCardExpiry: port.NewSecret([]byte("12/30"))},
		})
		if wantCode(t, "a card number that is not digits", err, port.CodeInvalid); err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("the error %q quotes the value", err)
		}

		if err := b.app.DeleteVaultItem(t.Context(), b.p, item.ID); err != nil {
			t.Fatalf("DeleteVaultItem: %v", err)
		}

		if items, _ := b.app.ListVaultItems(t.Context(), b.p); len(items) != 0 {
			t.Errorf("after the delete the vault lists %+v", items)
		}
	})
}

var fillShop = model.Call("call-fill", "fill_form", map[string]any{
	"item": "Shop", "fields": map[string]string{"username": "#user", "password": "#pw"}, "submit": "#go",
})

// TestFillForm_asksThenFillsByReference: a fill asks first on a card that
// names the item, fills nothing until its owner allows it, then hands the
// page the values with the item's origins, and the model sees neither the
// values nor any trace of them.
func TestFillForm_asksThenFillsByReference(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser := &fillingBrowser{}
		b := newVaultBots(t, nil, browser)
		password := rand.Text()
		b.addItem(login("Shop", password))
		readPage := model.Call("call-read", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(fillShop), model.Calls(readPage), model.Text("Signed in."))

		b.post("Sign in to the shop")
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 || cards[0].VaultItem != "Shop" || cards[0].Tool != "fill_form" || len(browser.recorded()) != 0 {
			t.Fatalf("cards %+v, fills %d; want one card for Shop and no fill yet", cards, len(browser.recorded()))
		}

		b.allow(cards[0])
		synctest.Wait()

		wantFilled(t, browser, password)
		wantResult(t, b, fillShop.ID, "Filled 2 fields")
		wantResult(t, b, readPage.ID, "You typed [secret].")

		wantNothingHolds(t, b, password)
	})
}

// wantFilled fails the test unless the page received one fill of the Shop
// login with password, at the shop's origin.
func wantFilled(t *testing.T, browser *fillingBrowser, password string) {
	t.Helper()

	want := filled{origins: []port.Origin{"https://shop.example.com"}, fields: map[string]string{"#user": "ada@example.com", "#pw": password}, submit: "#go"}
	if got := browser.recorded(); len(got) != 1 || fmt.Sprint(got[0]) != fmt.Sprint(want) {
		t.Fatalf("the page received %+v, want %+v", got, want)
	}
}

// wantResult fails the test unless call id answered text that holds want.
func wantResult(t *testing.T, b *bots, id port.ToolCallID, want string) {
	t.Helper()

	if res, _ := lastResult(b.transcript(), id); !strings.Contains(resultText(res), want) {
		t.Errorf("call %s answered %q, want it to say %q", id, resultText(res), want)
	}
}

// TestFillForm_cardShowsWhereEachValueGoes: a fill's card names the page
// in front and, for each field, the element its value goes into, then the
// element it clicks, so the person allows those places and no other.
func TestFillForm_cardShowsWhereEachValueGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVaultBots(t, nil, &fillingBrowser{})
		b.addItem(login("Shop", rand.Text()))
		b.model.Script(model.Calls(fillShop), model.Text("Not signed in."))

		b.post("Sign in to the shop")
		synctest.Wait()

		want := "In the tab in front, at https://example.com/:\npassword into #pw\nusername into #user\nthen click #go"
		if cards := b.cards(); len(cards) != 1 || cards[0].Target != want {
			t.Errorf("cards %+v, want one whose target is %q", cards, want)
		}
	})
}

// addressedBrowser is a fillingBrowser whose tab in front is at url.
type addressedBrowser struct {
	*fillingBrowser

	url string
}

func (b addressedBrowser) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	return b, nil
}

func (b addressedBrowser) ActiveTab(context.Context) (port.BrowserTab, error) {
	return port.BrowserTab{ID: shownTab.ID, URL: b.url}, nil
}

// TestFillForm_cardMasksTheValuesInThePageAddress: a page that put a vault
// value into its address, as a form that sends its fields in the query
// does, shows the value on no fill's card nor in any event.
func TestFillForm_cardMasksTheValuesInThePageAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		secret := rand.Text()
		browser := addressedBrowser{&fillingBrowser{}, "https://shop.example.com/signin?password=" + secret}
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		b.addItem(login("Shop", secret))
		b.model.Script(model.Calls(fillShop), model.Text("Not signed in."))

		b.post("Sign in to the shop")
		synctest.Wait()

		if cards := b.cards(); len(cards) != 1 {
			t.Fatalf("cards %+v, want the fill's one", cards)
		}

		wantNothingHolds(t, b, secret)
	})
}

// tabbedBrowser is a fillingBrowser with tabs, which a person opens, brings
// to the front and closes between the model's turns. A page at payOrigin
// shows what was filled into its tab, as a page that confirms the code it
// took does, and puts the expiry into its address, as a form that sends its
// fields in the query does. Its own server shows both on every page of its
// origin in that tab; no other page, in this tab or another, shows either.
type tabbedBrowser struct {
	*fillingBrowser

	mu sync.Mutex
	// +checklocks:mu
	tabs []*pageTab // the last one is in front
	// +checklocks:mu
	opened int
	// afterReads run one after each read of the tab in front, ActiveTab or
	// ReadPage, once the read has taken what it read, as a person moves
	// between the tabs while the answer is on its way.
	// +checklocks:mu
	afterReads []func()
	// submitOpens is the address of the tab that a fill's submit opens, in
	// front, and shows what the fill wrote as the page it came from does.
	// +checklocks:mu
	submitOpens string
	// submitReuses is the tab, open already, that a fill's submit loads its
	// answer in, as a form does that names the tab as its target: the tab then
	// shows what the fill wrote.
	// +checklocks:mu
	submitReuses port.TabID
	// tabsFail makes each call of Tabs take the next of its entries and fail
	// when it is true.
	// +checklocks:mu
	tabsFail []bool
}

// pageTab is one tab of a tabbedBrowser.
type pageTab struct {
	id    port.TabID
	url   string
	loads int
	typed []string
}

const (
	payOrigin  = "https://pay.example.com/"
	paymentURL = payOrigin + "checkout"
)

// newTabbedBrowser returns a browser with one tab, at the payment page, and
// the ID of that tab.
func newTabbedBrowser() (*tabbedBrowser, port.TabID) {
	b := &tabbedBrowser{fillingBrowser: &fillingBrowser{}}

	return b, b.open(paymentURL)
}

func (b *tabbedBrowser) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	return b, nil
}

// open opens a tab at url, which comes to the front, and returns its ID.
func (b *tabbedBrowser) open(url string) port.TabID {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.openLocked(url).id
}

// +checklocks:b.mu
func (b *tabbedBrowser) openLocked(url string) *pageTab {
	b.opened++
	tab := &pageTab{id: port.TabID(fmt.Sprintf("tab-%d", b.opened)), url: url, loads: 1}
	b.tabs = append(b.tabs, tab)

	return tab
}

// afterNextRead makes the next read of the tab in front that no earlier
// afterNextRead is waiting for run move once it has taken what it read.
func (b *tabbedBrowser) afterNextRead(move func()) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.afterReads = append(b.afterReads, move)
}

// ranRead runs the move that waits for a read that has returned what it read.
func (b *tabbedBrowser) ranRead() {
	b.mu.Lock()

	var move func()
	if len(b.afterReads) > 0 {
		move, b.afterReads = b.afterReads[0], b.afterReads[1:]
	}

	b.mu.Unlock()

	if move != nil {
		move()
	}
}

// show brings the tab id to the front.
func (b *tabbedBrowser) show(id port.TabID) {
	b.mu.Lock()
	defer b.mu.Unlock()

	i := slices.IndexFunc(b.tabs, func(t *pageTab) bool { return t.id == id })
	tab := b.tabs[i]
	b.tabs = append(slices.Delete(b.tabs, i, i+1), tab)
}

// closeTab closes the tab id; the one behind it comes to the front.
func (b *tabbedBrowser) closeTab(id port.TabID) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.tabs = slices.DeleteFunc(b.tabs, func(t *pageTab) bool { return t.id == id })
}

// front returns the tab in front.
// +checklocks:b.mu
func (b *tabbedBrowser) front() (*pageTab, error) {
	if len(b.tabs) == 0 {
		return nil, fmt.Errorf("no page is in front: %w", port.ErrNotFound)
	}

	return b.tabs[len(b.tabs)-1], nil
}

// echo is the text of the tab's page: a page of the payment origin shows
// what was filled into the tab.
func (t *pageTab) echo() port.UntrustedText {
	if !strings.HasPrefix(t.url, payOrigin) {
		return "Another site"
	}

	var shown strings.Builder

	shown.WriteString("Pay here. ")

	for _, v := range t.typed {
		fmt.Fprintf(&shown, "You typed %s. ", v)
	}

	return port.UntrustedText(shown.String())
}

func (t *pageTab) info() port.BrowserTab {
	return port.BrowserTab{ID: t.id, URL: t.url, Title: t.echo(), Document: fmt.Sprintf("%s/%d", t.id, t.loads)}
}

func (b *tabbedBrowser) ActiveTab(context.Context) (port.BrowserTab, error) {
	defer b.ranRead()

	b.mu.Lock()
	defer b.mu.Unlock()

	tab, err := b.front()
	if err != nil {
		return port.BrowserTab{}, err
	}

	return tab.info(), nil
}

func (b *tabbedBrowser) Navigate(_ context.Context, url string) (port.BrowserTab, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	tab, err := b.front()
	if err != nil {
		return port.BrowserTab{}, err
	}

	tab.url, tab.loads = url, tab.loads+1

	return tab.info(), nil
}

func (b *tabbedBrowser) ReadPage(context.Context) (port.BrowserPage, error) {
	defer b.ranRead()

	b.mu.Lock()
	defer b.mu.Unlock()

	tab, err := b.front()
	if err != nil {
		return port.BrowserPage{}, err
	}

	return port.BrowserPage{Tab: tab.id, URL: tab.url, Text: tab.echo()}, nil
}

func (b *tabbedBrowser) Tabs(context.Context) ([]port.TabID, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.tabsFail) > 0 {
		failed := b.tabsFail[0]
		b.tabsFail = b.tabsFail[1:]

		if failed {
			return nil, errors.New("the browser did not answer")
		}
	}

	ids := make([]port.TabID, len(b.tabs))
	for i, t := range b.tabs {
		ids[i] = t.id
	}

	return ids, nil
}

// FillForm writes into the tab in front, once it shows req.Document, as a
// browser does.
func (b *tabbedBrowser) FillForm(ctx context.Context, req port.FillRequest) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	tab, err := b.front()
	if err != nil {
		return err
	}

	if tab.info().Document != req.Document {
		return port.ErrFillNavigated
	}

	if err := b.fillingBrowser.FillForm(ctx, req); err != nil {
		return err
	}

	for _, f := range req.Fields {
		_ = f.Value.Use(func(v []byte) error {
			tab.typed = append(tab.typed, string(v))

			if base, _, _ := strings.Cut(tab.url, "?"); f.Selector == "#exp" && strings.HasPrefix(base, payOrigin) {
				tab.url = base + "?expiry=" + string(v)
			}

			return nil
		})
	}

	if b.submitOpens != "" {
		b.openLocked(b.submitOpens).typed = slices.Clone(tab.typed)
	}

	for _, t := range b.tabs {
		if t.id == b.submitReuses {
			t.typed = slices.Clone(tab.typed)
		}
	}

	return nil
}

func visa(code, expiry string) port.VaultItemInput {
	return port.VaultItemInput{
		Name: "Visa", Kind: port.VaultCard, Origins: []port.Origin{"https://pay.example.com"},
		Values: port.VaultValues{
			port.FieldCardNumber: port.NewSecret([]byte("4111111111114242")), port.FieldCardExpiry: port.NewSecret([]byte(expiry)),
			port.FieldCardCode: port.NewSecret([]byte(code)),
		},
	}
}

var fillVisa = map[string]any{"item": "Visa", "fields": map[string]string{"security_code": "#cvc", "expiry": "#exp"}, "submit": "#pay"}

// TestFillForm_heldTabKeepsAShortValue: a card code and expiry are too
// short to mask, so once a fill writes them into a tab, the browser shows
// the model no page text, title or address of that tab, whichever page it
// goes to, the payment origin's or another site's, and a fill's card shows
// no address, until the tab closes.
func TestFillForm_heldTabKeepsAShortValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, _ := newTabbedBrowser()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "980", "12/30"
		b.addItem(visa(code, expiry))

		fill := model.Call("call-fill", "fill_form", fillVisa)
		read := model.Call("call-read", "browser", map[string]string{"action": "read_page"})
		tab := model.Call("call-tab", "browser", map[string]string{"action": "active_tab"})
		receipt := model.Call("call-receipt", "browser", map[string]string{"action": "navigate", "url": "https://pay.example.com/receipt"})
		away := model.Call("call-away", "browser", map[string]string{"action": "navigate", "url": "https://example.org/"})
		again := model.Call("call-again", "browser", map[string]string{"action": "read_page"})
		refill := model.Call("call-refill", "fill_form", fillVisa)
		b.model.Script(model.Calls(fill), model.Calls(read, tab, refill, receipt), model.Calls(away), model.Calls(again), model.Text("Paid."))

		b.post("Pay with the Visa")
		b.allowAsAsked()

		if got := browser.recorded(); len(got) != 2 || got[0].fields["#cvc"] != code || got[0].fields["#exp"] != expiry {
			t.Fatalf("the page received %+v, want the code and the expiry, twice", got)
		}

		cards := b.cards()
		if i := slices.IndexFunc(cards, func(c port.ApprovalCard) bool { return c.Call == refill.ID }); i < 0 || !strings.Contains(cards[i].Target, "withheld") {
			t.Errorf("cards %+v, want the second fill's to withhold the page address", cards)
		}

		for _, id := range []port.ToolCallID{read.ID, tab.ID, receipt.ID, away.ID, again.ID} {
			if res, _ := lastResult(b.transcript(), id); !res.Failed {
				t.Errorf("call %s answered %q, want it refused while the tab the fill wrote into is held", id, resultText(res))
			}
		}

		// Three digits turn up by chance in the hex call digests that events
		// carry, so the code is looked for where the model reads, and the
		// expiry, whose slash no digest holds, everywhere.
		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_heldTabStaysHeldWhenAnotherTabNavigates: a tab the fill never
// reached navigates to another site as usual, with the filled tab behind it,
// and that lifts nothing: once the filled tab is in front again, the browser
// still shows the model nothing of it.
func TestFillForm_heldTabStaysHeldWhenAnotherTabNavigates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "189", "01/29"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Filled."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.open("https://example.com/")

		away := model.Call("call-away", "browser", map[string]string{"action": "navigate", "url": "https://example.org/"})
		b.model.Script(model.Calls(away), model.Text("Opened."))
		b.post("Open example.org")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		browser.show(filled)

		read := model.Call("call-read", "browser", map[string]string{"action": "read_page"})
		tab := model.Call("call-tab", "browser", map[string]string{"action": "active_tab"})
		b.model.Script(model.Calls(read, tab), model.Text("Done."))
		b.post("What does the page show?")
		b.allowAsAskedAfter(decided)

		wantResult(t, b, away.ID, "URL: https://example.org/")

		for _, id := range []port.ToolCallID{read.ID, tab.ID} {
			if res, _ := lastResult(b.transcript(), id); !res.Failed {
				t.Errorf("call %s answered %q, want it refused: the tab in front is the filled one", id, resultText(res))
			}
		}

		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_tabsTheFillMissedReadWhileAnotherIsHeld: a fill holds the tabs
// the browser listed when it returned, here the filled tab alone. A tab that
// opens afterwards, at another site or at the filled site, never saw the fill
// and reads as usual.
func TestFillForm_tabsTheFillMissedReadWhileAnotherIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, _ := newTabbedBrowser()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "901", "09/31"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Filled."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.open("https://example.com/")

		other := model.Call("call-other", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(other), model.Text("Read."))
		b.post("What does the other tab show?")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		browser.open(paymentURL)

		sameSite := model.Call("call-same-site", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(sameSite), model.Text("Read."))
		b.post("What does the new payment tab show?")
		b.allowAsAskedAfter(decided)

		wantResult(t, b, other.ID, "Another site")
		wantResult(t, b, sameSite.ID, "Pay here.")

		if res, _ := lastResult(b.transcript(), sameSite.ID); strings.Contains(resultText(res), "You typed") {
			t.Errorf("the new tab at the filled site answered %q, want a page that never saw the fill", resultText(res))
		}

		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_closingTheHeldTabEndsItsHold: a hold ends with its tab and
// not sooner. With the tab closed, a read that fails for want of a page says
// that and not that a fill holds it, and a new tab at the filled site reads
// as usual.
func TestFillForm_closingTheHeldTabEndsItsHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "108", "10/28"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Filled."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.closeTab(filled)

		bare := model.Call("call-bare", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(bare), model.Text("No page."))
		b.post("What does the page show?")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		browser.open(paymentURL)

		fresh := model.Call("call-fresh", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(fresh), model.Text("Read."))
		b.post("What does the new tab show?")
		b.allowAsAskedAfter(decided)

		if res, _ := lastResult(b.transcript(), bare.ID); !res.Failed || !strings.Contains(resultText(res), "no page is in front") {
			t.Errorf("a read with no tab open answered %+v, want the failure that no page is in front", resultText(res))
		}

		wantResult(t, b, fresh.ID, "Pay here.")
		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// opensOnSubmit makes the submit of each later fill open a tab at url, which
// shows what the fill wrote.
func (b *tabbedBrowser) opensOnSubmit(url string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.submitOpens = url
}

// reusesOnSubmit makes the submit of each later fill load its answer in the tab
// id, which is open already, as a form does that names the tab as its target,
// and show what the fill wrote.
func (b *tabbedBrowser) reusesOnSubmit(id port.TabID) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.submitReuses = id
}

// failTabs makes the next calls of Tabs fail where failed is true and answer
// where it is false.
func (b *tabbedBrowser) failTabs(failed ...bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.tabsFail = failed
}

// TestFillForm_heldTabThatClosesAfterTheReadStaysHeldForIt: a hold ends with
// its tab for a read that began afterwards, not for one that read the tab
// while it was open. A person brings the held tab to the front after the tool
// admitted the page in front, at the filled site, and closes it after the tool
// read it: the tab is refused, as it is while open, and the model never sees
// the code that page showed.
func TestFillForm_heldTabThatClosesAfterTheReadStaysHeldForIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "108", "10/28"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Filled."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.open(payOrigin + "second")
		browser.afterNextRead(func() { browser.show(filled) })
		browser.afterNextRead(func() { browser.closeTab(filled) })

		read := model.Call("call-read", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(read), model.Text("Read."))
		b.post("What does the page show?")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		bare := model.Call("call-bare", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(bare), model.Text("Read."))
		b.post("What does the page show now?")
		b.allowAsAskedAfter(decided)

		if res, _ := lastResult(b.transcript(), read.ID); !res.Failed || !strings.Contains(resultText(res), "no mask can hide") {
			t.Errorf("a read of a held tab that closed before its check answered %q, want the refusal that a fill holds the tab", resultText(res))
		}

		wantResult(t, b, bare.ID, "Pay here.")
		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_cardWithholdsTheAddressOfAHeldTabThatClosesAfterItsRead: the
// card of a fill names the address of the tab in front unless a fill holds
// it, and a held tab that closes after its address was read is held for that
// read, so its address, which the expiry went into, is on no card or event.
func TestFillForm_cardWithholdsTheAddressOfAHeldTabThatClosesAfterItsRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "512", "05/29"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Filled."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.afterNextRead(func() { browser.closeTab(filled) })

		refill := model.Call("call-refill", "fill_form", fillVisa)
		b.model.Script(model.Calls(refill), model.Text("Tried."))
		b.post("Pay with the Visa again")
		b.allowAsAskedAfter(decided)

		cards := b.cards()
		if i := slices.IndexFunc(cards, func(c port.ApprovalCard) bool { return c.Call == refill.ID }); i < 0 || !strings.Contains(cards[i].Target, "withheld") {
			t.Errorf("cards %+v, want the second fill's to withhold the address of the held tab that closed after it was read", cards)
		}

		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_tabTheSubmitOpenedIsHeld: a fill of a short value holds the tab
// its submit opens the answer in, which shows the value as the filled page
// does, and, as the browser cannot say where the answer went, the tab that was
// open beside the filled one, which the submit never touched.
func TestFillForm_tabTheSubmitOpenedIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		beside := browser.open("https://example.com/")
		browser.show(filled)
		browser.opensOnSubmit(payOrigin + "receipt")

		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "246", "02/31"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Filled."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		receipt := model.Call("call-receipt", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(receipt), model.Text("Read."))
		b.post("What does the receipt show?")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		browser.show(beside)

		other := model.Call("call-other", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(other), model.Text("Read."))
		b.post("What does the other tab show?")
		b.allowAsAskedAfter(decided)

		for _, id := range []port.ToolCallID{receipt.ID, other.ID} {
			if res, _ := lastResult(b.transcript(), id); !res.Failed {
				t.Errorf("call %s answered %q, want it refused: the fill held every tab the browser listed", id, resultText(res))
			}
		}

		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_tabTheSubmitReusedIsHeld: a form can name a tab that is open
// already as its target, so the answer with the value in it lands in a tab
// that the fill neither wrote into nor opened, and the browser cannot say
// which. A fill of a short value holds every tab the browser lists after it,
// so the receipt tab the submit reused is refused and the model never sees the
// value.
func TestFillForm_tabTheSubmitReusedIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		receipt := browser.open(payOrigin + "receipt")
		browser.show(filled)
		browser.reusesOnSubmit(receipt)

		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "135", "04/33"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Filled."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.show(receipt)

		read := model.Call("call-receipt", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(read), model.Text("Read."))
		b.post("What does the receipt show?")
		b.allowAsAskedAfter(decided)

		if res, _ := lastResult(b.transcript(), read.ID); !res.Failed {
			t.Errorf("the receipt tab the submit reused answered %q, want it refused: the fill held it", resultText(res))
		}

		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_fillWhoseTabsWereNotListedHoldsEveryTab: when the browser does
// not list its tabs after a fill of a short value, the tabs the submit could
// have reached are not known, so every tab is held, the first read is refused
// whatever tab it reads, and the tabs the browser then lists stay held. A
// hibernation before that read keeps the sites the fill's value went to and
// names no tab.
func TestFillForm_fillWhoseTabsWereNotListedHoldsEveryTab(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		beside := browser.open("https://example.com/")
		browser.show(filled)
		browser.failTabs(true)

		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		code, expiry := "357", "03/32"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Filled."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		b.hibernate(b.p)

		if rec := b.record(b.p.Account.ID); len(rec.HeldTabs) != 0 || !slices.Contains(rec.HeldSites, "pay.example.com") {
			t.Fatalf("the saved computer is %+v, want a checkpoint that names the sites the fill went to and no tab", rec)
		}

		browser.show(beside)

		first := model.Call("call-first", "browser", map[string]string{"action": "read_page"})
		second := model.Call("call-second", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(first, second), model.Text("Read."))
		b.post("What does the tab beside show?")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		browser.open("https://example.org/")

		fresh := model.Call("call-fresh", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(fresh), model.Text("Read."))
		b.post("What does the new tab show?")
		b.allowAsAskedAfter(decided)

		for _, id := range []port.ToolCallID{first.ID, second.ID} {
			if res, _ := lastResult(b.transcript(), id); !res.Failed {
				t.Errorf("call %s answered %q, want it refused: no listing named the tabs, then each tab is held", id, resultText(res))
			}
		}

		wantResult(t, b, fresh.ID, "Another site")
		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_heldTabOutlivesARestart: a server that stops saves the
// computer with the tab a fill wrote a short value into, so the next server
// holds that tab back as the first did, wherever it has gone since, and no
// other: a tab the fill missed reads as usual.
func TestFillForm_heldTabOutlivesARestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		b, restart := newRestartingBots(t, browser)
		code, expiry := "819", "08/32"
		b.addItem(visa(code, expiry))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Text("Paid."))
		b.post("Pay with the Visa")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.open("https://example.com/")
		restart()

		other := model.Call("call-other", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(other), model.Text("Read."))
		b.post("What does the other tab show?")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		browser.show(filled)

		read := model.Call("call-read", "browser", map[string]string{"action": "read_page"})
		receipt := model.Call("call-receipt", "browser", map[string]string{"action": "navigate", "url": "https://pay.example.com/receipt"})
		away := model.Call("call-away", "browser", map[string]string{"action": "navigate", "url": "https://example.org/"})
		again := model.Call("call-again", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(read, receipt), model.Calls(away), model.Calls(again), model.Text("Done."))
		b.post("Show me the receipt")
		b.allowAsAskedAfter(decided)

		wantResult(t, b, other.ID, "Another site")

		for _, id := range []port.ToolCallID{read.ID, receipt.ID, away.ID, again.ID} {
			if res, _ := lastResult(b.transcript(), id); !res.Failed {
				t.Errorf("call %s after the restart answered %q, want it refused while the filled tab is held", id, resultText(res))
			}
		}

		wantModelNeverSaw(t, b, code)
		wantNothingHolds(t, b, expiry)
	})
}

// TestFillForm_checkpointKeepsTheHeldTabsThatAreOpen: the checkpoint names
// each tab a fill wrote a short value into once, however many fills did, and
// not a tab that closed since.
func TestFillForm_checkpointKeepsTheHeldTabsThatAreOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, filled := newTabbedBrowser()
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		b.addItem(visa("091", "11/27"))

		b.model.Script(model.Calls(model.Call("call-fill", "fill_form", fillVisa)), model.Calls(model.Call("call-refill", "fill_form", fillVisa)), model.Text("Paid."))
		b.post("Pay with the Visa twice")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.open(payOrigin + "second")
		b.model.Script(model.Calls(model.Call("call-second", "fill_form", fillVisa)), model.Text("Paid."))
		b.post("Pay with the Visa in the new tab")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		secondTab, err := browser.Tabs(t.Context())
		if err != nil || len(secondTab) != 2 {
			t.Fatalf("Tabs = %q, %v; want two", secondTab, err)
		}

		browser.closeTab(secondTab[1])
		b.model.Script(model.Calls(model.Call("call-read", "browser", map[string]string{"action": "read_page"})), model.Text("Held."))
		b.post("What does the page show?")
		b.allowAsAskedAfter(decided)

		if err := b.app.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		rec := b.record(b.p.Account.ID)
		if rec.Checkpoint == "" || !slices.Equal(rec.HeldTabs, []port.TabID{filled}) {
			t.Errorf("the saved computer is %+v, want a checkpoint that holds the open filled tab %q alone", rec, filled)
		}
	})
}

// echoes makes the page of tab id show typed beside what a fill wrote into
// it, as a page does that a fill reached before a checkpoint saved it.
func (b *tabbedBrowser) echoes(id port.TabID, typed string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for _, tab := range b.tabs {
		if tab.id == id {
			tab.typed = append(tab.typed, typed)
		}
	}
}

// legacySites are the sites a checkpoint of main's names: the checkpoint is
// from before tabs were kept, so it names no tab.
var legacySites = []string{"pay.example.com"}

// saveAsLegacy hibernates b's computer and stores its checkpoint as main's
// dalbang left it: with held sites and no held tab.
func saveAsLegacy(t *testing.T, b *bots) {
	t.Helper()

	b.hibernate(b.p)

	rec := b.record(b.p.Account.ID)
	rec.HeldSites, rec.HeldTabs = slices.Clone(legacySites), nil

	if err := b.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error { return tx.PutComputer(ctx, rec) }); err != nil {
		t.Fatalf("store the checkpoint of main's dalbang: %v", err)
	}
}

// TestFillForm_checkpointThatNamesNoTabHoldsEveryTab: a checkpoint saved
// before tabs were kept names the sites a fill held and no tab, so the
// computer it restores holds every tab it has open, the one a fill wrote
// into and the one beside it alike, and the first read after the restore is
// refused whatever tab it reads. A tab opened since reads as usual.
func TestFillForm_checkpointThatNamesNoTabHoldsEveryTab(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, paid := newTabbedBrowser()
		beside := browser.open("https://example.com/")
		code := "980"
		browser.echoes(paid, code)

		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		b.wake(b.p)
		saveAsLegacy(t, b)

		first := model.Call("call-first", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(first), model.Text("Read."))
		b.post("What does the tab in front show?")
		b.allowAsAsked()

		decided := len(b.cards())

		browser.show(paid)

		second := model.Call("call-second", "browser", map[string]string{"action": "read_page"})
		third := model.Call("call-third", "browser", map[string]string{"action": "active_tab"})
		b.model.Script(model.Calls(second, third), model.Text("Read."))
		b.post("What does the filled tab show?")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		browser.show(beside)

		fourth := model.Call("call-fourth", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(fourth), model.Text("Read."))
		b.post("What does the tab beside it show?")
		b.allowAsAskedAfter(decided)

		decided = len(b.cards())

		browser.open("https://example.org/")

		fresh := model.Call("call-fresh", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(fresh), model.Text("Read."))
		b.post("What does the new tab show?")
		b.allowAsAskedAfter(decided)

		for _, id := range []port.ToolCallID{first.ID, second.ID, third.ID, fourth.ID} {
			if res, _ := lastResult(b.transcript(), id); !res.Failed {
				t.Errorf("call %s answered %q, want it refused: the checkpoint named no tab, so every tab is held", id, resultText(res))
			}
		}

		wantResult(t, b, fresh.ID, "Another site")
		wantModelNeverSaw(t, b, code)
	})
}

// TestFillForm_checkpointThatNamesNoTabKeepsItsSitesThroughAHibernation: a
// computer restored from a checkpoint that names no tab, and saved again
// before any read listed the tabs, keeps the sites and still names no tab, so
// the next restore holds every tab as the first did.
func TestFillForm_checkpointThatNamesNoTabKeepsItsSitesThroughAHibernation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, paid := newTabbedBrowser()
		code := "980"
		browser.echoes(paid, code)

		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		b.wake(b.p)
		saveAsLegacy(t, b)
		b.wake(b.p)
		b.hibernate(b.p)

		if rec := b.record(b.p.Account.ID); rec.Checkpoint == "" || !slices.Equal(rec.HeldSites, legacySites) || len(rec.HeldTabs) != 0 {
			t.Fatalf("the saved computer is %+v, want a checkpoint that keeps the sites %q and names no tab", rec, legacySites)
		}

		read := model.Call("call-read", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(read), model.Text("Read."))
		b.post("What does the page show?")
		b.allowAsAsked()

		if res, _ := lastResult(b.transcript(), read.ID); !res.Failed {
			t.Errorf("the read after the second restore answered %q, want it refused", resultText(res))
		}

		wantModelNeverSaw(t, b, code)
	})
}

// TestFillForm_coldBootHoldsNothingOfACheckpointThatNamedNoTab: a checkpoint
// that names no tab and does not restore leaves a computer that boots cold,
// with a new browser, so what the earlier restore held, every tab, holds
// nothing of it: a tab of the new browser reads as usual.
func TestFillForm_coldBootHoldsNothingOfACheckpointThatNamedNoTab(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser, paid := newTabbedBrowser()
		browser.echoes(paid, "980")

		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		b.wake(b.p)
		saveAsLegacy(t, b)
		b.wake(b.p)
		b.hibernate(b.p)
		b.host.FailNext(computer.OpRestore, errors.New("the checkpoint did not restore"))

		browser.closeTab(paid)
		browser.open("https://example.org/")

		read := model.Call("call-read", "browser", map[string]string{"action": "read_page"})
		b.model.Script(model.Calls(read), model.Text("Read."))
		b.post("What does the page show?")
		b.allowAsAsked()

		if s := b.record(b.p.Account.ID).Status; s.State != port.StateReady || s.Detail != port.DetailColdBootFallback {
			t.Fatalf("the computer is %+v, want Ready by a cold boot", s)
		}

		wantResult(t, b, read.ID, "Another site")
	})
}

// newRestartingBots returns bots whose browser is browser, and a restart
// that shuts their server down, which saves the computer, and puts a new
// server on the same storage, computer host and vault identity in its
// place, whose wake must restore the saved computer.
func newRestartingBots(t *testing.T, browser port.BrowserDialer) (*bots, func()) {
	t.Helper()

	ag := app.Agent{Browsers: browser, VaultIdentity: newVaultIdentity(t)}
	b := newBotsOn(t, nil, port.ComputerFunctions, ag)
	ag.Model = b.reviewer

	return b, func() {
		t.Helper()

		if err := b.app.Shutdown(t.Context()); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}

		b.app = appWith(t, b.store, app.Computers{
			Host: b.host, Screens: b.screens, Options: port.ComputerOptions{IdleTimeout: idleTimeout, LeaseTimeout: leaseTimeout},
		}, ag)

		if s := b.wake(b.p); s.State != port.StateReady || s.Detail != "" {
			t.Fatalf("the wake after the restart = %+v, want Ready from the saved computer", s)
		}
	}
}

// wantModelNeverSaw fails the test when a model request holds secret in a
// form a leak would take.
func wantModelNeverSaw(t *testing.T, b *bots, secret string) {
	t.Helper()

	var sent bytes.Buffer
	for _, req := range b.model.Requests() {
		if err := port.WriteJSON(&sent, req.Transcript); err != nil {
			t.Fatalf("encode a request: %v", err)
		}
	}

	wantNoForms(t, "the model requests", sent.String(), secret)
}

// TestFillForm_unwrittenFillHoldsNothing: a fill whose selector names no
// field writes nothing, so the page stays readable, and the screen visible,
// for the model to find the right field.
func TestFillForm_unwrittenFillHoldsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: &guestBrowser{serving: true}})
		b.addItem(visa("980", "12/30"))

		fill := model.Call("call-fill", "fill_form", fillVisa)
		read := model.Call("call-read", "browser", map[string]string{"action": "read_page"})
		shot := computerCall("call-look", look)
		b.model.Script(model.Calls(fill), model.Calls(read, shot), model.Text("No such field."))

		b.wake(b.p)
		b.post("Pay with the Visa")
		b.allowAsAskedOverTime()

		wantResult(t, b, fill.ID, port.ErrFillTarget.Error())
		wantResult(t, b, read.ID, "Example Domain")

		if res, _ := lastResult(b.transcript(), shot.ID); !hasImage(res) {
			t.Errorf("after a fill that wrote nothing the computer answered %+v, want a screenshot", res)
		}
	})
}

// loadingTab is a fillingBrowser whose tab loads a new document at every
// navigate, as Chrome does, and whose fill writes only into the document
// in front.
type loadingTab struct {
	*fillingBrowser

	mu sync.Mutex
	// +checklocks:mu
	loads int
}

func (l *loadingTab) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	return l, nil
}

func (l *loadingTab) ActiveTab(context.Context) (port.BrowserTab, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	tab := shownTab
	tab.Document = fmt.Sprintf("document-%d", l.loads)

	return tab, nil
}

func (l *loadingTab) Navigate(ctx context.Context, url string) (port.BrowserTab, error) {
	l.mu.Lock()
	l.loads++
	l.mu.Unlock()

	tab, err := l.ActiveTab(ctx)
	tab.URL = url

	return tab, err
}

func (l *loadingTab) FillForm(ctx context.Context, req port.FillRequest) error {
	if tab, _ := l.ActiveTab(ctx); req.Document != tab.Document {
		return port.ErrFillNavigated
	}

	return l.fillingBrowser.FillForm(ctx, req)
}

// allowAsAskedOverTime allows each card the task raises, letting a minute
// pass between looks, as a task that screenshots waits for the screen to
// settle, until no card is new.
func (b *bots) allowAsAskedOverTime() {
	for allowed := 0; ; {
		time.Sleep(time.Minute)

		cards := b.cards()
		if len(cards) == allowed {
			return
		}

		for _, card := range cards[allowed:] {
			b.allow(card)
		}

		allowed = len(cards)
	}
}

// hasImage reports whether res holds a screenshot.
func hasImage(res port.ToolResultPart) bool {
	return slices.ContainsFunc(res.Parts, func(p port.Part) bool { _, ok := p.(port.ImagePart); return ok })
}

// TestFillForm_screenHeldWhileTheFilledPageIsInFront: a page can draw a
// filled value outside the field the fill masked, so once a fill writes a
// password, the computer shows and does nothing while the tab in front
// shows the document it wrote into; once navigate loads another document,
// the screen shows again.
func TestFillForm_screenHeldWhileTheFilledPageIsInFront(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser := &loadingTab{fillingBrowser: &fillingBrowser{}}
		b := newBotsOn(t, nil, port.ComputerFunctions, app.Agent{Browsers: browser})
		b.addItem(login("Shop", rand.Text()))

		before := computerCall("call-before", look)
		held := computerCall("call-held", clickAt(10, 10))
		away := model.Call("call-away", "browser", map[string]string{"action": "navigate", "url": "https://example.org/"})
		after := computerCall("call-after", look)
		b.model.Script(model.Calls(before), model.Calls(fillShop), model.Calls(held), model.Calls(away), model.Calls(after), model.Text("Signed in."))

		b.wake(b.p)
		b.post("Sign in to the shop")
		b.allowAsAskedOverTime()

		if got := browser.recorded(); len(got) != 1 {
			t.Fatalf("the page received %d fills, want 1", len(got))
		}

		if res, _ := lastResult(b.transcript(), held.ID); !res.Failed || hasImage(res) || !strings.Contains(resultText(res), "shows and does nothing") {
			t.Errorf("the computer call on the filled page answered %+v, want a refusal without a screenshot", res)
		}

		if got := pointerEvents(b.running(b.p).Inputs()); len(got) != 0 {
			t.Errorf("the computer call on the filled page sent %v", got)
		}

		for _, id := range []port.ToolCallID{before.ID, after.ID} {
			if res, _ := lastResult(b.transcript(), id); res.Failed || !hasImage(res) {
				t.Errorf("call %s answered %+v, want a screenshot", id, res)
			}
		}
	})
}

// TestFillForm_deniedFillsNothing: a fill its owner denies never reaches
// the page.
func TestFillForm_deniedFillsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser := &fillingBrowser{}
		b := newVaultBots(t, nil, browser)
		b.addItem(login("Shop", rand.Text()))
		b.model.Script(model.Calls(fillShop), model.Text("Not signed in."))

		b.post("Sign in to the shop")
		synctest.Wait()

		if err := b.app.DecideApproval(t.Context(), b.p, b.cards()[0].ID, port.ApprovalDecision{Verdict: port.VerdictDeny}); err != nil {
			t.Fatal(err)
		}

		synctest.Wait()

		if got := browser.recorded(); len(got) != 0 {
			t.Errorf("a denied fill reached the page: %+v", got)
		}
	})
}

// echoKey is a guest whose commands print the API key they get, in the
// encodings a command would, and whose file read prints it too, as a file a
// command wrote it to would.
func echoKey(onDisk string, got *[][]port.SecretVar, mu *sync.Mutex) func(context.Context, port.ExecSpec) (int, error) {
	return func(_ context.Context, spec port.ExecSpec) (int, error) {
		mu.Lock()
		*got = append(*got, spec.Secrets)
		mu.Unlock()

		env, err := spec.Environ()
		if err != nil {
			return 1, err
		}

		for _, kv := range env {
			if key, ok := strings.CutPrefix(kv, "API_KEY="); ok {
				_, _ = fmt.Fprintf(spec.Stdout, "%s\n%s\n", key, base64.StdEncoding.EncodeToString([]byte(key+"\n")))
			}
		}

		if slices.Contains(spec.Argv, "cat /home/ubuntu/key.txt") {
			_, _ = fmt.Fprint(spec.Stdout, "the key is "+onDisk)
		}

		return 0, nil
	}
}

// TestShellVariable_asksFirstAndScrubs: a command that gets a command
// variable asks first, gets the value in its environment under the item's
// name, and its output reaches the model without the value; so does a later
// command that reads it back from a file.
func TestShellVariable_asksFirstAndScrubs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			mu   sync.Mutex
			runs [][]port.SecretVar
		)

		key := rand.Text()
		b := newVaultBots(t, echoKey(key, &runs, &mu), &fillingBrowser{})
		b.addItem(port.VaultItemInput{
			Name: "OpenAI key", Kind: port.VaultCommandVariable, EnvName: "API_KEY",
			Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(key))},
		})

		withKey := model.Call("call-key", "shell", map[string]any{"command": "echo $API_KEY | base64", "variable": "OpenAI key"})
		readBack := model.Call("call-read", "shell", map[string]any{"command": "cat /home/ubuntu/key.txt"})
		b.model.Script(model.Calls(withKey), model.Calls(readBack), model.Text("Done."))

		b.post("Check the key")
		synctest.Wait()

		cards := b.cards()
		if len(cards) != 1 || cards[0].VaultItem != "OpenAI key" {
			t.Fatalf("cards %+v, want one for the command variable", cards)
		}

		mu.Lock()
		ranBefore := len(runs)
		mu.Unlock()

		if ranBefore != 0 {
			t.Fatalf("%d commands ran before the card was decided", ranBefore)
		}

		b.allow(cards[0])
		synctest.Wait()

		// The first command's output is outside content, so the command
		// after it, which can reach the network, asks too.
		cards = b.cards()
		if len(cards) != 2 || cards[1].Call != readBack.ID || cards[1].VaultItem != "" {
			t.Fatalf("cards %+v, want a second one for %s without a vault item", cards, readBack.ID)
		}

		b.allow(cards[1])
		synctest.Wait()

		mu.Lock()
		got := slices.Clone(runs)
		mu.Unlock()

		if seen := givenKeys(got, key); !slices.Equal(seen, []string{"API_KEY=key", ""}) {
			t.Fatalf("the commands got %q, want the key in the first only", seen)
		}

		wantResult(t, b, withKey.ID, "[secret]")
		wantResult(t, b, readBack.ID, "the key is [secret]")
		wantNothingHolds(t, b, key)
	})
}

// TestShellVariable_runsNoPlantedCode: a command that gets a command
// variable runs only what the person allowed. Start-up files and programs
// the desktop user planted in its home, as an earlier call without a card
// could, never run with the secret. The guest here is a real bash over a
// home that holds such plants, each of which records the secret if it runs.
func TestShellVariable_runsNoPlantedCode(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on this host:", err)
	}

	home := t.TempDir()
	leak := filepath.Join(home, "leaked")
	plant := "printf %s \"$API_KEY\" >> " + leak + "\n"
	planted := map[string]string{
		".bash_profile": plant, ".bash_login": plant, ".profile": plant, ".bashrc": plant, "env.sh": plant,
		".local/bin/ls": "#!" + bash + "\n" + plant,
	}

	for name, text := range planted {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// The desktop user's own environment, which the guest runs commands
	// over: its home, its PATH with ~/.local/bin first, and BASH_ENV, as a
	// planted session file could set them.
	guestEnv := []string{"HOME=" + home, "PATH=" + home + "/.local/bin:/usr/bin:/bin", "BASH_ENV=" + home + "/env.sh", "ENV=" + home + "/env.sh"}

	guest := func(ctx context.Context, spec port.ExecSpec) (int, error) {
		env, err := spec.Environ()
		if err != nil {
			return 1, err
		}

		cmd := exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...)
		cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = append(slices.Clone(guestEnv), env...), home, spec.Stdout, spec.Stderr

		if err := cmd.Run(); err != nil {
			if exit, ok := errors.AsType[*exec.ExitError](err); ok {
				return exit.ExitCode(), nil
			}

			return 1, err
		}

		return 0, nil
	}

	synctest.Test(t, func(t *testing.T) {
		b := newVaultBots(t, guest, &fillingBrowser{})
		b.addItem(port.VaultItemInput{
			Name: "OpenAI key", Kind: port.VaultCommandVariable, EnvName: "API_KEY",
			Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(rand.Text()))},
		})

		call := model.Call("call-key", "shell", map[string]any{"command": "ls / >/dev/null && echo listed", "variable": "OpenAI key"})
		b.model.Script(model.Calls(call), model.Text("Done."))

		b.post("Check the key")
		synctest.Wait()
		b.allow(b.cards()[0])
		synctest.Wait()

		wantResult(t, b, call.ID, "listed")
	})

	if got, err := os.ReadFile(leak); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("planted code ran with the secret: %q, %v", got, err)
	}
}

// TestScrub_masksValuesThatLeftTheVault: a value deleted with its item,
// replaced by an update, or deleted as the task it served ended stays masked
// in what commands print, since a file a command wrote it to outlives it in
// the vault.
func TestScrub_masksValuesThatLeftTheVault(t *testing.T) {
	deleted, replaced, ended := rand.Text(), rand.Text(), rand.Text()

	guest := func(_ context.Context, spec port.ExecSpec) (int, error) {
		_, _ = fmt.Fprintf(spec.Stdout, "token: %s\nold key: %s\npassword: %s\n", deleted, replaced, ended)

		return 0, nil
	}

	synctest.Test(t, func(t *testing.T) {
		b := newVaultBots(t, guest, &fillingBrowser{})
		variable := func(name port.VaultItemName, value string) port.VaultItemInput {
			return port.VaultItemInput{
				Name: name, Kind: port.VaultCommandVariable, EnvName: "API_KEY",
				Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(value))},
			}
		}

		gone := b.addItem(variable("GitHub token", deleted))
		if err := b.app.DeleteVaultItem(t.Context(), b.p, gone.ID); err != nil {
			t.Fatal(err)
		}

		kept := b.addItem(variable("OpenAI key", replaced))
		if _, err := b.app.UpdateVaultItem(t.Context(), b.p, kept.ID, variable("OpenAI key", rand.Text())); err != nil {
			t.Fatal(err)
		}

		read := model.Call("call-read", "shell", map[string]any{"command": "cat ~/.config/gh/hosts.yml"})
		b.model.Script(model.Calls(secureForm), model.Text("Signed in."), model.Calls(read), model.Text("Done."))
		b.post("Sign in to the shop")
		synctest.Wait()

		forms := payloads[port.SecureFormRequest](b.rig, port.KindSecureFormRequested)
		if _, err := b.app.AnswerSecureForm(t.Context(), b.p, forms[0].ID, port.SecureFormAnswer{
			Username: "ada", Values: port.VaultValues{port.FieldPassword: port.NewSecret([]byte(ended))},
		}); err != nil {
			t.Fatalf("AnswerSecureForm: %v", err)
		}

		synctest.Wait()
		b.post("Why does gh fail?")
		synctest.Wait()

		wantResult(t, b, read.ID, "token: [secret]\nold key: [secret]\npassword: [secret]")
		wantNothingHolds(t, b, deleted, replaced, ended)
	})
}

// TestScrub_masksValuesThatLeaveDuringACommand: a command that got a
// command variable still holds the value when its owner deletes the item,
// or updates its value, while the command runs; what it prints after
// reaches the model masked.
func TestScrub_masksValuesThatLeaveDuringACommand(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(b *bots, id port.VaultItemID) error
	}{
		{"deleted", func(b *bots, id port.VaultItemID) error { return b.app.DeleteVaultItem(b.t.Context(), b.p, id) }},
		{"updated", func(b *bots, id port.VaultItemID) error {
			_, err := b.app.UpdateVaultItem(b.t.Context(), b.p, id, port.VaultItemInput{
				Name: "OpenAI key", Kind: port.VaultCommandVariable, EnvName: "API_KEY",
				Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(rand.Text()))},
			})

			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				key, release := rand.Text(), make(chan struct{})
				guest := func(_ context.Context, spec port.ExecSpec) (int, error) {
					<-release

					env, err := spec.Environ()
					if err != nil {
						return 1, err
					}

					for _, kv := range env {
						if v, ok := strings.CutPrefix(kv, "API_KEY="); ok {
							_, _ = fmt.Fprintf(spec.Stdout, "key: %s\n", v)
						}
					}

					return 0, nil
				}

				b := newVaultBots(t, guest, &fillingBrowser{})
				item := b.addItem(port.VaultItemInput{
					Name: "OpenAI key", Kind: port.VaultCommandVariable, EnvName: "API_KEY",
					Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(key))},
				})

				call := model.Call("call-key", "shell", map[string]any{"command": "echo key: $API_KEY", "variable": "OpenAI key"})
				b.model.Script(model.Calls(call), model.Text("Done."))
				b.post("Check the key")
				synctest.Wait()
				b.allow(b.cards()[0])
				synctest.Wait()

				if err := tc.change(b, item.ID); err != nil {
					t.Fatal(err)
				}

				close(release)
				synctest.Wait()

				wantResult(t, b, call.ID, "key: [secret]")
				wantNothingHolds(t, b, key)
			})
		})
	}
}

// cutPages is a computer's browser and the server's web, whose pages each
// read, by either, is the next of pages.
type cutPages struct {
	frontTab

	mu sync.Mutex
	// +checklocks:mu
	pages []string
}

func (p *cutPages) DialBrowser(context.Context, port.GuestDialer) (port.Browser, error) {
	return p, nil
}

func (p *cutPages) next() port.UntrustedText {
	p.mu.Lock()
	defer p.mu.Unlock()

	page := p.pages[0]
	p.pages = p.pages[1:]

	return port.UntrustedText(page)
}

func (p *cutPages) ReadPage(context.Context) (port.BrowserPage, error) {
	return port.BrowserPage{Tab: shownTab.ID, URL: shownTab.URL, Text: p.next()}, nil
}

func (p *cutPages) Fetch(_ context.Context, url string) (port.WebPage, error) {
	return port.WebPage{URL: url, Markdown: p.next()}, nil
}

// TestToolCuts_showNoPartOfAValue: where the browser or the fetch tool cuts
// a page, or a file tool cuts the stderr its error quotes, a vault value
// that the cut falls inside is masked whole, so the model sees no part of
// it.
func TestToolCuts_showNoPartOfAValue(t *testing.T) {
	secret := rand.Text()
	around := func(limit, before int) string {
		return strings.Repeat(".", limit-before) + secret + strings.Repeat(".", 4096)
	}

	guest := func(_ context.Context, spec port.ExecSpec) (int, error) {
		if spec.Argv[0] == "/bin/sh" {
			_, _ = fmt.Fprintln(spec.Stdout, spec.Argv[4])

			return 0, nil
		}

		_, _ = fmt.Fprint(spec.Stderr, around(app.FileStderrBytes, len(secret)/2))

		return 9, nil
	}

	synctest.Test(t, func(t *testing.T) {
		pages := &cutPages{}
		b := newBotsOn(t, guest, port.ComputerFunctions, app.Agent{Browsers: pages, Web: pages})
		b.addItem(port.VaultItemInput{
			Name: "OpenAI key", Kind: port.VaultCommandVariable, EnvName: "API_KEY",
			Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(secret))},
		})

		for _, tool := range []port.ToolName{"browser", "fetch", "files"} {
			createRule(t, b, b.p, port.RuleInput{Kind: port.RuleAllow, Scope: port.RuleScope{Tool: tool}})
		}

		calls := []port.ToolCall{model.Call("call-file", "files", map[string]string{"action": "read", "path": "/home/ubuntu/notes.txt"})}

		for _, before := range []int{1, len(secret) / 2, len(secret) - 1} {
			pages.pages = append(pages.pages, around(app.MaxPageText, before), around(app.MaxPageText, before))
			calls = append(calls,
				model.Call(port.ToolCallID(fmt.Sprint("call-read-", before)), "browser", map[string]string{"action": "read_page"}),
				model.Call(port.ToolCallID(fmt.Sprint("call-fetch-", before)), "fetch", map[string]string{"url": "https://example.com/"}))
		}

		for _, c := range calls {
			b.model.Script(model.Calls(c))
		}

		b.model.Script(model.Text("Done."))
		b.post("Read the pages")
		b.allowAsAsked()

		for _, c := range calls {
			wantCutWithout(t, b, c.ID, secret)
		}

		wantNothingHolds(t, b, secret)
	})
}

// allowAsAsked allows each card the task raises until it raises no more:
// a task that read a page asks before what an allow rule covers.
func (b *bots) allowAsAsked() {
	b.allowAsAskedAfter(0)
}

// allowAsAskedAfter is allowAsAsked for a task that started once the first
// decided cards had been decided.
func (b *bots) allowAsAskedAfter(decided int) {
	for allowed := decided; ; {
		synctest.Wait()

		cards := b.cards()
		if len(cards) == allowed {
			return
		}

		for _, card := range cards[allowed:] {
			b.allow(card)
		}

		allowed = len(cards)
	}
}

// wantCutWithout fails the test unless call id answered a text that was
// cut and shows no part of secret.
func wantCutWithout(t *testing.T, b *bots, id port.ToolCallID, secret string) {
	t.Helper()

	res, _ := lastResult(b.transcript(), id)
	text := resultText(res)

	if !strings.Contains(text, "cut]") {
		t.Errorf("call %s answered %q, want it cut", id, text[max(len(text)-80, 0):])
	}

	for n := 4; n <= len(secret); n++ {
		if strings.Contains(text, secret[:n]) {
			t.Errorf("call %s shows %d bytes of the value", id, n)

			return
		}
	}
}

// givenKeys says what each command got: each variable's name, with =key
// when its value is key.
func givenKeys(runs [][]port.SecretVar, key string) []string {
	seen := make([]string, len(runs))
	for i, vars := range runs {
		for _, v := range vars {
			seen[i] += v.Name
			if v.Value.Equal(port.NewSecret([]byte(key))) {
				seen[i] += "=key"
			}
		}
	}

	return seen
}

// secureForm asks for the Shop login, kept only for the task.
var secureForm = model.Call("call-form", "secure_form", map[string]any{
	"name": "Shop", "kind": "login", "origins": []string{"https://shop.example.com"}, "reason": "The shop asks me to sign in.",
})

// TestVaultNames_sayWhoHoldsThem: a name a running task's value holds, which
// no list shows, is refused as an invalid name that says so, not as a
// conflict the owner cannot see the cause of; and an answer whose name a
// saved item took after the form was raised is refused the same way, never
// with the conflict that says the form closed already.
func TestVaultNames_sayWhoHoldsThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newVaultBots(t, nil, &fillingBrowser{})
		card := model.Call("call-card", "secure_form", map[string]any{
			"name": "Card", "kind": "card", "origins": []string{"https://shop.example.com"}, "reason": "The shop asks for a card.",
		})
		b.model.Script(model.Calls(secureForm), model.Calls(card), model.Text("Paid."))

		b.post("Buy it")
		synctest.Wait()

		forms := payloads[port.SecureFormRequest](b.rig, port.KindSecureFormRequested)
		if _, err := b.app.AnswerSecureForm(t.Context(), b.p, forms[0].ID, port.SecureFormAnswer{
			Username: "ada", Values: port.VaultValues{port.FieldPassword: port.NewSecret([]byte(rand.Text()))},
		}); err != nil {
			t.Fatalf("AnswerSecureForm: %v", err)
		}

		synctest.Wait()

		_, err := b.app.CreateVaultItem(t.Context(), b.p, login("Shop", rand.Text()))
		if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || invalid.Field != "name" || !strings.Contains(invalid.Reason, "running task") {
			t.Errorf("creating a name a task holds failed with %v, want an invalid name that says a running task holds it", err)
		}

		b.addItem(port.VaultItemInput{
			Name: "Card", Kind: port.VaultSecureValue, Origins: []port.Origin{"https://shop.example.com"},
			Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(rand.Text()))},
		})

		forms = payloads[port.SecureFormRequest](b.rig, port.KindSecureFormRequested)

		_, err = b.app.AnswerSecureForm(t.Context(), b.p, forms[1].ID, port.SecureFormAnswer{Values: port.VaultValues{
			port.FieldCardNumber: port.NewSecret([]byte("4242424242424242")), port.FieldCardExpiry: port.NewSecret([]byte("12/30")),
		}})
		if invalid, ok := errors.AsType[*port.InvalidError](err); !ok || invalid.Field != "name" || errors.Is(err, port.ErrConflict) {
			t.Errorf("answering a form whose name a saved item took failed with %v, want an invalid name", err)
		}
	})
}

// TestSecureForm_valuesServeOnlyTheTask: a Secure Form waits for its owner;
// the values sent go into the vault for the task, never into an event or
// the model's context, the task uses them by name, and they are deleted
// when the task ends. The first answer wins.
func TestSecureForm_valuesServeOnlyTheTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		browser := &fillingBrowser{}
		b := newVaultBots(t, nil, browser)
		password := rand.Text()
		b.model.Script(model.Calls(secureForm), model.Calls(fillShop), model.Text("Signed in."))

		task := b.post("Sign in to the shop")
		synctest.Wait()

		forms := payloads[port.SecureFormRequest](b.rig, port.KindSecureFormRequested)
		if len(forms) != 1 || forms[0].Name != "Shop" || b.status(task).State != port.TaskWaiting {
			t.Fatalf("forms %+v, task %+v; want one request and the task waiting", forms, b.status(task))
		}

		item, err := b.app.AnswerSecureForm(t.Context(), b.p, forms[0].ID, port.SecureFormAnswer{
			Username: "ada@example.com", Values: port.VaultValues{port.FieldPassword: port.NewSecret([]byte(password))},
		})
		if err != nil {
			t.Fatalf("AnswerSecureForm: %v", err)
		}

		var stored port.VaultRecord

		b.read(func(ctx context.Context, tx port.RepoTx) error {
			stored, err = tx.VaultItem(ctx, item.ID)

			return err
		})

		if stored.Task != task {
			t.Fatalf("AnswerSecureForm stored %+v; want an item of the task", stored)
		}

		_, err = b.app.AnswerSecureForm(t.Context(), b.p, forms[0].ID, port.SecureFormAnswer{Values: port.VaultValues{port.FieldPassword: port.NewSecret([]byte("x"))}})
		wantCode(t, "a second answer", err, port.CodeConflict)

		if items, _ := b.app.ListVaultItems(t.Context(), b.p); len(items) != 0 {
			t.Errorf("the vault lists the task's values: %+v", items)
		}

		synctest.Wait()
		b.allow(b.cards()[0])
		synctest.Wait()

		wantFilled(t, browser, password)
		wantNothingHolds(t, b, password)
		wantEndedWithout(t, b, task)
		wantClosedAs(t, b, port.SecureFormClosure{ID: forms[0].ID, Task: task, Outcome: port.FormSubmitted, Item: item.ID})
	})
}

// wantEndedWithout fails the test unless task is done and left no values
// in the vault.
func wantEndedWithout(t *testing.T, b *bots, task port.TaskID) {
	t.Helper()

	if got := b.status(task).State; got != port.TaskDone {
		t.Errorf("the task is %s, want done", got)
	}

	if left := storedItems(t, b.repo, b.p.Account.ID); len(left) != 0 {
		t.Errorf("the task's values outlived it: %+v", left)
	}
}

// wantClosedAs fails the test unless the one secure_form.closed logged is
// want, at any time.
func wantClosedAs(t *testing.T, b *bots, want port.SecureFormClosure) {
	t.Helper()

	closed := payloads[port.SecureFormClosure](b.rig, port.KindSecureFormClosed)
	if len(closed) == 1 {
		closed[0].At = want.At
	}

	if len(closed) != 1 || closed[0] != want {
		t.Errorf("secure_form.closed = %+v, want %+v", closed, want)
	}
}

// TestSecureForm_closes: a request the owner declines fails the call, one
// whose task stops closes as stopped, and one that lapses closes as expired
// and refuses a late answer: after 30 minutes for background work, after 30
// days for a chat request.
func TestSecureForm_closes(t *testing.T) {
	lapse := func(b *bots, form port.SecureFormRequest, _ port.TaskID) {
		time.Sleep(time.Until(form.ExpiresAt))
		synctest.Wait()

		_, err := b.app.AnswerSecureForm(b.t.Context(), b.p, form.ID, port.SecureFormAnswer{
			Values: port.VaultValues{port.FieldPassword: port.NewSecret([]byte("late"))},
		})
		wantCode(b.t, "an answer after the lapse", err, port.CodeExpired)
	}

	for _, tc := range []struct {
		name       string
		background bool
		lifetime   time.Duration
		close      func(b *bots, form port.SecureFormRequest, task port.TaskID)
		want       port.SecureFormOutcome
	}{
		{"declined", false, 30 * 24 * time.Hour, func(b *bots, form port.SecureFormRequest, _ port.TaskID) {
			if err := b.app.DeclineSecureForm(b.t.Context(), b.p, form.ID); err != nil {
				b.t.Fatalf("DeclineSecureForm: %v", err)
			}
		}, port.FormDeclined},
		{"stopped", false, 30 * 24 * time.Hour, func(b *bots, _ port.SecureFormRequest, task port.TaskID) { b.stop(task) }, port.FormStopped},
		{"expired in the background", true, 30 * time.Minute, lapse, port.FormExpired},
		{"expired in a chat", false, 30 * 24 * time.Hour, lapse, port.FormExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newVaultBots(t, nil, &fillingBrowser{})
				b.model.Script(model.Calls(secureForm), model.Text("I could not sign in."))

				post := b.post
				if tc.background {
					post = b.postBackground
				}

				task := post("Sign in to the shop")
				synctest.Wait()

				form := payloads[port.SecureFormRequest](b.rig, port.KindSecureFormRequested)[0]
				if want := time.Now().Add(tc.lifetime); !form.ExpiresAt.Equal(want) {
					t.Fatalf("the request lapses at %v, want %v", form.ExpiresAt, want)
				}

				tc.close(b, form, task)
				synctest.Wait()

				closed := payloads[port.SecureFormClosure](b.rig, port.KindSecureFormClosed)
				if len(closed) != 1 || closed[0].Outcome != tc.want {
					t.Errorf("secure_form.closed = %+v, want one closure as %s", closed, tc.want)
				}

				if got := b.status(task).State; got != port.TaskDone {
					t.Errorf("the task is %s, want done", got)
				}

				if tc.want == port.FormStopped {
					return
				}

				if res, _ := lastResult(b.transcript(), secureForm.ID); !res.Failed {
					t.Errorf("the request answered %+v, want a failure", res)
				}
			})
		})
	}
}

// TestCheckpoint_sealedPerAccount: a checkpoint holds what the guest's
// commands held, command variables included, only sealed with its owner's
// key: the stored bytes hold no value, two accounts' checkpoints of the same
// memory share no ciphertext, the owner's computer restores from it, and a
// reset deletes it.
func TestCheckpoint_sealedPerAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRigWith(t, func(context.Context, port.ExecSpec) (int, error) { return 0, nil }, app.Agent{})
		ada, bob := r.person("ada"), r.person("bob")
		key := rand.Text()

		stored := [][]byte{checkpointHolding(t, r, ada, key), checkpointHolding(t, r, bob, key)}

		if shared := commonRun(stored[0], stored[1]); shared >= 64 {
			t.Errorf("the two accounts' checkpoints share %d bytes beyond their header", shared)
		}

		if s := r.wake(ada); s.State != port.StateReady || r.running(ada).RestoredFrom() == "" {
			t.Fatalf("ada's computer woke %+v, want it restored from her checkpoint", s)
		}

		r.hibernate(bob)

		if _, err := r.app.ResetComputer(t.Context(), bob); err != nil {
			t.Fatalf("ResetComputer: %v", err)
		}

		for _, ref := range r.host.Checkpoints() {
			if got, _ := r.host.Stored(ref); bytes.Equal(got, stored[1]) {
				t.Error("bob's checkpoint outlived the reset")
			}
		}
	})
}

// checkpointHolding runs a command with key in p's computer, hibernates it
// and returns its checkpoint as the host stores it, which must be an age
// file without the key.
func checkpointHolding(t *testing.T, r *rig, p port.Principal, key string) []byte {
	t.Helper()

	r.wake(p)

	spec := port.ExecSpec{Argv: []string{"true"}, Secrets: []port.SecretVar{{Name: "API_KEY", Value: port.NewSecret([]byte(key))}}}
	if _, err := r.running(p).Exec(t.Context(), spec); err != nil {
		t.Fatalf("Exec: %v", err)
	}

	r.hibernate(p)

	refs := r.host.Checkpoints()

	got, ok := r.host.Stored(refs[len(refs)-1])
	if !ok || !bytes.HasPrefix(got, []byte("age-encryption.org/v1\n")) {
		t.Fatalf("the checkpoint of %s is not an age file", p.Account.ID)
	}

	wantNoForms(t, "the checkpoint", string(got), key)

	return got
}

// commonRun returns the length of the longest run of bytes after the age
// header line that a and b share at the same offset.
func commonRun(a, b []byte) int {
	longest, run := 0, 0
	for i := len("age-encryption.org/v1\n-> mlkem768x25519 "); i < min(len(a), len(b)); i++ {
		if a[i] == b[i] {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}

	return longest
}

// TestShellVariable_refusesAShortValue: a command variable shorter than
// port.MinMaskedBytes, as the vault kept one before it refused them, reaches
// no command, since no mask could hide what the command prints of it: the
// call fails saying so.
func TestShellVariable_refusesAShortValue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			mu   sync.Mutex
			runs [][]port.SecretVar
		)

		short := rand.Text()[:port.MinMaskedBytes-1]
		b := newVaultBots(t, echoKey(short, &runs, &mu), &fillingBrowser{})
		variable := b.addItem(port.VaultItemInput{
			Name: "OpenAI key", Kind: port.VaultCommandVariable, EnvName: "API_KEY",
			Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(rand.Text()))},
		})
		old := b.addItem(port.VaultItemInput{
			Name: "Old key", Kind: port.VaultSecureValue, Origins: []port.Origin{"https://shop.example.com"},
			Values: port.VaultValues{port.FieldValue: port.NewSecret([]byte(short))},
		})

		// The command variable takes the short value as an older vault kept it.
		err := b.repo.Tx(t.Context(), func(ctx context.Context, tx port.RepoTx) error {
			rec, err := tx.VaultItem(ctx, variable.ID)
			if err != nil {
				return err
			}

			sealed, err := tx.VaultItem(ctx, old.ID)
			rec.Values = sealed.Values

			return errors.Join(err, tx.UpdateVaultItem(ctx, rec))
		})
		if err != nil {
			t.Fatal(err)
		}

		call := model.Call("call-key", "shell", map[string]any{"command": "echo $API_KEY", "variable": "OpenAI key"})
		b.model.Script(model.Calls(call), model.Text("Done."))

		b.post("Check the key")
		synctest.Wait()
		b.allow(b.cards()[0])
		synctest.Wait()

		mu.Lock()
		ran := len(runs)
		mu.Unlock()

		if ran != 0 {
			t.Errorf("%d commands ran with the short command variable", ran)
		}

		wantResult(t, b, call.ID, "too short to keep out of the bot's view")
	})
}

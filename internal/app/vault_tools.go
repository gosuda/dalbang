package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"gosuda.org/dalbang/internal/port"
)

// The model uses vault items by name and never sees a value (Invariant 1):
// vault_items lists what it may use, fill_form fills an item into the page in
// front, and the shell's variable gives a command a command variable. A call
// that uses an item is gated, so its owner allows it on a card that names the
// item, and only the grant that card makes opens the item's values.

// usernameField fills a login's username, which the item shows rather than
// seals.
const usernameField = "username"

const (
	maxFillFields   = 8
	maxSelectorSize = 1024
)

// errUngranted refuses to open vault values for a call no card allowed. The
// loop checks the grant before any gated call runs; this holds the same line
// where the values open.
var errUngranted = fmt.Errorf("vault values open only for a call its owner allowed: %w", errNoGrant)

var vaultItemsTool = typedTool[vaultItemsArgs]{
	Name:        "vault_items",
	Description: "List the vault items you may use, by name, with where each may be filled. You never see their values.",
	Effect:      port.EffectRead,
	run: func(ctx context.Context, env *taskEnv, _ vaultItemsArgs) (toolResult, error) {
		items, err := env.usableItems(ctx)
		if err != nil {
			return toolResult{}, err
		}

		if len(items) == 0 {
			return textResult("The vault holds no items you may use. Ask for one with secure_form."), nil
		}

		var b strings.Builder
		for _, item := range items {
			b.WriteString(itemLine(item))
			b.WriteByte('\n')
		}

		return textResult(b.String()), nil
	},
}

type vaultItemsArgs struct{}

func (vaultItemsArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
}

func (vaultItemsArgs) Validate() error { return nil }

// itemLine describes item for the model: everything a client shows of it.
func itemLine(item port.VaultItem) string {
	fields := item.Kind.Fields()
	if item.Kind == port.VaultLogin {
		fields = append([]port.VaultField{usernameField}, fields...)
	}

	line := fmt.Sprintf("%q: a %s with fields %v", item.Name, item.Kind, fields)

	switch {
	case item.Kind == port.VaultCommandVariable:
		line += fmt.Sprintf(", given to a command as $%s", item.EnvName)
	case item.Kind == port.VaultCard:
		line += fmt.Sprintf(", ending %s, filled only at %v", item.CardLast4, item.Origins)
	case item.Username != "":
		line += fmt.Sprintf(", user %s, filled only at %v", item.Username, item.Origins)
	default:
		line += fmt.Sprintf(", filled only at %v", item.Origins)
	}

	return line
}

type fillFormArgs struct {
	Item   port.VaultItemName `json:"item"`
	Fields map[string]string  `json:"fields"`
	Submit string             `json:"submit"`
}

func (fillFormArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"item": {"type": "string", "description": "The name of the vault item to fill, as vault_items lists it."},
			"fields": {
				"type": "object",
				"additionalProperties": {"type": "string"},
				"description": "For each field of the item to fill, such as password or username, the CSS selector of its input in the page in front."
			},
			"submit": {"type": "string", "description": "The CSS selector of the button that submits the form."}
		},
		"required": ["item", "fields", "submit"],
		"additionalProperties": false
	}`)
}

func (a fillFormArgs) Validate() error {
	if err := a.Item.Validate(); err != nil {
		return &port.InvalidError{Field: "item", Reason: "must name a vault item"}
	}

	if len(a.Fields) == 0 || len(a.Fields) > maxFillFields {
		return &port.InvalidError{Field: "fields", Reason: fmt.Sprintf("must name 1 to %d fields", maxFillFields)}
	}

	for field, selector := range a.Fields {
		if err := checkSelector("fields."+field, selector); err != nil {
			return err
		}
	}

	return checkSelector("submit", a.Submit)
}

func checkSelector(field, selector string) error {
	if strings.TrimSpace(selector) == "" || len(selector) > maxSelectorSize || strings.ContainsRune(selector, 0) {
		return &port.InvalidError{Field: field, Reason: fmt.Sprintf("must be a CSS selector of at most %d bytes", maxSelectorSize)}
	}

	return nil
}

var fillFormTool = typedTool[fillFormArgs]{
	Name: "fill_form",
	Description: "Fill a vault item into the form of the page in front and submit it. The values go straight into the page, " +
		"only when the frame that holds each field is at an origin the item allows; you never see them.",
	Effect: port.EffectGated,
	runGranted: func(ctx context.Context, env *taskEnv, a fillFormArgs, g granted) (toolResult, error) {
		req, err := env.fillRequest(ctx, a, g)
		if err != nil {
			return toolResult{}, err
		}

		m, r, err := env.computer(ctx)
		if err != nil {
			return toolResult{}, err
		}

		b, err := env.browser(ctx, r.comp)
		if err != nil {
			return toolResult{}, err
		}
		defer b.Close()

		tab, err := b.ActiveTab(ctx)
		if err != nil {
			return toolResult{}, fmt.Errorf("read the tab in front: %w", err)
		}

		req.Document = tab.Document
		if err := m.fillHeld(ctx, b, req, tab); err != nil {
			return toolResult{}, fmt.Errorf("fill %q: %w", a.Item, err)
		}

		return textResult(fmt.Sprintf("Filled %d fields of %q into the page and submitted the form.", len(req.Fields), a.Item)), nil
	},
	describe: func(a fillFormArgs) (string, string) {
		return "Fill a vault item into the page in front and submit the form", fillPlaces(a)
	},
	cardTarget: func(ctx context.Context, env *taskEnv, a fillFormArgs) (string, error) {
		page := "the tab in front, whose address could not be read"
		url, err := env.frontURL(ctx)

		switch {
		case err == nil:
			page = "the tab in front, at " + url
		case ctx.Err() != nil:
			return "", context.Cause(ctx)
		case errors.Is(err, errPageHeld):
			page = "the tab in front, whose address is withheld after a fill of a value too short to mask"
		}

		return "In " + page + ":\n" + fillPlaces(a), nil
	},
	vaultItem: func(a fillFormArgs) port.VaultItemName { return a.Item },
}

// fillHeld fills req into tab, the tab in front, through b, holding back
// first what the fill may show: tab itself when req writes a value too short
// to mask, and the screen while tab's document is in front when req writes a
// sealed value. The fill writes only into the tab that shows req.Document,
// which is tab. A fill that wrote nothing holds nothing. A fill that may have
// written a short value holds every tab b lists once it returns
// (holdAfterFill).
func (m *machine) fillHeld(ctx context.Context, b port.Browser, req port.FillRequest, tab port.BrowserTab) error {
	release, sealed, short := func() {}, writesSealed(req), writesShort(req)

	if short {
		var err error
		if release, err = m.holds.hold(tab.ID); err != nil {
			return err
		}
	}

	if sealed {
		m.holdScreen(req.Document)
	}

	err := b.FillForm(ctx, req)
	if !errors.Is(err, port.ErrFillTarget) && !errors.Is(err, port.ErrFillOrigin) {
		if short {
			m.holdAfterFill(ctx, b, req, tab)
		}

		return err
	}

	release()

	if sealed {
		m.unholdScreen(req.Document)
	}

	return err
}

// tabsListBound bounds the listing of the tabs after a fill, which a stop of
// the task does not cancel: the fill may have written by then.
const tabsListBound = 10 * time.Second

// holdAfterFill holds, until it closes, every tab b lists after a fill of req
// into tab that may have written a value too short to mask.
//
// The invariant is that the value reaches the model through no tab the fill's
// submit could have reached. The submit shows its answer, with the value in it
// as the page it came from did, in a tab the browser cannot name: the tab in
// front, a tab the submit opens, or a tab that was open already, which a form
// names as its target. So every tab the browser lists when the fill returns is
// held, whether it was open before the fill or not. The hold stands from the
// listing on: a tab that opens later is not held, and a read that another task
// of the computer makes of a tab between the submit and the listing is not
// refused.
//
// A listing that failed leaves no tab to hold, so every tab is held on behalf
// of the sites the value went to, until a listing names the tabs.
func (m *machine) holdAfterFill(ctx context.Context, b port.Browser, req port.FillRequest, tab port.BrowserTab) {
	tabs, err := listTabs(ctx, b)
	if err != nil {
		slog.WarnContext(ctx, "the browser did not list its tabs after a fill; every tab is held until it does", "owner", m.owner, "err", err)
		m.holds.holdUnlisted(fillSites(req, tab))

		return
	}

	m.holds.holdReachable(tabs)
}

// fillSites are the sites a fill of req into tab takes its value to: the sites
// of the item's origins and of the tab.
func fillSites(req port.FillRequest, tab port.BrowserTab) []string {
	sites := make([]string, 0, len(req.Origins)+1)

	for _, o := range req.Origins {
		sites = append(sites, urlDomain(string(o)))
	}

	return append(sites, urlDomain(tab.URL))
}

// listTabs lists the tabs of b within tabsListBound, whether or not ctx ends.
func listTabs(ctx context.Context, b port.Browser) ([]port.TabID, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tabsListBound)
	defer cancel()

	return b.Tabs(ctx)
}

// writesSealed reports whether req fills a value the model must not see:
// any but the login's username, which it sees anyway.
func writesSealed(req port.FillRequest) bool {
	return slices.ContainsFunc(req.Fields, func(f port.FillField) bool { return f.Field != usernameField })
}

// writesShort reports whether req fills a value too short to mask
// (port.MinMaskedBytes), any but the login's username, which the model sees
// anyway.
func writesShort(req port.FillRequest) bool {
	return slices.ContainsFunc(req.Fields, func(f port.FillField) bool {
		n := 0
		_ = f.Value.Use(func(v []byte) error {
			n = len(v)

			return nil
		})

		return f.Field != usernameField && n < port.MinMaskedBytes
	})
}

// fillPlaces says where a's fill puts each value and what it clicks, as
// the call's arguments name them, so the person allows those places alone.
func fillPlaces(a fillFormArgs) string {
	var b strings.Builder
	for _, field := range slices.Sorted(maps.Keys(a.Fields)) {
		fmt.Fprintf(&b, "%s into %s\n", field, a.Fields[field])
	}

	fmt.Fprintf(&b, "then click %s", a.Submit)

	return b.String()
}

// frontURL returns the address of the computer's tab in front.
func (env *taskEnv) frontURL(ctx context.Context) (string, error) {
	m, r, err := env.computer(ctx)
	if err != nil {
		return "", err
	}

	b, err := env.browser(ctx, r.comp)
	if err != nil {
		return "", err
	}
	defer b.Close()

	tab, err := b.ActiveTab(ctx)
	if herr := m.refuseHeld(ctx, b, tab.ID); herr != nil {
		return "", herr
	}

	return tab.URL, err
}

// fillRequest opens the values of a's item for the call g allowed and pairs
// each with its field's selector.
func (env *taskEnv) fillRequest(ctx context.Context, a fillFormArgs, g granted) (port.FillRequest, error) {
	item, values, err := env.openItem(ctx, a.Item, g)
	if err != nil {
		return port.FillRequest{}, err
	}

	if !item.Kind.Fillable() {
		return port.FillRequest{}, fmt.Errorf("%q is a %s, which is never filled into a page", a.Item, item.Kind)
	}

	req := port.FillRequest{Origins: item.Origins, Submit: a.Submit}

	for _, field := range slices.Sorted(maps.Keys(a.Fields)) {
		value, ok := values[port.VaultField(field)]
		if field == usernameField && item.Kind == port.VaultLogin {
			value, ok = port.NewSecret([]byte(item.Username)), item.Username != ""
		}

		if !ok {
			return port.FillRequest{}, fmt.Errorf("%q has no %s to fill", a.Item, field)
		}

		req.Fields = append(req.Fields, port.FillField{Field: port.VaultField(field), Selector: a.Fields[field], Value: value})
	}

	return req, nil
}

// commandVariable opens the command variable name for the call g allowed.
func (env *taskEnv) commandVariable(ctx context.Context, name port.VaultItemName, g granted) (port.SecretVar, error) {
	item, values, err := env.openItem(ctx, name, g)
	if err != nil {
		return port.SecretVar{}, err
	}

	if item.Kind != port.VaultCommandVariable {
		return port.SecretVar{}, fmt.Errorf("%q is a %s, not a command variable", name, item.Kind)
	}

	// A command variable saved before the vault refused short ones can
	// still be short.
	if err := maskable(values[port.FieldValue]); err != nil {
		return port.SecretVar{}, fmt.Errorf("%q: %w", name, err)
	}

	return port.SecretVar{Name: item.EnvName, Value: values[port.FieldValue]}, nil
}

// openItem returns the item name of the task's owner that the task may use,
// with its values, for a call g covers.
func (env *taskEnv) openItem(ctx context.Context, name port.VaultItemName, g granted) (port.VaultItem, port.VaultValues, error) {
	if !g.covers() {
		return port.VaultItem{}, nil, errUngranted
	}

	var (
		item   port.VaultItem
		values port.VaultValues
	)

	err := env.r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		recs, err := env.usable(ctx, tx)
		if err != nil {
			return err
		}

		i := slices.IndexFunc(recs, func(rec port.VaultRecord) bool { return rec.Item.Name == name })
		if i < 0 {
			return fmt.Errorf("no vault item you may use is named %q; vault_items lists them", name)
		}

		key, err := env.r.a.keys.account(ctx, tx, env.owner)
		if err != nil {
			return err
		}

		item = recs[i].Item
		values, err = openValues(recs[i].Values, key)

		return err
	})

	return item, values, err
}

// usableItems returns the items the task may use.
func (env *taskEnv) usableItems(ctx context.Context) ([]port.VaultItem, error) {
	var items []port.VaultItem

	err := env.r.a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		recs, err := env.usable(ctx, tx)
		for _, rec := range recs {
			items = append(items, rec.Item)
		}

		return err
	})

	return items, err
}

// usable returns the owner's saved items and those that serve this task.
func (env *taskEnv) usable(ctx context.Context, tx port.RepoTx) ([]port.VaultRecord, error) {
	if env.r.a.keys.server == nil {
		return nil, errNoVault
	}

	recs, err := tx.VaultItems(ctx, env.owner)

	return slices.DeleteFunc(recs, func(rec port.VaultRecord) bool {
		return rec.Task != "" && rec.Task != env.r.task
	}), err
}

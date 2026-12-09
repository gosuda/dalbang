package app

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"gosuda.org/dalbang/internal/port"
)

var _ port.Pages = (*App)(nil)

func (a *agent) ListPages(ctx context.Context, p port.Principal) ([]port.Page, error) {
	var pages []port.Page

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		var err error

		pages, err = tx.Pages(ctx, p.Account.ID)

		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list pages: %w", err)
	}

	return pages, nil
}

func (a *agent) DeletePage(ctx context.Context, p port.Principal, id port.PageID) error {
	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		pg, owner, err := storedPage(ctx, tx, id)
		if err != nil {
			return err
		}

		if owner != p.Account.ID {
			return fmt.Errorf("page %s: %w", pg.ID, port.ErrNotFound)
		}

		return tx.DeletePage(ctx, id)
	})
	if err != nil {
		return fmt.Errorf("delete page: %w", err)
	}

	return nil
}

// ViewPage answers every refusal as an unknown page does, so a viewer
// learns nothing of a page it may not read.
func (a *agent) ViewPage(ctx context.Context, viewer *port.Principal, id port.PageID) (port.Page, error) {
	var pg port.Page

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		stored, owner, err := storedPage(ctx, tx, id)
		if err != nil {
			return err
		}

		if !mayRead(stored.Access, viewer, owner) {
			return fmt.Errorf("page %s: %w", id, port.ErrNotFound)
		}

		pg = stored

		return nil
	})
	if err != nil {
		return port.Page{}, fmt.Errorf("view page: %w", err)
	}

	return pg, nil
}

// mayRead reports whether viewer, nil when signed in to no account, may
// read a page of access whose bot owner owns.
func mayRead(access port.PageAccess, viewer *port.Principal, owner port.AccountID) bool {
	switch access {
	case port.AccessLink:
		return true
	case port.AccessAccount:
		return viewer != nil
	case port.AccessPrivate:
		return viewer != nil && viewer.Account.ID == owner
	default:
		return false
	}
}

// storedPage returns page id with the owner of its bot. An ID of another
// shape than the server gives is no page, so it fails with ErrNotFound.
func storedPage(ctx context.Context, tx port.RepoTx, id port.PageID) (port.Page, port.AccountID, error) {
	if id.Validate() != nil {
		return port.Page{}, "", fmt.Errorf("page %q: %w", id, port.ErrNotFound)
	}

	pg, err := tx.Page(ctx, id)
	if err != nil {
		return port.Page{}, "", err
	}

	b, err := tx.Bot(ctx, pg.Bot)
	if err != nil {
		return port.Page{}, "", err
	}

	return pg, b.Owner, nil
}

type publishPageArgs struct {
	PageID port.PageID     `json:"page_id,omitempty"`
	Title  string          `json:"title"`
	Format port.PageFormat `json:"format"`
	Body   string          `json:"body"`
	Access port.PageAccess `json:"access"`
}

func (publishPageArgs) JSONSchema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"page_id": {"type": "string", "description": "A page this bot published, to replace; leave it out to publish a new page."},
			"title": {"type": "string", "description": "One line, at most 200 characters."},
			"format": {"type": "string", "enum": ["markdown", "html"], "description": "The language of body. HTML runs no script: pages are served in a sandbox."},
			"body": {"type": "string", "description": "The page's text, at most 1 MiB."},
			"access": {
				"type": "string",
				"enum": ["private", "account", "link"],
				"description": "Who reads the page: private, the person alone; account, every account of this server; link, anyone with its address."
			}
		},
		"required": ["title", "format", "body", "access"],
		"additionalProperties": false
	}`)
}

func (a publishPageArgs) Validate() error {
	if a.PageID != "" {
		if err := a.PageID.Validate(); err != nil {
			return err
		}
	}

	return a.input().Validate()
}

func (a publishPageArgs) input() port.PageInput {
	return port.PageInput{Title: a.Title, Format: a.Format, Body: port.UntrustedText(a.Body), Access: a.Access}
}

// readers says on a card who can read a page of access.
var readers = map[port.PageAccess]string{
	port.AccessPrivate: "only you can read",
	port.AccessAccount: "every account of this server can read",
	port.AccessLink:    "anyone with its link can read",
}

// publishPageTool publishes a page of the task's bot, or replaces one. Its
// title and body have every vault value masked before they are stored, and
// any page reaches the web when it is opened (port.PagePublishEffect).
var publishPageTool = typedTool[publishPageArgs]{
	Name:        "publish_page",
	Description: "Publish a page, a title and a Markdown or HTML body, at an address of this server, or replace a page this bot published.",
	Effect:      port.PagePublishEffect,
	run: func(ctx context.Context, env *taskEnv, a publishPageArgs) (toolResult, error) {
		s, err := env.scrubber(ctx)
		if err != nil {
			return toolResult{}, err
		}

		in := a.input()
		in.Title, in.Body = s.text(in.Title), port.UntrustedText(s.text(string(in.Body)))

		if err := in.Validate(); err != nil {
			return toolResult{}, err
		}

		id, err := env.r.a.publishPage(ctx, env.r.bot, a.PageID, in)
		if err != nil {
			return toolResult{}, err
		}

		return textResult(fmt.Sprintf("The page is at /p/%s, which %s.", id, readers[in.Access])), nil
	},
	describe: func(a publishPageArgs) (string, string) {
		if a.PageID != "" {
			return fmt.Sprintf("Replace page /p/%s with a page %s", a.PageID, readers[a.Access]), a.Title
		}

		return "Publish a page " + readers[a.Access], a.Title
	},
}

// publishPage stores in as a new page of bot, or in place of bot's page id
// when id is set, and returns the page's ID. A page of another bot fails
// as an unknown one does.
func (a *agent) publishPage(ctx context.Context, bot port.BotID, id port.PageID, in port.PageInput) (port.PageID, error) {
	now := time.Now()

	err := a.repo.Tx(ctx, func(ctx context.Context, tx port.RepoTx) error {
		if id == "" {
			id = port.NewPageID()

			return tx.CreatePage(ctx, port.Page{
				ID: id, Bot: bot, Title: in.Title, Format: in.Format, Body: in.Body, Access: in.Access, CreatedAt: now, UpdatedAt: now,
			})
		}

		pg, err := tx.Page(ctx, id)
		if err != nil {
			return err
		}

		if pg.Bot != bot {
			return fmt.Errorf("page %s: %w", id, port.ErrNotFound)
		}

		pg.Title, pg.Format, pg.Body, pg.Access, pg.UpdatedAt = in.Title, in.Format, in.Body, in.Access, now

		return tx.UpdatePage(ctx, pg)
	})

	return id, err
}

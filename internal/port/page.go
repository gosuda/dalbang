package port

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// PageID identifies a published page and is its address, /p/<id>. Anyone who
// holds the ID of a page published to a link can read it, so it is no
// opaque ID but a capability: NewPageID's 26 base32 letters carry 130 random
// bits, and Validate refuses any other shape.
type PageID string

const pageIDLen = 26

// NewPageID returns a fresh page ID from the system's random source.
func NewPageID() PageID {
	return PageID(rand.Text())
}

// Validate accepts the 26 letters A-Z and digits 2-7 that NewPageID makes.
func (id PageID) Validate() error {
	if len(id) != pageIDLen || strings.ContainsFunc(string(id), func(r rune) bool { return (r < 'A' || r > 'Z') && (r < '2' || r > '7') }) {
		return &InvalidError{Field: "page_id", Reason: "must be a page ID as the server gives it"}
	}

	return nil
}

// PageFormat is the language of a page's body.
type PageFormat string

const (
	// PageMarkdown: rendered to HTML when served, with any raw HTML in it
	// escaped.
	PageMarkdown PageFormat = "markdown"
	// PageHTML: served as it is, inside the sandbox /p/<id> serves every
	// page in.
	PageHTML PageFormat = "html"
)

// PageAccess says who may read a page at /p/<id>.
type PageAccess string

const (
	// AccessPrivate: its bot's owner, signed in.
	AccessPrivate PageAccess = "private"
	// AccessAccount: any account of this server, signed in.
	AccessAccount PageAccess = "account"
	// AccessLink: anyone who holds the ID.
	AccessLink PageAccess = "link"
)

// PagePublishEffect is the effect class of publishing or changing a page,
// whatever its access: a page loads images and media from the web when it is
// opened, and their addresses can carry what the bot wrote, so even a private
// page reaches the world outside. A tainted turn asks before it (Invariant
// 5).
const PagePublishEffect = EffectExternal

// Page is a page a bot published. Its body is the bot's words, which a
// tainted turn may have taken from outside content, so a turn that reads a
// page back reads it as untrusted (Invariant 5).
type Page struct {
	ID        PageID
	Bot       BotID
	Title     string
	Format    PageFormat
	Body      UntrustedText
	Access    PageAccess
	CreatedAt time.Time
	UpdatedAt time.Time
}

// PageInput is what a bot sets of a page.
type PageInput struct {
	Title  string
	Format PageFormat
	Body   UntrustedText
	Access PageAccess
}

const (
	maxPageTitleRunes = 200
	maxPageBodyBytes  = 1 << 20
)

// Validate reports every invalid field; Classify shows the first. The body
// is UTF-8 text of at most 1 MiB.
func (in PageInput) Validate() error {
	var errs []error

	if strings.TrimSpace(in.Title) == "" || strings.ContainsAny(in.Title, "\n\t") || checkText("title", in.Title, maxPageTitleRunes) != nil {
		errs = append(errs, &InvalidError{Field: "title", Reason: fmt.Sprintf("must be one line of non-blank text of at most %d characters", maxPageTitleRunes)})
	}

	if !slices.Contains([]PageFormat{PageMarkdown, PageHTML}, in.Format) {
		errs = append(errs, &InvalidError{Field: "format", Reason: "must be markdown or html"})
	}

	if !slices.Contains([]PageAccess{AccessPrivate, AccessAccount, AccessLink}, in.Access) {
		errs = append(errs, &InvalidError{Field: "access", Reason: "must be private, account or link"})
	}

	if in.Body == "" || len(in.Body) > maxPageBodyBytes || !utf8.ValidString(string(in.Body)) {
		errs = append(errs, &InvalidError{Field: "body", Reason: fmt.Sprintf("must be UTF-8 text of 1 to %d bytes", maxPageBodyBytes)})
	}

	return errors.Join(errs...)
}

// PageStore keeps published pages. Each names a stored bot, and CreatePage
// refuses a page of a missing bot, one whose ID fails Validate, or one whose
// fields fail PageInput.Validate, with a storage failure.
type PageStore interface {
	// CreatePage stores pg. It fails with ErrConflict when pg.ID is taken.
	CreatePage(ctx context.Context, pg Page) error

	Page(ctx context.Context, id PageID) (Page, error)

	// Pages returns the pages of every bot of owner's, oldest first: by
	// CreatedAt, then by ID's byte order. An owner with none, stored or
	// not, has an empty list.
	Pages(ctx context.Context, owner AccountID) ([]Page, error)

	// UpdatePage replaces the title, format, body, access and UpdatedAt of
	// the stored page pg.ID with pg's; its bot and CreatedAt stay as
	// created.
	UpdatePage(ctx context.Context, pg Page) error

	// DeletePage deletes page id.
	DeletePage(ctx context.Context, id PageID) error
}

// Pages is how people read and manage the pages bots publish. A bot's own
// page tools publish and update them.
type Pages interface {
	// ListPages returns the pages of p's bots, oldest first.
	ListPages(ctx context.Context, p Principal) ([]Page, error)

	// DeletePage deletes a page of p's bots; one that is not fails with
	// ErrNotFound.
	DeletePage(ctx context.Context, p Principal, id PageID) error

	// ViewPage returns page id for viewer, nil for a request that is signed
	// in to no account: a link page for anyone, an account page for any
	// viewer, a private page for its bot's owner. Every other request, and
	// an unknown ID, fails with ErrNotFound, so the answer tells nothing of
	// a page the viewer may not read.
	ViewPage(ctx context.Context, viewer *Principal, id PageID) (Page, error)
}

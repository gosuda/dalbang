package http

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	nethttp "net/http"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"

	"gosuda.org/dalbang/internal/port"
)

// pagePolicy is the Content-Security-Policy of every page. A sandbox
// without allow-scripts runs no script, and without allow-same-origin
// gives the document an opaque origin, so a page never acts in the app's
// origin; default-src 'none' lets it fetch nothing but images and inline
// styles.
const pagePolicy = "sandbox; default-src 'none'; img-src data: https:; style-src 'unsafe-inline'"

type (
	pageBody struct {
		ID        port.PageID     `json:"id"`
		Bot       port.BotID      `json:"bot_id"`
		Title     string          `json:"title"`
		Format    port.PageFormat `json:"format"`
		Access    port.PageAccess `json:"access"`
		URL       string          `json:"url"`
		CreatedAt time.Time       `json:"created_at"`
		UpdatedAt time.Time       `json:"updated_at"`
	}

	pagesBody struct {
		Pages []pageBody `json:"pages"`
	}
)

func (h *handler) pageRoutes() []route {
	return []route{
		{nethttp.MethodGet, "/v1/pages", h.authenticated(h.listPages)},
		{nethttp.MethodDelete, "/v1/pages/{id}", h.authenticated(h.deletePage)},
		{nethttp.MethodGet, "/p/{id}", h.viewPage},
	}
}

func (h *handler) listPages(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	pages, err := h.app.ListPages(r.Context(), p)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	body := pagesBody{Pages: make([]pageBody, len(pages))}
	for i, pg := range pages {
		body.Pages[i] = pageBody{
			ID: pg.ID, Bot: pg.Bot, Title: pg.Title, Format: pg.Format, Access: pg.Access,
			URL: "/p/" + string(pg.ID), CreatedAt: pg.CreatedAt, UpdatedAt: pg.UpdatedAt,
		}
	}

	writeJSON(w, nethttp.StatusOK, body)
}

func (h *handler) deletePage(w nethttp.ResponseWriter, r *nethttp.Request, p port.Principal) {
	if err := h.app.DeletePage(r.Context(), p, port.PageID(r.PathValue("id"))); err != nil {
		h.writeError(w, r, err)

		return
	}

	w.WriteHeader(nethttp.StatusNoContent)
}

// viewPage serves a page as an HTML document to whoever the request is
// signed in as: no one without a bearer token, or with one that is unknown
// or revoked. An expired token is refused, so the client refreshes rather
// than reading less than its account may.
func (h *handler) viewPage(w nethttp.ResponseWriter, r *nethttp.Request) {
	var viewer *port.Principal

	if token, ok := bearerToken(r.Header); ok {
		p, err := h.app.Authenticate(r.Context(), token)

		switch {
		case err == nil:
			viewer = &p
		case !errors.Is(err, port.ErrUnauthenticated):
			h.writeError(w, r, err)

			return
		}
	}

	pg, err := h.app.ViewPage(r.Context(), viewer, port.PageID(r.PathValue("id")))
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	doc, err := pageDocument(pg)
	if err != nil {
		h.writeError(w, r, err)

		return
	}

	header := w.Header()
	header.Set("Content-Type", "text/html; charset=utf-8")
	header.Set("Content-Security-Policy", pagePolicy)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Cache-Control", "no-store")
	header.Set("Cross-Origin-Resource-Policy", "same-origin")

	nethttp.ServeContent(w, r, "", time.Time{}, bytes.NewReader(doc))
}

// pageDocument returns pg as an HTML document: an HTML body as written, and
// a Markdown body rendered with its raw HTML escaped.
func pageDocument(pg port.Page) ([]byte, error) {
	if pg.Format == port.PageHTML {
		return []byte(pg.Body), nil
	}

	var body bytes.Buffer
	if err := markdown.Convert([]byte(pg.Body), &body); err != nil {
		return nil, fmt.Errorf("render page %s: %w", pg.ID, err)
	}

	var doc bytes.Buffer
	fmt.Fprintf(&doc, "<!DOCTYPE html>\n<html>\n<head>\n<meta charset=\"utf-8\">\n"+
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>%s</title>\n</head>\n<body>\n",
		html.EscapeString(pg.Title))
	doc.Write(body.Bytes())
	doc.WriteString("</body>\n</html>\n")

	return doc.Bytes(), nil
}

// markdown renders CommonMark with the raw HTML in it escaped, so it shows
// as the text the bot wrote; goldmark itself would leave it out.
var markdown = goldmark.New(goldmark.WithRendererOptions(renderer.WithNodeRenderers(util.Prioritized(escapedHTML{}, 0))))

// escapedHTML renders raw HTML nodes as escaped text. Its priority sits
// before goldmark's HTML renderer, so its functions take those nodes.
type escapedHTML struct{}

func (escapedHTML) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindRawHTML, renderRawHTML)
	reg.Register(ast.KindHTMLBlock, renderHTMLBlock)
}

func renderRawHTML(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	raw, ok := node.(*ast.RawHTML)
	if !ok || !entering {
		return ast.WalkSkipChildren, nil
	}

	for i := range raw.Segments.Len() {
		segment := raw.Segments.At(i)
		_, _ = w.WriteString(html.EscapeString(string(segment.Value(source))))
	}

	return ast.WalkSkipChildren, nil
}

func renderHTMLBlock(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	block, ok := node.(*ast.HTMLBlock)
	if !ok {
		return ast.WalkContinue, nil
	}

	if entering {
		_, _ = w.WriteString("<p>")

		for i := range block.Lines().Len() {
			line := block.Lines().At(i)
			_, _ = w.WriteString(html.EscapeString(string(line.Value(source))))
		}

		return ast.WalkContinue, nil
	}

	if block.HasClosure() {
		_, _ = w.WriteString(html.EscapeString(string(block.ClosureLine.Value(source))))
	}

	_, _ = w.WriteString("</p>\n")

	return ast.WalkContinue, nil
}

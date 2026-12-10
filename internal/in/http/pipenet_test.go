package http_test

import (
	"log/slog"
	nethttp "net/http"

	"gosuda.org/dalbang/internal/fake/pipenet"
	"gosuda.org/dalbang/internal/in/http"
)

// serveOnPipes serves h with the server settings of Serve on an in-memory
// network, and returns a client of it and a function that stops both. Call
// it inside a synctest bubble.
func serveOnPipes(h nethttp.Handler) (*nethttp.Client, func()) {
	n := pipenet.ServeServer(http.NewServer(h, slog.New(slog.DiscardHandler)))

	return &nethttp.Client{Transport: n.Transport()}, n.Close
}

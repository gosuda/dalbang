package mcp

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"gosuda.org/dalbang/internal/port"
)

// TestBearer_onlyToItsOrigin: the access token goes as a bearer header to
// the server's origin and never to another, whatever the path, so a
// redirect or an endpoint the server names elsewhere does not carry it.
func TestBearer_onlyToItsOrigin(t *testing.T) {
	t.Parallel()

	token := rand.Text()

	var mu sync.Mutex

	seen := map[string]string{}
	record := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()

			seen[name] = r.Header.Get("Authorization")
		}))
	}

	own, other := record("own"), record("other")
	defer own.Close()
	defer other.Close()

	u, _ := url.Parse(own.URL)
	b := &bearer{next: http.DefaultTransport, origin: originOf(u), token: port.NewSecret([]byte(token)), refused: &atomic.Bool{}}
	client := &http.Client{Transport: b}

	for _, target := range []string{own.URL + "/mcp", other.URL + "/mcp"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		_ = resp.Body.Close()
	}

	mu.Lock()
	defer mu.Unlock()

	if seen["own"] != "Bearer "+token || seen["other"] != "" {
		t.Errorf("the server's origin got %q and another %q", seen["own"], seen["other"])
	}
}

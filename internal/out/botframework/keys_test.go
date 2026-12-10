package botframework_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	fakebf "gosuda.org/dalbang/internal/fake/botframework"
	"gosuda.org/dalbang/internal/fake/pipenet"
	"gosuda.org/dalbang/internal/out/botframework"
	"gosuda.org/dalbang/internal/port"
)

const (
	metadataPath = "/v1/.well-known/openidconfiguration"
	keysPath     = "/v1/.well-known/keys"
)

// keysRig is fake Bot Framework behind front, which answers a request
// itself or hands it on, and a client of it. It must run inside the
// synctest bubble of its test.
type keysRig struct {
	service *fakebf.Service
	client  *botframework.Client
	appID   string
}

func newKeysRig(t *testing.T, front func(w http.ResponseWriter, r *http.Request, next http.Handler)) *keysRig {
	t.Helper()

	k := &keysRig{appID: guid()}

	service, err := fakebf.New(k.appID, guid(), rand.Text())
	if err != nil {
		t.Fatal(err)
	}

	k.service = service
	network := pipenet.Serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { front(w, r, service) }))
	k.client = botframework.New(network.Transport())
	t.Cleanup(network.Close)

	return k
}

// read reads an activity under token, one the service signs now when
// token is empty.
func (k *keysRig) read(ctx context.Context, token string) error {
	if token == "" {
		token = k.service.Token(fakebf.ServiceURL)
	}

	_, _, err := k.client.ReadActivity(ctx, k.appID, "Bearer "+token, fakebf.Message("1", "a:1", "Ann", "hi"))

	return err
}

func pass(w http.ResponseWriter, r *http.Request, next http.Handler) { next.ServeHTTP(w, r) }

// TestReadActivity_unknownKeyWhileASetIsKept: a key the kept set lacks is
// unauthenticated, as the contract says, whether the refetch it causes
// fails or is not yet due; only a server that keeps no set is unavailable.
func TestReadActivity_unknownKeyWhileASetIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var down atomic.Bool

		k := newKeysRig(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
			if r.Host == "login.botframework.com" && down.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)

				return
			}

			next.ServeHTTP(w, r)
		})

		if err := k.read(t.Context(), ""); err != nil {
			t.Fatal(err)
		}

		if err := k.service.RotateKey(); err != nil {
			t.Fatal(err)
		}

		time.Sleep(10 * time.Minute)
		down.Store(true)

		for _, when := range []string{"as the refetch fails", "within five minutes of it"} {
			if err := k.read(t.Context(), ""); !errors.Is(err, port.ErrUnauthenticated) {
				t.Errorf("a key the kept set lacks, %s: %v, want ErrUnauthenticated", when, err)
			}
		}
	})
}

// TestReadActivity_fetchOutlivesItsCaller: a caller that hangs up during
// the one fetch in five minutes does not spend it, and a token whose key
// is cached is read while that fetch hangs.
func TestReadActivity_fetchOutlivesItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var held atomic.Bool

		gate := make(chan struct{})

		k := newKeysRig(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
			if r.URL.Path == keysPath && held.Load() {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}

			next.ServeHTTP(w, r)
		})

		old := k.service.Token(fakebf.ServiceURL)
		if err := k.read(t.Context(), old); err != nil {
			t.Fatal(err)
		}

		if err := k.service.RotateKey(); err != nil {
			t.Fatal(err)
		}

		time.Sleep(5 * time.Minute)
		held.Store(true)

		ctx, cancel := context.WithCancel(t.Context())

		var leaving sync.WaitGroup

		leaving.Go(func() { _ = k.read(ctx, "") })
		synctest.Wait()

		if err := k.read(t.Context(), old); err != nil {
			t.Errorf("a cached key while a fetch hangs: %v", err)
		}

		cancel()
		synctest.Wait()
		close(gate)
		leaving.Wait()
		synctest.Wait()

		if err := k.read(t.Context(), ""); err != nil {
			t.Errorf("the new key after its fetch's caller hung up: %v", err)
		}

		if got := k.service.KeyFetches(); got != 2 {
			t.Errorf("the key set was read %d times, want 2", got)
		}
	})
}

// TestReadActivity_keyWithoutEndorsements: a key that endorses no channel
// signs for none.
func TestReadActivity_keyWithoutEndorsements(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := newKeysRig(t, pass)
		k.service.Endorse()

		if err := k.read(t.Context(), ""); !errors.Is(err, port.ErrUnauthenticated) {
			t.Errorf("a key with no endorsements: %v, want ErrUnauthenticated", err)
		}
	})
}

// TestReadActivity_readsTheMetadata: the key set is read where the OpenID
// metadata names it, and metadata of another issuer, without RS256 or
// with a key set off https is unavailable.
func TestReadActivity_readsTheMetadata(t *testing.T) {
	const moved = "/v1/.well-known/keys-2"

	meta := func(issuer, jwks string, algs ...string) map[string]any {
		return map[string]any{"issuer": issuer, "jwks_uri": jwks, "id_token_signing_alg_values_supported": algs}
	}

	cases := map[string]struct {
		meta map[string]any
		want error
	}{
		"a moved key set":       {meta("https://api.botframework.com", "https://login.botframework.com"+moved, "RS256"), nil},
		"another issuer":        {meta("https://sts.windows.net/", "https://login.botframework.com"+moved, "RS256"), port.ErrUnavailable},
		"no RS256":              {meta("https://api.botframework.com", "https://login.botframework.com"+moved, "RS512"), port.ErrUnavailable},
		"a key set off https":   {meta("https://api.botframework.com", "http://login.botframework.com"+moved, "RS256"), port.ErrUnavailable},
		"a key set of no https": {meta("https://api.botframework.com", "login.botframework.com"+moved, "RS256"), port.ErrUnavailable},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				k := newKeysRig(t, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
					switch r.URL.Path {
					case metadataPath:
						_ = json.NewEncoder(w).Encode(tc.meta)
					case keysPath:
						http.NotFound(w, r)
					case moved:
						r.URL.Path = keysPath
						next.ServeHTTP(w, r)
					default:
						next.ServeHTTP(w, r)
					}
				})

				err := k.read(t.Context(), "")

				switch {
				case tc.want == nil && err != nil:
					t.Errorf("%s: %v, want the activity read", name, err)
				case tc.want != nil && !errors.Is(err, tc.want):
					t.Errorf("%s: %v, want %v", name, err, tc.want)
				}
			})
		})
	}
}

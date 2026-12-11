package realtime

import "net/http"

// SetupTimeout is the bound the tests check against.
const SetupTimeout = setupTimeout

// UseTransport sends r's handshakes through t, so that a test can put the
// provider on an in-memory network.
func (r *Realtime) UseTransport(t http.RoundTripper) { r.client.Transport = t }

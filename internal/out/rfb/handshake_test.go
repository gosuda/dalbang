package rfb_test

import (
	"errors"
	"net"
	"slices"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/fake/rfbserver"
	"gosuda.org/dalbang/internal/out/rfb"
)

func version(v string) []byte { return []byte("RFB " + v + "\n") }

// hello is the version exchange: what the server announces and what the
// client answers.
func hello(server, client string) []step {
	return []step{say(version(server)), hear(version(client))}
}

// pixelFormatMessage is the SetPixelFormat the client must send, byte for
// byte from RFC 6143 section 7.4 and 7.5.1: 32 bits, depth 24, little endian,
// true colour, 8-bit channels, red in the lowest byte.
func pixelFormatMessage() []byte {
	return lit(0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 0, 8, 16, 0, 0, 0)
}

func encodingsMessage(encodings ...uint32) []byte {
	msg := slices.Concat(lit(2, 0), be16(len(encodings)))
	for _, e := range encodings {
		msg = append(msg, be32(e)...)
	}

	return msg
}

func defaultEncodingsMessage() []byte {
	return encodingsMessage(wireZRLE, wireCopyRect, wireRaw, wireCursor, wireDesktopSize, wireExtendedDesktopSize, wireLastRect)
}

// firstRequest is the non-incremental FramebufferUpdateRequest for the whole desktop.
func firstRequest(w, h int) []byte {
	return slices.Concat(lit(3, 0, 0, 0, 0, 0), be16(w), be16(h))
}

func serverInit(w, h int, name string) []byte {
	format := lit(32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0)

	return slices.Concat(be16(w), be16(h), format, be32n(len(name)), []byte(name))
}

// challenge and answer are a VNC Authentication exchange for the password
// "password", the answer computed with crypto/des in a throwaway program.
func challenge() []byte { return lit(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15) }

func answer() []byte {
	return lit(0xb8, 0x66, 0x92, 0x41, 0x25, 0xc8, 0xee, 0xbb, 0x9d, 0xeb, 0xc1, 0xdb, 0x61, 0xc5, 0x38, 0xe2)
}

// afterSecurity is the rest of a handshake: ClientInit with the shared flag,
// ServerInit, then the client's setup messages.
func afterSecurity(encodings []byte) []step {
	return []step{
		hear(lit(1)),
		say(serverInit(8, 6, "desk")),
		hear(pixelFormatMessage(), encodings, firstRequest(8, 6)),
	}
}

func flow(parts ...[]step) []step { return slices.Concat(parts...) }

// noneHandshake is a complete version 3.8 handshake with security type None
// and the default encodings, for an 8x6 desktop named "desk".
func noneHandshake() []step {
	return flow(hello("003.008", "003.008"), []step{say(lit(1, 1)), hear(lit(1)), say(be32(0))},
		afterSecurity(defaultEncodingsMessage()))
}

type handshake struct {
	name  string
	cfg   rfb.Config
	steps []step
}

func handshakes() []handshake {
	password := rfb.Config{Password: "password"}
	vncAuth := []step{say(lit(1, 2)), hear(lit(2)), say(challenge()), hear(answer()), say(be32(0))}
	noneChoice := []step{say(lit(1, 1)), hear(lit(1))}
	enc := afterSecurity(defaultEncodingsMessage())

	return []handshake{
		{"3.8 none", rfb.Config{}, flow(hello("003.008", "003.008"), noneChoice, []step{say(be32(0))}, enc)},
		{"3.8 vnc authentication", password, flow(hello("003.008", "003.008"), vncAuth, enc)},
		{"3.8 password picks vnc authentication over none", password, flow(hello("003.008", "003.008"),
			[]step{say(lit(2, 1, 2)), hear(lit(2)), say(challenge()), hear(answer()), say(be32(0))}, enc)},
		{"3.7 none", rfb.Config{}, flow(hello("003.007", "003.007"), noneChoice, enc)},
		{"3.7 vnc authentication", password, flow(hello("003.007", "003.007"), vncAuth, enc)},
		{"3.3 none", rfb.Config{}, flow(hello("003.003", "003.003"), []step{say(be32(1))}, enc)},
		{"3.3 vnc authentication", password, flow(hello("003.003", "003.003"),
			[]step{say(be32(2), challenge()), hear(answer()), say(be32(0))}, enc)},
		{"3.889 is spoken as 3.8", rfb.Config{}, flow(hello("003.889", "003.008"), noneChoice, []step{say(be32(0))}, enc)},
		{"3.6 is spoken as 3.3", rfb.Config{}, flow(hello("003.006", "003.003"), []step{say(be32(1))}, enc)},
		{
			"configured encodings",
			rfb.Config{Encodings: []rfb.Encoding{rfb.EncZRLE, rfb.EncRaw, rfb.EncCursor}},
			flow(hello("003.008", "003.008"), noneChoice, []step{say(be32(0))},
				afterSecurity(encodingsMessage(wireZRLE, wireRaw, wireCursor))),
		},
		{
			"no encodings means raw alone",
			rfb.Config{Encodings: []rfb.Encoding{}},
			flow(hello("003.008", "003.008"), noneChoice, []step{say(be32(0))}, afterSecurity(encodingsMessage())),
		},
	}
}

// TestConnect_wireBytes checks every byte the client sends against RFC 6143,
// for each protocol version and security type it speaks.
func TestConnect_wireBytes(t *testing.T) {
	for _, h := range handshakes() {
		t.Run(h.name, func(t *testing.T) {
			c, err := connect(t, scripted(t, h.steps...), h.cfg)
			if err != nil {
				t.Fatalf("Connect: %v", err)
			}

			if c.Name() != "desk" {
				t.Errorf("Name() = %q, want %q", c.Name(), "desk")
			}
		})
	}
}

type failure struct {
	name  string
	cfg   rfb.Config
	steps []step
	is    error // the sentinel the error must wrap, if any
	text  string
}

func failures() []failure {
	reason := []byte("Too many authentication failures")
	text := slices.Concat(be32n(len(reason)), reason)
	vncChallenge := []step{say(lit(1, 2)), hear(lit(2)), say(challenge()), hear(answer())}
	password := rfb.Config{Password: "password"}

	return []failure{
		{"refused with a reason", rfb.Config{}, flow(hello("003.008", "003.008"), []step{say(lit(0), text)}), rfb.ErrAuth, string(reason)},
		{"3.3 refused with a reason", rfb.Config{}, flow(hello("003.003", "003.003"), []step{say(be32(0), text)}), rfb.ErrAuth, string(reason)},
		{"wrong password 3.8", password, flow(hello("003.008", "003.008"), vncChallenge, []step{say(be32(1), text)}), rfb.ErrAuth, string(reason)},
		{"wrong password 3.7", password, flow(hello("003.007", "003.007"), vncChallenge, []step{say(be32(1))}), rfb.ErrAuth, "password"},
		{"password missing", rfb.Config{}, flow(hello("003.008", "003.008"), []step{say(lit(1, 2)), hear(lit(2))}), rfb.ErrAuth, "password"},
		{"not RFB", rfb.Config{}, []step{say([]byte("HTTP/1.0 400"))}, rfb.ErrProtocol, "HTTP/1.0"},
		{"major version 4", rfb.Config{}, []step{say(version("004.000"))}, rfb.ErrProtocol, "004.000"},
		{"desktop too large", rfb.Config{}, flow(hello("003.008", "003.008"), []step{say(lit(1, 1)), hear(lit(1)), say(be32(0)), hear(lit(1)), say(serverInit(65535, 65535, "x"))}), rfb.ErrProtocol, "65535x65535"},
		{"desktop empty", rfb.Config{}, flow(hello("003.008", "003.008"), []step{say(lit(1, 1)), hear(lit(1)), say(be32(0)), hear(lit(1)), say(serverInit(0, 0, "x"))}), rfb.ErrProtocol, "0x0"},
		{
			"name longer than the limit",
			rfb.Config{},
			flow(hello("003.008", "003.008"), []step{
				say(lit(1, 1)), hear(lit(1)), say(be32(0)), hear(lit(1)),
				say(be16(8), be16(6), lit(32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0), be32(0xffffffff)),
			}),
			rfb.ErrProtocol, "limit",
		},
		{"unsupported encoding asked for", rfb.Config{Encodings: []rfb.Encoding{7}}, nil, nil, "encoding 7"},
	}
}

func TestConnect_failures(t *testing.T) {
	for _, f := range failures() {
		t.Run(f.name, func(t *testing.T) {
			_, err := connect(t, scripted(t, f.steps...), f.cfg)
			if err == nil {
				t.Fatal("Connect succeeded")
			}

			if f.is != nil && !errors.Is(err, f.is) {
				t.Errorf("error %q does not wrap %q", err, f.is)
			}

			if !strings.Contains(err.Error(), f.text) {
				t.Errorf("error %q does not mention %q", err, f.text)
			}
		})
	}
}

// TestConnect_unsupportedSecurity: a server that offers only types the client
// cannot do gets a typed error that names every type it offered.
func TestConnect_unsupportedSecurity(t *testing.T) {
	cases := []struct {
		name  string
		steps []step
		want  []rfb.SecurityType
	}{
		{"tls and vencrypt", flow(hello("003.008", "003.008"), []step{say(lit(2, 18, 19))}), []rfb.SecurityType{18, 19}},
		{"3.3 dictates tls", flow(hello("003.003", "003.003"), []step{say(be32(18))}), []rfb.SecurityType{18}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := connect(t, scripted(t, tc.steps...), rfb.Config{Password: "password"})

			var unsupported *rfb.UnsupportedSecurityError
			if !errors.As(err, &unsupported) {
				t.Fatalf("error %v is not an UnsupportedSecurityError", err)
			}

			if !slices.Equal(unsupported.Offered, tc.want) {
				t.Errorf("Offered = %v, want %v", unsupported.Offered, tc.want)
			}

			if !strings.Contains(err.Error(), "TLS (18)") {
				t.Errorf("error %q does not name TLS", err)
			}
		})
	}
}

// TestConnect_passwordRefusesNoAuthentication: a client given a password
// refuses a server that offers no authentication, so a VNC server that lost
// its password cannot pass for a guarded one.
func TestConnect_passwordRefusesNoAuthentication(t *testing.T) {
	cases := []struct {
		name   string
		server func(t *testing.T) net.Conn
	}{
		{"3.8 fake server without a password", func(t *testing.T) net.Conn {
			conn, _, _ := serve(t.Context(), t, rfbserver.Config{Image: testImage(8, 8)})
			return conn
		}},
		{"3.7 offers none", func(t *testing.T) net.Conn {
			return scripted(t, flow(hello("003.007", "003.007"), []step{say(lit(1, 1))})...)
		}},
		{"3.3 dictates none", func(t *testing.T) net.Conn {
			return scripted(t, flow(hello("003.003", "003.003"), []step{say(be32(1))})...)
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := connect(t, tc.server(t), rfb.Config{Password: randomPassword(t)})

			var refused *rfb.UnsupportedSecurityError
			if !errors.As(err, &refused) || !slices.Equal(refused.Offered, []rfb.SecurityType{rfb.SecurityNone}) {
				t.Fatalf("Connect() = %v, want an UnsupportedSecurityError that names only None", err)
			}
		})
	}
}

// TestConnect_vncAuthWithFake runs the password check against a server that
// computes its own expectation, so a client and server that agree only with
// each other still fail the known-answer test above.
func TestConnect_vncAuthWithFake(t *testing.T) {
	password := randomPassword(t)

	pair(t, rfbserver.Config{Image: testImage(8, 8), Password: password}, rfb.Config{Password: password})
	pair(t, rfbserver.Config{Image: testImage(8, 8), Password: password + "-tail"}, rfb.Config{Password: password + "-other"})

	end, _, _ := serve(t.Context(), t, rfbserver.Config{Image: testImage(8, 8), Password: password})

	_, err := connect(t, end, rfb.Config{Password: "Z" + password[1:]})
	if !errors.Is(err, rfb.ErrAuth) || !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("wrong password: error = %v, want ErrAuth with the server's reason", err)
	}
}

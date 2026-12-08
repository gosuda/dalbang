package rfb

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"

	"gosuda.org/dalbang/internal/out/rfb/vncauth"
)

// Minor numbers of the protocol versions the client speaks.
const (
	version33 = 3
	version37 = 7
	version38 = 8
)

const (
	maxName       = 1 << 16
	maxReason     = 1 << 12
	sharedDesktop = 1 // keeps other viewers connected; Xvnc disconnects them on an exclusive request
)

// handshake runs RFC 6143 section 7.1 and 7.2 up to ServerInit, tells the
// server the pixel format and encodings, and asks for the first frame.
func (c *Client) handshake(password string, encodings []Encoding) error {
	version, err := c.negotiateVersion()
	if err != nil {
		return err
	}

	if err := c.authenticate(version, password); err != nil {
		return err
	}

	if err := c.initialize(); err != nil {
		return err
	}

	setup := pixelFormatMessage()
	setup = appendEncodings(setup, encodings)
	setup = appendUpdateRequest(setup, false, c.fb.bounds())

	return c.send(setup)
}

func (c *Client) negotiateVersion() (int, error) {
	var b [12]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return 0, err
	}

	minor, err := parseVersion(b[:])
	if err != nil {
		return 0, err
	}

	version := version33

	switch {
	case minor >= version38:
		version = version38
	case minor == version37:
		version = version37
	}

	return version, c.send(fmt.Appendf(nil, "RFB 003.%03d\n", version))
}

func parseVersion(b []byte) (int, error) {
	if len(b) != 12 || string(b[:4]) != "RFB " || b[7] != '.' || b[11] != '\n' {
		return 0, fmt.Errorf("%w: server version %q", ErrProtocol, b)
	}

	major, errMajor := strconv.ParseUint(string(b[4:7]), 10, 16)
	minor, errMinor := strconv.ParseUint(string(b[8:11]), 10, 16)

	if errMajor != nil || errMinor != nil || major != 3 {
		return 0, fmt.Errorf("%w: server version %q", ErrProtocol, b)
	}

	return int(minor), nil
}

// authenticate picks the security type, runs it and reads SecurityResult.
func (c *Client) authenticate(version int, password string) error {
	offered, err := c.offeredSecurity(version)
	if err != nil {
		return err
	}

	kind, err := chooseSecurity(offered, password)
	if err != nil {
		return err
	}

	// Version 3.3 has the server dictate the type; later versions ask for ours.
	if version != version33 {
		if err := c.send([]byte{byte(kind)}); err != nil {
			return err
		}
	}

	if kind == SecurityVNC {
		if err := c.answerChallenge(password); err != nil {
			return err
		}
	}

	// None has no SecurityResult before version 3.8.
	if kind == SecurityVNC || version == version38 {
		return c.securityResult(version)
	}

	return nil
}

func (c *Client) offeredSecurity(version int) ([]SecurityType, error) {
	if version == version33 {
		n, err := c.readU32()
		if err != nil {
			return nil, err
		}

		if n == 0 {
			return nil, c.refusal()
		}

		if n > math.MaxUint8 {
			return nil, fmt.Errorf("%w: security type %d", ErrProtocol, n)
		}

		return []SecurityType{SecurityType(n)}, nil
	}

	count, err := c.br.ReadByte()
	if err != nil {
		return nil, err
	}

	if count == 0 {
		return nil, c.refusal()
	}

	raw := make([]byte, count)
	if _, err := io.ReadFull(c.br, raw); err != nil {
		return nil, err
	}

	offered := make([]SecurityType, count)
	for i, t := range raw {
		offered[i] = SecurityType(t)
	}

	return offered, nil
}

// chooseSecurity takes VNC Authentication alone when the caller has a
// password, since a server that offers None then runs without the
// authentication the caller relies on; without one it prefers None.
func chooseSecurity(offered []SecurityType, password string) (SecurityType, error) {
	accepted := []SecurityType{SecurityNone, SecurityVNC}
	if password != "" {
		accepted = []SecurityType{SecurityVNC}
	}

	for _, want := range accepted {
		if slices.Contains(offered, want) {
			return want, nil
		}
	}

	return 0, &UnsupportedSecurityError{Offered: offered}
}

// refusal reads the reason of a server that refuses before any security type
// is chosen, typically after too many failed attempts.
func (c *Client) refusal() error {
	reason, err := c.readReason()
	if err != nil {
		return err
	}

	return fmt.Errorf("%w: the server refused the connection: %s", ErrAuth, reason)
}

func (c *Client) answerChallenge(password string) error {
	if password == "" {
		return fmt.Errorf("%w: the server wants a password and the Config has none", ErrAuth)
	}

	var challenge [16]byte
	if _, err := io.ReadFull(c.br, challenge[:]); err != nil {
		return err
	}

	response := vncauth.Response(password, challenge)

	return c.send(response[:])
}

func (c *Client) securityResult(version int) error {
	status, err := c.readU32()
	if err != nil {
		return err
	}

	if status == 0 {
		return nil
	}

	if version != version38 {
		return fmt.Errorf("%w: the server rejected the password", ErrAuth)
	}

	reason, err := c.readReason()
	if err != nil {
		return err
	}

	return fmt.Errorf("%w: %s", ErrAuth, reason)
}

// initialize sends ClientInit and reads ServerInit. The pixel format in
// ServerInit is ignored: the client dictates its own right after.
func (c *Client) initialize() error {
	if err := c.send([]byte{sharedDesktop}); err != nil {
		return err
	}

	var b [24]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return err
	}

	name, err := c.readText(binary.BigEndian.Uint32(b[20:]), maxName)
	if err != nil {
		return err
	}

	c.name = name

	return c.fb.reset(int(binary.BigEndian.Uint16(b[0:])), int(binary.BigEndian.Uint16(b[2:])))
}

func (c *Client) readU32() (uint32, error) {
	var b [4]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return 0, err
	}

	return binary.BigEndian.Uint32(b[:]), nil
}

// readReason reads the length-prefixed reason string of a refusal.
func (c *Client) readReason() (string, error) {
	n, err := c.readU32()
	if err != nil {
		return "", err
	}

	return c.readText(n, maxReason)
}

// readText reads n bytes, refusing a length above limit before allocating.
func (c *Client) readText(n uint32, limit int) (string, error) {
	if int64(n) > int64(limit) {
		return "", fmt.Errorf("%w: text of %d bytes, limit %d", ErrProtocol, n, limit)
	}

	b := make([]byte, n)
	if _, err := io.ReadFull(c.br, b); err != nil {
		return "", err
	}

	return string(b), nil
}

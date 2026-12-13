//go:build linux || darwin

package gvx

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"
)

func TestAbsoluteDNSName_keepsGuestNamesOutOfSearchDomains(t *testing.T) {
	for _, name := range []string{"printer", "printer.", "www.example.com", "www.example.com."} {
		got := absoluteDNSName(name)
		if !strings.HasSuffix(got, ".") {
			t.Errorf("absoluteDNSName(%q) = %q, which the operating system can expand by its search domains", name, got)
		}
		if strings.TrimSuffix(got, ".") != strings.TrimSuffix(name, ".") {
			t.Errorf("absoluteDNSName(%q) = %q, which changes the queried labels", name, got)
		}
	}
}

func TestDNSBroker_usesTheSystemResolver(t *testing.T) {
	dir := shortDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "dns.sock")
	broker, err := listenDNSBroker(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer broker.close()

	client, err := dialDNSBroker(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()

	addrs, err := client.lookup(t.Context(), "localhost")
	if err != nil {
		t.Fatalf("lookup localhost through the system resolver: %v", err)
	}
	if !slices.ContainsFunc(addrs, netip.Addr.IsLoopback) {
		t.Errorf("localhost resolved to %v, want a loopback address", addrs)
	}

	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after the worker connected, the broker socket: %v, want it unlinked", err)
	}
}

func TestDNSBrokerClient_routesConcurrentResponses(t *testing.T) {
	server, clientConn := net.Pipe()
	defer server.Close()

	client := newDNSBrokerClient(clientConn)
	defer client.close()

	var serving sync.WaitGroup
	serving.Go(func() { serveOutOfOrderDNSResponses(server) })
	t.Cleanup(serving.Wait)

	answers := make(map[string]struct {
		addrs []netip.Addr
		err   error
	}, 2)

	var lookups errgroup.Group
	lookups.SetLimit(2)
	var write sync.Mutex

	for _, name := range []string{"first.example", "second.example"} {
		lookups.Go(func() error {
			addrs, err := client.lookup(t.Context(), name)
			write.Lock()
			answers[name] = struct {
				addrs []netip.Addr
				err   error
			}{addrs: addrs, err: err}
			write.Unlock()

			return nil
		})
	}
	_ = lookups.Wait()

	for name, want := range map[string]netip.Addr{
		"first.example":  netip.MustParseAddr("192.0.2.1"),
		"second.example": netip.MustParseAddr("192.0.2.2"),
	} {
		answer := answers[name]
		if answer.err != nil || !slices.Equal(answer.addrs, []netip.Addr{want}) {
			t.Errorf("lookup %q = %v, %v, want %s", name, answer.addrs, answer.err, want)
		}
	}
}

func serveOutOfOrderDNSResponses(conn net.Conn) {
	decode := json.NewDecoder(conn)
	encode := json.NewEncoder(conn)
	requests := make(map[string]dnsRequest, 2)

	for len(requests) < 2 {
		var req dnsRequest
		if err := decode.Decode(&req); err != nil {
			return
		}
		requests[req.Name] = req
	}

	for _, name := range []string{"second.example", "first.example"} {
		req := requests[name]
		addr := "192.0.2.1"
		if name == "second.example" {
			addr = "192.0.2.2"
		}
		_ = encode.Encode(dnsResponse{ID: req.ID, Addrs: []string{addr}})
	}
}

func TestDNSBrokerClient_preservesNXDOMAIN(t *testing.T) {
	server, clientConn := net.Pipe()
	defer server.Close()

	client := newDNSBrokerClient(clientConn)
	defer client.close()

	var serving sync.WaitGroup
	serving.Go(func() {
		decode := json.NewDecoder(server)
		encode := json.NewEncoder(server)

		var req dnsRequest
		if err := decode.Decode(&req); err != nil {
			return
		}
		_ = encode.Encode(dnsResponse{ID: req.ID, NotFound: true})
	})
	t.Cleanup(serving.Wait)

	_, err := client.lookup(t.Context(), "gone.example")
	var dnsErr *net.DNSError
	if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Fatalf("lookup = %v, want a DNS error that says the name does not exist", err)
	}
}

func TestDNSBrokerClient_closeUnblocksALookup(t *testing.T) {
	server, clientConn := net.Pipe()
	defer server.Close()

	client := newDNSBrokerClient(clientConn)

	answered := make(chan error, 1)
	var lookups errgroup.Group
	lookups.SetLimit(1)
	lookups.Go(func() error {
		_, err := client.lookup(t.Context(), "waiting.example")
		answered <- err

		return nil
	})

	client.close()

	select {
	case err := <-answered:
		if err == nil {
			t.Error("lookup after close succeeded without a resolver answer")
		}
	case <-time.After(time.Second):
		t.Fatal("a lookup still waits a second after the broker connection closed")
	}
	_ = lookups.Wait()
}

func TestDNSBroker_survivesTheMacOSLockdown(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the lockdown boundary is macOS Seatbelt")
	}

	dir := shortDir(t)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "dns.sock")
	broker, err := listenDNSBroker(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer broker.close()

	blockedPath := filepath.Join(dir, "blocked.sock")
	blocked, err := net.Listen("unix", blockedPath)
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(ctx, exe)
	cmd.Env = append(os.Environ(),
		"DALBANG_TEST_DNS_BROKER_LOCKDOWN=1",
		"DALBANG_TEST_DNS_BROKER_SOCKET="+path,
		"DALBANG_TEST_DNS_BROKER_BLOCKED="+blockedPath,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the locked helper failed: %v\n%s", err, out)
	}
}

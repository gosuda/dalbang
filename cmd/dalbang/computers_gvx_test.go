//go:build linux || darwin

package main

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/out/rfb"
)

// computerImage is an image file in a fresh data directory.
func computerImage(t *testing.T) (dataDir, image string) {
	t.Helper()

	dataDir, err := os.MkdirTemp("/tmp", "d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	image = filepath.Join(dataDir, "desktop.oci.tar")

	if err := os.WriteFile(image, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	return dataDir, image
}

// TestConfig_computersOffWithoutImage: without an image serve runs no
// computers, so the app answers their routes unavailable.
func TestConfig_computersOffWithoutImage(t *testing.T) {
	off, err := config{DataDir: t.TempDir()}.computers(nil)
	if err != nil || off.Host != nil || off.Screens != nil {
		t.Errorf("computers without an image = %+v, %v; want none", off, err)
	}
}

// TestConfig_computersOnWithImage: with an image the app gets a gvx host and
// the RFB screen dialer together.
func TestConfig_computersOnWithImage(t *testing.T) {
	dataDir, image := computerImage(t)

	on, err := config{DataDir: dataDir, Computers: computers{Image: image, Platform: defaultComputerPlatform()}}.computers(nil)
	if _, isGVX := on.Host.(*gvx.Host); err != nil || !isGVX || on.Screens != (rfb.Dialer{}) {
		t.Errorf("computers with an image = %+v, %v; want a gvx host and rfb.Dialer", on, err)
	}
}

// TestConfig_computersMissingImage: a missing image stops the start with an
// error that names it.
func TestConfig_computersMissingImage(t *testing.T) {
	dataDir, image := computerImage(t)
	missing := image + ".missing"

	_, err := config{DataDir: dataDir, Computers: computers{Image: missing, Platform: defaultComputerPlatform()}}.computers(nil)
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("computers with a missing image: %v, want an error naming it", err)
	}
}

// TestConfig_hostConfigCarriesTheLANList: the operator's list, as resolve
// reads it from the config, reaches the gvx host's config, so every
// computer may reach its ranges; with no list the host's is empty.
func TestConfig_hostConfigCarriesTheLANList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ranges []string
		want   bool
	}{
		{"a list", []string{"192.168.1.0/24"}, true},
		{"no list", nil, false},
	} {
		c := computers{Image: "/srv/desktop.oci.tar", LANAllowlist: tc.ranges}
		if err := c.resolve(); err != nil {
			t.Fatalf("%s: resolve: %v", tc.name, err)
		}

		lan := config{DataDir: "data", Computers: c}.hostConfig(nil).LAN
		if lan.Contains(netip.MustParseAddr("192.168.1.10")) != tc.want || lan.Contains(netip.MustParseAddr("192.168.2.1")) || lan.Empty() == tc.want {
			t.Errorf("%s: the host's LAN list is %+v, want 192.168.1.10 in it: %v, and 192.168.2.1 out", tc.name, lan, tc.want)
		}
	}
}

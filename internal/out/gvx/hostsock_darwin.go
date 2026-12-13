//go:build darwin

package gvx

import (
	"os"
	"path/filepath"
)

// hostSocketDir keeps control sockets out of the operator's data directory.
// macOS gives every user a private temporary directory, unlike /tmp, and its
// length does not grow with dataDir.
func hostSocketDir(string) string {
	return filepath.Join(os.TempDir(), "dalbang-run")
}

// hostDNSSocketDir holds the short-lived listener each worker connects to
// before lockdown. Keep it apart from the control sockets: either directory
// can be removed or recreated without the other's listeners.
func hostDNSSocketDir(string) string {
	return filepath.Join(os.TempDir(), "dalbang-dns")
}

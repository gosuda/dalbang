//go:build darwin

package gvx

import (
	"os"
	"path/filepath"
	"strconv"
)

// hostSocketDir keeps control sockets out of the operator's data directory.
// Its length does not grow with dataDir. The uid belongs in the name because
// service accounts without TMPDIR share /tmp.
func hostSocketDir(string) string {
	return hostTempDir("dalbang-run")
}

// hostDNSSocketDir holds the short-lived listener each worker connects to
// before lockdown. Keep it apart from the control sockets: either directory
// can be removed or recreated without the other's listeners.
func hostDNSSocketDir(string) string {
	return hostTempDir("dalbang-dns")
}

func hostTempDir(name string) string {
	return filepath.Join(os.TempDir(), name+"-"+strconv.Itoa(os.Getuid()))
}

//go:build linux

package gvx

import "path/filepath"

func hostSocketDir(dir string) string {
	return filepath.Join(dir, "run")
}

func hostDNSSocketDir(string) string { return "" }

package main

import (
	"fmt"
	"os"
	"testing"
)

// A test binary started as "<binary> <platform command>" runs that command,
// as the dalbang binary would: on Linux, serve's gvx host launches the test
// binary itself as each computer's worker.
func TestMain(m *testing.M) {
	if len(os.Args) >= 2 {
		if command, ok := platformCommands()[os.Args[1]]; ok {
			if err := command(os.Args[2:]); err != nil {
				fmt.Fprintf(os.Stderr, "dalbang %s: %v\n", os.Args[1], err)
				os.Exit(1)
			}

			os.Exit(0)
		}
	}

	os.Exit(m.Run())
}

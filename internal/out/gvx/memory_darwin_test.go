//go:build darwin

package gvx

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestComputerMemory_countsTheProcessTree(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "sleep 30 & wait")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	parent := cmd.Process.Pid
	child := sleepChild(t, parent)

	tree, err := computerMemory(parent)
	if err != nil {
		t.Fatalf("computerMemory() = %v", err)
	}

	want, err := externalRSS(parent, child)
	if err != nil {
		t.Fatal(err)
	}

	const slack = 256 << 10
	if diff := tree.RSS - want; diff < -slack || diff > slack {
		t.Errorf("computerMemory().RSS = %d bytes, ps reports %d for the shell and its child", tree.RSS, want)
	}
}

func sleepChild(t *testing.T, parent int) int {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		out, err := exec.Command("pgrep", "-P", strconv.Itoa(parent), "sleep").Output()
		if err == nil {
			child, _ := strconv.Atoi(strings.TrimSpace(string(out)))
			if child != 0 {
				return child
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("the test shell %d has no sleep child", parent)
	return 0
}

func externalRSS(pids ...int) (int64, error) {
	list := make([]string, len(pids))
	for i, pid := range pids {
		list[i] = strconv.Itoa(pid)
	}

	out, err := exec.Command("ps", "-o", "rss=", "-p", strings.Join(list, ",")).Output()
	if err != nil {
		return 0, fmt.Errorf("ps rss: %w", err)
	}

	var total int64
	for line := range strings.Lines(string(out)) {
		kb, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("ps rss %q: %w", line, err)
		}
		total += kb << 10
	}

	return total, nil
}

//go:build linux

package gvx_test

import (
	"errors"
	"testing"
	"testing/fstest"

	"gosuda.org/dalbang/internal/out/gvx"
	"gosuda.org/dalbang/internal/port"
)

func proc(stat, status, smaps string) map[string]string {
	return map[string]string{"stat": stat, "status": status, "smaps_rollup": smaps}
}

func procFS(procs map[string]map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{"self": &fstest.MapFile{Data: []byte("not a process")}}

	for pid, files := range procs {
		for name, body := range files {
			fsys[pid+"/"+name] = &fstest.MapFile{Data: []byte(body)}
		}
	}

	return fsys
}

// ownVM is a tree where every process has its own address space.
func ownVM(int, int) (bool, error) { return false, nil }

func TestTreeMemory_sumsTheWorkerTree(t *testing.T) {
	fsys := procFS(map[string]map[string]string{
		"100": proc("100 (dalbang) S 1 100 100 0", "Name:\tdalbang\nVmRSS:\t  1000 kB\n", "Rss: 1000 kB\nPss:\t 600 kB\n"),
		// A name with spaces and parentheses: the parent is 100, not "(b".
		"101": proc("101 (stub a) (b) S 100 100 100 0", "VmRSS:\t200 kB\n", "Pss: 50 kB\n"),
		"102": proc("102 (grandchild) R 101 100 100 0", "VmRSS:\t30 kB\n", "Pss: 7 kB\n"),
		// A kernel thread has no VmRSS line.
		"103": proc("103 (kworker) I 100 0 0 0", "Name:\tkworker\n", ""),
		"200": proc("200 (other) S 1 200 200 0", "VmRSS:\t99999 kB\n", "Pss: 99999 kB\n"),
		"1":   proc("1 (init) S 0 1 1 0", "VmRSS:\t5 kB\n", "Pss: 5 kB\n"),
	})

	got, err := gvx.TreeMemory(fsys, 100, ownVM)
	if err != nil {
		t.Fatalf("TreeMemory() = %v", err)
	}

	want := port.MemoryUsage{RSS: (1000 + 200 + 30) << 10, PSS: (600 + 50 + 7) << 10}
	if got != want {
		t.Fatalf("TreeMemory() = %+v, want %+v", got, want)
	}
}

func TestTreeMemory_skipsAProcessThatExited(t *testing.T) {
	fsys := procFS(map[string]map[string]string{
		"100": proc("100 (dalbang) S 1 100 100 0", "VmRSS:\t1000 kB\n", "Pss: 600 kB\n"),
		"101": {"stat": "101 (gone) Z 100 100 100 0"},
	})

	got, err := gvx.TreeMemory(fsys, 100, ownVM)
	if err != nil {
		t.Fatalf("TreeMemory() = %v", err)
	}

	if want := (port.MemoryUsage{RSS: 1000 << 10, PSS: 600 << 10}); got != want {
		t.Fatalf("TreeMemory() = %+v, want %+v", got, want)
	}
}

func TestTreeMemory_rejectsMalformedProcfs(t *testing.T) {
	tests := map[string]map[string]map[string]string{
		"stat without a name": {"100": proc("100 dalbang S 1", "VmRSS: 1 kB\n", "Pss: 1 kB\n")},
		"stat cut short":      {"100": proc("100 (dalbang) S", "VmRSS: 1 kB\n", "Pss: 1 kB\n")},
		"rss in pages":        {"100": proc("100 (dalbang) S 1", "VmRSS: 1 pages\n", "Pss: 1 kB\n")},
		"pss not a number":    {"100": proc("100 (dalbang) S 1", "VmRSS: 1 kB\n", "Pss: x kB\n")},
	}

	for name, procs := range tests {
		t.Run(name, func(t *testing.T) {
			if got, err := gvx.TreeMemory(procFS(procs), 100, ownVM); err == nil {
				t.Fatalf("TreeMemory() = %+v, nil; want an error", got)
			}
		})
	}
}

func TestTreeMemory_countsASharedAddressSpaceOnce(t *testing.T) {
	// A systrap stub (101) and its stub thread (102), a process of its own
	// that shares the stub's address space and so reports the same memory.
	fsys := procFS(map[string]map[string]string{
		"100": proc("100 (dalbang) S 1", "VmRSS:\t1000 kB\n", "Pss: 600 kB\n"),
		"101": proc("101 (stub) S 100", "VmRSS:\t300 kB\n", "Pss: 90 kB\n"),
		"102": proc("102 (stub) S 101", "VmRSS:\t300 kB\n", "Pss: 90 kB\n"),
	})
	sameVM := func(parent, child int) (bool, error) { return parent == 101 && child == 102, nil }

	got, err := gvx.TreeMemory(fsys, 100, sameVM)
	if err != nil {
		t.Fatalf("TreeMemory() = %v", err)
	}

	if want := (port.MemoryUsage{RSS: 1300 << 10, PSS: 690 << 10}); got != want {
		t.Fatalf("TreeMemory() = %+v, want %+v", got, want)
	}
}

func TestTreeMemory_failsWhenTheAddressSpaceCheckFails(t *testing.T) {
	fsys := procFS(map[string]map[string]string{
		"100": proc("100 (dalbang) S 1", "VmRSS:\t1000 kB\n", "Pss: 600 kB\n"),
		"101": proc("101 (stub) S 100", "VmRSS:\t300 kB\n", "Pss: 90 kB\n"),
	})
	denied := errors.New("kcmp denied")

	_, err := gvx.TreeMemory(fsys, 100, func(int, int) (bool, error) { return false, denied })
	if !errors.Is(err, denied) {
		t.Fatalf("TreeMemory() = %v, want the address-space error", err)
	}
}

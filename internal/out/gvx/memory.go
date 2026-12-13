//go:build linux

package gvx

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"gosuda.org/dalbang/internal/port"
)

// sameVMFunc reports whether a child process shares its parent's address
// space.
type sameVMFunc func(parent, child int) (bool, error)

func computerMemory(pid int) (port.MemoryUsage, error) {
	return treeMemory(os.DirFS("/proc"), pid, kcmpSameVM)
}

// treeMemory sums the memory of pid and its descendants as fsys, a procfs,
// reports them, each address space counted once: under systrap a stub process
// and its stub threads, which are processes too, share one address space and
// would otherwise count it once each. Within an address space, PSS splits each
// page shared with other address spaces among them, such as the guest memory
// that systrap stubs map from the Sentry, so the PSS sum counts it once; the
// RSS sum counts it in every address space that maps it. A process that exits
// during the walk is left out.
func treeMemory(fsys fs.FS, pid int, sameVM sameVMFunc) (port.MemoryUsage, error) {
	tree, err := descendants(fsys, pid)
	if err != nil {
		return port.MemoryUsage{}, err
	}

	var total port.MemoryUsage

	for _, p := range tree {
		if p.pid != pid {
			shared, err := sameVM(p.parent, p.pid)
			if err != nil {
				return port.MemoryUsage{}, err
			}

			if shared {
				continue
			}
		}

		mem, err := processMemory(fsys, p.pid)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return port.MemoryUsage{}, err
		}

		total.RSS += mem.RSS
		total.PSS += mem.PSS
	}

	return total, nil
}

func processMemory(fsys fs.FS, pid int) (port.MemoryUsage, error) {
	rss, err := kBField(fsys, strconv.Itoa(pid)+"/status", "VmRSS:")
	if err != nil {
		return port.MemoryUsage{}, err
	}

	pss, err := kBField(fsys, strconv.Itoa(pid)+"/smaps_rollup", "Pss:")
	if err != nil {
		return port.MemoryUsage{}, err
	}

	return port.MemoryUsage{RSS: rss, PSS: pss}, nil
}

type process struct{ pid, parent int }

// descendants lists pid and every process below it, parents first, from the
// parent field of each /proc/<pid>/stat.
func descendants(fsys fs.FS, pid int) ([]process, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("gvx: list processes: %w", err)
	}

	children := make(map[int][]int)

	for _, e := range entries {
		child, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}

		stat, err := fs.ReadFile(fsys, e.Name()+"/stat")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("gvx: read process %d: %w", child, err)
		}

		parent, err := parentPID(stat)
		if err != nil {
			return nil, fmt.Errorf("gvx: process %d: %w", child, err)
		}

		children[parent] = append(children[parent], child)
	}

	tree := []process{{pid: pid}}
	for i := 0; i < len(tree); i++ {
		for _, child := range children[tree[i].pid] {
			tree = append(tree, process{pid: child, parent: tree[i].pid})
		}
	}

	return tree, nil
}

// parentPID reads the fourth field of /proc/<pid>/stat. The second field is
// the command name in parentheses, which may itself hold spaces and
// parentheses, so the fields after it start at the last ')'.
func parentPID(stat []byte) (int, error) {
	_, after, found := bytes.CutLast(stat, []byte(")"))
	if !found {
		return 0, fmt.Errorf("stat %q has no command name", stat)
	}

	fields := strings.Fields(string(after))
	if len(fields) < 2 {
		return 0, fmt.Errorf("stat %q ends after the command name", stat)
	}

	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, fmt.Errorf("stat parent %q: %w", fields[1], err)
	}

	return ppid, nil
}

// kBField reads a "Key:   123 kB" line of a procfs file, in bytes. A kernel
// thread has no such line and counts as zero.
func kBField(fsys fs.FS, name, key string) (int64, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return 0, fmt.Errorf("gvx: read %s: %w", name, err)
	}

	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), key)
		if !ok {
			continue
		}

		num, unit, _ := strings.Cut(strings.TrimSpace(rest), " ")
		if unit != "kB" {
			return 0, fmt.Errorf("gvx: %s: %s unit %q, want kB", name, key, unit)
		}

		kb, err := strconv.ParseInt(num, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("gvx: %s: %s: %w", name, key, err)
		}

		return kb << 10, nil
	}

	return 0, nil
}

// kcmpSameVM asks the kernel whether two processes share one address space.
// A process that is already gone shares nothing.
func kcmpSameVM(a, b int) (bool, error) {
	const kcmpVM = 1

	r, _, errno := unix.Syscall6(unix.SYS_KCMP, uintptr(a), uintptr(b), kcmpVM, 0, 0, 0)

	switch {
	case errno == 0:
		return r == 0, nil
	case errors.Is(errno, unix.ESRCH):
		return false, nil
	default:
		return false, fmt.Errorf("gvx: compare the address spaces of %d and %d: %w", a, b, errno)
	}
}

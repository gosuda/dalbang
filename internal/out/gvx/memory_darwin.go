//go:build darwin

package gvx

import (
	"fmt"
	"math"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"

	"gosuda.org/dalbang/internal/port"
)

const procPIDTaskInfo = 4

var _ [96]byte = [unsafe.Sizeof(procTaskInfo{})]byte{}

type procBSDInfo struct {
	flags       uint32
	status      uint32
	xstatus     uint32
	pid         int32
	ppid        int32
	uid         uint32
	gid         uint32
	ruid        uint32
	rgid        uint32
	svuid       uint32
	svgid       uint32
	rfu         uint32
	comm        [16]byte
	name        [32]byte
	nfiles      uint32
	pgid        uint32
	pjobc       uint32
	tdev        uint32
	tpgid       uint32
	nice        int32
	startTVSec  uint64
	startTVUsec uint64
}

type procTaskInfo struct {
	virtualSize      uint64
	residentSize     uint64
	totalUser        uint64
	totalSystem      uint64
	threadsUser      uint64
	threadsSystem    uint64
	policy           int32
	faults           int32
	pageins          int32
	cowFaults        int32
	messagesSent     int32
	messagesReceived int32
	syscallsMach     int32
	syscallsUnix     int32
	csw              int32
	threadnum        int32
	numrunning       int32
	priority         int32
}

type libproc struct {
	listAllPIDs func(unsafe.Pointer, int32) int32
	pidInfo     func(int32, int32, uint64, unsafe.Pointer, int32) int32
}

var loadLibproc = sync.OnceValues(func() (libproc, error) {
	lib, err := purego.Dlopen("/usr/lib/libSystem.dylib", purego.RTLD_LAZY)
	if err != nil {
		return libproc{}, fmt.Errorf("gvx: open libSystem: %w", err)
	}

	var procs libproc
	if err := libprocSymbol(lib, "proc_listallpids", &procs.listAllPIDs); err != nil {
		return libproc{}, err
	}
	if err := libprocSymbol(lib, "proc_pidinfo", &procs.pidInfo); err != nil {
		return libproc{}, err
	}

	return procs, nil
})

func libprocSymbol(lib uintptr, name string, fptr any) error {
	sym, err := purego.Dlsym(lib, name)
	if err != nil {
		return fmt.Errorf("gvx: libSystem lacks %s: %w", name, err)
	}
	purego.RegisterFunc(fptr, sym)

	return nil
}

func computerMemory(pid int) (port.MemoryUsage, error) {
	procs, err := loadLibproc()
	if err != nil {
		return port.MemoryUsage{}, err
	}

	root, err := pid32(pid)
	if err != nil {
		return port.MemoryUsage{}, err
	}

	tree, err := processTree(procs, root)
	if err != nil {
		return port.MemoryUsage{}, err
	}

	var total port.MemoryUsage
	for i, p := range tree {
		mem, ok := procs.memory(p)
		if !ok {
			if i == 0 {
				return port.MemoryUsage{}, fmt.Errorf("gvx: process %d memory is unreadable", p)
			}
			continue
		}

		total.RSS += mem
		total.PSS += mem
	}

	return total, nil
}

func processTree(procs libproc, root int32) ([]int32, error) {
	pids, err := procs.allPIDs()
	if err != nil {
		return nil, err
	}

	children := make(map[int32][]int32)
	for _, candidate := range pids {
		info, ok := procs.bsdInfo(candidate)
		if !ok {
			continue
		}
		children[info.ppid] = append(children[info.ppid], info.pid)
	}

	tree := []int32{root}
	for i := 0; i < len(tree); i++ {
		tree = append(tree, children[tree[i]]...)
	}

	return tree, nil
}

func pid32(pid int) (int32, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return 0, fmt.Errorf("gvx: process ID %d is outside the macOS process ID range", pid)
	}

	return int32(pid), nil
}

func (procs libproc) allPIDs() ([]int32, error) {
	const maxProcesses = 1 << 20

	capacity := procs.listAllPIDs(nil, 0)
	if capacity <= 0 {
		return nil, fmt.Errorf("gvx: list processes")
	}
	if capacity > maxProcesses {
		return nil, fmt.Errorf("gvx: %d processes exceed the process list limit", capacity)
	}

	buf := make([]int32, int(capacity))
	count := procs.listAllPIDs(unsafe.Pointer(&buf[0]), capacity*4)
	if count < 0 || count > capacity {
		return nil, fmt.Errorf("gvx: list processes returned %d entries in a %d-entry buffer", count, capacity)
	}

	pids := make([]int32, 0, int(count))
	for _, pid := range buf[:int(count)] {
		if pid > 0 {
			pids = append(pids, pid)
		}
	}

	return pids, nil
}

func (procs libproc) bsdInfo(pid int32) (procBSDInfo, bool) {
	const flavor = 3

	var info procBSDInfo
	n := procs.pidInfo(pid, flavor, 0, unsafe.Pointer(&info), int32(unsafe.Sizeof(info)))

	return info, n == int32(unsafe.Sizeof(info))
}

func (procs libproc) memory(pid int32) (int64, bool) {
	var info procTaskInfo
	n := procs.pidInfo(pid, procPIDTaskInfo, 0, unsafe.Pointer(&info), int32(unsafe.Sizeof(info)))
	if n != int32(unsafe.Sizeof(info)) {
		return 0, false
	}
	if info.residentSize > math.MaxInt64 {
		return 0, false
	}

	return int64(info.residentSize), true
}

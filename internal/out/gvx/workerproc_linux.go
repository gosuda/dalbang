//go:build linux

package gvx

import (
	"context"
	"syscall"
)

func workerSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
}

func platformWorkerEnv(env []string) []string { return env }

func workerExecutable(context.Context) (string, func(), error) {
	return "/proc/self/exe", func() {}, nil
}

func watchParentDeath() {}

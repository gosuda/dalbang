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

func workerExecutable(context.Context) (string, error) { return "/proc/self/exe", nil }

func watchParentDeath() {}

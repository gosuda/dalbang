package main

import "runtime"

func defaultComputerPlatform() string {
	if runtime.GOOS == "darwin" {
		return "hvf"
	}

	return "kvm"
}

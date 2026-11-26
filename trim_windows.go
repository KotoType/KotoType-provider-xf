package main

import (
	"runtime/debug"
	"syscall"
)

var (
	kernel32                 = syscall.NewLazyDLL("kernel32.dll")
	procGetCurrentProcess    = kernel32.NewProc("GetCurrentProcess")
	procSetProcessWorkingSet = kernel32.NewProc("SetProcessWorkingSetSize")
)

func trimIdleMemory() {
	debug.FreeOSMemory()
	if h, _, _ := procGetCurrentProcess.Call(); h != 0 {
		_, _, _ = procSetProcessWorkingSet.Call(h, ^uintptr(0), ^uintptr(0))
	}
}

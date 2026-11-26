//go:build !windows

package main

import "runtime/debug"

func trimIdleMemory() {
	debug.FreeOSMemory()
}

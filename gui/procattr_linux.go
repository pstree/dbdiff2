//go:build linux

package main

import "syscall"

// sysProcAttr ties the diff inspector to this process: the kernel sends SIGTERM to the
// child when the gui dies, so a killed window or a closed desktop session never leaves a
// compare running in the background (it would keep scanning tables and block the next run).
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}

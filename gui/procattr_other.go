//go:build !linux

package main

import "syscall"

// sysProcAttr is a no-op on the platforms which have no Pdeathsig.
func sysProcAttr() *syscall.SysProcAttr {
	return nil
}

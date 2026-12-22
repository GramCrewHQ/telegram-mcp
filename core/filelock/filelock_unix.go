//go:build !windows

// Package filelock wraps the operating system's advisory file locks, which
// end with the process that holds them.
package filelock

import (
	"errors"
	"os"
	"syscall"
)

// Try takes an exclusive or shared lock on f without waiting and reports
// whether it got it. Closing f, or the end of the process, releases it.
func Try(f *os.File, exclusive bool) (bool, error) {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	for {
		switch err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EINTR):
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		default:
			return false, err
		}
	}
}

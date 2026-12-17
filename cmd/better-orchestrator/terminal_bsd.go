//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package main

import "golang.org/x/sys/unix"

// The ioctl requests that read and set the terminal state.
const (
	getTermios = unix.TIOCGETA
	setTermios = unix.TIOCSETA
)

//go:build linux

package main

import "golang.org/x/sys/unix"

// The ioctl requests that read and set the terminal state.
const (
	getTermios = unix.TCGETS
	setTermios = unix.TCSETS
)

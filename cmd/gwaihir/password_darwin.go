package main

import "golang.org/x/sys/unix"

const (
	readState  = unix.TIOCGETA
	writeState = unix.TIOCSETA
)

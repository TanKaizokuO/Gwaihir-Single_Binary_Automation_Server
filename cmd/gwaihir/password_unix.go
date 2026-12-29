//go:build linux || darwin

package main

import "golang.org/x/sys/unix"

// hideTyping stops a terminal from showing what is typed. It reports whether
// the file is a terminal at all.
func hideTyping(fd uintptr) (restore func(), terminal bool) {
	old, err := unix.IoctlGetTermios(int(fd), readState)
	if err != nil {
		return func() {}, false
	}
	hidden := *old
	hidden.Lflag &^= unix.ECHO
	hidden.Lflag |= unix.ICANON | unix.ISIG
	if unix.IoctlSetTermios(int(fd), writeState, &hidden) != nil {
		return func() {}, true
	}
	return func() { _ = unix.IoctlSetTermios(int(fd), writeState, old) }, true
}

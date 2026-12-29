//go:build unix

package app

import (
	"net"
	"syscall"
)

// listenPrivate opens a socket that only this user can use, from its first
// moment on.
func listenPrivate(path string) (*net.UnixListener, error) {
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)
	return net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
}

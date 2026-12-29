//go:build !unix

package app

import "net"

// listenPrivate opens a socket. The rights of the data folder protect it.
func listenPrivate(path string) (*net.UnixListener, error) {
	return net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
}

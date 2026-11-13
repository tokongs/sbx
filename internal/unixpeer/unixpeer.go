// Package unixpeer tells who is on the other end of a unix socket connection.
package unixpeer

import (
	"net"

	"golang.org/x/sys/unix"
)

// UID returns the user of the process on the other end of a unix socket connection: the one that connected, for a
// connection a listener accepted, and the one that listens, for a connection that was dialed.
func UID(c net.Conn) (int, bool) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, false
	}

	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, false
	}

	var (
		cred    *unix.Ucred
		credErr error
	)

	err = raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if err != nil || credErr != nil {
		return 0, false
	}

	return int(cred.Uid), true
}

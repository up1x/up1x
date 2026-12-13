package api

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// socketPeer returns the user id of the process at the other end of the
// unix socket c, as SO_PEERCRED tells.
func socketPeer(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("read the peer of the socket: %w", err)
	}
	var cred *unix.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, fmt.Errorf("read the peer of the socket: %w", err)
	}
	if credErr != nil {
		return 0, fmt.Errorf("read the peer of the socket: %w", credErr)
	}
	return int(cred.Uid), nil
}

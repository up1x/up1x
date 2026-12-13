package api

import "net"

// SetPeer makes Accept see uid as the user at the other end of every
// connection, and returns the function that undoes it.
func SetPeer(uid int) (restore func()) {
	old := peerUID
	peerUID = func(net.Conn) (int, error) { return uid, nil }
	return func() { peerUID = old }
}

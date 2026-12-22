package api

import "net"

// SetPeer makes Accept see uid as the user at the other end of every
// connection, and returns the function that undoes it.
func SetPeer(uid int) (restore func()) {
	old := peerUID
	peerUID = func(net.Conn) (int, error) { return uid, nil }
	return func() { peerUID = old }
}

// Rights returns the methods that say who may call them on a server.
func Rights() map[string]right { return rights }

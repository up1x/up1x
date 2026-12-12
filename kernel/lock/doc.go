// Package lock computes, reads and writes up1x.lock, the record of what a
// workspace has installed: each Package with its source, version and the
// digest of its content, and each of its Definitions with the digest of
// its schema.
//
// The lock is written the same way every time, so the same content always
// gives the same bytes, and it is replaced as a whole. Diff lists what
// differs between two locks, which a locked run refuses and an update
// shows before it writes.
package lock

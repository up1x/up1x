// Package store keeps the state of one workspace in a SQLite database: its
// objects, the revisions of their declared specs, a log of changes that
// watchers follow, the leases that let one Run at a time write an object,
// the logs of Runs, an append-only audit log, and blobs addressed by their
// digest.
//
// Only the kernel process opens a store. It writes through a single
// connection, so writes are serialized, and reads through a small pool of
// read-only connections. The database runs in WAL mode with synchronous=FULL:
// a committed write survives a crash, which matters because a Run is stored
// before any plugin is called for it.
//
// Every write goes through Tx. A write that would lose another writer's
// change fails with ErrConflict: updates and deletes carry the
// resourceVersion they were based on, and a different current value means
// someone else wrote in between.
//
// Spec, status and the other free-form parts of an object are stored as JSON
// text in the value model, so numbers come back with the text they were
// written with.
package store

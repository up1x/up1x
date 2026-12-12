package store

// migrations bring a store from one schema version to the next: entry i
// moves it from version i to version i+1. Entries are only ever appended, so
// a store created by an older binary can be brought up to date. A change to
// the JSON of a stored record appends an entry too, even an empty one, so
// that an older binary refuses the store instead of misreading it. Times are
// Unix nanoseconds.
var migrations = []string{
	// Objects, the revisions of their declared specs, and the change log.
	`
CREATE TABLE counters (
	name  TEXT PRIMARY KEY,
	value INTEGER NOT NULL
) STRICT;
INSERT INTO counters (name, value) VALUES ('resourceVersion', 0), ('compactedThrough', 0);

CREATE TABLE objects (
	uid              TEXT PRIMARY KEY,
	api_version      TEXT NOT NULL,
	kind             TEXT NOT NULL,
	namespace        TEXT NOT NULL,
	name             TEXT NOT NULL,
	resource_version INTEGER NOT NULL,
	record           TEXT NOT NULL,
	UNIQUE (api_version, kind, namespace, name)
) STRICT;

CREATE TABLE revisions (
	uid           TEXT NOT NULL REFERENCES objects (uid) ON DELETE CASCADE,
	number        INTEGER NOT NULL,
	spec          TEXT NOT NULL,
	principal     TEXT NOT NULL,
	field_manager TEXT NOT NULL,
	at            INTEGER NOT NULL,
	PRIMARY KEY (uid, number)
) STRICT;

CREATE TABLE changes (
	resource_version INTEGER PRIMARY KEY,
	type             TEXT NOT NULL,
	uid              TEXT NOT NULL,
	api_version      TEXT NOT NULL,
	kind             TEXT NOT NULL,
	namespace        TEXT NOT NULL,
	name             TEXT NOT NULL,
	at               INTEGER NOT NULL
) STRICT;
CREATE INDEX changes_at ON changes (at);
`,
	// Leases. A lease without an expiry lasts until it is released.
	`
INSERT INTO counters (name, value) VALUES ('fencingToken', 0);

CREATE TABLE leases (
	key     TEXT PRIMARY KEY,
	holder  TEXT NOT NULL,
	token   INTEGER NOT NULL,
	granted INTEGER NOT NULL,
	expires INTEGER
) STRICT;
`,
}

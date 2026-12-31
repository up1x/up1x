package store

// SchemaVersion is the version of what a store holds, which is the only one that this up1x
// opens. It goes up with each change of schema or of the JSON of a stored record, so that
// another up1x refuses the store instead of misreading it.
const SchemaVersion = 15

// schema makes the tables of a new store beside meta. Times are Unix nanoseconds.
const schema = `
CREATE TABLE counters (
	name  TEXT PRIMARY KEY,
	value INTEGER NOT NULL
) STRICT;
INSERT INTO counters (name, value) VALUES
	('resourceVersion', 0), ('compactedThrough', 0), ('fencingToken', 0), ('auditSeq', 0),
	('eventsDroppedThrough', 0), ('systemEventsThrough', 0), ('eventsBytes', 0);

-- Objects and the revisions of their declared specs.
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

-- A client that waits for a Run lists its children again and again, among all the Runs that
-- are kept, and the Runs on an object are listed by a label too. The indexes begin
-- with the kind and end with the name, as SQLite else prefers the key of the table,
-- which gives that order.
CREATE INDEX objects_child_of ON objects
	(api_version, kind, json_extract(record, '$.object.metadata.labels."up1x.dev/child-of"'), namespace, name)
	WHERE json_extract(record, '$.object.metadata.labels."up1x.dev/child-of"') IS NOT NULL;
CREATE INDEX objects_caused_by ON objects
	(api_version, kind, json_extract(record, '$.object.metadata.labels."up1x.dev/caused-by"'), namespace, name)
	WHERE json_extract(record, '$.object.metadata.labels."up1x.dev/caused-by"') IS NOT NULL;
CREATE INDEX objects_target ON objects
	(api_version, kind, json_extract(record, '$.object.metadata.labels."up1x.dev/target"'), namespace, name)
	WHERE json_extract(record, '$.object.metadata.labels."up1x.dev/target"') IS NOT NULL;

-- The objects that go with another one and are deleted with it, such as the Secrets the
-- kernel keeps for the sensitive values of an object.
CREATE INDEX objects_delete_with ON objects (json_extract(record, '$.deleteWith'))
	WHERE json_extract(record, '$.deleteWith') IS NOT NULL;

-- The change log, with the Run that made each change, if any.
CREATE TABLE changes (
	resource_version INTEGER PRIMARY KEY,
	type             TEXT NOT NULL,
	uid              TEXT NOT NULL,
	api_version      TEXT NOT NULL,
	kind             TEXT NOT NULL,
	namespace        TEXT NOT NULL,
	name             TEXT NOT NULL,
	at               INTEGER NOT NULL,
	run              TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX changes_at ON changes (at);

-- Leases. A lease without an expiry lasts until it is released.
CREATE TABLE leases (
	key     TEXT PRIMARY KEY,
	holder  TEXT NOT NULL,
	token   INTEGER NOT NULL,
	granted INTEGER NOT NULL,
	expires INTEGER
) STRICT;

-- The audit log.
CREATE TABLE audit (
	seq        INTEGER PRIMARY KEY,
	at         INTEGER NOT NULL,
	privileged INTEGER NOT NULL,
	record     TEXT NOT NULL
) STRICT;

CREATE INDEX audit_at ON audit (at);

CREATE TRIGGER audit_no_update BEFORE UPDATE ON audit
BEGIN
	SELECT RAISE(ABORT, 'audit entries cannot be changed');
END;

-- This also stops an insert that would replace an entry.
CREATE TRIGGER audit_append_after_last BEFORE INSERT ON audit
WHEN NEW.seq <= (SELECT MAX(seq) FROM audit)
BEGIN
	SELECT RAISE(ABORT, 'audit entries can only be added after the last one');
END;

-- Blobs and the logs of Runs. A blob is unreferenced since a time exactly when nothing
-- refers to it. A log entry holds its data or names the blob that does.
CREATE TABLE blobs (
	id                 INTEGER PRIMARY KEY,
	digest             TEXT UNIQUE,
	size               INTEGER NOT NULL,
	unreferenced_since INTEGER
) STRICT;

CREATE INDEX blobs_unreferenced ON blobs (unreferenced_since);

CREATE TABLE blob_chunks (
	blob INTEGER NOT NULL REFERENCES blobs (id) ON DELETE CASCADE,
	n    INTEGER NOT NULL,
	data BLOB NOT NULL,
	PRIMARY KEY (blob, n)
) STRICT;

CREATE TABLE blob_refs (
	owner TEXT NOT NULL REFERENCES objects (uid),
	blob  INTEGER NOT NULL REFERENCES blobs (id),
	PRIMARY KEY (owner, blob)
) STRICT;

CREATE INDEX blob_refs_blob ON blob_refs (blob);

CREATE TABLE log_streams (
	run    TEXT NOT NULL REFERENCES objects (uid) ON DELETE CASCADE,
	stream TEXT NOT NULL,
	bytes  INTEGER NOT NULL,
	PRIMARY KEY (run, stream)
) STRICT;

CREATE TABLE logs (
	run    TEXT NOT NULL REFERENCES objects (uid) ON DELETE CASCADE,
	seq    INTEGER NOT NULL,
	stream TEXT NOT NULL,
	at     INTEGER NOT NULL,
	data   BLOB,
	blob   INTEGER REFERENCES blobs (id),
	PRIMARY KEY (run, seq),
	CHECK ((data IS NULL) != (blob IS NULL))
) STRICT;

CREATE INDEX logs_blob ON logs (blob);

-- The plugin processes the kernel started, so that the next kernel can stop those left over.
CREATE TABLE processes (
	pid     INTEGER PRIMARY KEY,
	start   INTEGER NOT NULL,
	plugin  TEXT NOT NULL,
	started INTEGER NOT NULL
);

-- The values of Secrets, sealed with the key of the store, which the store itself never
-- holds. A value goes with its Secret. It is short when it has fewer characters than a
-- secret needs to be masked inside other text. Neither the value nor its length is kept.
CREATE TABLE secret_values (
	secret TEXT NOT NULL REFERENCES objects (uid) ON DELETE CASCADE,
	key    TEXT NOT NULL,
	sealed BLOB NOT NULL,
	short  INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (secret, key)
) STRICT;

-- Sensitive blobs, such as a plan a plugin can run exactly, sealed with
-- the key of the store. Each belongs to the object that wrote it, which
-- is a Run, and goes when the Run ends or is deleted.
CREATE TABLE sensitive_blobs (
	owner  TEXT NOT NULL REFERENCES objects (uid) ON DELETE CASCADE,
	digest TEXT NOT NULL,
	size   INTEGER NOT NULL,
	sealed BLOB NOT NULL,
	PRIMARY KEY (owner, digest)
) STRICT;

-- The event log. An event is kept as the JSON of its CloudEvent; source and id are unique.
-- depth is that of the Run the event was born from, if any.
CREATE TABLE events (
	seq    INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL,
	id     TEXT NOT NULL,
	at     INTEGER NOT NULL,
	event  BLOB NOT NULL,
	depth  INTEGER NOT NULL,
	UNIQUE (source, id)
) STRICT;
CREATE INDEX events_at ON events (at);

-- The tokens of the clients of a server, by the SHA-256 of each.
CREATE TABLE tokens (
	id        TEXT PRIMARY KEY,
	hash      BLOB NOT NULL UNIQUE,
	principal TEXT NOT NULL,
	created   INTEGER NOT NULL,
	expires   INTEGER NOT NULL
) STRICT;

-- The paths of webhooks, each with the object that has it.
CREATE TABLE webhooks (
	path TEXT PRIMARY KEY,
	uid  TEXT NOT NULL REFERENCES objects (uid) ON DELETE CASCADE
) STRICT;
CREATE INDEX webhooks_uid ON webhooks (uid);
`

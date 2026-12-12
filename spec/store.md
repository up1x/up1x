# Store

The kernel keeps the state of a workspace in its store: one SQLite
database in WAL mode with `synchronous=FULL`, which only the kernel
process opens. A write is on disk before the kernel goes on, so a Run
is stored before any plugin is called for it.

A store has an id, a version 7 UUID chosen when the store is created. A
store written by a newer up1x, whose schema version this up1x does not
know, is not opened.

## Objects

| Field | Value |
| --- | --- |
| `metadata.uid` | A version 7 UUID chosen when the object is created. Deleting an object and creating it again with the same name gives a new UID. |
| `metadata.resourceVersion` | A decimal integer, written as a string. Every write of an object in a store takes the next one, whatever its kind. A write that carries a resource version fails with a conflict when the object has another one by then. |
| `metadata.generation` | 1 when the object is created. It rises by one when the value of the effective spec changes. A number written another way, such as `0.10` for `0.1`, is the same value. |

The store keeps the spec as it was declared, with the text of every
number as written, and the effective spec beside it.

## Revisions

Each write that changes the declared spec as written, the text of
numbers included, adds a revision: the spec, the principal on whose
behalf the write was made, the field manager that made it, and the time.
Revisions are numbered from 1 for each object.

A revision is kept while it is one of the 50 latest of its object or is
younger than 90 days, whichever keeps more. Deleting an object deletes
its revisions.

## Changes

Every write of an object adds a change to the change log: `ADDED`,
`MODIFIED` or `DELETED`, the resource version of the write, and the
UID and identity of the object. A watch from a resource version first
replays the changes after it, then follows new ones as they are made.

The log keeps a change for 24 hours. A watch from a resource version
whose following changes are no longer in the log fails; list the
objects again and watch from the resource version of the list.

## Leases

A Run that may write an object holds a lease: on the object, or on
every object of its kind. A lease lasts until the Run releases it, also
across restarts of the kernel.

Each grant of a lease takes a fencing token, an integer higher than
every token the store has granted before, and has the id of the store as
its fencing scope. A tool that remembers the highest token it has seen
for a scope can refuse a request that carries a lower one. Tokens of
different scopes cannot be compared.

package outbox

// Schema creates the outbox table and its indexes. It is idempotent
// (CREATE ... IF NOT EXISTS) and written in the SQLite dialect: run it once
// at start-up or put it in a migration. The table is named outbox; times are
// Unix microseconds in UTC.
//
// A row is pending until it is published (published_at set) or
// dead-lettered (dead_at set). Each query of [Relay] and [Relay.Status] has a
// partial index of its own, so none scans the table of settled rows. Columns other than these two are managed by
// [Enqueue] and [Relay]; do not update them by hand.
const Schema = `CREATE TABLE IF NOT EXISTS outbox (
    id              TEXT    PRIMARY KEY,
    subject         TEXT    NOT NULL,
    type            TEXT    NOT NULL DEFAULT '',
    headers         TEXT    NOT NULL DEFAULT '{}',
    payload         BLOB    NOT NULL,
    created_at      INTEGER NOT NULL,
    next_attempt_at INTEGER NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 0,
    last_error      TEXT    NOT NULL DEFAULT '',
    published_at    INTEGER,
    dead_at         INTEGER
);
CREATE INDEX IF NOT EXISTS outbox_pending ON outbox (created_at)
    WHERE published_at IS NULL AND dead_at IS NULL;
CREATE INDEX IF NOT EXISTS outbox_failing ON outbox (created_at)
    WHERE published_at IS NULL AND last_error <> '';
CREATE INDEX IF NOT EXISTS outbox_published ON outbox (published_at)
    WHERE published_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS outbox_dead ON outbox (dead_at)
    WHERE dead_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS outbox_settled ON outbox (COALESCE(published_at, dead_at))
    WHERE published_at IS NOT NULL OR dead_at IS NOT NULL;`

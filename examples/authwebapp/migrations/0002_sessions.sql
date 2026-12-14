-- Browser sessions for auth/session. Only the digest of the cookie token is
-- stored. Times are Unix microseconds; 0 means "never".
CREATE TABLE sessions (
    id            TEXT PRIMARY KEY,
    digest        BLOB NOT NULL UNIQUE,
    csrf_secret   BLOB NOT NULL,
    user_id       TEXT NOT NULL,
    method        TEXT NOT NULL,
    provider      TEXT NOT NULL,
    scope         TEXT NOT NULL,
    auth_us       INTEGER NOT NULL,
    mfa_us        INTEGER NOT NULL,
    limited       INTEGER NOT NULL,
    created_us    INTEGER NOT NULL,
    last_seen_us  INTEGER NOT NULL,
    expires_us    INTEGER NOT NULL,
    ip            TEXT NOT NULL,
    user_agent    TEXT NOT NULL,
    data          TEXT NOT NULL,
    revoked_us    INTEGER NOT NULL,
    revoke_reason TEXT NOT NULL
);
CREATE INDEX sessions_user ON sessions (user_id, created_us);

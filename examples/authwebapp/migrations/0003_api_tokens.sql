-- API tokens for auth/token. Only the lookup digest is stored; it is NULL
-- for secretless records, which the UNIQUE index allows many of.
CREATE TABLE api_tokens (
    id           TEXT PRIMARY KEY,
    digest       BLOB UNIQUE,
    name         TEXT NOT NULL,
    owner_id     TEXT NOT NULL,
    parent_id    TEXT NOT NULL,
    purpose      TEXT NOT NULL,
    hint         TEXT NOT NULL,
    scope        TEXT NOT NULL,
    cidrs        TEXT NOT NULL,
    created_us   INTEGER NOT NULL,
    expires_us   INTEGER NOT NULL,
    last_used_us INTEGER NOT NULL,
    last_used_ip TEXT NOT NULL,
    revoked_us   INTEGER NOT NULL
);
CREATE INDEX api_tokens_owner ON api_tokens (owner_id, created_us);
CREATE INDEX api_tokens_parent ON api_tokens (parent_id);

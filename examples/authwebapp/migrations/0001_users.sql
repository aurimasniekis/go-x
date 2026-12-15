-- Accounts. password_hash is empty for accounts that only sign in with SSO.
-- The TOTP secret is stored as is here; a real app seals it (see README).
CREATE TABLE users (
    id             TEXT PRIMARY KEY,
    username       TEXT NOT NULL UNIQUE COLLATE NOCASE,
    password_hash  TEXT NOT NULL DEFAULT '',
    totp_secret    BLOB,
    totp_enabled   INTEGER NOT NULL DEFAULT 0 CHECK (totp_enabled IN (0, 1)),
    totp_last_step INTEGER NOT NULL DEFAULT 0,
    created_at     INTEGER NOT NULL
) STRICT;

-- Links an account to an identity at an OIDC provider: (issuer, subject)
-- identifies the person, never the e-mail address.
CREATE TABLE identities (
    issuer     TEXT NOT NULL,
    subject    TEXT NOT NULL,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (issuer, subject)
) STRICT;

-- Keyed digests of the recovery codes; used_at is 0 until the code is used.
CREATE TABLE recovery_codes (
    id      INTEGER PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    digest  BLOB NOT NULL,
    used_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX recovery_codes_user ON recovery_codes (user_id);

-- Role grants read by auth/rbac: subject is a user ID, domain is "app".
CREATE TABLE grants (
    subject TEXT NOT NULL,
    role    TEXT NOT NULL,
    domain  TEXT NOT NULL,
    PRIMARY KEY (subject, role, domain)
) STRICT;

package sqlusers

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Default table names. They are the names of [Schema].
const (
	// DefaultUsersTable holds the accounts.
	DefaultUsersTable = "auth_users"
	// DefaultUserRolesTable holds the roles given to accounts directly.
	DefaultUserRolesTable = "auth_user_roles"
	// DefaultGroupsTable holds the groups.
	DefaultGroupsTable = "auth_groups"
	// DefaultGroupRolesTable holds the roles of groups.
	DefaultGroupRolesTable = "auth_group_roles"
	// DefaultGroupMembersTable holds the group memberships.
	DefaultGroupMembersTable = "auth_group_members"
	// DefaultIdentitiesTable holds the linked SSO identities.
	DefaultIdentitiesTable = "auth_user_identities"
	// DefaultRecoveryCodesTable holds the digests of two-factor recovery
	// codes.
	DefaultRecoveryCodesTable = "auth_user_recovery_codes"
)

// Tables names the tables. An empty field means the default (see the
// Default...Table constants). Names must be plain identifiers (letters, digits
// and underscores, not starting with a digit), at most 64 bytes, no SQL
// keyword of SQLite (such as "groups"), and must differ from each other.
type Tables struct {
	// Users defaults to [DefaultUsersTable].
	Users string
	// UserRoles defaults to [DefaultUserRolesTable].
	UserRoles string
	// Groups defaults to [DefaultGroupsTable].
	Groups string
	// GroupRoles defaults to [DefaultGroupRolesTable].
	GroupRoles string
	// GroupMembers defaults to [DefaultGroupMembersTable].
	GroupMembers string
	// Identities defaults to [DefaultIdentitiesTable].
	Identities string
	// RecoveryCodes defaults to [DefaultRecoveryCodesTable].
	RecoveryCodes string
}

func defaultTables() Tables {
	return Tables{
		Users:         DefaultUsersTable,
		UserRoles:     DefaultUserRolesTable,
		Groups:        DefaultGroupsTable,
		GroupRoles:    DefaultGroupRolesTable,
		GroupMembers:  DefaultGroupMembersTable,
		Identities:    DefaultIdentitiesTable,
		RecoveryCodes: DefaultRecoveryCodesTable,
	}
}

const schemaUsers = `CREATE TABLE IF NOT EXISTS auth_users (
    id             TEXT    NOT NULL PRIMARY KEY,
    username       TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    display_name   TEXT    NOT NULL,
    email          TEXT    NOT NULL DEFAULT '',
    email_verified_at INTEGER NOT NULL DEFAULT 0,
    password_hash  TEXT    NOT NULL DEFAULT '',
    disabled_at    INTEGER NOT NULL DEFAULT 0,
    totp_secret    BLOB,
    totp_enabled   INTEGER NOT NULL DEFAULT 0 CHECK (totp_enabled IN (0, 1)),
    totp_last_step INTEGER NOT NULL DEFAULT 0,
    version        INTEGER NOT NULL DEFAULT 1,
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
) STRICT;
`

const schemaUserRoles = `CREATE TABLE IF NOT EXISTS auth_user_roles (
    user_id TEXT NOT NULL REFERENCES auth_users (id) ON DELETE CASCADE,
    role    TEXT NOT NULL CHECK (role <> ''),
    PRIMARY KEY (user_id, role)
) STRICT;
CREATE INDEX IF NOT EXISTS auth_user_roles_role ON auth_user_roles (role, user_id);
`

const schemaGroups = `CREATE TABLE IF NOT EXISTS auth_groups (
    id          TEXT    NOT NULL PRIMARY KEY,
    name        TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    description TEXT    NOT NULL DEFAULT '',
    version     INTEGER NOT NULL DEFAULT 1,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
) STRICT;
`

const schemaGroupRoles = `CREATE TABLE IF NOT EXISTS auth_group_roles (
    group_id TEXT NOT NULL REFERENCES auth_groups (id) ON DELETE CASCADE,
    role     TEXT NOT NULL CHECK (role <> ''),
    PRIMARY KEY (group_id, role)
) STRICT;
CREATE INDEX IF NOT EXISTS auth_group_roles_role ON auth_group_roles (role, group_id);
`

const schemaGroupMembers = `CREATE TABLE IF NOT EXISTS auth_group_members (
    group_id   TEXT    NOT NULL REFERENCES auth_groups (id) ON DELETE CASCADE,
    user_id    TEXT    NOT NULL REFERENCES auth_users (id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (group_id, user_id)
) STRICT;
CREATE INDEX IF NOT EXISTS auth_group_members_user ON auth_group_members (user_id);
`

const schemaIdentities = `CREATE TABLE IF NOT EXISTS auth_user_identities (
    issuer     TEXT    NOT NULL,
    subject    TEXT    NOT NULL,
    user_id    TEXT    NOT NULL REFERENCES auth_users (id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (issuer, subject)
) STRICT;
CREATE INDEX IF NOT EXISTS auth_user_identities_user ON auth_user_identities (user_id);
`

const schemaRecoveryCodes = `CREATE TABLE IF NOT EXISTS auth_user_recovery_codes (
    id      TEXT    NOT NULL PRIMARY KEY,
    user_id TEXT    NOT NULL REFERENCES auth_users (id) ON DELETE CASCADE,
    digest  BLOB    NOT NULL,
    used_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX IF NOT EXISTS auth_user_recovery_codes_user ON auth_user_recovery_codes (user_id);
`

// Schema is the SQL that creates the seven tables under their default names.
// It is idempotent (every statement is IF NOT EXISTS) and holds several
// statements separated by semicolons: run it with [Install], or copy it into
// your own migrations and check the result with [Verify]. For other table
// names use [SchemaFor].
//
// The tables are STRICT and rely on foreign keys (sqlitedb turns them on).
// Times are INTEGER Unix milliseconds in *_at columns, where 0 means not set.
const Schema = schemaUsers + schemaUserRoles + schemaGroups + schemaGroupRoles +
	schemaGroupMembers + schemaIdentities + schemaRecoveryCodes

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// sqlKeywords are the keywords of SQLite (https://www.sqlite.org/lang_keywords.html),
// each between spaces. The names are not quoted, so none can name a table.
const sqlKeywords = " abort action add after all alter always analyze and as asc attach autoincrement before begin " +
	"between by cascade case cast check collate column commit conflict constraint create cross current current_date " +
	"current_time current_timestamp database default deferrable deferred delete desc detach distinct do drop each " +
	"else end escape except exclude exclusive exists explain fail filter first following for foreign from full " +
	"generated glob group groups having if ignore immediate in index indexed initially inner insert instead " +
	"intersect into is isnull join key last left like limit match materialized natural no not nothing notnull null " +
	"nulls of offset on or order others outer over partition plan pragma preceding primary query raise range " +
	"recursive references regexp reindex release rename replace restrict returning right rollback row rows " +
	"savepoint select set table temp temporary then ties to transaction trigger unbounded union unique update " +
	"using vacuum values view virtual when where window with without "

// renamer returns a replacer from the default table names to t's, applied in
// one pass so that a custom name equal to another default is not renamed
// again. Index names are the table name plus a suffix, so they follow.
func renamer(t Tables) (*strings.Replacer, error) {
	d := defaultTables()
	seen := map[string]bool{}
	var pairs []string
	for _, f := range [][3]string{
		{"Users", d.Users, t.Users},
		{"UserRoles", d.UserRoles, t.UserRoles},
		{"Groups", d.Groups, t.Groups},
		{"GroupRoles", d.GroupRoles, t.GroupRoles},
		{"GroupMembers", d.GroupMembers, t.GroupMembers},
		{"Identities", d.Identities, t.Identities},
		{"RecoveryCodes", d.RecoveryCodes, t.RecoveryCodes},
	} {
		field, def, name := f[0], f[1], f[2]
		if !identRE.MatchString(name) {
			return nil, fmt.Errorf("sqlusers: table name %s %q is not a plain identifier: %w", field, name, ErrInvalidOption)
		}
		key := strings.ToLower(name)
		if strings.Contains(sqlKeywords, " "+key+" ") {
			return nil, fmt.Errorf("sqlusers: table name %s %q is an SQL keyword: %w", field, name, ErrInvalidOption)
		}
		if seen[key] {
			return nil, fmt.Errorf("sqlusers: two tables are named %q: %w", name, ErrInvalidOption)
		}
		seen[key] = true
		pairs = append(pairs, def, name)
	}
	return strings.NewReplacer(pairs...), nil
}

// SchemaFor returns [Schema] with the table and index names of the
// [WithTables] option. It returns an error wrapping [ErrInvalidOption] for an
// invalid or duplicate name.
func SchemaFor(opts ...Option) (string, error) {
	r, err := renamer(applyOptions(opts).tables)
	if err != nil {
		return "", err
	}
	return r.Replace(Schema), nil
}

type tableSpec struct {
	name string
	ddl  string
	cols []sqlitedb.Column
}

// specs lists the tables in an order that satisfies their references.
func specs(t Tables, r *strings.Replacer) []tableSpec {
	col := func(name, typ string) sqlitedb.Column { return sqlitedb.Column{Name: name, Type: typ, NotNull: true} }
	pk := func(name string, pos int) sqlitedb.Column {
		return sqlitedb.Column{Name: name, Type: "TEXT", NotNull: true, PK: pos}
	}
	text := func(name string) sqlitedb.Column { return col(name, "TEXT") }
	integer := func(name string) sqlitedb.Column { return col(name, "INTEGER") }
	return []tableSpec{
		{t.Users, r.Replace(schemaUsers), []sqlitedb.Column{
			pk("id", 1), text("username"), text("display_name"), text("email"),
			integer("email_verified_at"), text("password_hash"),
			integer("disabled_at"),
			{Name: "totp_secret", Type: "BLOB"},
			integer("totp_enabled"),
			integer("totp_last_step"), integer("version"), integer("created_at"), integer("updated_at"),
		}},
		{t.UserRoles, r.Replace(schemaUserRoles), []sqlitedb.Column{pk("user_id", 1), pk("role", 2)}},
		{t.Groups, r.Replace(schemaGroups), []sqlitedb.Column{
			pk("id", 1), text("name"), text("description"), integer("version"), integer("created_at"), integer("updated_at"),
		}},
		{t.GroupRoles, r.Replace(schemaGroupRoles), []sqlitedb.Column{pk("group_id", 1), pk("role", 2)}},
		{t.GroupMembers, r.Replace(schemaGroupMembers), []sqlitedb.Column{
			pk("group_id", 1), pk("user_id", 2), integer("created_at"),
		}},
		{t.Identities, r.Replace(schemaIdentities), []sqlitedb.Column{
			pk("issuer", 1), pk("subject", 2), text("user_id"), integer("created_at"),
		}},
		{t.RecoveryCodes, r.Replace(schemaRecoveryCodes), []sqlitedb.Column{
			pk("id", 1), text("user_id"), col("digest", "BLOB"), integer("used_at"),
		}},
	}
}

func resolveSpecs(db *sqlitedb.DB, opts []Option) ([]tableSpec, error) {
	if db == nil {
		return nil, fmt.Errorf("sqlusers: nil database: %w", ErrInvalidOption)
	}
	t := applyOptions(opts).tables
	r, err := renamer(t)
	if err != nil {
		return nil, err
	}
	return specs(t, r), nil
}

// Install creates the seven tables in db, in one transaction, and checks them.
// It is safe to call on every start. A table that already exists with other
// columns is not replaced: Install fails with an error wrapping
// [ErrSchemaMismatch]. It returns [ErrInvalidOption] for a nil db or a bad
// table name, and otherwise the database's error, wrapped.
func Install(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	tables, err := resolveSpecs(db, opts)
	if err != nil {
		return err
	}
	err = db.Tx(ctx, "sqlusers.install", func(tx *sqlitedb.Tx) error {
		for _, s := range tables {
			if err := sqlitedb.EnsureTable(ctx, tx, s.name, s.ddl, s.cols); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sqlusers: install schema: %w", err)
	}
	return nil
}

// Verify checks that the seven tables exist in db with the columns of
// [Schema], for applications that copy the SQL into their own migrations. It
// returns an error wrapping [ErrTableMissing] or [ErrSchemaMismatch] naming
// the table, and [ErrInvalidOption] for a nil db or a bad table name. It does
// not compare CHECK constraints, foreign keys, indexes or STRICT, on which the
// package relies: copy the SQL as it is.
func Verify(ctx context.Context, db *sqlitedb.DB, opts ...Option) error {
	tables, err := resolveSpecs(db, opts)
	if err != nil {
		return err
	}
	for _, s := range tables {
		if err := sqlitedb.VerifyTable(ctx, db.Read(), s.name, s.cols); err != nil {
			return fmt.Errorf("sqlusers: verify: %w", err)
		}
	}
	return nil
}

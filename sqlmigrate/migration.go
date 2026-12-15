package sqlmigrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
)

// Migration is one forward schema change, identified by its version.
//
// Exactly one of SQL and Func is set. SQL runs with a single ExecContext
// call inside the migration's transaction, so a file with several
// statements needs a driver that accepts them in one call (modernc.org/sqlite,
// mattn/go-sqlite3 and pgx without arguments do; go-sql-driver/mysql needs
// multiStatements=true). Func runs Go code in the same kind of transaction.
//
// A Migration is a plain value; the Migrator copies the ones it is given.
// See NoTransaction for the one kind that does not run in a transaction.
type Migration struct {
	// Version orders the migrations and identifies them in the
	// migrations table. It must be positive and unique.
	Version int64

	// Name is a label recorded with the version and used in logs and
	// errors, such as "create_users". It may be empty.
	Name string

	// SQL is the statement text to execute. Its checksum is recorded
	// when it is applied and compared on every later run.
	SQL string

	// Func applies the migration in Go. It must use tx and must not
	// commit or roll it back. Func migrations have no checksum. A panic in
	// Func is recovered: the transaction is rolled back, the connection is
	// released and Up returns a *MigrationError wrapping the panic value.
	Func func(ctx context.Context, tx *sql.Tx) error

	// NoTransaction runs the SQL directly on the database instead of in a
	// transaction, and records the version in a separate statement after
	// it succeeded. Load sets it for a file with a "-- +goose NO TRANSACTION"
	// or "-- +sqlmigrate NO TRANSACTION" line. Use it for statements that
	// SQLite or PostgreSQL refuse inside a transaction (VACUUM, PRAGMA
	// foreign_keys, CREATE INDEX CONCURRENTLY).
	//
	// The migration is not atomic: when it fails half way, what ran stays
	// applied, no version is recorded and the next Up runs it again from the
	// start, so write it to be safe to repeat (IF NOT EXISTS and similar).
	// WithAfterEach is not called for it, as there is no transaction. Only
	// SQL migrations can set it; New returns ErrInvalid for a Func migration
	// with NoTransaction.
	NoTransaction bool
}

// Checksum returns the checksum recorded for SQL migration text: the
// lowercase hex SHA-256 of sql with every CRLF line ending turned into LF,
// so a checkout that converts line endings does not count as an edit.
//
// Use it to repair a migrations table after a deliberate edit of an
// applied migration (see the refusals guide, refusals.md).
func Checksum(sql string) string {
	sum := sha256.Sum256([]byte(strings.ReplaceAll(sql, "\r\n", "\n")))
	return hex.EncodeToString(sum[:])
}

// checksum is the value recorded for m: Checksum(m.SQL), or "" for a Go
// migration.
func (m *Migration) checksum() string {
	if m.Func != nil {
		return ""
	}
	return Checksum(m.SQL)
}

// label is "version" or "version (name)" for errors.
func (m *Migration) label() string {
	return versionLabel(m.Version, m.Name)
}

func versionLabel(v int64, name string) string {
	if name == "" {
		return strconv.FormatInt(v, 10)
	}
	return strconv.FormatInt(v, 10) + " (" + name + ")"
}

// Load reads the SQL migrations in the root directory of fsys, typically an
// embed.FS narrowed with fs.Sub, and returns them sorted by version.
//
// A migration file is named <version>_<name>.sql, such as
// 0001_create_users.sql: the version is the decimal number before the first
// underscore (leading zeros allowed), the name is the rest. Versions of up
// to 18 digits fit, so timestamp versions such as 20260115123045123
// (17 digits, milliseconds) work. Up/down pairs are accepted in two
// layouts: <version>_<name>_up.sql and <version>_<name>.up.sql files are
// loaded with "_up" or ".up" dropped from the name, and
// <version>_<name>_down.sql and <version>_<name>.down.sql files are
// skipped. Subdirectories, files starting with "." and files
// not ending in ".sql" are ignored, so a README can sit next to the
// migrations.
//
// Files written for goose are accepted: when a file has a "-- +goose Up"
// line, only the text between it and "-- +goose Down" (or the end of the
// file) is used. A "-- +goose NO TRANSACTION" line, or the native
// "-- +sqlmigrate NO TRANSACTION", anywhere in the file sets
// Migration.NoTransaction. A "-- +goose ENVSUB" annotation is refused, since
// migrations are not templated.
//
// Load returns an error wrapping ErrInvalid for a .sql file whose name does
// not follow the pattern, a version that is not positive or fits no int64,
// two files with the same version, a file without SQL, or a goose
// annotation it does not support; and the fs error when fsys cannot be read.
func Load(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("sqlmigrate: read migrations: %w", err)
	}
	var out []Migration
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".sql") ||
			strings.HasSuffix(name, ".down.sql") || strings.HasSuffix(name, "_down.sql") {
			continue
		}
		version, label, err := parseName(name)
		if err != nil {
			return nil, err
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("sqlmigrate: read migration %s: %w", name, err)
		}
		body, noTx, err := upSection(string(b))
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrInvalid, name, err)
		}
		out = append(out, Migration{Version: version, Name: label, SQL: body, NoTransaction: noTx})
	}
	return validate(out)
}

// parseName splits a migration file name into its version and name.
func parseName(file string) (int64, string, error) {
	base, _ := strings.CutSuffix(file, ".sql")
	base, _ = strings.CutSuffix(base, ".up")
	num, name, ok := strings.Cut(base, "_")
	if ok && name != "up" {
		name, _ = strings.CutSuffix(name, "_up")
	}
	if !ok || num == "" || name == "" {
		return 0, "", fmt.Errorf("%w: migration file %q: want <version>_<name>.sql", ErrInvalid, file)
	}
	for i := range len(num) {
		if num[i] < '0' || num[i] > '9' {
			return 0, "", fmt.Errorf("%w: migration file %q: version %q is not a decimal number", ErrInvalid, file, num)
		}
	}
	v, err := strconv.ParseInt(num, 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("%w: migration file %q: version %s is too large", ErrInvalid, file, num)
	}
	if v <= 0 {
		return 0, "", fmt.Errorf("%w: migration file %q: version must be positive", ErrInvalid, file)
	}
	return v, name, nil
}

// gooseError is a problem with a goose annotation; Load wraps it with
// ErrInvalid and the file name.
type gooseError string

func (e gooseError) Error() string { return string(e) }

// upSection returns the part of a migration file to execute: the whole text
// without goose annotations, or the text between "-- +goose Up" and
// "-- +goose Down" when there are. noTx reports a NO TRANSACTION annotation
// anywhere in the file. It also refuses text with no SQL.
func upSection(text string) (body string, noTx bool, err error) {
	var (
		start, end = -1, -1
		pos        int
	)
	for pos < len(text) {
		line := text[pos:]
		next := len(text)
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
			next = pos + i + 1
		}
		if cmd, ok := gooseCommand(line); ok {
			switch strings.ToLower(cmd) {
			case "no transaction":
				noTx = true
			case "up":
				if start >= 0 {
					return "", false, gooseError("more than one -- +goose Up")
				}
				if end >= 0 {
					return "", false, gooseError("-- +goose Up after -- +goose Down")
				}
				if strings.TrimSpace(stripComments(text[:pos])) != "" {
					return "", false, gooseError("SQL before -- +goose Up")
				}
				start = next
			case "down":
				if start < 0 {
					return "", false, gooseError("-- +goose Down without -- +goose Up")
				}
				if end >= 0 {
					return "", false, gooseError("more than one -- +goose Down")
				}
				end = pos
			case "statementbegin", "statementend":
				// Comments to the database; the whole section runs in one call.
			default:
				return "", false, gooseError("unsupported annotation -- +goose " + cmd)
			}
		}
		pos = next
	}
	body = text
	if start >= 0 {
		if end < 0 {
			end = len(text)
		}
		body = text[start:end]
	}
	if strings.TrimSpace(stripComments(body)) == "" {
		return "", false, gooseError("no SQL")
	}
	return body, noTx, nil
}

// gooseCommand reports whether line is a goose or sqlmigrate annotation
// ("-- +goose Up", "-- +sqlmigrate NO TRANSACTION") and returns its command
// ("Up", "StatementBegin", "NO TRANSACTION").
func gooseCommand(line string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "--")
	if !ok {
		return "", false
	}
	rest = strings.TrimSpace(rest)
	if cmd, ok := strings.CutPrefix(rest, "+goose"); ok {
		return strings.TrimSpace(cmd), true
	}
	// The native marker only knows NO TRANSACTION; anything else is returned
	// with a prefix that the caller refuses as unsupported.
	if cmd, ok := strings.CutPrefix(rest, "+sqlmigrate"); ok {
		cmd = strings.TrimSpace(cmd)
		if strings.EqualFold(cmd, "no transaction") {
			return cmd, true
		}
		return "sqlmigrate " + cmd, true
	}
	return "", false
}

// stripComments removes "--" line comments, to tell whether text holds any
// SQL. It does not parse string literals: it only has to decide emptiness.
func stripComments(text string) string {
	var b strings.Builder
	for line := range strings.Lines(text) {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line)
	}
	return b.String()
}

// validate copies migs sorted by version and checks every migration.
func validate(migs []Migration) ([]Migration, error) {
	out := slices.Clone(migs)
	slices.SortStableFunc(out, func(a, b Migration) int {
		switch {
		case a.Version < b.Version:
			return -1
		case a.Version > b.Version:
			return 1
		}
		return 0
	})
	for i := range out {
		m := &out[i]
		switch {
		case m.Version <= 0:
			return nil, fmt.Errorf("%w: migration %s: version must be positive", ErrInvalid, m.label())
		case i > 0 && out[i-1].Version == m.Version:
			return nil, fmt.Errorf("%w: version %d is used by %q and %q", ErrInvalid, m.Version, out[i-1].Name, m.Name)
		case m.Func != nil && m.SQL != "":
			return nil, fmt.Errorf("%w: migration %s: set SQL or Func, not both", ErrInvalid, m.label())
		case m.Func != nil && m.NoTransaction:
			return nil, fmt.Errorf("%w: migration %s: NoTransaction needs SQL, not Func", ErrInvalid, m.label())
		case m.Func == nil && strings.TrimSpace(m.SQL) == "":
			return nil, fmt.Errorf("%w: migration %s: no SQL and no Func", ErrInvalid, m.label())
		}
	}
	return out, nil
}

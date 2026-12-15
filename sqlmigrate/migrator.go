package sqlmigrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// DefaultTable is the name of the table that records applied migrations
// unless WithTable names another.
const DefaultTable = "schema_migrations"

// DB is what a Migrator needs from a database. *sql.DB and *sql.Conn
// satisfy it; pass a *sql.Conn to run on one connection, for example while
// holding a session-scoped lock.
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// Migrator applies a fixed, validated set of migrations to databases.
//
// It records applied migrations in a STRICT table (DefaultTable unless
// WithTable names another) with the columns version (INTEGER, primary key),
// name (TEXT), checksum (TEXT, "" for Go migrations) and applied_at (INTEGER,
// Unix milliseconds, UTC); see Schema. Up and Install create the table when
// it is missing and refuse a table of the same name with other columns
// (ErrSchema); Verify runs that check alone. STRICT is SQLite syntax: for
// PostgreSQL or MySQL use WithStrict(false), which creates the table with
// BIGINT columns and no STRICT.
//
// A Migrator is immutable after New and safe for concurrent use. It does
// not coordinate several processes migrating one database at the same
// time: run Up from one process, or hold a database lock around it.
type Migrator struct {
	migrations  []Migration
	table       string
	createSQL   string
	selectSQL   string
	insertSQL   string
	strict      bool
	checksums   bool
	now         func() time.Time
	logger      *slog.Logger
	beforeApply func(ctx context.Context, from, to int64) error
	afterEach   func(ctx context.Context, tx *sql.Tx, m Migration) error
}

type options struct {
	snapshots   *snapshotConfig
	table       string
	strict      bool
	placeholder func(n int) string
	checksums   bool
	now         func() time.Time
	logger      *slog.Logger
	beforeApply func(ctx context.Context, from, to int64) error
	afterEach   func(ctx context.Context, tx *sql.Tx, m Migration) error
}

// Option configures a Migrator.
type Option func(*options)

// WithTable names the table that records applied migrations. The default
// is DefaultTable. The name is one identifier or schema.identifier of
// ASCII letters, digits and underscores, not starting with a digit; New
// returns ErrInvalid for anything else. It is used unquoted.
func WithTable(name string) Option {
	return func(o *options) { o.table = name }
}

// WithStrict chooses the shape of the migrations table. On (the default) it
// is a SQLite STRICT table with INTEGER columns, and Install and Verify
// compare the existing table's columns with it through
// PRAGMA table_info. Off creates a portable table with BIGINT columns and no
// STRICT clause, for PostgreSQL and MySQL (INTEGER is 32 bits there, too
// small for versions and millisecond times); Verify then only checks that
// the four columns can be selected.
func WithStrict(on bool) Option {
	return func(o *options) { o.strict = on }
}

// WithPlaceholder sets how the n-th (1-based) query argument is written in
// the statement that records a migration. The default writes "?" (SQLite,
// MySQL); PostgreSQL drivers need "$1", "$2", ...:
//
//	sqlmigrate.WithPlaceholder(func(n int) string { return "$" + strconv.Itoa(n) })
//
// A nil fn keeps the default.
func WithPlaceholder(fn func(n int) string) Option {
	return func(o *options) { o.placeholder = fn }
}

// WithChecksums turns the check of applied SQL migrations against their
// recorded checksums on (the default) or off. Checksums are recorded
// either way. With the check off, Status leaves Changed empty and Up does
// not return ErrChecksum.
func WithChecksums(on bool) Option {
	return func(o *options) { o.checksums = on }
}

// WithClock sets the clock that stamps applied_at, times each migration and
// names snapshots (see WithSnapshots). The default is time.Now; the value
// is stored in UTC. A nil fn keeps the default.
func WithClock(fn func() time.Time) Option {
	return func(o *options) { o.now = fn }
}

// WithNow is an alias of WithClock, kept for compatibility; use WithClock.
func WithNow(fn func() time.Time) Option { return WithClock(fn) }

// WithLogger logs each applied migration at Info level, with the
// attributes version, name and duration. Without a logger (the default)
// the Migrator logs nothing.
func WithLogger(l *slog.Logger) Option {
	return func(o *options) { o.logger = l }
}

// WithBeforeApply calls fn once per Up that has migrations to apply,
// before the first one, with the current version (0 for a new database)
// and the version Up migrates to. Use it to snapshot the database first.
// When fn returns an error, Up applies nothing and returns that error
// wrapped. The default is no hook.
func WithBeforeApply(fn func(ctx context.Context, from, to int64) error) Option {
	return func(o *options) { o.beforeApply = fn }
}

// WithAfterEach calls fn inside each migration's transaction, after the
// migration ran and before its version is recorded. Use it for checks
// such as SQLite's "PRAGMA foreign_key_check". When fn returns an error the
// transaction is rolled back and Up returns a *MigrationError. The default
// is no check.
func WithAfterEach(fn func(ctx context.Context, tx *sql.Tx, m Migration) error) Option {
	return func(o *options) { o.afterEach = fn }
}

// New returns a Migrator for migrations, sorted by version. The slice is
// copied. Migrations usually come from Load, from Go code, or both
// appended together.
//
// New returns an error wrapping ErrInvalid when a version is not positive
// or is used twice, a migration has neither or both of SQL and Func, or
// the WithTable name is not a plain identifier. An empty set is valid: Up
// then only checks the database.
func New(migrations []Migration, opts ...Option) (*Migrator, error) {
	o := options{table: DefaultTable, checksums: true, strict: true}
	for _, opt := range opts {
		opt(&o)
	}
	if !validTable(o.table) {
		return nil, fmt.Errorf("%w: table name %q", ErrInvalid, o.table)
	}
	migs, err := validate(migrations)
	if err != nil {
		return nil, err
	}
	if o.placeholder == nil {
		o.placeholder = func(int) string { return "?" }
	}
	if o.now == nil {
		o.now = time.Now
	}
	if o.snapshots != nil {
		if err := o.snapshots.validate(); err != nil {
			return nil, err
		}
		o.beforeApply = o.snapshots.hook(o.now, o.logger, o.beforeApply)
	}
	t := o.table
	return &Migrator{
		migrations: migs,
		table:      t,
		createSQL:  schemaSQL(t, o.strict),
		strict:     o.strict,
		selectSQL:  "SELECT version, name, checksum, applied_at FROM " + t + " ORDER BY version",
		insertSQL: "INSERT INTO " + t + " (version, name, checksum, applied_at) VALUES (" +
			o.placeholder(1) + ", " + o.placeholder(2) + ", " + o.placeholder(3) + ", " + o.placeholder(4) + ")",
		checksums:   o.checksums,
		now:         o.now,
		logger:      o.logger,
		beforeApply: o.beforeApply,
		afterEach:   o.afterEach,
	}, nil
}

// validTable reports whether name is an identifier or schema.identifier.
func validTable(name string) bool {
	schema, table, qualified := strings.Cut(name, ".")
	if qualified && !validIdent(schema) {
		return false
	}
	if !qualified {
		table = schema
	}
	return validIdent(table)
}

// validIdent reports whether s is ASCII letters, digits and underscores,
// not starting with a digit.
func validIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case c == '_', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// Latest returns the highest known version, or 0 when there are no
// migrations.
func (m *Migrator) Latest() int64 {
	if len(m.migrations) == 0 {
		return 0
	}
	return m.migrations[len(m.migrations)-1].Version
}

// Record is one applied migration as stored in the migrations table.
type Record struct {
	Version int64
	Name    string

	// Checksum is the recorded checksum: Checksum of the SQL that ran,
	// or "" for a Go migration or a row written by another tool.
	Checksum string

	// AppliedAt is when the migration was committed, in UTC.
	AppliedAt time.Time
}

// Status is the state of a database against the known migrations.
type Status struct {
	// Current is the highest applied version, 0 when none is.
	Current int64

	// Latest is the highest known version, 0 when there are none.
	Latest int64

	// Applied lists every recorded migration, ascending.
	Applied []Record

	// Pending lists the known migrations above Current, ascending: what
	// Up applies.
	Pending []Migration

	// TooNew lists applied versions above Latest (see ErrTooNew).
	TooNew []Record

	// Unknown lists applied versions at or below Latest that are not
	// known (see ErrUnknown).
	Unknown []Record

	// Changed lists applied SQL migrations whose checksum differs from
	// the known text (see ErrChecksum). Rows with an empty checksum and
	// Go migrations are not compared.
	Changed []Record

	// OutOfOrder lists known migrations below Current that were never
	// applied (see ErrOutOfOrder).
	OutOfOrder []Migration
}

// Err returns the first reason Up refuses to run, in this order:
// ErrTooNew, ErrUnknown, ErrChecksum, ErrOutOfOrder, each wrapped with the
// versions concerned. It returns nil when the database can be migrated.
func (s *Status) Err() error {
	switch {
	case len(s.TooNew) > 0:
		return fmt.Errorf("%w: applied %s, latest known %d; run a newer release or restore a backup",
			ErrTooNew, labels(s.TooNew), s.Latest)
	case len(s.Unknown) > 0:
		return fmt.Errorf("%w: %s", ErrUnknown, labels(s.Unknown))
	case len(s.Changed) > 0:
		return fmt.Errorf("%w: %s", ErrChecksum, labels(s.Changed))
	case len(s.OutOfOrder) > 0:
		return fmt.Errorf("%w: %s below current version %d; renumber above %d",
			ErrOutOfOrder, migrationLabels(s.OutOfOrder), s.Current, s.Current)
	}
	return nil
}

// Status reads the migrations table and compares it with the known
// migrations. It only reads: it never creates the table or writes
// anything, so it is safe on a read-only connection or replica. A missing
// table reads as "nothing applied" (the driver's "no such table" or "does
// not exist" error is recognized by its text). It returns an error when
// the database cannot be read and an error wrapping ErrSchema when the
// table exists with other columns than Schema (see Verify); what Up would
// refuse for the migrations themselves is in Status.Err.
func (m *Migrator) Status(ctx context.Context, db DB) (Status, error) {
	exists, err := m.check(ctx, db)
	if err != nil {
		return Status{}, err
	}
	if !exists {
		return m.status(nil), nil
	}
	applied, err := m.read(ctx, db)
	if err != nil {
		if isMissingTable(err, m.table) {
			return m.status(nil), nil
		}
		return Status{}, err
	}
	return m.status(applied), nil
}

// isMissingTable reports whether err says that the table named table
// (optionally schema-qualified) is absent, as SQLite ("no such table: t"),
// PostgreSQL ("relation \"t\" does not exist") and MySQL ("Table 'db.t'
// doesn't exist") word it. Messages about a column, a database or any
// other object, and messages that do not name the table, do not match.
func isMissingTable(err error, table string) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	if strings.Contains(s, "column") {
		return false
	}
	if !strings.Contains(s, "no such table") &&
		!strings.Contains(s, "does not exist") &&
		!strings.Contains(s, "doesn't exist") {
		return false
	}
	name := strings.ToLower(table)
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	words := strings.FieldsFunc(s, func(r rune) bool {
		return r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	return slices.Contains(words, name)
}

// status compares the applied records with the known migrations.
func (m *Migrator) status(applied []Record) Status {
	st := Status{Latest: m.Latest(), Applied: applied}
	if n := len(applied); n > 0 {
		st.Current = applied[n-1].Version
	}
	byVersion := make(map[int64]*Migration, len(m.migrations))
	for i := range m.migrations {
		byVersion[m.migrations[i].Version] = &m.migrations[i]
	}
	done := make(map[int64]bool, len(applied))
	for _, r := range applied {
		done[r.Version] = true
		known, ok := byVersion[r.Version]
		switch {
		case !ok && r.Version > st.Latest:
			st.TooNew = append(st.TooNew, r)
		case !ok:
			st.Unknown = append(st.Unknown, r)
		case m.checksums && r.Checksum != "":
			if sum := known.checksum(); sum != "" && sum != r.Checksum {
				st.Changed = append(st.Changed, r)
			}
		}
	}
	for _, mig := range m.migrations {
		switch {
		case done[mig.Version]:
		case mig.Version < st.Current:
			st.OutOfOrder = append(st.OutOfOrder, mig)
		default:
			st.Pending = append(st.Pending, mig)
		}
	}
	return st
}

func (m *Migrator) read(ctx context.Context, db DB) ([]Record, error) {
	rows, err := db.QueryContext(ctx, m.selectSQL)
	if err != nil {
		return nil, fmt.Errorf("sqlmigrate: read migrations table: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Record
	for rows.Next() {
		var (
			r  Record
			at int64
		)
		if err := rows.Scan(&r.Version, &r.Name, &r.Checksum, &at); err != nil {
			return nil, fmt.Errorf("sqlmigrate: read migrations table: %w", err)
		}
		r.AppliedAt = time.UnixMilli(at).UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlmigrate: read migrations table: %w", err)
	}
	return out, nil
}

// Result reports what Up did.
type Result struct {
	// From is the version before Up, To the version after it; they are
	// equal when nothing was applied.
	From, To int64

	// Applied lists the migrations Up applied, in order.
	Applied []Record
}

// Up applies the pending migrations in version order, each in its own
// transaction together with the row that records it.
//
// Before applying anything Up refuses, with the error from Status.Err, a
// database that has unknown or too new versions, changed SQL migrations
// (unless WithChecksums(false)) or pending migrations below its current
// version. When there is something to apply it calls the WithBeforeApply
// hook first.
//
// When a migration fails, Up stops and returns a *MigrationError; the
// migrations applied before it stay applied and are listed in the Result.
// Databases whose DDL is not transactional (MySQL) can be left with part
// of the failed migration applied; the same holds for a NoTransaction
// migration on any database, and no version is recorded for it. A table of the same name but other
// columns (for example golang-migrate's schema_migrations, or this module's
// table from before milliseconds) makes Up return an error wrapping
// ErrSchema and apply nothing; use WithTable to pick another name, or
// ImportLegacy.
// Up also stops, with the context's error
// wrapped, when ctx ends between migrations. A second Up with nothing
// pending only checks the database.
func (m *Migrator) Up(ctx context.Context, db DB) (Result, error) {
	if err := m.Install(ctx, db); err != nil {
		return Result{}, err
	}
	applied, err := m.read(ctx, db)
	if err != nil {
		return Result{}, err
	}
	st := m.status(applied)
	res := Result{From: st.Current, To: st.Current}
	if err := st.Err(); err != nil {
		return res, err
	}
	if len(st.Pending) == 0 {
		return res, nil
	}
	if m.beforeApply != nil {
		if err := m.beforeApply(ctx, st.Current, st.Latest); err != nil {
			return res, fmt.Errorf("sqlmigrate: before apply: %w", err)
		}
	}
	for i := range st.Pending {
		mig := &st.Pending[i]
		if err := ctx.Err(); err != nil {
			return res, fmt.Errorf("sqlmigrate: before migration %s: %w", mig.label(), err)
		}
		rec, err := m.apply(ctx, db, mig)
		if err != nil {
			return res, err
		}
		res.Applied = append(res.Applied, rec)
		res.To = rec.Version
	}
	return res, nil
}

// apply runs one migration in its own transaction.
func (m *Migrator) apply(ctx context.Context, db DB, mig *Migration) (Record, error) {
	start := m.now()
	fail := func(err error) (Record, error) {
		return Record{}, &MigrationError{Version: mig.Version, Name: mig.Name, Err: err}
	}
	if mig.NoTransaction {
		return m.applyNoTx(ctx, db, mig, start)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fail(fmt.Errorf("begin: %w", err))
	}
	if err := m.runSafe(ctx, tx, mig); err != nil {
		_ = tx.Rollback()
		return fail(err)
	}
	// Truncate to the stored precision so the Result matches what Status reads back.
	rec := Record{Version: mig.Version, Name: mig.Name, Checksum: mig.checksum(), AppliedAt: m.now().UTC().Truncate(time.Millisecond)}
	if _, err := tx.ExecContext(ctx, m.insertSQL, rec.Version, rec.Name, rec.Checksum, rec.AppliedAt.UnixMilli()); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, sql.ErrTxDone) {
			return fail(fmt.Errorf("migration committed or rolled back its transaction (a Func must not): %w", err))
		}
		return fail(fmt.Errorf("record version: %w", err))
	}
	if err := tx.Commit(); err != nil {
		return fail(fmt.Errorf("commit: %w", err))
	}
	m.logApplied(ctx, rec, start)
	return rec, nil
}

// applyNoTx runs a NoTransaction migration straight on db and records its
// version afterwards, so a failure never records a version.
func (m *Migrator) applyNoTx(ctx context.Context, db DB, mig *Migration, start time.Time) (Record, error) {
	fail := func(err error) (Record, error) {
		return Record{}, &MigrationError{Version: mig.Version, Name: mig.Name, Err: err}
	}
	if err := m.execSafe(ctx, db, mig.SQL); err != nil {
		return fail(err)
	}
	rec := Record{Version: mig.Version, Name: mig.Name, Checksum: mig.checksum(), AppliedAt: m.now().UTC().Truncate(time.Millisecond)}
	if _, err := db.ExecContext(ctx, m.insertSQL, rec.Version, rec.Name, rec.Checksum, rec.AppliedAt.UnixMilli()); err != nil {
		return fail(fmt.Errorf("record version (the migration itself ran and will run again): %w", err))
	}
	m.logApplied(ctx, rec, start)
	return rec, nil
}

// execSafe runs text on db, turning a panic into an error like runSafe.
func (m *Migrator) execSafe(ctx context.Context, db DB, text string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errMigrationPanic, r)
		}
	}()
	if _, err := db.ExecContext(ctx, text); err != nil {
		return fmt.Errorf("exec: %w", err)
	}
	return nil
}

// logApplied logs an applied migration when there is a logger.
func (m *Migrator) logApplied(ctx context.Context, rec Record, start time.Time) {
	if m.logger != nil {
		m.logger.LogAttrs(ctx, slog.LevelInfo, "sqlmigrate: migration applied",
			slog.Int64("version", rec.Version), slog.String("name", rec.Name),
			slog.Duration("duration", m.now().Sub(start)))
	}
}

// errMigrationPanic prefixes the error made from a panic in a migration.
var errMigrationPanic = errors.New("panic in migration")

// runSafe calls run and turns a panic into an error, so the caller can roll
// the transaction back and release its connection.
func (m *Migrator) runSafe(ctx context.Context, tx *sql.Tx, mig *Migration) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errMigrationPanic, r)
		}
	}()
	return m.run(ctx, tx, mig)
}

// run executes the migration body and the WithAfterEach check.
func (m *Migrator) run(ctx context.Context, tx *sql.Tx, mig *Migration) error {
	if mig.Func != nil {
		if err := mig.Func(ctx, tx); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, mig.SQL); err != nil {
		return fmt.Errorf("exec: %w", err)
	}
	if m.afterEach != nil {
		if err := m.afterEach(ctx, tx, *mig); err != nil {
			return fmt.Errorf("after each: %w", err)
		}
	}
	return nil
}

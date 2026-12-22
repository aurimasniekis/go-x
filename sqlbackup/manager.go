package sqlbackup

import (
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlmigrate"
)

// Manager creates, verifies, bundles, restores and prunes backups. Create it
// with [New]; the zero value uses every default. It is immutable and safe for
// concurrent use.
type Manager struct {
	driver   string
	table    string
	quick    bool
	fileMode fs.FileMode
	now      func() time.Time
	logger   *slog.Logger
}

// Option configures a [Manager].
type Option func(*Manager)

// WithDriver sets the database/sql driver used to read backups (default
// sqlitedb.DefaultDriver, "sqlite"). The caller registers it.
func WithDriver(name string) Option { return func(m *Manager) { m.driver = name } }

// WithMigrationsTable sets the table whose highest "version" is recorded as
// the schema version (default sqlmigrate.DefaultTable). The name is one
// identifier of letters, digits and underscores. A database without the
// table, or with a table that has no version column, has schema version 0.
// Use the same name when creating and verifying.
func WithMigrationsTable(name string) Option { return func(m *Manager) { m.table = name } }

// WithQuickCheck makes verification run PRAGMA quick_check instead of the
// slower, more thorough PRAGMA integrity_check.
func WithQuickCheck() Option { return func(m *Manager) { m.quick = true } }

// WithFileMode sets the permission bits of manifests, bundles and restored
// files (default 0600). A restored database keeps the mode of the one it
// replaces. Backup copies get their mode from the [Source]
// (sqlitedb.WithFileMode). Zero keeps the default.
func WithFileMode(mode fs.FileMode) Option { return func(m *Manager) { m.fileMode = mode.Perm() } }

// WithClock sets the clock behind manifest timestamps, backup file names and
// retention ages (default time.Now).
func WithClock(now func() time.Time) Option { return func(m *Manager) { m.now = now } }

// WithLogger makes the Manager log what it does to l. Without it the Manager
// is silent.
func WithLogger(l *slog.Logger) Option { return func(m *Manager) { m.logger = l } }

// New returns a Manager. It returns an error wrapping [ErrInvalidOption] for
// a migrations table name that is not an identifier.
func New(opts ...Option) (*Manager, error) {
	m := &Manager{}
	for _, o := range opts {
		if o != nil {
			o(m)
		}
	}
	if m.table != "" && !isIdentifier(m.table) {
		return nil, fmt.Errorf("%w: migrations table %q", ErrInvalidOption, m.table)
	}
	return m, nil
}

func isIdentifier(s string) bool {
	for i, r := range s {
		letter := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !letter && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return s != ""
}

func (m *Manager) driverName() string {
	if m.driver == "" {
		return sqlitedb.DefaultDriver
	}
	return m.driver
}

func (m *Manager) migrationsTable() string {
	if m.table == "" {
		return sqlmigrate.DefaultTable
	}
	return m.table
}

func (m *Manager) mode() fs.FileMode {
	if m.fileMode == 0 {
		return sqlitedb.DefaultFileMode
	}
	return m.fileMode
}

func (m *Manager) time() time.Time {
	if m.now == nil {
		return time.Now().UTC()
	}
	return m.now().UTC()
}

func (m *Manager) log() *slog.Logger {
	if m.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return m.logger
}

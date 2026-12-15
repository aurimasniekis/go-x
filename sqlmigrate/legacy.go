package sqlmigrate

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// TimeUnit is the unit of an integer applied_at column that ImportLegacy
// reads.
type TimeUnit int

// The units WithLegacyTimeUnit accepts. UnitAuto, the zero value, guesses
// per value from its size.
const (
	// UnitAuto picks the unit from the magnitude of each value: below 1e11
	// is seconds, below 1e14 milliseconds, below 1e17 microseconds and
	// anything larger nanoseconds. That is unambiguous for dates between 1973
	// and the year 5138.
	UnitAuto TimeUnit = iota
	UnitSeconds
	UnitMilliseconds
	UnitMicroseconds
	UnitNanoseconds
)

type legacyOptions struct {
	version, name, appliedAt string
	unit                     TimeUnit
}

// LegacyOption configures ImportLegacy.
type LegacyOption func(*legacyOptions)

// WithLegacyColumns names the columns of the legacy table. The defaults
// are "version", "name" and "applied_at". An empty name or appliedAt says
// the table has no such column: the name then comes from the known
// migration and the time is the Migrator's clock.
func WithLegacyColumns(version, name, appliedAt string) LegacyOption {
	return func(o *legacyOptions) { o.version, o.name, o.appliedAt = version, name, appliedAt }
}

// WithLegacyTimeUnit sets the unit of an integer (or numeric text)
// applied_at column, instead of guessing it per value (UnitAuto).
func WithLegacyTimeUnit(u TimeUnit) LegacyOption {
	return func(o *legacyOptions) { o.unit = u }
}

// ImportLegacy adopts the history of a database whose applied migrations
// are recorded in another table, once, so Up does not run them again. It
// reads legacyTable, which has a version column, optionally a name and an
// applied_at column (see WithLegacyColumns), and records each version in
// the Migrator's own table in its format: the name of the known migration
// (else the legacy name), a checksum recomputed from the known SQL
// migration text (empty for a Go migration or an unknown version), and
// applied_at in milliseconds.
//
// applied_at may be an INTEGER in seconds, milliseconds, microseconds or
// nanoseconds (guessed per value, or fixed with WithLegacyTimeUnit), TEXT
// holding such a number or a date (RFC 3339, "2006-01-02 15:04:05" with
// optional fraction and zone, or "2006-01-02"), a driver time value, or
// NULL or no column, which take the Migrator's clock. A value that cannot
// be read returns an error naming the version and imports nothing. Versions
// may be integers or numeric text.
//
// The table is created with Install first, so this is also how a database
// that has this module's table from before milliseconds is moved over:
// rename the old table (ALTER TABLE schema_migrations RENAME TO
// schema_migrations_old), then import it with WithLegacyTimeUnit(UnitMicroseconds).
// The legacy table may not be the Migrator's own table; it is not changed
// or dropped.
//
// Every insert happens in one transaction and versions that are already
// recorded are left alone, so ImportLegacy is idempotent and returns how
// many it added. Versions the Migrator does not know are imported too, so
// the next Up reports them (ErrTooNew or ErrUnknown) instead of hiding them.
// Recomputing the checksum records the text you have now: an edit made
// before the import is not reported afterwards.
//
// It returns ErrInvalid for a bad table or column name, and the driver's
// error when the legacy table cannot be read.
func (m *Migrator) ImportLegacy(ctx context.Context, db DB, legacyTable string, opts ...LegacyOption) (int, error) {
	o := legacyOptions{version: "version", name: "name", appliedAt: "applied_at"}
	for _, opt := range opts {
		opt(&o)
	}
	if !validTable(legacyTable) {
		return 0, fmt.Errorf("%w: legacy table name %q", ErrInvalid, legacyTable)
	}
	if strings.EqualFold(legacyTable, m.table) {
		return 0, fmt.Errorf("%w: legacy table %q is the migrations table itself; rename it first (ALTER TABLE ... RENAME TO ...)", ErrInvalid, legacyTable)
	}
	for _, c := range []string{o.version, o.name, o.appliedAt} {
		if c != "" && !validIdent(c) {
			return 0, fmt.Errorf("%w: legacy column name %q", ErrInvalid, c)
		}
	}
	if o.version == "" {
		return 0, fmt.Errorf("%w: legacy version column is required", ErrInvalid)
	}
	if err := m.Install(ctx, db); err != nil {
		return 0, err
	}
	have, err := m.read(ctx, db)
	if err != nil {
		return 0, err
	}
	had := make(map[int64]bool, len(have))
	for _, r := range have {
		had[r.Version] = true
	}
	rows, err := readLegacy(ctx, db, legacyTable, o)
	if err != nil {
		return 0, err
	}
	known := make(map[int64]*Migration, len(m.migrations))
	for i := range m.migrations {
		known[m.migrations[i].Version] = &m.migrations[i]
	}
	now := m.now().UTC().Truncate(time.Millisecond).UnixMilli()
	var todo []Record
	for _, r := range rows {
		if had[r.version] {
			continue
		}
		had[r.version] = true
		rec := Record{Version: r.version, Name: r.name}
		at := now
		if r.at != nil {
			t, err := legacyTime(r.at, o.unit)
			if err != nil {
				return 0, fmt.Errorf("sqlmigrate: import legacy version %d: %w", r.version, err)
			}
			at = t.UnixMilli()
		}
		if k := known[r.version]; k != nil {
			rec.Name, rec.Checksum = k.Name, k.checksum()
		}
		rec.AppliedAt = time.UnixMilli(at).UTC()
		todo = append(todo, rec)
	}
	if len(todo) == 0 {
		return 0, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("sqlmigrate: import legacy history: begin: %w", err)
	}
	for _, r := range todo {
		if _, err := tx.ExecContext(ctx, m.insertSQL, r.Version, r.Name, r.Checksum, r.AppliedAt.UnixMilli()); err != nil {
			_ = tx.Rollback()
			return 0, fmt.Errorf("sqlmigrate: import legacy version %d: %w", r.Version, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("sqlmigrate: import legacy history: commit: %w", err)
	}
	return len(todo), nil
}

type legacyRow struct {
	version int64
	name    string
	at      any
}

// readLegacy reads the legacy table ordered by version.
func readLegacy(ctx context.Context, db DB, table string, o legacyOptions) ([]legacyRow, error) {
	name, at := "''", "NULL"
	if o.name != "" {
		name = o.name
	}
	if o.appliedAt != "" {
		at = o.appliedAt
	}
	rows, err := db.QueryContext(ctx, "SELECT "+o.version+", "+name+", "+at+" FROM "+table+" ORDER BY "+o.version)
	if err != nil {
		return nil, fmt.Errorf("sqlmigrate: read legacy history %s (columns %s): %w", table,
			strings.Join([]string{o.version, orNone(o.name), orNone(o.appliedAt)}, ", "), err)
	}
	defer func() { _ = rows.Close() }()
	var out []legacyRow
	for rows.Next() {
		var v, n, a any
		if err := rows.Scan(&v, &n, &a); err != nil {
			return nil, fmt.Errorf("sqlmigrate: read legacy history %s: %w", table, err)
		}
		ver, err := legacyInt(v)
		if err != nil || ver <= 0 {
			return nil, fmt.Errorf("%w: legacy history %s: version %v is not a positive integer", ErrInvalid, table, v)
		}
		out = append(out, legacyRow{version: ver, name: legacyString(n), at: a})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlmigrate: read legacy history %s: %w", table, err)
	}
	return out, nil
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func legacyString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []byte:
		return string(x)
	}
	return fmt.Sprint(v)
}

func legacyInt(v any) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<63 {
			return int64(x), nil
		}
	case string:
		return parseInt(x)
	case []byte:
		return parseInt(string(x))
	}
	return 0, fmt.Errorf("%w: %v is not an integer", ErrInvalid, v)
}

// parseInt parses a decimal integer text.
func parseInt(s string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return n, nil
}

// legacyLayouts returns the date texts ImportLegacy reads, tried in order.
func legacyLayouts() []string {
	return []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02",
	}
}

// legacyTime converts one applied_at value.
func legacyTime(v any, unit TimeUnit) (time.Time, error) {
	switch x := v.(type) {
	case time.Time:
		return x.UTC(), nil
	case int64:
		return unitTime(float64(x), x, true, unit), nil
	case float64:
		return unitTime(x, 0, false, unit), nil
	case []byte:
		return legacyTime(string(x), unit)
	case string:
		s := strings.TrimSpace(x)
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return unitTime(float64(n), n, true, unit), nil
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return unitTime(f, 0, false, unit), nil
		}
		for _, l := range legacyLayouts() {
			if t, err := time.Parse(l, s); err == nil {
				return t.UTC(), nil
			}
		}
		return time.Time{}, fmt.Errorf("%w: applied_at %q is not a number or a date", ErrInvalid, x)
	}
	return time.Time{}, fmt.Errorf("%w: applied_at has unsupported type %T", ErrInvalid, v)
}

// unitTime turns a number in unit (or the guessed unit) into a time. whole
// and n carry the exact integer, to keep nanosecond precision.
func unitTime(f float64, n int64, whole bool, unit TimeUnit) time.Time {
	if unit == UnitAuto {
		switch a := math.Abs(f); {
		case a < 1e11:
			unit = UnitSeconds
		case a < 1e14:
			unit = UnitMilliseconds
		case a < 1e17:
			unit = UnitMicroseconds
		default:
			unit = UnitNanoseconds
		}
	}
	if !whole {
		n = int64(f)
	}
	switch unit {
	case UnitSeconds:
		return time.Unix(0, int64(f*1e9)).UTC()
	case UnitMilliseconds:
		return time.UnixMilli(n).UTC()
	case UnitMicroseconds:
		return time.UnixMicro(n).UTC()
	case UnitAuto, UnitNanoseconds:
	}
	return time.Unix(0, n).UTC()
}

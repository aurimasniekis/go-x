package revisions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Bounds of follower reports.
const (
	// MaxFollowerErrorSize is the longest [Follower.Error], in bytes.
	MaxFollowerErrorSize = 1024
	// MaxFollowerAge is the largest [Follower.MaxAge].
	MaxFollowerAge = 24 * time.Hour
	// DefaultMaxFollowers is how many followers of one name a [Store] keeps,
	// unless [WithMaxFollowers] says otherwise.
	DefaultMaxFollowers = 1000
	// DefaultMaxFollowedNames is how many names one follower ID can report
	// for, unless [WithMaxFollowedNames] says otherwise.
	DefaultMaxFollowedNames = 100
)

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Follower is what one process says about the document it serves. Everything
// but ConfirmedAt is the follower's own word; the store cannot check it.
type Follower struct {
	// ID names the process, such as a server's name: stable across restarts,
	// and of the same form as [Draft.Name].
	ID string
	// Name is the document.
	Name string
	// Sequence is the [Head.Sequence] of the newest head it applied, 0 when
	// it has applied none.
	Sequence uint64
	// Digest is the [Head.Digest] of that head. It is required when Sequence
	// is not 0 and must be empty when it is.
	Digest string
	// Pending is the work still running under an older revision, such as open
	// streams. It is not negative.
	Pending int
	// MaxAge is how long the follower serves a revision it cannot confirm,
	// such as the maximum age of its policy/live value. It is positive, at
	// most [MaxFollowerAge], and kept in whole milliseconds, rounded up.
	MaxAge time.Duration
	// ConfirmedAt is when the store took the report. [Store.Report] sets it
	// and ignores what it is given.
	ConfirmedAt time.Time
	// Error says why the newest revision was not applied: UTF-8 of at most
	// [MaxFollowerErrorSize] bytes, empty when nothing failed. It is stored
	// and shown as it is, so it must hold no secrets.
	Error string
}

// Convergence says who serves at least Sequence of Name, as of one moment. The
// followers of each list are ordered by ID.
//
// It knows only the followers that reported and were not forgotten. A process
// that should follow and never reported is in no list: compare with your own
// list of processes.
type Convergence struct {
	Name     string
	Sequence uint64
	// Applied reported within their MaxAge, serve at least Sequence and have
	// no pending work.
	Applied []Follower
	// Behind reported within their MaxAge and are not Applied: they may
	// serve something older.
	Behind []Follower
	// Silent were not heard of for longer than their MaxAge, whatever they
	// said last. A healthy follower refuses to serve by now; work it reported
	// as Pending may still be running.
	Silent []Follower
	// Diverged hold something the store does not: a sequence above the stored
	// one, or the stored one with another digest, as after a database was
	// restored from a backup. Each is also in Behind or Silent, never in
	// Applied.
	Diverged []Follower
}

// Done reports that no follower that is still heard of is Behind. It is true
// also when no follower is known at all, and it says nothing about the Pending
// work of Silent followers.
func (c Convergence) Done() bool { return len(c.Behind) == 0 }

// Report stores what a follower says, replacing what it said before about the
// same name. The store's clock gives ConfirmedAt. The tables of
// [FollowersSchema] must exist.
//
// The error wraps [ErrInvalidOption] for a field out of its bounds,
// [ErrFollowerLimit] when a new row would pass [WithMaxFollowers] or
// [WithMaxFollowedNames], or a database error. Report does not authenticate:
// over HTTP, [Handler] does.
func (s *Store) Report(ctx context.Context, f Follower) error {
	err := s.db.Tx(ctx, "revisions.report", func(tx *sqlitedb.Tx) error {
		return s.ReportTx(ctx, tx, f)
	})
	if err != nil {
		return txError("report", err)
	}
	return nil
}

// ReportTx is [Store.Report] in the caller's transaction q. It runs more than
// one statement: on any error the caller must roll q back. A *sql.DB is not a
// transaction and is an error wrapping [ErrInvalidOption].
func (s *Store) ReportTx(ctx context.Context, q Querier, f Follower) error {
	if err := checkTx(q); err != nil {
		return err
	}
	if err := checkFollower(f); err != nil {
		return err
	}
	what := fmt.Sprintf("report %q for %q", f.ID, f.Name)
	if err := s.checkRoom(ctx, q, f.Name, f.ID); err != nil {
		return wrap(what, err)
	}
	maxAge := f.MaxAge.Milliseconds()
	if f.MaxAge%time.Millisecond != 0 {
		maxAge++
	}
	_, err := q.ExecContext(ctx, "INSERT INTO "+s.cfg.tables.Followers+
		" (name, follower_id, sequence, digest, pending, max_age, confirmed_at, error) VALUES (?, ?, ?, ?, ?, ?, ?, ?)"+
		" ON CONFLICT (name, follower_id) DO UPDATE SET sequence = excluded.sequence, digest = excluded.digest,"+
		" pending = excluded.pending, max_age = excluded.max_age, confirmed_at = excluded.confirmed_at, error = excluded.error",
		f.Name, f.ID, int64(f.Sequence), f.Digest, f.Pending, maxAge, sqlitedb.Millis(s.cfg.now()), f.Error)
	if err != nil {
		return wrap(what, err)
	}
	return nil
}

// checkRoom refuses a row that would be new and one too many.
func (s *Store) checkRoom(ctx context.Context, q Querier, name, id string) error {
	var exists, ofName, ofID int
	err := q.QueryRowContext(ctx, "SELECT"+
		" EXISTS (SELECT 1 FROM "+s.cfg.tables.Followers+" WHERE name = ?1 AND follower_id = ?2),"+
		" (SELECT COUNT(*) FROM "+s.cfg.tables.Followers+" WHERE name = ?1),"+
		" (SELECT COUNT(*) FROM "+s.cfg.tables.Followers+" WHERE follower_id = ?2)", name, id).
		Scan(&exists, &ofName, &ofID)
	switch {
	case err != nil:
		return fmt.Errorf("count followers: %w", err)
	case exists != 0:
		return nil
	case ofName >= s.cfg.maxFollowers:
		return fmt.Errorf("%w: the name has %d followers", ErrFollowerLimit, ofName)
	case ofID >= s.cfg.maxFollowed:
		return fmt.Errorf("%w: the follower reports for %d names", ErrFollowerLimit, ofID)
	}
	return nil
}

func checkFollower(f Follower) error {
	if err := checkName(f.Name); err != nil {
		return err
	}
	if err := checkID(f.ID); err != nil {
		return err
	}
	var what string
	switch {
	case f.Sequence > math.MaxInt64:
		what = "sequence is too large"
	case f.Sequence == 0 && f.Digest != "":
		what = "a digest without a sequence"
	case f.Sequence != 0 && !digestRE.MatchString(f.Digest):
		what = "digest is not \"sha256:\" and 64 hex digits"
	case f.Pending < 0:
		what = "pending is negative"
	case f.MaxAge <= 0 || f.MaxAge > MaxFollowerAge:
		what = "maximum age is not positive and at most MaxFollowerAge"
	case len(f.Error) > MaxFollowerErrorSize || !utf8.ValidString(f.Error):
		what = "error is not UTF-8 of at most MaxFollowerErrorSize bytes"
	default:
		return nil
	}
	return fmt.Errorf("revisions: report: %w: %s", ErrInvalidOption, what)
}

func checkID(id string) error {
	if !nameRE.MatchString(id) {
		return fmt.Errorf("revisions: %w: invalid follower ID", ErrInvalidOption)
	}
	return nil
}

// Converged sorts the followers of name by whether they serve at least
// sequence, normally the [Head.Sequence] that an activation returned. Ask with
// the current sequence: a follower that holds a revision from before a
// restored backup, under a number the store has since passed, is not noticed.
//
// Ages are counted on the store's clock. The error wraps [ErrInvalidOption]
// for an invalid name or sequence, [ErrCorrupt], or a database error.
func (s *Store) Converged(ctx context.Context, name string, sequence uint64) (Convergence, error) {
	if err := checkName(name); err != nil {
		return Convergence{}, err
	}
	if sequence > math.MaxInt64 {
		return Convergence{}, fmt.Errorf("revisions: converged %q: %w: sequence is too large", name, ErrInvalidOption)
	}
	var c Convergence
	err := s.db.ReadTx(ctx, "revisions.converged", func(tx *sqlitedb.Tx) error {
		// The function can run again.
		c = Convergence{Name: name, Sequence: sequence}
		return s.converged(ctx, tx, &c)
	})
	if err != nil {
		return Convergence{}, txError(fmt.Sprintf("converged %q", name), err)
	}
	return c, nil
}

func (s *Store) converged(ctx context.Context, tx *sqlitedb.Tx, c *Convergence) error {
	// The head the store holds now, to find the followers that hold another.
	var (
		current int64
		digest  sql.Null[string]
	)
	err := tx.QueryRowContext(ctx, "SELECT h.sequence, r.digest FROM "+s.cfg.tables.Heads+" AS h LEFT JOIN "+
		s.cfg.tables.Revisions+" AS r ON r.name = h.name AND r.number = h.active WHERE h.name = ?", c.Name).
		Scan(&current, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err == nil && (current < 0 || (current > 0 && !digest.Valid)) {
		err = ErrCorrupt
	}
	if err != nil {
		return wrap(fmt.Sprintf("converged %q: head", c.Name), err)
	}
	rows, err := tx.QueryContext(ctx, "SELECT follower_id, sequence, digest, pending, max_age, confirmed_at, error FROM "+
		s.cfg.tables.Followers+" WHERE name = ? ORDER BY follower_id", c.Name)
	if err != nil {
		return wrap(fmt.Sprintf("converged %q: followers", c.Name), err)
	}
	defer func() { _ = rows.Close() }()
	now := sqlitedb.Millis(s.cfg.now())
	for rows.Next() {
		f := Follower{Name: c.Name}
		var held, maxAge, confirmed int64
		if err := rows.Scan(&f.ID, &held, &f.Digest, &f.Pending, &maxAge, &confirmed, &f.Error); err != nil {
			return wrap(fmt.Sprintf("converged %q: followers", c.Name), err)
		}
		f.Sequence, f.MaxAge = uint64(held), time.Duration(maxAge)*time.Millisecond
		f.ConfirmedAt = sqlitedb.FromMillis(confirmed)
		diverged := held > current || (held > 0 && held == current && f.Digest != digest.V)
		if diverged {
			c.Diverged = append(c.Diverged, f)
		}
		switch {
		case now-confirmed > maxAge:
			c.Silent = append(c.Silent, f)
		case !diverged && f.Sequence >= c.Sequence && f.Pending == 0:
			c.Applied = append(c.Applied, f)
		default:
			c.Behind = append(c.Behind, f)
		}
	}
	if err := rows.Err(); err != nil {
		return wrap(fmt.Sprintf("converged %q: followers", c.Name), err)
	}
	return nil
}

// Forget removes what the follower id said about name, for a process that is
// gone for good. Forgetting one that is not known is not an error. A follower
// that still runs is back with its next report. The error wraps
// [ErrInvalidOption] or a database error.
func (s *Store) Forget(ctx context.Context, name, id string) error {
	err := s.db.Tx(ctx, "revisions.forget", func(tx *sqlitedb.Tx) error {
		return s.ForgetTx(ctx, tx, name, id)
	})
	if err != nil {
		return txError("forget", err)
	}
	return nil
}

// ForgetTx is [Store.Forget] in the caller's transaction q.
func (s *Store) ForgetTx(ctx context.Context, q Querier, name, id string) error {
	if err := checkTx(q); err != nil {
		return err
	}
	if err := checkName(name); err != nil {
		return err
	}
	if err := checkID(id); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, "DELETE FROM "+s.cfg.tables.Followers+" WHERE name = ? AND follower_id = ?", name, id)
	if err != nil {
		return wrap(fmt.Sprintf("forget %q for %q", id, name), err)
	}
	return nil
}

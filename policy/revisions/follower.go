package revisions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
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
	// most [MaxFollowerAge], and kept in whole milliseconds, rounded up. It
	// counts from the start of the load that confirmed the revision, as
	// policy/live does.
	MaxAge time.Duration
	// ConfirmedAt is when the store took the report. [Store.Report] sets it
	// and ignores what it is given.
	ConfirmedAt time.Time
	// Error says why the newest revision was not applied: UTF-8 of at most
	// [MaxFollowerErrorSize] bytes, empty when nothing failed. It must hold no
	// secrets. [Store.Report] replaces control characters, line breaks
	// included, with spaces. It is still the follower's text: do not trust it,
	// and escape it for where you show it.
	Error string
}

// Convergence says who serves at least Sequence of Name, as of one moment. Every
// known follower is in exactly one of Applied, Behind and Silent, and each list
// is ordered by ID. The zero Convergence is neither [Convergence.Done] nor
// [Convergence.Expired].
//
// It knows only the followers that reported and were not forgotten. A process
// that should follow and never reported is in no list: ask
// [Convergence.Missing].
type Convergence struct {
	Name     string
	Sequence uint64
	// Applied reported within their MaxAge, serve at least Sequence and have
	// no pending work.
	Applied []Follower
	// Behind are neither Applied nor Silent: they may serve something older.
	// Shortly after an activation it can also hold one that reported Sequence
	// with nothing pending and then missed its next report.
	Behind []Follower
	// Silent are those for which both the last report and the activation of
	// the current head are more than their MaxAge ago, whatever they said
	// last. A healthy one refuses to serve what it held before that
	// activation; work it reported as Pending may still be running.
	Silent []Follower
	// Diverged hold something the store does not: a sequence above the stored
	// one, or the stored one with another digest, as after a database was
	// restored from a backup. Each is also in Behind or Silent, never in
	// Applied.
	Diverged []Follower
	// LimitReached reports that the name has [WithMaxFollowers] followers or
	// more, so that the report of another one is refused and it is in no list.
	LimitReached bool
}

// Done reports that no known follower still acts on anything older than
// Sequence. It is true only with evidence: at least one follower is known,
// every one of them, Silent ones included, last reported at least Sequence with
// no pending work and is not Diverged, and the limit of followers is not
// reached. Remove a process that is gone for good with [Store.Forget]; it
// otherwise can keep Done false.
//
// It rests on what followers report, and knows nothing about a process that is
// in no list: check [Convergence.Missing] too. That includes one whose report
// was refused because its ID already reports for [WithMaxFollowedNames] names.
func (c Convergence) Done() bool {
	return c.evidence() && len(c.Diverged) == 0 &&
		c.confirmed(c.Applied) && c.confirmed(c.Behind) && c.confirmed(c.Silent)
}

// Expired is the weaker statement: every follower that has not confirmed
// Sequence, as [Convergence.Done] requires, is Silent, so that a healthy one
// refuses by now. It is false without evidence, in the same cases as Done: no
// known follower, or the limit of followers reached. Done implies Expired.
//
// It does not cover work that is still open, such as a stream that a Silent
// follower started before it went quiet. It relies on the clocks: a step of the
// store's clock forward makes followers Silent too early, and an activation
// transaction ([Store.ActivateTx]) that stays open shortens the wait by as long
// as it took to commit. It knows nothing about processes that are in no list.
func (c Convergence) Expired() bool { return c.evidence() && c.confirmed(c.Behind) }

// Missing returns those of ids that are in no list: they never reported about
// the name, or were forgotten. The order is that of ids.
func (c Convergence) Missing(ids ...string) []string {
	known := map[string]bool{}
	for _, list := range [][]Follower{c.Applied, c.Behind, c.Silent} {
		for _, f := range list {
			known[f.ID] = true
		}
	}
	var missing []string
	for _, id := range ids {
		if !known[id] {
			missing = append(missing, id)
		}
	}
	return missing
}

// evidence reports that there is something to draw a conclusion from.
func (c Convergence) evidence() bool {
	return c.Sequence > 0 && !c.LimitReached && len(c.Applied)+len(c.Behind)+len(c.Silent) > 0
}

// confirmed reports that every follower of list last said that it serves at
// least Sequence with nothing pending, and is not Diverged.
func (c Convergence) confirmed(list []Follower) bool {
	for _, f := range list {
		diverged := slices.ContainsFunc(c.Diverged, func(d Follower) bool { return d.ID == f.ID })
		if diverged || f.Sequence < c.Sequence || f.Pending != 0 {
			return false
		}
	}
	return true
}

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
		f.Name, f.ID, int64(f.Sequence), f.Digest, f.Pending, maxAge, sqlitedb.Millis(s.cfg.now()), printable(f.Error))
	if err != nil {
		return wrap(what, err)
	}
	return nil
}

// printable replaces every control character of s with a space.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// checkRoom refuses a row that would be new and one too many. It counts only
// for a new row, so that a report of a known follower costs one lookup.
func (s *Store) checkRoom(ctx context.Context, q Querier, name, id string) error {
	var exists, ofName, ofID int
	err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+s.cfg.tables.Followers+
		" WHERE name = ? AND follower_id = ?)", name, id).Scan(&exists)
	if err != nil {
		return fmt.Errorf("find follower: %w", err)
	}
	if exists != 0 {
		return nil
	}
	err = q.QueryRowContext(ctx, "SELECT"+
		" (SELECT COUNT(*) FROM "+s.cfg.tables.Followers+" WHERE name = ?1),"+
		" (SELECT COUNT(*) FROM "+s.cfg.tables.Followers+" WHERE follower_id = ?2)", name, id).
		Scan(&ofName, &ofID)
	switch {
	case err != nil:
		return fmt.Errorf("count followers: %w", err)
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
// Ages are counted on the store's clock, which also set the activation time of
// the head. The error wraps [ErrInvalidOption] for an invalid name, a sequence
// of 0 or one above the stored sequence of the name (which is 0 for a name that
// has no activation), [ErrCorrupt], or a database error.
func (s *Store) Converged(ctx context.Context, name string, sequence uint64) (Convergence, error) {
	if err := checkName(name); err != nil {
		return Convergence{}, err
	}
	if sequence == 0 {
		return Convergence{}, fmt.Errorf("revisions: converged %q: %w: sequence 0 is no activation", name, ErrInvalidOption)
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
		current   int64
		digest    sql.Null[string]
		activated sql.Null[int64]
	)
	err := tx.QueryRowContext(ctx, "SELECT h.sequence, r.digest, h.activated_at FROM "+s.cfg.tables.Heads+" AS h LEFT JOIN "+
		s.cfg.tables.Revisions+" AS r ON r.name = h.name AND r.number = h.active WHERE h.name = ?", c.Name).
		Scan(&current, &digest, &activated)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err == nil && (current < 0 || (current > 0 && (!digest.Valid || !activated.Valid))) {
		err = ErrCorrupt
	}
	if err != nil {
		return wrap(fmt.Sprintf("converged %q: head", c.Name), err)
	}
	// A current sequence is never negative.
	if c.Sequence > uint64(current) {
		return fmt.Errorf("revisions: converged %q: %w: sequence %d is above the stored %d", c.Name, ErrInvalidOption, c.Sequence, current)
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
		// A follower can have loaded, and so confirmed the older revision,
		// after its last report and up to the activation.
		case now-confirmed > maxAge && now-activated.V > maxAge:
			c.Silent = append(c.Silent, f)
		case !diverged && f.Sequence >= c.Sequence && f.Pending == 0 && now-confirmed <= maxAge:
			c.Applied = append(c.Applied, f)
		default:
			c.Behind = append(c.Behind, f)
		}
	}
	if err := rows.Err(); err != nil {
		return wrap(fmt.Sprintf("converged %q: followers", c.Name), err)
	}
	c.LimitReached = len(c.Applied)+len(c.Behind)+len(c.Silent) >= s.cfg.maxFollowers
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

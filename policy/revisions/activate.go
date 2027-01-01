package revisions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Head is the active revision of a name. Sequence grows with every activation,
// rollbacks included, so followers can order what they see.
type Head struct {
	Name   string
	Number int64
	// Digest is the [Revision.Digest] of the active revision. With Sequence
	// it tells a follower whether what it holds is still active.
	Digest      string
	Sequence    uint64
	ActivatedAt time.Time
}

// Validator checks a document before it may become active. Any error keeps it
// from being activated. [Store.Activate] calls it before its write transaction,
// [Store.ActivateTx] inside the caller's, where a retried transaction calls it
// again.
type Validator func(ctx context.Context, name string, content []byte) error

// Activation says which revision to make active.
type Activation struct {
	// Name and Number are the revision to activate. An older number than the
	// active one is a rollback.
	Name   string
	Number int64
	// ExpectActive is the active number as the caller knows it, 0 when the
	// name has none yet. It is always compared.
	ExpectActive int64
	// ExpectSequence is the sequence of the name as the caller knows it. It is
	// compared only when it is not 0. ExpectActive alone does not see a change
	// that went away again, such as 1 to 2 and back to 1: set it for an
	// activation prepared ahead of time.
	ExpectSequence uint64
	// MinSequence, when larger than the next sequence, is used instead. It is
	// for a database restored from a backup, whose followers have seen higher
	// sequences than it holds. It is at most [MaxMinSequence]. Leave it 0
	// otherwise.
	MinSequence uint64
}

// Activate validates the revision and makes it the active one of its name,
// with a higher sequence than before. Activating the active revision again is
// allowed and also raises the sequence.
//
// validate must not be nil; it runs before the write transaction starts. If
// the active number is not a.ExpectActive when the transaction runs, or
// a.ExpectSequence is set and is not the sequence, the error wraps
// [ErrConflict]. Other errors wrap [ErrInvalidDocument] (with the
// Validator's error), [ErrNotFound], [ErrCorrupt], [ErrInvalidOption] or a
// database error, and on any error nothing is activated.
func (s *Store) Activate(ctx context.Context, a Activation, validate Validator) (Head, error) {
	r, err := s.check(ctx, s.db.Read(), a, validate)
	if err != nil {
		return Head{}, err
	}
	var h Head
	err = s.db.Tx(ctx, "revisions.activate", func(tx *sqlitedb.Tx) error {
		var err error
		h, err = s.swap(ctx, tx, a, r.Digest)
		return err
	})
	if err != nil {
		return Head{}, txError("activate", err)
	}
	s.Wake(a.Name)
	return h, nil
}

// ActivateTx is [Store.Activate] in the caller's transaction q, for example to
// activate several names together or to commit an audit record with the
// change. validate runs while q is open, so with SQLite's single writer a slow
// one blocks every other write. On any error the caller must roll q back. A
// *sql.DB is not a transaction and is an error wrapping [ErrInvalidOption]. A
// *sql.Conn is accepted and cannot be checked: the caller must have begun a
// transaction on it.
//
// Followers must be told about the change only after q has committed: call
// [Store.Wake] then.
func (s *Store) ActivateTx(ctx context.Context, q Querier, a Activation, validate Validator) (Head, error) {
	if err := checkTx(q); err != nil {
		return Head{}, err
	}
	r, err := s.check(ctx, q, a, validate)
	if err != nil {
		return Head{}, err
	}
	return s.swap(ctx, q, a, r.Digest)
}

// check reads the revision of a and runs validate on it.
func (s *Store) check(ctx context.Context, q Querier, a Activation, validate Validator) (Revision, error) {
	switch {
	case validate == nil:
		return Revision{}, fmt.Errorf("revisions: activate: %w: nil validator", ErrInvalidOption)
	case a.ExpectActive < 0:
		return Revision{}, fmt.Errorf("revisions: activate: %w: expected active number is negative", ErrInvalidOption)
	case a.MinSequence > MaxMinSequence:
		return Revision{}, fmt.Errorf("revisions: activate: %w: minimum sequence %d is above the limit %d (MaxMinSequence)",
			ErrInvalidOption, a.MinSequence, uint64(MaxMinSequence))
	}
	r, err := s.get(ctx, q, a.Name, a.Number)
	if err != nil {
		return Revision{}, err
	}
	if err := validate(ctx, a.Name, r.Content); err != nil {
		return Revision{}, fmt.Errorf("revisions: activate %q number %d: %w: %w", a.Name, a.Number, ErrInvalidDocument, err)
	}
	return r, nil
}

// swap points the head at the validated revision, whose digest is want.
func (s *Store) swap(ctx context.Context, q Querier, a Activation, want string) (Head, error) {
	what := fmt.Sprintf("activate %q number %d", a.Name, a.Number)
	// The revision may have been pruned since it was validated.
	var stored string
	err := q.QueryRowContext(ctx, "SELECT digest FROM "+s.cfg.tables.Revisions+" WHERE name = ? AND number = ?",
		a.Name, a.Number).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err == nil && stored != want {
		err = ErrCorrupt
	}
	if err != nil {
		return Head{}, wrap(what, err)
	}
	var active, sequence int64
	err = q.QueryRowContext(ctx, "SELECT COALESCE(active, 0), sequence FROM "+s.cfg.tables.Heads+" WHERE name = ?",
		a.Name).Scan(&active, &sequence)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrCorrupt
	}
	// An active revision has a sequence of at least 1.
	if err == nil && (sequence < 0 || (sequence == 0 && active != 0)) {
		err = ErrCorrupt
	}
	if err != nil {
		return Head{}, wrap(what, err)
	}
	if a.ExpectSequence != 0 && uint64(sequence) != a.ExpectSequence {
		return Head{}, wrap(fmt.Sprintf("%s: expected sequence %d, is %d", what, a.ExpectSequence, sequence), ErrConflict)
	}
	if active != a.ExpectActive {
		return Head{}, wrap(fmt.Sprintf("%s: expected active %d, is %d", what, a.ExpectActive, active), ErrConflict)
	}
	if sequence == math.MaxInt64 {
		return Head{}, wrap(what+": sequence is used up", ErrCorrupt)
	}
	next := max(sequence+1, int64(a.MinSequence))
	now := sqlitedb.Millis(s.cfg.now())
	// Comparing the sequence and the revision again makes the swap safe when q
	// does not hold the write lock from its start, or is no transaction.
	res, err := q.ExecContext(ctx, "UPDATE "+s.cfg.tables.Heads+
		" SET active = ?, sequence = ?, activated_at = ? WHERE name = ? AND sequence = ?"+
		" AND EXISTS (SELECT 1 FROM "+s.cfg.tables.Revisions+" WHERE name = ? AND number = ? AND digest = ?)",
		a.Number, next, now, a.Name, sequence, a.Name, a.Number, want)
	if err := changedOne(res, err); err != nil {
		return Head{}, wrap(what, err)
	}
	return Head{
		Name: a.Name, Number: a.Number, Digest: want, Sequence: uint64(next),
		ActivatedAt: sqlitedb.FromMillis(now),
	}, nil
}

// Active returns the active revision of name, content included, and its head,
// both as of one moment. It returns an error wrapping [ErrNotActive],
// [ErrCorrupt], [ErrInvalidOption] or a database error.
func (s *Store) Active(ctx context.Context, name string) (Revision, Head, error) {
	return s.active(ctx, s.db.Read(), name)
}

// ActiveTx is [Store.Active] reading through q, so that it sees the
// transaction's own writes.
func (s *Store) ActiveTx(ctx context.Context, q Querier, name string) (Revision, Head, error) {
	if q == nil {
		return Revision{}, Head{}, errNilQuerier()
	}
	return s.active(ctx, q, name)
}

// Load is [Store.Active] for a follower: have is the [Head] of the revision it
// holds, the zero Head when it has none. While name still has both that
// Sequence and that Digest, Load returns an error wrapping [ErrUnchanged]
// without reading the content. Nothing else of have is compared. Anything else
// is returned, also a lower sequence, or the same one with another document,
// as after a restored backup, for the follower to judge. Other errors are
// those of Active.
func (s *Store) Load(ctx context.Context, name string, have Head) (Revision, Head, error) {
	if have.Sequence > 0 {
		var (
			sequence int64
			stored   string
		)
		err := s.db.Read().QueryRowContext(ctx, "SELECT h.sequence, r.digest FROM "+s.cfg.tables.Heads+" AS h JOIN "+
			s.cfg.tables.Revisions+" AS r ON r.name = h.name AND r.number = h.active WHERE h.name = ?", name).
			Scan(&sequence, &stored)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return Revision{}, Head{}, wrap(fmt.Sprintf("load %q", name), err)
		case sequence > 0 && uint64(sequence) == have.Sequence && stored == have.Digest:
			return Revision{}, Head{}, wrap(fmt.Sprintf("load %q", name), ErrUnchanged)
		}
	}
	return s.active(ctx, s.db.Read(), name)
}

func (s *Store) active(ctx context.Context, q Querier, name string) (Revision, Head, error) {
	if err := checkName(name); err != nil {
		return Revision{}, Head{}, err
	}
	var (
		h                    = Head{Name: name}
		activated, created   sql.Null[int64]
		digestOf, author     sql.Null[string]
		note                 sql.Null[string]
		content              []byte
		number, sequenceRead int64
	)
	// One statement, so the head and the content belong together.
	err := q.QueryRowContext(ctx, "SELECT h.active, h.sequence, h.activated_at, r.digest, r.content, r.author, r.note, r.created_at"+
		" FROM "+s.cfg.tables.Heads+" AS h LEFT JOIN "+s.cfg.tables.Revisions+" AS r ON r.name = h.name AND r.number = h.active"+
		" WHERE h.name = ? AND h.active IS NOT NULL", name).
		Scan(&number, &sequenceRead, &activated, &digestOf, &content, &author, &note, &created)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotActive
	}
	if err == nil && (sequenceRead < 1 || !digestOf.Valid || digest(content) != digestOf.V) {
		err = ErrCorrupt
	}
	if err != nil {
		return Revision{}, Head{}, wrap(fmt.Sprintf("active %q", name), err)
	}
	h.Number, h.Digest, h.Sequence = number, digestOf.V, uint64(sequenceRead)
	h.ActivatedAt = sqlitedb.FromMillis(activated.V)
	return Revision{
		Name: name, Number: number, Digest: digestOf.V, Content: append([]byte{}, content...),
		Author: author.V, Note: note.V, CreatedAt: sqlitedb.FromMillis(created.V),
	}, h, nil
}

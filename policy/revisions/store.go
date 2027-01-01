package revisions

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Bounds of the arguments of a [Store].
const (
	// MaxAuthorSize is the longest author, in bytes.
	MaxAuthorSize = 256
	// MaxNoteSize is the longest note, in bytes.
	MaxNoteSize = 4096
	// DefaultListLimit is how many revisions [Store.List] returns when the
	// limit is 0.
	DefaultListLimit = 100
	// MaxListLimit is the largest limit of [Store.List].
	MaxListLimit = 1000
	// MaxMinSequence is the largest [Activation.MinSequence]: 2^53 - 1, which
	// a JSON number still holds exactly. Later activations go on from there.
	MaxMinSequence = 1<<53 - 1
)

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:-]{0,127}$`)

// Querier is the part of *sql.DB, *sql.Tx, *sql.Conn and sqlitedb.Tx that a
// [Store] needs.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Revision is one immutable version of a named document.
type Revision struct {
	Name      string
	Number    int64  // 1, 2, 3 ... per name
	Digest    string // "sha256:" and hex of Content
	Content   []byte
	Author    string
	Note      string
	CreatedAt time.Time
}

// Draft is a document to be appended as the next [Revision] of a name.
type Draft struct {
	// Name is 1 to 128 ASCII letters, digits, ".", "_", "/", ":" and "-",
	// starting with a letter or digit. Names are case-sensitive.
	Name string
	// Content is the document, stored byte for byte. It may be empty.
	Content []byte
	// Author says who wrote it: optional UTF-8 of at most [MaxAuthorSize]
	// bytes. The package does not authenticate it.
	Author string
	// Note is an optional UTF-8 comment of at most [MaxNoteSize] bytes.
	Note string
}

// ListOptions selects the page of [Store.List].
type ListOptions struct {
	// Before keeps only revisions with a smaller number; 0 starts at the
	// newest.
	Before int64
	// Limit is the most revisions to return: 0 means [DefaultListLimit], at
	// most [MaxListLimit].
	Limit int
}

// Store keeps revisions in the two tables of [Schema], and follower reports in
// that of [FollowersSchema]. Make one with [New]; the zero value is not usable.
// It is safe for concurrent use.
type Store struct {
	db      *sqlitedb.DB
	cfg     config
	waiters hub
}

// New returns the store over db, whose tables must exist (see [Install] and
// [Schema]). Pass the same [WithTables] option as to [Install]. It returns an
// error wrapping [ErrInvalidOption] for a nil db or an invalid option.
func New(db *sqlitedb.DB, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("revisions: nil database: %w", ErrInvalidOption)
	}
	c, err := newConfig(opts)
	if err != nil {
		return nil, fmt.Errorf("revisions: %w", err)
	}
	return &Store{db: db, cfg: c}, nil
}

// Append adds d as the next revision of d.Name and returns it. It does not
// change which revision is active.
//
// expectLatest is the latest number of the name as the caller knows it, 0 for
// a name that has none (see [Store.Latest]). If it is not the stored one the
// error wraps [ErrConflict] and nothing is written. Other errors wrap
// [ErrInvalidOption] (a field of d or a negative number), [ErrTooLarge] or a
// database error.
func (s *Store) Append(ctx context.Context, d Draft, expectLatest int64) (Revision, error) {
	var r Revision
	err := s.db.Tx(ctx, "revisions.append", func(tx *sqlitedb.Tx) error {
		var err error
		r, err = s.AppendTx(ctx, tx, d, expectLatest)
		return err
	})
	if err != nil {
		return Revision{}, txError("append", err)
	}
	return r, nil
}

// AppendTx is [Store.Append] in the caller's transaction q. It runs more than
// one statement: on any error the caller must roll q back. A *sql.DB is not a
// transaction and is an error wrapping [ErrInvalidOption]. A *sql.Conn is
// accepted and cannot be checked: the caller must have begun a transaction on
// it, or a failed append can leave the latest number raised.
func (s *Store) AppendTx(ctx context.Context, q Querier, d Draft, expectLatest int64) (Revision, error) {
	if err := checkTx(q); err != nil {
		return Revision{}, err
	}
	if err := s.checkDraft(d, expectLatest); err != nil {
		return Revision{}, err
	}
	var (
		res sql.Result
		err error
	)
	// One statement compares and advances the latest number, so two writers
	// cannot both get it, whatever isolation q has.
	if expectLatest == 0 {
		res, err = q.ExecContext(ctx, "INSERT INTO "+s.cfg.tables.Heads+
			" (name, latest, active, sequence, activated_at) VALUES (?, 1, NULL, 0, NULL) ON CONFLICT (name) DO NOTHING", d.Name)
	} else {
		res, err = q.ExecContext(ctx, "UPDATE "+s.cfg.tables.Heads+
			" SET latest = latest + 1 WHERE name = ? AND latest = ?", d.Name, expectLatest)
	}
	if err := changedOne(res, err); err != nil {
		return Revision{}, wrap(fmt.Sprintf("append %q: expected latest %d", d.Name, expectLatest), err)
	}
	// A nil slice would bind NULL.
	content := append([]byte{}, d.Content...)
	now := sqlitedb.Millis(s.cfg.now())
	r := Revision{
		Name: d.Name, Number: expectLatest + 1, Digest: digest(content), Content: content,
		Author: d.Author, Note: d.Note, CreatedAt: sqlitedb.FromMillis(now),
	}
	_, err = q.ExecContext(ctx, "INSERT INTO "+s.cfg.tables.Revisions+
		" (name, number, digest, content, author, note, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		r.Name, r.Number, r.Digest, r.Content, r.Author, r.Note, now)
	if err != nil {
		return Revision{}, wrap(fmt.Sprintf("append %q", d.Name), err)
	}
	return r, nil
}

func (s *Store) checkDraft(d Draft, expectLatest int64) error {
	if err := checkName(d.Name); err != nil {
		return err
	}
	switch {
	case expectLatest < 0:
		return fmt.Errorf("revisions: append: %w: expected latest number is negative", ErrInvalidOption)
	case len(d.Author) > MaxAuthorSize || !utf8.ValidString(d.Author):
		return fmt.Errorf("revisions: append: %w: author must be UTF-8 of at most %d bytes", ErrInvalidOption, MaxAuthorSize)
	case len(d.Note) > MaxNoteSize || !utf8.ValidString(d.Note):
		return fmt.Errorf("revisions: append: %w: note must be UTF-8 of at most %d bytes", ErrInvalidOption, MaxNoteSize)
	case len(d.Content) > s.cfg.maxSize:
		return fmt.Errorf("revisions: append: %w: %d bytes, at most %d", ErrTooLarge, len(d.Content), s.cfg.maxSize)
	}
	return nil
}

// Get returns revision number of name, content included. It returns an error
// wrapping [ErrNotFound], [ErrCorrupt] when the content does not match the
// stored digest, [ErrInvalidOption] for an invalid name or number, or a
// database error.
func (s *Store) Get(ctx context.Context, name string, number int64) (Revision, error) {
	return s.get(ctx, s.db.Read(), name, number)
}

// GetTx is [Store.Get] reading through q, so that it sees the transaction's own
// writes.
func (s *Store) GetTx(ctx context.Context, q Querier, name string, number int64) (Revision, error) {
	if q == nil {
		return Revision{}, errNilQuerier()
	}
	return s.get(ctx, q, name, number)
}

func (s *Store) get(ctx context.Context, q Querier, name string, number int64) (Revision, error) {
	if err := checkName(name); err != nil {
		return Revision{}, err
	}
	if number < 1 {
		return Revision{}, fmt.Errorf("revisions: get %q: %w: number %d", name, ErrInvalidOption, number)
	}
	var (
		r       = Revision{Name: name, Number: number}
		created int64
	)
	err := q.QueryRowContext(ctx, "SELECT digest, content, author, note, created_at FROM "+s.cfg.tables.Revisions+
		" WHERE name = ? AND number = ?", name, number).Scan(&r.Digest, &r.Content, &r.Author, &r.Note, &created)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err == nil && digest(r.Content) != r.Digest {
		err = ErrCorrupt
	}
	if err != nil {
		return Revision{}, wrap(fmt.Sprintf("get %q number %d", name, number), err)
	}
	r.CreatedAt = sqlitedb.FromMillis(created)
	// An empty BLOB scans as nil.
	r.Content = append([]byte{}, r.Content...)
	return r, nil
}

// Latest returns the highest number appended under name, 0 when there is none:
// the value to pass to [Store.Append]. It returns an error wrapping
// [ErrInvalidOption] for an invalid name, or a database error.
func (s *Store) Latest(ctx context.Context, name string) (int64, error) {
	return s.latest(ctx, s.db.Read(), name)
}

// LatestTx is [Store.Latest] reading through q.
func (s *Store) LatestTx(ctx context.Context, q Querier, name string) (int64, error) {
	if q == nil {
		return 0, errNilQuerier()
	}
	return s.latest(ctx, q, name)
}

func (s *Store) latest(ctx context.Context, q Querier, name string) (int64, error) {
	if err := checkName(name); err != nil {
		return 0, err
	}
	var n int64
	err := q.QueryRowContext(ctx, "SELECT latest FROM "+s.cfg.tables.Heads+" WHERE name = ?", name).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, wrap(fmt.Sprintf("latest %q", name), err)
	}
	return n, nil
}

// List returns revisions of name, newest first, without their Content (it is
// nil; read it with [Store.Get]). An unknown name has none. It returns an
// error wrapping [ErrInvalidOption] for an invalid name or page, or a database
// error.
func (s *Store) List(ctx context.Context, name string, page ListOptions) ([]Revision, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	if page.Before < 0 || page.Limit < 0 || page.Limit > MaxListLimit {
		return nil, fmt.Errorf("revisions: list %q: %w: before %d, limit %d", name, ErrInvalidOption, page.Before, page.Limit)
	}
	if page.Limit == 0 {
		page.Limit = DefaultListLimit
	}
	rows, err := s.db.Read().QueryContext(ctx, "SELECT number, digest, author, note, created_at FROM "+s.cfg.tables.Revisions+
		" WHERE name = ?1 AND (?2 = 0 OR number < ?2) ORDER BY number DESC LIMIT ?3", name, page.Before, page.Limit)
	if err != nil {
		return nil, wrap(fmt.Sprintf("list %q", name), err)
	}
	defer func() { _ = rows.Close() }()
	var out []Revision
	for rows.Next() {
		r := Revision{Name: name}
		var created int64
		if err := rows.Scan(&r.Number, &r.Digest, &r.Author, &r.Note, &created); err != nil {
			return nil, wrap(fmt.Sprintf("list %q", name), err)
		}
		r.CreatedAt = sqlitedb.FromMillis(created)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap(fmt.Sprintf("list %q", name), err)
	}
	return out, nil
}

// Prune deletes old revisions of name and returns how many it deleted. It
// keeps the keep newest ones and, however old, the active one. keep must be at
// least 1. A pruned revision cannot be read or activated again; Prune does not
// know which revisions were active before, so keep enough to roll back to.
// Numbers are not reused.
//
// It is one DELETE in one write transaction. It returns an error wrapping
// [ErrInvalidOption] or a database error.
func (s *Store) Prune(ctx context.Context, name string, keep int) (int64, error) {
	var n int64
	err := s.db.Tx(ctx, "revisions.prune", func(tx *sqlitedb.Tx) error {
		var err error
		n, err = s.PruneTx(ctx, tx, name, keep)
		return err
	})
	if err != nil {
		return 0, txError("prune", err)
	}
	return n, nil
}

// PruneTx is [Store.Prune] in the caller's transaction q.
func (s *Store) PruneTx(ctx context.Context, q Querier, name string, keep int) (int64, error) {
	if err := checkTx(q); err != nil {
		return 0, err
	}
	if err := checkName(name); err != nil {
		return 0, err
	}
	if keep < 1 {
		return 0, fmt.Errorf("revisions: prune %q: %w: keep %d, at least 1", name, ErrInvalidOption, keep)
	}
	// The subquery is the newest revision past the ones to keep, NULL when
	// there is none. IS NOT also holds when nothing is active (NULL).
	res, err := q.ExecContext(ctx, "DELETE FROM "+s.cfg.tables.Revisions+
		" WHERE name = ?1 AND number <= (SELECT number FROM "+s.cfg.tables.Revisions+
		" WHERE name = ?1 ORDER BY number DESC LIMIT 1 OFFSET ?2)"+
		" AND number IS NOT (SELECT active FROM "+s.cfg.tables.Heads+" WHERE name = ?1)", name, keep)
	if err != nil {
		return 0, wrap(fmt.Sprintf("prune %q", name), err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, wrap(fmt.Sprintf("prune %q", name), err)
	}
	return n, nil
}

func checkName(name string) error {
	if !nameRE.MatchString(name) {
		// The name is not echoed: it may come from a client and be anything.
		return fmt.Errorf("revisions: %w: invalid name", ErrInvalidOption)
	}
	return nil
}

func checkTx(q Querier) error {
	if q == nil {
		return errNilQuerier()
	}
	if _, ok := q.(*sql.DB); ok {
		return fmt.Errorf("revisions: %w: a *sql.DB is not a transaction", ErrInvalidOption)
	}
	return nil
}

func errNilQuerier() error {
	return fmt.Errorf("revisions: %w: nil Querier", ErrInvalidOption)
}

// changedOne reports ErrConflict when a conditional write changed no row.
func changedOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

func digest(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// txError prefixes the errors of a transaction that the package has not
// prefixed already, such as those of BEGIN and COMMIT.
func txError(what string, err error) error {
	if strings.HasPrefix(err.Error(), "revisions: ") {
		return err
	}
	return wrap(what, err)
}

func wrap(what string, err error) error {
	return fmt.Errorf("revisions: %s: %w", what, err)
}

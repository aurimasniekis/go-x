package approval

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// StoreOption configures a [SQLiteStore], [Install] and [Verify].
type StoreOption func(*SQLiteStore)

// WithTables sets the table names.
func WithTables(t Tables) StoreOption { return func(s *SQLiteStore) { s.tables = t } }

// SQLiteStore keeps requests in SQLite. Create the tables with [Install] and
// open the database with sqlitedb. It is safe for concurrent use, also by
// several processes that open the same file.
//
// A use is spent by one UPDATE statement. How durable that is follows the
// database's synchronous level: with the sqlitedb default, NORMAL, a power loss
// or operating system crash can undo the last commits, and a use that was
// already spent becomes available again. Open the database with
// sqlitedb.WithSynchronous(sqlitedb.SynchronousFull) where that matters.
// Restoring a backup brings back the uses spent after it as well.
//
// Requests are never removed. Delete old rows of the requests table to prune;
// their votes go with them when foreign keys are on, as sqlitedb sets them.
//
// The Tx methods need a transaction: they refuse a *sql.DB. A *sql.Conn with
// no transaction begun on it is misuse that they cannot detect: every
// statement then commits by itself, so a later failure undoes nothing. A
// request, vote or use can stay stored although the call returned an error,
// for example without its audit event.
type SQLiteStore struct {
	db     *sqlitedb.DB
	tables Tables
}

var _ TxStore = (*SQLiteStore)(nil)

// NewSQLiteStore returns a store on db. It does not touch the database. It
// returns an error wrapping [ErrInvalidOption] for a nil db or an unusable
// table name.
func NewSQLiteStore(db *sqlitedb.DB, opts ...StoreOption) (*SQLiteStore, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalidOption)
	}
	s := &SQLiteStore{db: db}
	for _, o := range opts {
		o(s)
	}
	var err error
	if s.tables, err = s.tables.resolve(); err != nil {
		return nil, err
	}
	return s, nil
}

// storedRequirement is the JSON form of a [Requirement] in the requirement
// column. Uses and the scope have columns of their own.
type storedRequirement struct {
	Steps             []Step         `json:"steps"`
	DecideIn          int64          `json:"decide_in"`
	ValidFor          int64          `json:"valid_for"`
	AllowSelfApproval bool           `json:"allow_self_approval,omitempty"`
	ExcludeOriginator bool           `json:"exclude_originator,omitempty"`
	ExcludeOwner      bool           `json:"exclude_owner,omitempty"`
	DistinctApprovers bool           `json:"distinct_approvers,omitempty"`
	MinGroups         int            `json:"min_groups,omitempty"`
	Invalidation      Invalidation   `json:"invalidation"`
	AlsoInvalidate    []Invalidation `json:"also_invalidate,omitempty"`
	Revision          string         `json:"revision,omitempty"`
	PolicyDigest      string         `json:"policy_digest,omitempty"`
	Permission        string         `json:"permission,omitempty"`
	AuditBestEffort   bool           `json:"audit_best_effort,omitempty"`
}

func encodeRequirement(r Requirement) (string, error) {
	b, err := json.Marshal(storedRequirement{
		r.Steps, r.DecideIn.Milliseconds(), r.ValidFor.Milliseconds(), r.AllowSelfApproval,
		r.ExcludeOriginator, r.ExcludeOwner, r.DistinctApprovers, r.MinGroups, r.Invalidation, r.AlsoInvalidate,
		r.Revision, r.PolicyDigest, r.Permission, r.AuditBestEffort,
	})
	if err != nil {
		return "", fmt.Errorf("encode requirement: %w", err)
	}
	return string(b), nil
}

func decodeRequirement(text string) (Requirement, error) {
	var s storedRequirement
	d := json.NewDecoder(strings.NewReader(text))
	// A field this version does not know could be a restriction.
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return Requirement{}, fmt.Errorf("decode: %w", err)
	}
	return Requirement{
		Steps: s.Steps, DecideIn: time.Duration(s.DecideIn) * time.Millisecond,
		ValidFor: time.Duration(s.ValidFor) * time.Millisecond, AllowSelfApproval: s.AllowSelfApproval,
		ExcludeOriginator: s.ExcludeOriginator, ExcludeOwner: s.ExcludeOwner,
		DistinctApprovers: s.DistinctApprovers, MinGroups: s.MinGroups, Invalidation: s.Invalidation, AlsoInvalidate: s.AlsoInvalidate,
		Revision: s.Revision, PolicyDigest: s.PolicyDigest, Permission: s.Permission,
		AuditBestEffort: s.AuditBestEffort,
	}, nil
}

const columns = `id, digest, operation, requirement, uses, uses_left, scope, state, step, version,
	created_at, expires_at, approved_at, closed_at`

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return sqlitedb.Millis(t)
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return sqlitedb.FromMillis(ms)
}

func scanRequest(row interface{ Scan(...any) error }) (Request, error) {
	var (
		r                                    Request
		operation, requirement, state        string
		uses                                 int
		scope                                string
		created, expires, approved, closedAt int64
	)
	err := row.Scan(&r.ID, &r.Digest, &operation, &requirement, &uses, &r.UsesLeft,
		&scope, &state, &r.Step, &r.Version, &created, &expires, &approved, &closedAt)
	if err != nil {
		return Request{}, fmt.Errorf("read request: %w", err)
	}
	d := json.NewDecoder(strings.NewReader(operation))
	d.UseNumber()
	if err := d.Decode(&r.Operation); err != nil {
		return Request{}, fmt.Errorf("%w: %q: operation: %w", ErrCorrupt, r.ID, err)
	}
	// What an approver is shown must be what the digest covers.
	if digest, err := r.Operation.Digest(); err != nil || digest != r.Digest {
		return Request{}, fmt.Errorf("%w: %q: the operation does not have the stored digest", ErrCorrupt, r.ID)
	}
	if r.Requirement, err = decodeRequirement(requirement); err != nil {
		return Request{}, fmt.Errorf("%w: %q: requirement: %w", ErrCorrupt, r.ID, err)
	}
	r.Requirement.Uses, r.Requirement.Scope = uses, scope
	r.State = State(state)
	r.CreatedAt, r.ExpiresAt = fromMillis(created), fromMillis(expires)
	r.ApprovedAt, r.ClosedAt = fromMillis(approved), fromMillis(closedAt)
	return r, nil
}

// query runs a request query and adds the votes.
func (s *SQLiteStore) query(ctx context.Context, q Querier, where string, args ...any) ([]Request, error) {
	rows, err := q.QueryContext(ctx, s.tables.rename("SELECT "+columns+" FROM approvals "+where), args...)
	if err != nil {
		return nil, fmt.Errorf("query requests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Request
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	// Close before the next query: q may be a single connection.
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("query requests: %w", err)
	}
	for i := range out {
		if out[i].Decisions, err = s.decisions(ctx, q, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *SQLiteStore) decisions(ctx context.Context, q Querier, id string) ([]Decision, error) {
	rows, err := q.QueryContext(ctx, s.tables.rename(
		"SELECT step, approvers, actor, approve, comment, at FROM approval_decisions WHERE request_id = ? ORDER BY rowid"), id)
	if err != nil {
		return nil, fmt.Errorf("query decisions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Decision
	for rows.Next() {
		var d Decision
		var at int64
		if err := rows.Scan(&d.Step, &d.Approvers, &d.Actor, &d.Approve, &d.Comment, &at); err != nil {
			return nil, fmt.Errorf("read decision: %w", err)
		}
		d.At = fromMillis(at)
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query decisions: %w", err)
	}
	return out, nil
}

func (s *SQLiteStore) get(ctx context.Context, q Querier, id string) (Request, error) {
	list, err := s.query(ctx, q, "WHERE id = ?", id)
	if err != nil {
		return Request{}, err
	}
	if len(list) == 0 {
		return Request{}, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	return list[0], nil
}

func checkTx(q Querier) error {
	if q == nil {
		return fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	if _, ok := q.(*sql.DB); ok {
		return fmt.Errorf("%w: a transaction is required, not a *sql.DB", ErrInvalidOption)
	}
	return nil
}

// Insert implements [Store].
func (s *SQLiteStore) Insert(ctx context.Context, r Request, maxPending int, hook Hook) (out Request, inserted bool, err error) {
	err = s.db.Tx(ctx, "approval.insert", func(tx *sqlitedb.Tx) error {
		out, inserted, err = s.InsertTx(ctx, tx, r, maxPending, hook)
		return err
	})
	if err != nil {
		return Request{}, false, fmt.Errorf("approval: insert: %w", err)
	}
	return out, inserted, nil
}

// InsertTx implements [TxStore].
func (s *SQLiteStore) InsertTx(ctx context.Context, q Querier, r Request, maxPending int, hook Hook) (Request, bool, error) {
	if err := checkTx(q); err != nil {
		return Request{}, false, err
	}
	key, now := r.JoinKey(), millis(r.CreatedAt)
	open, err := s.query(ctx, q,
		"WHERE join_key = ? AND expires_at > ? AND state IN ('pending','approved') ORDER BY created_at, id LIMIT 1", key, now)
	if err != nil {
		return Request{}, false, err
	}
	if len(open) > 0 {
		return open[0], false, nil
	}
	var pending int
	err = q.QueryRowContext(ctx, s.tables.rename(
		"SELECT count(*) FROM approvals WHERE tenant = ? AND requester = ? AND state = 'pending' AND expires_at > ?"),
		r.Operation.Tenant, r.Operation.Requester, now).Scan(&pending)
	if err != nil {
		return Request{}, false, fmt.Errorf("count pending requests: %w", err)
	}
	if pending >= maxPending {
		return Request{}, false, fmt.Errorf("%w: limit %d", ErrTooManyPending, maxPending)
	}
	operation, err := r.Operation.Canonical()
	if err != nil {
		return Request{}, false, err
	}
	requirement, err := encodeRequirement(r.Requirement)
	if err != nil {
		return Request{}, false, err
	}
	_, err = q.ExecContext(ctx, s.tables.rename("INSERT INTO approvals (tenant, requester, join_key, "+columns+
		") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"),
		r.Operation.Tenant, r.Operation.Requester, key,
		r.ID, r.Digest, string(operation), requirement, r.Requirement.Uses, r.UsesLeft,
		r.Requirement.Scope, string(r.State), r.Step, r.Version,
		millis(r.CreatedAt), millis(r.ExpiresAt), millis(r.ApprovedAt), millis(r.ClosedAt))
	if err != nil {
		return Request{}, false, fmt.Errorf("insert request: %w", err)
	}
	if hook != nil {
		if err := hook(ctx, q, r); err != nil {
			return Request{}, false, err
		}
	}
	return r, true, nil
}

// Get implements [Store].
func (s *SQLiteStore) Get(ctx context.Context, id string) (out Request, err error) {
	err = s.db.ReadTx(ctx, "approval.get", func(tx *sqlitedb.Tx) error {
		out, err = s.get(ctx, tx, id)
		return err
	})
	if err != nil {
		return Request{}, fmt.Errorf("approval: get: %w", err)
	}
	return out, nil
}

// GetTx implements [TxStore].
func (s *SQLiteStore) GetTx(ctx context.Context, q Querier, id string) (Request, error) {
	if q == nil {
		return Request{}, fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	return s.get(ctx, q, id)
}

// List implements [Store].
func (s *SQLiteStore) List(ctx context.Context, f Filter, now time.Time) (out []Request, err error) {
	conds, args := []string{"1"}, []any{}
	add := func(cond string, a ...any) {
		conds, args = append(conds, cond), append(args, a...)
	}
	if !f.AllTenants {
		add("tenant = ?", f.Tenant)
	}
	if f.Requester != "" {
		add("requester = ?", f.Requester)
	}
	if f.Digest != "" {
		add("digest = ?", f.Digest)
	}
	switch f.State {
	case "":
	case Pending, Approved:
		add("state = ? AND expires_at > ?", string(f.State), millis(now))
	case Expired:
		add("state IN ('pending','approved') AND expires_at <= ?", millis(now))
	case Rejected, Canceled, Revoked, Used, Invalidated:
		add("state = ?", string(f.State))
	}
	if f.After != "" {
		add("(created_at, id) > (SELECT created_at, id FROM approvals WHERE id = ?)", f.After)
	}
	where := "WHERE " + strings.Join(conds, " AND ") + " ORDER BY created_at, id LIMIT ?"
	args = append(args, f.Limit)
	err = s.db.ReadTx(ctx, "approval.list", func(tx *sqlitedb.Tx) error {
		out, err = s.query(ctx, tx, where, args...)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("approval: list: %w", err)
	}
	return out, nil
}

// Save implements [Store].
func (s *SQLiteStore) Save(ctx context.Context, r Request, add *Decision, hook Hook) error {
	err := s.db.Tx(ctx, "approval.save", func(tx *sqlitedb.Tx) error {
		return s.SaveTx(ctx, tx, r, add, hook)
	})
	if err != nil {
		return fmt.Errorf("approval: save: %w", err)
	}
	return nil
}

// SaveTx implements [TxStore].
func (s *SQLiteStore) SaveTx(ctx context.Context, q Querier, r Request, add *Decision, hook Hook) error {
	if err := checkTx(q); err != nil {
		return err
	}
	requirement, err := encodeRequirement(r.Requirement)
	if err != nil {
		return err
	}
	changed, err := s.update(ctx, q, `UPDATE approvals SET requirement = ?, uses = ?, uses_left = ?, state = ?,
		step = ?, expires_at = ?, approved_at = ?, closed_at = ?, version = version + 1 WHERE id = ? AND version = ?`,
		requirement, r.Requirement.Uses, r.UsesLeft, string(r.State), r.Step, millis(r.ExpiresAt), millis(r.ApprovedAt), millis(r.ClosedAt), r.ID, r.Version)
	if err != nil {
		return err
	}
	if !changed {
		return fmt.Errorf("%w: %q", ErrConflict, r.ID)
	}
	if add != nil {
		_, err := q.ExecContext(ctx, s.tables.rename(
			"INSERT INTO approval_decisions (request_id, step, approvers, actor, approve, comment, at) VALUES (?, ?, ?, ?, ?, ?, ?)"),
			r.ID, add.Step, add.Approvers, add.Actor, add.Approve, add.Comment, millis(add.At))
		if err != nil {
			return fmt.Errorf("insert decision: %w", err)
		}
	}
	if hook == nil {
		return nil
	}
	r.Version++
	return hook(ctx, q, r)
}

// update runs a statement and reports whether it changed one row.
func (s *SQLiteStore) update(ctx context.Context, q Querier, query string, args ...any) (bool, error) {
	res, err := q.ExecContext(ctx, s.tables.rename(query), args...)
	if err != nil {
		return false, fmt.Errorf("update request: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update request: %w", err)
	}
	return n == 1, nil
}

// Consume implements [Store].
func (s *SQLiteStore) Consume(ctx context.Context, c Consumption, hook Hook) (out Request, ok bool, err error) {
	err = s.db.Tx(ctx, "approval.consume", func(tx *sqlitedb.Tx) error {
		out, ok, err = s.ConsumeTx(ctx, tx, c, hook)
		return err
	})
	if err != nil {
		return Request{}, false, fmt.Errorf("approval: consume: %w", err)
	}
	return out, ok, nil
}

// ConsumeTx implements [TxStore].
func (s *SQLiteStore) ConsumeTx(ctx context.Context, q Querier, c Consumption, hook Hook) (Request, bool, error) {
	if err := checkTx(q); err != nil {
		return Request{}, false, err
	}
	at := millis(c.At)
	ok, err := s.update(ctx, q, `UPDATE approvals SET uses_left = uses_left - 1, version = version + 1,
		state = CASE WHEN uses_left = 1 THEN 'used' ELSE state END,
		closed_at = CASE WHEN uses_left = 1 THEN ? ELSE closed_at END
		WHERE id = ? AND state = 'approved' AND uses_left > 0 AND expires_at > ? AND digest = ? AND scope = ?
		AND approved_at > ? AND uses - uses_left < ?`,
		at, c.ID, at, c.Digest, c.Scope, millis(c.ApprovedAfter), c.Limit)
	if err != nil || !ok {
		return Request{}, false, err
	}
	r, err := s.get(ctx, q, c.ID)
	if err != nil {
		return Request{}, false, err
	}
	if hook != nil {
		if err := hook(ctx, q, r); err != nil {
			return Request{}, false, err
		}
	}
	return r, true, nil
}

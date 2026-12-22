package auditchain

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"strconv"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// verifyPage is how many events Verify reads per query.
const verifyPage = 1000

// Result is the outcome of [Store.Verify].
type Result struct {
	// OK is true when every stored event links to the one before it and
	// hashes to its recorded hash.
	OK bool `json:"ok"`
	// Events is how many events were checked, including the broken one.
	Events int64 `json:"events"`
	// BrokenAt is the sequence number of the first event that failed, or 0.
	BrokenAt int64 `json:"broken_at,omitempty"`
	// Problem says what failed at BrokenAt, or is empty.
	Problem string `json:"problem,omitempty"`
	// HeadSeq and HeadHash identify the newest event: store them somewhere
	// an attacker with database access cannot reach, to catch the removal
	// of the newest events, which the chain alone cannot show. They are
	// zero and nil for an empty chain, and unset when OK is false.
	HeadSeq  int64  `json:"head_seq,omitempty"`
	HeadHash []byte `json:"head_hash,omitempty"`
	// PrunedThrough is the last sequence number deleted by [Store.Prune], or
	// 0. The walk starts after it, from the hash recorded for it.
	PrunedThrough int64 `json:"pruned_through,omitempty"`
}

// Verify walks the whole chain in sequence order, in one read transaction,
// and reports the first inconsistency: a gap in the sequence, a link that
// does not match the event before, or an event whose fields no longer hash
// to its recorded hash (the sealed details are covered as ciphertext, so
// no key is needed). After [Store.Prune] the walk starts at the first
// retained event, linked to the hash recorded for the last pruned one.
//
// The prune anchor is trusted only when a retained, hash-verified
// ActionPruned event after it names the anchor's sequence number and hash
// (in its target ID and name), which is how an anchor forged to hide deleted
// history is caught: the forger would have to append such an event, and that
// moves the head.
//
// A damaged chain is a Result with OK false, not an error. The error is for
// failing to read the database. Verify cannot detect an attacker who
// rewrites the whole chain and the prune anchor consistently, or who
// removes the newest events: compare HeadSeq and HeadHash with a copy kept
// elsewhere.
func (s *Store) Verify(ctx context.Context) (Result, error) {
	var res Result
	err := s.db.ReadTx(ctx, "auditchain.verify", func(tx *sqlitedb.Tx) error {
		res = Result{OK: true} // ReadTx runs fn again on SQLITE_BUSY
		prev, expect := genesis(), int64(1)
		a, found, err := s.anchor(ctx, tx)
		if err != nil {
			return err
		}
		if found {
			prev, expect, res.PrunedThrough = a.hash, a.seq+1, a.seq
		}
		after := res.PrunedThrough
		attested := !found
		wantID, wantName := strconv.FormatInt(a.seq, 10), hex.EncodeToString(a.hash)
		for {
			batch, err := s.page(ctx, tx, after, verifyPage)
			if err != nil {
				return err
			}
			for i := range batch {
				r := &batch[i]
				res.Events++
				switch {
				case r.seq != expect:
					res.fail(r.seq, fmt.Sprintf("sequence gap: expected %d, found %d (events deleted or renumbered)", expect, r.seq))
					return nil
				case !bytes.Equal(r.prevHash, prev):
					res.fail(r.seq, "previous hash does not match the event before (events reordered or deleted)")
					return nil
				case !bytes.Equal(r.hash, r.compute(prev)):
					res.fail(r.seq, "hash mismatch (event modified)")
					return nil
				}
				if found && !attested && r.action == ActionPruned && r.targetID == wantID && r.targetName == wantName {
					attested = true
				}
				prev, after, res.HeadSeq = r.hash, r.seq, r.seq
				expect++
			}
			if len(batch) < verifyPage {
				break
			}
		}
		if !attested {
			res.fail(a.seq, "prune anchor is not backed by a retained "+ActionPruned+" event (anchor forged or its event deleted)")
			return nil
		}
		if res.HeadSeq > 0 {
			res.HeadHash = prev
		}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

func (r *Result) fail(seq int64, problem string) {
	r.OK, r.BrokenAt, r.Problem = false, seq, problem
	r.HeadSeq, r.HeadHash = 0, nil
}

// page reads up to limit events with a sequence number above after.
func (s *Store) page(ctx context.Context, q audit.Querier, after int64, limit int) ([]row, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+columns+" FROM "+s.tables.Events+" WHERE seq > ? ORDER BY seq LIMIT ?", after, limit)
	if err != nil {
		return nil, fmt.Errorf("auditchain: read events: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	var out []row
	for rows.Next() {
		var r row
		if err := rows.Scan(r.dest()...); err != nil {
			return nil, fmt.Errorf("auditchain: read events: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("auditchain: read events: %w", err)
	}
	return out, nil
}

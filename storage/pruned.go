package storage

import (
	"context"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Pruner removes old entries from a store that only its owner may delete
// from. The Store of the auditchain module is one.
type Pruner interface {
	// Prune removes what is older than before and returns how many entries
	// it removed; on failure, how many it had removed.
	Prune(ctx context.Context, before time.Time) (int64, error)
	// PrunePreview reports what Prune with the same before would remove:
	// the number of entries and an estimate of their bytes.
	PrunePreview(ctx context.Context, before time.Time) (events, bytes int64, err error)
}

// PrunedSource is a [Source] whose usage is read from a table and whose
// cleanup is done by a [Pruner]; create it with [Pruned]. Use it as the
// Source of a [Category]: [New] binds it to the database, and its methods
// return an error wrapping [ErrInvalidOption] until then.
//
// What a cleanup removes is up to the Pruner. The auditchain Store cuts a
// prefix of its chain, so it can also remove an entry newer than the cutoff
// that was written before an older one; it always keeps the newest entry;
// and it appends an entry of its own recording the cut.
//
// The bytes of a cleanup are the Pruner's estimate, taken just before it
// prunes.
type PrunedSource struct {
	table  Table
	pruner Pruner
}

// Pruned returns a source that reports the usage of t and cleans up through
// p. t.Where must be empty, because a Pruner could not honor it; [New]
// refuses it otherwise, and a nil p.
func Pruned(t Table, p Pruner) PrunedSource { return PrunedSource{table: t, pruner: p} }

// Usage returns an error wrapping [ErrInvalidOption]: a PrunedSource works
// once [New] has bound it.
func (PrunedSource) Usage(context.Context) (Usage, error) { return Usage{}, unbound() }

// Cleanup returns an error wrapping [ErrInvalidOption]: a PrunedSource works
// once [New] has bound it.
func (PrunedSource) Cleanup(context.Context, time.Time, bool) (Result, error) {
	return Result{}, unbound()
}

type boundPruned struct {
	table  boundTable
	pruner Pruner
}

func bindPruned(db *sqlitedb.DB, p PrunedSource) (Source, error) {
	switch {
	case p.pruner == nil:
		return nil, invalid("a pruned source needs a Pruner")
	case p.table.Where != "":
		return nil, invalid("a pruned source takes no Where condition")
	}
	t, err := bindTable(db, p.table)
	if err != nil {
		return nil, err
	}
	return boundPruned{table: t, pruner: p.pruner}, nil
}

// Usage implements [Source].
func (b boundPruned) Usage(ctx context.Context) (Usage, error) { return b.table.Usage(ctx) }

// Cleanup implements [Source].
func (b boundPruned) Cleanup(ctx context.Context, before time.Time, dryRun bool) (Result, error) {
	res := Result{Before: before, DryRun: dryRun}
	events, size, err := b.pruner.PrunePreview(ctx, before)
	if err != nil {
		return res, fmt.Errorf("storage: preview prune: %w", err)
	}
	if dryRun {
		res.Count, res.Bytes = events, size
		return res, nil
	}
	res.Count, err = b.pruner.Prune(ctx, before)
	if err != nil {
		// What is left tells how many bytes went before the failure, also
		// when ctx is what ended it.
		if _, left, perr := b.pruner.PrunePreview(context.WithoutCancel(ctx), before); perr == nil && res.Count > 0 {
			res.Bytes = max(size-left, 0)
		}
		return res, fmt.Errorf("storage: prune: %w", err)
	}
	if res.Count > 0 {
		res.Bytes = size
	}
	return res, nil
}

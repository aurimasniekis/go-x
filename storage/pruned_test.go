package storage_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/storage"
)

var _ storage.Pruner = (*auditchain.Store)(nil)

func auditTable() storage.Table {
	return storage.Table{Name: "audit_events", TimeColumn: "at", SizeColumns: []string{"action", "actor_id"}}
}

func TestPrunedAudit(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	log, err := auditchain.New(t.Context(), db, auditchain.WithClock(fixed))
	if err != nil {
		t.Fatal(err)
	}
	for _, age := range []time.Duration{40 * day, 35 * day, 2 * day} {
		e := audit.Event{Action: "user.login", Time: now.Add(-age), Actor: audit.Actor{Kind: audit.KindUser, ID: "alice"}}
		if err := log.Write(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	s := newStorage(t, db, "", storage.Pruned(auditTable(), log))
	list, err := s.List(t.Context())
	if err != nil || list[0].Count != 3 || !list[0].Oldest.Equal(now.Add(-40*day)) {
		t.Fatalf("List = %+v, %v", list, err)
	}
	preview, err := s.Cleanup(t.Context(), "c", 30*day, true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.CleanupBefore(t.Context(), "c", preview.Before, false)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Count != 2 || preview.Bytes <= 0 || got.Count != preview.Count || got.Bytes != preview.Bytes {
		t.Errorf("preview %+v, cleanup %+v", preview, got)
	}
	// One old event removed leaves the newest and the record of the cut.
	if n := count(t, db, "audit_events"); n != 2 {
		t.Errorf("%d events left, want 2", n)
	}
	// However old, the newest event stays and the chain verifies.
	if _, err := s.CleanupBefore(t.Context(), "c", now.Add(-time.Millisecond), false); err != nil {
		t.Fatal(err)
	}
	res, err := log.Verify(t.Context())
	if err != nil || !res.OK || res.Events == 0 {
		t.Errorf("Verify = %+v, %v", res, err)
	}
}

// pruner holds ten entries of ten bytes and can fail.
type pruner struct {
	left       int64
	previewErr error
	pruneErr   error
	prunes     int64 // entries removed before pruneErr
	cancel     context.CancelFunc
}

func (p *pruner) Prune(context.Context, time.Time) (int64, error) {
	n := p.left
	if p.pruneErr != nil {
		n = p.prunes
	}
	p.left -= n
	if p.cancel != nil {
		p.cancel()
	}
	return n, p.pruneErr
}

func (p *pruner) PrunePreview(ctx context.Context, _ time.Time) (events, bytes int64, err error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	return p.left, p.left * 10, p.previewErr
}

func TestPrunedFailure(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	db := sqlitetest.Open(t)
	tests := []struct {
		name   string
		pruner pruner
		cancel bool
		count  int64
		bytes  int64
	}{
		{name: "preview", pruner: pruner{left: 10, previewErr: boom}},
		{name: "nothing done", pruner: pruner{left: 10, pruneErr: boom}},
		{name: "partly done", pruner: pruner{left: 10, pruneErr: boom, prunes: 4}, count: 4, bytes: 40},
		{name: "canceled midway", pruner: pruner{left: 10, pruneErr: boom, prunes: 4}, cancel: true, count: 4, bytes: 40},
		{name: "nothing to do", pruner: pruner{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := tt.pruner
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancel {
				p.cancel = cancel
			}
			s := newStorage(t, db, "", storage.Pruned(auditTable(), &p))
			res, err := s.Cleanup(ctx, "c", day, false)
			wantErr := p.previewErr != nil || p.pruneErr != nil
			if wantErr != errors.Is(err, boom) || res.Count != tt.count || res.Bytes != tt.bytes {
				t.Errorf("Cleanup = %+v, %v", res, err)
			}
		})
	}
}

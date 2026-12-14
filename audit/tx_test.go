package audit_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
)

// noQuerier is a Querier that must not be called.
type noQuerier struct{ audit.Querier }

type txSpy struct {
	gotQ audit.Querier
	err  error
	n    int
}

func (s *txSpy) Write(context.Context, audit.Event) error { return errors.New("plain write used") }

func (s *txSpy) WriteTx(_ context.Context, q audit.Querier, _ audit.Event) error {
	s.gotQ, s.n = q, s.n+1
	return s.err
}

var _ audit.Querier = (*sql.Tx)(nil)

func TestRecordTx(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	plain := audit.SinkFunc(func(context.Context, audit.Event) error { return nil })
	cases := []struct {
		name    string
		rec     func(s *txSpy) *audit.Recorder
		event   audit.Event
		wantErr error
		wantN   int
	}{
		{"writes with the querier", func(s *txSpy) *audit.Recorder { return audit.New(s) }, audit.Event{Action: "a.b"}, nil, 1},
		{"sink error wrapped", func(s *txSpy) *audit.Recorder { s.err = boom; return audit.New(s) }, audit.Event{Action: "a.b"}, boom, 1},
		{"invalid event", func(s *txSpy) *audit.Recorder { return audit.New(s) }, audit.Event{}, audit.ErrInvalidEvent, 0},
		{"unsupported sink", func(*txSpy) *audit.Recorder { return audit.New(plain) }, audit.Event{Action: "a.b"}, audit.ErrTxUnsupported, 0},
		{"no sink discards", func(*txSpy) *audit.Recorder { return audit.New(nil) }, audit.Event{Action: "a.b"}, nil, 0},
		{"nil recorder", func(*txSpy) *audit.Recorder { return nil }, audit.Event{Action: "a.b"}, nil, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := &txSpy{}
			q := &noQuerier{}
			err := c.rec(s).RecordTx(t.Context(), q, c.event)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("RecordTx = %v, want %v", err, c.wantErr)
			}
			if s.n != c.wantN {
				t.Errorf("WriteTx called %d times, want %d", s.n, c.wantN)
			}
			if c.wantN > 0 && s.gotQ != audit.Querier(q) {
				t.Error("sink did not get the caller's querier")
			}
		})
	}
}

func TestRecordTxKeepsContextValues(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(audit.WithActor(t.Context(), audit.Actor{Kind: audit.KindUser, ID: "u1", Run: "r1"}))
	cancel()
	var mem audit.MemorySink
	if err := audit.New(&mem).RecordTx(ctx, nil, audit.Event{Action: "a.b"}); err != nil {
		t.Fatal(err)
	}
	evs := mem.Events()
	if len(evs) != 1 || evs[0].Actor.Run != "r1" {
		t.Errorf("events = %+v", evs)
	}
}

func TestTeeWriteTx(t *testing.T) {
	t.Parallel()
	plain := audit.SinkFunc(func(context.Context, audit.Event) error { return nil })
	t.Run("all support", func(t *testing.T) {
		t.Parallel()
		var a, b audit.MemorySink
		if err := audit.New(audit.Tee(&a, nil, &b)).RecordTx(t.Context(), nil, audit.Event{Action: "a.b"}); err != nil {
			t.Fatal(err)
		}
		if a.Len() != 1 || b.Len() != 1 {
			t.Errorf("lens = %d, %d", a.Len(), b.Len())
		}
	})
	t.Run("one unsupported writes nothing", func(t *testing.T) {
		t.Parallel()
		var a audit.MemorySink
		err := audit.New(audit.Tee(&a, plain)).RecordTx(t.Context(), nil, audit.Event{Action: "a.b"})
		if !errors.Is(err, audit.ErrTxUnsupported) || a.Len() != 0 {
			t.Errorf("err = %v, len = %d", err, a.Len())
		}
	})
	t.Run("errors joined", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		err := audit.New(audit.Tee(&txSpy{err: boom}, &audit.MemorySink{})).RecordTx(t.Context(), nil, audit.Event{Action: "a.b"})
		if !errors.Is(err, boom) {
			t.Errorf("err = %v", err)
		}
	})
}

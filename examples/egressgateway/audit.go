package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

var errStoreOff = errors.New("the audit store is switched off")

// auditStore stands for an audit store on another machine: it can be switched
// off. Everything else in the program writes to the buffer in front of it.
type auditStore struct {
	next   audit.Sink
	off    atomic.Bool
	stored func(audit.Event) // for tests; may be nil
}

// Write implements audit.Sink.
func (s *auditStore) Write(ctx context.Context, e audit.Event) error {
	if s.off.Load() {
		return errStoreOff
	}
	err := s.next.Write(ctx, e)
	if err == nil && s.stored != nil {
		s.stored(e)
	}
	return err
}

// auditPipeline is recorder -> buffer (this machine) -> store ("remote").
type auditPipeline struct {
	store    *auditStore
	chain    *auditchain.Store
	buffer   *auditbuffer.Buffer
	recorder *audit.Recorder
	bufferDB *sqlitedb.DB
	// delivered fires after each delivery round of the buffer.
	delivered notifier
}

// openAudit wires the pipeline. The buffer needs a database of its own that
// syncs every commit; the chain here is a second file that plays the remote
// store. With a really local store, auditchain is enough and no buffer is
// needed.
func (n *Node) openAudit(ctx context.Context) error {
	chainDB, err := n.openDB(ctx, filepath.Join(n.dir, "audit-chain.db"))
	if err != nil {
		return err
	}
	chain, err := auditchain.New(ctx, chainDB)
	if err != nil {
		return fmt.Errorf("audit chain: %w", err)
	}
	bufferDB, err := n.openDurableDB(ctx, filepath.Join(n.dir, "audit-buffer.db"))
	if err != nil {
		return err
	}
	var sink audit.Sink = chain
	if n.cfg.wrapAudit != nil {
		sink = n.cfg.wrapAudit(sink)
	}
	p := &auditPipeline{store: &auditStore{next: sink, stored: n.cfg.stored}, chain: chain, bufferDB: bufferDB}
	p.buffer, err = auditbuffer.New(ctx, bufferDB, auditbuffer.To(p.store),
		// The default delay grows to 30 seconds. The buffer has no "the store
		// is back" call, so the delay is also how long delivery takes to
		// resume.
		auditbuffer.WithPolicy(backoff.Policy{Base: 100 * time.Millisecond, Max: time.Second, Jitter: 0.5}),
		auditbuffer.WithObserver(func(auditbuffer.Status) { p.delivered.fire() }),
		auditbuffer.WithLogger(n.log.With(slog.String("component", "auditbuffer"))),
	)
	if err != nil {
		return fmt.Errorf("audit buffer: %w", err)
	}
	p.recorder = audit.New(p.buffer)
	n.audit = p
	return nil
}

package auditchain_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// exampleStore opens a database in a new directory and a Store over it with
// a fixed clock, so that the examples print the same thing every time. The
// returned function removes the directory.
func exampleStore(opts ...auditchain.Option) (*auditchain.Store, *sqlitedb.DB, func()) {
	dir, err := os.MkdirTemp("", "auditchain-example")
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	db, err := sqlitedb.Open(ctx, filepath.Join(dir, "audit.db"))
	if err != nil {
		panic(err)
	}
	clock := auditchain.WithClock(func() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) })
	s, err := auditchain.New(ctx, db, append([]auditchain.Option{clock}, opts...)...)
	if err != nil {
		panic(err)
	}
	return s, db, func() { _ = db.Close(); _ = os.RemoveAll(dir) }
}

// A sender that may deliver an event twice sets ID and Time once. The second
// Write is refused with ErrDuplicate, which means the event is recorded. A
// different event under the same ID is refused with ErrIDReused and is not
// recorded.
func ExampleStore_Write_duplicate() {
	s, _, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	e := audit.Event{ID: "evt_from_sender", Time: time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC), Action: "project.rename"}
	other := e
	other.Action = "project.delete"

	events := []audit.Event{e, e, other}
	for i := range events {
		err := s.Write(ctx, events[i])
		switch {
		case err == nil:
			fmt.Println("recorded")
		case errors.Is(err, auditchain.ErrDuplicate):
			fmt.Println("already recorded")
		case errors.Is(err, auditchain.ErrIDReused):
			fmt.Println("ID reused: keep the event and alert")
		default:
			fmt.Println(err) // not known to be recorded: send it again later
		}
	}
	// Output:
	// recorded
	// already recorded
	// ID reused: keep the event and alert
}

// Install and Verify create and check the tables without a Store, for apps
// that copy auditchain.Schema into their own migrations.
func ExampleVerify() {
	_, db, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	fmt.Println(auditchain.Verify(ctx, db.Read()))
	_, err := db.Write().ExecContext(ctx, "CREATE TABLE other_audit (seq INTEGER PRIMARY KEY)")
	if err != nil {
		fmt.Println(err)
		return
	}
	err = auditchain.Tables{Events: "other_audit", Prune: "other_prune"}.Install(ctx, db.Write())
	fmt.Println(errors.Is(err, auditchain.ErrSchemaMismatch))
	// Output:
	// <nil>
	// true
}

// Record an audit event in the same transaction as the change it describes,
// then verify the chain. An audit.Recorder completes the event (ID, time,
// actor from the context) and calls the Store's WriteTx.
func Example() {
	s, db, cleanup := exampleStore()
	defer cleanup()
	ctx := audit.WithActor(context.Background(), audit.Actor{Kind: audit.KindUser, ID: "alice"})
	rec := audit.New(s)

	err := db.Tx(ctx, "project.rename", func(tx *sqlitedb.Tx) error {
		// ... update the project row with tx here ...
		return rec.RecordTx(ctx, tx, audit.Event{
			Action: "project.rename",
			Target: audit.Target{Kind: "project", ID: "p1"},
		})
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	res, err := s.Verify(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("ok:", res.OK, "events:", res.Events, "head:", res.HeadSeq)
	// Output: ok: true events: 1 head: 1
}

// Verify reports the first event that was edited, deleted or reordered. Here
// someone with write access to the database changes who did something.
func ExampleStore_Verify() {
	s, db, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	for _, action := range []string{"user.login", "token.create", "token.revoke"} {
		if err := s.Write(ctx, audit.Event{Action: action, Actor: audit.Actor{Kind: audit.KindUser, ID: "alice"}}); err != nil {
			fmt.Println(err)
			return
		}
	}
	if _, err := db.Write().ExecContext(ctx, "UPDATE audit_events SET actor_id = 'mallory' WHERE seq = 2"); err != nil {
		fmt.Println(err)
		return
	}

	res, err := s.Verify(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("ok: %v, broken at %d: %s\n", res.OK, res.BrokenAt, res.Problem)
	// Output: ok: false, broken at 2: hash mismatch (event modified)
}

// List pages through events, newest first, with an opaque cursor and filters.
func ExampleStore_List() {
	s, _, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	for i, action := range []string{"user.login", "project.rename", "user.login", "user.logout"} {
		e := audit.Event{Action: action, Time: time.Date(2030, 1, 2, 3, i, 0, 0, time.UTC), Actor: audit.Actor{ID: "u1"}}
		if err := s.Write(ctx, e); err != nil {
			fmt.Println(err)
			return
		}
	}
	opts := auditchain.ListOptions{ActorID: "u1", Limit: 3}
	for {
		page, err := s.List(ctx, opts)
		if err != nil {
			fmt.Println(err)
			return
		}
		for i := range page.Records {
			fmt.Println(page.Records[i].Seq, page.Records[i].Event.Action)
		}
		if page.NextCursor == "" {
			break
		}
		fmt.Println("-- next page")
		opts.Cursor = page.NextCursor
	}
	// Output:
	// 4 user.logout
	// 3 user.login
	// 2 project.rename
	// -- next page
	// 1 user.login
}

// ActionPrefix selects a family of actions and Via the channel they arrived
// through (Meta.Via).
func ExampleStore_List_actionPrefixAndVia() {
	s, _, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	for _, e := range []struct{ action, via string }{
		{"user.login", "http"},
		{"user.login", "cli"},
		{"project.rename", "http"},
		{"user.logout", "http"},
	} {
		if err := s.Write(ctx, audit.Event{Action: e.action, Meta: audit.Meta{Via: e.via}}); err != nil {
			fmt.Println(err)
			return
		}
	}
	page, err := s.List(ctx, auditchain.ListOptions{ActionPrefix: "user.", Via: "http"})
	if err != nil {
		fmt.Println(err)
		return
	}
	for i := range page.Records {
		fmt.Println(page.Records[i].Seq, page.Records[i].Event.Action)
	}
	// Output:
	// 4 user.logout
	// 1 user.login
}

// Seal the details of every event with a keyring purpose. The database holds
// ciphertext, Verify needs no key, and Query opens the details only through a
// Store that has the key.
func ExampleWithSealer() {
	ctx := context.Background()
	kek, err := keyring.NewLocalWrapper(bytes.Repeat([]byte{0x5c}, keyring.KEKSize)) // use a real KEK in an application
	if err != nil {
		fmt.Println(err)
		return
	}
	kr, err := keyring.Load(ctx, keyring.NewMemoryStore(), kek, []keyring.Purpose{"audit"})
	if err != nil {
		fmt.Println(err)
		return
	}
	s, db, cleanup := exampleStore(auditchain.WithSealer(kr.Sealer("audit")))
	defer cleanup()

	e := audit.Event{Action: "token.revoke", Details: map[string]any{"reason": "leaked in a chat"}}
	if err := s.Write(ctx, e); err != nil {
		fmt.Println(err)
		return
	}
	recs, err := s.Query(ctx, auditchain.Filter{})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("with the key:", recs[0].Event.Details["reason"])

	// A Store without the sealer lists the event but cannot read its details.
	keyless, err := auditchain.New(ctx, db)
	if err != nil {
		fmt.Println(err)
		return
	}
	recs, err = keyless.Query(ctx, auditchain.Filter{})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("without the key:", recs[0].Event.Action, recs[0].Sealed, recs[0].Event.Details)
	// Output:
	// with the key: leaked in a chat
	// without the key: token.revoke true map[]
}

// WithUseNumber reads the numbers in Details back exactly, as json.Number.
// Without it they are float64, which rounds integers above 2^53.
func ExampleWithUseNumber() {
	s, db, cleanup := exampleStore(auditchain.WithUseNumber())
	defer cleanup()
	ctx := context.Background()
	e := audit.Event{Action: "file.upload", Details: map[string]any{"bytes": int64(9007199254740993)}}
	if err := s.Write(ctx, e); err != nil {
		fmt.Println(err)
		return
	}
	recs, err := s.Query(ctx, auditchain.Filter{})
	if err != nil {
		fmt.Println(err)
		return
	}
	num, ok := recs[0].Event.Details["bytes"].(json.Number)
	if !ok {
		fmt.Println("not a json.Number")
		return
	}
	size, err := num.Int64()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("exact:", size)

	// The same event read by a Store without the option.
	lossy, err := auditchain.New(ctx, db)
	if err != nil {
		fmt.Println(err)
		return
	}
	recs, err = lossy.Query(ctx, auditchain.Filter{})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("float64: %.0f\n", recs[0].Event.Details["bytes"])
	// Output:
	// exact: 9007199254740993
	// float64: 9007199254740992
}

// Prune deletes old events but keeps the hash of the last one as an anchor,
// so the rest of the chain still verifies. It also appends an audit.pruned
// event that records what was deleted.
func ExampleStore_Prune() {
	s, _, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		e := audit.Event{Action: "job.run", Time: start.AddDate(0, 0, i)}
		if err := s.Write(ctx, e); err != nil {
			fmt.Println(err)
			return
		}
	}

	deleted, err := s.Prune(ctx, start.AddDate(0, 0, 3)) // keep the last two days
	if err != nil {
		fmt.Println(err)
		return
	}
	res, err := s.Verify(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("deleted:", deleted, "ok:", res.OK, "pruned through:", res.PrunedThrough, "events left:", res.Events)
	// Output: deleted: 3 ok: true pruned through: 3 events left: 3
}

// PruneChecked runs a check first in each batch's transaction. Here a row in
// the application's own table puts the log on hold: nothing is deleted while
// it is there.
func ExampleStore_PruneChecked() {
	s, db, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		e := audit.Event{Action: "job.run", Time: start.AddDate(0, 0, i)}
		if err := s.Write(ctx, e); err != nil {
			fmt.Println(err)
			return
		}
	}
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE retention_hold (reason TEXT); INSERT INTO retention_hold VALUES ('review')"); err != nil {
		fmt.Println(err)
		return
	}

	errHold := errors.New("retention hold is set")
	check := func(ctx context.Context, tx *sqlitedb.Tx) error {
		var holds int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM retention_hold").Scan(&holds); err != nil {
			return err
		}
		if holds > 0 {
			return errHold
		}
		return nil
	}
	cutoff := start.AddDate(0, 0, 3)
	deleted, err := s.PruneChecked(ctx, cutoff, check)
	fmt.Println("deleted:", deleted, "held:", errors.Is(err, errHold))

	if _, err := db.Write().ExecContext(ctx, "DELETE FROM retention_hold"); err != nil {
		fmt.Println(err)
		return
	}
	deleted, err = s.PruneChecked(ctx, cutoff, check)
	fmt.Println("deleted:", deleted, "error:", err)
	// Output:
	// deleted: 0 held: true
	// deleted: 3 error: <nil>
}

// PrunePreview reports what Prune would delete and changes nothing, for a
// confirmation before pruning. The byte count is an estimate.
func ExampleStore_PrunePreview() {
	s, _, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		e := audit.Event{Action: "job.run", Time: start.AddDate(0, 0, i)}
		if err := s.Write(ctx, e); err != nil {
			fmt.Println(err)
			return
		}
	}

	cutoff := start.AddDate(0, 0, 3)
	events, size, err := s.PrunePreview(ctx, cutoff)
	if err != nil {
		fmt.Println(err)
		return
	}
	deleted, err := s.Prune(ctx, cutoff)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("would delete:", events, "has data:", size > 0, "deleted:", deleted)
	// Output: would delete: 3 has data: true deleted: 3
}

// PruneMeasured deletes like Prune and reports the events and bytes that this
// call removed, also when it returns an error after some batches.
func ExampleStore_PruneMeasured() {
	s, _, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		e := audit.Event{Action: "job.run", Time: start.AddDate(0, 0, i)}
		if err := s.Write(ctx, e); err != nil {
			fmt.Println(err)
			return
		}
	}

	removed, err := s.PruneMeasured(ctx, start.AddDate(0, 0, 3), nil)
	// removed holds what is gone even when err is not nil.
	fmt.Println("removed:", removed.Events, "has data:", removed.Bytes > 0, "error:", err)
	// Output: removed: 3 has data: true error: <nil>
}

// Size measures the whole log like PrunePreview measures the part Prune would
// delete, to show the two side by side. Here all but the newest event is old
// enough to go.
func ExampleStore_Size() {
	s, _, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 5 {
		e := audit.Event{Action: "job.run", Time: start.AddDate(0, 0, i)}
		if err := s.Write(ctx, e); err != nil {
			fmt.Println(err)
			return
		}
	}

	total, totalBytes, err := s.Size(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	old, oldBytes, err := s.PrunePreview(ctx, start.AddDate(0, 0, 30))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("events:", total, "would delete:", old, "of the data:", oldBytes < totalBytes)
	// Output: events: 5 would delete: 4 of the data: true
}

// Query lists events by action, actor or target, with their sequence numbers.
func ExampleStore_Query() {
	s, _, cleanup := exampleStore()
	defer cleanup()
	ctx := context.Background()
	for _, e := range []struct{ action, actor string }{
		{"user.login", "alice"},
		{"user.login", "bob"},
		{"user.logout", "bob"},
	} {
		if err := s.Write(ctx, audit.Event{Action: e.action, Actor: audit.Actor{ID: e.actor}}); err != nil {
			fmt.Println(err)
			return
		}
	}
	recs, err := s.Query(ctx, auditchain.Filter{ActorID: "bob", Newest: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	for i := range recs {
		fmt.Println(recs[i].Seq, recs[i].Event.Action)
	}
	// Output:
	// 3 user.logout
	// 2 user.login
}

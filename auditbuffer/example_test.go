package auditbuffer_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // the driver of the example databases

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// exampleDB opens a buffer database in a temporary directory.
func exampleDB() (*sqlitedb.DB, func()) {
	dir, err := os.MkdirTemp("", "auditbuffer")
	if err != nil {
		panic(err)
	}
	db, err := sqlitedb.Open(context.Background(), filepath.Join(dir, "audit-buffer.db"),
		sqlitedb.WithSynchronous(sqlitedb.SynchronousFull), sqlitedb.WithLock())
	if err != nil {
		panic(err)
	}
	return db, func() {
		_ = db.Close()
		_ = os.RemoveAll(dir)
	}
}

// runInBackground runs delivery and returns the function that stops it and
// waits.
func runInBackground(b *auditbuffer.Buffer) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = b.Run(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func printSink() audit.Sink {
	return audit.SinkFunc(func(_ context.Context, e audit.Event) error {
		fmt.Println("destination got", e.Action)
		return nil
	})
}

// A Buffer is an audit.Sink: record through it, and run it to deliver.
func Example() {
	db, closeDB := exampleDB()
	defer closeDB()
	ctx := context.Background()

	empty := make(chan struct{})
	var once sync.Once
	buf, err := auditbuffer.New(ctx, db, auditbuffer.To(printSink()),
		auditbuffer.WithObserver(func(st auditbuffer.Status) {
			if st.Pending == 0 {
				once.Do(func() { close(empty) })
			}
		}))
	if err != nil {
		panic(err)
	}

	// Write returns once the event is synced to disk, whether or not the
	// destination is reachable.
	if err := audit.New(buf).Record(ctx, audit.Event{Action: "project.create"}); err != nil {
		panic(err)
	}
	st, err := buf.Status(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println("pending:", st.Pending)

	stop := runInBackground(buf) // normally runs for as long as the program
	<-empty
	stop()
	// Output:
	// pending: 1
	// destination got project.create
}

// Level Delivered is for operations that must not happen until the record is
// at the destination.
func ExampleWithLevel() {
	db, closeDB := exampleDB()
	defer closeDB()
	ctx := context.Background()
	down := audit.SinkFunc(func(context.Context, audit.Event) error { return errors.New("connection refused") })

	buf, err := auditbuffer.New(ctx, db, auditbuffer.To(down),
		auditbuffer.WithLevel(func(e audit.Event) auditbuffer.Level {
			if e.Action == "credential.use" {
				return auditbuffer.Delivered
			}
			return auditbuffer.Stored
		}),
		auditbuffer.WithDeliveryWait(50*time.Millisecond))
	if err != nil {
		panic(err)
	}
	defer runInBackground(buf)()

	err = audit.New(buf).Record(ctx, audit.Event{Action: "credential.use"})
	fmt.Println("refuse the operation:", errors.Is(err, auditbuffer.ErrNotDelivered))
	st, _ := buf.Status(ctx)
	fmt.Println("and the event is still stored:", st.Pending == 1)
	// Output:
	// refuse the operation: true
	// and the event is still stored: true
}

// The reserve keeps room for the events that matter most when a flood of
// ordinary ones fills the buffer.
func ExampleWithReserved() {
	db, closeDB := exampleDB()
	defer closeDB()
	ctx := context.Background()

	buf, err := auditbuffer.New(ctx, db, auditbuffer.To(printSink()),
		auditbuffer.WithMaxEvents(10),
		auditbuffer.WithReserve(20),
		auditbuffer.WithReserved(func(e audit.Event) bool { return e.Action == "user.grant" }))
	if err != nil {
		panic(err)
	}
	rec := audit.New(buf)
	var refused int
	for range 12 {
		if err := rec.Record(ctx, audit.Event{Action: "page.view"}); errors.Is(err, auditbuffer.ErrFull) {
			refused++
		}
	}
	fmt.Println("ordinary events refused:", refused)
	fmt.Println("grant:", rec.Record(ctx, audit.Event{Action: "user.grant"}))
	st, _ := buf.Status(ctx)
	fmt.Println(st.Pending, st.Lost, st.Full)
	// Output:
	// ordinary events refused: 4
	// grant: <nil>
	// 9 4 true
}

// An event the destination refuses for good is kept as dead until it is
// requeued.
func ExampleBuffer_Requeue() {
	db, closeDB := exampleDB()
	defer closeDB()
	ctx := context.Background()
	broken := true
	sink := audit.SinkFunc(func(_ context.Context, e audit.Event) error {
		if broken {
			return fmt.Errorf("%w: unknown action", audit.ErrInvalidEvent)
		}
		fmt.Println("destination got", e.Action)
		return nil
	})
	buf, err := auditbuffer.New(ctx, db, auditbuffer.To(sink),
		// Each write waits for the destination.
		auditbuffer.WithLevel(func(audit.Event) auditbuffer.Level { return auditbuffer.Delivered }))
	if err != nil {
		panic(err)
	}
	defer runInBackground(buf)()

	e := audit.Event{ID: "evt_1", Action: "project.create"}
	fmt.Println("refused:", errors.Is(buf.Write(ctx, e), auditbuffer.ErrRefused))

	broken = false // the destination was fixed
	n, err := buf.Requeue(ctx)
	fmt.Println(n, err)
	// Writing the same event again waits for its delivery.
	fmt.Println(buf.Write(ctx, e))
	// Output:
	// refused: true
	// 1 <nil>
	// destination got project.create
	// <nil>
}

// Status has the figures to alert on.
func ExampleBuffer_Status() {
	db, closeDB := exampleDB()
	defer closeDB()
	ctx := context.Background()
	buf, err := auditbuffer.New(ctx, db, auditbuffer.To(printSink()))
	if err != nil {
		panic(err)
	}
	if err := audit.New(buf).Record(ctx, audit.Event{Action: "project.create"}); err != nil {
		panic(err)
	}
	st, err := buf.Status(ctx)
	fmt.Println(st.Pending, st.Dead, st.Lost, st.Full, err)
	// Output: 1 0 0 false <nil>
}

// An application that runs its own migrations copies Schema into them and
// checks the result.
func ExampleVerify() {
	db, closeDB := exampleDB()
	defer closeDB()
	ctx := context.Background()
	if _, err := db.Write().ExecContext(ctx, auditbuffer.Schema); err != nil {
		panic(err)
	}
	fmt.Println(auditbuffer.Verify(ctx, db))
	// Output: <nil>
}

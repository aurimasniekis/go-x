package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/jobs"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// openExampleDB opens a throwaway SQLite database with the jobs table
// installed. Real programs open their own database once at startup.
func openExampleDB(ctx context.Context) (db *sqlitedb.DB, cleanup func()) {
	dir, err := os.MkdirTemp("", "jobs-example-")
	if err != nil {
		panic(err)
	}
	db, err = sqlitedb.Open(ctx, filepath.Join(dir, "app.db"))
	if err != nil {
		panic(err)
	}
	if err := jobs.Install(ctx, db.Write()); err != nil {
		panic(err)
	}
	return db, func() { _ = db.Close(); _ = os.RemoveAll(dir) }
}

// Install creates the table, Verify checks one you created yourself, and a
// table of that name with other columns is refused.
func ExampleInstall() {
	ctx := context.Background()
	db, cleanup := openExampleDB(ctx)
	defer cleanup()

	fmt.Println("verify:", jobs.Verify(ctx, db.Write()))
	fmt.Println("install again:", jobs.Install(ctx, db.Write()))

	// Another name: the Runner needs the same name through WithTable.
	fmt.Println("custom table:", jobs.Table("app_jobs").Install(ctx, db.Write()))
	_, err := jobs.NewRunner(db.Write(), jobs.WithTable("app_jobs"))
	fmt.Println("runner:", err)

	_, err = db.Write().ExecContext(ctx, "CREATE TABLE other_jobs (id TEXT)")
	if err != nil {
		panic(err)
	}
	err = jobs.Table("other_jobs").Install(ctx, db.Write())
	fmt.Println("mismatch:", errors.Is(err, jobs.ErrSchemaMismatch))
	// Output:
	// verify: <nil>
	// install again: <nil>
	// custom table: <nil>
	// runner: <nil>
	// mismatch: true
}

// Register a handler, enqueue a job and run the worker until the handler has
// seen it. Run takes the database's write pool; Enqueue joins the caller's
// transaction when it gets one.
func Example() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db, cleanup := openExampleDB(ctx)
	defer cleanup()

	runner, err := jobs.NewRunner(db.Write(), jobs.WithConcurrency(2))
	if err != nil {
		panic(err)
	}
	done := make(chan struct{})
	err = runner.Register("send-email", jobs.Spec{MaxAttempts: 3, Timeout: time.Minute},
		func(ctx context.Context, job jobs.Job) error {
			fmt.Printf("sending %s (attempt %d)\n", job.Payload, job.Attempt)
			close(done)
			return nil
		})
	if err != nil {
		panic(err)
	}

	finished := make(chan error, 1)
	go func() { finished <- runner.Run(ctx) }()

	_, _, err = runner.Enqueue(ctx, nil, "send-email", []byte("welcome"), jobs.EnqueueOptions{})
	if err != nil {
		panic(err)
	}
	runner.Wake()

	<-done
	cancel()
	fmt.Println("run ended:", <-finished)
	// Output:
	// sending welcome (attempt 1)
	// run ended: <nil>
}

// Enqueue inside the transaction that changes your data, so the job exists
// exactly when the change committed. A DedupKey keeps one queued or running
// job per kind and key.
func ExampleRunner_Enqueue() {
	ctx := context.Background()
	db, cleanup := openExampleDB(ctx)
	defer cleanup()
	runner, err := jobs.NewRunner(db.Write())
	if err != nil {
		panic(err)
	}

	enqueue := func() (created bool) {
		err := db.Tx(ctx, "signup", func(tx *sqlitedb.Tx) error {
			// ... insert the user row with tx here ...
			_, created, err = runner.Enqueue(ctx, tx, "send-email", []byte("welcome"),
				jobs.EnqueueOptions{DedupKey: "user-42"})
			return err
		})
		if err != nil {
			panic(err)
		}
		return created
	}
	fmt.Println("first created:", enqueue())
	fmt.Println("second created:", enqueue())
	// Output:
	// first created: true
	// second created: false
}

// Permanent stops retries: use it for errors that another attempt cannot fix,
// such as a payload that does not decode.
func ExamplePermanent() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	db, cleanup := openExampleDB(ctx)
	defer cleanup()

	failed := make(chan jobs.Event, 1)
	runner, err := jobs.NewRunner(db.Write(),
		jobs.WithBackoff(backoff.Policy{Base: time.Second}),
		jobs.WithObserver(jobs.ObserverFunc(func(e jobs.Event) {
			if e.Type == jobs.EventFailed {
				failed <- e
			}
		})))
	if err != nil {
		panic(err)
	}
	err = runner.Register("import", jobs.Spec{MaxAttempts: 5}, func(ctx context.Context, job jobs.Job) error {
		return jobs.Permanent(errors.New("unsupported file format"))
	})
	if err != nil {
		panic(err)
	}
	if _, _, err := runner.Enqueue(ctx, nil, "import", nil, jobs.EnqueueOptions{}); err != nil {
		panic(err)
	}
	go func() { _ = runner.Run(ctx) }()

	e := <-failed
	fmt.Printf("failed after %d of %d attempts: %v\n", e.Job.Attempt, e.Job.MaxAttempts, e.Err)
	// Output: failed after 1 of 5 attempts: unsupported file format
}

// Periodic runs housekeeping on a timer and survives errors and panics: here
// the first call panics and the loop carries on.
func ExamplePeriodic() {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := jobs.Periodic(ctx, "cleanup", time.Millisecond, func(ctx context.Context) error {
		calls++
		switch calls {
		case 1:
			panic("disk hiccup")
		case 2:
			fmt.Println("second call ran")
			cancel()
		}
		return nil
	},
		jobs.RunImmediately(),
		jobs.OnPanic(func(name string, v any, _ []byte) { fmt.Printf("%s panicked: %v\n", name, v) }),
	)
	fmt.Println("stopped:", err)
	// Output:
	// cleanup panicked: disk hiccup
	// second call ran
	// stopped: <nil>
}

// A Scheduler runs named periodic tasks that can be listed and started by
// hand. Here a frequent task starts the hourly report ahead of its schedule.
func ExampleScheduler() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var s *jobs.Scheduler
	var once sync.Once
	s, err := jobs.NewScheduler([]jobs.Task{
		{Name: "report", Description: "Send the usage report", Every: time.Hour, Run: func(context.Context) error {
			fmt.Println("report: running")
			cancel()
			return nil
		}},
		{Name: "trigger", Every: time.Millisecond, Run: func(context.Context) error {
			once.Do(func() {
				fmt.Println("start itself:", errors.Is(s.Start("trigger"), jobs.ErrRunning))
				if err := s.Start("report"); err != nil {
					fmt.Println(err)
				}
			})
			return nil
		}},
	})
	if err != nil {
		panic(err)
	}
	fmt.Println("before Run:", s.Start("report"))

	// Run blocks until ctx ends and the running tasks have returned.
	if err := s.Run(ctx); err != nil {
		panic(err)
	}
	st := s.Status()[0]
	fmt.Printf("%s: %s, every %v, runs %d, failures %d\n", st.Name, st.Description, st.Every, st.Runs, st.Failures)
	// Output:
	// before Run: jobs: scheduler is not running
	// start itself: true
	// report: running
	// report: Send the usage report, every 1h0m0s, runs 1, failures 0
}

// Purge old finished jobs from a Periodic loop to keep the table small.
func ExampleRunner_Purge() {
	ctx, cancel := context.WithCancel(context.Background())
	db, cleanup := openExampleDB(ctx)
	defer cleanup()
	runner, err := jobs.NewRunner(db.Write())
	if err != nil {
		panic(err)
	}
	purge := func(ctx context.Context) error {
		n, err := runner.Purge(ctx, 7*24*time.Hour)
		fmt.Println("purged:", n)
		cancel()
		return err
	}
	_ = jobs.Periodic(ctx, "purge-jobs", time.Millisecond, purge)
	// Output: purged: 0
}

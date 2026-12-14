package health_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/aurimasniekis/go-x/health"
)

// fixedClock keeps the examples' output stable. In a service, leave the
// clock out: the checker uses the system clock in UTC.
type fixedClock struct{}

func (fixedClock) Now() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

func (fixedClock) After(time.Duration) <-chan time.Time { return nil }

// get sends a GET request to h and prints the answer.
func get(h http.Handler, path string) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
	fmt.Print(rec.Code, " ", rec.Body.String())
}

// A service registers its checks, mounts the handlers and marks itself
// ready once startup has finished. Readiness answers 503 until then.
// A failing optional check (here the cache) degrades readiness without
// taking the service out of rotation.
func Example() {
	checker := health.New(health.WithClock(fixedClock{}))
	checker.MustAdd(
		health.Check{Name: "db", Required: true, Func: func(ctx context.Context) error {
			return nil // for example db.PingContext(ctx)
		}},
		health.Check{Name: "cache", Func: func(ctx context.Context) error {
			return errors.New("dial tcp: connection refused")
		}},
	)

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", checker.Liveness())
	mux.Handle("GET /readyz", checker.Readiness())

	get(mux, "/readyz")
	checker.MarkReady()
	get(mux, "/readyz")
	get(mux, "/healthz")
	// Output:
	// 503 {"status":"starting","checks":[]}
	// 200 {"status":"degraded","checks":[{"name":"db","status":"ok","required":true},{"name":"cache","status":"degraded","required":false,"code":"check_failed"}],"checked_at":"2026-01-02T03:04:05Z"}
	// 200 {"status":"ok"}
}

// On shutdown, mark the checker stopping before draining connections:
// readiness answers 503 at once, so load balancers stop sending new
// requests, while liveness keeps answering 200 and the process is not
// restarted.
func ExampleChecker_MarkStopping() {
	checker := health.New()
	checker.MarkReady()

	checker.MarkStopping() // before draining connections with server.Shutdown
	get(checker.Readiness(), "/readyz")
	get(checker.Liveness(), "/healthz")
	// Output:
	// 503 {"status":"stopping","checks":[]}
	// 200 {"status":"ok"}
}

// Fail and Degrade attach a short public code to a check error. The code
// is safe to show on an unauthenticated endpoint; the wrapped error is
// the detail, shown only by the Details handler and in logs. Degrade
// keeps even a required check from failing readiness.
func ExampleFail() {
	errLocked := errors.New("database is locked")
	checker := health.New(health.WithClock(fixedClock{}))
	checker.MustAdd(
		health.Check{Name: "store", Required: true, Func: func(context.Context) error {
			return health.Degrade("store_busy", errLocked)
		}},
		health.Check{Name: "keys", Required: true, Func: func(context.Context) error {
			return health.Fail("keys_missing", nil)
		}},
	)
	checker.MarkReady()

	report := checker.Evaluate(context.Background())
	fmt.Println(report.Status)
	for _, c := range report.Checks {
		fmt.Printf("%s: %s %s (%s)\n", c.Name, c.Status, c.Code, c.Detail)
	}
	// Output:
	// failed
	// store: degraded store_busy (store_busy: database is locked)
	// keys: failed keys_missing (keys_missing)
}

// Snapshot returns the last evaluation without running checks, which is
// what a metrics collector should read. In a service, start
// go checker.Run(ctx, interval) to keep it current even when nobody polls
// readiness.
func ExampleChecker_Snapshot() {
	checker := health.New(health.WithClock(fixedClock{}))
	checker.MustAdd(health.Check{Name: "queue", Func: func(context.Context) error { return nil }})
	checker.MarkReady()
	fmt.Println(checker.Snapshot().Status) // nothing evaluated yet

	checker.Evaluate(context.Background()) // what Run and readiness requests do

	for _, c := range checker.Snapshot().Checks {
		fmt.Println(c.Name, c.Status)
	}
	// Output:
	// unknown
	// queue ok
}

// Probe is the body of a healthcheck subcommand for images without a
// shell or curl: exit 0 when the endpoint answers 2xx, 1 otherwise.
func ExampleProbe() {
	checker := health.New()
	srv := httptest.NewServer(checker.Readiness())
	defer srv.Close()

	err := health.Probe(context.Background(), srv.URL+"/readyz")
	fmt.Println(errors.Is(err, health.ErrUnhealthy))

	checker.MarkReady()
	err = health.Probe(context.Background(), srv.URL+"/readyz")
	fmt.Println(err) // in main: print it to stderr and exit 1 when not nil
	// Output:
	// true
	// <nil>
}

// DirWritable proves a data directory takes writes; DiskSpace degrades
// readiness before the filesystem fills up.
func ExampleDirWritable() {
	dir, err := os.MkdirTemp("", "health-example-")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	checker := health.New()
	checker.MustAdd(health.DirWritable("data.writable", dir))
	checker.MarkReady()
	fmt.Println(checker.Evaluate(context.Background()).Status)
	// Output: ready
}

// Reserve is the free space to keep: the larger of a byte count and a
// share of the filesystem.
func ExampleDiskUsage_Reserve() {
	const gib = 1 << 30
	u := health.DiskUsage{Total: 100 * gib, Free: 4 * gib, Avail: 3 * gib}

	fmt.Println(u.Reserve(2*gib, 5)/gib, "GiB reserve")
	fmt.Println("below:", u.BelowReserve(2*gib, 5))
	fmt.Printf("used: %.0f%%\n", u.UsedPercent())
	// Output:
	// 5 GiB reserve
	// below: true
	// used: 97%
}

// Flag turns a boolean into an optional check: it fails with the given
// code while the function returns false.
func ExampleFlag() {
	warm := false
	checker := health.New(health.WithClock(fixedClock{}), health.WithCacheTTL(0))
	checker.MustAdd(health.Flag("cache.warm", "cache_cold", func() bool { return warm }))
	checker.MarkReady()

	get(checker.Readiness(), "/readyz")
	warm = true
	get(checker.Readiness(), "/readyz")
	// Output:
	// 200 {"status":"degraded","checks":[{"name":"cache.warm","status":"degraded","required":false,"code":"cache_cold"}],"checked_at":"2026-01-02T03:04:05Z"}
	// 200 {"status":"ready","checks":[{"name":"cache.warm","status":"ok","required":false}],"checked_at":"2026-01-02T03:04:05Z"}
}

// WithCode makes a built-in check report your own code, for example to
// keep a code that dashboards already know.
func ExampleWithCode() {
	chk := health.DiskSpace("data.disk", os.TempDir(), math.MaxUint64, 0,
		health.WithCode(health.CodeDiskLow, "disk_reserve"))
	checker := health.New(health.WithClock(fixedClock{}))
	checker.MustAdd(chk)
	checker.MarkReady()
	r := checker.Evaluate(context.Background())
	fmt.Println(r.Checks[0].Code)
	// Output: disk_reserve
}

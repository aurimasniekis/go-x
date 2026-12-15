package jobs_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/jobs"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestSchemaForDefaultIsSchema(t *testing.T) {
	t.Parallel()
	got, err := jobs.SchemaFor(string(jobs.DefaultTable))
	if err != nil || got != jobs.Schema {
		t.Errorf("SchemaFor(default) = %q, %v", got, err)
	}
}

func TestSchemaForRejectsBadNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "a-b", "x; DROP TABLE y", "1abc", "a b"} {
		if _, err := jobs.SchemaFor(name); !errors.Is(err, jobs.ErrInvalidOption) {
			t.Errorf("SchemaFor(%q) err = %v", name, err)
		}
		if _, err := jobs.NewRunner(sqlitetest.Open(t).Write(), jobs.WithTable(name)); !errors.Is(err, jobs.ErrInvalidOption) {
			t.Errorf("NewRunner(WithTable(%q)) err = %v", name, err)
		}
	}
}

func TestInstallRefusesOtherColumns(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ddl  string
	}{
		{"older columns", "CREATE TABLE jobs (id TEXT NOT NULL PRIMARY KEY, kind TEXT NOT NULL)"},
		{"not strict", strings.Replace(mustSchema(t, "jobs"), ") STRICT;", ");", 1)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := sqlitetest.Open(t).Write()
			// The non-strict case needs the same columns but no STRICT.
			if _, err := db.ExecContext(t.Context(), tc.ddl); err != nil {
				t.Fatal(err)
			}
			if err := jobs.Install(t.Context(), db); !errors.Is(err, jobs.ErrSchemaMismatch) {
				t.Errorf("Install err = %v, want ErrSchemaMismatch", err)
			}
			if err := jobs.Verify(t.Context(), db); !errors.Is(err, jobs.ErrSchemaMismatch) {
				t.Errorf("Verify err = %v, want ErrSchemaMismatch", err)
			}
		})
	}
}

func mustSchema(t *testing.T, name string) string {
	t.Helper()
	s, err := jobs.SchemaFor(name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestVerify(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t).Write()
	if err := jobs.Verify(t.Context(), db); !errors.Is(err, jobs.ErrTableMissing) {
		t.Errorf("Verify on empty db = %v, want ErrTableMissing", err)
	}
	// An app that copies Schema into its own migration can verify it.
	if _, err := db.ExecContext(t.Context(), jobs.Schema); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Verify(t.Context(), db); err != nil {
		t.Errorf("Verify after Schema: %v", err)
	}
	if err := jobs.Verify(t.Context(), nil); !errors.Is(err, jobs.ErrInvalidOption) {
		t.Errorf("Verify(nil) = %v", err)
	}
}

func TestStateCheckConstraint(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, err := h.db.ExecContext(t.Context(), `INSERT INTO jobs (id, kind, payload, state, max_attempts, run_at, created_at, updated_at)
VALUES ('x', 'k', x'', 'bogus', 1, 0, 0, 0)`)
	if err == nil {
		t.Error("insert with an unknown state succeeded")
	}
}

func TestCustomTable(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t).Write()
	const name = "app_jobs"
	if err := jobs.Table(name).Install(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if err := jobs.Verify(t.Context(), db); !errors.Is(err, jobs.ErrTableMissing) {
		t.Errorf("default table should not exist: %v", err)
	}
	clock := newFakeClock()
	r, err := jobs.NewRunner(db, jobs.WithClock(clock), jobs.WithTable(name))
	if err != nil {
		t.Fatal(err)
	}
	id, created, err := r.Enqueue(t.Context(), nil, "k", []byte("p"), jobs.EnqueueOptions{DedupKey: "d"})
	if err != nil || !created {
		t.Fatalf("Enqueue = %q, %v, %v", id, created, err)
	}
	if again, created, err := r.Enqueue(t.Context(), nil, "k", nil, jobs.EnqueueOptions{DedupKey: "d"}); err != nil || created || again != id {
		t.Errorf("dedup Enqueue = %q, %v, %v", again, created, err)
	}
	if _, err := r.Get(t.Context(), id); err != nil {
		t.Errorf("Get: %v", err)
	}
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM app_jobs").Scan(&n); err != nil || n != 1 {
		t.Errorf("rows in app_jobs = %d, %v", n, err)
	}
}

func TestTimesAreMilliseconds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	id := h.enqueue("k", "", jobs.EnqueueOptions{})
	var runAt, created int64
	if err := h.db.QueryRowContext(t.Context(), "SELECT run_at, created_at FROM jobs WHERE id = ?", id).Scan(&runAt, &created); err != nil {
		t.Fatal(err)
	}
	if want := start.UnixMilli(); runAt != want || created != want {
		t.Errorf("run_at, created_at = %d, %d; want %d", runAt, created, want)
	}
	if got := h.get(id).CreatedAt; !got.Equal(start) {
		t.Errorf("CreatedAt = %v, want %v", got, start)
	}
}

func TestWithIDFunc(t *testing.T) {
	t.Parallel()
	n := 0
	h := newHarness(t, jobs.WithIDFunc(func() string { n++; return "custom-" + string(rune('0'+n)) }))
	if id := h.enqueue("k", "", jobs.EnqueueOptions{}); id != "custom-1" {
		t.Errorf("id = %q", id)
	}
}

package webhook

import (
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

type plainSealer struct{}

func (plainSealer) Seal(_, p []byte) ([]byte, error) { return p, nil }
func (plainSealer) Open(_, s []byte) ([]byte, error) { return s, nil }

// The queries that run often must not read more as history or the backlog of
// other endpoints grows: each has its index.
func TestQueryPlans(t *testing.T) {
	t.Parallel()
	var listed string
	db := sqlitetest.Open(t, sqlitetest.ReadObserver(func(q string) { listed = q }))
	if err := Install(t.Context(), db.Write()); err != nil {
		t.Fatal(err)
	}
	h, err := New(db, plainSealer{}, netpolicy.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	list := func(f DeliveryFilter) string {
		err := db.ReadTx(t.Context(), "list", func(tx *sqlitedb.Tx) error {
			_, err := h.Deliveries(t.Context(), tx, f)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return listed
	}
	tests := []struct{ name, query, index string }{
		{"next endpoint", nextEndpointSQL, "webhook_deliveries_pending (endpoint_id=? AND next_at<?)"},
		{"next delivery", nextDeliverySQL + dueSQL, "webhook_deliveries_pending (endpoint_id=? AND next_at<?)"},
		{"next delivery ahead", nextDeliverySQL + aheadSQL, "webhook_deliveries_pending (endpoint_id=? AND next_at>?)"},
		{"until due", untilDueSQL, "webhook_deliveries_pending (endpoint_id=?)"},
		{"fail expired", failExpiredSQL, "webhook_deliveries_state (state=?)"},
		{"free expired", freeExpiredSQL, "webhook_deliveries_state (state=?)"},
		{"next lease", untilDueSQL, "webhook_deliveries_state (state=?)"},
		{"finished", finishedSQL, "webhook_deliveries_finished"},
		{"purge deliveries", purgeDeliveriesSQL, "(id=?)"},
		{"purge events", purgeEventsSQL, "(event_id=?)"},
		{"purge preview", previewSQL, "webhook_deliveries_finished"},
		{"events of an endpoint", deleteEventsOfSQL, "webhook_deliveries_endpoint (endpoint_id=?)"},
		{"deliveries of an endpoint", list(DeliveryFilter{EndpointID: "x"}), "webhook_deliveries_endpoint (endpoint_id=?)"},
		{"failed deliveries", list(DeliveryFilter{State: StateFailed}), "webhook_deliveries_state (state=?)"},
	}
	for _, tt := range tests {
		q := h.sql(tt.query)
		var plan []string
		rows, err := db.Write().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+q, slices.Repeat([]any{0}, strings.Count(q, "?"))...)
		if err != nil {
			t.Fatal(tt.name, err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		text := strings.Join(plan, "\n")
		if !strings.Contains(text, tt.index) {
			t.Errorf("%s does not use %s:\n%s", tt.name, tt.index, text)
		}
		for _, line := range plan {
			if (strings.HasPrefix(line, "SCAN d") || strings.HasPrefix(line, "SCAN webhook_")) && !strings.Contains(line, "INDEX") {
				t.Errorf("%s reads a whole table: %s", tt.name, line)
			}
		}
	}
}

func TestSlots(t *testing.T) {
	t.Parallel()
	type start struct {
		id   string
		pace pace
	}
	many := func(n int, s start) []start { return slices.Repeat([]start{s}, n) }
	tests := []struct {
		name        string
		size        int
		starts      []start
		extra, slow bool
	}{
		{"empty", 8, nil, true, true},
		{"one slot", 1, nil, false, true},
		{"two slots", 2, nil, false, true},
		{"two slots, one slow", 2, many(1, start{"a", paceSlow}), false, false},
		{"three of one", 8, many(3, start{"a", pacePrompt}), true, true},
		{"four of one", 8, many(4, start{"a", pacePrompt}), false, true},
		{"three slow", 8, []start{{"a", paceSlow}, {"b", paceSlow}, {"c", paceSlow}, {"d", paceNew}}, true, true},
		{"four slow", 8, []start{{"a", paceSlow}, {"b", paceSlow}, {"c", paceSlow}, {"d", paceSlow}}, true, false},
	}
	for _, tt := range tests {
		s := slots{size: tt.size, byID: map[string]*use{}}
		for _, c := range tt.starts {
			s.start(&claim{endpointID: c.id, pace: c.pace})
		}
		if r := s.room(); r.extra != tt.extra || r.slow != tt.slow || len(r.busy) != len(s.byID) {
			t.Errorf("%s: room = %+v", tt.name, r)
		}
	}

	// One send timing out makes the endpoint's others count as slow too.
	s := slots{size: 4, byID: map[string]*use{}}
	for range 3 {
		s.start(&claim{endpointID: "a", pace: pacePrompt})
	}
	s.finish("a", paceSlow)
	if s.room().slow {
		t.Error("room for a slow endpoint")
	}
	s.finish("a", "") // cut off: says nothing
	s.finish("a", pacePrompt)
	if r := s.room(); !r.slow || !r.extra || len(r.busy) != 0 || s.active != 0 {
		t.Errorf("room = %+v", r)
	}
}

func TestPaceOf(t *testing.T) {
	t.Parallel()
	h := &Hooks{cfg: config{timeout: 10 * time.Second}}
	for _, tt := range []struct {
		o    outcome
		want pace
	}{
		{outcome{status: 200}, pacePrompt},
		{outcome{status: 500, err: "status 500", duration: time.Second}, pacePrompt},
		{outcome{err: "connection failed"}, pacePrompt},
		{outcome{err: timedOut}, paceSlow},
		{outcome{status: 200, duration: 2500 * time.Millisecond}, paceSlow},
	} {
		if got := h.paceOf(tt.o); got != tt.want {
			t.Errorf("paceOf(%+v) = %s", tt.o, got)
		}
	}
}

// The default schedule outlasts a night: 13 pauses, before jitter.
func TestDefaultScheduleLastsADay(t *testing.T) {
	t.Parallel()
	p := defaultBackoff()
	p.Jitter = 0
	var total time.Duration
	for n := 1; n < DefaultMaxAttempts; n++ {
		total += p.Delay(n, nil)
	}
	if total < 24*time.Hour || total > 30*time.Hour {
		t.Errorf("a delivery is retried for %v", total)
	}
}

// The sealing context is a stored format.
func TestSecretAAD(t *testing.T) {
	t.Parallel()
	if got := string(SecretAAD("whe_1")); got != "webhook:endpoint-secret:whe_1" {
		t.Errorf("SecretAAD = %q", got)
	}
}

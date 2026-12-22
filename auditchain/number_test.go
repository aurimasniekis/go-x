package auditchain_test

import (
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
)

func TestDetailsNumbers(t *testing.T) {
	t.Parallel()
	const big, huge = int64(1<<53 + 1), uint64(1<<64 - 1)
	details := map[string]any{"big": big, "nested": map[string]any{"list": []any{huge, 1.5}}}
	tests := []struct {
		name  string
		opts  []auditchain.Option
		exact bool
	}{
		{name: "default float64"},
		{name: "use number", opts: []auditchain.Option{auditchain.WithUseNumber()}, exact: true},
		{name: "use number sealed", opts: []auditchain.Option{auditchain.WithUseNumber(), auditchain.WithSealer(newKeyring(t))}, exact: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, _ := newStore(t, tt.opts...)
			if err := s.Write(t.Context(), audit.Event{Action: "a.b", Details: details}); err != nil {
				t.Fatal(err)
			}
			queried, err := s.Query(t.Context(), auditchain.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			listed, err := s.List(t.Context(), auditchain.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, rec := range []auditchain.Record{queried[0], listed.Records[0]} {
				if rec.Err != nil {
					t.Fatal(rec.Err)
				}
				got, err := json.Marshal(rec.Event.Details)
				if err != nil {
					t.Fatal(err)
				}
				want := `{"big":9007199254740993,"nested":{"list":[18446744073709551615,1.5]}}`
				if _, isNumber := rec.Event.Details["big"].(json.Number); isNumber != tt.exact {
					t.Errorf("big is %T", rec.Event.Details["big"])
				}
				if (string(got) == want) != tt.exact {
					t.Errorf("Details = %s, exact want %v", got, tt.exact)
				}
			}
		})
	}
}

// A stored document that is not JSON is reported on the record either way.
func TestDetailsDecodeError(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{"{", "{} {}", "[1]"} {
		t.Run(doc, func(t *testing.T) {
			t.Parallel()
			s, db := fill(t, 1, auditchain.WithUseNumber())
			exec(t, db, "UPDATE audit_events SET details = ?", doc)
			recs, err := s.Query(t.Context(), auditchain.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			if len(recs) != 1 || recs[0].Err == nil || recs[0].Event.Details != nil {
				t.Errorf("Query = %+v, want a record with Err and no details", recs)
			}
		})
	}
}

package auditbuffer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditbuffer"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/outbox"
)

// A payload read from the database is not trusted: it is delivered or refused
// for good, never retried and never a panic.
func FuzzPayload(f *testing.F) {
	f.Add([]byte(`{"id":"a","action":"a.b","details":{"n":12345678901234567890}}`))
	f.Add([]byte(`{"time":"nonsense"}`))
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, payload []byte) {
		to := auditbuffer.To(&audit.MemorySink{})
		err := to.Publish(context.Background(), outbox.Message{Payload: payload})
		if err != nil && !backoff.IsPermanent(err) {
			t.Errorf("Publish = %v, want nil or a permanent error", err)
		}
	})
}

// What the destination gets has the JSON form of what was written.
func FuzzRoundTrip(f *testing.F) {
	f.Add("a.b", "reason", "value", int64(1<<62))
	f.Add("", string([]byte{0xff, 0}), string(rune(0x2028)), int64(-1))
	dst := &audit.MemorySink{}
	b := newBuffer(f, tempDB(f), auditbuffer.To(dst),
		auditbuffer.WithLevel(delivered), auditbuffer.WithDeliveryWait(time.Minute))
	run(f, b)
	n := 0
	f.Fuzz(func(t *testing.T, action, reason, value string, number int64) {
		n++
		e := audit.Event{
			ID: fmt.Sprintf("f%d", n), Time: start, Action: action, Reason: reason,
			Details: map[string]any{"value": value, "number": number},
		}
		if err := b.Write(context.Background(), e); err != nil {
			t.Fatalf("Write: %v", err)
		}
		got := dst.Events()
		last := got[len(got)-1]
		// Through JSON, which replaces invalid UTF-8.
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var want audit.Event
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
		if last.ID != e.ID || last.Action != want.Action || last.Reason != want.Reason ||
			last.Details["value"] != want.Details["value"] {
			t.Errorf("got %+v, want %s", last, data)
		}
		num, ok := last.Details["number"].(json.Number)
		if !ok || num.String() != strconv.FormatInt(number, 10) {
			t.Errorf("number = %v, want %d", last.Details["number"], number)
		}
	})
}

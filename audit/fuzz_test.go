package audit_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/netip"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/audit"
)

// FuzzPrepare checks that Prepare either rejects an event with
// ErrInvalidEvent or returns one that survives a JSON round trip unchanged,
// with the time in UTC and an outcome that is valid.
func FuzzPrepare(f *testing.F) {
	f.Add("user.login", "", "reason", "user", "u1", "alice", "project", "p1", "req", "203.0.113.5", "detail", int64(0))
	f.Add("", "success", "", "", "", "", "", "", "", "", "", int64(1))
	f.Add("a b", "denied", "x", "k", "i", "n", "k", "i", "r", "::1", "v", int64(-1))
	f.Add("a.b", "", "", "", "", "", "", "", "", "", "", int64(-1))
	f.Add("token.revoke", "error", "", "", "", "", "", "", "", "bad", "", int64(1e18))
	f.Fuzz(func(t *testing.T, action, outcome, reason, actorKind, actorID, actorName, targetKind, targetID, reqID, ip, detail string, unix int64) {
		for _, s := range []string{reason, actorKind, actorID, actorName, targetKind, targetID, reqID, detail} {
			if !utf8.ValidString(s) {
				t.Skip("json.Marshal replaces invalid UTF-8")
			}
		}
		ev := audit.Event{
			Time:    time.Unix(0, unix),
			Action:  action,
			Outcome: audit.Outcome(outcome),
			Reason:  reason,
			Actor:   audit.Actor{Kind: actorKind, ID: actorID, Name: actorName},
			Target:  audit.Target{Kind: targetKind, ID: targetID},
			Meta:    audit.Meta{RequestID: reqID},
			Details: map[string]any{"d": detail},
		}
		if a, err := netip.ParseAddr(ip); err == nil {
			ev.Meta.IP = a
		}
		got, err := audit.New(nil).Prepare(t.Context(), ev)
		if err != nil {
			if !errors.Is(err, audit.ErrInvalidEvent) {
				t.Fatalf("error %v does not wrap ErrInvalidEvent", err)
			}
			return
		}
		if got.Time.Location() != time.UTC || !got.Outcome.Valid() || got.ID == "" || got.Actor.IsZero() {
			t.Fatalf("Prepare returned an incomplete event: %+v", got)
		}
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		var back audit.Event
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatalf("decode %s: %v", b, err)
		}
		if b2, _ := json.Marshal(back); !bytes.Equal(b2, b) {
			t.Fatalf("round trip changed the event:\n%s\n%s", b, b2)
		}
	})
}

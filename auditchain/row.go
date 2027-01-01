package auditchain

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// hashDomain labels the hash input; changing the layout or the meaning of a field
// (v2 hashes the time in milliseconds, v1 in microseconds) means a new label.
const hashDomain = "go-x/auditchain/v2"

// genesis returns the previous hash of the first event: 32 zero bytes.
func genesis() []byte { return make([]byte, sha256.Size) }

// row is one stored event exactly as it is hashed.
type row struct {
	seq, at                                 int64
	id, action, outcome, reason             string
	actorKind, actorID, actorName           string
	actorVia, actorRun, actorChannel        string
	targetKind, targetID, targetName        string
	requestID, correlationID, ip, userAgent string
	via                                     string
	details                                 string
	sealed, prevHash, hash                  []byte
}

// columns is the SELECT list matching [row.dest].
const columns = "seq, id, at, action, outcome, reason, actor_kind, actor_id, actor_name, actor_via, actor_run, actor_channel, " +
	"target_kind, target_id, target_name, request_id, correlation_id, ip, user_agent, via, details, sealed, prev_hash, hash"

func (r *row) dest() []any {
	return []any{
		&r.seq, &r.id, &r.at, &r.action, &r.outcome, &r.reason, &r.actorKind, &r.actorID, &r.actorName,
		&r.actorVia, &r.actorRun, &r.actorChannel, &r.targetKind, &r.targetID, &r.targetName, &r.requestID,
		&r.correlationID, &r.ip, &r.userAgent, &r.via, &r.details, &r.sealed, &r.prevHash, &r.hash,
	}
}

func (r *row) args() []any {
	sealed := r.sealed
	if sealed == nil {
		sealed = []byte{}
	}
	return []any{
		r.seq, r.id, r.at, r.action, r.outcome, r.reason, r.actorKind, r.actorID, r.actorName,
		r.actorVia, r.actorRun, r.actorChannel, r.targetKind, r.targetID, r.targetName, r.requestID,
		r.correlationID, r.ip, r.userAgent, r.via, r.details, sealed, r.prevHash, r.hash,
	}
}

// compute returns the hash of r chained to prev. Every field is preceded
// by its length, so no two different rows hash the same input.
func (r *row) compute(prev []byte) []byte {
	h := sha256.New()
	field := func(b []byte) {
		var l [8]byte
		binary.BigEndian.PutUint64(l[:], uint64(len(b)))
		h.Write(l[:])
		h.Write(b)
	}
	num := func(n int64) {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		field(b[:])
	}
	h.Write(prev)
	field([]byte(hashDomain))
	num(r.seq)
	num(r.at)
	for _, s := range r.text() {
		field([]byte(s))
	}
	field([]byte(r.details))
	field(r.sealed)
	return h.Sum(nil)
}

// text returns the event's text columns other than the details, in the order
// they are hashed.
func (r *row) text() []string {
	return []string{
		r.id, r.action, r.outcome, r.reason, r.actorKind, r.actorID, r.actorName,
		r.actorVia, r.actorRun, r.actorChannel, r.targetKind, r.targetID, r.targetName, r.requestID,
		r.correlationID, r.ip, r.userAgent, r.via,
	}
}

// newRow converts e, whose ID and Time are already set, to a row without
// details or chain fields.
func newRow(e audit.Event) row {
	r := row{
		at: sqlitedb.Millis(e.Time), id: e.ID, action: e.Action, outcome: string(e.Outcome), reason: e.Reason,
		actorKind: e.Actor.Kind, actorID: e.Actor.ID, actorName: e.Actor.Name, actorVia: e.Actor.Via,
		actorRun: e.Actor.Run, actorChannel: e.Actor.Channel,
		targetKind: e.Target.Kind, targetID: e.Target.ID, targetName: e.Target.Name,
		requestID: e.Meta.RequestID, correlationID: e.Meta.CorrelationID, userAgent: e.Meta.UserAgent, via: e.Meta.Via,
	}
	if e.Meta.IP.IsValid() {
		r.ip = e.Meta.IP.String()
	}
	return r
}

// event converts r back to an event; details are decoded separately.
func (r *row) event() (audit.Event, error) {
	e := audit.Event{
		ID: r.id, Time: sqlitedb.FromMillis(r.at), Action: r.action, Outcome: audit.Outcome(r.outcome), Reason: r.reason,
		Actor:  audit.Actor{Kind: r.actorKind, ID: r.actorID, Name: r.actorName, Via: r.actorVia, Run: r.actorRun, Channel: r.actorChannel},
		Target: audit.Target{Kind: r.targetKind, ID: r.targetID, Name: r.targetName},
		Meta:   audit.Meta{RequestID: r.requestID, CorrelationID: r.correlationID, UserAgent: r.userAgent, Via: r.via},
	}
	if r.ip != "" {
		ip, err := netip.ParseAddr(r.ip)
		if err != nil {
			return e, fmt.Errorf("auditchain: event %d: bad address %q: %w", r.seq, r.ip, err)
		}
		e.Meta.IP = ip
	}
	return e, nil
}

// unmarshal is json.Unmarshal with the option of [json.Decoder.UseNumber].
func unmarshal(doc []byte, v any, useNumber bool) error {
	if !useNumber || !json.Valid(doc) {
		return json.Unmarshal(doc, v) //nolint:wrapcheck // wrapped by the caller
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	return dec.Decode(v) //nolint:wrapcheck // wrapped by the caller
}

// decodeDetails fills e.Details from a JSON document. Numbers are float64, or
// json.Number with useNumber.
func decodeDetails(e *audit.Event, doc []byte, useNumber bool) error {
	var m map[string]any
	if err := unmarshal(doc, &m, useNumber); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if len(m) > 0 {
		e.Details = m
	}
	return nil
}

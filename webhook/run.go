package webhook

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

const (
	// leaseGrace is added to a delivery's send timeout to get its claim's lease.
	leaseGrace = 30 * time.Second
	// recordTimeout bounds the writes made after Run's context ended.
	recordTimeout = 10 * time.Second
	// idle is the longest Run sleeps, to notice work that did not wake it.
	idle = time.Minute
	// purgeEvery is how often Run applies the retention.
	purgeEvery = time.Hour
	// drainLimit is how much of a response is read to reuse the connection.
	drainLimit = 64 << 10
	// slowShare is the part of the send timeout that makes a send slow.
	slowShare = 4
	// clockSlack is how much further ahead than possible a stored time must
	// be to count as written by a wrong clock; it allows for processes whose
	// clocks differ a little.
	clockSlack = time.Minute
)

// pace is what the last finished send of an endpoint says about how long the
// next will hold a slot. It is stored, so it survives a restart and is shared
// by all Runs.
type pace string

const (
	paceNew    pace = "new"    // nothing finished yet
	pacePrompt pace = "prompt" // it ended quickly, whatever the answer
	paceSlow   pace = "slow"   // it timed out or took a good part of the timeout
)

// known reads a stored pace. The column has no CHECK, so that a later value
// needs no table rebuild; an unknown one counts as slow, here and in
// mayServeSQL.
func (p pace) known() pace {
	if p == paceNew || p == pacePrompt {
		return p
	}
	return paceSlow
}

// claim is a leased delivery and what is needed to send it.
type claim struct {
	id, eventID, eventType, endpointID, token string
	attempt                                   int
	createdAt                                 int64
	timeout                                   time.Duration // the endpoint's, or the module's
	url                                       string
	pace                                      pace
	body, secret, previous                    []byte
}

// outcome is the result of one send.
type outcome struct {
	status     int
	err        string // empty on success
	retryAfter time.Duration
	started    time.Time
	duration   time.Duration
}

// slots shares the concurrent sends of one Run between endpoints. It is used
// by Run's goroutine only.
type slots struct {
	size   int
	active int
	byID   map[string]*use // endpoints with a send in progress
}

type use struct {
	sends int
	pace  pace
}

func (s *slots) start(c *claim) {
	s.active++
	u := s.byID[c.endpointID]
	if u == nil {
		u = &use{}
		s.byID[c.endpointID] = u
	}
	u.sends++
	u.pace = c.pace
}

// finish ends a send. p is what it showed, empty for nothing.
func (s *slots) finish(endpoint string, p pace) {
	s.active--
	u := s.byID[endpoint]
	u.sends--
	if p != "" {
		u.pace = p
	}
	if u.sends == 0 {
		delete(s.byID, endpoint)
	}
}

// room says which endpoints may take the next slot.
type room struct {
	busy  []string // endpoints with a send in progress
	extra bool     // whether a prompt one of them may start another
	slow  bool     // whether a slow endpoint may start one
}

// room applies the limits of [Hooks.Run]: slow endpoints together get half of
// the slots, and second and further sends to one endpoint fewer than half, so
// that endpoints that die at the same moment do not take everything.
func (s *slots) room() room {
	r := room{busy: make([]string, 0, len(s.byID)), extra: s.active-len(s.byID) < (s.size-1)/2}
	slow := 0
	for id, u := range s.byID {
		r.busy = append(r.busy, id)
		if u.pace == paceSlow {
			slow += u.sends
		}
	}
	r.slow = slow < max(s.size/2, 1)
	return r
}

// Run sends due deliveries until ctx ends, then waits for the sends in
// progress and returns an error wrapping ctx's. It is woken by the commits of
// [Hooks.Enqueue] and [Hooks.Retry], sleeps until the next delivery is due
// (at most a minute), and every hour purges what is older than the retention.
// Database errors are logged and retried.
//
// Delivery is at least once and unordered: a receiver can get an event again,
// for example after its answer was lost, and drops repeats by the body's
// "id". A 2xx answer succeeds, 410 fails for good, and everything else, 3xx
// included, is retried with backoff until the attempts run out. A Retry-After
// header is honored up to the maximum pause. A send cut off by ctx leaves
// the delivery pending and does not use up an attempt. A delivery whose
// sender died is taken over when its lease expires.
//
// Endpoints take turns: a free slot goes to the endpoint with something due
// that was served longest ago, and there to its longest-due delivery. An
// endpoint whose last send timed out, or took a quarter of the send timeout or
// more, is slow until a send ends sooner; this goes by [WithTimeout] also for
// an endpoint with a timeout of its own. It gets one send at a time, and all
// slow endpoints together at most half of the slots, so any number of dead
// receivers leaves the other half free. Other endpoints can have several sends
// at once, a new one after its first has finished; these additional sends
// together take less than half of the slots.
//
// That a receiver is slow is known only when a send to it ends. Until then it
// takes a slot like any other, for up to its send timeout, and a healthy
// endpoint can wait behind every such endpoint served before it: roughly their
// number divided by the concurrency, times the send timeout. An endpoint that
// answers quickly now and then counts as normal again each time, so with such
// receivers the delay comes back.
//
// An endpoint can have its own send timeout and number of attempts
// ([Endpoint.Timeout], [Endpoint.MaxAttempts]). The timeout is read when a
// delivery is claimed and the number when a failed send is recorded, so a
// change reaches deliveries that are already waiting from their next attempt.
// A delivery that has already been sent that often or more, after the number
// was lowered, gets that one next attempt and then fails.
//
// A delivery due later than the backoff allows, written while the clock was
// ahead, counts as due.
//
// Several Runs on one database are safe.
func (h *Hooks) Run(ctx context.Context) error {
	type finished struct {
		endpoint string
		pace     pace
	}
	var (
		use       = slots{size: h.cfg.concurrency, byID: map[string]*use{}}
		done      = make(chan finished, h.cfg.concurrency)
		nextSweep time.Time
		failures  int
	)
	for ctx.Err() == nil {
		if now := h.cfg.clk.Now(); !now.Before(nextSweep) {
			nextSweep = now.Add(purgeEvery)
			if err := h.sweep(ctx, now); err != nil && ctx.Err() == nil {
				h.cfg.log.Error("webhook: purge failed", slog.Any("error", err))
			}
		}
		wait := idle
		for use.active < use.size && ctx.Err() == nil {
			r := use.room()
			c, ok, err := h.claim(ctx, r)
			if err == nil && !ok {
				wait, err = h.untilDue(ctx, r)
			}
			if err != nil {
				if ctx.Err() == nil {
					failures++
					h.cfg.log.Error("webhook: cannot read deliveries", slog.Any("error", err))
					wait = backoff.Policy{Max: idle}.Delay(failures, nil)
				}
				break
			}
			failures = 0
			if !ok {
				break
			}
			use.start(&c)
			go func() {
				f := finished{endpoint: c.endpointID}
				defer func() { done <- f }()
				f.pace = h.deliver(ctx, &c)
			}()
		}
		select {
		case <-ctx.Done():
		case <-h.wake:
		case f := <-done:
			use.finish(f.endpoint, f.pace)
		case <-h.cfg.clk.After(wait):
		}
	}
	for use.active > 0 {
		f := <-done
		use.finish(f.endpoint, f.pace)
	}
	return fmt.Errorf("webhook: run stopped: %w", ctx.Err())
}

// sweep applies the retention and forgets rotated-out secrets whose overlap is
// over.
func (h *Hooks) sweep(ctx context.Context, now time.Time) error {
	err := h.db.Tx(ctx, "webhook.expire-secrets", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, h.sql(`UPDATE {e} SET previous_secret = NULL, previous_expires_at = 0
WHERE previous_expires_at > 0 AND previous_expires_at <= ?`), sqlitedb.Millis(now))
		return err
	})
	if err != nil {
		err = fmt.Errorf("webhook: expire secrets: %w", err)
	}
	_, purgeErr := h.Purge(ctx, now.Add(-h.cfg.retention))
	return errors.Join(err, purgeErr)
}

const (
	// expiredSQL selects the sends whose lease is over, or is so far ahead
	// that the clock was wrong when it was written.
	expiredSQL = "state = 'sending' AND (lease_expires_at <= ? OR lease_expires_at > ?)"
	// failExpiredSQL ends the deliveries whose last attempt's sender died and
	// freeExpiredSQL returns the others, due since their lease ended.
	failExpiredSQL = `UPDATE {d} SET state = 'failed', finished_at = ?, lease_expires_at = 0, lease_token = '',
last_status = 0, last_error = 'lease expired' WHERE ` + expiredSQL + " AND attempts >= coalesce(nullif((SELECT max_attempts FROM {e} AS e WHERE e.id = {d}.endpoint_id), 0), ?)"
	freeExpiredSQL = `UPDATE {d} SET state = 'pending', next_at = min(lease_expires_at, ?), lease_expires_at = 0, lease_token = ''
WHERE ` + expiredSQL

	// mayServeSQL is the condition of the endpoints that room lets have a slot.
	mayServeSQL = `e.disabled_at = 0 AND CASE WHEN e.id IN (SELECT value FROM json_each(?))
THEN e.pace = 'prompt' AND ? ELSE e.pace IN ('new','prompt') OR ? END`
	// pendingSQL is served by the partial index on (endpoint_id, next_at), so
	// neither finished rows nor those of other endpoints are read.
	pendingSQL = "SELECT 1 FROM {d} AS d WHERE d.endpoint_id = e.id AND d.state = 'pending' AND d.next_at "
	// nextEndpointSQL picks the endpoint served longest ago that has something
	// due. Of those never served the newest goes first: it is the one that
	// somebody is trying out.
	nextEndpointSQL = `SELECT e.id, e.url, e.pace, e.timeout_ms, e.secret, CASE WHEN e.previous_expires_at > ? THEN e.previous_secret END FROM {e} AS e
WHERE ` + mayServeSQL + " AND (EXISTS (" + pendingSQL + "<= ?) OR EXISTS (" + pendingSQL + `> ?))
ORDER BY e.claim_seq, e.id DESC LIMIT 1`
	// nextDeliverySQL is completed by dueSQL or aheadSQL.
	nextDeliverySQL = `SELECT d.id, d.event_id, d.attempts + 1, d.created_at, v.type, v.body FROM {d} AS d CROSS JOIN {v} AS v ON v.id = d.event_id
WHERE d.endpoint_id = ? AND d.state = 'pending' AND d.next_at `
	dueSQL   = "<= ? ORDER BY d.next_at LIMIT 1"
	aheadSQL = "> ? ORDER BY d.next_at LIMIT 1"

	untilDueSQL = `SELECT (SELECT min((SELECT min(d.next_at) FROM {d} AS d WHERE d.endpoint_id = e.id AND d.state = 'pending'))
FROM {e} AS e WHERE ` + mayServeSQL + "), (SELECT min(lease_expires_at) FROM {d} WHERE state = 'sending')"
)

// maxLease is the longest a claimed delivery is reserved for its sender.
func (h *Hooks) maxLease() time.Duration { return max(h.cfg.timeout, MaxEndpointTimeout) + leaseGrace }

// claim leases the next delivery that r has room for and commits. It first
// frees or fails the deliveries whose sender died.
func (h *Hooks) claim(ctx context.Context, r room) (claim, bool, error) {
	// Not canceled half way: a committed claim must reach its sender.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	busy := jsonList(r.busy)
	var c claim
	var found bool
	err := h.db.Tx(ctx, "webhook.claim", func(tx *sqlitedb.Tx) error {
		c, found = claim{token: rand.Text()}, false
		now := h.cfg.clk.Now()
		ms := sqlitedb.Millis(now)
		ahead := now.Add(h.maxPause() + clockSlack)
		aheadMS, leaseAheadMS := sqlitedb.Millis(ahead), sqlitedb.Millis(ahead.Add(h.maxLease()))
		if _, err := tx.ExecContext(ctx, h.sql(failExpiredSQL), ms, ms, leaseAheadMS, h.cfg.maxAttempts); err != nil {
			return fmt.Errorf("fail expired: %w", err)
		}
		if _, err := tx.ExecContext(ctx, h.sql(freeExpiredSQL), ms, ms, leaseAheadMS); err != nil {
			return fmt.Errorf("free expired: %w", err)
		}
		var timeout int64
		err := tx.QueryRowContext(ctx, h.sql(nextEndpointSQL), ms, busy, r.extra, r.slow, ms, aheadMS).
			Scan(&c.endpointID, &c.url, &c.pace, &timeout, &c.secret, &c.previous)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("select endpoint: %w", err)
		}
		c.pace = c.pace.known()
		c.timeout = h.cfg.timeout
		if timeout > 0 {
			// maxLease counts on the limit, whatever was written to the column.
			c.timeout = min(time.Duration(timeout)*time.Millisecond, MaxEndpointTimeout)
		}
		next := func(cond string, at int64) error {
			return tx.QueryRowContext(ctx, h.sql(nextDeliverySQL+cond), c.endpointID, at).
				Scan(&c.id, &c.eventID, &c.attempt, &c.createdAt, &c.eventType, &c.body)
		}
		if err = next(dueSQL, ms); errors.Is(err, sql.ErrNoRows) {
			err = next(aheadSQL, aheadMS)
		}
		if err != nil {
			return fmt.Errorf("select delivery: %w", err)
		}
		_, err = tx.ExecContext(ctx, h.sql("UPDATE {d} SET state = 'sending', attempts = ?, lease_expires_at = ?, lease_token = ? WHERE id = ?"),
			c.attempt, sqlitedb.Millis(now.Add(c.timeout+leaseGrace)), c.token, c.id)
		if err != nil {
			return fmt.Errorf("lease: %w", err)
		}
		_, err = tx.ExecContext(ctx, h.sql("UPDATE {e} SET claim_seq = (SELECT max(claim_seq) FROM {e}) + 1 WHERE id = ?"), c.endpointID)
		if err != nil {
			return fmt.Errorf("take turn: %w", err)
		}
		found = true
		return nil
	})
	if err != nil {
		return claim{}, false, fmt.Errorf("webhook: claim: %w", err)
	}
	return c, found, nil
}

// untilDue returns how long until something can be claimed with the given
// room, at most idle.
func (h *Hooks) untilDue(ctx context.Context, r room) (time.Duration, error) {
	var next, lease sql.NullInt64
	err := h.db.Read().QueryRowContext(ctx, h.sql(untilDueSQL), jsonList(r.busy), r.extra, r.slow).Scan(&next, &lease)
	if err != nil {
		return idle, fmt.Errorf("webhook: next delivery: %w", err)
	}
	wait := idle
	for _, at := range []sql.NullInt64{next, lease} {
		if at.Valid {
			wait = min(wait, max(sqlitedb.FromMillis(at.Int64).Sub(h.cfg.clk.Now()), time.Millisecond))
		}
	}
	return wait, nil
}

// deliver sends a claimed delivery and records what happened. It returns the
// pace that the send showed, empty when it was cut off.
func (h *Hooks) deliver(ctx context.Context, c *claim) pace {
	log := h.cfg.log.With(slog.String("delivery_id", c.id), slog.String("endpoint_id", c.endpointID), slog.Int("attempt", c.attempt))
	o := h.send(ctx, c, log)
	// Without an answer, a send that ctx cut off does not count.
	released := o.status == 0 && o.err != "" && ctx.Err() != nil
	if o.err != "" && !released {
		log.Warn("webhook: send failed", slog.Int("status", o.status), slog.String("error", o.err))
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	var p pace
	var err error
	if released {
		err = h.release(wctx, c)
	} else {
		if o.err == policyFailed {
			p = c.pace // nothing was sent: it says nothing about the receiver
		} else {
			p = h.paceOf(o)
		}
		err = h.record(wctx, c, o, p)
	}
	if err != nil {
		// The lease expires and the delivery is sent again.
		log.Error("webhook: cannot record the outcome", slog.Any("error", err))
	}
	return p
}

// timedOut is the error class of a send that ran into the send timeout.
const timedOut = "timeout"

// paceOf goes by how long the send held its slot, not by its result: a
// receiver that refuses quickly holds up nobody.
func (h *Hooks) paceOf(o outcome) pace {
	if o.err == timedOut || o.duration >= h.cfg.timeout/slowShare {
		return paceSlow
	}
	return pacePrompt
}

// send posts the body once.
func (h *Hooks) send(ctx context.Context, c *claim, log *slog.Logger) (o outcome) {
	o.started = h.cfg.clk.Now()
	defer func() { o.duration = h.cfg.clk.Now().Sub(o.started) }()
	// The send timeout covers the lookup of the policy and the request.
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	policy, err := h.sendPolicy(ctx)
	if err != nil {
		log.Error("webhook: cannot get the network policy", slog.Any("error", err))
		o.err = policyFailed
		return o
	}
	// The send starts now: the lookup counts neither as the receiver's time
	// nor against the age of the signature.
	o.started = h.cfg.clk.Now()
	if err := checkURL(policy, c.url); err != nil {
		o.err = "url not allowed"
		return o
	}
	secret, err := h.sealer.Open(SecretAAD(c.endpointID), c.secret)
	if err != nil {
		o.err = "secret cannot be opened"
		return o
	}
	// The new secret signs first and the old one last: some receivers read
	// only the last v1, and those have not switched yet.
	secrets := [][]byte{secret}
	if c.previous != nil {
		previous, err := h.sealer.Open(SecretAAD(c.endpointID), c.previous)
		if err != nil {
			log.Warn("webhook: previous secret cannot be opened, signing with the current one only")
		} else {
			secrets = append(secrets, previous)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(c.body))
	if err != nil {
		o.err = "invalid request"
		return o
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "go-x-webhook")
	req.Header.Set(h.cfg.prefix+"Event-Id", c.eventID)
	req.Header.Set(h.cfg.prefix+"Event-Type", c.eventType)
	req.Header.Set(h.cfg.prefix+"Delivery-Id", c.id)
	req.Header.Set(h.cfg.prefix+"Attempt", strconv.Itoa(c.attempt))
	req.Header.Set(h.cfg.signatureHeader, Sign(o.started, c.body, secrets...))
	client, done := h.clientFor(policy, max(h.cfg.timeout, MaxEndpointTimeout))
	defer done() // runs after the body is closed
	resp, err := client.Do(req)
	if err != nil {
		o.err = errorClass(err)
		return o
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainLimit)) // only to reuse the connection
	o.status = resp.StatusCode
	if o.status < 200 || o.status > 299 {
		o.err = "status " + strconv.Itoa(o.status)
		o.retryAfter = retryAfter(resp.Header.Get("Retry-After"), h.cfg.clk.Now())
	}
	return o
}

// errorClass names a transport error without quoting it: the text can hold
// the URL with its query, or bytes of the response.
func errorClass(err error) string {
	var (
		dnsErr  *net.DNSError
		certErr *tls.CertificateVerificationError
		netErr  net.Error
		opErr   *net.OpError
	)
	switch {
	case errors.Is(err, netpolicy.ErrBlockedAddress):
		return "address not allowed"
	case errors.As(err, &dnsErr):
		return "dns lookup failed"
	case errors.As(err, &certErr):
		return "tls certificate not trusted"
	case errors.As(err, &netErr) && netErr.Timeout():
		return timedOut
	case errors.As(err, &opErr):
		return "connection failed"
	default:
		return "request failed"
	}
}

// retryAfter reads a Retry-After header: seconds or an HTTP date. It returns
// 0 when there is none that asks for a pause.
func retryAfter(v string, now time.Time) time.Duration {
	if s, err := strconv.ParseInt(v, 10, 64); err == nil {
		if s <= 0 {
			return 0
		}
		return time.Duration(min(s, int64(365*24*time.Hour/time.Second))) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(at.Sub(now), 0)
	}
	return 0
}

// pause is how long to wait after the attempt that had outcome o.
func (h *Hooks) pause(attempt int, o outcome) time.Duration {
	return max(h.cfg.policy.Delay(attempt, nil), min(o.retryAfter, h.maxPause()))
}

// maxPause is the longest pause between two attempts.
func (h *Hooks) maxPause() time.Duration {
	if h.cfg.policy.Max > 0 {
		return h.cfg.policy.Max
	}
	return backoff.DefaultMax
}

// record stores the outcome, unless the claim was lost to another sender. The
// attempt hook runs in the same transaction; when that fails after the hook was
// called, the outcome is stored again without it.
func (h *Hooks) record(ctx context.Context, c *claim, o outcome, p pace) error {
	hooked, err := h.recordTx(ctx, c, o, p, h.cfg.attemptHook)
	if err != nil && hooked {
		h.cfg.log.Error("webhook: attempt hook failed, recording without it",
			slog.String("delivery_id", c.id), slog.String("endpoint_id", c.endpointID), slog.Any("error", err))
		// The hook may have used up ctx.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		defer cancel()
		_, err = h.recordTx(ctx, c, o, p, nil)
	}
	return err
}

// recordTx is one transaction of record. hooked says that hook was called.
func (h *Hooks) recordTx(ctx context.Context, c *claim, o outcome, p pace, hook AttemptHook) (hooked bool, err error) {
	err = h.db.Tx(ctx, "webhook.record", func(tx *sqlitedb.Tx) error {
		limit := h.cfg.maxAttempts
		var own int
		err := tx.QueryRowContext(ctx, h.sql("SELECT max_attempts FROM {e} WHERE id = ?"), c.endpointID).Scan(&own)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // deleted with its deliveries
		}
		if err != nil {
			return fmt.Errorf("endpoint: %w", err)
		}
		if own > 0 {
			limit = own
		}
		now := h.cfg.clk.Now()
		state, next, finished := StatePending, sqlitedb.Millis(now), int64(0)
		switch {
		case o.err == "":
			state, finished = StateSucceeded, next
		case o.status == http.StatusGone || c.attempt >= limit:
			state, finished = StateFailed, next
		default:
			next = sqlitedb.Millis(now.Add(h.pause(c.attempt, o)))
		}
		res, err := tx.ExecContext(ctx, h.sql(`UPDATE {d} SET state = ?, next_at = ?, finished_at = ?, last_status = ?, last_error = ?,
lease_expires_at = 0, lease_token = '' WHERE id = ? AND lease_token = ? AND state = 'sending'`),
			string(state), next, finished, o.status, o.err, c.id, c.token)
		if err != nil {
			return fmt.Errorf("update: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err //nolint:wrapcheck // wrapped below
		}
		a := Attempt{
			ID: h.newID(attemptPrefix), DeliveryID: c.id, StartedAt: timeOf(sqlitedb.Millis(o.started)),
			Duration: o.duration.Truncate(time.Millisecond), Status: o.status, Error: o.err,
		}
		_, err = tx.ExecContext(ctx, h.sql("INSERT INTO {a} (id, delivery_id, started_at, duration_ms, status, error) VALUES (?, ?, ?, ?, ?, ?)"),
			a.ID, a.DeliveryID, sqlitedb.Millis(o.started), o.duration.Milliseconds(), a.Status, a.Error)
		if err != nil {
			return fmt.Errorf("insert attempt: %w", err)
		}
		// A send to a URL that was replaced meanwhile says nothing about the new one.
		_, err = tx.ExecContext(ctx, h.sql("UPDATE {e} SET pace = ? WHERE id = ? AND url = ? AND pace <> ?"),
			string(p), c.endpointID, c.url, string(p))
		if err != nil {
			return fmt.Errorf("update endpoint: %w", err)
		}
		if hook == nil {
			return nil
		}
		hooked = true
		return callHook(ctx, hook, tx, Delivery{
			ID: c.id, EventID: c.eventID, EventType: c.eventType, EndpointID: c.endpointID, State: state,
			Attempts: c.attempt, NextAt: timeOf(next), LastStatus: o.status, LastError: o.err,
			CreatedAt: timeOf(c.createdAt), FinishedAt: timeOf(finished),
		}, a)
	})
	if err != nil {
		return hooked, fmt.Errorf("webhook: record: %w", err)
	}
	return hooked, nil
}

var errHookPanic = errors.New("attempt hook panicked")

// callHook turns a panic of the application's function into an error: the
// request has been sent and must be recorded.
func callHook(ctx context.Context, hook AttemptHook, q TxQuerier, d Delivery, a Attempt) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: %v", errHookPanic, v)
		}
	}()
	return hook(ctx, q, d, a)
}

// release returns a claimed delivery to pending without spending the attempt.
func (h *Hooks) release(ctx context.Context, c *claim) error {
	err := h.db.Tx(ctx, "webhook.release", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, h.sql(`UPDATE {d} SET state = 'pending', attempts = attempts - 1, next_at = ?, lease_expires_at = 0, lease_token = ''
WHERE id = ? AND lease_token = ? AND state = 'sending'`), h.now(), c.id, c.token)
		return err
	})
	if err != nil {
		return fmt.Errorf("webhook: release: %w", err)
	}
	return nil
}

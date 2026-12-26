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
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

const (
	// leaseGrace is added to the send timeout to get a claim's lease.
	leaseGrace = 30 * time.Second
	// recordTimeout bounds the writes made after Run's context ended.
	recordTimeout = 10 * time.Second
	// idle is the longest Run sleeps, to notice work that did not wake it.
	idle = time.Minute
	// purgeEvery is how often Run applies the retention.
	purgeEvery = time.Hour
	// drainLimit is how much of a response is read to reuse the connection.
	drainLimit = 64 << 10
)

// claim is a leased delivery and what is needed to send it.
type claim struct {
	id, eventID, eventType, endpointID, token string
	attempt                                   int
	url                                       string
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
// Several Runs on one database are safe.
func (h *Hooks) Run(ctx context.Context) error {
	perEndpoint := max(h.cfg.concurrency/2, 1)
	var (
		busy      = map[string]int{}
		active    int
		done      = make(chan string, h.cfg.concurrency)
		nextSweep time.Time
		failures  int
	)
	finished := func(endpoint string) {
		active--
		if busy[endpoint]--; busy[endpoint] == 0 {
			delete(busy, endpoint)
		}
	}
	for ctx.Err() == nil {
		if now := h.cfg.clk.Now(); !now.Before(nextSweep) {
			nextSweep = now.Add(purgeEvery)
			if _, err := h.Purge(ctx, now.Add(-h.cfg.retention)); err != nil && ctx.Err() == nil {
				h.cfg.log.Error("webhook: purge failed", slog.Any("error", err))
			}
		}
		wait := idle
		for active < h.cfg.concurrency && ctx.Err() == nil {
			var full []string
			for endpoint, n := range busy {
				if n >= perEndpoint {
					full = append(full, endpoint)
				}
			}
			c, ok, err := h.claim(ctx, full)
			if err == nil && !ok {
				wait, err = h.untilDue(ctx, full)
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
			active++
			busy[c.endpointID]++
			go func() {
				defer func() { done <- c.endpointID }()
				h.deliver(ctx, c)
			}()
		}
		select {
		case <-ctx.Done():
		case <-h.wake:
		case endpoint := <-done:
			finished(endpoint)
		case <-h.cfg.clk.After(wait):
		}
	}
	for active > 0 {
		finished(<-done)
	}
	return fmt.Errorf("webhook: run stopped: %w", ctx.Err())
}

// dueRows are the two kinds of row that may be claimed, each with the column
// that says when. Expired leases go first: they have waited longest.
var dueRows = [2]struct { //nolint:gochecknoglobals // read-only
	state State
	at    string
}{{StateSending, "d.lease_expires_at"}, {StatePending, "d.next_at"}}

// dueFrom is the FROM and WHERE of the deliveries in a state whose endpoint
// is enabled and not full. CROSS JOIN keeps deliveries as the outer loop, so
// that the (state, next_at) index gives the order.
func dueFrom(state State, full []string) (string, []any) {
	from := "FROM {d} AS d CROSS JOIN {e} AS e ON e.id = d.endpoint_id WHERE d.state = '" + string(state) + "' AND e.disabled_at = 0"
	args := make([]any, len(full))
	if len(full) > 0 {
		from += " AND d.endpoint_id NOT IN (?" + strings.Repeat(",?", len(full)-1) + ")"
		for i, id := range full {
			args[i] = id
		}
	}
	return from, args
}

// claim leases the longest-due delivery and commits. It first fails the
// deliveries whose last attempt's sender died.
func (h *Hooks) claim(ctx context.Context, full []string) (claim, bool, error) {
	// Not canceled half way: a committed claim must reach its sender.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	var c claim
	var found bool
	err := h.db.Tx(ctx, "webhook.claim", func(tx *sqlitedb.Tx) error {
		c, found = claim{token: rand.Text()}, false
		now := h.cfg.clk.Now()
		ms := sqlitedb.Millis(now)
		_, err := tx.ExecContext(ctx, h.sql(`UPDATE {d} SET state = 'failed', finished_at = ?, lease_expires_at = 0, lease_token = '',
last_status = 0, last_error = 'lease expired' WHERE state = 'sending' AND lease_expires_at <= ? AND attempts >= ?`), ms, ms, h.cfg.maxAttempts)
		if err != nil {
			return fmt.Errorf("fail expired: %w", err)
		}
		for _, due := range dueRows {
			from, args := dueFrom(due.state, full)
			args = append(append([]any{ms}, args...), ms)
			err = tx.QueryRowContext(ctx, h.sql(`SELECT d.id, d.event_id, d.endpoint_id, d.attempts + 1, e.url, e.secret,
CASE WHEN e.previous_expires_at > ? THEN e.previous_secret END `+from+" AND "+due.at+" <= ? ORDER BY "+due.at+", d.id LIMIT 1"), args...).
				Scan(&c.id, &c.eventID, &c.endpointID, &c.attempt, &c.url, &c.secret, &c.previous)
			if !errors.Is(err, sql.ErrNoRows) {
				break
			}
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("select: %w", err)
		}
		err = tx.QueryRowContext(ctx, h.sql("SELECT type, body FROM {v} WHERE id = ?"), c.eventID).Scan(&c.eventType, &c.body)
		if err != nil {
			return fmt.Errorf("event: %w", err)
		}
		_, err = tx.ExecContext(ctx, h.sql("UPDATE {d} SET state = 'sending', attempts = ?, lease_expires_at = ?, lease_token = ? WHERE id = ?"),
			c.attempt, sqlitedb.Millis(now.Add(h.cfg.timeout+leaseGrace)), c.token, c.id)
		if err != nil {
			return fmt.Errorf("lease: %w", err)
		}
		found = true
		return nil
	})
	if err != nil {
		return claim{}, false, fmt.Errorf("webhook: claim: %w", err)
	}
	return c, found, nil
}

// untilDue returns how long until something can be claimed, at most idle.
func (h *Hooks) untilDue(ctx context.Context, full []string) (time.Duration, error) {
	wait := idle
	for _, due := range dueRows {
		from, args := dueFrom(due.state, full)
		var next int64
		err := h.db.Read().QueryRowContext(ctx, h.sql("SELECT "+due.at+" "+from+" ORDER BY "+due.at+" LIMIT 1"), args...).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return idle, fmt.Errorf("webhook: next delivery: %w", err)
		}
		wait = min(wait, max(sqlitedb.FromMillis(next).Sub(h.cfg.clk.Now()), time.Millisecond))
	}
	return wait, nil
}

// deliver sends a claimed delivery and records what happened.
func (h *Hooks) deliver(ctx context.Context, c claim) {
	log := h.cfg.log.With(slog.String("delivery_id", c.id), slog.String("endpoint_id", c.endpointID), slog.Int("attempt", c.attempt))
	o := h.send(ctx, c)
	// Without an answer, a send that ctx cut off does not count.
	released := o.status == 0 && o.err != "" && ctx.Err() != nil
	if o.err != "" && !released {
		log.Warn("webhook: send failed", slog.Int("status", o.status), slog.String("error", o.err))
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	var err error
	if released {
		err = h.release(wctx, c)
	} else {
		err = h.record(wctx, c, o)
	}
	if err != nil {
		// The lease expires and the delivery is sent again.
		log.Error("webhook: cannot record the outcome", slog.Any("error", err))
	}
}

// send posts the body once.
func (h *Hooks) send(ctx context.Context, c claim) (o outcome) {
	o.started = h.cfg.clk.Now()
	defer func() { o.duration = h.cfg.clk.Now().Sub(o.started) }()
	if err := h.checkURL(c.url); err != nil {
		o.err = "url not allowed"
		return o
	}
	var secrets [][]byte
	for _, sealed := range [][]byte{c.secret, c.previous} {
		if sealed == nil {
			continue
		}
		secret, err := h.sealer.Open([]byte(secretAAD+c.endpointID), sealed)
		if err != nil {
			o.err = "secret cannot be opened"
			return o
		}
		secrets = append(secrets, secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(c.body))
	if err != nil {
		o.err = "invalid request"
		return o
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "go-x-webhook")
	req.Header.Set(h.cfg.prefix+"Id", c.eventID)
	req.Header.Set(h.cfg.prefix+"Event", c.eventType)
	req.Header.Set(h.cfg.prefix+"Delivery", c.id)
	req.Header.Set(h.cfg.prefix+"Attempt", strconv.Itoa(c.attempt))
	req.Header.Set(h.cfg.signatureHeader, Sign(o.started, c.body, secrets...))
	resp, err := h.client.Do(req)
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
		return "timeout"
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
	limit := h.cfg.policy.Max
	if limit <= 0 {
		limit = backoff.DefaultMax
	}
	return max(h.cfg.policy.Delay(attempt, nil), min(o.retryAfter, limit))
}

// record stores the outcome, unless the claim was lost to another sender.
func (h *Hooks) record(ctx context.Context, c claim, o outcome) error {
	err := h.db.Tx(ctx, "webhook.record", func(tx *sqlitedb.Tx) error {
		now := h.cfg.clk.Now()
		state, next, finished := StatePending, sqlitedb.Millis(now), int64(0)
		switch {
		case o.err == "":
			state, finished = StateSucceeded, next
		case o.status == http.StatusGone || c.attempt >= h.cfg.maxAttempts:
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
		_, err = tx.ExecContext(ctx, h.sql("INSERT INTO {a} (id, delivery_id, started_at, duration_ms, status, error) VALUES (?, ?, ?, ?, ?, ?)"),
			h.newID(attemptPrefix), c.id, sqlitedb.Millis(o.started), o.duration.Milliseconds(), o.status, o.err)
		if err != nil {
			return fmt.Errorf("insert attempt: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("webhook: record: %w", err)
	}
	return nil
}

// release returns a claimed delivery to pending without spending the attempt.
func (h *Hooks) release(ctx context.Context, c claim) error {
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

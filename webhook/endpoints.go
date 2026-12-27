package webhook

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/redact"
)

const (
	maxURLLen         = 2048
	maxDescriptionLen = 1024
	secretBytes       = 32
	// secretPrefix lets secret scanners recognize a leaked secret.
	secretPrefix = "whsec_"
)

// Limits of [EndpointInput.Secret], in bytes.
const (
	MinSecretLen = 16
	MaxSecretLen = 512
)

// SecretAAD returns the associated data the [Sealer] gets for the secrets of
// an endpoint: "webhook:endpoint-secret:" and the endpoint ID. It is the same
// for the secret and previous_secret columns. Use it to reseal them after a
// key rotation, for example as the AAD of a sqlkeystore.Column. It is part of
// the stored format and does not change.
func SecretAAD(endpointID string) []byte {
	return []byte("webhook:endpoint-secret:" + endpointID)
}

// Endpoint is one receiver. It never carries the secret.
type Endpoint struct {
	// ID is "whe_" and a ULID.
	ID string
	// URL is where deliveries are posted. It may hold a token in its query:
	// treat it as sensitive.
	URL string
	// Description is free text.
	Description string
	// Events are the event type patterns the endpoint receives.
	Events []string
	// DisabledAt is when the endpoint was disabled, zero when it is enabled.
	DisabledAt time.Time
	// Timeout bounds one send to this endpoint instead of [WithTimeout], zero
	// when the module's setting applies.
	Timeout time.Duration
	// MaxAttempts is how many times a delivery to this endpoint is sent before
	// it fails instead of [WithMaxAttempts], zero when the module's setting
	// applies.
	MaxAttempts int
	// PreviousSecretExpiresAt is when a rotated-out secret stops signing,
	// zero when there is none or it has stopped.
	PreviousSecretExpiresAt time.Time
	// Version goes up with every change; give it to [Hooks.UpdateEndpoint].
	Version int64
	// CreatedAt is when the endpoint was created.
	CreatedAt time.Time
	// UpdatedAt is when it last changed.
	UpdatedAt time.Time
}

// EndpointInput describes a new endpoint.
type EndpointInput struct {
	// URL is required: at most 2048 bytes, without a fragment, and allowed
	// by the network policy.
	URL string
	// Description is optional, at most 1024 bytes.
	Description string
	// Events are 1 to 100 patterns: an exact type ("user.created"), a prefix
	// with one or more further parts ("user.*"), or "*".
	Events []string
	// Disabled creates the endpoint disabled.
	Disabled bool
	// Secret is an existing signing secret to keep, for a receiver that moves
	// from other webhook code: [MinSecretLen] to [MaxSecretLen] bytes, used
	// byte for byte as the HMAC key and never decoded. Empty generates one.
	Secret redact.Secret[string]
	// Timeout is optional: [MinEndpointTimeout] to [MaxEndpointTimeout], kept
	// to the millisecond. Zero leaves [WithTimeout] in effect.
	Timeout time.Duration
	// MaxAttempts is optional: 1 to [MaxEndpointAttempts]. Zero leaves
	// [WithMaxAttempts] in effect.
	MaxAttempts int
}

// EndpointUpdate changes an endpoint. A nil field is left as it is.
type EndpointUpdate struct {
	URL         *string
	Description *string
	// Events replaces the patterns when not nil.
	Events   []string
	Disabled *bool
	// Timeout sets [Endpoint.Timeout]; a pointer to 0 clears it, so that
	// [WithTimeout] applies again.
	Timeout *time.Duration
	// MaxAttempts sets [Endpoint.MaxAttempts]; a pointer to 0 clears it, so
	// that [WithMaxAttempts] applies again.
	MaxAttempts *int
}

func invalidEndpoint(err error, msg string) error {
	if err == nil {
		err = ErrInvalidEndpoint
	} else {
		err = fmt.Errorf("%w: %w", ErrInvalidEndpoint, err)
	}
	return fail(apperr.CodeInvalid, err, msg)
}

func notFound(what string) error {
	return fail(apperr.CodeNotFound, ErrNotFound, what+" not found")
}

var (
	errUnparsableURL = errors.New("unparsable url") // the parse error would quote the url
	errURLFragment   = errors.New("url has a fragment")
)

// checkURL applies a network policy to a stored or given URL. Its errors
// hold no path or query.
func checkURL(p netpolicy.Policy, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errUnparsableURL
	}
	if u.Fragment != "" {
		return errURLFragment
	}
	return p.CheckURL(u)
}

func (h *Hooks) validateURL(ctx context.Context, rawURL string) error {
	if len(rawURL) > maxURLLen {
		return invalidEndpoint(nil, "url is too long")
	}
	p, err := h.lookupPolicy(ctx)
	if err != nil {
		return fail(apperr.CodeUnavailable, fmt.Errorf("%w: %w", ErrPolicy, err), "the network policy is not available")
	}
	if err := checkURL(p, rawURL); err != nil {
		return invalidEndpoint(err, "url is not allowed")
	}
	return nil
}

func validateFields(description string, events []string) error {
	if len(description) > maxDescriptionLen || !utf8.ValidString(description) {
		return invalidEndpoint(nil, "description is too long or not UTF-8")
	}
	if len(events) == 0 || len(events) > maxPatterns || slices.ContainsFunc(events, func(p string) bool { return !validPattern(p) }) {
		return invalidEndpoint(nil, "events must be 1 to 100 event types, prefixes ending in .* or *")
	}
	return nil
}

func validateLimits(timeout time.Duration, attempts int) error {
	if timeout != 0 && (timeout < MinEndpointTimeout || timeout > MaxEndpointTimeout) {
		return invalidEndpoint(nil, "timeout must be 1 second to 5 minutes")
	}
	if attempts < 0 || attempts > MaxEndpointAttempts {
		return invalidEndpoint(nil, "max attempts must be 1 to 100")
	}
	return nil
}

func newSecret() redact.Secret[string] {
	raw := make([]byte, secretBytes)
	_, _ = rand.Read(raw) // never fails
	return redact.NewSecret(secretPrefix + base64.RawURLEncoding.EncodeToString(raw))
}

// seal returns the stored form of a secret of the endpoint id.
func (h *Hooks) seal(id string, secret redact.Secret[string]) ([]byte, error) {
	sealed, err := h.sealer.Seal(SecretAAD(id), []byte(secret.Reveal()))
	if err != nil {
		return nil, fmt.Errorf("webhook: seal secret: %w", err)
	}
	return sealed, nil
}

// CreateEndpoint stores a new endpoint through q and returns it with its
// signing secret: in.Secret, or a new one, "whsec_" and 32 random bytes in
// unpadded base64url. The whole string, prefix included, is the HMAC key. A
// new secret is returned only here and by [Hooks.RotateSecret]; the database
// holds it sealed. It returns an error wrapping [ErrInvalidEndpoint] for
// unusable input, and one wrapping [ErrPolicy] when the function of
// [WithNetworkPolicy] fails.
func (h *Hooks) CreateEndpoint(ctx context.Context, q Querier, in EndpointInput) (Endpoint, redact.Secret[string], error) {
	var none redact.Secret[string]
	if err := h.validateURL(ctx, in.URL); err != nil {
		return Endpoint{}, none, err
	}
	if err := validateFields(in.Description, in.Events); err != nil {
		return Endpoint{}, none, err
	}
	if err := validateLimits(in.Timeout, in.MaxAttempts); err != nil {
		return Endpoint{}, none, err
	}
	secret := in.Secret
	switch n := len(secret.Reveal()); {
	case n == 0:
		secret = newSecret()
	case n < MinSecretLen || n > MaxSecretLen:
		return Endpoint{}, none, invalidEndpoint(nil, "secret must be 16 to 512 bytes")
	}
	now := h.now()
	e := Endpoint{
		ID: h.newID(endpointPrefix), URL: in.URL, Description: in.Description,
		Events: slices.Clone(in.Events), Timeout: in.Timeout.Truncate(time.Millisecond), MaxAttempts: in.MaxAttempts, Version: 1, CreatedAt: timeOf(now), UpdatedAt: timeOf(now),
	}
	var disabled int64
	if in.Disabled {
		disabled, e.DisabledAt = now, timeOf(now)
	}
	sealed, err := h.seal(e.ID, secret)
	if err != nil {
		return Endpoint{}, none, err
	}
	events, _ := json.Marshal(e.Events) // strings always encode
	_, err = q.ExecContext(ctx, h.sql(`INSERT INTO {e} (id, url, description, events, secret, disabled_at, timeout_ms, max_attempts, version, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`), e.ID, e.URL, e.Description, string(events), sealed, disabled,
		e.Timeout.Milliseconds(), e.MaxAttempts, now, now)
	if err != nil {
		return Endpoint{}, none, fmt.Errorf("webhook: create endpoint: %w", err)
	}
	return e, secret, nil
}

const endpointColumns = "id, url, description, events, disabled_at, timeout_ms, max_attempts, previous_expires_at, version, created_at, updated_at"

func (h *Hooks) scanEndpoint(scan func(...any) error) (Endpoint, error) {
	var (
		e                                  Endpoint
		events                             string
		disabled, previous, created, moved int64
		timeout                            int64
	)
	if err := scan(&e.ID, &e.URL, &e.Description, &events, &disabled, &timeout, &e.MaxAttempts, &previous, &e.Version, &created, &moved); err != nil {
		return Endpoint{}, err
	}
	if err := json.Unmarshal([]byte(events), &e.Events); err != nil {
		return Endpoint{}, fmt.Errorf("endpoint %s: decode events: %w", e.ID, err)
	}
	if previous <= h.now() {
		previous = 0 // over; Run clears the row later
	}
	e.DisabledAt, e.PreviousSecretExpiresAt = timeOf(disabled), timeOf(previous)
	e.Timeout = time.Duration(timeout) * time.Millisecond
	e.CreatedAt, e.UpdatedAt = timeOf(created), timeOf(moved)
	return e, nil
}

// Endpoints returns every endpoint, oldest first, read through q.
func (h *Hooks) Endpoints(ctx context.Context, q Querier) ([]Endpoint, error) {
	var out []Endpoint
	err := each(ctx, q, func(rows *sql.Rows) error {
		e, err := h.scanEndpoint(rows.Scan)
		out = append(out, e)
		return err
	}, h.sql("SELECT "+endpointColumns+" FROM {e} ORDER BY id"))
	if err != nil {
		return nil, fmt.Errorf("webhook: list endpoints: %w", err)
	}
	return out, nil
}

// UpdateEndpoint changes the endpoint id if its version is still ifVersion and
// returns it. Disabling pauses its pending deliveries, which continue when it
// is enabled again; events enqueued while it is disabled are not delivered to
// it. A new URL also forgets that the endpoint was slow (see [Hooks.Run]).
// When q is not a transaction of sqlitedb, a re-enabled endpoint may be
// picked up by [Hooks.Run] only at its next poll, within a minute.
//
// It returns an error wrapping [ErrNotFound] for an unknown id, [ErrVersion]
// for a stale or zero ifVersion, [ErrInvalidEndpoint] for unusable input, and
// [ErrPolicy] when a URL is given and the function of [WithNetworkPolicy] fails.
// An unchanged URL is not checked against the policy again.
func (h *Hooks) UpdateEndpoint(ctx context.Context, q Querier, id string, in EndpointUpdate, ifVersion int64) (Endpoint, error) {
	if ifVersion == 0 {
		return Endpoint{}, fail(apperr.CodePreconditionRequired, ErrVersion, "a version is required")
	}
	e, err := h.scanEndpoint(q.QueryRowContext(ctx, h.sql("SELECT "+endpointColumns+" FROM {e} WHERE id = ?"), id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Endpoint{}, notFound("endpoint")
	}
	if err != nil {
		return Endpoint{}, fmt.Errorf("webhook: update endpoint: %w", err)
	}
	stale := fail(apperr.CodePrecondition, ErrVersion, "the endpoint has changed")
	if e.Version != ifVersion {
		return Endpoint{}, stale
	}
	// Only a new URL is checked, so that an endpoint the policy no longer
	// allows can still be disabled.
	if in.URL != nil {
		if err := h.validateURL(ctx, *in.URL); err != nil {
			return Endpoint{}, err
		}
		e.URL = *in.URL
	}
	if in.Description != nil {
		e.Description = *in.Description
	}
	if in.Events != nil {
		e.Events = slices.Clone(in.Events)
	}
	if err := validateFields(e.Description, e.Events); err != nil {
		return Endpoint{}, err
	}
	if in.Timeout != nil {
		e.Timeout = *in.Timeout
	}
	if in.MaxAttempts != nil {
		e.MaxAttempts = *in.MaxAttempts
	}
	if err := validateLimits(e.Timeout, e.MaxAttempts); err != nil {
		return Endpoint{}, err
	}
	e.Timeout = e.Timeout.Truncate(time.Millisecond)
	now := h.now()
	if in.Disabled != nil {
		switch {
		case !*in.Disabled:
			e.DisabledAt = time.Time{}
		case e.DisabledAt.IsZero():
			e.DisabledAt = timeOf(now)
		}
	}
	var disabled int64
	if !e.DisabledAt.IsZero() {
		disabled = e.DisabledAt.UnixMilli()
	}
	events, _ := json.Marshal(e.Events) // strings always encode
	// The right-hand sides see the old row, so pace is reset only for a new URL.
	res, err := q.ExecContext(ctx, h.sql(`UPDATE {e} SET pace = CASE WHEN url = ? THEN pace ELSE ? END,
url = ?, description = ?, events = ?, disabled_at = ?, timeout_ms = ?, max_attempts = ?, version = version + 1, updated_at = ?
WHERE id = ? AND version = ?`), e.URL, string(paceNew), e.URL, e.Description, string(events), disabled,
		e.Timeout.Milliseconds(), e.MaxAttempts, now, id, ifVersion)
	if err := affected(res, err, stale); err != nil {
		return Endpoint{}, err
	}
	e.Version, e.UpdatedAt = ifVersion+1, timeOf(now)
	if tx, ok := q.(TxQuerier); ok {
		tx.AfterCommit(h.kick)
	} else {
		h.kick()
	}
	return e, nil
}

// affected returns none when a successful statement changed no row.
func affected(res sql.Result, err, none error) error {
	if err != nil {
		return fmt.Errorf("webhook: write: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("webhook: write: %w", err)
	}
	if n == 0 {
		return none //nolint:wrapcheck // the callers pass an error that is wrapped already
	}
	return nil
}

// DeleteEndpoint removes the endpoint with its deliveries and their attempts,
// and the events no other endpoint has a delivery of. It returns an error
// wrapping [ErrNotFound] for an unknown id and one wrapping [ErrInvalidOption]
// for a nil q.
//
// q is a transaction because this takes several statements: run one by one,
// two calls for endpoints that share an event could each keep it for the other,
// and the event would stay for good. The transaction holds the write lock
// until it ends, for longer the more deliveries the endpoint has.
func (h *Hooks) DeleteEndpoint(ctx context.Context, q TxQuerier, id string) error {
	if q == nil {
		return fmt.Errorf("%w: nil querier", ErrInvalidOption)
	}
	// A write first takes the write lock and finds an unknown id. It disables
	// the endpoint, should the caller commit after a later statement failed.
	res, err := q.ExecContext(ctx, h.sql("UPDATE {e} SET disabled_at = max(disabled_at, ?) WHERE id = ?"), h.now(), id)
	if err := affected(res, err, notFound("endpoint")); err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, h.sql(deleteEventsOfSQL), id, id)
	if err != nil {
		return fmt.Errorf("webhook: delete events: %w", err)
	}
	_, err = q.ExecContext(ctx, h.sql("DELETE FROM {e} WHERE id = ?"), id)
	if err != nil {
		return fmt.Errorf("webhook: delete endpoint: %w", err)
	}
	return nil
}

// deleteEventsOfSQL deletes the events that only one endpoint has.
const deleteEventsOfSQL = `DELETE FROM {v} WHERE id IN (SELECT event_id FROM {d} WHERE endpoint_id = ?)
AND NOT EXISTS (SELECT 1 FROM {d} AS d WHERE d.event_id = {v}.id AND d.endpoint_id <> ?)`

// RotateSecret replaces the secret of the endpoint id and returns the new one.
// For overlap after the call, deliveries carry two signatures, the new
// secret's first and the old one's last, so the receiver can switch at any
// point; zero or less replaces the secret at once, and deliveries keep a single
// signature. Rotating again during an overlap drops the oldest secret. It
// raises the endpoint's version and returns an error wrapping [ErrNotFound] for an
// unknown id.
func (h *Hooks) RotateSecret(ctx context.Context, q Querier, id string, overlap time.Duration) (redact.Secret[string], error) {
	var none redact.Secret[string]
	secret := newSecret()
	sealed, err := h.seal(id, secret)
	if err != nil {
		return none, err
	}
	now := h.cfg.clk.Now()
	var keep bool
	var expires int64
	if overlap > 0 {
		keep, expires = true, now.Add(overlap).UnixMilli()
	}
	// The right-hand sides see the old row, so secret moves to previous.
	res, err := q.ExecContext(ctx, h.sql(`UPDATE {e} SET previous_secret = CASE WHEN ? THEN secret END, previous_expires_at = ?,
secret = ?, version = version + 1, updated_at = ? WHERE id = ?`), keep, expires, sealed, now.UnixMilli(), id)
	if err := affected(res, err, notFound("endpoint")); err != nil {
		return none, err
	}
	return secret, nil
}

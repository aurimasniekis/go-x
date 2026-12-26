package webhook

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/redact"
)

const (
	maxURLLen         = 2048
	maxDescriptionLen = 1024
	secretBytes       = 32
	// secretAAD, followed by the endpoint ID, binds a sealed secret to its
	// endpoint. It is part of the stored format and does not change.
	secretAAD = "webhook:endpoint-secret:"
)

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
	// PreviousSecretExpiresAt is when a rotated-out secret stops signing,
	// zero when there is none.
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
}

// EndpointUpdate changes an endpoint. A nil field is left as it is.
type EndpointUpdate struct {
	URL         *string
	Description *string
	// Events replaces the patterns when not nil.
	Events   []string
	Disabled *bool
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

// checkURL applies the network policy to a stored or given URL. Its errors
// hold no path or query.
func (h *Hooks) checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errUnparsableURL
	}
	if u.Fragment != "" {
		return errURLFragment
	}
	return h.policy.CheckURL(u)
}

func (h *Hooks) validateURL(rawURL string) error {
	if len(rawURL) > maxURLLen {
		return invalidEndpoint(nil, "url is too long")
	}
	if err := h.checkURL(rawURL); err != nil {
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

// newSecret returns a new secret and its sealed form for the endpoint id.
func (h *Hooks) newSecret(id string) (redact.Secret[string], []byte, error) {
	raw := make([]byte, secretBytes)
	_, _ = rand.Read(raw) // never fails
	secret := hex.EncodeToString(raw)
	sealed, err := h.sealer.Seal([]byte(secretAAD+id), []byte(secret))
	if err != nil {
		return redact.Secret[string]{}, nil, fmt.Errorf("webhook: seal secret: %w", err)
	}
	return redact.NewSecret(secret), sealed, nil
}

// CreateEndpoint stores a new endpoint through q and returns it with its
// signing secret, 32 random bytes in hex. The secret is returned only here
// and by [Hooks.RotateSecret]; the database holds it sealed. It returns an
// error wrapping [ErrInvalidEndpoint] for unusable input.
func (h *Hooks) CreateEndpoint(ctx context.Context, q Querier, in EndpointInput) (Endpoint, redact.Secret[string], error) {
	var none redact.Secret[string]
	if err := h.validateURL(in.URL); err != nil {
		return Endpoint{}, none, err
	}
	if err := validateFields(in.Description, in.Events); err != nil {
		return Endpoint{}, none, err
	}
	now := h.now()
	e := Endpoint{
		ID: h.newID(endpointPrefix), URL: in.URL, Description: in.Description,
		Events: slices.Clone(in.Events), Version: 1, CreatedAt: timeOf(now), UpdatedAt: timeOf(now),
	}
	var disabled int64
	if in.Disabled {
		disabled, e.DisabledAt = now, timeOf(now)
	}
	secret, sealed, err := h.newSecret(e.ID)
	if err != nil {
		return Endpoint{}, none, err
	}
	events, _ := json.Marshal(e.Events) // strings always encode
	_, err = q.ExecContext(ctx, h.sql(`INSERT INTO {e} (id, url, description, events, secret, disabled_at, version, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`), e.ID, e.URL, e.Description, string(events), sealed, disabled, now, now)
	if err != nil {
		return Endpoint{}, none, fmt.Errorf("webhook: create endpoint: %w", err)
	}
	return e, secret, nil
}

const endpointColumns = "id, url, description, events, disabled_at, previous_expires_at, version, created_at, updated_at"

func scanEndpoint(scan func(...any) error) (Endpoint, error) {
	var (
		e                                  Endpoint
		events                             string
		disabled, previous, created, moved int64
	)
	if err := scan(&e.ID, &e.URL, &e.Description, &events, &disabled, &previous, &e.Version, &created, &moved); err != nil {
		return Endpoint{}, err
	}
	if err := json.Unmarshal([]byte(events), &e.Events); err != nil {
		return Endpoint{}, fmt.Errorf("endpoint %s: decode events: %w", e.ID, err)
	}
	e.DisabledAt, e.PreviousSecretExpiresAt = timeOf(disabled), timeOf(previous)
	e.CreatedAt, e.UpdatedAt = timeOf(created), timeOf(moved)
	return e, nil
}

// Endpoints returns every endpoint, oldest first, read through q.
func (h *Hooks) Endpoints(ctx context.Context, q Querier) ([]Endpoint, error) {
	var out []Endpoint
	err := each(ctx, q, func(rows *sql.Rows) error {
		e, err := scanEndpoint(rows.Scan)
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
// it. When q is not a transaction of sqlitedb, a re-enabled endpoint may be
// picked up by [Hooks.Run] only at its next poll, within a minute.
//
// It returns an error wrapping [ErrNotFound] for an unknown id, [ErrVersion]
// for a stale or zero ifVersion, and [ErrInvalidEndpoint] for unusable input.
// An unchanged URL is not checked against the policy again.
func (h *Hooks) UpdateEndpoint(ctx context.Context, q Querier, id string, in EndpointUpdate, ifVersion int64) (Endpoint, error) {
	if ifVersion == 0 {
		return Endpoint{}, fail(apperr.CodePreconditionRequired, ErrVersion, "a version is required")
	}
	e, err := scanEndpoint(q.QueryRowContext(ctx, h.sql("SELECT "+endpointColumns+" FROM {e} WHERE id = ?"), id).Scan)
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
		if err := h.validateURL(*in.URL); err != nil {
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
	res, err := q.ExecContext(ctx, h.sql(`UPDATE {e} SET url = ?, description = ?, events = ?, disabled_at = ?, version = version + 1, updated_at = ?
WHERE id = ? AND version = ?`), e.URL, e.Description, string(events), disabled, now, id, ifVersion)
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

// DeleteEndpoint removes the endpoint with its deliveries and their attempts.
// It returns an error wrapping [ErrNotFound] for an unknown id.
func (h *Hooks) DeleteEndpoint(ctx context.Context, q Querier, id string) error {
	res, err := q.ExecContext(ctx, h.sql("DELETE FROM {e} WHERE id = ?"), id)
	return affected(res, err, notFound("endpoint"))
}

// RotateSecret replaces the secret of the endpoint id and returns the new one.
// For overlap after the call, deliveries carry a signature of each secret, so
// the receiver can switch at any point; zero or less drops the old secret at
// once. Rotating again during an overlap drops the oldest secret. It raises
// the endpoint's version and returns an error wrapping [ErrNotFound] for an
// unknown id.
func (h *Hooks) RotateSecret(ctx context.Context, q Querier, id string, overlap time.Duration) (redact.Secret[string], error) {
	var none redact.Secret[string]
	secret, sealed, err := h.newSecret(id)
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

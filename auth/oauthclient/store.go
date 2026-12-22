package oauthclient

import (
	"context"
	"time"
)

// State is the condition of a connected account.
type State string

// The states of an account. A disconnected account has no record at all.
const (
	// StateConnected means tokens can be used and refreshed.
	StateConnected State = "connected"
	// StateReauthRequired means the provider refused the refresh token; only
	// connecting again leaves this state.
	StateReauthRequired State = "reauth_required"
)

// Record is a connected account as a [Store] keeps it. The tokens are
// already sealed by the [Manager]: a store never sees them in the clear.
type Record struct {
	// Provider and Owner are the key of the record.
	Provider, Owner string
	// Rev changes on every write; [Store.Replace] compares it.
	Rev string
	// State is the account's state.
	State State
	// ReauthReason says why State is [StateReauthRequired].
	ReauthReason string
	// TokenType is the access token's type, such as "Bearer".
	TokenType string
	// Scopes are the granted scopes, or the requested ones when the provider
	// does not report them.
	Scopes []string
	// AccessToken is the sealed access token, empty if there is none.
	AccessToken []byte
	// RefreshToken is the sealed refresh token, empty if there is none.
	RefreshToken []byte
	// ExpiresAt is when the access token expires; zero means it does not.
	ExpiresAt time.Time
	// ConnectedAt is when the account was last connected.
	ConnectedAt time.Time
	// UpdatedAt is when the record was last written.
	UpdatedAt time.Time
}

// Flow is an authorization in progress, between [Manager.Connect] and
// [Manager.Callback].
type Flow struct {
	// StateDigest is the SHA-256 digest of the state parameter; with
	// Provider it is the key of the flow.
	StateDigest []byte
	// Provider and Owner say whose account is being connected.
	Provider, Owner string
	// Verifier is the sealed PKCE code verifier.
	Verifier []byte
	// CreatedAt is when the flow started.
	CreatedAt time.Time
	// ExpiresAt is when the flow stops being valid.
	ExpiresAt time.Time
}

// Store keeps accounts and pending flows. [NewMemoryStore] and
// [NewSQLiteStore] implement it.
//
// Implementations must be safe for concurrent use, must keep their own copy
// of the slices in a stored or returned value, and must make each method
// atomic: in particular Replace is a compare-and-swap on Rev, and TakeFlow
// reads and deletes in one step.
type Store interface {
	// Get returns the record of (provider, owner), or an error wrapping
	// [ErrNotConnected].
	Get(ctx context.Context, provider, owner string) (Record, error)
	// Put inserts r, replacing any record with the same key.
	Put(ctx context.Context, r Record) error
	// Replace stores r only if a record with its key exists and has Rev
	// oldRev; otherwise it returns an error wrapping [ErrConflict].
	Replace(ctx context.Context, r Record, oldRev string) error
	// Delete removes the record and the pending flows of (provider, owner).
	// Deleting nothing is not an error.
	Delete(ctx context.Context, provider, owner string) error
	// PutFlow stores f. It may delete flows that expired before f.CreatedAt.
	PutFlow(ctx context.Context, f Flow) error
	// TakeFlow removes the flow and returns it, so that of any number of
	// concurrent calls at most one succeeds. An unknown or already taken
	// flow returns an error wrapping [ErrInvalidState]. It does not check
	// expiry.
	TakeFlow(ctx context.Context, provider string, stateDigest []byte) (Flow, error)
}

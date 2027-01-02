package oauth

import (
	"context"
	"time"
)

// ClientSource says how the server learned about a client.
type ClientSource string

// Client sources.
const (
	// SourceDynamic is a client registered with dynamic client
	// registration (RFC 7591).
	SourceDynamic ClientSource = "dynamic"
	// SourceMetadata is a client identified by a client ID metadata
	// document URL.
	SourceMetadata ClientSource = "metadata"
	// SourceStatic is a client configured with [WithStaticClients].
	SourceStatic ClientSource = "static"
	// SourceManaged is a client the application created with
	// [Server.CreateClient]. The operator vetted it: the consent page can
	// say so.
	SourceManaged ClientSource = "managed"
)

// Client is a stored client, as a [Store] keeps it: one that registered
// itself (see [WithDCR]) or one the application manages (see
// [WithManagedClients]). It is public unless it has a client secret, see
// [Client.Confidential]. Static and metadata-document clients are not stored.
//
// Clients returned by a [Server] carry no secret digests.
type Client struct {
	// ID is the client_id: one the server issued, or one [WithClientIDs]
	// accepts.
	ID string
	// Name is the display name of the client.
	Name string
	// URI is the client's home page, or "".
	URI string
	// RedirectURIs are the registered redirect URIs, validated.
	RedirectURIs []string
	// CreatedAt is when the client registered or was created.
	CreatedAt time.Time
	// NoRefresh is true when the client registered grant_types without
	// refresh_token, or was managed that way; no refresh token is issued for
	// its grants. The zero value means the default, both grants. A store
	// must persist it.
	NoRefresh bool
	// Scopes are the scopes the client may request; empty means every
	// scope of the server. A [GrantStore] must persist them. Changing them
	// does not affect existing grants; revoke those with
	// [Server.RevokeGrants] and [GrantSelector.ClientID].
	Scopes []string
	// LastUsedAt is when a user last approved a grant for the client. The
	// zero time means the client is unused, which is what the cap on
	// unused clients counts.
	LastUsedAt time.Time
	// Managed is true for a client created with [Server.CreateClient]. It
	// is fixed at creation. A [ManagedClientStore] must persist it.
	Managed bool

	// The fields below are set only for confidential clients. A store used
	// with [WithConfidentialClients], or for confidential managed clients,
	// must persist them and implement [ClientSecretStore].

	// AuthMethod is the token_endpoint_auth_method of the client,
	// "client_secret_basic" or "client_secret_post" (either one is
	// accepted), or "" for a public client.
	AuthMethod string
	// SecretDigest is the digest of the current client secret. The secret
	// itself is never stored.
	SecretDigest []byte
	// OldSecretDigest is the digest of the secret replaced by the last
	// rotation that had a grace period, or empty.
	OldSecretDigest []byte
	// OldSecretExpiresAt is when the old secret stops being accepted; the
	// zero time when there is none.
	OldSecretExpiresAt time.Time
}

// Confidential reports whether the client has a secret, which it must present
// at the token and revocation endpoints.
func (c Client) Confidential() bool { return c.AuthMethod != "" && c.AuthMethod != authNone }

// ManagedClient holds the fields of a managed client that
// [Server.CreateClient] sets and [Server.UpdateClient] replaces.
type ManagedClient struct {
	// Name is shown on the consent page: at most 100 characters without
	// control characters; "" means "Unnamed client".
	Name string
	// URI is the client's home page (https), or "".
	URI string
	// RedirectURIs are one to ten redirect URIs, under the same rules as
	// for the other kinds of client ([WithRedirectHosts] and
	// [WithLocalhostRedirects] included).
	RedirectURIs []string
	// Scopes are the scopes the client may request, each known to the
	// server; empty means every scope. See [Client.Scopes].
	Scopes []string
	// NoRefresh: issue no refresh token for the client's grants.
	NoRefresh bool
}

// ClientFilter selects stored clients. The zero value selects every one.
type ClientFilter struct {
	// Managed, when set, leaves only managed (true) or only self-registered
	// (false) clients.
	Managed *bool
	// Before returns only clients after this position in the newest-first
	// order: created before Before.At, or at it with a smaller ID. To page,
	// set it to the CreatedAt and ID of the last client of the previous
	// page.
	Before Cursor
	// Limit is the most clients to return: 100 when zero or negative, at
	// most 1000.
	Limit int
}

// normalized applies the default and the maximum of Limit.
func (f ClientFilter) normalized() ClientFilter {
	if f.Limit <= 0 {
		f.Limit = defaultListLimit
	}
	f.Limit = min(f.Limit, maxListLimit)
	return f
}

// ManagedClientStore is the optional interface of a [Store] for clients the
// application manages; [WithManagedClients] requires it. [MemoryStore]
// implements it; package oauthtest checks an implementation.
//
// Implementing it promises that the store keeps [Client.Managed], and that
// [Store.CountUnusedClients] and [Store.EvictOldestUnused] skip managed
// clients. Every method must be safe for concurrent use.
//
// The Tx forms have the semantics of the plain ones in the caller's
// transaction, under the rules of [TxStore]. A store that does not implement
// TxStore returns [ErrTxUnsupported] from them. On a database that runs
// write transactions side by side (read committed, say), [TxStore.ClientTx]
// should lock the row it reads against deletion, so that
// [Server.DeleteClient] waits for a consent being decided and then revokes its
// grant: use SELECT ... FOR KEY SHARE on Postgres and FOR UPDATE elsewhere.
// Do not use FOR SHARE: a decision then updates the row (MarkClientUsedTx), so
// two concurrent ones deadlock. SQLite, with one writer at a time, needs
// neither.
//
// On a store without [ClientSecretStore], the LastUsedAt of a public managed
// client stays zero: the server never writes a whole managed client back.
type ManagedClientStore interface {
	// InsertClient inserts c. It never replaces a client: it returns an
	// error wrapping [ErrClientExists] when c.ID is taken.
	InsertClient(ctx context.Context, c Client) error
	// UpdateClient sets only Name, URI, RedirectURIs, Scopes and NoRefresh
	// of the client with c.ID, atomically. It must never write secrets,
	// LastUsedAt or any other field, so that it cannot restore a secret that
	// is being rotated. A missing client is an error wrapping
	// [ErrNotFound].
	UpdateClient(ctx context.Context, c Client) error
	// DeleteClient deletes the client, or returns an error wrapping
	// [ErrNotFound]. It does not touch grants; the server revokes them.
	DeleteClient(ctx context.Context, id string) error
	// FindClients returns the clients f selects, newest first (CreatedAt,
	// then ID, both descending), after f.Before and at most f.Limit of them
	// (100 when zero or negative, at most 1000).
	FindClients(ctx context.Context, f ClientFilter) ([]Client, error)
	// InsertClientTx is InsertClient in the caller's transaction.
	InsertClientTx(ctx context.Context, q Querier, c Client) error
	// UpdateClientTx is UpdateClient in the caller's transaction.
	UpdateClientTx(ctx context.Context, q Querier, c Client) error
	// DeleteClientTx is DeleteClient in the caller's transaction.
	DeleteClientTx(ctx context.Context, q Querier, id string) error
}

// ClientSecretStore is the optional interface of a [Store] that keeps
// confidential clients; [WithConfidentialClients] and
// [Server.RotateClientSecret] require it. A store that implements it must
// round-trip every [Client] field.
//
// Both methods change only the fields they name and must be atomic across
// processes sharing the database, so that a consent being recorded while a
// secret is rotated cannot write the old secret back. A missing client is
// reported with an error wrapping [ErrNotFound].
type ClientSecretStore interface {
	// RotateClientSecret makes digest the client's SecretDigest and sets
	// OldSecretExpiresAt to oldExpiresAt. When oldExpiresAt is not zero,
	// OldSecretDigest becomes the previous SecretDigest; when it is zero,
	// OldSecretDigest is cleared. An earlier old digest is dropped either
	// way.
	RotateClientSecret(ctx context.Context, id string, digest []byte, oldExpiresAt time.Time) error
	// MarkClientUsed sets the client's LastUsedAt to at.
	MarkClientUsed(ctx context.Context, id string, at time.Time) error
}

// PendingRequest is an authorization request waiting for the user's
// decision. It is looked up by the digest of its handle.
type PendingRequest struct {
	ClientID     string
	ClientName   string
	ClientURI    string
	ClientSource ClientSource
	// NoRefresh is copied from the client, see [Client.NoRefresh].
	NoRefresh     bool
	RedirectURI   string
	State         string
	CodeChallenge string
	Scopes        []string
	Resource      string
	CreatedAt     time.Time
	ExpiresAt     time.Time
}

// CodeRecord is an issued authorization code. It is looked up by the digest
// of the code.
type CodeRecord struct {
	GrantID       string
	ClientID      string
	RedirectURI   string
	CodeChallenge string
	CreatedAt     time.Time
	ExpiresAt     time.Time
	// UsedAt is zero until the code is exchanged. See [Store.TakeCode].
	UsedAt time.Time
}

// TokenKind says what a [TokenRecord] is.
type TokenKind string

// Token kinds.
const (
	KindAccess  TokenKind = "access"
	KindRefresh TokenKind = "refresh"
)

// TokenRecord is an issued access or refresh token. It is looked up by the
// digest of the token and never contains the token.
type TokenRecord struct {
	ID        string
	Kind      TokenKind
	GrantID   string
	CreatedAt time.Time
	ExpiresAt time.Time
	// UsedAt is when a refresh token was exchanged; zero until then. With
	// [WithRefreshRepeat], an access token that replaced a refresh token
	// has it set when it was first used.
	UsedAt time.Time
	// Scope is the space-separated scopes of an access token narrowed at
	// refresh, or "" for the grant's scopes. A [GrantStore] must persist
	// it.
	Scope string

	// The fields below serve [WithRefreshRepeat]. A [RefreshRepeatStore]
	// must persist them.

	// ParentID is the ID of the refresh token this one was issued for while
	// WithRefreshRepeat was on, or "".
	ParentID string
	// RepeatUntil is the end of a used refresh token's window; zero: never
	// repeatable.
	RepeatUntil time.Time
	// Repeats counts the accepted repeats of a used refresh token.
	Repeats int
	// ReplacementUsedAt is when a token issued for this one was first used;
	// zero until then.
	ReplacementUsedAt time.Time
	// ReplacementID is the one refresh token issued for this one that was
	// exchanged, or "".
	ReplacementID string
}

// Grant is what a user approved for one client: the client may act for the
// user on one resource with the listed scopes. Access and refresh tokens
// belong to a grant, and revoking the grant revokes them all.
//
// S is the application's own grant payload, chosen by the user on the
// consent page and passed to [Server.Decide]: for example the projects or
// roles the client may reach. It must be a value the store can persist.
type Grant[S any] struct {
	ID         string
	ClientID   string
	ClientName string
	UserID     string
	// Resource is the one resource (audience) the grant is for.
	Resource string
	// Scopes are the OAuth scopes the grant carries.
	Scopes []string
	// NoRefresh is copied from the client: no refresh token is issued and
	// the refresh_token grant is refused. A store must persist it.
	NoRefresh bool
	// Scope is the application's payload. A refresh that narrows the scope
	// does not narrow it: [Server.Authenticate] returns it whole, with only
	// Scopes narrowed, so authorize from Scopes when using narrowing.
	Scope     S
	CreatedAt time.Time
	// ExpiresAt is the absolute end of the grant, however often its
	// refresh tokens are rotated. The zero time means no end date, see
	// [NoExpiry].
	ExpiresAt time.Time
	// RevokedAt is zero for a grant that was not revoked.
	RevokedAt time.Time
	// LastUsedAt is when the client last exchanged a code or refreshed, and,
	// with [WithLastUse], used an access token; zero when not recorded. Only
	// a [GrantStore] is asked to record and persist it.
	LastUsedAt time.Time
	// RevokeReason says why the grant was revoked, such as
	// [RevokedByUser]; the first reason is kept. Only a [GrantStore] is
	// asked to record and persist it.
	RevokeReason string
}

// Active reports whether the grant is neither revoked nor ended at the given
// time. A grant with a zero ExpiresAt has no end.
func (g Grant[S]) Active(at time.Time) bool {
	return g.RevokedAt.IsZero() && (g.ExpiresAt.IsZero() || at.Before(g.ExpiresAt))
}

// RequestPurger is an optional interface of a [Store]. [Server.Purge] calls
// PurgeRequests with the current time, so that pending authorization requests,
// which need no replay memory, leave the store when they expire instead of a
// day later. It deletes pending requests that expired before the given time.
type RequestPurger interface {
	PurgeRequests(ctx context.Context, before time.Time) error
}

// Store keeps the server's records. Applications implement it over their
// database; [MemoryStore] is for tests and small tools, and package oauthtest
// checks an implementation against this contract.
//
// Digests are opaque byte strings from the server's hasher. Every method must
// be safe for concurrent use, and the ones documented as atomic must be
// atomic across processes sharing the database. A missing record is reported
// with an error wrapping [ErrNotFound]. Times must round-trip to at least
// one-second precision; the zero time must round-trip as unset.
type Store[S any] interface {
	// PutClient inserts or replaces the client with c.ID.
	PutClient(ctx context.Context, c Client) error
	// Client returns the client with this ID.
	Client(ctx context.Context, id string) (Client, error)
	// CountUnusedClients returns how many stored clients have a zero
	// LastUsedAt. Managed clients ([Client.Managed]) are not counted.
	CountUnusedClients(ctx context.Context) (int, error)
	// EvictOldestUnused deletes up to n unused clients, the oldest
	// CreatedAt first. Used and managed clients are never deleted.
	EvictOldestUnused(ctx context.Context, n int) error

	// PutRequest stores a pending request under the digest of its handle.
	// A store that bounds its live pending requests returns an error
	// wrapping [ErrStoreFull] beyond the bound; the server answers 429.
	PutRequest(ctx context.Context, digest []byte, r PendingRequest) error
	// Request returns the pending request without removing it.
	Request(ctx context.Context, digest []byte) (PendingRequest, error)
	// TakeRequest atomically removes and returns the pending request, so
	// that only one caller can decide it.
	TakeRequest(ctx context.Context, digest []byte) (PendingRequest, error)

	// PutCode stores an authorization code under its digest.
	PutCode(ctx context.Context, digest []byte, c CodeRecord) error
	// Code returns the code record without changing it, or ErrNotFound.
	// The server reads it first to check the client, redirect URI and PKCE
	// verifier, and only then takes the code. The record must carry UsedAt
	// as TakeCode set it: the server does not take an expired code whose
	// UsedAt is zero, so a store that leaves it out hides the replay of an
	// expired code.
	Code(ctx context.Context, digest []byte) (CodeRecord, error)
	// TakeCode atomically marks the code used (setting UsedAt to at, if
	// it was not set yet) and returns the record as it was before: a zero
	// UsedAt means this is the first use. The record is kept, so that a
	// replay can be recognized, until Purge removes it.
	TakeCode(ctx context.Context, digest []byte, at time.Time) (CodeRecord, error)

	// PutGrant inserts or replaces the grant with g.ID.
	PutGrant(ctx context.Context, g Grant[S]) error
	// Grant returns the grant with this ID, revoked or not.
	Grant(ctx context.Context, id string) (Grant[S], error)
	// RevokeGrant sets RevokedAt to at unless it is already set. It is
	// idempotent and returns ErrNotFound only for an unknown ID.
	RevokeGrant(ctx context.Context, id string, at time.Time) error
	// ListGrants returns the user's grants that are not revoked, newest
	// first. Expired grants are included.
	ListGrants(ctx context.Context, userID string) ([]Grant[S], error)

	// PutToken stores an access or refresh token under its digest.
	PutToken(ctx context.Context, digest []byte, t TokenRecord) error
	// TokenByDigest returns the token record with this digest.
	TokenByDigest(ctx context.Context, digest []byte) (TokenRecord, error)
	// MarkRefreshUsed atomically sets UsedAt of the refresh token to at
	// and reports whether this call did it: false means the token was
	// already used. It returns ErrNotFound for an unknown ID.
	MarkRefreshUsed(ctx context.Context, id string, at time.Time) (first bool, err error)

	// Purge deletes pending requests, codes and tokens that expired
	// before the given time, and grants that expired or were revoked
	// before it. A grant with a zero ExpiresAt has not expired. A
	// [RefreshRepeatStore] keeps an expired refresh token with Repeats
	// above zero while a refresh token that has it as ParentID is unused
	// and has not expired before the given time.
	Purge(ctx context.Context, before time.Time) error
}

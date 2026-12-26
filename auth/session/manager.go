package session

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/ulid"
)

const (
	// TokenLen is the length of a session token: 32 random bytes in
	// unpadded base64url.
	TokenLen = 43
	// CSRFTokenLen is the length of a CSRF token: an HMAC-SHA-256 in
	// unpadded base64url.
	CSRFTokenLen = 43
	// secretLen is the size of tokens and CSRF secrets in bytes.
	secretLen = 32
)

const (
	// reasonAbandoned marks the replacement session that a failed or
	// refused [Manager.Rotate] revokes again. Its token was never
	// returned to anyone.
	reasonAbandoned = "rotate_abandoned"
	// discardTimeout bounds that revocation, which runs even when the
	// request is canceled.
	discardTimeout = 5 * time.Second
)

// Manager creates, checks, rotates and revokes sessions kept in a
// [Store]. Create it with [NewManager]; the zero value is not usable.
// A Manager is safe for concurrent use if its store, hasher, ID function
// and audit hook are.
type Manager struct {
	st         Store
	hasher     Hasher
	now        func() time.Time
	rand       io.Reader
	ids        func() string
	audit      func(context.Context, Event)
	idle       time.Duration
	absolute   time.Duration
	reauth     time.Duration
	touchEvery time.Duration
	csrfDomain string
	revs       *Revocations
	verify     func(context.Context, Session) error
	retention  time.Duration
}

// NewManager returns a manager for the sessions in st. Without options
// it uses [DefaultIdle], [DefaultAbsolute], [DefaultReauthWindow],
// [DefaultTouchEvery], an unkeyed SHA-256 hasher, crypto/rand and `ses_`-prefixed ULID
// session IDs.
//
// It returns an error wrapping [ErrInvalidOption] when st is nil, a
// lifetime is not positive, the idle timeout is longer than the
// absolute lifetime, the touch interval is not shorter than the idle
// timeout, or the retention is negative or positive with a store that
// does not implement [RetentionStore].
func NewManager(st Store, opts ...Option) (*Manager, error) {
	c := config{
		idle:       DefaultIdle,
		absolute:   DefaultAbsolute,
		reauth:     DefaultReauthWindow,
		touchEvery: DefaultTouchEvery,
		now:        time.Now,
		rand:       rand.Reader,
	}
	for _, o := range opts {
		o(&c)
	}
	switch {
	case st == nil:
		return nil, fmt.Errorf("%w: nil store", ErrInvalidOption)
	case c.idle <= 0 || c.absolute <= 0 || c.reauth <= 0:
		return nil, fmt.Errorf("%w: lifetimes must be positive", ErrInvalidOption)
	case c.idle > c.absolute:
		return nil, fmt.Errorf("%w: idle timeout %v longer than absolute lifetime %v", ErrInvalidOption, c.idle, c.absolute)
	case c.touchEvery >= c.idle:
		return nil, fmt.Errorf("%w: touch interval %v not shorter than idle timeout %v", ErrInvalidOption, c.touchEvery, c.idle)
	case c.retention < 0:
		return nil, fmt.Errorf("%w: negative retention %v", ErrInvalidOption, c.retention)
	}
	if _, ok := st.(RetentionStore); !ok && c.retention > 0 {
		return nil, fmt.Errorf("%w: retention needs a store that implements RetentionStore", ErrInvalidOption)
	}
	m := &Manager{
		st: st, hasher: c.hasher, now: c.now, rand: c.rand, ids: c.ids, audit: c.audit, revs: c.revs, verify: c.verify,
		idle: c.idle, absolute: c.absolute, reauth: c.reauth, touchEvery: c.touchEvery,
		csrfDomain: c.namespace + "/csrf/v1",
		retention:  c.retention,
	}
	if m.hasher == nil {
		m.hasher = NewSHA256(c.namespace + "/session/v1")
	}
	if m.ids == nil {
		gen := ulid.NewGenerator(ulid.WithClock(m.now))
		m.ids = func() string {
			id, _ := gen.NewPrefixed("ses") // the prefix is valid: no error
			return id
		}
	}
	return m, nil
}

// clock returns the current time without a monotonic reading.
func (m *Manager) clock() time.Time { return m.now().Round(0) }

// emit calls the audit hook, if any.
func (m *Manager) emit(ctx context.Context, e Event) {
	if m.audit != nil {
		m.audit(ctx, e)
	}
}

// random returns secretLen bytes from the manager's random source.
func (m *Manager) random() ([]byte, error) {
	b := make([]byte, secretLen)
	if _, err := io.ReadFull(m.rand, b); err != nil {
		return nil, fmt.Errorf("session: read random: %w", err)
	}
	return b, nil
}

// Create starts a session for in.UserID and returns its token and the
// stored session. Send the token to the browser in a cookie (see
// [Cookie.New]) and nowhere else; only its digest is stored.
//
// Create a session only after the user has authenticated, and always a
// new one: never reuse a token from before sign-in.
//
// It returns an error wrapping [ErrInvalidInput] for an empty
// in.UserID, [ErrScopeUnsupported] for a non-empty in.Scope when the
// store does not implement [ScopeStore] (it would drop the scope), and
// the store's or the random source's error wrapped. To
// create the session in a SQL transaction of your own, use
// [Manager.CreateTx].
func (m *Manager) Create(ctx context.Context, in CreateInput) (string, Session, error) {
	return m.create(ctx, in, m.direct())
}

// create is [Manager.Create] over o.
func (m *Manager) create(ctx context.Context, in CreateInput, o ops) (string, Session, error) {
	if in.UserID == "" {
		return "", Session{}, fmt.Errorf("%w: empty user ID", ErrInvalidInput)
	}
	if err := m.checkScope(in.Scope); err != nil {
		return "", Session{}, err
	}
	now := m.clock()
	s := Session{
		ID:         m.ids(),
		UserID:     in.UserID,
		Method:     in.Method,
		Provider:   in.Provider,
		Scope:      in.Scope,
		AuthAt:     now,
		Limited:    in.Limited,
		CreatedAt:  now,
		LastSeenAt: now,
		ExpiresAt:  now.Add(m.absolute),
		IP:         in.IP,
		UserAgent:  truncateUA(in.UserAgent),
		Data:       maps.Clone(in.Data),
	}
	if in.MFA {
		s.MFAAt = now
	}
	token, s, _, err := m.store(ctx, s, o)
	if err != nil {
		return "", Session{}, err
	}
	m.emit(ctx, Event{Type: EventCreated, At: now, SessionID: s.ID, UserID: s.UserID})
	return token, s, nil
}

// checkScope returns [ErrScopeUnsupported] for a non-empty scope the
// store would silently drop: a rule keyed on [Session.Scope] must never
// see an empty one by accident.
func (m *Manager) checkScope(scope string) error {
	if scope == "" {
		return nil
	}
	if _, ok := m.st.(ScopeStore); !ok {
		return ErrScopeUnsupported
	}
	return nil
}

// stored is what [Manager.store] asked the store to write. Its digest is
// nil until then, and set also when the write failed: it may have taken
// effect all the same.
type stored struct {
	digest, secret []byte
}

// store makes a token and CSRF secret for s and stores it.
func (m *Manager) store(ctx context.Context, s Session, o ops) (token string, _ Session, w stored, _ error) {
	raw, err := m.random()
	if err != nil {
		return "", Session{}, w, err
	}
	secret, err := m.random()
	if err != nil {
		return "", Session{}, w, err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	digest, err := m.hasher.Digest(token)
	if err != nil {
		return "", Session{}, w, fmt.Errorf("session: digest: %w", err)
	}
	w = stored{digest: digest, secret: secret}
	// The generation is read before the write, as check does before a
	// lookup: a revocation that lands during the write must make
	// [Manager.Watch] signal, not be hidden by a later snapshot.
	gen := m.revs.Generation()
	if err := o.create(ctx, s.Clone(), digest, secret); err != nil {
		return "", Session{}, w, fmt.Errorf("session: create: %w", err)
	}
	s.csrf = secret
	s.gen = gen
	return token, s, w, nil
}

// discard revokes the replacement session of a rotation that did not go
// through. It runs even when ctx is canceled, which may be why the
// rotation failed. A session that is not stored or already revoked is
// not an error.
func (m *Manager) discard(ctx context.Context, digest []byte, at time.Time, o ops) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discardTimeout)
	defer cancel()
	err := o.revoke(ctx, digest, reasonAbandoned, at)
	if err == nil || errors.Is(err, ErrRevoked) || errors.Is(err, ErrNotFound) {
		return nil
	}
	return fmt.Errorf("session: discard new session: %w", err)
}

// discardDuplicate is discard after Create reported [ErrDuplicate]. A
// store that retries a write whose reply was lost reports that for this
// call's own session. The session under the digest is revoked only when
// it has the CSRF secret made for this write, so that nobody else's is.
func (m *Manager) discardDuplicate(ctx context.Context, w stored, at time.Time, o ops) error {
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), discardTimeout)
	defer cancel()
	_, secret, err := o.byDigest(lookup, w.digest)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("session: discard new session: %w", err)
	}
	if !hmac.Equal(secret, w.secret) {
		return nil
	}
	return m.discard(ctx, w.digest, at, o)
}

// Authenticate returns the session of token and records its use (at
// most once per touch interval). Use it once per request; the
// middleware does.
//
// It returns [ErrUnauthorized], unwrapped, when the token is malformed,
// unknown, revoked, idle for too long or past its absolute lifetime;
// the cause goes to the audit hook. Store errors are returned wrapped:
// they mean "could not check", not "refused", so answer them with a
// server error rather than signing the user out. A failed touch does
// not fail the call; it goes to the audit hook as [EventTouchFailed].
func (m *Manager) Authenticate(ctx context.Context, token string) (Session, error) {
	return m.authenticate(ctx, token, m.st.ByDigest, nil)
}

// authenticate is [Manager.Authenticate] looking the session up with
// byDigest, with an optional extra check that runs after the session is
// validated and before it is touched, so that a refused request does not
// extend the session.
func (m *Manager) authenticate(ctx context.Context, token string, byDigest func(context.Context, []byte) (Session, []byte, error), verify func(Session) error) (Session, error) {
	s, digest, err := m.check(ctx, token, byDigest)
	if err != nil {
		return Session{}, err
	}
	if verify != nil {
		if err := verify(s); err != nil {
			return Session{}, err
		}
	}
	now := m.clock()
	if now.Sub(s.LastSeenAt) >= m.touchEvery {
		if err := m.st.Touch(ctx, digest, now); err != nil {
			m.emit(ctx, Event{Type: EventTouchFailed, At: now, SessionID: s.ID, UserID: s.UserID, Err: err})
		} else {
			s.LastSeenAt = now
		}
	}
	return s, nil
}

// Validate is [Manager.Authenticate] without recording the use: it
// checks that the session is still valid. Use it to re-check a session
// during a long-lived response, such as a server-sent event stream, so
// that an open tab does not keep the session alive by itself.
func (m *Manager) Validate(ctx context.Context, token string) (Session, error) {
	s, _, err := m.check(ctx, token, m.st.ByDigest)
	return s, err
}

// check looks token up and applies every rule except touching. It
// returns the session and the digest it was found under.
func (m *Manager) check(ctx context.Context, token string, byDigest func(context.Context, []byte) (Session, []byte, error)) (Session, []byte, error) {
	gen := m.revs.Generation() // before the lookup: see Revocations.Watch
	if !validToken(token) {
		m.reject(ctx, ReasonMalformed, nil)
		return Session{}, nil, ErrUnauthorized
	}
	digests, err := m.hasher.Digests(token)
	if err != nil {
		return Session{}, nil, fmt.Errorf("session: digest: %w", err)
	}
	for _, d := range digests {
		s, secret, err := byDigest(ctx, d)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return Session{}, nil, fmt.Errorf("session: lookup: %w", err)
		}
		if err := m.accept(ctx, &s); err != nil {
			return Session{}, nil, err
		}
		s.csrf, s.gen = secret, gen
		return s, d, nil
	}
	m.reject(ctx, ReasonUnknown, nil)
	return Session{}, nil, ErrUnauthorized
}

// accept applies the built-in rules and the function of [WithCheck] to
// s. It returns [ErrUnauthorized] for a refused session.
func (m *Manager) accept(ctx context.Context, s *Session) error {
	if r := m.refusal(s); r != "" {
		m.reject(ctx, r, s)
		return ErrUnauthorized
	}
	if m.verify != nil {
		if err := m.verify(ctx, s.Clone()); err != nil {
			if errors.Is(err, ErrUnauthorized) {
				m.reject(ctx, ReasonCheck, s)
				return ErrUnauthorized
			}
			return fmt.Errorf("session: check: %w", err)
		}
	}
	return nil
}

// refusal returns why s must be refused now, or "".
func (m *Manager) refusal(s *Session) Reason {
	now := m.clock()
	switch {
	case !s.RevokedAt.IsZero():
		return ReasonRevoked
	case !now.Before(s.ExpiresAt):
		return ReasonExpired
	case !now.Before(s.LastSeenAt.Add(m.idle)):
		return ReasonIdle
	}
	return ""
}

// reject reports a refused token to the audit hook.
func (m *Manager) reject(ctx context.Context, r Reason, s *Session) {
	e := Event{Type: EventRejected, Reason: r, At: m.clock()}
	if s != nil {
		e.SessionID, e.UserID = s.ID, s.UserID
	}
	m.emit(ctx, e)
}

// Deadline returns when s will be refused if it is not used again: the
// earlier of the idle timeout and the absolute lifetime.
func (m *Manager) Deadline(s Session) time.Time {
	idle := s.LastSeenAt.Add(m.idle)
	if idle.Before(s.ExpiresAt) {
		return idle
	}
	return s.ExpiresAt
}

// Rotate replaces the session of token with a new one and revokes the
// old one with [ReasonRotated]. Rotate whenever the session's privilege
// changes (a limited session's second factor passed, a role change),
// so that a token an attacker planted or saw before the change is
// worthless after it. The new session has a new token, ID and CSRF
// secret; send the new token in a new cookie. To only confirm the
// password or second factor of a session that stays what it was, see
// [Manager.Reauthenticate].
//
// The new session keeps the old one's values except where in changes
// them, and keeps its absolute lifetime unless in.Reauthenticated.
//
// The new session is stored first and the old one revoked after it, so
// that a [Manager.RevokeUser] (of all sessions) or [Manager.RevokeScope]
// running at the same time ends one or both: it either finds the new
// session, or ends the old one first, which Rotate notices and then
// revokes the new one too. See [Manager.RevokeUser] for the limits of
// that with a kept session, and with a database that can miss rows
// inserted while it revokes. When several calls rotate the same token at
// once at most one wins; the others get [ErrUnauthorized].
//
// [Manager.Revoke] and [Manager.RevokeID] of the old session stop a
// rotation only when they revoke it before Rotate does. After that they
// change nothing and return no error ([Manager.RevokeIDReport] returns
// false), and the new session stays live: end it by its own ID, or with
// [Manager.RevokeUser].
//
// The returned token is only ever that of a stored session whose
// predecessor this call revoked; on error there is none. A refused or
// failed call revokes the session it stored, also when ctx is canceled
// (bounded to 5 seconds). After a store error the old session stays as it
// was: the user is still signed in and can try again. If what made you
// rotate is stored on the account and not in the session, such as a new
// password or role, the old token now carries that change, and so does a
// stolen copy of it: end the user's sessions with [Manager.RevokeUser]
// when Rotate fails, with a context that is not canceled. If revoking the old session failed after the database had
// applied it (a lost reply), both are revoked and the user has to sign in
// again. If the new session cannot be revoked either, or the process
// stops in between, it stays stored until [Manager.Purge] removes it as
// idle: [Manager.List] may show it, but nobody has its token. For the
// same moment List may show both sessions during a successful rotation.
//
// It returns [ErrUnauthorized] like [Manager.Validate],
// [ErrScopeUnsupported] for a non-empty in.Scope when the store does not
// implement [ScopeStore] (checked before anything is written), and store
// errors wrapped. To rotate in a SQL transaction of your own, use
// [Manager.RotateTx].
func (m *Manager) Rotate(ctx context.Context, token string, in RotateInput) (string, Session, error) {
	return m.rotate(ctx, token, in, m.direct())
}

// rotate is [Manager.Rotate] over o.
func (m *Manager) rotate(ctx context.Context, token string, in RotateInput, o ops) (string, Session, error) {
	old, digest, err := m.check(ctx, token, o.byDigest)
	if err != nil {
		return "", Session{}, err
	}
	now := m.clock()
	s := old.Clone()
	s.csrf = nil
	s.ID = m.ids()
	s.CreatedAt, s.LastSeenAt = now, now
	if in.Reauthenticated {
		s.AuthAt = now
		s.ExpiresAt = now.Add(m.absolute)
	}
	if in.MFA {
		s.MFAAt = now
		s.Limited = false
	}
	if in.Method != "" {
		s.Method = in.Method
	}
	if in.Provider != "" {
		s.Provider = in.Provider
	}
	if in.Scope != "" {
		s.Scope = in.Scope
	}
	if in.IP != "" {
		s.IP = in.IP
	}
	if in.UserAgent != "" {
		s.UserAgent = truncateUA(in.UserAgent)
	}
	if in.Data != nil {
		s.Data = maps.Clone(in.Data)
	}
	if err := m.checkScope(in.Scope); err != nil {
		return "", Session{}, err
	}
	// Store first, then revoke: a revocation of all the user's sessions
	// between the two ends the old one, which the revoke below reports.
	newToken, s, written, err := m.store(ctx, s, o)
	if err != nil {
		switch {
		case errors.Is(err, ErrDuplicate):
			err = errors.Join(err, m.discardDuplicate(ctx, written, now, o))
		case written.digest != nil:
			err = errors.Join(err, m.discard(ctx, written.digest, now, o))
		}
		return "", Session{}, err
	}
	if err := o.revoke(ctx, digest, ReasonRotated, now); err != nil {
		discardErr := m.discard(ctx, written.digest, now, o)
		if errors.Is(err, ErrRevoked) || errors.Is(err, ErrNotFound) {
			// A concurrent call revoked or rotated the token first.
			m.emit(ctx, Event{Type: EventRejected, Reason: ReasonRevoked, At: m.clock(), SessionID: old.ID, UserID: old.UserID, Err: discardErr})
			return "", Session{}, ErrUnauthorized
		}
		return "", Session{}, errors.Join(fmt.Errorf("session: revoke: %w", err), discardErr)
	}
	o.after(func() {
		m.notify(Revocation{SessionID: old.ID})
		m.emit(context.WithoutCancel(ctx), Event{Type: EventRotated, At: now, SessionID: s.ID, UserID: s.UserID, PreviousID: old.ID})
	})
	return newToken, s, nil
}

// Revoke ends the session of token, for signing out. reason is stored
// with it; empty means [ReasonLogout]. A malformed, unknown or already
// revoked token is not an error, so signing out twice is harmless. It
// returns store errors wrapped. Streams watching the session are
// signaled (see [WithRevocations]).
func (m *Manager) Revoke(ctx context.Context, token, reason string) error {
	return m.revokeToken(ctx, token, reason, m.direct())
}

// revokeToken is [Manager.Revoke] over o.
func (m *Manager) revokeToken(ctx context.Context, token, reason string, o ops) error {
	if reason == "" {
		reason = ReasonLogout
	}
	if !validToken(token) {
		return nil
	}
	digests, err := m.hasher.Digests(token)
	if err != nil {
		return fmt.Errorf("session: digest: %w", err)
	}
	for _, d := range digests {
		s, _, err := o.byDigest(ctx, d)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("session: lookup: %w", err)
		}
		if !s.RevokedAt.IsZero() {
			return nil
		}
		now := m.clock()
		err = o.revoke(ctx, d, reason, now)
		if errors.Is(err, ErrRevoked) || errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("session: revoke: %w", err)
		}
		o.after(func() {
			m.notify(Revocation{SessionID: s.ID})
			m.emit(context.WithoutCancel(ctx), Event{Type: EventRevoked, At: now, SessionID: s.ID, UserID: s.UserID, Detail: reason})
		})
		return nil
	}
	return nil
}

// RevokeID ends the session with the given ID if it belongs to userID,
// for a "sign out this device" button on a list of sessions. Pass the
// signed-in user's ID, never one taken from the request. reason empty
// means [ReasonLogout]. It returns an error wrapping [ErrNotFound] when
// userID has no session with that ID, and other store errors wrapped.
// Streams watching the session are signaled.
//
// A session already revoked is not an error, and RevokeID signals and
// audits it again. Use [Manager.RevokeIDReport] to learn whether the
// call ended anything.
func (m *Manager) RevokeID(ctx context.Context, userID, id, reason string) error {
	return m.revokeID(ctx, userID, id, reason, m.direct())
}

// revokeID is [Manager.RevokeID] over o.
func (m *Manager) revokeID(ctx context.Context, userID, id, reason string, o ops) error {
	_, err := m.endID(ctx, userID, id, reason, o.after,
		func(ctx context.Context, userID, id, reason string, at time.Time) (bool, error) {
			// The store does not say, so signal and audit every time.
			return true, o.revokeID(ctx, userID, id, reason, at)
		})
	return err
}

// RevokeIDReport is [Manager.RevokeID] that also reports whether this
// call revoked the session, for answering 404 or recording a sign-out
// once. It returns false and nil for a session that was already revoked,
// which includes one replaced by [Manager.Rotate]; streams are not
// signaled and the audit hook does not run then. Of several concurrent
// calls exactly one gets true.
//
// True means that no earlier call had revoked the session, not that it
// was still usable: a session past its idle timeout or absolute lifetime
// that nothing has revoked or purged yet is revoked now and reports true.
//
// It returns an error wrapping [ErrNotFound] when userID has no session
// with that ID, [ErrReportUnsupported] when the store does not implement
// [ReportStore], and other store errors wrapped.
func (m *Manager) RevokeIDReport(ctx context.Context, userID, id, reason string) (bool, error) {
	rs, ok := m.st.(ReportStore)
	if !ok {
		return false, ErrReportUnsupported
	}
	return m.endID(ctx, userID, id, reason, m.direct().after, rs.RevokeIDReport)
}

// endID revokes a session by ID with revoke and, when that reports it
// revoked one, signals and audits through after.
func (m *Manager) endID(ctx context.Context, userID, id, reason string, after func(func()), revoke func(context.Context, string, string, string, time.Time) (bool, error)) (bool, error) {
	if reason == "" {
		reason = ReasonLogout
	}
	now := m.clock()
	revoked, err := revoke(ctx, userID, id, reason, now)
	if err != nil {
		return false, fmt.Errorf("session: revoke %s: %w", id, err)
	}
	if !revoked {
		return false, nil
	}
	after(func() {
		m.notify(Revocation{SessionID: id})
		m.emit(context.WithoutCancel(ctx), Event{Type: EventRevoked, At: now, SessionID: id, UserID: userID, Detail: reason})
	})
	return true, nil
}

// RevokeUser ends every session of userID except the one with ID
// exceptID (none when empty), and returns how many it ended. Use it
// after a password change or when an account is disabled, with
// exceptID set to the current session to keep the user signed in where
// they made the change. It returns store errors wrapped. Streams of the
// user are signaled, the kept session's too: it re-checks and stays.
//
// The store is asked twice. A store that revokes with one statement can
// miss a session inserted while the statement runs, by a
// [Manager.Rotate] that revoked the old session before the statement
// reached it; the second call finds it. The count is the total, so it
// can include such a replacement. If only the second call fails, the
// error comes with the count of the first: call again. A session rotated
// once while each of the two statements runs is still missed; the storage
// guide says which databases that concerns.
//
// A rotation of the kept session at the same time can leave the user with
// no session: the replacement has another ID, so it is ended, and Rotate
// may still return its token without an error. The next request with it
// gets [ErrUnauthorized] and the user signs in again.
func (m *Manager) RevokeUser(ctx context.Context, userID, exceptID, reason string) (int64, error) {
	return m.revokeUser(ctx, userID, exceptID, reason, m.direct())
}

// revokeUser is [Manager.RevokeUser] over o.
func (m *Manager) revokeUser(ctx context.Context, userID, exceptID, reason string, o ops) (int64, error) {
	if reason == "" {
		reason = ReasonLogout
	}
	now := m.clock()
	n, ran, err := revokeTwice(func() (int64, error) {
		return o.revokeUser(ctx, userID, exceptID, reason, now)
	})
	if err != nil {
		err = fmt.Errorf("session: revoke user: %w", err)
	}
	if ran {
		o.after(func() {
			m.notify(Revocation{UserID: userID})
			m.emit(context.WithoutCancel(ctx), Event{Type: EventRevokedUser, At: now, SessionID: exceptID, UserID: userID, Detail: reason, Count: n, Err: err})
		})
	}
	return n, err
}

// revokeTwice runs a revocation of many sessions two times, the second
// for sessions inserted while the first ran (see [Manager.RevokeUser]).
// It returns the total, and whether the first call succeeded.
func revokeTwice(revoke func() (int64, error)) (n int64, ran bool, _ error) {
	n, err := revoke()
	if err != nil {
		return 0, false, err
	}
	more, err := revoke()
	if err != nil {
		return n, true, err
	}
	return n + more, true, nil
}

// RevokeScope ends every session whose [Session.Scope] is scope, such
// as all the sessions of one link or one signing-key generation, and
// returns how many it ended. reason empty means [ReasonLogout]. Streams
// whose session has that scope are signaled. It returns
// [ErrScopeUnsupported] when the store does not implement [ScopeStore],
// an error wrapping [ErrInvalidInput] for an empty scope, and store
// errors wrapped. Like [Manager.RevokeUser] it asks the store twice.
func (m *Manager) RevokeScope(ctx context.Context, scope, reason string) (int64, error) {
	ss, ok := m.st.(ScopeStore)
	if !ok {
		return 0, ErrScopeUnsupported
	}
	if scope == "" {
		return 0, fmt.Errorf("%w: empty scope", ErrInvalidInput)
	}
	if reason == "" {
		reason = ReasonLogout
	}
	now := m.clock()
	n, ran, err := revokeTwice(func() (int64, error) {
		return ss.RevokeScope(ctx, scope, reason, now)
	})
	if err != nil {
		err = fmt.Errorf("session: revoke scope: %w", err)
	}
	if ran {
		m.notify(Revocation{Scope: scope})
		m.emit(context.WithoutCancel(ctx), Event{Type: EventRevokedScope, At: now, Scope: scope, Detail: reason, Count: n, Err: err})
	}
	return n, err
}

// List returns the active sessions of userID (not revoked, idle or
// expired), oldest first, for a "where you are signed in" page. It
// returns store errors wrapped.
func (m *Manager) List(ctx context.Context, userID string) ([]Session, error) {
	all, err := m.st.List(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("session: list: %w", err)
	}
	out := make([]Session, 0, len(all))
	for i := range all {
		if m.refusal(&all[i]) == "" {
			out = append(out, all[i])
		}
	}
	return out, nil
}

// Purge deletes sessions that can no longer be used: revoked, idle or
// past their absolute lifetime. With [WithRetention] it deletes them
// only once they have been so for the retention period. Run it
// periodically. It returns how many it deleted, and store errors
// wrapped.
func (m *Manager) Purge(ctx context.Context) (int64, error) {
	now := m.clock()
	var (
		n   int64
		err error
	)
	if rs, ok := m.st.(RetentionStore); ok && m.retention > 0 {
		kept := now.Add(-m.retention)
		n, err = rs.PurgeRetained(ctx, kept, kept, kept.Add(-m.idle))
	} else {
		n, err = m.st.Purge(ctx, now, now.Add(-m.idle))
	}
	if err != nil {
		return 0, fmt.Errorf("session: purge: %w", err)
	}
	m.emit(ctx, Event{Type: EventPurged, At: now, Count: n})
	return n, nil
}

// RequireRecent checks that s is recent enough for a sensitive action,
// such as changing a password or reading a recovery code. It returns
// [ErrReauthRequired] when s.AuthAt is older than the reauthentication
// window; with needMFA, [ErrMFARequired] when s.MFAAt is zero or older
// than the window. A limited session always fails: with needMFA as
// [ErrMFARequired], otherwise as [ErrReauthRequired].
//
// On failure, ask the user to authenticate again and call
// [Manager.Reauthenticate], which keeps the token, or [Manager.Rotate]
// when the session's privilege changes too, as for a limited session
// whose second factor was just passed.
func (m *Manager) RequireRecent(s Session, needMFA bool) error {
	now := m.clock()
	recent := func(t time.Time) bool { return !t.IsZero() && !t.After(now) && now.Sub(t) <= m.reauth }
	switch {
	case s.Limited && needMFA:
		return ErrMFARequired
	case s.Limited || !recent(s.AuthAt):
		return ErrReauthRequired
	case needMFA && !recent(s.MFAAt):
		return ErrMFARequired
	}
	return nil
}

// CSRFToken returns the CSRF token of s: an HMAC of the session ID
// under the session's own secret. Put it in pages and have scripts send
// it back in the CSRF header (see [MiddlewareConfig.CSRFHeader]). It is
// the same for the whole life of the session and changes on rotation.
// It returns "" for a session the manager did not return (such as one
// from [Manager.List]), which has no secret.
func (m *Manager) CSRFToken(s Session) string {
	if len(s.csrf) == 0 {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(digestHMAC(s.csrf, m.csrfDomain, s.ID))
}

// VerifyCSRF reports whether token is the CSRF token of s. The
// comparison takes the same time wherever the token differs. It is
// false for a session without a secret.
func (m *Manager) VerifyCSRF(s Session, token string) bool {
	want := m.CSRFToken(s)
	if want == "" || len(token) != CSRFTokenLen {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(token)) == 1
}

// digestHMAC returns HMAC-SHA-256 under key of the domain and msg.
func digestHMAC(key []byte, domain, msg string) []byte {
	return digestSum(hmac.New(sha256.New, key), domain, msg)
}

// validToken reports whether token has the shape of a session token:
// TokenLen characters of the base64url alphabet.
func validToken(token string) bool {
	if len(token) != TokenLen {
		return false
	}
	for i := range len(token) {
		if !base64URLChar(token[i]) {
			return false
		}
	}
	return true
}

// base64URLChar reports whether c is in the base64url alphabet.
func base64URLChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '-', c == '_':
		return true
	}
	return false
}

// truncateUA cuts ua to MaxUserAgentLen bytes at a character boundary.
func truncateUA(ua string) string {
	if len(ua) <= MaxUserAgentLen {
		return ua
	}
	ua = ua[:MaxUserAgentLen]
	for len(ua) > 0 {
		r, size := utf8.DecodeLastRuneInString(ua)
		if r != utf8.RuneError || size > 1 {
			break
		}
		ua = ua[:len(ua)-1]
	}
	return ua
}

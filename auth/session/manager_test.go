package session_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

func TestNewManagerOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		st   session.Store
		opts []session.Option
		ok   bool
	}{
		{"defaults", session.NewMemoryStore(), nil, true},
		{"nil store", nil, nil, false},
		{"zero idle", session.NewMemoryStore(), []session.Option{session.WithIdle(0)}, false},
		{"negative absolute", session.NewMemoryStore(), []session.Option{session.WithAbsolute(-time.Hour)}, false},
		{"zero reauth", session.NewMemoryStore(), []session.Option{session.WithReauthWindow(0)}, false},
		{"idle beyond absolute", session.NewMemoryStore(), []session.Option{session.WithIdle(2 * time.Hour), session.WithAbsolute(time.Hour)}, false},
		{"idle equals absolute", session.NewMemoryStore(), []session.Option{session.WithIdle(time.Hour), session.WithAbsolute(time.Hour)}, true},
		{"touch not below idle", session.NewMemoryStore(), []session.Option{session.WithIdle(time.Minute), session.WithTouchEvery(time.Minute)}, false},
		{"touch zero", session.NewMemoryStore(), []session.Option{session.WithTouchEvery(-time.Second)}, true},
		{"nil options keep defaults", session.NewMemoryStore(), []session.Option{session.WithClock(nil), session.WithRand(nil), session.WithIDFunc(nil), session.WithHasher(nil)}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, err := session.NewManager(c.st, c.opts...)
			if c.ok != (err == nil) || c.ok != (m != nil) {
				t.Fatalf("NewManager = %v, %v; want ok %v", m, err, c.ok)
			}
			if !c.ok && !errors.Is(err, session.ErrInvalidOption) {
				t.Errorf("error %v does not wrap ErrInvalidOption", err)
			}
		})
	}
}

func TestCreate(t *testing.T) {
	t.Parallel()
	e := newEnv(t, session.WithIDFunc(func() string { return "ses1" }))
	ua := strings.Repeat("a", session.MaxUserAgentLen-1) + "é" // the 2-byte rune crosses the limit
	data := map[string]string{"tenant": "t1"}
	tok, s, err := e.m.Create(t.Context(), session.CreateInput{
		UserID: "alice", Method: "oidc", Provider: "https://idp.example.com", MFA: true,
		IP: "192.0.2.1", UserAgent: ua, Data: data,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	data["tenant"] = "changed"
	if len(tok) != session.TokenLen {
		t.Errorf("token length %d, want %d", len(tok), session.TokenLen)
	}
	want := session.Session{
		ID: "ses1", UserID: "alice", Method: "oidc", Provider: "https://idp.example.com",
		AuthAt: t0, MFAAt: t0, CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(session.DefaultAbsolute),
		IP: "192.0.2.1", UserAgent: strings.Repeat("a", session.MaxUserAgentLen-1),
		Data: map[string]string{"tenant": "t1"},
	}
	if !sameSession(s, want) {
		t.Errorf("Create session\n got %+v\nwant %+v", s, want)
	}
	if got := e.audit.last(); got.Type != session.EventCreated || got.SessionID != "ses1" || got.UserID != "alice" {
		t.Errorf("audit event = %+v", got)
	}
	if _, _, err := e.m.Create(t.Context(), session.CreateInput{}); !errors.Is(err, session.ErrInvalidInput) {
		t.Errorf("Create without user = %v, want ErrInvalidInput", err)
	}
	// A duplicate ID is reported by the store.
	if _, _, err := e.m.Create(t.Context(), session.CreateInput{UserID: "bob"}); !errors.Is(err, session.ErrDuplicate) {
		t.Errorf("Create with a repeated ID = %v, want ErrDuplicate", err)
	}
}

func TestCreateDefaultIDs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, a := e.create(t, session.CreateInput{})
	_, b := e.create(t, session.CreateInput{})
	re := regexp.MustCompile("^ses_[0-9a-z]{26}$")
	if !re.MatchString(a.ID) || !re.MatchString(b.ID) || a.ID >= b.ID {
		t.Errorf("IDs %q, %q: want increasing ses_ + lowercase ULIDs", a.ID, b.ID)
	}
}

// TestLifetimes walks a session through idle and absolute expiry and
// touch throttling with a fake clock.
func TestLifetimes(t *testing.T) {
	t.Parallel()
	type step struct {
		advance  time.Duration
		validate bool // Validate instead of Authenticate
		ok       bool
		reason   session.Reason
		lastSeen time.Duration // expected LastSeenAt - t0 when ok
	}
	cases := []struct {
		name  string
		steps []step
	}{
		{"idle edge", []step{
			{advance: 30*time.Minute - time.Nanosecond, ok: true, lastSeen: 30*time.Minute - time.Nanosecond},
			{advance: 30 * time.Minute, ok: false, reason: session.ReasonIdle},
		}},
		{"exactly idle", []step{{advance: 30 * time.Minute, ok: false, reason: session.ReasonIdle}}},
		{"touch throttled", []step{
			{advance: 59 * time.Second, ok: true, lastSeen: 0},
			{advance: time.Second, ok: true, lastSeen: time.Minute},
			{advance: 30 * time.Second, ok: true, lastSeen: time.Minute},
		}},
		{"validate does not touch", []step{
			{advance: 20 * time.Minute, validate: true, ok: true, lastSeen: 0},
			{advance: 10 * time.Minute, validate: true, ok: false, reason: session.ReasonIdle},
		}},
		{"absolute edge", func() []step {
			var s []step
			for i := 1; i < 12*4; i++ { // every 15 minutes until 12 h
				s = append(s, step{advance: 15 * time.Minute, ok: true, lastSeen: time.Duration(i) * 15 * time.Minute})
			}
			s = append(s, step{advance: 15*time.Minute - time.Nanosecond, ok: true, lastSeen: 12*time.Hour - time.Nanosecond},
				step{advance: time.Nanosecond, ok: false, reason: session.ReasonExpired})
			return s
		}()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tok, _ := e.create(t, session.CreateInput{})
			for i, st := range c.steps {
				e.clock.Advance(st.advance)
				check := e.m.Authenticate
				if st.validate {
					check = e.m.Validate
				}
				s, err := check(t.Context(), tok)
				if !st.ok {
					if err != session.ErrUnauthorized { //nolint:errorlint // must be the unwrapped sentinel
						t.Fatalf("step %d: err = %v, want ErrUnauthorized unwrapped", i, err)
					}
					if got := e.audit.last(); got.Type != session.EventRejected || got.Reason != st.reason || got.SessionID == "" {
						t.Fatalf("step %d: audit = %+v, want rejected %s", i, got, st.reason)
					}
					return
				}
				if err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				if want := t0.Add(st.lastSeen); !s.LastSeenAt.Equal(want) {
					t.Fatalf("step %d: LastSeenAt %v, want %v", i, s.LastSeenAt, want)
				}
				stored, err := e.m.Validate(t.Context(), tok)
				if err != nil || !stored.LastSeenAt.Equal(s.LastSeenAt) {
					t.Fatalf("step %d: stored LastSeenAt %v (%v), want %v", i, stored.LastSeenAt, err, s.LastSeenAt)
				}
			}
		})
	}
}

func TestTouchEveryZero(t *testing.T) {
	t.Parallel()
	e := newEnv(t, session.WithTouchEvery(0))
	tok, _ := e.create(t, session.CreateInput{})
	e.clock.Advance(time.Second)
	s, err := e.m.Authenticate(t.Context(), tok)
	if err != nil || !s.LastSeenAt.Equal(t0.Add(time.Second)) {
		t.Errorf("Authenticate = %v, %v; want touched at +1s", s.LastSeenAt, err)
	}
}

func TestRejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, _ := e.create(t, session.CreateInput{})
	cases := []struct {
		name   string
		token  string
		reason session.Reason
	}{
		{"empty", "", session.ReasonMalformed},
		{"short", tok[:42], session.ReasonMalformed},
		{"long", tok + "A", session.ReasonMalformed},
		{"bad alphabet", "+" + tok[1:], session.ReasonMalformed},
		{"padding", tok[:42] + "=", session.ReasonMalformed},
		{"unknown", strings.Repeat("A", session.TokenLen), session.ReasonUnknown},
	}
	for _, c := range cases {
		_, err := e.m.Authenticate(t.Context(), c.token)
		if err != session.ErrUnauthorized { //nolint:errorlint // must be the unwrapped sentinel
			t.Errorf("%s: err = %v, want ErrUnauthorized", c.name, err)
		}
		if got := e.audit.last(); got.Type != session.EventRejected || got.Reason != c.reason || got.SessionID != "" || got.UserID != "" {
			t.Errorf("%s: audit = %+v, want rejected %s without IDs", c.name, got, c.reason)
		}
	}
	if err := e.m.Revoke(t.Context(), tok, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Validate(t.Context(), tok); err != session.ErrUnauthorized { //nolint:errorlint // must be the unwrapped sentinel
		t.Errorf("revoked: err = %v", err)
	}
	if got := e.audit.last(); got.Reason != session.ReasonRevoked {
		t.Errorf("revoked: audit = %+v", got)
	}
}

func TestRotate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, old := e.create(t, session.CreateInput{Method: "password", Limited: true, IP: "192.0.2.1", UserAgent: "A", Data: map[string]string{"k": "v"}})
	oldCSRF := e.m.CSRFToken(old)
	e.clock.Advance(10 * time.Minute)

	newTok, s, err := e.m.Rotate(t.Context(), tok, session.RotateInput{MFA: true, IP: "192.0.2.2"})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	now := t0.Add(10 * time.Minute)
	switch {
	case newTok == tok || s.ID == old.ID:
		t.Error("Rotate kept the token or the ID")
	case s.Limited || !s.MFAAt.Equal(now):
		t.Errorf("MFA rotation: Limited %v, MFAAt %v", s.Limited, s.MFAAt)
	case !s.AuthAt.Equal(t0) || !s.ExpiresAt.Equal(old.ExpiresAt):
		t.Errorf("rotation without reauth changed AuthAt %v or ExpiresAt %v", s.AuthAt, s.ExpiresAt)
	case s.IP != "192.0.2.2" || s.UserAgent != "A" || s.Method != "password" || s.Data["k"] != "v":
		t.Errorf("rotation fields: %+v", s)
	case !s.CreatedAt.Equal(now) || !s.LastSeenAt.Equal(now):
		t.Errorf("CreatedAt %v, LastSeenAt %v; want %v", s.CreatedAt, s.LastSeenAt, now)
	case e.m.CSRFToken(s) == oldCSRF || e.m.CSRFToken(s) == "":
		t.Error("rotation kept the CSRF token")
	}
	if got := e.audit.last(); got.Type != session.EventRotated || got.PreviousID != old.ID || got.SessionID != s.ID {
		t.Errorf("audit = %+v", got)
	}
	if _, err := e.m.Validate(t.Context(), tok); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("old token after Rotate: %v, want refused", err)
	}
	if _, err := e.m.Validate(t.Context(), newTok); err != nil {
		t.Errorf("new token: %v", err)
	}
	if _, _, err := e.m.Rotate(t.Context(), tok, session.RotateInput{}); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("Rotate of the old token = %v, want ErrUnauthorized", err)
	}

	e.clock.Advance(20 * time.Minute)
	_, s2, err := e.m.Rotate(t.Context(), newTok, session.RotateInput{
		Reauthenticated: true, Method: "oidc", Provider: "p", UserAgent: "B", Data: map[string]string{},
	})
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	now = now.Add(20 * time.Minute)
	if !s2.AuthAt.Equal(now) || !s2.ExpiresAt.Equal(now.Add(session.DefaultAbsolute)) || s2.Method != "oidc" ||
		s2.Provider != "p" || s2.UserAgent != "B" || len(s2.Data) != 0 || !s2.MFAAt.Equal(t0.Add(10*time.Minute)) {
		t.Errorf("reauth rotation: %+v", s2)
	}
}

func TestRevoke(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tok, s := e.create(t, session.CreateInput{})
	if err := e.m.Revoke(ctx, tok, ""); err != nil {
		t.Fatal(err)
	}
	if got := e.audit.last(); got.Type != session.EventRevoked || got.Detail != session.ReasonLogout || got.SessionID != s.ID {
		t.Errorf("audit = %+v", got)
	}
	n := len(e.audit.events)
	for _, tk := range []string{tok, "", "garbage", strings.Repeat("B", session.TokenLen)} {
		if err := e.m.Revoke(ctx, tk, "again"); err != nil {
			t.Errorf("Revoke(%q) = %v, want nil", tk, err)
		}
	}
	if len(e.audit.events) != n {
		t.Error("repeated or invalid revocations were audited")
	}
}

func TestRevokeIDAndUser(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	tokA, a := e.create(t, session.CreateInput{})
	tokB, b := e.create(t, session.CreateInput{})
	tokC, _ := e.create(t, session.CreateInput{})
	tokBob, _ := e.create(t, session.CreateInput{UserID: "bob"})

	if err := e.m.RevokeID(ctx, "bob", a.ID, ""); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("RevokeID of another user's session = %v, want ErrNotFound", err)
	}
	if err := e.m.RevokeID(ctx, "alice", a.ID, "remote"); err != nil {
		t.Fatal(err)
	}
	if got := e.audit.last(); got.Type != session.EventRevoked || got.Detail != "remote" {
		t.Errorf("audit = %+v", got)
	}
	n, err := e.m.RevokeUser(ctx, "alice", b.ID, "")
	if err != nil || n != 1 {
		t.Fatalf("RevokeUser = %d, %v; want 1", n, err)
	}
	if got := e.audit.last(); got.Type != session.EventRevokedUser || got.Count != 1 || got.SessionID != b.ID {
		t.Errorf("audit = %+v", got)
	}
	for tok, ok := range map[string]bool{tokA: false, tokB: true, tokC: false, tokBob: true} {
		if _, err := e.m.Validate(ctx, tok); (err == nil) != ok {
			t.Errorf("after revocations Validate = %v, want valid %v", err, ok)
		}
	}
}

func TestListAndPurge(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	idleTok, _ := e.create(t, session.CreateInput{})
	e.clock.Advance(20 * time.Minute)
	_, active := e.create(t, session.CreateInput{})
	revTok, _ := e.create(t, session.CreateInput{})
	if err := e.m.Revoke(ctx, revTok, ""); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(15 * time.Minute) // the first is idle now
	got, err := e.m.List(ctx, "alice")
	if err != nil || len(got) != 1 || got[0].ID != active.ID {
		t.Fatalf("List = %v, %v; want only %s", got, err, active.ID)
	}
	if e.m.CSRFToken(got[0]) != "" {
		t.Error("a listed session has a CSRF token")
	}
	n, err := e.m.Purge(ctx)
	if err != nil || n != 2 || e.st.Len() != 1 {
		t.Errorf("Purge = %d, %v (left %d); want 2 deleted, 1 left", n, err, e.st.Len())
	}
	if got := e.audit.last(); got.Type != session.EventPurged || got.Count != 2 {
		t.Errorf("audit = %+v", got)
	}
	if _, err := e.m.Validate(ctx, idleTok); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("purged token: %v", err)
	}
}

func TestDeadline(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := session.Session{LastSeenAt: t0, ExpiresAt: t0.Add(time.Hour)}
	if got := e.m.Deadline(s); !got.Equal(t0.Add(session.DefaultIdle)) {
		t.Errorf("Deadline = %v, want idle end", got)
	}
	s.ExpiresAt = t0.Add(time.Minute)
	if got := e.m.Deadline(s); !got.Equal(s.ExpiresAt) {
		t.Errorf("Deadline = %v, want absolute end", got)
	}
}

func TestRequireRecent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	window := session.DefaultReauthWindow
	cases := []struct {
		name    string
		s       session.Session
		needMFA bool
		want    error
	}{
		{"fresh", session.Session{AuthAt: t0}, false, nil},
		{"at window", session.Session{AuthAt: t0.Add(-window)}, false, nil},
		{"past window", session.Session{AuthAt: t0.Add(-window - time.Nanosecond)}, false, session.ErrReauthRequired},
		{"zero auth", session.Session{}, false, session.ErrReauthRequired},
		{"future auth", session.Session{AuthAt: t0.Add(time.Minute)}, false, session.ErrReauthRequired},
		{"mfa fresh", session.Session{AuthAt: t0, MFAAt: t0}, true, nil},
		{"mfa missing", session.Session{AuthAt: t0}, true, session.ErrMFARequired},
		{"mfa old", session.Session{AuthAt: t0, MFAAt: t0.Add(-window - time.Second)}, true, session.ErrMFARequired},
		{"auth old, mfa fresh", session.Session{AuthAt: t0.Add(-time.Hour), MFAAt: t0}, true, session.ErrReauthRequired},
		{"limited", session.Session{AuthAt: t0, Limited: true}, false, session.ErrReauthRequired},
		{"limited mfa", session.Session{AuthAt: t0, MFAAt: t0, Limited: true}, true, session.ErrMFARequired},
	}
	for _, c := range cases {
		if err := e.m.RequireRecent(c.s, c.needMFA); !errors.Is(err, c.want) || (c.want == nil && err != nil) {
			t.Errorf("%s: RequireRecent = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestCSRF(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	other := newEnv(t, session.WithNamespace("other"))
	_, s := e.create(t, session.CreateInput{})
	_, s2 := e.create(t, session.CreateInput{})
	tok := e.m.CSRFToken(s)
	if len(tok) != session.CSRFTokenLen || tok != e.m.CSRFToken(s) {
		t.Fatalf("CSRFToken = %q: want a stable %d-character token", tok, session.CSRFTokenLen)
	}
	flipped := []byte(tok)
	flipped[len(flipped)-1] ^= 1
	cases := []struct {
		name  string
		m     *session.Manager
		s     session.Session
		token string
		ok    bool
	}{
		{"valid", e.m, s, tok, true},
		{"empty", e.m, s, "", false},
		{"one bit", e.m, s, string(flipped), false},
		{"truncated", e.m, s, tok[:42], false},
		{"other session", e.m, s2, tok, false},
		{"other namespace", other.m, s, tok, false},
		{"no secret", e.m, session.Session{ID: s.ID}, tok, false},
		{"no secret, empty token", e.m, session.Session{}, "", false},
	}
	for _, c := range cases {
		if got := c.m.VerifyCSRF(c.s, c.token); got != c.ok {
			t.Errorf("%s: VerifyCSRF = %v, want %v", c.name, got, c.ok)
		}
	}
}

func TestHMACHasherRotation(t *testing.T) {
	t.Parallel()
	k1 := session.HMACKey{Version: 1, Secret: bytes.Repeat([]byte{1}, 32)}
	k2 := session.HMACKey{Version: 2, Secret: bytes.Repeat([]byte{2}, 32)}
	h1, err := session.NewHMAC("acme/session/v1", k1)
	if err != nil {
		t.Fatal(err)
	}
	h21, err := session.NewHMAC("acme/session/v1", k2, k1)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := session.NewHMAC("acme/session/v1", k2)
	if err != nil {
		t.Fatal(err)
	}
	st := session.NewMemoryStore()
	clock := newClock()
	mk := func(h session.Hasher) *session.Manager {
		m, err := session.NewManager(st, session.WithHasher(h), session.WithClock(clock.Now))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	tok, _, err := mk(h1).Create(t.Context(), session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mk(h21).Authenticate(t.Context(), tok); err != nil {
		t.Errorf("old key still listed: %v", err)
	}
	if _, err := mk(h2).Authenticate(t.Context(), tok); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("old key dropped: %v, want refused", err)
	}
	newTok, _, err := mk(h21).Rotate(t.Context(), tok, session.RotateInput{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mk(h2).Authenticate(t.Context(), newTok); err != nil {
		t.Errorf("rotated session is not under the current key: %v", err)
	}
	if err := mk(h21).Revoke(t.Context(), newTok, ""); err != nil {
		t.Fatal(err)
	}
}

func TestHashers(t *testing.T) {
	t.Parallel()
	key := func(v uint8, n int) session.HMACKey {
		return session.HMACKey{Version: v, Secret: bytes.Repeat([]byte{v}, n)}
	}
	for _, c := range []struct {
		name string
		keys []session.HMACKey
	}{
		{"none", nil},
		{"version 0", []session.HMACKey{key(0, 32)}},
		{"short", []session.HMACKey{key(1, 31)}},
		{"repeated", []session.HMACKey{key(1, 32), key(1, 40)}},
	} {
		_, err := session.NewHMAC("d", c.keys...)
		if !errors.Is(err, session.ErrInvalidKey) {
			t.Errorf("%s: NewHMAC = %v, want ErrInvalidKey", c.name, err)
		}
		if err != nil && strings.Contains(err.Error(), "\x01") {
			t.Errorf("%s: error leaks key material", c.name)
		}
	}
	var zero session.HMACHasher
	if _, err := zero.Digest("x"); !errors.Is(err, session.ErrInvalidKey) {
		t.Errorf("zero Digest = %v", err)
	}
	if _, err := zero.Digests("x"); !errors.Is(err, session.ErrInvalidKey) {
		t.Errorf("zero Digests = %v", err)
	}
	h, _ := session.NewHMAC("d", key(7, 32))
	d, _ := h.Digest("tok")
	if len(d) != 33 || d[0] != 7 {
		t.Errorf("HMAC digest = %x: want 33 bytes starting with the version", d)
	}
	a, _ := session.NewSHA256("a").Digest("tok")
	b, _ := session.NewSHA256("b").Digest("tok")
	ds, _ := session.NewSHA256("a").Digests("tok")
	if len(a) != 32 || bytes.Equal(a, b) || len(ds) != 1 || !bytes.Equal(ds[0], a) {
		t.Errorf("SHA-256 digests not domain-separated: %x %x", a, b)
	}
	// The domain is length-prefixed: moving bytes between domain and
	// token changes the digest.
	x, _ := session.NewSHA256("ab").Digest("c")
	y, _ := session.NewSHA256("a").Digest("bc")
	if bytes.Equal(x, y) {
		t.Error("domain and token are not separated")
	}
}

// failingStore fails every call with err.
type failingStore struct {
	session.MemoryStore
	failCreate, failLookup, failTouch, failRevoke bool
}

var errStore = errors.New("store down")

func (f *failingStore) Create(ctx context.Context, s session.Session, d, c []byte) error {
	if f.failCreate {
		return errStore
	}
	return f.MemoryStore.Create(ctx, s, d, c)
}

func (f *failingStore) ByDigest(ctx context.Context, d []byte) (session.Session, []byte, error) {
	if f.failLookup {
		return session.Session{}, nil, errStore
	}
	return f.MemoryStore.ByDigest(ctx, d)
}

func (f *failingStore) Touch(ctx context.Context, d []byte, at time.Time) error {
	if f.failTouch {
		return errStore
	}
	return f.MemoryStore.Touch(ctx, d, at)
}

func (f *failingStore) Revoke(ctx context.Context, d []byte, r string, at time.Time) error {
	if f.failRevoke {
		return errStore
	}
	return f.MemoryStore.Revoke(ctx, d, r, at)
}

func (f *failingStore) RevokeID(context.Context, string, string, string, time.Time) error {
	return errStore
}

func (f *failingStore) RevokeUser(context.Context, string, string, string, time.Time) (int64, error) {
	return 0, errStore
}

func (f *failingStore) List(context.Context, string) ([]session.Session, error) { return nil, errStore }

func (f *failingStore) Purge(context.Context, time.Time, time.Time) (int64, error) {
	return 0, errStore
}

// errReader fails every read.
type errReader struct{}

var errRand = errors.New("no randomness")

func (errReader) Read([]byte) (int, error) { return 0, errRand }

func TestStoreErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := &failingStore{}
	audit := &auditLog{}
	clock := newClock()
	m, err := session.NewManager(st, session.WithAudit(audit.hook), session.WithClock(clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := m.Create(ctx, session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}

	st.failTouch = true
	clock.Advance(2 * time.Minute)
	s, err := m.Authenticate(ctx, tok)
	if err != nil || !s.LastSeenAt.Equal(t0) {
		t.Errorf("Authenticate with failing touch = %v, %v; want accepted, LastSeenAt unchanged", s.LastSeenAt, err)
	}
	if got := audit.last(); got.Type != session.EventTouchFailed || !errors.Is(got.Err, errStore) {
		t.Errorf("audit = %+v", got)
	}

	st.failRevoke = true
	if _, _, err := m.Rotate(ctx, tok, session.RotateInput{}); !errors.Is(err, errStore) {
		t.Errorf("Rotate with failing revoke = %v", err)
	}
	if err := m.Revoke(ctx, tok, ""); !errors.Is(err, errStore) {
		t.Errorf("Revoke with failing store = %v", err)
	}
	st.failRevoke = false
	st.failCreate = true
	if _, _, err := m.Rotate(ctx, tok, session.RotateInput{}); !errors.Is(err, errStore) {
		t.Errorf("Rotate with failing create = %v", err)
	}
	if _, err := m.Validate(ctx, tok); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("after a failed rotation the old session = %v, want revoked", err)
	}
	if _, _, err := m.Create(ctx, session.CreateInput{UserID: "alice"}); !errors.Is(err, errStore) {
		t.Errorf("Create = %v", err)
	}
	st.failLookup = true
	for name, err := range map[string]error{
		"Authenticate": func() error { _, err := m.Authenticate(ctx, tok); return err }(),
		"Revoke":       m.Revoke(ctx, tok, ""),
		"RevokeID":     m.RevokeID(ctx, "alice", "x", ""),
		"RevokeUser":   func() error { _, err := m.RevokeUser(ctx, "alice", "", ""); return err }(),
		"List":         func() error { _, err := m.List(ctx, "alice"); return err }(),
		"Purge":        func() error { _, err := m.Purge(ctx); return err }(),
	} {
		if !errors.Is(err, errStore) || errors.Is(err, session.ErrUnauthorized) {
			t.Errorf("%s = %v, want the store error", name, err)
		}
	}

	bad, err := session.NewManager(session.NewMemoryStore(), session.WithRand(errReader{}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := bad.Create(ctx, session.CreateInput{UserID: "alice"}); !errors.Is(err, errRand) {
		t.Errorf("Create with failing rand = %v", err)
	}
	var zero session.HMACHasher
	hm, err := session.NewManager(session.NewMemoryStore(), session.WithHasher(&zero))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := hm.Create(ctx, session.CreateInput{UserID: "alice"}); !errors.Is(err, session.ErrInvalidKey) {
		t.Errorf("Create with failing hasher = %v", err)
	}
	if _, err := hm.Validate(ctx, tok); !errors.Is(err, session.ErrInvalidKey) {
		t.Errorf("Validate with failing hasher = %v", err)
	}
	if err := hm.Revoke(ctx, tok, ""); !errors.Is(err, session.ErrInvalidKey) {
		t.Errorf("Revoke with failing hasher = %v", err)
	}
}

func TestEventTypeString(t *testing.T) {
	t.Parallel()
	want := map[session.EventType]string{
		session.EventCreated: "created", session.EventRejected: "rejected", session.EventRotated: "rotated",
		session.EventRevoked: "revoked", session.EventRevokedUser: "revoked_user",
		session.EventTouchFailed: "touch_failed", session.EventPurged: "purged", session.EventReauthenticated: "reauthenticated", 0: "unknown",
	}
	for typ, s := range want {
		if typ.String() != s {
			t.Errorf("%d.String() = %q, want %q", typ, typ.String(), s)
		}
	}
}

// TestConcurrent runs creation, authentication, rotation and revocation
// in parallel; run with -race.
func TestConcurrent(t *testing.T) {
	t.Parallel()
	e := newEnv(t, session.WithTouchEvery(0))
	ctx := t.Context()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			user := fmt.Sprintf("user%d", i%3)
			for range 20 {
				tok, _, err := e.m.Create(ctx, session.CreateInput{UserID: user})
				if err != nil {
					t.Error(err)
					return
				}
				e.clock.Advance(time.Millisecond)
				if _, err := e.m.Authenticate(ctx, tok); err != nil {
					t.Error(err)
				}
				tok, _, err = e.m.Rotate(ctx, tok, session.RotateInput{MFA: true})
				if err != nil {
					t.Error(err)
					continue
				}
				_, _ = e.m.List(ctx, user)
				if err := e.m.Revoke(ctx, tok, ""); err != nil {
					t.Error(err)
				}
			}
			_, _ = e.m.Purge(ctx)
		})
	}
	wg.Wait()
}

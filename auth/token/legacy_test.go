package token_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

var errLegacyKey = errors.New("legacy key unavailable")

// legacyRE is the old format of the tests: "old_", 8 characters, "_", 43
// characters.
var legacyRE = regexp.MustCompile(`^old_[a-z2-7]{8}_[A-Za-z0-9_-]{43}$`)

// legacySHA256 is a [token.LegacyFormat] that stores SHA-256 of the whole
// token. digest, when set, replaces the digest.
type legacySHA256 struct {
	re     *regexp.Regexp
	digest func(raw string) ([]byte, error)
}

func (l legacySHA256) Check(raw string) error {
	if len(raw) > 128 || !l.re.MatchString(raw) {
		return token.ErrMalformed
	}
	return nil
}

func (l legacySHA256) Digest(raw string) ([]byte, error) {
	if l.digest != nil {
		return l.digest(raw)
	}
	d := sha256.Sum256([]byte(raw))
	return d[:], nil
}

func oldToken(fill string) string { return "old_abcd2345_" + strings.Repeat(fill, 43) }

func insertLegacy(t *testing.T, st token.Store[struct{}], raw string, r token.Record[struct{}]) {
	t.Helper()
	d := sha256.Sum256([]byte(raw))
	if err := st.Insert(t.Context(), r, d[:]); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticateLegacy(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	good := oldToken("A")
	tests := []struct {
		name   string
		raw    string
		edit   func(*token.Record[struct{}])
		noOpt  bool
		reason token.Reason // "" means accepted
	}{
		{name: "accept", raw: good},
		{name: "bad digest", raw: oldToken("B"), reason: token.ReasonUnknown},
		{name: "malformed short", raw: good[:len(good)-1], reason: token.ReasonMalformed},
		{name: "malformed character", raw: good[:len(good)-1] + "!", reason: token.ReasonMalformed},
		{name: "malformed huge", raw: good + strings.Repeat("A", 4096), reason: token.ReasonMalformed},
		{name: "empty", raw: "", reason: token.ReasonMalformed},
		{name: "not configured", raw: good, noOpt: true, reason: token.ReasonMalformed},
		{name: "revoked", raw: good, edit: func(r *token.Record[struct{}]) { r.RevokedAt = now }, reason: token.ReasonRevoked},
		{name: "expired", raw: good, edit: func(r *token.Record[struct{}]) { r.ExpiresAt = now }, reason: token.ReasonExpired},
		{name: "address", raw: good, edit: func(r *token.Record[struct{}]) {
			r.CIDRs = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
		}, reason: token.ReasonAddress},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := token.NewMemoryStore[struct{}]()
			rec := token.Record[struct{}]{ID: "old-1", OwnerID: "u1", CreatedAt: now.Add(-time.Hour)}
			if tt.edit != nil {
				tt.edit(&rec)
			}
			insertLegacy(t, st, good, rec)
			var reason token.Reason
			opts := []token.Option{
				token.WithClock(func() time.Time { return now }),
				token.WithAudit(func(_ context.Context, e token.Event) { reason = e.Reason }),
				token.WithLegacyFormat(nil),
			}
			if !tt.noOpt {
				opts = append(opts, token.WithLegacyFormat(legacySHA256{re: legacyRE}))
			}
			m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[struct{}](st), opts...)
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.Authenticate(t.Context(), tt.raw, netip.Addr{})
			if reason != tt.reason {
				t.Errorf("reason = %q, want %q", reason, tt.reason)
			}
			if tt.reason != "" {
				if err != token.ErrInvalid { //nolint:errorlint // must be the unwrapped value
					t.Fatalf("err = %v, want ErrInvalid", err)
				}
				return
			}
			if err != nil || got.ID != "old-1" || got.OwnerID != "u1" || !got.LastUsedAt.Equal(now) {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}

func TestLegacyBesideNewTokens(t *testing.T) {
	t.Parallel()
	st := token.NewMemoryStore[struct{}]()
	other := regexp.MustCompile(`^older-[0-9]{6}$`)
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[struct{}](st),
		token.WithLegacyFormat(legacySHA256{re: legacyRE}),
		token.WithLegacyFormat(legacySHA256{re: other}))
	if err != nil {
		t.Fatal(err)
	}
	insertLegacy(t, st, oldToken("A"), token.Record[struct{}]{ID: "a"})
	insertLegacy(t, st, "older-123456", token.Record[struct{}]{ID: "b"})
	raw, rec, err := m.Issue(t.Context(), token.IssueInput[struct{}]{OwnerID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Format().Check(raw); err != nil {
		t.Fatalf("issued token is not of the manager's format: %v", err)
	}
	for in, id := range map[string]string{raw: rec.ID, oldToken("A"): "a", "older-123456": "b"} {
		got, err := m.Authenticate(t.Context(), in, netip.Addr{})
		if err != nil || got.ID != id {
			t.Errorf("Authenticate = %q, %v, want %q", got.ID, err, id)
		}
	}
}

// Old tokens may have the same shape as new ones; both must be found.
func TestLegacyOverlappingFormat(t *testing.T) {
	t.Parallel()
	f := token.MustFormat("acme", "at")
	st := token.NewMemoryStore[struct{}]()
	m, err := token.NewManager(f, token.Store[struct{}](st),
		token.WithLegacyFormat(legacySHA256{re: regexp.MustCompile(`^acme_at_`)}))
	if err != nil {
		t.Fatal(err)
	}
	old := f.Prefix() + strings.Repeat("A", token.EncodedSecretLen)
	insertLegacy(t, st, old, token.Record[struct{}]{ID: "old"})
	raw, rec, err := m.Issue(t.Context(), token.IssueInput[struct{}]{})
	if err != nil {
		t.Fatal(err)
	}
	for in, id := range map[string]string{raw: rec.ID, old: "old"} {
		got, err := m.Authenticate(t.Context(), in, netip.Addr{})
		if err != nil || got.ID != id {
			t.Errorf("Authenticate = %q, %v, want %q", got.ID, err, id)
		}
	}
}

func TestLegacyDigestFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		digest []byte
		err    error
		want   error
	}{
		{name: "error", err: errLegacyKey, want: errLegacyKey},
		// An empty digest must not match the secretless record.
		{name: "empty", want: token.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[struct{}](token.NewMemoryStore[struct{}]()),
				token.WithLegacyFormat(legacySHA256{re: legacyRE, digest: func(string) ([]byte, error) { return tt.digest, tt.err }}))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.IssuePurpose(t.Context(), token.IssueInput[struct{}]{Purpose: "p"}); err != nil {
				t.Fatal(err)
			}
			_, err = m.Authenticate(t.Context(), oldToken("A"), netip.Addr{})
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

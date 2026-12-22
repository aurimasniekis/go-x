package token_test

import (
	"bytes"
	"context"
	"errors"
	"net/netip"
	"regexp"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/token"
)

func TestPublicIDFormat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, app, kind, prefix string
		ok                      bool
	}{
		{"with kind", "acme", "at", "acme_at_", true},
		{"without kind", "acme", "", "acme_", true},
		{"no app", "", "at", "", false},
		{"bad app", "Acme", "", "", false},
		{"bad kind", "acme", "a_t", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, err := token.NewPublicIDFormat(tt.app, tt.kind)
			if !tt.ok {
				if !errors.Is(err, token.ErrInvalidFormat) {
					t.Fatalf("err = %v, want ErrInvalidFormat", err)
				}
				return
			}
			if err != nil || f.Prefix() != tt.prefix {
				t.Fatalf("Prefix = %q, %v; want %q", f.Prefix(), err, tt.prefix)
			}
			raw, err := f.New(bytes.NewReader(bytes.Repeat([]byte{0xff}, 37)))
			if err != nil {
				t.Fatal(err)
			}
			want := tt.prefix + "77777777_" + strings.Repeat("_", 42) + "8"
			if raw != want || len(raw) != f.Len() {
				t.Errorf("New = %q (Len %d), want %q", raw, f.Len(), want)
			}
			if err := f.Check(raw); err != nil {
				t.Errorf("Check: %v", err)
			}
		})
	}
}

func TestPublicIDFormatCheck(t *testing.T) {
	t.Parallel()
	f := token.MustPublicIDFormat("acme", "at")
	secret := strings.Repeat("A", token.EncodedSecretLen)
	tests := map[string]string{
		"short":              "acme_at_" + secret,
		"prefix":             "acme_pt_abcd2345_" + secret,
		"identifier letters": "acme_at_ABCD2345_" + secret,
		"identifier digit":   "acme_at_abcd2341_" + secret,
		"separator":          "acme_at_abcd2345-" + secret,
		"secret":             "acme_at_abcd2345_" + secret[1:] + "*",
		"non-canonical":      "acme_at_abcd2345_" + secret[1:] + "B",
	}
	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := f.Check(raw); !errors.Is(err, token.ErrMalformed) {
				t.Errorf("Check(%q) = %v, want ErrMalformed", raw, err)
			}
		})
	}
}

func TestMustPublicIDFormatPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	token.MustPublicIDFormat("", "")
}

func TestRedact(t *testing.T) {
	t.Parallel()
	secret := strings.Repeat("s", token.EncodedSecretLen)
	withID := token.MustPublicIDFormat("acme", "")
	plain := token.MustFormat("acme", "at")
	tests := []struct {
		name   string
		format token.Format
		in     string
		want   string
	}{
		{"identifier kept", withID, "got acme_abcd2345_" + secret + ".", "got acme_abcd2345_[REDACTED]."},
		{
			"several", withID, "acme_abcd2345_" + secret + " acme_zzzz7777_" + secret,
			"acme_abcd2345_[REDACTED] acme_zzzz7777_[REDACTED]",
		},
		{"mistyped identifier", withID, "acme_ABCD2349_" + secret, "acme_ABCD2349_[REDACTED]"},
		{"truncated", withID, "acme_abcd2345_sss", "acme_abcd2345_[REDACTED]"},
		{"already redacted", withID, "acme_abcd2345_[REDACTED]", "acme_abcd2345_[REDACTED]"},
		{"plain format", plain, "key=acme_at_" + secret + "&x=1", "key=acme_at_[REDACTED]&x=1"},
		{"no token", withID, "nothing here", "nothing here"},
		{"zero format", token.Format{}, "acme_" + secret, "acme_" + secret},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.format.Redact(tt.in); got != tt.want {
				t.Errorf("Redact = %q, want %q", got, tt.want)
			}
		})
	}
	if (token.Format{}).Pattern() != nil {
		t.Error("zero Format has a pattern")
	}
	re := withID.Pattern()
	m := re.FindStringSubmatch("acme_abcd2345_" + secret)
	if len(m) == 0 || m[re.SubexpIndex("secret")] != secret {
		t.Errorf("secret group = %q", m)
	}
}

// basicStore hides every optional interface of a store.
type basicStore struct{ token.Store[Scope] }

// forgetfulStore answers every identifier with the same record.
type forgetfulStore struct{ *token.MemoryStore[Scope] }

func (forgetfulStore) ByPublicID(context.Context, string) (token.Record[Scope], error) {
	return token.Record[Scope]{ID: "other", PublicID: "zzzzzzzz"}, nil
}

func TestPublicIDNeedsStore(t *testing.T) {
	t.Parallel()
	st := basicStore{token.NewMemoryStore[Scope]()}
	_, err := token.NewManager(token.MustPublicIDFormat("acme", "at"), token.Store[Scope](st))
	if !errors.Is(err, token.ErrPublicIDUnsupported) {
		t.Errorf("NewManager = %v, want ErrPublicIDUnsupported", err)
	}
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](st))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.FindByPublicID(t.Context(), "abcd2345"); !errors.Is(err, token.ErrPublicIDUnsupported) {
		t.Errorf("FindByPublicID = %v, want ErrPublicIDUnsupported", err)
	}
}

func TestIssueListFindByPublicID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := token.MustPublicIDFormat("acme", "at")
	store := token.NewMemoryStore[Scope]()
	m, err := token.NewManager(f, token.Store[Scope](store))
	if err != nil {
		t.Fatal(err)
	}
	raw, rec, err := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile("^[a-z2-7]{8}$").MatchString(rec.PublicID) {
		t.Fatalf("PublicID = %q", rec.PublicID)
	}
	if !strings.HasPrefix(raw, "acme_at_"+rec.PublicID+"_") || rec.Hint != token.Hint(raw) {
		t.Errorf("token and record disagree: PublicID %q, Hint %q", rec.PublicID, rec.Hint)
	}
	list, err := m.List(ctx, token.Filter{OwnerID: "u1"})
	if err != nil || len(list) != 1 || list[0].PublicID != rec.PublicID {
		t.Fatalf("List = %+v, %v", list, err)
	}
	found, err := m.FindByPublicID(ctx, rec.PublicID)
	if err != nil || found.ID != rec.ID {
		t.Fatalf("FindByPublicID = %+v, %v", found, err)
	}
	got, err := m.Authenticate(ctx, raw, netip.Addr{})
	if err != nil || got.ID != rec.ID || got.PublicID != rec.PublicID {
		t.Fatalf("Authenticate = %+v, %v", got, err)
	}
	// The identifier is part of the digested token.
	other := "acme_at_aaaaaaaa" + raw[len("acme_at_aaaaaaaa"):]
	if _, err := m.Authenticate(ctx, other, netip.Addr{}); !errors.Is(err, token.ErrInvalid) {
		t.Errorf("changed identifier: %v, want ErrInvalid", err)
	}
	if err := m.Revoke(ctx, found.ID); err != nil {
		t.Fatal(err)
	}
	found, err = m.FindByPublicID(ctx, rec.PublicID)
	if err != nil || !found.Revoked() {
		t.Errorf("FindByPublicID after Revoke = %+v, %v", found, err)
	}

	for name, id := range map[string]string{"empty": "", "unknown": "aaaaaaaa", "whole token": raw} {
		_, err := m.FindByPublicID(ctx, id)
		if !errors.Is(err, token.ErrNotFound) || strings.Contains(err.Error(), raw) {
			t.Errorf("%s: %v, want ErrNotFound without the input", name, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := m.FindByPublicID(canceled, rec.PublicID); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}

	purpose, err := m.IssuePurpose(ctx, token.IssueInput[Scope]{OwnerID: "u1", Purpose: "verify"})
	if err != nil || purpose.PublicID != "" {
		t.Errorf("secretless PublicID = %q, %v", purpose.PublicID, err)
	}
}

func TestFindByPublicIDRechecksStore(t *testing.T) {
	t.Parallel()
	st := forgetfulStore{token.NewMemoryStore[Scope]()}
	m, err := token.NewManager(token.MustPublicIDFormat("acme", ""), token.Store[Scope](st))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.FindByPublicID(t.Context(), "abcd2345"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindByPublicID = %v, want ErrNotFound", err)
	}
}

func TestPreviousFormat(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{1}, 32)
	hmac, err := token.NewHMAC("acme_at_", token.HMACKey{Version: 1, Secret: key})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name         string
		oldHasher    token.Hasher // nil: the default
		newFormat    token.Format
		acceptHasher token.Hasher
		opts         []token.Option
	}{
		{name: "default hasher, same kind", newFormat: token.MustPublicIDFormat("acme", "at")},
		{name: "default hasher, kind dropped", newFormat: token.MustPublicIDFormat("acme", "")},
		{
			name: "keyed hasher", oldHasher: hmac, newFormat: token.MustPublicIDFormat("acme", ""),
			acceptHasher: hmac,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			oldFmt := token.MustFormat("acme", "at")
			store := token.Store[Scope](token.NewMemoryStore[Scope]())
			oldM, err := token.NewManager(oldFmt, store, token.WithHasher(tt.oldHasher))
			if err != nil {
				t.Fatal(err)
			}
			raw, rec, err := oldM.Issue(ctx, token.IssueInput[Scope]{OwnerID: "u1"})
			if err != nil {
				t.Fatal(err)
			}
			without, err := token.NewManager(tt.newFormat, store)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := without.Authenticate(ctx, raw, netip.Addr{}); !errors.Is(err, token.ErrInvalid) {
				t.Errorf("without the option: %v, want ErrInvalid", err)
			}
			m, err := token.NewManager(tt.newFormat, store, token.WithPreviousFormat(oldFmt, tt.acceptHasher))
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.Authenticate(ctx, raw, netip.Addr{})
			if err != nil || got.ID != rec.ID || got.PublicID != "" {
				t.Errorf("old token: %+v, %v", got, err)
			}
			fresh, _, err := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "u1"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Authenticate(ctx, fresh, netip.Addr{}); err != nil {
				t.Errorf("new token: %v", err)
			}
		})
	}
}

// brokenHasher cannot compute digests of old tokens.
type brokenHasher struct{ token.Hasher }

func (brokenHasher) Digests(string) ([][]byte, error) { return nil, errBroken }

var errBroken = errors.New("key missing")

func TestPreviousFormatErrors(t *testing.T) {
	t.Parallel()
	f := token.MustPublicIDFormat("acme", "")
	store := token.Store[Scope](token.NewMemoryStore[Scope]())
	if _, err := token.NewManager(f, store, token.WithPreviousFormat(token.Format{}, nil)); !errors.Is(err, token.ErrInvalidOption) {
		t.Errorf("zero previous format: %v, want ErrInvalidOption", err)
	}
	old := token.MustFormat("acme", "at")
	m, err := token.NewManager(f, store, token.WithPreviousFormat(old, brokenHasher{}))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := old.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authenticate(t.Context(), raw, netip.Addr{}); !errors.Is(err, errBroken) {
		t.Errorf("Authenticate = %v, want the hasher's error", err)
	}
}

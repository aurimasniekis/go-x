package session_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// leaks reports whether out shows secret as raw bytes, in decimal list
// form or as hex.
func leaks(out string, secret []byte) bool {
	dec := make([]string, len(secret))
	for i, b := range secret {
		dec[i] = strconv.Itoa(int(b))
	}
	return strings.Contains(out, strings.Join(dec, " ")) ||
		strings.Contains(out, hex.EncodeToString(secret)) ||
		strings.Contains(out, string(secret))
}

func TestSessionFormatHidesCSRFSecret(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, s := e.create(t, session.CreateInput{})
	// Recover the secret through the store.
	tok, s2 := e.create(t, session.CreateInput{UserID: "bob"})
	_ = tok
	for _, sess := range []session.Session{s, s2} {
		if e.m.CSRFToken(sess) == "" {
			t.Fatal("session has no CSRF secret")
		}
	}
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	log.Info("x", "session", s)
	log.Info("x", slog.Any("session", &s))
	jbuf := &bytes.Buffer{}
	slog.New(slog.NewJSONHandler(jbuf, nil)).Info("x", "session", s)
	outs := []string{
		fmt.Sprintf("%v", s), fmt.Sprintf("%+v", s), fmt.Sprintf("%#v", s),
		fmt.Sprintf("%v", &s), fmt.Sprintf("%+v", []session.Session{s}), buf.String(), jbuf.String(),
	}
	// The secret is random; check that no 32-byte-looking list of numbers
	// follows a csrf field, and that the id still shows.
	for _, out := range outs {
		if strings.Contains(out, "csrf:[") && !strings.Contains(out, "csrf:[]") {
			t.Errorf("output shows csrf bytes: %s", out)
		}
		if !strings.Contains(out, s.ID) {
			t.Errorf("output lost the ID: %s", out)
		}
	}
}

func TestSessionFormatFixedSecret(t *testing.T) {
	t.Parallel()
	secret := bytes.Repeat([]byte{0xAB, 0x17}, 16)
	e := newEnv(t, session.WithRand(bytes.NewReader(append(bytes.Repeat([]byte{1}, 32), secret...))))
	_, s := e.create(t, session.CreateInput{})
	for _, out := range []string{fmt.Sprintf("%v", s), fmt.Sprintf("%+v", s), fmt.Sprintf("%#v", s)} {
		if leaks(out, secret) {
			t.Errorf("secret in %q", out)
		}
	}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "session", s)
	if leaks(buf.String(), secret) {
		t.Errorf("secret in log %q", buf.String())
	}
}

func TestHMACHasherRedactsKey(t *testing.T) {
	t.Parallel()
	secret := bytes.Repeat([]byte{0xCD, 0x29}, 16)
	h, err := session.NewHMAC("d", session.HMACKey{Version: 1, Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "h", h, "k", session.HMACKey{Version: 1, Secret: secret})
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "h", h, "k", session.HMACKey{Version: 1, Secret: secret})
	outs := []string{
		fmt.Sprintf("%v", h), fmt.Sprintf("%+v", h), fmt.Sprintf("%#v", h), fmt.Sprintf("%+v", *h),
		fmt.Sprintf("%+v", session.HMACKey{Version: 1, Secret: secret}), buf.String(),
	}
	for _, out := range outs {
		if leaks(out, secret) {
			t.Errorf("key material in %q", out)
		}
	}
}

func TestCSRFFormField(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cookie := session.Cookie{Name: "s"}
	const origin = "https://app.example.com"
	tok, s := e.create(t, session.CreateInput{})
	csrf := e.m.CSRFToken(s)
	h := e.m.Middleware(session.MiddlewareConfig{Cookie: cookie, Origin: origin, CSRFFormField: "csrf"})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Name", r.PostFormValue("name"))
			w.WriteHeader(http.StatusNoContent)
		}))
	cases := []struct {
		name   string
		form   url.Values
		header string
		want   int
	}{
		{"valid field", url.Values{"csrf": {csrf}, "name": {"x"}}, "", http.StatusNoContent},
		{"valid header", url.Values{"name": {"x"}}, csrf, http.StatusNoContent},
		{"missing", url.Values{"name": {"x"}}, "", http.StatusForbidden},
		{"wrong field", url.Values{"csrf": {strings.Repeat("A", session.CSRFTokenLen)}}, "", http.StatusForbidden},
		{"wrong header beats good field", url.Values{"csrf": {csrf}}, strings.Repeat("A", session.CSRFTokenLen), http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(c.form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", origin)
			if c.header != "" {
				r.Header.Set(session.DefaultCSRFHeader, c.header)
			}
			r.AddCookie(cookie.New(tok))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Fatalf("status = %d, want %d", w.Code, c.want)
			}
			if got := w.Header().Get("X-Name"); c.want == http.StatusNoContent && got != "x" {
				t.Errorf("handler read form %q, want x", got)
			}
		})
	}
	// Without the option the field is ignored.
	plain := e.m.Middleware(session.MiddlewareConfig{Cookie: cookie, Origin: origin})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(url.Values{"csrf": {csrf}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", origin)
	r.AddCookie(cookie.New(tok))
	w := httptest.NewRecorder()
	plain.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("field without option: status = %d, want 403", w.Code)
	}
}

func TestMemoryStoreIndexed(t *testing.T) {
	t.Parallel()
	st := session.NewMemoryStore()
	ctx := context.Background()
	at := t0
	mk := func(i int) (session.Session, []byte) {
		return session.Session{ID: fmt.Sprintf("id%06d", i), UserID: fmt.Sprintf("u%d", i%10), CreatedAt: at, LastSeenAt: at, ExpiresAt: at.Add(time.Hour)},
			[]byte(fmt.Sprintf("digest-%06d", i))
	}
	for i := range 20000 {
		s, d := mk(i)
		if err := st.Create(ctx, s, d, []byte("c")); err != nil {
			t.Fatal(err)
		}
	}
	if st.Len() != 20000 {
		t.Fatalf("Len = %d", st.Len())
	}
	// Duplicate digest and duplicate ID are refused.
	s, d := mk(5)
	s2 := s
	s2.ID = "other"
	if err := st.Create(ctx, s2, d, nil); err == nil {
		t.Error("duplicate digest accepted")
	}
	if err := st.Create(ctx, s, []byte("fresh"), nil); err == nil {
		t.Error("duplicate ID accepted")
	}
	// Revoke by ID of another user is refused; own is idempotent.
	if err := st.RevokeID(ctx, "u9", "id000005", "x", at); err == nil {
		t.Error("RevokeID by another user succeeded")
	}
	for range 2 {
		if err := st.RevokeID(ctx, "u5", "id000005", "x", at); err != nil {
			t.Errorf("RevokeID = %v", err)
		}
	}
	list, err := st.List(ctx, "u5")
	if err != nil || len(list) != 1999 {
		t.Fatalf("List = %d, %v", len(list), err)
	}
	n, err := st.RevokeUser(ctx, "u5", "id000015", "x", at)
	if err != nil || n != 1998 {
		t.Fatalf("RevokeUser = %d, %v", n, err)
	}
	// Purge removes revoked rows from every index, so IDs and digests can be reused.
	n, err = st.Purge(ctx, at, at.Add(-time.Hour))
	if err != nil || n != 1999 {
		t.Fatalf("Purge = %d, %v", n, err)
	}
	if st.Len() != 20000-1999 {
		t.Errorf("Len after purge = %d", st.Len())
	}
	if err := st.Create(ctx, s, d, nil); err != nil {
		t.Errorf("recreate after purge: %v", err)
	}
	if list, _ := st.List(ctx, "u5"); len(list) != 2 { // id000015 and the recreated id000005
		t.Errorf("List after purge = %d", len(list))
	}
}

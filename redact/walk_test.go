package redact_test

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/redact"
)

type cred struct {
	User     string
	Password string
	Count    int
}

type plain struct {
	User  string
	Count int
}

type tagged struct {
	Name string `json:"name"`
	Pass string `json:"user_password"`
}

type embeddedBase struct{ Token string }

type withEmbedded struct {
	embeddedBase
	ID string
}

type lockedStringer struct{ mu *sync.Mutex }

func (l lockedStringer) read() string {
	l.mu.Lock()
	s := "x"
	l.mu.Unlock()
	return s
}

func (l lockedStringer) String() string {
	return l.read()
}

type selfMarshal struct{ Password string }

func (selfMarshal) MarshalJSON() ([]byte, error) { return []byte(`"custom"`), nil }

type node struct {
	Next   *node
	Secret string
}

func logJSON(t *testing.T, r *redact.Redactor, attrs ...any) string {
	t.Helper()
	var buf bytes.Buffer
	h := slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: r.ReplaceAttr})
	slog.New(h).Info("m", attrs...)
	return buf.String()
}

func TestReplaceAttrWalksStructuredValues(t *testing.T) {
	t.Parallel()
	r := redact.New()
	tests := []struct {
		name string
		in   any
		want string // a substring of the JSON line
	}{
		{"map", map[string]string{"password": "hunter2"}, `"v":{"password":"[REDACTED]"}`},
		{"struct", cred{User: "bob", Password: "hunter3", Count: 2}, `"v":{"Count":2,"Password":"[REDACTED]","User":"bob"}`},
		{"struct pointer", &cred{User: "bob", Password: "hunter3"}, `"Password":"[REDACTED]"`},
		{"json tag name", tagged{Name: "n", Pass: "hunter4"}, `"user_password":"[REDACTED]"`},
		{"nested slice of maps", []any{map[string]any{"token": "hunter5"}}, `"v":[{"token":"[REDACTED]"}]`},
		{"bytes", []byte("password=hunter2"), `"v":"password=[REDACTED]"`},
		{"header", http.Header{"Authorization": {"Bearer abcdefghijkl"}}, `"v":{"Authorization":"[REDACTED]"}`},
		{"value in slice of strings", []string{"ok", "Bearer abcdefghijkl"}, `"v":["ok","Bearer [REDACTED]"]`},
		{"error in map", map[string]any{"err": errors.New("auth failed for ghp_" + strings.Repeat("a", 20))}, `"err":"auth failed for ghp_[REDACTED]"`},
		{"embedded struct", withEmbedded{embeddedBase{Token: "t0k"}, "id1"}, `"ID":"id1"`},
		{"loose number kept", map[string]int{"token_count": 3}, `"v":{"token_count":3}`},
		{"exact number hidden", map[string]int{"pin": 1234}, `"v":{"pin":"[REDACTED]"}`},
		{"int key", map[int]string{1: "password=hunter2"}, `"v":{"1":"password=[REDACTED]"}`},
		{"nested pointer in map", map[string]*cred{"a": {Password: "p"}}, `"Password":"[REDACTED]"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := logJSON(t, r, "v", tt.in)
			if !strings.Contains(got, tt.want) {
				t.Errorf("got %s, want it to contain %s", got, tt.want)
			}
			for _, leak := range []string{"hunter", "t0k\""} {
				if strings.Contains(got, leak) {
					t.Errorf("leaked %q in %s", leak, got)
				}
			}
		})
	}
}

func TestReplaceAttrLeavesCleanValuesAlone(t *testing.T) {
	t.Parallel()
	r := redact.New()
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"struct", plain{User: "bob", Count: 2}, `"v":{"User":"bob","Count":2}`},
		{"ints", []int{1, 2}, `"v":[1,2]`},
		{"time", when, `"v":"2026-01-02T03:04:05Z"`},
		{"self marshaling", selfMarshal{Password: "x"}, `"v":"custom"`},
		{"nil map", map[string]string(nil), `"v":null`},
		{"nil pointer", (*cred)(nil), `"v":null`},
		{"nested clean", map[string][]string{"a": {"b"}}, `"v":{"a":["b"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := logJSON(t, r, "v", tt.in)
			if !strings.Contains(got, tt.want) {
				t.Errorf("got %s, want it to contain %s", got, tt.want)
			}
		})
	}
}

func TestReplaceAttrDoesNotCallStringMethods(t *testing.T) {
	t.Parallel()
	r := redact.New()
	var mu sync.Mutex
	mu.Lock() // held, as by a logging goroutine: String would deadlock
	defer mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.ReplaceAttr(nil, slog.Any("v", lockedStringer{&mu}))
		r.ReplaceAttr(nil, slog.Any("v", []lockedStringer{{&mu}}))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ReplaceAttr called String")
	}
}

func TestReplaceAttrDepthCap(t *testing.T) {
	t.Parallel()
	r := redact.New()
	var deep any = "password=hunter2"
	for range 20 {
		deep = []any{deep}
	}
	got := logJSON(t, r, "v", deep)
	if strings.Contains(got, "hunter2") {
		t.Errorf("leaked below the depth cap: %s", got)
	}
	cyc := &node{Secret: "Bearer abcdefghijkl"}
	cyc.Next = cyc
	got = logJSON(t, r, "v", cyc)
	if strings.Contains(got, "abcdefghijkl") {
		t.Errorf("leaked through a cycle: %s", got)
	}
}

func TestReplaceAttrGroupDirect(t *testing.T) {
	t.Parallel()
	r := redact.New()
	got := r.ReplaceAttr(nil, slog.Group("g", slog.String("password", "x"), slog.String("user", "bob")))
	want := slog.GroupValue(slog.String("password", redact.Redacted), slog.String("user", "bob"))
	if !got.Value.Equal(want) {
		t.Errorf("got %v, want %v", got.Value, want)
	}
}

func TestDefaultKeysCoverCommonNames(t *testing.T) {
	t.Parallel()
	r := redact.New()
	for _, k := range []string{"refresh_tokens", "access_tokens", "auth_header", "bearer", "pwd", "pw", "cvv", "card_number", "ssn", "user.ssn"} {
		if !r.IsSensitiveKey(k) {
			t.Errorf("IsSensitiveKey(%q) = false", k)
		}
	}
}

func BenchmarkReplaceAttrBigIntSlice(b *testing.B) {
	r := redact.New()
	a := slog.Any("v", make([]int, 1_000_000))
	for b.Loop() {
		r.ReplaceAttr(nil, a)
	}
}

package webhook_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/webhook"
)

func TestSignFormat(t *testing.T) {
	t.Parallel()
	// printf '1700000000.{}' | openssl dgst -sha256 -hmac secret
	const want = "t=1700000000,v1="
	got := webhook.Sign(time.Unix(1700000000, 999), []byte("{}"), []byte("secret"), nil, []byte("other"))
	if !strings.HasPrefix(got, want) || strings.Count(got, ",v1=") != 2 {
		t.Fatalf("Sign = %q", got)
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()
	at := time.Unix(1700000000, 0)
	secret, body := []byte("secret"), []byte(`{"id":"a"}`)
	good := webhook.Sign(at, body, secret)
	v1 := good[strings.Index(good, ",")+1:]
	tests := []struct {
		name   string
		secret []byte
		header string
		body   []byte
		now    time.Time
		tol    time.Duration
		want   error
	}{
		{name: "good", header: good},
		{name: "spaces and unknown keys", header: "t=1700000000, v0=x, " + v1},
		{name: "second signature", header: webhook.Sign(at, body, []byte("new"), secret)},
		{name: "late within tolerance", header: good, now: at.Add(webhook.DefaultTolerance)},
		{name: "old", header: good, now: at.Add(webhook.DefaultTolerance + time.Second), want: webhook.ErrExpired},
		{name: "ahead", header: good, now: at.Add(-time.Hour), want: webhook.ErrExpired},
		{name: "own tolerance", header: good, now: at.Add(time.Hour), tol: 2 * time.Hour},
		{name: "wrong secret", secret: []byte("x"), header: good, want: webhook.ErrSignature},
		{name: "empty secret", secret: []byte{}, header: good, want: webhook.ErrSignature},
		{name: "changed body", header: good, body: []byte("{}"), want: webhook.ErrSignature},
		{name: "changed time", header: "t=1700000001," + v1, want: webhook.ErrSignature},
		{name: "signature before time", header: "t=1," + v1, want: webhook.ErrSignature},
		{name: "empty", header: "", want: webhook.ErrMalformed},
		{name: "no time", header: v1, want: webhook.ErrMalformed},
		{name: "no signature", header: "t=1700000000", want: webhook.ErrMalformed},
		{name: "two times", header: "t=1700000000," + good, want: webhook.ErrMalformed},
		{name: "signed time", header: "t=+1700000000," + v1, want: webhook.ErrMalformed},
		{name: "huge time", header: "t=9999999999999," + v1, want: webhook.ErrMalformed},
		{name: "short signature", header: "t=1700000000,v1=ab", want: webhook.ErrMalformed},
		{name: "too many", header: "t=1700000000" + strings.Repeat(","+v1, 6), want: webhook.ErrMalformed},
		{name: "too long", header: good + ",x=" + strings.Repeat("a", 1024), want: webhook.ErrMalformed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.secret == nil {
				tt.secret = secret
			}
			if tt.body == nil {
				tt.body = body
			}
			if tt.now.IsZero() {
				tt.now = at
			}
			err := webhook.Verify(tt.secret, tt.header, tt.body, tt.now, tt.tol)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Verify = %v, want %v", err, tt.want)
			}
			if errors.Is(tt.want, webhook.ErrExpired) && apperr.CodeOf(err) != apperr.CodeUnauthenticated {
				t.Errorf("code = %s", apperr.CodeOf(err))
			}
		})
	}
}

func FuzzVerify(f *testing.F) {
	at := time.Unix(1700000000, 0)
	f.Add(webhook.Sign(at, []byte("{}"), []byte("secret")), []byte("{}"))
	f.Add("t=1,v1=00", []byte(""))
	f.Fuzz(func(t *testing.T, header string, body []byte) {
		err := webhook.Verify([]byte("secret"), header, body, at, 0)
		if err != nil && !errors.Is(err, webhook.ErrMalformed) && !errors.Is(err, webhook.ErrSignature) && !errors.Is(err, webhook.ErrExpired) {
			t.Fatalf("unexpected error %v", err)
		}
		if err := webhook.Verify([]byte("secret"), webhook.Sign(at, body, []byte("secret")), body, at, 0); err != nil {
			t.Fatalf("round trip: %v", err)
		}
	})
}

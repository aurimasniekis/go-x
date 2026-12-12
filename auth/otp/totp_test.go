package otp_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/otp"
)

// rfcSecret is the SHA-1 seed of RFC 6238 Appendix B.
const rfcSecret = "12345678901234567890"

func TestCodeRFC6238Vectors(t *testing.T) {
	t.Parallel()

	totp := otp.TOTP{Digits: 8}
	tests := []struct {
		name string
		unix int64
		want string
	}{
		{name: "59", unix: 59, want: "94287082"},
		{name: "1111111109", unix: 1111111109, want: "07081804"},
		{name: "1111111111", unix: 1111111111, want: "14050471"},
		{name: "1234567890", unix: 1234567890, want: "89005924"},
		{name: "2000000000", unix: 2000000000, want: "69279037"},
		{name: "20000000000", unix: 20000000000, want: "65353130"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			at := time.Unix(tt.unix, 0)
			if got := totp.Code([]byte(rfcSecret), totp.Step(at)); got != tt.want {
				t.Errorf("Code = %q, want %q", got, tt.want)
			}

			step, ok := totp.Verify([]byte(rfcSecret), tt.want, at, 0)
			if !ok || step != totp.Step(at) {
				t.Errorf("Verify = %d, %v; want %d, true", step, ok, totp.Step(at))
			}
		})
	}
}

func TestCodeDigits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		digits int
		want   string
	}{
		{name: "default", digits: 0, want: "287082"},
		{name: "six", digits: 6, want: "287082"},
		{name: "seven", digits: 7, want: "4287082"},
		{name: "eight", digits: 8, want: "94287082"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := (otp.TOTP{Digits: tt.digits}).Code([]byte(rfcSecret), 1); got != tt.want {
				t.Errorf("Code = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStep(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		period time.Duration
		at     time.Time
		want   int64
	}{
		{name: "epoch", at: time.Unix(0, 0), want: 0},
		{name: "end of first step", at: time.Unix(29, 999999999), want: 0},
		{name: "second step", at: time.Unix(30, 0), want: 1},
		{name: "rfc", at: time.Unix(1111111109, 0), want: 37037036},
		{name: "period 60s", period: time.Minute, at: time.Unix(1111111109, 0), want: 18518518},
		{name: "before epoch", at: time.Unix(-1, 0), want: -1},
		{name: "before epoch boundary", at: time.Unix(-30, 0), want: -1},
		{name: "before epoch second step", at: time.Unix(-31, 0), want: -2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := (otp.TOTP{Period: tt.period}).Step(tt.at); got != tt.want {
				t.Errorf("Step = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestVerify(t *testing.T) {
	t.Parallel()

	secret := []byte(rfcSecret)
	at := time.Unix(1111111111, 0) // step 37037037
	now := otp.TOTP{}.Step(at)
	code := func(tt otp.TOTP, step int64) string { return tt.Code(secret, step) }

	tests := []struct {
		name     string
		totp     otp.TOTP
		secret   []byte
		code     string
		lastStep int64
		wantStep int64
		wantOK   bool
	}{
		{name: "current step", code: code(otp.TOTP{}, now), wantStep: now, wantOK: true},
		{name: "previous step within skew", code: code(otp.TOTP{}, now-1), wantStep: now - 1, wantOK: true},
		{name: "next step within skew", code: code(otp.TOTP{}, now+1), wantStep: now + 1, wantOK: true},
		{name: "two steps back outside skew", code: code(otp.TOTP{}, now-2)},
		{name: "two steps ahead outside skew", code: code(otp.TOTP{}, now+2)},
		{name: "skew 2 accepts two back", totp: otp.TOTP{Skew: 2}, code: code(otp.TOTP{}, now-2), wantStep: now - 2, wantOK: true},
		{name: "negative skew rejects previous", totp: otp.TOTP{Skew: -1}, code: code(otp.TOTP{}, now-1)},
		{name: "negative skew accepts current", totp: otp.TOTP{Skew: -1}, code: code(otp.TOTP{}, now), wantStep: now, wantOK: true},
		{name: "replay of same step", code: code(otp.TOTP{}, now), lastStep: now},
		{name: "older than last step", code: code(otp.TOTP{}, now-1), lastStep: now},
		{name: "newer than last step", code: code(otp.TOTP{}, now+1), lastStep: now, wantStep: now + 1, wantOK: true},
		{name: "last step in the future", code: code(otp.TOTP{}, now), lastStep: now + 5},
		{name: "spaces ignored", code: code(otp.TOTP{}, now)[:3] + " " + code(otp.TOTP{}, now)[3:], wantStep: now, wantOK: true},
		{name: "surrounding spaces ignored", code: " " + code(otp.TOTP{}, now) + " ", wantStep: now, wantOK: true},
		{name: "wrong code", code: "000000"},
		{name: "too short", code: code(otp.TOTP{}, now)[:5]},
		{name: "too long", code: code(otp.TOTP{}, now) + "0"},
		{name: "letters", code: "12345a"},
		{name: "hyphen", code: "123-456"},
		{name: "empty", code: ""},
		{name: "very long", code: strings.Repeat(" ", 25)},
		{name: "eight digits", totp: otp.TOTP{Digits: 8}, code: "14050471", wantStep: now, wantOK: true},
		{name: "six digits against eight", totp: otp.TOTP{Digits: 8}, code: "050471"},
		{name: "empty secret", secret: []byte{}, code: otp.TOTP{}.Code(nil, now)},
		{name: "short secret", secret: []byte("123456789"), code: otp.TOTP{}.Code([]byte("123456789"), now)},
		{name: "minimum secret", secret: []byte("1234567890"), code: otp.TOTP{}.Code([]byte("1234567890"), now), wantStep: now, wantOK: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := secret
			if tt.secret != nil {
				s = tt.secret
			}

			step, ok := tt.totp.Verify(s, tt.code, at, tt.lastStep)
			if step != tt.wantStep || ok != tt.wantOK {
				t.Errorf("Verify = %d, %v; want %d, %v", step, ok, tt.wantStep, tt.wantOK)
			}
		})
	}
}

func TestVerifyBeforeEpoch(t *testing.T) {
	t.Parallel()

	var totp otp.TOTP

	secret := []byte(rfcSecret)
	// At step 0 the window reaches step -1, which is never accepted.
	if _, ok := totp.Verify(secret, totp.Code(secret, -1), time.Unix(0, 0), -10); ok {
		t.Error("Verify accepted a negative step")
	}

	if step, ok := totp.Verify(secret, totp.Code(secret, 0), time.Unix(0, 0), -10); !ok || step != 0 {
		t.Errorf("Verify = %d, %v; want 0, true", step, ok)
	}
}

func TestNewSecret(t *testing.T) {
	t.Parallel()

	t.Run("crypto rand by default", func(t *testing.T) {
		t.Parallel()

		a, err := otp.TOTP{}.NewSecret(nil)
		if err != nil {
			t.Fatal(err)
		}

		b, err := otp.TOTP{}.NewSecret(nil)
		if err != nil {
			t.Fatal(err)
		}

		if len(a) != otp.DefaultSecretSize || len(b) != otp.DefaultSecretSize {
			t.Fatalf("lengths %d, %d; want %d", len(a), len(b), otp.DefaultSecretSize)
		}

		if bytes.Equal(a, b) {
			t.Error("two secrets are equal")
		}
	})

	t.Run("size and reader", func(t *testing.T) {
		t.Parallel()

		got, err := otp.TOTP{SecretSize: 32}.NewSecret(strings.NewReader(strings.Repeat("k", 40)))
		if err != nil {
			t.Fatal(err)
		}

		if string(got) != strings.Repeat("k", 32) {
			t.Errorf("secret = %q", got)
		}
	})

	t.Run("short reader", func(t *testing.T) {
		t.Parallel()

		_, err := otp.TOTP{}.NewSecret(strings.NewReader("short"))
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("err = %v, want io.ErrUnexpectedEOF", err)
		}
	})
}

func TestInvalidSettingsPanic(t *testing.T) {
	t.Parallel()

	at := time.Unix(0, 0)
	tests := []struct {
		name string
		call func()
	}{
		{name: "digits 5", call: func() { otp.TOTP{Digits: 5}.Code(nil, 0) }},
		{name: "digits 9", call: func() { otp.TOTP{Digits: 9}.Verify(nil, "", at, 0) }},
		{name: "negative digits", call: func() { _, _ = otp.TOTP{Digits: -6}.URI(nil, "", "a") }},
		{name: "sub-second period", call: func() { otp.TOTP{Period: 1500 * time.Millisecond}.Step(at) }},
		{name: "negative period", call: func() { otp.TOTP{Period: -time.Second}.Step(at) }},
		{name: "skew above max", call: func() { otp.TOTP{Skew: otp.MaxSkew + 1}.Verify(nil, "", at, 0) }},
		{name: "short secret size", call: func() { _, _ = otp.TOTP{SecretSize: 10}.NewSecret(nil) }},
		{name: "negative recovery count", call: func() { _, _ = otp.RecoveryCodes{Count: -1}.Generate(nil) }},
		{name: "short recovery length", call: func() { _, _ = otp.RecoveryCodes{Length: 12}.Generate(nil) }},
		{name: "long recovery length", call: func() { _, _ = otp.RecoveryCodes{Length: 65}.Generate(nil) }},
		{name: "short hmac key", call: func() { otp.RecoveryHMAC([]byte("short"), "u") }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()

			tt.call()
		})
	}
}

func TestURI(t *testing.T) {
	t.Parallel()

	secret := []byte("Hello!\xde\xad\xbe\xef")
	tests := []struct {
		name    string
		totp    otp.TOTP
		issuer  string
		account string
		want    string
		wantErr error
	}{
		{
			name:    "default",
			issuer:  "Example",
			account: "alice@example.com",
			want:    "otpauth://totp/Example:alice@example.com?secret=JBSWY3DPEHPK3PXP&issuer=Example&algorithm=SHA1&digits=6&period=30",
		},
		{
			name:    "spaces and specials",
			issuer:  "Example Co & Sons",
			account: "alice smith/ops?x",
			want:    "otpauth://totp/Example%20Co%20&%20Sons:alice%20smith%2Fops%3Fx?secret=JBSWY3DPEHPK3PXP&issuer=Example%20Co%20%26%20Sons&algorithm=SHA1&digits=6&period=30",
		},
		{
			name:    "plus in label",
			issuer:  "Example+Co",
			account: "alice+tag@example.com",
			want:    "otpauth://totp/Example%2BCo:alice%2Btag@example.com?secret=JBSWY3DPEHPK3PXP&issuer=Example%2BCo&algorithm=SHA1&digits=6&period=30",
		},
		{
			name:    "no issuer",
			account: "alice",
			want:    "otpauth://totp/alice?secret=JBSWY3DPEHPK3PXP&algorithm=SHA1&digits=6&period=30",
		},
		{
			name:    "custom settings",
			totp:    otp.TOTP{Digits: 8, Period: time.Minute},
			issuer:  "Example",
			account: "bob",
			want:    "otpauth://totp/Example:bob?secret=JBSWY3DPEHPK3PXP&issuer=Example&algorithm=SHA1&digits=8&period=60",
		},
		{name: "empty account", issuer: "Example", wantErr: otp.ErrInvalidLabel},
		{name: "colon in issuer", issuer: "Ex:ample", account: "bob", wantErr: otp.ErrInvalidLabel},
		{name: "colon in account", issuer: "Example", account: "bob:1", wantErr: otp.ErrInvalidLabel},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := tt.totp.URI(secret, tt.issuer, tt.account)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}

			if got != tt.want {
				t.Errorf("URI =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

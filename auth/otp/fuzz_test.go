package otp_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/otp"
)

func FuzzVerify(f *testing.F) {
	f.Add([]byte(rfcSecret), "287082", int64(59), int64(0), 0)
	f.Add([]byte(rfcSecret), "94287082", int64(59), int64(0), 8)
	f.Add([]byte(rfcSecret), " 287 082 ", int64(59), int64(1), 6)
	f.Add([]byte("short"), "000000", int64(-100), int64(-5), 7)
	f.Add([]byte(rfcSecret), "12345\xff", int64(1111111111), int64(0), 0)

	f.Fuzz(func(t *testing.T, secret []byte, code string, unix, lastStep int64, digits int) {
		totp := otp.TOTP{Digits: []int{0, 6, 7, 8}[uint(digits)%4]}
		at := time.Unix(unix%(1<<40), 0)

		step, ok := totp.Verify(secret, code, at, lastStep)
		if !ok {
			if step != 0 {
				t.Fatalf("rejected code returned step %d", step)
			}

			return
		}

		now := totp.Step(at)
		if step <= lastStep || step < 0 || step < now-otp.DefaultSkew || step > now+otp.DefaultSkew {
			t.Fatalf("accepted step %d outside window around %d after %d", step, now, lastStep)
		}

		if want := totp.Code(secret, step); strings.ReplaceAll(code, " ", "") != want {
			t.Fatalf("accepted %q for step %d, whose code is %q", code, step, want)
		}

		if len(secret) < otp.MinSecretSize {
			t.Fatalf("accepted a %d-byte secret", len(secret))
		}

		if _, again := totp.Verify(secret, code, at, step); again && totp.Code(secret, step+1) != totp.Code(secret, step) {
			t.Fatal("replay accepted")
		}
	})
}

func FuzzNormalizeRecovery(f *testing.F) {
	f.Add("7k3m-q9xd-2fha-8wzn")
	f.Add(" OIL- \t\n")
	f.Add("é_\xff")

	f.Fuzz(func(t *testing.T, code string) {
		norm := otp.NormalizeRecovery(code)
		if otp.NormalizeRecovery(norm) != norm {
			t.Fatalf("not idempotent: %q -> %q", code, norm)
		}

		if strings.ContainsAny(norm, " \t\r\n-ABCDEFGHIJKLMNOPQRSTUVWXYZoil") {
			t.Fatalf("%q keeps a character it should drop or map", norm)
		}

		if len(norm) > len(code) {
			t.Fatalf("output %d bytes longer than input %d", len(norm), len(code))
		}

		digest := func(s string) []byte { return []byte(s) }
		if _, ok := otp.MatchRecovery(digest, code, [][]byte{[]byte(norm)}); ok != (norm != "" && len(norm) <= otp.MaxRecoveryLength) {
			t.Fatalf("MatchRecovery against its own normal form = %v", ok)
		}
	})
}

func FuzzDecodeSecret(f *testing.F) {
	f.Add("JBSWY3DPEHPK3PXP")
	f.Add("jbsw y3dp-ehpk 3pxp==")
	f.Add("ME==ME")
	f.Add("A")
	f.Add("2\r")

	f.Fuzz(func(t *testing.T, s string) {
		secret, err := otp.DecodeSecret(s)
		if err != nil {
			return
		}

		again, err := otp.DecodeSecret(otp.EncodeSecret(secret))
		if err != nil || !bytes.Equal(again, secret) {
			t.Fatalf("round trip of %q failed: %x, %v", s, again, err)
		}
	})
}

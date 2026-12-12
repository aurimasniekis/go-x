package otp_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/otp"
)

func BenchmarkVerify(b *testing.B) {
	var totp otp.TOTP

	secret := []byte(rfcSecret)
	at := time.Unix(1111111111, 0)
	code := totp.Code(secret, totp.Step(at))

	for b.Loop() {
		totp.Verify(secret, code, at, 0)
	}
}

func BenchmarkGenerateRecovery(b *testing.B) {
	var rc otp.RecoveryCodes

	for b.Loop() {
		_, _ = rc.Generate(nil)
	}
}

func BenchmarkMatchRecovery(b *testing.B) {
	digest := otp.RecoveryHMAC(bytes.Repeat([]byte{1}, 32), "usr_1")
	codes, _ := otp.RecoveryCodes{}.Generate(nil)
	stored := make([][]byte, len(codes))

	for i, c := range codes {
		stored[i] = digest(otp.NormalizeRecovery(c))
	}

	for b.Loop() {
		otp.MatchRecovery(digest, codes[9], stored)
	}
}

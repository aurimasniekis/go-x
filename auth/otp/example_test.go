package otp_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/auth/otp"
)

// Enroll a user: generate a secret, show it as a QR code (the URI) and for
// manual entry, then turn the factor on only after the user proves their
// app works by entering a first code. Tests pass a fixed reader; real code
// passes nil to use crypto/rand.
func Example_enroll() {
	var totp otp.TOTP // 6 digits, 30 s, ±1 step

	secret, err := totp.NewSecret(strings.NewReader("an example key, 20 B"))
	if err != nil {
		panic(err)
	}

	uri, err := totp.URI(secret, "Example", "alice@example.com")
	if err != nil {
		panic(err)
	}

	fmt.Println(uri)
	fmt.Println(otp.EncodeSecret(secret))

	// The user scans the QR code and types the code their app shows.
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	typed := totp.Code(secret, totp.Step(now))

	step, ok := totp.Verify(secret, typed, now, 0)
	fmt.Println(ok)
	// Seal and store secret, and store step as the user's last used step.
	_ = step

	// Output:
	// otpauth://totp/Example:alice@example.com?secret=MFXCAZLYMFWXA3DFEBVWK6JMEAZDAICC&issuer=Example&algorithm=SHA1&digits=6&period=30
	// MFXCAZLYMFWXA3DFEBVWK6JMEAZDAICC
	// true
}

// Sign in with a code: pass the last step the user redeemed, and store the
// step Verify returns, so the same code cannot be used twice.
func ExampleTOTP_Verify() {
	var totp otp.TOTP

	secret := []byte("12345678901234567890")
	now := time.Unix(1111111111, 0)
	code := totp.Code(secret, totp.Step(now)) // what the user's app shows

	var lastStep int64 // loaded with the user; 0 before the first use

	step, ok := totp.Verify(secret, code, now, lastStep)
	fmt.Println(ok)

	lastStep = step // UPDATE ... SET last_step = step WHERE last_step = lastStep

	// The same code again, a few seconds later: rejected as a replay.
	_, ok = totp.Verify(secret, code, now.Add(5*time.Second), lastStep)
	fmt.Println(ok)

	// Output:
	// true
	// false
}

// Code computes the RFC 6238 test vectors (Appendix B, SHA-1, 8 digits).
func ExampleTOTP_Code() {
	totp := otp.TOTP{Digits: 8}
	secret := []byte("12345678901234567890")

	for _, unix := range []int64{59, 1111111109, 2000000000} {
		fmt.Println(totp.Code(secret, totp.Step(time.Unix(unix, 0))))
	}

	// Output:
	// 94287082
	// 07081804
	// 69279037
}

// URI builds the otpauth:// text for the QR code. Settings other than the
// defaults are part of the URI, so the app computes matching codes.
func ExampleTOTP_URI() {
	totp := otp.TOTP{Digits: 8, Period: time.Minute}

	uri, err := totp.URI([]byte("12345678901234567890"), "Example Co", "bob")
	if err != nil {
		panic(err)
	}

	fmt.Println(uri)

	// Output:
	// otpauth://totp/Example%20Co:bob?secret=GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ&issuer=Example%20Co&algorithm=SHA1&digits=8&period=60
}

// DecodeSecret reads a secret the way people type it: grouped, in lower
// case, with or without padding.
func ExampleDecodeSecret() {
	secret, err := otp.DecodeSecret("gezd gnbv gy3t qojq gezd gnbv gy3t qojq")
	if err != nil {
		panic(err)
	}

	fmt.Printf("%s\n", secret)

	// Output:
	// 12345678901234567890
}

// Generate recovery codes, show them once, and store only their keyed
// digests. The example seeds a deterministic reader; real code passes nil.
func ExampleRecoveryCodes_Generate() {
	rc := otp.RecoveryCodes{Count: 3}

	codes, err := rc.Generate(rand.NewChaCha8([32]byte{}))
	if err != nil {
		panic(err)
	}

	key := bytes.Repeat([]byte{0x42}, 32) // load from your key store
	digest := otp.RecoveryHMAC(key, "usr_1")

	stored := make([][]byte, len(codes))
	for i, c := range codes {
		stored[i] = digest(otp.NormalizeRecovery(c))
	}

	fmt.Println(strings.Join(codes, "\n"))
	fmt.Println(len(stored), "digests stored")

	// Output:
	// s7ye-dpac-tf1y-677b
	// vvz3-w11y-4axa-8rmm
	// depf-dxrk-cmjy-nf3x
	// 3 digests stored
}

// Redeem a recovery code: match it against the user's unused digests,
// then mark the matched one used.
func ExampleMatchRecovery() {
	digest := otp.RecoveryHMAC(bytes.Repeat([]byte{0x42}, 32), "usr_1")
	stored := [][]byte{
		digest(otp.NormalizeRecovery("0123-4567-89ab-cdef")),
		digest(otp.NormalizeRecovery("ghjk-mnpq-rstv-wxyz")),
	}

	// Users type codes in any case, with or without hyphens.
	i, ok := otp.MatchRecovery(digest, "GHJK MNPQ RSTV WXYZ", stored)
	fmt.Println(i, ok)

	stored[i] = nil // in the database: mark used, only if still unused

	_, ok = otp.MatchRecovery(digest, "ghjk-mnpq-rstv-wxyz", stored)
	fmt.Println(ok)

	// Output:
	// 1 true
	// false
}

// Redeem a recovery code stored under a rotated-out key. The key index
// tells which key matched, so the caller can store the code again under
// the current key.
func ExampleMatchRecoveryAny() {
	current := otp.RecoveryHMAC(bytes.Repeat([]byte{0x42}, 32), "usr_1")
	rotated := otp.RecoveryHMAC(bytes.Repeat([]byte{0x41}, 32), "usr_1")

	stored := [][]byte{
		current(otp.NormalizeRecovery("0123-4567-89ab-cdef")),
		rotated(otp.NormalizeRecovery("ghjk-mnpq-rstv-wxyz")),
	}

	// The current key goes first; older keys follow.
	digests := []func(string) []byte{current, rotated}

	i, key, ok := otp.MatchRecoveryAny(digests, "GHJK MNPQ RSTV WXYZ", stored)
	fmt.Println(i, key, ok)

	if key > 0 {
		// Mark stored[i] used and store this digest instead.
		stored[i] = current(otp.NormalizeRecovery("GHJK MNPQ RSTV WXYZ"))
	}

	i, key, ok = otp.MatchRecoveryAny(digests, "ghjk-mnpq-rstv-wxyz", stored)
	fmt.Println(i, key, ok)

	// Output:
	// 1 1 true
	// 1 0 true
}

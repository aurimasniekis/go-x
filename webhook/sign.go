package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
)

// DefaultTolerance is how far a signature time may be from now when
// [Verify] is given no tolerance.
const DefaultTolerance = 5 * time.Minute

const (
	maxHeaderLen  = 1024
	maxSignatures = 5
	maxTimeDigits = 12
)

// Sign returns the signature header value for body signed at the given time:
//
//	t=<unix seconds>,v1=<hex HMAC-SHA256 of "<t>.<body>">
//
// with one v1 per non-empty secret, in order (two while a secret is being
// rotated). The HMAC key is the secret's bytes as they are; for a secret
// made by [Hooks.CreateEndpoint], the bytes of the string it returned. With
// no secret the value has no v1 and [Verify] refuses it. [Verify] also
// refuses more than five signatures and times before 1970.
func Sign(at time.Time, body []byte, secrets ...[]byte) string {
	t := strconv.FormatInt(at.Unix(), 10)
	var b strings.Builder
	b.WriteString("t=" + t)
	for _, s := range secrets {
		if len(s) == 0 {
			continue
		}
		b.WriteString(",v1=" + hex.EncodeToString(mac(s, t, body)))
	}
	return b.String()
}

func mac(secret []byte, t string, body []byte) []byte {
	h := hmac.New(sha256.New, secret)
	_, _ = h.Write([]byte(t + ".")) // hash writes never fail
	_, _ = h.Write(body)
	return h.Sum(nil)
}

// Verify checks a signature header made by [Sign] against the raw request
// body. Receivers call it before parsing the body. It accepts the header when
// any v1 matches secret, compared in constant time, and only then checks that
// t is within tolerance of now, past or future; zero or a negative tolerance
// means [DefaultTolerance]. Unknown keys in the header are ignored.
//
// It returns an error wrapping [ErrMalformed] for a header over 1024 bytes,
// with more than five v1 values, without t or v1, or with a part it cannot
// parse; [ErrSignature] when nothing matches or secret is empty; and
// [ErrExpired] for a genuine signature outside the tolerance.
//
// A signature stays valid for the whole tolerance, so a receiver that must
// not act twice also remembers the event "id" of the body.
func Verify(secret []byte, header string, body []byte, now time.Time, tolerance time.Duration) error {
	t, sigs, ok := parseHeader(header)
	if !ok {
		return fail(apperr.CodeInvalid, ErrMalformed, "malformed signature header")
	}
	if len(secret) == 0 {
		return fail(apperr.CodeUnauthenticated, ErrSignature, "signature mismatch")
	}
	want := mac(secret, t, body)
	match := false
	for _, s := range sigs {
		if hmac.Equal(s, want) {
			match = true
		}
	}
	if !match {
		return fail(apperr.CodeUnauthenticated, ErrSignature, "signature mismatch")
	}
	if tolerance <= 0 {
		tolerance = DefaultTolerance
	}
	sec, _ := strconv.ParseInt(t, 10, 64) // parseHeader checked the digits
	if d := now.Sub(time.Unix(sec, 0)); d > tolerance || d < -tolerance {
		return fail(apperr.CodeUnauthenticated, ErrExpired, "signature expired")
	}
	return nil
}

// parseHeader returns the time, as written, and the v1 signatures.
func parseHeader(header string) (t string, sigs [][]byte, ok bool) {
	if len(header) > maxHeaderLen {
		return "", nil, false
	}
	for part := range strings.SplitSeq(header, ",") {
		key, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			return "", nil, false
		}
		switch key {
		case "t":
			if t != "" || value == "" || len(value) > maxTimeDigits || strings.Trim(value, "0123456789") != "" {
				return "", nil, false
			}
			t = value
		case "v1":
			sig, err := hex.DecodeString(value)
			if err != nil || len(sig) != sha256.Size || len(sigs) == maxSignatures {
				return "", nil, false
			}
			sigs = append(sigs, sig)
		}
	}
	return t, sigs, t != "" && len(sigs) > 0
}

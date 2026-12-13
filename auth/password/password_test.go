package password_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/password"
)

// cheap are tiny parameters that keep tests fast. Never use them for real
// passwords.
func cheap() password.Params {
	return password.Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 16, SaltLen: 16}
}

func newHasher(tb testing.TB, opts ...password.Option) *password.Hasher {
	tb.Helper()
	h, err := password.New(append([]password.Option{password.WithParams(cheap())}, opts...)...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	return h
}

// Reference vectors of the Argon2 reference implementation
// (github.com/P-H-C/phc-winner-argon2, src/test.c, Argon2id, version 19),
// password "password", salt "somesalt", 32-byte key.
func TestKnownAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		params password.Params
		phc    string
	}{
		{
			name:   "m=64MiB t=2 p=1",
			params: password.Params{Memory: 65536, Time: 2, Threads: 1, KeyLen: 32, SaltLen: 8},
			phc:    "$argon2id$v=19$m=65536,t=2,p=1$c29tZXNhbHQ$CTFhFdXPJO1aFaMaO6Mm5c8y7cJHAph8ArZWb2GRPPc",
		},
		{
			name:   "m=256KiB t=2 p=1",
			params: password.Params{Memory: 256, Time: 2, Threads: 1, KeyLen: 32, SaltLen: 8},
			phc:    "$argon2id$v=19$m=256,t=2,p=1$c29tZXNhbHQ$nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4",
		},
		{
			name:   "m=256KiB t=2 p=2",
			params: password.Params{Memory: 256, Time: 2, Threads: 2, KeyLen: 32, SaltLen: 8},
			phc:    "$argon2id$v=19$m=256,t=2,p=2$c29tZXNhbHQ$bQk8UB/VmZZF4Oo79iDXuL5/0ttZwg2f/5U52iv1cDc",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, err := password.New(
				password.WithParams(tt.params),
				password.WithMinLength(1),
				password.WithRand(strings.NewReader("somesalt")),
			)
			if err != nil {
				t.Fatal(err)
			}
			got, err := h.Hash(t.Context(), "password")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.phc {
				t.Errorf("Hash = %s, want %s", got, tt.phc)
			}
			ok, rehash, err := h.Verify(t.Context(), tt.phc, "password")
			if err != nil || !ok || rehash {
				t.Errorf("Verify = %v, %v, %v; want true, false, nil", ok, rehash, err)
			}
			ok, _, err = h.Verify(t.Context(), tt.phc, "passwore")
			if err != nil || ok {
				t.Errorf("Verify(wrong) = %v, %v; want false, nil", ok, err)
			}
		})
	}
}

func TestNormalize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		opts    []password.Option
		in      string
		want    string
		wantErr error
	}{
		{name: "ascii", in: "correct horse battery", want: "correct horse battery"},
		{name: "spaces kept", in: "  twelve chars  ", want: "  twelve chars  "},
		{name: "composed and decomposed agree", in: "cafe\u0301 au lait!", want: "caf\u00e9 au lait!"},
		{name: "full-width folded", in: "\uff50\uff41\uff53\uff53\uff57\uff4f\uff52\uff44\uff11\uff12\uff13\uff14", want: "password1234"},
		{name: "ligature folded", in: "\ufb01refly-at-night", want: "firefly-at-night"},
		{name: "min counts characters not bytes", in: strings.Repeat("\u732b", 12), want: strings.Repeat("\u732b", 12)},
		{name: "one character short", in: "elevenchars", wantErr: password.ErrTooShort},
		{name: "empty", in: "", wantErr: password.ErrTooShort},
		{name: "min after normalization", opts: []password.Option{password.WithMinLength(4)}, in: "e\u0301e\u0301e\u0301", wantErr: password.ErrTooShort},
		{name: "NUL", in: "twelve chars\x00", wantErr: password.ErrInvalidCharacters},
		{name: "invalid UTF-8", in: "twelve chars\xff", wantErr: password.ErrInvalidCharacters},
		{name: "unassigned code point", in: "twelve chars\u0378", wantErr: password.ErrInvalidCharacters},
		{name: "noncharacter", in: "twelve chars\uffff", wantErr: password.ErrInvalidCharacters},
		{name: "private use allowed", in: "twelve chars\ue000", want: "twelve chars\ue000"},
		{name: "exactly max", in: strings.Repeat("a", 1024), want: strings.Repeat("a", 1024)},
		{name: "one byte over max", in: strings.Repeat("a", 1025), wantErr: password.ErrTooLong},
		{name: "over max after normalization", opts: []password.Option{password.WithMinLength(1), password.WithMaxBytes(32)}, in: "\ufdfa", wantErr: password.ErrTooLong},
		{name: "over pre-normalization bound", opts: []password.Option{password.WithMaxBytes(16)}, in: strings.Repeat("e\u0301", 13), wantErr: password.ErrTooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHasher(t, tt.opts...)
			got, err := h.Normalize(tt.in)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Normalize error = %v, want %v", err, tt.wantErr)
			}
			if string(got) != tt.want {
				t.Errorf("Normalize = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLengthErrors(t *testing.T) {
	t.Parallel()
	h := newHasher(t, password.WithMinLength(10), password.WithMaxBytes(20))

	_, err := h.Normalize("short")
	if short, ok := errors.AsType[*password.TooShortError](err); !ok || short.Min != 10 {
		t.Errorf("Normalize(short) = %v, want *TooShortError{Min: 10}", err)
	}
	if err == nil || err.Error() != "password: shorter than 10 characters" {
		t.Errorf("message = %v", err)
	}

	_, err = h.Normalize(strings.Repeat("x", 21))
	if long, ok := errors.AsType[*password.TooLongError](err); !ok || long.Max != 20 {
		t.Errorf("Normalize(long) = %v, want *TooLongError{Max: 20}", err)
	}
	if err == nil || err.Error() != "password: longer than 20 bytes" {
		t.Errorf("message = %v", err)
	}
}

func TestHashVerify(t *testing.T) {
	t.Parallel()
	h := newHasher(t)
	ctx := t.Context()
	const typed = "caf\u00e9 au lait!"

	a, err := h.Hash(ctx, typed)
	if err != nil {
		t.Fatal(err)
	}
	b, err := h.Hash(ctx, typed)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Error("two hashes of one password are equal; salts are not random")
	}
	if !strings.HasPrefix(a, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Errorf("Hash = %s, want the cheap parameters in PHC form", a)
	}

	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{name: "same", input: typed, want: true},
		{name: "decomposed spelling", input: "cafe\u0301 au lait!", want: true},
		{name: "wrong", input: "cafe au lait!", want: false},
		{name: "prefix", input: "caf\u00e9 au lait", want: false},
		{name: "empty", input: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ok, rehash, err := h.Verify(t.Context(), a, tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if ok != tt.want || rehash {
				t.Errorf("Verify = %v, %v; want %v, false", ok, rehash, tt.want)
			}
		})
	}
}

func TestHashRejectsBadPasswords(t *testing.T) {
	t.Parallel()
	h := newHasher(t)
	tests := []struct {
		name  string
		input string
		want  error
	}{
		{name: "short", input: "too short", want: password.ErrTooShort},
		{name: "NUL", input: "twelve chars\x00", want: password.ErrInvalidCharacters},
		{name: "long", input: strings.Repeat("a", 1025), want: password.ErrTooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := h.Hash(t.Context(), tt.input); !errors.Is(err, tt.want) {
				t.Errorf("Hash error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestVerifyIgnoresMinimum(t *testing.T) {
	t.Parallel()
	old := newHasher(t, password.WithMinLength(4))
	phc, err := old.Hash(t.Context(), "four")
	if err != nil {
		t.Fatal(err)
	}
	h := newHasher(t, password.WithMinLength(12))
	ok, _, err := h.Verify(t.Context(), phc, "four")
	if err != nil || !ok {
		t.Errorf("Verify = %v, %v; a raised minimum must not lock out existing users", ok, err)
	}
}

func TestUnassignedCodePoints(t *testing.T) {
	t.Parallel()
	h := newHasher(t)
	input := "twelve chars\u0378"
	if _, err := h.Hash(t.Context(), input); !errors.Is(err, password.ErrInvalidCharacters) {
		t.Errorf("Hash error = %v, want ErrInvalidCharacters", err)
	}
	// Verify must not reject it: such a password may already be stored.
	phc, err := h.Hash(t.Context(), "a different password")
	if err != nil {
		t.Fatal(err)
	}
	ok, _, err := h.Verify(t.Context(), phc, input)
	if err != nil || ok {
		t.Errorf("Verify = %v, %v; want false, nil", ok, err)
	}
}

func TestVerifyRejectsBadPasswords(t *testing.T) {
	t.Parallel()
	h := newHasher(t)
	phc, err := h.Hash(t.Context(), "a good long password")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		input string
		want  error
	}{
		{name: "NUL", input: "a good long password\x00", want: password.ErrInvalidCharacters},
		{name: "truncated UTF-8", input: "a good long password\xc3", want: password.ErrInvalidCharacters},
		{name: "long", input: strings.Repeat("a", 1025), want: password.ErrTooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ok, rehash, err := h.Verify(t.Context(), phc, tt.input)
			if !errors.Is(err, tt.want) || ok || rehash {
				t.Errorf("Verify = %v, %v, %v; want false, false, %v", ok, rehash, err, tt.want)
			}
		})
	}
}

func TestVerifyMalformed(t *testing.T) {
	t.Parallel()
	const (
		salt = "c29tZXNhbHQ"
		key  = "nf65EOgLrQMR/uIPnA4rEsF5h7TKyQwu9U1bMCHGi/4"
		pre  = "$argon2id$v=19$"
	)
	valid := pre + "m=256,t=2,p=1$" + salt + "$" + key
	tests := []struct {
		name string
		phc  string
		want error
	}{
		{name: "empty", phc: "", want: password.ErrMalformedHash},
		{name: "plain text", phc: "password", want: password.ErrMalformedHash},
		{name: "no leading dollar", phc: valid[1:], want: password.ErrMalformedHash},
		{name: "trailing dollar", phc: valid + "$", want: password.ErrMalformedHash},
		{name: "missing key", phc: pre + "m=256,t=2,p=1$" + salt, want: password.ErrMalformedHash},
		{name: "missing version", phc: "$argon2id$m=256,t=2,p=1$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "bad version field", phc: "$argon2id$x=19$m=256,t=2,p=1$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "version not a number", phc: "$argon2id$v=1a$m=256,t=2,p=1$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "parameters reordered", phc: pre + "t=2,m=256,p=1$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "extra parameter", phc: pre + "m=256,t=2,p=1,keyid=a$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "missing parameter", phc: pre + "m=256,t=2$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "leading zero", phc: pre + "m=0256,t=2,p=1$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "plus sign", phc: pre + "m=+256,t=2,p=1$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "space", phc: pre + "m=256, t=2,p=1$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "overflow", phc: pre + "m=4294967296,t=2,p=1$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "threads overflow uint8", phc: pre + "m=256,t=2,p=256$" + salt + "$" + key, want: password.ErrMalformedHash},
		{name: "padded base64", phc: pre + "m=256,t=2,p=1$" + salt + "=$" + key, want: password.ErrMalformedHash},
		{name: "url-safe base64", phc: pre + "m=256,t=2,p=1$" + salt + "$" + strings.ReplaceAll(key, "/", "_"), want: password.ErrMalformedHash},
		{name: "line break in base64", phc: pre + "m=256,t=2,p=1$c29tZX\nNhbHQ$" + key, want: password.ErrMalformedHash},
		{name: "non-canonical trailing bits", phc: pre + "m=256,t=2,p=1$c29tZXNhbHR$" + key, want: password.ErrMalformedHash},
		{name: "empty salt", phc: pre + "m=256,t=2,p=1$$" + key, want: password.ErrMalformedHash},
		{name: "too long", phc: valid + strings.Repeat("A", 300), want: password.ErrMalformedHash},
		{name: "bcrypt", phc: "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy", want: password.ErrMalformedHash},
		{name: "argon2i", phc: "$argon2i$v=19$m=256,t=2,p=1$" + salt + "$" + key, want: password.ErrUnsupportedHash},
		{name: "argon2d", phc: "$argon2d$v=19$m=256,t=2,p=1$" + salt + "$" + key, want: password.ErrUnsupportedHash},
		{name: "version 16", phc: "$argon2id$v=16$m=256,t=2,p=1$" + salt + "$" + key, want: password.ErrUnsupportedHash},
		{name: "salt too short", phc: pre + "m=256,t=2,p=1$c29tZQ$" + key, want: password.ErrUnsupportedHash},
		{name: "key too short", phc: pre + "m=256,t=2,p=1$" + salt + "$c29tZXNhbHQ", want: password.ErrUnsupportedHash},
		{name: "memory above bound", phc: pre + "m=1048577,t=2,p=1$" + salt + "$" + key, want: password.ErrUnsupportedHash},
		{name: "memory below 8 per lane", phc: pre + "m=15,t=2,p=2$" + salt + "$" + key, want: password.ErrUnsupportedHash},
		{name: "zero time", phc: pre + "m=256,t=0,p=1$" + salt + "$" + key, want: password.ErrUnsupportedHash},
		{name: "time above bound", phc: pre + "m=256,t=65,p=1$" + salt + "$" + key, want: password.ErrUnsupportedHash},
		{name: "zero threads", phc: pre + "m=256,t=2,p=0$" + salt + "$" + key, want: password.ErrUnsupportedHash},
	}
	h := newHasher(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ok, rehash, err := h.Verify(t.Context(), tt.phc, "password")
			if !errors.Is(err, tt.want) || ok || rehash {
				t.Fatalf("Verify = %v, %v, %v; want false, false, %v", ok, rehash, err, tt.want)
			}
			if len(tt.phc) > 8 && strings.Contains(err.Error(), tt.phc) {
				t.Errorf("error %q quotes the stored hash", err)
			}
		})
	}
	if ok, _, err := h.Verify(t.Context(), valid, "password"); err != nil || !ok {
		t.Fatalf("valid control case: Verify = %v, %v", ok, err)
	}
}

func TestVerifyNeedsRehash(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*password.Params)
		want   bool
	}{
		{name: "same parameters", change: func(*password.Params) {}, want: false},
		{name: "more memory", change: func(p *password.Params) { p.Memory *= 2 }, want: true},
		{name: "less memory", change: func(p *password.Params) { p.Memory = 32 }, want: true},
		{name: "more passes", change: func(p *password.Params) { p.Time++ }, want: true},
		{name: "more lanes", change: func(p *password.Params) { p.Threads++ }, want: true},
		{name: "longer key", change: func(p *password.Params) { p.KeyLen = 32 }, want: true},
		{name: "longer salt", change: func(p *password.Params) { p.SaltLen = 32 }, want: true},
	}
	stored, err := newHasher(t).Hash(t.Context(), "a stored password")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := cheap()
			tt.change(&p)
			h, err := password.New(password.WithParams(p))
			if err != nil {
				t.Fatal(err)
			}
			ok, rehash, err := h.Verify(t.Context(), stored, "a stored password")
			if err != nil || !ok || rehash != tt.want {
				t.Errorf("Verify = %v, %v, %v; want true, %v, nil", ok, rehash, err, tt.want)
			}
			ok, rehash, err = h.Verify(t.Context(), stored, "another password")
			if err != nil || ok || rehash {
				t.Errorf("Verify(wrong) = %v, %v, %v; want false, false, nil", ok, rehash, err)
			}
		})
	}
}

func TestContextCanceled(t *testing.T) {
	t.Parallel()
	h := newHasher(t)
	phc, err := h.Hash(t.Context(), "a good long password")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.Hash(ctx, "a good long password"); !errors.Is(err, context.Canceled) {
		t.Errorf("Hash error = %v, want context.Canceled", err)
	}
	if ok, _, err := h.Verify(ctx, phc, "a good long password"); !errors.Is(err, context.Canceled) || ok {
		t.Errorf("Verify = %v, %v; want false, context.Canceled", ok, err)
	}
	h.VerifyDummy(ctx, "a good long password") // returns without work
}

type failingReader struct{}

var errNoEntropy = errors.New("no entropy")

func (failingReader) Read([]byte) (int, error) { return 0, errNoEntropy }

func TestHashRandomSourceFails(t *testing.T) {
	t.Parallel()
	h := newHasher(t, password.WithRand(failingReader{}))
	if _, err := h.Hash(t.Context(), "a good long password"); !errors.Is(err, errNoEntropy) {
		t.Errorf("Hash error = %v, want the reader's error", err)
	}
}

func TestNewRejectsBadOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []password.Option
	}{
		{name: "invalid params", opts: []password.Option{password.WithParams(password.Params{})}},
		{name: "zero min", opts: []password.Option{password.WithMinLength(0)}},
		{name: "zero max", opts: []password.Option{password.WithMaxBytes(0)}},
		{name: "zero concurrency", opts: []password.Option{password.WithConcurrency(0)}},
		{name: "nil rand", opts: []password.Option{password.WithRand(nil)}},
		{name: "min above max", opts: []password.Option{password.WithMinLength(20), password.WithMaxBytes(19)}},
		{name: "min above default max", opts: []password.Option{password.WithMinLength(password.DefaultMaxBytes + 1)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, err := password.New(tt.opts...)
			if !errors.Is(err, password.ErrInvalidConfig) || h != nil {
				t.Errorf("New = %v, %v; want nil, ErrInvalidConfig", h, err)
			}
		})
	}
}

func TestParamsValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*password.Params)
		valid  bool
	}{
		{name: "cheap", change: func(*password.Params) {}, valid: true},
		{name: "default", change: func(p *password.Params) { *p = password.DefaultParams() }, valid: true},
		{name: "OWASP minimum", change: func(p *password.Params) { *p = password.OWASPMinimumParams() }, valid: true},
		{name: "upper bounds", change: func(p *password.Params) {
			*p = password.Params{
				Memory: password.MaxMemory, Time: password.MaxTime, Threads: password.MaxThreads,
				KeyLen: password.MaxKeyLen, SaltLen: password.MaxSaltLen,
			}
		}, valid: true},
		{name: "zero", change: func(p *password.Params) { *p = password.Params{} }},
		{name: "memory below 8 per lane", change: func(p *password.Params) { p.Threads = 9 }},
		{name: "memory above max", change: func(p *password.Params) { p.Memory = password.MaxMemory + 1 }},
		{name: "zero time", change: func(p *password.Params) { p.Time = 0 }},
		{name: "time above max", change: func(p *password.Params) { p.Time = password.MaxTime + 1 }},
		{name: "threads above max", change: func(p *password.Params) { p.Threads = password.MaxThreads + 1; p.Memory = 1024 }},
		{name: "key too short", change: func(p *password.Params) { p.KeyLen = password.MinKeyLen - 1 }},
		{name: "key too long", change: func(p *password.Params) { p.KeyLen = password.MaxKeyLen + 1 }},
		{name: "salt too short", change: func(p *password.Params) { p.SaltLen = password.MinSaltLen - 1 }},
		{name: "salt too long", change: func(p *password.Params) { p.SaltLen = password.MaxSaltLen + 1 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := cheap()
			tt.change(&p)
			err := p.Validate()
			if (err == nil) != tt.valid || (err != nil && !errors.Is(err, password.ErrInvalidConfig)) {
				t.Errorf("Validate(%+v) = %v, want valid %v", p, err, tt.valid)
			}
		})
	}
}

func TestZeroHasherUsesDefaults(t *testing.T) {
	t.Parallel()
	var h password.Hasher
	if h.Params() != password.DefaultParams() {
		t.Fatalf("Params = %+v, want DefaultParams", h.Params())
	}
	if _, err := h.Normalize("elevenchars"); !errors.Is(err, password.ErrTooShort) {
		t.Errorf("default minimum: %v", err)
	}
	if _, err := h.Normalize(strings.Repeat("a", password.DefaultMaxBytes+1)); !errors.Is(err, password.ErrTooLong) {
		t.Errorf("default maximum: %v", err)
	}
	phc, err := h.Hash(t.Context(), "a good long password")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(phc, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Errorf("Hash = %s, want default parameters", phc)
	}
	ok, rehash, err := h.Verify(t.Context(), phc, "a good long password")
	if err != nil || !ok || rehash {
		t.Errorf("Verify = %v, %v, %v", ok, rehash, err)
	}
}

var errVerifyFailed = errors.New("verify failed")

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	h := newHasher(t, password.WithConcurrency(3))
	phc, err := h.Hash(t.Context(), "a shared password")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := range 16 {
		wg.Go(func() {
			if i%2 == 0 {
				_, err := h.Hash(t.Context(), "a good long password")
				errs <- err
				return
			}
			ok, _, err := h.Verify(t.Context(), phc, "a shared password")
			if err == nil && !ok {
				err = errVerifyFailed
			}
			h.VerifyDummy(t.Context(), "a shared password")
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

func TestCalibrateKeepsAllButTime(t *testing.T) {
	t.Parallel()
	base := cheap()
	p, err := password.Calibrate(t.Context(), 1, base)
	if err != nil {
		t.Fatal(err)
	}
	want := base
	want.Time = p.Time
	if p != want || p.Time < base.Time || p.Time > password.MaxTime {
		t.Errorf("Calibrate = %+v; only Time may change, within base.Time..MaxTime", p)
	}
}

func BenchmarkHash(b *testing.B) {
	var h password.Hasher
	for b.Loop() {
		if _, err := h.Hash(b.Context(), "correct horse battery staple"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkVerify(b *testing.B) {
	var h password.Hasher
	phc, err := h.Hash(b.Context(), "correct horse battery staple")
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if ok, _, err := h.Verify(b.Context(), phc, "correct horse battery staple"); err != nil || !ok {
			b.Fatal(ok, err)
		}
	}
}

func BenchmarkNormalize(b *testing.B) {
	var h password.Hasher
	pw := strings.Repeat("Caf\u00e9 \uff50\uff57 ", 20)
	for b.Loop() {
		if _, err := h.Normalize(pw); err != nil {
			b.Fatal(err)
		}
	}
}

func TestWithMaxStoredParams(t *testing.T) {
	t.Parallel()
	p := password.Params{Memory: 256, Time: 3, Threads: 2, KeyLen: 32, SaltLen: 16}
	src, err := password.New(password.WithParams(p))
	if err != nil {
		t.Fatal(err)
	}
	phc, err := src.Hash(t.Context(), "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		max    password.Params
		newErr error
	}{
		{name: "default accepts", max: password.Params{}},
		{name: "equal limits accept", max: password.Params{Memory: p.Memory, Time: p.Time, Threads: p.Threads}},
		{name: "memory too low", max: password.Params{Memory: p.Memory - 1, Time: 64, Threads: p.Threads}, newErr: password.ErrInvalidConfig},
		{name: "time too low", max: password.Params{Time: p.Time - 1}, newErr: password.ErrInvalidConfig},
		{name: "threads too low", max: password.Params{Threads: p.Threads - 1}, newErr: password.ErrInvalidConfig},
		{name: "above package maximum", max: password.Params{Memory: password.MaxMemory + 1}, newErr: password.ErrInvalidConfig},
		{name: "memory below 8 per lane", max: password.Params{Memory: 8, Threads: 2}, newErr: password.ErrInvalidConfig},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, err := password.New(password.WithParams(p), password.WithMaxStoredParams(tt.max))
			if tt.newErr != nil {
				if !errors.Is(err, tt.newErr) {
					t.Fatalf("New error = %v, want %v", err, tt.newErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			ok, _, err := h.Verify(t.Context(), phc, "correct horse battery")
			if err != nil || !ok {
				t.Fatalf("Verify = %v, %v; want true, nil", ok, err)
			}
		})
	}
}

func TestWithMaxStoredParamsRejectsStoredAboveLimit(t *testing.T) {
	t.Parallel()
	big, err := password.New(password.WithParams(password.Params{Memory: 512, Time: 2, Threads: 1, KeyLen: 32, SaltLen: 16}))
	if err != nil {
		t.Fatal(err)
	}
	phc, err := big.Hash(t.Context(), "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	small, err := password.New(
		password.WithParams(password.Params{Memory: 256, Time: 2, Threads: 1, KeyLen: 32, SaltLen: 16}),
		password.WithMaxStoredParams(password.Params{Memory: 256}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, err := small.Verify(t.Context(), phc, "correct horse battery"); ok || !errors.Is(err, password.ErrUnsupportedHash) {
		t.Fatalf("Verify = %v, %v; want ErrUnsupportedHash", ok, err)
	}
}

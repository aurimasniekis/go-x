package credential

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/aurimasniekis/go-x/redact"
)

// MaxFileSize is the largest file [File] reads.
const MaxFileSize = 64 << 10

// Func is a [Provider] that is a function. It covers sources this module does
// not import, such as a settings store, an OAuth token manager or a secret
// manager; see the providers guide. It must be safe for concurrent use.
type Func func(ctx context.Context, stale string) (Material, error)

// Material calls f.
func (f Func) Material(ctx context.Context, stale string) (Material, error) { return f(ctx, stale) }

// SourceOption configures [Static], [Env] and [File].
type SourceOption func(*source)

// WithUsername sets [Material.Username], for [Basic].
func WithUsername(name string) SourceOption {
	return func(s *source) { s.username = name }
}

// source numbers the values a built-in provider has seen, so that a version
// changes with the secret without being derived from it.
type source struct {
	username string

	mu    sync.Mutex
	value redact.Secret[string]
	n     uint64
}

func newSource(opts []SourceOption) *source {
	s := &source{}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	return s
}

func (s *source) material(value string) Material {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.n == 0 || s.value.Reveal() != value {
		s.value = redact.NewSecret(value)
		s.n++
	}
	return Material{Secret: s.value, Username: s.username, Version: strconv.FormatUint(s.n, 10)}
}

// Static returns a Provider of one fixed secret. It cannot refresh: after an
// upstream refusal it returns the same material. An empty secret is an error
// wrapping [ErrUnavailable] on every call.
func Static(secret string, opts ...SourceOption) Provider {
	s := newSource(opts)
	value := redact.NewSecret(secret)
	return Func(func(context.Context, string) (Material, error) {
		if value.Reveal() == "" {
			return Material{}, fmt.Errorf("%w: the static secret is empty", ErrUnavailable)
		}
		return s.material(value.Reveal()), nil
	})
}

// Env returns a Provider that reads the environment variable name on every
// call. An unset or empty variable is an error wrapping [ErrUnavailable].
func Env(name string, opts ...SourceOption) Provider {
	s := newSource(opts)
	return Func(func(context.Context, string) (Material, error) {
		v := os.Getenv(name)
		if v == "" {
			return Material{}, fmt.Errorf("%w: environment variable %s is unset or empty", ErrUnavailable, name)
		}
		return s.material(v), nil
	})
}

// File returns a Provider that reads the file at path on every call, so a
// rotated file takes effect with the next request. Trailing line breaks are
// not part of the secret. The version changes when the content does. Replace
// the file with a rename: a call during an in-place write can read part of it.
//
// A file that is missing, not regular, empty or larger than [MaxFileSize] is
// an error wrapping [ErrUnavailable] (and the os error). It is pure local file
// I/O: the context is not used.
func File(path string, opts ...SourceOption) Provider {
	s := newSource(opts)
	return Func(func(context.Context, string) (Material, error) {
		v, err := readSecret(path)
		if err != nil {
			return Material{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		return s.material(v), nil
	})
}

var (
	errNotRegular = errors.New("credential: secret file is not a regular file")
	errFileSize   = errors.New("credential: secret file is empty or too large")
)

func readSecret(path string) (string, error) {
	// Stat first: opening a named pipe would block.
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("credential: secret file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errNotRegular
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("credential: secret file: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return "", fmt.Errorf("credential: secret file: %w", err)
	}
	v := strings.TrimRight(string(data), "\r\n")
	if v == "" || len(data) > MaxFileSize {
		return "", errFileSize
	}
	return v, nil
}

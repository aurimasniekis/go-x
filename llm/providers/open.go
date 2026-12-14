package providers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/gemini"
	"github.com/aurimasniekis/go-x/llm/jev"
	"github.com/aurimasniekis/go-x/llm/openaichat"
	"github.com/aurimasniekis/go-x/llm/openairesponses"
)

// Option configures [Open], [FromConfig] and [OpenJev]. Options are plain
// functions, safe to share between calls.
type Option func(*settings)

type settings struct {
	key     string
	keyFunc func(context.Context) (string, error)
	fromEnv bool
	env     func(string) string
	baseURL string
	headers map[string]string
	client  *http.Client
	logger  *slog.Logger
	invalid []string
}

// WithAPIKey sets a static API key. It is overridden by [WithKeyFunc].
func WithAPIKey(key string) Option { return func(s *settings) { s.key = key } }

// WithKeyFunc sets a function called to obtain the key (rotation, vaults).
// For adapters it is called before every request; [OpenJev], whose client
// takes a fixed key, calls it once, with the ctx it was given. It takes
// precedence over [WithAPIKey] and [WithKeyFromEnv]. A nil f is an invalid
// option.
func WithKeyFunc(f func(ctx context.Context) (string, error)) Option {
	return func(s *settings) {
		if f == nil {
			s.invalid = append(s.invalid, "WithKeyFunc: nil function")
			return
		}
		s.keyFunc = f
	}
}

// WithKeyFromEnv reads the API key from the environment variable the
// config names in KeyEnv (OPENAI_API_KEY for openai, and so on), once, when
// the provider is built. If the config has no KeyEnv (local servers) it does
// nothing. If the variable is empty, building fails with [ErrMissingKey]. It
// is overridden by [WithAPIKey] and [WithKeyFunc].
func WithKeyFromEnv() Option { return func(s *settings) { s.fromEnv = true } }

// WithEnv sets the function [WithKeyFromEnv] uses to read variables. The
// default is os.Getenv. A nil lookup is an invalid option.
func WithEnv(lookup func(name string) string) Option {
	return func(s *settings) {
		if lookup == nil {
			s.invalid = append(s.invalid, "WithEnv: nil lookup")
			return
		}
		s.env = lookup
	}
}

// WithBaseURL overrides the base URL of the preset or config, for a proxy,
// a gateway or a local server on another port.
func WithBaseURL(u string) Option { return func(s *settings) { s.baseURL = u } }

// WithHeader adds a static header to every request, on top of the config's
// Headers. Gemini and Jev cannot carry headers and fail with
// [ErrInvalidConfig].
func WithHeader(name, value string) Option {
	return func(s *settings) {
		if name == "" {
			s.invalid = append(s.invalid, "WithHeader: empty name")
			return
		}
		s.headers = mergeHeaders(s.headers, map[string]string{name: value})
	}
}

// WithHTTPClient sets the HTTP client every adapter uses. The adapters'
// defaults apply when it is not given. A nil client is an invalid option.
func WithHTTPClient(c *http.Client) Option {
	return func(s *settings) {
		if c == nil {
			s.invalid = append(s.invalid, "WithHTTPClient: nil client")
			return
		}
		s.client = c
	}
}

// WithLogger sets the logger the adapters use for debug messages. The
// default is no logging. A nil logger is an invalid option.
func WithLogger(l *slog.Logger) Option {
	return func(s *settings) {
		if l == nil {
			s.invalid = append(s.invalid, "WithLogger: nil logger")
			return
		}
		s.logger = l
	}
}

func newSettings(opts []Option) (*settings, error) {
	s := &settings{env: os.Getenv}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	if len(s.invalid) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrInvalidOption, s.invalid[0])
	}
	return s, nil
}

// credentials resolves the key source: a key function, else a static key,
// else the environment. Both results are empty when none is configured.
func (s *settings) credentials(c Config) (key string, keyFunc func(context.Context) (string, error), err error) {
	switch {
	case s.keyFunc != nil:
		return "", s.keyFunc, nil
	case s.key != "":
		return s.key, nil, nil
	case s.fromEnv && c.KeyEnv != "":
		if v := s.env(c.KeyEnv); v != "" {
			return v, nil, nil
		}
		return "", nil, fmt.Errorf("%w: environment variable %s is empty for provider %q", ErrMissingKey, c.KeyEnv, c.label())
	}
	return "", nil, nil
}

// Open builds the preset called name (see [Names]; case-insensitive) as a
// [core.Provider]. It is FromConfig with Config{Preset: name}. It returns
// [ErrUnknownProvider], wrapped, for an unknown name, [ErrNotChatProvider]
// for "jev" and the errors of [FromConfig].
func Open(name string, opts ...Option) (core.Provider, error) {
	n, ok := Lookup(name)
	if !ok {
		return nil, fmt.Errorf("%w: %q (known: %v)", ErrUnknownProvider, name, Names())
	}
	return FromConfig(Config{Preset: n.Name}, opts...)
}

// FromConfig builds the provider c describes. Keys come from opts, never
// from c. Without any key option no credential is sent. Errors:
// [ErrInvalidConfig] (no or unknown Kind, unusable headers),
// [ErrUnknownProvider] (unknown Preset or Dialect), [ErrInvalidOption],
// [ErrMissingKey] and [ErrNotChatProvider] for the jev kind. Adapter errors
// for a bad base URL are caught first: a base URL that is not absolute http
// or https, a malformed header, a Kind that differs from the Preset's, or
// a Name on the gemini kind all return [ErrInvalidConfig]. Kind is
// case-insensitive.
func FromConfig(c Config, opts ...Option) (core.Provider, error) {
	s, err := newSettings(opts)
	if err != nil {
		return nil, err
	}
	c, err = c.resolve()
	if err != nil {
		return nil, err
	}
	s.apply(&c)
	if c.Kind == KindJev {
		return nil, fmt.Errorf("%w: %q is a decision client, use OpenJev", ErrNotChatProvider, c.label())
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	key, keyFunc, err := s.credentials(c)
	if err != nil {
		return nil, err
	}
	switch c.Kind {
	case KindAnthropic:
		o := []anthropic.Option{}
		if c.Name != "" {
			o = append(o, anthropic.WithName(c.Name))
		}
		if c.BaseURL != "" {
			o = append(o, anthropic.WithBaseURL(c.BaseURL))
		}
		for k, v := range c.Headers {
			o = append(o, anthropic.WithHeader(k, v))
		}
		if s.client != nil {
			o = append(o, anthropic.WithHTTPClient(s.client))
		}
		if s.logger != nil {
			o = append(o, anthropic.WithLogger(s.logger))
		}
		o = appendKey(o, key, keyFunc, anthropic.WithAPIKey, anthropic.WithKeyFunc)
		return anthropic.New(o...), nil
	case KindOpenAIChat:
		d := openaichat.Dialect{}
		if c.Dialect != "" {
			var ok bool
			if d, ok = openaichat.DialectByName(c.Dialect); !ok {
				return nil, fmt.Errorf("%w: openai-chat dialect %q", ErrUnknownProvider, c.Dialect)
			}
		}
		if c.Name != "" {
			d.Name = c.Name
		}
		o := []openaichat.Option{openaichat.WithDialect(d)}
		if c.BaseURL != "" {
			o = append(o, openaichat.WithBaseURL(c.BaseURL))
		}
		if len(c.Headers) > 0 {
			o = append(o, openaichat.WithHeaders(toHeader(c.Headers)))
		}
		if s.client != nil {
			o = append(o, openaichat.WithHTTPClient(s.client))
		}
		if s.logger != nil {
			o = append(o, openaichat.WithLogger(s.logger))
		}
		o = appendKey(o, key, keyFunc, openaichat.WithAPIKey, openaichat.WithKeyFunc)
		p, err := openaichat.New(o...)
		if err != nil {
			return nil, fmt.Errorf("providers: open %s: %w", c.label(), err)
		}
		return p, nil
	case KindOpenAIResponses:
		o := []openairesponses.Option{}
		if c.Name != "" {
			o = append(o, openairesponses.WithName(c.Name))
		}
		if c.BaseURL != "" {
			o = append(o, openairesponses.WithBaseURL(c.BaseURL))
		}
		if len(c.Headers) > 0 {
			o = append(o, openairesponses.WithHeaders(toHeader(c.Headers)))
		}
		if s.client != nil {
			o = append(o, openairesponses.WithHTTPClient(s.client))
		}
		if s.logger != nil {
			o = append(o, openairesponses.WithLogger(s.logger))
		}
		o = appendKey(o, key, keyFunc, openairesponses.WithAPIKey, openairesponses.WithKeyFunc)
		return openairesponses.New(o...), nil
	case KindGemini:
		o := []gemini.Option{}
		if c.BaseURL != "" {
			o = append(o, gemini.WithBaseURL(c.BaseURL))
		}
		if s.client != nil {
			o = append(o, gemini.WithHTTPClient(s.client))
		}
		if s.logger != nil {
			o = append(o, gemini.WithLogger(s.logger))
		}
		o = appendKey(o, key, keyFunc, gemini.WithAPIKey, gemini.WithKeyFunc)
		p, err := gemini.New(o...)
		if err != nil {
			return nil, fmt.Errorf("providers: open %s: %w", c.label(), err)
		}
		return p, nil
	case KindJev:
		return nil, fmt.Errorf("%w: %q is a decision client, use OpenJev", ErrNotChatProvider, c.Name)
	case "":
		return nil, fmt.Errorf("%w: no kind (set Kind or Preset)", ErrInvalidConfig)
	}
	return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalidConfig, c.Kind)
}

// OpenJev builds the jev preset as a [jev.Client], the decision client of
// llm/jev, which is not a [core.Provider]. Jev needs a key: without
// [WithAPIKey], [WithKeyFunc] or [WithKeyFromEnv] (JEV_API_KEY) it returns
// the jev module's invalid-option error. ctx is used only to call a key
// function. [WithHeader] is not supported and returns [ErrInvalidConfig];
// other errors are those of [FromConfig].
func OpenJev(ctx context.Context, opts ...Option) (*jev.Client, error) {
	s, err := newSettings(opts)
	if err != nil {
		return nil, err
	}
	c, _ := Lookup("jev")
	s.apply(&c)
	if err := c.validate(); err != nil {
		return nil, err
	}
	key, keyFunc, err := s.credentials(c)
	if err != nil {
		return nil, err
	}
	if keyFunc != nil {
		if key, err = keyFunc(ctx); err != nil {
			return nil, fmt.Errorf("providers: jev key: %w", err)
		}
	}
	o := []jev.Option{}
	if c.BaseURL != "" {
		o = append(o, jev.WithBaseURL(c.BaseURL))
	}
	if s.client != nil {
		o = append(o, jev.WithHTTPClient(s.client))
	}
	if s.logger != nil {
		o = append(o, jev.WithLogger(s.logger))
	}
	return jev.New(key, o...)
}

// apply layers the option overrides onto the resolved config.
func (s *settings) apply(c *Config) {
	if s.baseURL != "" {
		c.BaseURL = s.baseURL
	}
	c.Headers = mergeHeaders(c.Headers, s.headers)
}

func appendKey[O any](o []O, key string, f func(context.Context) (string, error), withKey func(string) O, withFunc func(func(context.Context) (string, error)) O) []O {
	switch {
	case f != nil:
		return append(o, withFunc(f))
	case key != "":
		return append(o, withKey(key))
	}
	return o
}

func toHeader(m map[string]string) http.Header {
	h := make(http.Header, len(m))
	for k, v := range m {
		h.Set(k, v)
	}
	return h
}

package openaistt

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/aurimasniekis/go-x/speech"
)

// Defaults of a [Client].
const (
	// Name is the default provider name in [speech.ProviderError],
	// [speech.Usage] and [Client.Name]: "openaistt".
	Name = "openaistt"
	// DefaultBaseURL is the OpenAI API address, including the version.
	DefaultBaseURL = "https://api.openai.com/v1"
	// DefaultPath is appended to the base URL to form the endpoint.
	DefaultPath = "/audio/transcriptions"
	// DefaultModel is the transcription model.
	DefaultModel = "gpt-4o-transcribe"
	// DefaultRate is the sample rate of the uploaded WAV file: 16 kHz.
	DefaultRate = 16000
)

// maxUpload is the largest upload OpenAI accepts; a bigger recording fails
// before any request is made.
const maxUpload = 25 << 20

// Client transcribes recordings with an OpenAI-compatible service. It
// implements [speech.Transcriber]; wrap it with [speech.Segmented] for live
// audio. Create it with [New]; the zero value is not usable. A Client is
// immutable and safe for concurrent use; every call makes its own request.
// It never prints its API key (see [Client.LogValue]).
type Client struct{ c *config }

var _ speech.Transcriber = Client{}

type config struct {
	key     string
	baseURL string
	path    string
	model   string
	lang    string
	prompt  string
	name    string
	rate    int
	words   bool
	temp    *float64
	http    *http.Client
	logger  *slog.Logger
	usage   func(speech.Usage)
}

// Option configures [New].
type Option func(*config)

// WithBaseURL sets the API address including its version prefix, for other
// providers, local servers, proxies and tests: an http or https URL, for
// example https://api.groq.com/openai/v1. Default [DefaultBaseURL].
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = u } }

// WithPath sets the path appended to the base URL, for servers that do not
// serve [DefaultPath] (whisper.cpp uses /inference).
func WithPath(p string) Option { return func(c *config) { c.path = p } }

// WithModel sets the model id. Default [DefaultModel]. Servers that serve a
// single model (whisper.cpp) ignore it; an empty id leaves the field out.
func WithModel(id string) Option { return func(c *config) { c.model = id } }

// WithLanguage sets the language of the audio as an ISO-639-1 code such as
// "en"; it improves accuracy and speed. Empty (the default) means automatic
// detection.
func WithLanguage(code string) Option { return func(c *config) { c.lang = code } }

// WithPrompt sets text that guides the transcription style or spells rare
// words.
func WithPrompt(p string) Option { return func(c *config) { c.prompt = p } }

// WithTemperature sets the sampling temperature, 0 to 1. Default: the
// server's.
func WithTemperature(t float64) Option { return func(c *config) { c.temp = &t } }

// WithWords asks for per-word timing (response_format=verbose_json with word
// timestamp granularity), reported in [speech.Transcript.Words]. Not every
// model or server supports it: gpt-4o-transcribe does not.
func WithWords(on bool) Option { return func(c *config) { c.words = on } }

// WithName sets the provider name reported by [Client.Name], errors and
// usage, for example "groq". Default [Name].
func WithName(name string) Option { return func(c *config) { c.name = name } }

// WithRate sets the sample rate of the uploaded WAV file; audio is resampled
// to it. Default [DefaultRate].
func WithRate(hz int) Option { return func(c *config) { c.rate = hz } }

// WithHTTPClient sets the client used for requests (transport, proxy, TLS).
// Its Timeout bounds a whole upload and response. Redirects are never
// followed (the API key would go to the other host): a copy of the client is
// used with that rule. Default is a plain [http.Client].
func WithHTTPClient(h *http.Client) Option { return func(c *config) { c.http = h } }

// WithLogger sets the logger for debug messages. It never receives the API
// key. Default: no logging.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }

// WithUsage sets a callback that receives the seconds of audio uploaded by
// every successful transcription. It is called from the goroutine that made
// the call and must not block.
func WithUsage(fn func(speech.Usage)) Option { return func(c *config) { c.usage = fn } }

// New returns a Client that authenticates with apiKey. The key may be empty
// only with a custom [WithBaseURL], for servers without authentication. It
// fails with an error wrapping [speech.ErrInvalidOption] for a missing key, a
// bad base URL or path, or a sample rate below 8000 Hz. It does no I/O.
func New(apiKey string, opts ...Option) (Client, error) {
	c := &config{
		key:     strings.TrimSpace(apiKey),
		baseURL: DefaultBaseURL,
		path:    DefaultPath,
		model:   DefaultModel,
		name:    Name,
		rate:    DefaultRate,
	}
	for _, o := range opts {
		o(c)
	}
	if c.key == "" && c.baseURL == DefaultBaseURL {
		return Client{}, fmt.Errorf("openaistt: empty API key: %w", speech.ErrInvalidOption)
	}
	if c.name == "" {
		return Client{}, fmt.Errorf("openaistt: empty provider name: %w", speech.ErrInvalidOption)
	}
	if c.rate < 8000 {
		return Client{}, fmt.Errorf("openaistt: rate %d too low: %w", c.rate, speech.ErrInvalidOption)
	}
	u, err := url.Parse(c.baseURL)
	if err != nil || u.Host == "" || u.User != nil {
		return Client{}, fmt.Errorf("openaistt: base URL: %w", speech.ErrInvalidOption)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return Client{}, fmt.Errorf("openaistt: base URL scheme %q: %w", u.Scheme, speech.ErrInvalidOption)
	}
	if !strings.HasPrefix(c.path, "/") {
		return Client{}, fmt.Errorf("openaistt: path %q must start with /: %w", c.path, speech.ErrInvalidOption)
	}
	c.baseURL = strings.TrimRight(c.baseURL, "/")
	// Never follow a redirect: the key is a custom header, which Go would
	// forward to another host. A 3xx becomes an error.
	h := http.Client{}
	if c.http != nil {
		h = *c.http
	}
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.http = &h
	return Client{c: c}, nil
}

// Name returns the provider name ([Name] unless [WithName] says otherwise);
// it identifies the provider in health reports and usage and never contains
// the key.
func (c Client) Name() string {
	if c.c == nil {
		return Name
	}
	return c.c.name
}

func (c *config) debug(msg string, args ...any) {
	if c.logger != nil {
		c.logger.Debug("openaistt: "+msg, args...)
	}
}

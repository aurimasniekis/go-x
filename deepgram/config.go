package deepgram

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/speech"
)

// Defaults of a [Client].
const (
	// Name is the provider name in [speech.ProviderError], [speech.Usage]
	// and [Client.Name]: "deepgram".
	Name = "deepgram"
	// DefaultBaseURL is the Deepgram API address.
	DefaultBaseURL = "https://api.deepgram.com"
	// DefaultModel is the speech model: Nova-3.
	DefaultModel = "nova-3"
	// DefaultRate is the sample rate [Client.Recognize] sends: 16 kHz.
	DefaultRate = 16000
	// DefaultEndpointing is how much silence ends an utterance on the live
	// socket (the speech_final marker): 300 ms.
	DefaultEndpointing = 300 * time.Millisecond
	// DefaultUtteranceEnd is the word gap after which the live socket sends
	// an UtteranceEnd message: one second, the smallest the API accepts.
	DefaultUtteranceEnd = time.Second
	// DefaultKeepAlive is how long a recognition stream may sit idle before
	// it sends a KeepAlive message; Deepgram closes a socket that hears
	// nothing for 10 seconds.
	DefaultKeepAlive = 5 * time.Second
	// DefaultFlushTimeout is how long a recognition stream waits after
	// CloseSend for the server's closing Metadata message before it gives
	// up with an error.
	DefaultFlushTimeout = 10 * time.Second
)

// Client talks to Deepgram. It implements [speech.Recognizer] (the live
// WebSocket API) and [speech.Transcriber] (the pre-recorded API). Create it
// with [New]; the zero value is not usable. A Client is immutable and safe
// for concurrent use; every call opens its own connection or request. It
// never prints its API key (see [Client.LogValue]).
type Client struct{ c *config }

var (
	_ speech.Recognizer  = Client{}
	_ speech.Transcriber = Client{}
)

type config struct {
	key       string
	baseURL   string
	model     string
	lang      string
	rate      int
	endpoint  time.Duration
	uttEnd    time.Duration
	smart     bool
	diarize   bool
	detect    bool
	http      *http.Client
	logger    *slog.Logger
	usage     func(speech.Usage)
	clk       clock.Clock
	keepAlive time.Duration
	flush     time.Duration
}

// Option configures [New].
type Option func(*config)

// WithBaseURL sets the API address, for tests and proxies. An http(s) or
// ws(s) URL, optionally with a path prefix; WebSocket endpoints use the
// matching ws(s) scheme. Default [DefaultBaseURL].
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = u } }

// WithModel sets the speech model of both [Client.Recognize] and
// [Client.Transcribe], for example "nova-3" or "nova-2-phonecall". Default
// [DefaultModel].
func WithModel(id string) Option { return func(c *config) { c.model = id } }

// WithLanguage sets the language code (for example "en" or "multi" for
// Nova-3's multilingual mode). Empty leaves the choice to the API (English
// for most models). The code is also reported as the language of results
// that do not name one.
func WithLanguage(code string) Option { return func(c *config) { c.lang = code } }

// WithSampleRate sets the sample rate [Client.Recognize] sends and
// [Client.Transcribe] uploads; audio of another rate is converted. Telephone
// audio may use 8000. Default [DefaultRate].
func WithSampleRate(hz int) Option { return func(c *config) { c.rate = hz } }

// WithEndpointing sets how much silence ends an utterance on the live
// socket: the server then marks the transcript speech_final, which becomes a
// [speech.Final] event. Zero disables endpointing (utterances end at
// UtteranceEnd or at CloseSend only). Default [DefaultEndpointing].
func WithEndpointing(d time.Duration) Option { return func(c *config) { c.endpoint = d } }

// WithUtteranceEnd sets the word gap after which the live socket sends
// UtteranceEnd, which ends an utterance that endpointing has not closed (for
// example in noisy audio). It must be zero (disabled) or at least one
// second, the API's limit. Default [DefaultUtteranceEnd].
func WithUtteranceEnd(d time.Duration) Option { return func(c *config) { c.uttEnd = d } }

// WithSmartFormat turns punctuation, casing and number formatting of
// transcripts on or off. Default on.
func WithSmartFormat(on bool) Option { return func(c *config) { c.smart = on } }

// WithDiarize asks Deepgram to tell speakers apart; words then carry
// [speech.Word.Speaker] ("0", "1", ...). Default off.
func WithDiarize(on bool) Option { return func(c *config) { c.diarize = on } }

// WithDetectLanguage asks [Client.Transcribe] to detect the language of the
// recording when [WithLanguage] is not set. Default off.
func WithDetectLanguage(on bool) Option { return func(c *config) { c.detect = on } }

// WithHTTPClient sets the client used for requests and WebSocket handshakes
// (transport, proxy, TLS). Its Timeout should be zero: connections are
// long-lived, use contexts to bound calls. Redirects are never followed (the
// API key would go to the other host): a copy of the client is used with
// that rule. Default is a plain [http.Client].
func WithHTTPClient(h *http.Client) Option { return func(c *config) { c.http = h } }

// WithLogger sets the logger for debug messages. It never receives the API
// key. Default: no logging.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }

// WithUsage sets a callback that receives billable usage: seconds of audio
// sent for recognition. It is called from the goroutine that did the work and
// must not block.
func WithUsage(fn func(speech.Usage)) Option { return func(c *config) { c.usage = fn } }

// WithClock sets the clock of keep-alive and flush timers. Default: the
// system clock.
func WithClock(clk clock.Clock) Option { return func(c *config) { c.clk = clk } }

// WithKeepAlive sets the idle time after which a recognition stream sends a
// KeepAlive message; zero or less disables them (the server then closes an
// idle socket after 10 seconds). Default [DefaultKeepAlive].
func WithKeepAlive(d time.Duration) Option { return func(c *config) { c.keepAlive = d } }

// WithFlushTimeout sets how long the server may stay silent after CloseSend
// before a recognition stream gives up waiting for the closing Metadata
// message. Every server message restarts the timer, so a server still working
// through the audio is not cut off. When it passes, the segments already
// finalized are delivered and Events ends with a [*speech.ProviderError]
// wrapping [speech.ErrUnavailable] (the end of the transcript may be
// missing). Default [DefaultFlushTimeout].
func WithFlushTimeout(d time.Duration) Option { return func(c *config) { c.flush = d } }

// New returns a Client that authenticates with apiKey. It fails with an error
// wrapping [speech.ErrInvalidOption] for an empty key, an empty model, a
// non-positive sample rate, a negative endpointing, an utterance end between
// zero and one second or a bad base URL. It does no I/O.
func New(apiKey string, opts ...Option) (Client, error) {
	c := &config{
		key:       strings.TrimSpace(apiKey),
		baseURL:   DefaultBaseURL,
		model:     DefaultModel,
		rate:      DefaultRate,
		endpoint:  DefaultEndpointing,
		uttEnd:    DefaultUtteranceEnd,
		smart:     true,
		keepAlive: DefaultKeepAlive,
		flush:     DefaultFlushTimeout,
	}
	for _, o := range opts {
		o(c)
	}
	switch {
	case c.key == "":
		return Client{}, fmt.Errorf("deepgram: empty API key: %w", speech.ErrInvalidOption)
	case strings.TrimSpace(c.model) == "":
		return Client{}, fmt.Errorf("deepgram: empty model: %w", speech.ErrInvalidOption)
	case c.rate <= 0:
		return Client{}, fmt.Errorf("deepgram: sample rate %d: %w", c.rate, speech.ErrInvalidOption)
	case c.endpoint < 0:
		return Client{}, fmt.Errorf("deepgram: endpointing %v: %w", c.endpoint, speech.ErrInvalidOption)
	case c.uttEnd < 0 || (c.uttEnd > 0 && c.uttEnd < time.Second):
		return Client{}, fmt.Errorf("deepgram: utterance end %v must be zero or at least 1s: %w", c.uttEnd, speech.ErrInvalidOption)
	}
	u, err := url.Parse(c.baseURL)
	if err != nil || u.Host == "" {
		return Client{}, fmt.Errorf("deepgram: base URL: %w", speech.ErrInvalidOption)
	}
	switch u.Scheme {
	case "http", "https", "ws", "wss":
	default:
		return Client{}, fmt.Errorf("deepgram: base URL scheme %q: %w", u.Scheme, speech.ErrInvalidOption)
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
	if c.clk == nil {
		c.clk = clock.System()
	}
	return Client{c: c}, nil
}

// Name returns "deepgram" ([Name]); it identifies the provider in health
// reports and usage and never contains the key.
func (Client) Name() string { return Name }

// endpointURL builds an API URL; ws selects the WebSocket scheme.
func (c *config) endpointURL(path string, q url.Values, ws bool) string {
	u, _ := url.Parse(c.baseURL) // validated by New
	switch {
	case ws && u.Scheme == "http":
		u.Scheme = "ws"
	case ws && u.Scheme == "https":
		u.Scheme = "wss"
	case !ws && u.Scheme == "ws":
		u.Scheme = "http"
	case !ws && u.Scheme == "wss":
		u.Scheme = "https"
	}
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawQuery = q.Encode()
	return u.String()
}

// query returns the parameters both listen endpoints share.
func (c *config) query() url.Values {
	q := url.Values{}
	q.Set("model", c.model)
	q.Set("smart_format", strconv.FormatBool(c.smart))
	if c.lang != "" {
		q.Set("language", c.lang)
	}
	if c.diarize {
		q.Set("diarize", "true")
	}
	return q
}

func (c *config) debug(msg string, args ...any) {
	if c.logger != nil {
		c.logger.Debug("deepgram: "+msg, args...)
	}
}

func (c *config) report(unit string, amount float64) {
	if c.usage != nil && amount > 0 {
		c.usage(speech.Usage{Service: speech.ServiceSTT, Provider: Name, Model: c.model, Unit: unit, Amount: amount})
	}
}

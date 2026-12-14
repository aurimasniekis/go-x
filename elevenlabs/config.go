package elevenlabs

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/speech"
)

// Defaults of a [Client].
const (
	// Name is the provider name in [speech.ProviderError], [speech.Usage]
	// and [Client.Name]: "elevenlabs".
	Name = "elevenlabs"
	// DefaultBaseURL is the ElevenLabs API address.
	DefaultBaseURL = "https://api.elevenlabs.io"
	// DefaultModel is the text to speech model: the real-time v4 model.
	DefaultModel = "eleven_v4_turbo"
	// DefaultRealtimeModel is the Scribe model used by [Client.Recognize].
	DefaultRealtimeModel = "scribe_v3_live"
	// DefaultTranscribeModel is the Scribe model used by
	// [Client.Transcribe].
	DefaultTranscribeModel = "scribe_v2"
	// DefaultOutputRate is the sample rate of synthesized audio: 24 kHz.
	DefaultOutputRate = 24000
	// DefaultKeepAlive is how long a synthesis stream may sit idle before
	// it sends a keep-alive message.
	DefaultKeepAlive = 10 * time.Second
	// DefaultFlushTimeout is how long a recognition stream waits after
	// CloseSend for the transcript of the last audio before it gives up
	// with an error.
	DefaultFlushTimeout = 10 * time.Second
	// DefaultFlushQuiet is how long a recognition stream waits after CloseSend
	// and a commit for further commits before it ends: with turn prediction
	// or VAD the server may still have commits of earlier audio in flight.
	DefaultFlushQuiet = 2 * time.Second
)

// scribeRate is the sample rate [Client.Recognize] sends: 16 kHz.
const scribeRate = 16000

// CommitStrategy says when Scribe realtime ends an utterance and commits its
// transcript.
type CommitStrategy string

// Commit strategies.
const (
	// CommitTurnPrediction lets the model predict the end of a turn; every
	// commit is a turn. It is the default for scribe_v3_live.
	CommitTurnPrediction CommitStrategy = "turn_prediction"
	// CommitVAD commits on voice activity detection by the server.
	CommitVAD CommitStrategy = "vad"
	// CommitManual commits only when the stream's CloseSend is called.
	CommitManual CommitStrategy = "manual"
)

// VoiceSettings tunes a voice (fields are pointers so that zero is a real
// setting: write new(0.5)) of the Text to Speech API (the Flash and
// Multilingual models). Nil fields keep the voice's own setting. The Text to
// Dialog API (v3 and v4 models) does not take them.
type VoiceSettings struct {
	// Stability is 0 to 1; lower is more expressive.
	Stability *float64 `json:"stability,omitempty"`
	// SimilarityBoost is 0 to 1.
	SimilarityBoost *float64 `json:"similarity_boost,omitempty"`
	// Style is 0 to 1 exaggeration of the speaker's style.
	Style *float64 `json:"style,omitempty"`
	// Speed is the speaking speed; 1 is normal.
	Speed *float64 `json:"speed,omitempty"`
	// UseSpeakerBoost raises similarity to the speaker at some latency cost.
	UseSpeakerBoost *bool `json:"use_speaker_boost,omitempty"`
}

// Client talks to ElevenLabs. It implements [speech.Synthesizer],
// [speech.StreamSynthesizer], [speech.Recognizer] and [speech.Transcriber],
// and lists voices. Create it with [New]; the zero value is not usable. A
// Client is immutable and safe for concurrent use; every call opens its own
// connection or request. It never prints its API key (see [Client.LogValue]).
type Client struct{ c *config }

var (
	_ speech.Synthesizer       = Client{}
	_ speech.StreamSynthesizer = Client{}
	_ speech.Recognizer        = Client{}
	_ speech.Transcriber       = Client{}
)

type config struct {
	key       string
	baseURL   string
	voice     string
	model     string
	rtModel   string
	txModel   string
	lang      string
	rate      int
	settings  *VoiceSettings
	strategy  CommitStrategy
	words     bool
	http      *http.Client
	logger    *slog.Logger
	usage     func(speech.Usage)
	clk       clock.Clock
	keepAlive time.Duration
	flush     time.Duration
	quiet     time.Duration
}

// Option configures [New].
type Option func(*config)

// WithBaseURL sets the API address, for tests and proxies. An http(s) or
// ws(s) URL without a path; WebSocket endpoints use the matching ws(s)
// scheme. Default [DefaultBaseURL].
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = u } }

// WithVoice sets the voice id used by synthesis. It has no default; the
// synthesis methods fail with [speech.ErrInvalidOption] without one.
func WithVoice(id string) Option { return func(c *config) { c.voice = id } }

// WithModel sets the text to speech model. Models starting with eleven_v3
// or eleven_v4 use the Text to Dialog API, which understands audio tags
// such as [laughs]; others use the Text to Speech API, which does not (tags
// are stripped). Default [DefaultModel].
func WithModel(id string) Option { return func(c *config) { c.model = id } }

// WithOutputRate sets the sample rate of synthesized audio: 8000, 16000,
// 22050, 24000, 44100 or 48000. Default [DefaultOutputRate].
func WithOutputRate(hz int) Option { return func(c *config) { c.rate = hz } }

// WithVoiceSettings sets the voice settings of the Text to Speech API.
func WithVoiceSettings(s VoiceSettings) Option { return func(c *config) { c.settings = &s } }

// WithLanguage sets the language code (for example "en"): a hint for
// synthesis with the Text to Speech API, and for recognition, where an empty
// code means automatic detection.
func WithLanguage(code string) Option { return func(c *config) { c.lang = code } }

// WithRealtimeModel sets the Scribe model of [Client.Recognize]. Default
// [DefaultRealtimeModel].
func WithRealtimeModel(id string) Option { return func(c *config) { c.rtModel = id } }

// WithTranscribeModel sets the Scribe model of [Client.Transcribe]. Default
// [DefaultTranscribeModel].
func WithTranscribeModel(id string) Option { return func(c *config) { c.txModel = id } }

// WithCommitStrategy sets when Scribe realtime commits transcripts. Default
// [CommitTurnPrediction] for scribe_v3_live and [CommitVAD] for other models.
func WithCommitStrategy(s CommitStrategy) Option { return func(c *config) { c.strategy = s } }

// WithWords makes recognition report per-word timing: finals carry
// [speech.Event.Words], taken from the server's timestamped transcript.
func WithWords(on bool) Option { return func(c *config) { c.words = on } }

// WithHTTPClient sets the client used for requests and WebSocket handshakes
// (transport, proxy, TLS). Its Timeout should be zero: connections are
// long-lived, use contexts to bound calls. Redirects are never followed (the API key would go to the other host): a copy of the client is used with that rule. Default is a plain [http.Client].
func WithHTTPClient(h *http.Client) Option { return func(c *config) { c.http = h } }

// WithLogger sets the logger for debug messages. It never receives the API
// key. Default: no logging.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.logger = l } }

// WithUsage sets a callback that receives billable usage: characters of text
// sent for synthesis and seconds of audio sent for recognition. It is
// called from the goroutine that did the work and must not block.
func WithUsage(fn func(speech.Usage)) Option { return func(c *config) { c.usage = fn } }

// WithClock sets the clock of keep-alive and flush timers. Default: the
// system clock.
func WithClock(clk clock.Clock) Option { return func(c *config) { c.clk = clk } }

// WithKeepAlive sets the idle time after which a synthesis stream sends a
// keep-alive message; zero or less disables them. Default [DefaultKeepAlive].
func WithKeepAlive(d time.Duration) Option { return func(c *config) { c.keepAlive = d } }

// WithFlushTimeout sets how long a recognition stream waits after CloseSend
// for the transcript of the last audio. When it passes without the stream
// having settled, Events ends with a [*speech.ProviderError] wrapping
// [speech.ErrUnavailable]: the end of the transcript may be missing. Default
// [DefaultFlushTimeout].
func WithFlushTimeout(d time.Duration) Option { return func(c *config) { c.flush = d } }

// WithFlushQuiet sets how long, after CloseSend, a recognition stream with a
// server-side commit strategy (turn prediction or VAD) waits without any
// transcript after a commit before it ends. Several commits can follow
// CloseSend (turns of audio the server was still processing), and every
// transcript restarts the wait, and a partial transcript waiting for its
// commit holds the stream open until the commit or the flush timeout. The
// protocol has no end marker, so with these strategies the end is best
// effort: [CommitManual] and [Client.Transcribe] are the deterministic paths
// (use Transcribe for voice notes). Default [DefaultFlushQuiet].
func WithFlushQuiet(d time.Duration) Option { return func(c *config) { c.quiet = d } }

func validRate(hz int) bool {
	switch hz {
	case 8000, 16000, 22050, 24000, 44100, 48000:
		return true
	}
	return false
}

// New returns a Client that authenticates with apiKey. It fails with an error
// wrapping [speech.ErrInvalidOption] for an empty key, an unsupported output
// rate, an unknown commit strategy or a bad base URL. It does no I/O.
func New(apiKey string, opts ...Option) (Client, error) {
	c := &config{
		key:       strings.TrimSpace(apiKey),
		baseURL:   DefaultBaseURL,
		model:     DefaultModel,
		rtModel:   DefaultRealtimeModel,
		txModel:   DefaultTranscribeModel,
		rate:      DefaultOutputRate,
		keepAlive: DefaultKeepAlive,
		flush:     DefaultFlushTimeout,
		quiet:     DefaultFlushQuiet,
	}
	for _, o := range opts {
		o(c)
	}
	if c.key == "" {
		return Client{}, fmt.Errorf("elevenlabs: empty API key: %w", speech.ErrInvalidOption)
	}
	if !validRate(c.rate) {
		return Client{}, fmt.Errorf("elevenlabs: output rate %d not supported: %w", c.rate, speech.ErrInvalidOption)
	}
	if c.strategy == "" {
		c.strategy = CommitVAD
		if c.rtModel == DefaultRealtimeModel {
			c.strategy = CommitTurnPrediction
		}
	}
	switch c.strategy {
	case CommitTurnPrediction, CommitVAD, CommitManual:
	default:
		return Client{}, fmt.Errorf("elevenlabs: commit strategy %q: %w", c.strategy, speech.ErrInvalidOption)
	}
	u, err := url.Parse(c.baseURL)
	if err != nil || u.Host == "" {
		return Client{}, fmt.Errorf("elevenlabs: base URL: %w", speech.ErrInvalidOption)
	}
	switch u.Scheme {
	case "http", "https", "ws", "wss":
	default:
		return Client{}, fmt.Errorf("elevenlabs: base URL scheme %q: %w", u.Scheme, speech.ErrInvalidOption)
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

// Name returns "elevenlabs" ([Name]); it identifies the provider in health
// reports and usage and never contains the key.
func (Client) Name() string { return Name }

// isDialogue reports whether model uses the Text to Dialog API.
func isDialogue(model string) bool {
	return strings.HasPrefix(model, "eleven_v3") || strings.HasPrefix(model, "eleven_v4")
}

// endpoint builds an API URL; ws selects the WebSocket scheme.
func (c *config) endpoint(path string, q url.Values, ws bool) string {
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

func (c *config) debug(msg string, args ...any) {
	if c.logger != nil {
		c.logger.Debug("elevenlabs: "+msg, args...)
	}
}

func (c *config) report(service, model, unit string, amount float64) {
	if c.usage != nil && amount > 0 {
		c.usage(speech.Usage{Service: service, Provider: Name, Model: model, Unit: unit, Amount: amount})
	}
}

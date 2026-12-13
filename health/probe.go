package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DefaultProbeTimeout bounds a probe whose [Prober] sets no Timeout.
const DefaultProbeTimeout = 5 * time.Second

// maxSummary is the longest response summary in a probe error, in runes.
const maxSummary = 120

// ErrUnhealthy is returned by [Probe] when the endpoint answers with a
// status other than 2xx.
var ErrUnhealthy = errors.New("health: unhealthy")

// ErrInvalidURL is returned by [Probe] for a URL that is not an absolute
// http or https URL.
var ErrInvalidURL = errors.New("health: invalid probe URL")

// Prober checks a health endpoint over HTTP, for the healthcheck command
// of a container image that has no shell or curl. The zero value is ready
// to use. A Prober is a plain value, safe for concurrent use when its
// Client is.
type Prober struct {
	// Client sends the request. Nil uses a client that ignores proxy
	// settings, does not reuse connections and does not follow redirects,
	// so a redirect to a login page is not mistaken for health.
	Client *http.Client
	// Timeout bounds the whole probe. Zero uses [DefaultProbeTimeout];
	// a negative value relies on ctx alone.
	Timeout time.Duration
	// IncludeBody adds a short summary of a non-2xx response body to the
	// [ErrUnhealthy] message: the "status" of a JSON report, or the start
	// of a text body, cleaned to one printable line of at most 120 runes.
	// It is off by default because a failing service may put anything in
	// its body, including secrets, and probe errors end up in logs.
	IncludeBody bool
}

// Probe sends GET url with a zero [Prober]. See [Prober.Probe].
func Probe(ctx context.Context, url string) error {
	return Prober{}.Probe(ctx, url)
}

// Probe sends GET url and returns nil when the endpoint answers 2xx. It
// returns [ErrInvalidURL] for a URL that is not absolute http or https,
// [ErrUnhealthy] (with the status code and text, and a short sanitized
// summary of the body only when [Prober.IncludeBody] is set) for any other
// answer, and the transport error, wrapped, when there is no answer. Error messages never include
// the URL's password, query or fragment.
func (p Prober) Probe(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: %q", ErrInvalidURL, redact(rawURL, u))
	}
	shown := display(u)
	if p.Timeout >= 0 {
		t := p.Timeout
		if t == 0 {
			t = DefaultProbeTimeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalidURL, shown, err)
	}
	req.Header.Set("Accept", "application/json")
	client := p.Client
	if client == nil {
		client = defaultProbeClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err
		}
		return fmt.Errorf("health: probe %s: %w", shown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
		return nil
	}
	msg := fmt.Sprintf("%s answered %s", shown, resp.Status)
	if p.IncludeBody {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if s := summarize(body); s != "" {
			msg += " (" + s + ")"
		}
	}
	return fmt.Errorf("%w: %s", ErrUnhealthy, msg)
}

func redact(raw string, u *url.URL) string {
	if u != nil {
		return display(u)
	}
	if q := strings.IndexAny(raw, "?#"); q >= 0 {
		raw = raw[:q]
	}
	if at := strings.LastIndexByte(raw, '@'); at >= 0 {
		return "..." + raw[at:]
	}
	return raw
}

// display is the URL as shown in errors: without the password, query and
// fragment, which may carry tokens.
func display(u *url.URL) string {
	c := *u
	c.RawQuery, c.ForceQuery, c.Fragment, c.RawFragment = "", false, "", ""
	return c.Redacted()
}

func defaultProbeClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// summarize describes a response body in one short printable line: the
// "status" of a JSON report, or the start of the text.
func summarize(body []byte) string {
	var rep struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(body, &rep) == nil && rep.Status != "" {
		if s := clean(rep.Status); s != "" {
			return "status " + s
		}
	}
	return clean(string(body))
}

// clean turns s into one line of printable runes, at most maxSummary long.
func clean(s string) string {
	var b strings.Builder
	n, space := 0, false
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) || unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if n >= maxSummary {
			b.WriteString("...")
			break
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

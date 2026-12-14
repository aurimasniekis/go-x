package deepgram_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/deepgram"
	"github.com/aurimasniekis/go-x/speech"
)

// batchBody is a pre-recorded response.
const batchBody = `{"metadata":{"duration":0.1},"results":{"channels":[{"detected_language":"fi","alternatives":[{"transcript":"Hello, world.","confidence":0.98,"words":[
{"word":"hello","punctuated_word":"Hello,","start":0.1,"end":0.4,"speaker":0},
{"word":"world","punctuated_word":"world.","start":0.5,"end":0.9,"speaker":1}]}]}]}}`

type captured struct {
	mu     sync.Mutex
	method string
	url    string
	auth   string
	ctype  string
	body   []byte
}

func (c *captured) handler(code int, resp string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.method, c.url, c.auth, c.ctype, c.body = r.Method, r.URL.String(), r.Header.Get("Authorization"), r.Header.Get("Content-Type"), b
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(resp))
	})
}

func TestTranscribe(t *testing.T) {
	t.Parallel()
	var rq captured
	var usage []speech.Usage
	c := newClient(t, serve(t, rq.handler(200, batchBody)),
		deepgram.WithUsage(func(u speech.Usage) { usage = append(usage, u) }), deepgram.WithDiarize(true), deepgram.WithDetectLanguage(true))
	// 100 ms at 48 kHz: uploaded as a 16 kHz WAV.
	tr, err := c.Transcribe(t.Context(), audio.PCM{Rate: 48000, Samples: make([]int16, 4800)})
	if err != nil {
		t.Fatal(err)
	}
	want := speech.Transcript{Text: "Hello, world.", Language: "fi", Words: []speech.Word{
		{Text: "Hello,", Start: 100 * time.Millisecond, End: 400 * time.Millisecond, Speaker: "0"},
		{Text: "world.", Start: 500 * time.Millisecond, End: 900 * time.Millisecond, Speaker: "1"},
	}}
	if !reflect.DeepEqual(tr, want) {
		t.Errorf("transcript = %+v, want %+v", tr, want)
	}
	rq.mu.Lock()
	defer rq.mu.Unlock()
	if rq.method != "POST" || rq.auth != "Token "+testKey || rq.ctype != "audio/wav" {
		t.Errorf("request = %s auth ok=%v content-type %q", rq.method, rq.auth == "Token "+testKey, rq.ctype)
	}
	for _, p := range []string{"/v1/listen?", "model=nova-3", "smart_format=true", "diarize=true", "detect_language=true"} {
		if !strings.Contains(rq.url, p) {
			t.Errorf("url %q lacks %q", rq.url, p)
		}
	}
	if strings.Contains(rq.url, testKey) || strings.Contains(rq.url, "language=") && !strings.Contains(rq.url, "detect_language") {
		t.Errorf("url = %q", rq.url)
	}
	if len(rq.body) != 44+3200 || string(rq.body[:4]) != "RIFF" {
		t.Errorf("body is %d bytes starting %q, want a 16 kHz mono WAV of 100 ms", len(rq.body), rq.body[:4])
	}
	if len(usage) != 1 || usage[0].Amount < 0.099 || usage[0].Amount > 0.101 || usage[0].Unit != "seconds" || usage[0].Service != speech.ServiceSTT {
		t.Errorf("usage = %+v", usage)
	}
}

func TestTranscribeLanguage(t *testing.T) {
	t.Parallel()
	const noLang = `{"results":{"channels":[{"alternatives":[{"transcript":"hi","words":[]}]}]}}`
	tests := []struct {
		name string
		opts []deepgram.Option
		body string
		want string
		url  string
	}{
		{"fixed", []deepgram.Option{deepgram.WithLanguage("en")}, noLang, "en", "language=en"},
		{"multi names none", []deepgram.Option{deepgram.WithLanguage("multi")}, noLang, "", "language=multi"},
		{"detection ignored when fixed", []deepgram.Option{deepgram.WithLanguage("en"), deepgram.WithDetectLanguage(true)}, noLang, "en", "language=en"},
		{"from alternative", nil, `{"results":{"channels":[{"alternatives":[{"transcript":"hi","languages":["de"]}]}]}}`, "de", "smart_format"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var rq captured
			tr, err := newClient(t, serve(t, rq.handler(200, tc.body)), tc.opts...).Transcribe(t.Context(), frame())
			if err != nil {
				t.Fatal(err)
			}
			if tr.Language != tc.want || tr.Text != "hi" {
				t.Errorf("transcript = %+v, want language %q", tr, tc.want)
			}
			rq.mu.Lock()
			defer rq.mu.Unlock()
			if !strings.Contains(rq.url, tc.url) || strings.Contains(rq.url, "detect_language") {
				t.Errorf("url = %q, want %q and no detect_language", rq.url, tc.url)
			}
		})
	}
}

func TestTranscribeEmpty(t *testing.T) {
	t.Parallel()
	var rq captured
	c := newClient(t, serve(t, rq.handler(200, `{"results":{"channels":[]}}`)))
	if tr, err := c.Transcribe(t.Context(), audio.PCM{Rate: 16000}); err != nil || tr.Text != "" {
		t.Errorf("empty audio: %+v, %v", tr, err)
	}
	if rq.method != "" {
		t.Error("empty audio made a request")
	}
	// Silence: the server finds no channel result.
	tr, err := c.Transcribe(t.Context(), frame())
	if err != nil || tr.Text != "" || len(tr.Words) != 0 {
		t.Errorf("silence: %+v, %v", tr, err)
	}
	if rq.method != "POST" {
		t.Error("no request for silence")
	}
}

func TestTranscribeErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"unauthorized", 401, `{"err_code":"INVALID_AUTH","err_msg":"bad key"}`, speech.ErrUnauthorized},
		{"credits", 402, `{"err_code":"INSUFFICIENT_CREDITS","err_msg":"low"}`, speech.ErrQuotaExceeded},
		{"rate limited", 429, "", speech.ErrRateLimited},
		{"bad audio", 400, `{"err_code":"CORRUPT_AUDIO","err_msg":"Bad audio data"}`, speech.ErrInvalidRequest},
		{"server error", 502, "bad gateway", speech.ErrUnavailable},
		{"echoed key", 500, "oops " + testKey, speech.ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newClient(t, serve(t, status(tc.status, tc.body))).Transcribe(t.Context(), frame())
			var pe *speech.ProviderError
			if !errors.As(err, &pe) || !errors.Is(err, tc.want) || pe.Status != tc.status || pe.Provider != "deepgram" {
				t.Fatalf("Transcribe = %v, want status %d wrapping %v", err, tc.status, tc.want)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("the key leaked into %q", err)
			}
		})
	}
	t.Run("not json", func(t *testing.T) {
		t.Parallel()
		_, err := newClient(t, serve(t, status(200, "<html>"))).Transcribe(t.Context(), frame())
		if err == nil || strings.Contains(err.Error(), testKey) {
			t.Errorf("Transcribe = %v", err)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(status(200, ""))
		c := newClient(t, srv)
		srv.Close()
		if _, err := c.Transcribe(t.Context(), frame()); !errors.Is(err, speech.ErrUnavailable) {
			t.Errorf("Transcribe = %v, want ErrUnavailable", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := t.Context(), func() {}
		_ = cancel
		c := newClient(t, serve(t, status(200, "{}")))
		cctx, stop := contextWithCancel(ctx)
		stop()
		if _, err := c.Transcribe(cctx, frame()); !errors.Is(err, errCanceled) {
			t.Errorf("Transcribe = %v, want context.Canceled", err)
		}
	})
}

// TestNoRedirects: a redirect must not carry the key to another host, for
// either endpoint, even when the caller's own client would follow it.
func TestNoRedirects(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var hits []string
	other := serve(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Header.Get("Authorization"))
		mu.Unlock()
	}))
	redirect := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", other.URL+"/v1/listen")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	follow := &http.Client{} // follows redirects by default
	c := newClient(t, redirect, deepgram.WithHTTPClient(follow))
	if _, err := c.Transcribe(t.Context(), frame()); err == nil {
		t.Error("Transcribe followed a redirect to success")
	}
	if _, err := c.Recognize(t.Context()); err == nil {
		t.Error("Recognize followed a redirect to success")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 0 {
		t.Errorf("the redirect target was contacted %d times", len(hits))
	}
	if follow.CheckRedirect != nil {
		t.Error("WithHTTPClient modified the caller's client")
	}
}

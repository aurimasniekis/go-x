package openaistt_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/openaistt"
	"github.com/aurimasniekis/go-x/speech"
)

func TestTranscribeRequest(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, transcriptions(t, rec, `{"text":" turn the lights on ","usage":{"type":"duration","seconds":1}}`))
	var usage []speech.Usage
	cl := newClient(t, srv, openaistt.WithLanguage("en"), openaistt.WithPrompt("lights"), openaistt.WithTemperature(0),
		openaistt.WithUsage(func(u speech.Usage) { usage = append(usage, u) }))
	// One second at 48 kHz: uploaded as 16 kHz.
	got, err := cl.Transcribe(t.Context(), audio.PCM{Rate: 48000, Samples: make([]int16, 48000)})
	if err != nil {
		t.Fatal(err)
	}
	ups := rec.all()
	if len(ups) != 1 {
		t.Fatalf("%d requests", len(ups))
	}
	u := ups[0]
	if u.Method != http.MethodPost || u.Path != "/v1/audio/transcriptions" || u.Auth != "Bearer "+testKey {
		t.Errorf("request = %s %s auth ok=%v", u.Method, u.Path, u.Auth == "Bearer "+testKey)
	}
	want := map[string]string{"model": "gpt-4o-transcribe", "response_format": "json", "language": "en", "prompt": "lights", "temperature": "0"}
	if !reflect.DeepEqual(u.Fields, want) {
		t.Errorf("fields = %v", u.Fields)
	}
	pcm, err := audio.DecodeWAV(u.WAV)
	if err != nil || pcm.Rate != 16000 || len(pcm.Samples) < 15990 || len(pcm.Samples) > 16010 {
		t.Errorf("uploaded WAV: %d Hz, %d samples, %v", pcm.Rate, len(pcm.Samples), err)
	}
	if got.Text != "turn the lights on" || got.Language != "en" || got.Words != nil {
		t.Errorf("transcript = %+v", got)
	}
	if len(usage) != 1 || usage[0].Service != speech.ServiceSTT || usage[0].Provider != "openaistt" ||
		usage[0].Model != "gpt-4o-transcribe" || usage[0].Unit != "seconds" || usage[0].Amount < 0.99 || usage[0].Amount > 1.01 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestTranscribeWords(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, transcriptions(t, rec, `{"language":"english","text":"turn lights","words":[
		{"word":"turn","start":0.1,"end":0.3},{"word":" lights","start":0.5,"end":0.9}]}`))
	cl := newClient(t, srv, openaistt.WithModel("whisper-1"), openaistt.WithWords(true))
	got, err := cl.Transcribe(t.Context(), loud(1600))
	if err != nil {
		t.Fatal(err)
	}
	f := rec.all()[0].Fields
	if f["model"] != "whisper-1" || f["response_format"] != "verbose_json" || f["timestamp_granularities[]"] != "word" {
		t.Errorf("fields = %v", f)
	}
	want := speech.Transcript{Text: "turn lights", Language: "english", Words: []speech.Word{
		{Text: "turn", Start: 100 * time.Millisecond, End: 300 * time.Millisecond},
		{Text: "lights", Start: 500 * time.Millisecond, End: 900 * time.Millisecond},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("transcript = %+v", got)
	}
}

// TestCompatibleServer covers servers other than OpenAI: a base URL with a
// prefix, a different path, no key and a provider name of its own.
func TestCompatibleServer(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, transcriptions(t, rec, `{"text":"hello"}`))
	var usage []speech.Usage
	cl, err := openaistt.New("", openaistt.WithBaseURL(srv.URL+"/openai/v1/"), openaistt.WithPath("/inference"),
		openaistt.WithName("local"), openaistt.WithModel(""), openaistt.WithRate(24000),
		openaistt.WithUsage(func(u speech.Usage) { usage = append(usage, u) }))
	if err != nil {
		t.Fatal(err)
	}
	if cl.Name() != "local" {
		t.Errorf("Name = %q", cl.Name())
	}
	got, err := cl.Transcribe(t.Context(), loud(1600))
	if err != nil || got.Text != "hello" {
		t.Fatalf("Transcribe = %+v, %v", got, err)
	}
	u := rec.all()[0]
	if u.Path != "/openai/v1/inference" || u.Auth != "" {
		t.Errorf("path = %q, auth = %q", u.Path, u.Auth)
	}
	if _, ok := u.Fields["model"]; ok {
		t.Errorf("model sent: %v", u.Fields)
	}
	if pcm, err := audio.DecodeWAV(u.WAV); err != nil || pcm.Rate != 24000 {
		t.Errorf("uploaded WAV: %d Hz, %v", pcm.Rate, err)
	}
	if len(usage) != 1 || usage[0].Provider != "local" {
		t.Errorf("usage = %+v", usage)
	}
}

func TestTranscribeEmpty(t *testing.T) {
	t.Parallel()
	srv := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request for empty audio") }))
	got, err := newClient(t, srv).Transcribe(t.Context(), audio.PCM{Rate: 16000})
	if err != nil || got.Text != "" {
		t.Errorf("Transcribe = %+v, %v", got, err)
	}
}

func TestTranscribeTooLarge(t *testing.T) {
	t.Parallel()
	srv := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request for oversized audio") }))
	_, err := newClient(t, srv).Transcribe(t.Context(), audio.PCM{Rate: 16000, Samples: make([]int16, 14<<20)})
	if !errors.Is(err, speech.ErrInvalidRequest) || !speech.IsFatal(err) {
		t.Errorf("err = %v", err)
	}
}

func TestTranscribeBadResponse(t *testing.T) {
	t.Parallel()
	srv := serve(t, status(200, "<html>"))
	if _, err := newClient(t, srv).Transcribe(t.Context(), loud(1600)); err == nil {
		t.Error("no error")
	}
}

func TestZeroClient(t *testing.T) {
	t.Parallel()
	var c openaistt.Client
	if _, err := c.Transcribe(t.Context(), loud(1600)); !errors.Is(err, speech.ErrInvalidOption) {
		t.Errorf("err = %v", err)
	}
	if c.Name() != "openaistt" {
		t.Errorf("Name = %q", c.Name())
	}
}

func TestNewValidation(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		key  string
		opts []openaistt.Option
	}{
		"empty key": {"", nil},
		"blank key": {"  ", nil},
		"bad url":   {testKey, []openaistt.Option{openaistt.WithBaseURL("::")}},
		"no host":   {testKey, []openaistt.Option{openaistt.WithBaseURL("/v1")}},
		"scheme":    {testKey, []openaistt.Option{openaistt.WithBaseURL("ftp://example.com")}},
		"userinfo":  {testKey, []openaistt.Option{openaistt.WithBaseURL("https://user:pw@example.com")}},
		"path":      {testKey, []openaistt.Option{openaistt.WithPath("inference")}},
		"rate":      {testKey, []openaistt.Option{openaistt.WithRate(100)}},
		"name":      {testKey, []openaistt.Option{openaistt.WithName("")}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := openaistt.New(tc.key, tc.opts...); !errors.Is(err, speech.ErrInvalidOption) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// TestCanceled checks that a canceled call returns the context's error, not
// a provider error that a fallback chain would act on.
func TestCanceled(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv := serve(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // lets the server notice the closed connection
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	cl := newClient(t, srv)
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() {
		_, err := cl.Transcribe(ctx, loud(1600))
		errc <- err
	}()
	<-started
	cancel()
	err := <-errc
	if !errors.Is(err, context.Canceled) || speech.IsTemporary(err) {
		t.Errorf("err = %v", err)
	}
	// An already canceled context makes no request.
	if _, err := cl.Transcribe(ctx, loud(1600)); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

// TestNoRedirect checks that the key never follows a redirect, also when the
// caller's own client would.
func TestNoRedirect(t *testing.T) {
	t.Parallel()
	var other atomic.Int32
	target := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("key sent to the redirect target")
		}
		_, _ = w.Write([]byte(`{"text":"stolen"}`))
	}))
	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/v1/audio/transcriptions")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	own := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	_, err := newClient(t, srv, openaistt.WithHTTPClient(own)).Transcribe(t.Context(), loud(1600))
	var pe *speech.ProviderError
	if !errors.As(err, &pe) || pe.Status != http.StatusTemporaryRedirect {
		t.Errorf("err = %v", err)
	}
	if other.Load() != 0 {
		t.Error("redirect was followed")
	}
	if own.CheckRedirect == nil {
		t.Error("caller's client was modified")
	}
}

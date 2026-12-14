package deepgram_test

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/deepgram"
	"github.com/aurimasniekis/go-x/speech"
)

func fromFinalize(m map[string]any) map[string]any {
	m["from_finalize"] = true
	return m
}

func utteranceEnd() map[string]any {
	return map[string]any{"type": "UtteranceEnd", "channel": []int{0, 1}, "last_word_end": 1.5}
}

// TestRecognizeFlow walks one stream through every kind of server message:
// SpeechStarted, interim results, finalized segments, speech_final, a flush
// answered after CloseSend and the closing Metadata.
func TestRecognizeFlow(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	script := []any{
		typed("SpeechStarted"),
		result("turn the", false, false),
		result("turn the lights", false, false),
		result("turn the lights", true, false),
		result("on", true, true),
	}
	flush := func(s socket, m incoming) bool {
		if m.typ == "Finalize" {
			s.send(fromFinalize(result("thanks", true, false)))
		}
		return false
	}
	srv := serve(t, listen(t, rec, scripted(script, flush)))
	var usage []speech.Usage
	c := newClient(t, srv, deepgram.WithUsage(func(u speech.Usage) { usage = append(usage, u) }), deepgram.WithLanguage("en"))
	s, err := c.Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := pull(t, s)

	want := []speech.Event{
		{Kind: speech.SpeechStarted},
		{Kind: speech.Partial, Text: "turn the", Language: "en"},
		{Kind: speech.Partial, Text: "turn the lights", Language: "en"},
		{Kind: speech.Partial, Text: "turn the lights", Language: "en"}, // finalized, utterance still open
		{
			Kind: speech.Final, Text: "turn the lights on", Language: "en",
			Words: []speech.Word{
				{Text: "turn", Start: 0, End: 200 * time.Millisecond},
				{Text: "the", Start: 250 * time.Millisecond, End: 450 * time.Millisecond},
				{Text: "lights", Start: 500 * time.Millisecond, End: 700 * time.Millisecond},
				{Text: "on", Start: 0, End: 200 * time.Millisecond},
			},
		},
	}
	for i, w := range want {
		if err := s.Write(t.Context(), frame()); err != nil {
			t.Fatal(err)
		}
		if got := p.one(t); !reflect.DeepEqual(got, w) {
			t.Fatalf("event %d = %+v, want %+v", i, got, w)
		}
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := p.rest()
	if err != nil {
		t.Fatalf("Events ended with %v", err)
	}
	if len(got) != 1 || got[0].Kind != speech.Final || got[0].Text != "thanks" {
		t.Errorf("events after CloseSend = %+v, want the flushed final", got)
	}
	if err := s.Write(t.Context(), frame()); !errors.Is(err, speech.ErrClosed) {
		t.Errorf("Write after CloseSend = %v, want ErrClosed", err)
	}

	if !reflect.DeepEqual(rec.controls(), []string{"Finalize", "CloseStream"}) {
		t.Errorf("control messages = %v, want Finalize then CloseStream", rec.controls())
	}
	if rec.audioBytes() != 5*3200 {
		t.Errorf("server received %d audio bytes, want %d", rec.audioBytes(), 5*3200)
	}
	if len(usage) != 5 || usage[0].Service != speech.ServiceSTT || usage[0].Provider != "deepgram" || usage[0].Model != "nova-3" || usage[0].Unit != "seconds" || usage[0].Amount != 0.1 {
		t.Errorf("usage = %+v", usage)
	}
}

func TestRecognizeRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []deepgram.Option
		want map[string]string // missing key: must be absent when the value is "-"
	}{
		{"defaults", nil, map[string]string{
			"model": "nova-3", "encoding": "linear16", "sample_rate": "16000", "channels": "1",
			"interim_results": "true", "endpointing": "300", "utterance_end_ms": "1000",
			"smart_format": "true", "vad_events": "true", "language": "-", "diarize": "-",
		}},
		{"tuned", []deepgram.Option{
			deepgram.WithModel("nova-2-phonecall"), deepgram.WithLanguage("multi"), deepgram.WithSampleRate(8000),
			deepgram.WithEndpointing(500 * time.Millisecond), deepgram.WithUtteranceEnd(2 * time.Second),
			deepgram.WithSmartFormat(false), deepgram.WithDiarize(true),
		}, map[string]string{
			"model": "nova-2-phonecall", "sample_rate": "8000", "endpointing": "500", "utterance_end_ms": "2000",
			"smart_format": "false", "language": "multi", "diarize": "true",
		}},
		{"no endpointing, no utterance end", []deepgram.Option{deepgram.WithEndpointing(0), deepgram.WithUtteranceEnd(0)}, map[string]string{
			"endpointing": "false", "utterance_end_ms": "-",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			s, err := newClient(t, serve(t, listen(t, rec, nil)), tc.opts...).Recognize(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Write(t.Context(), frame()); err != nil {
				t.Fatal(err)
			}
			if err := s.CloseSend(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := events(t, s); err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			raw, auth := rec.requestInfo()
			u, _ := url.Parse(raw)
			if u.Path != "/v1/listen" {
				t.Errorf("path = %q", u.Path)
			}
			if auth != "Token "+testKey {
				t.Errorf("Authorization header has the wrong value (len %d)", len(auth))
			}
			if strings.Contains(raw, testKey) {
				t.Error("the key is in the URL")
			}
			for k, v := range tc.want {
				got, present := u.Query()[k]
				switch {
				case v == "-" && present:
					t.Errorf("%s = %v, want absent", k, got)
				case v != "-" && (!present || got[0] != v):
					t.Errorf("%s = %v, want %q", k, got, v)
				}
			}
		})
	}
}

// TestRecognizeConvertsAudio: audio of any rate is sent as 16 kHz linear16
// in 100 ms frames, with the rest flushed at CloseSend.
func TestRecognizeConvertsAudio(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, err := newClient(t, serve(t, listen(t, rec, nil))).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	// 250 ms at 48 kHz.
	if err := s.Write(t.Context(), audio.PCM{Rate: 48000, Samples: make([]int16, 12000)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := events(t, s); err != nil {
		t.Fatal(err)
	}
	var frames []int
	for _, m := range rec.all() {
		if m.binary {
			frames = append(frames, m.bytes)
		}
	}
	if len(frames) != 3 || frames[0] != 3200 || frames[1] != 3200 || frames[2] != 1600 {
		t.Errorf("frame sizes = %v, want [3200 3200 1600]", frames)
	}
}

func TestRecognizeUtteranceEnd(t *testing.T) {
	t.Parallel()
	script := []any{
		result("hello there", true, false),
		utteranceEnd(),
		utteranceEnd(), // nothing pending: no event
		typed("SpeechStarted"),
		result("", true, false),  // a blank finalized segment adds nothing
		result("", false, false), // a blank interim is dropped
		result("again", true, true),
		result("   ", true, true), // an endpoint with nothing pending
		typed("SpeechStarted"),
	}
	rec := &recorder{}
	s, err := newClient(t, serve(t, listen(t, rec, scripted(script, nil)))).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := pull(t, s)
	var got []speech.Event
	for i := range script {
		if err := s.Write(t.Context(), frame()); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 0, 1, 3, 6, 8: // frames that produce an event; the others produce none
			got = append(got, p.one(t))
		}
	}
	kinds := make([]speech.EventKind, len(got))
	texts := make([]string, len(got))
	for i, ev := range got {
		kinds[i], texts[i] = ev.Kind, ev.Text
	}
	wantKinds := []speech.EventKind{speech.Partial, speech.Final, speech.SpeechStarted, speech.Final, speech.SpeechStarted}
	wantTexts := []string{"hello there", "hello there", "", "again", ""}
	if !reflect.DeepEqual(kinds, wantKinds) || !reflect.DeepEqual(texts, wantTexts) {
		t.Errorf("events = %v %q, want %v %q", kinds, texts, wantKinds, wantTexts)
	}
}

// TestRecognizeMultiSegmentUtterance: several finalized segments join into
// one final, and the language the server names wins over the option.
func TestRecognizeMultiSegmentUtterance(t *testing.T) {
	t.Parallel()
	seg := func(text string, final, sf bool, speaker int) map[string]any {
		return resultWith(final, sf, map[string]any{"transcript": text, "words": wordsOf(text, &speaker), "languages": []string{"es"}})
	}
	script := []any{seg("hola", true, false, 0), seg("amigo", true, true, 1)}
	rec := &recorder{}
	s, err := newClient(t, serve(t, listen(t, rec, scripted(script, nil))), deepgram.WithLanguage("multi"), deepgram.WithDiarize(true)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := pull(t, s)
	_ = s.Write(t.Context(), frame())
	if ev := p.one(t); ev.Kind != speech.Partial || ev.Text != "hola" || ev.Language != "es" {
		t.Errorf("first event = %+v", ev)
	}
	_ = s.Write(t.Context(), frame())
	want := speech.Event{Kind: speech.Final, Text: "hola amigo", Language: "es", Words: []speech.Word{
		{Text: "hola", End: 200 * time.Millisecond, Speaker: "0"},
		{Text: "amigo", End: 200 * time.Millisecond, Speaker: "1"},
	}}
	if got := p.one(t); !reflect.DeepEqual(got, want) {
		t.Errorf("final = %+v, want %+v", got, want)
	}
}

// TestRecognizePunctuatedWords: smart formatting spells words with their
// punctuated form.
func TestRecognizePunctuatedWords(t *testing.T) {
	t.Parallel()
	m := resultWith(true, true, map[string]any{"transcript": "hello world", "words": []any{
		map[string]any{"word": "hello", "punctuated_word": "Hello,", "start": 0.1, "end": 0.4},
		map[string]any{"word": "world", "start": 0.5, "end": 0.9},
	}})
	rec := &recorder{}
	s, err := newClient(t, serve(t, listen(t, rec, scripted([]any{m}, nil)))).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := pull(t, s)
	_ = s.Write(t.Context(), frame())
	got := p.one(t).Words
	want := []speech.Word{
		{Text: "Hello,", Start: 100 * time.Millisecond, End: 400 * time.Millisecond},
		{Text: "world", Start: 500 * time.Millisecond, End: 900 * time.Millisecond},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("words = %+v, want %+v", got, want)
	}
}

// TestCloseSendFlushesPendingUtterance: an utterance that endpointing has not
// closed is delivered when Metadata ends the session.
func TestCloseSendFlushesPendingUtterance(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, err := newClient(t, serve(t, listen(t, rec, scripted([]any{result("last words", true, false)}, nil)))).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	p := pull(t, s)
	_ = s.Write(t.Context(), frame())
	if ev := p.one(t); ev.Kind != speech.Partial {
		t.Fatalf("event = %+v", ev)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil { // idempotent
		t.Errorf("second CloseSend = %v", err)
	}
	got, err := p.rest()
	if err != nil || len(got) != 1 || got[0].Kind != speech.Final || got[0].Text != "last words" {
		t.Errorf("rest = %+v, %v", got, err)
	}
}

// TestCloseSendWithoutAudio: nothing was said, so there is nothing to flush
// and no round trip to wait for.
func TestCloseSendWithoutAudio(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	s, err := newClient(t, serve(t, listen(t, rec, nil))).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := events(t, s); err != nil || len(got) != 0 {
		t.Errorf("events = %+v, %v", got, err)
	}
}

func TestKeepAlive(t *testing.T) {
	t.Parallel()
	got := make(chan incoming, 16)
	rec := &recorder{}
	srv := serve(t, listen(t, rec, func(_ socket, m incoming, _ int) bool { got <- m; return false }))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, deepgram.WithClock(clk), deepgram.WithKeepAlive(5*time.Second)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3 * time.Second)
	if err := s.Write(t.Context(), frame()); err != nil { // moves the idle deadline to t=8s
		t.Fatal(err)
	}
	if m := <-got; !m.binary {
		t.Fatalf("first message = %+v, want audio", m)
	}
	clk.Advance(2 * time.Second) // t=5s: the first timer fires but the stream was not idle
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(t.Context(), frame()); err != nil { // a marker: a keep-alive sent early would arrive before it
		t.Fatal(err)
	}
	if m := <-got; !m.binary {
		t.Fatalf("message at 5s = %+v, want the marker audio, not a keep-alive", m)
	}
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Second) // idle for 5s since the marker
	select {
	case m := <-got:
		if m.binary || m.typ != "KeepAlive" {
			t.Errorf("message = %+v, want KeepAlive", m)
		}
	case <-t.Context().Done():
		t.Fatal("no keep-alive")
	}
}

func TestFlushTimeout(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	// The server hears CloseStream and says nothing.
	srv := serve(t, listen(t, rec, func(_ socket, m incoming, _ int) bool { return m.typ == "CloseStream" }))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, deepgram.WithClock(clk), deepgram.WithKeepAlive(0)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), frame())
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(deepgram.DefaultFlushTimeout)
	_, err = events(t, s)
	var pe *speech.ProviderError
	if !errors.As(err, &pe) || !errors.Is(err, speech.ErrUnavailable) || pe.Code != "flush_timeout" {
		t.Errorf("Events ended with %v, want a flush_timeout ErrUnavailable", err)
	}
}

func TestServerEnds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		end   func(s socket)
		want  error
		final string
	}{
		{"normal close", func(s socket) { s.closeNormally() }, speech.ErrSessionEnded, "so far"},
		{"idle timeout", func(s socket) {
			_ = s.c.Close(1011, "NET-0001: Deepgram did not receive audio data or a keep alive message within the timeout window")
		}, speech.ErrSessionEnded, "so far"},
		{"undecodable audio", func(s socket) { _ = s.c.Close(1008, "DATA-0000: The payload cannot be decoded as audio") }, speech.ErrInvalidRequest, "so far"},
		{"server error", func(s socket) { _ = s.c.Close(1011, "something broke") }, speech.ErrUnavailable, "so far"},
		{"try again", func(s socket) { _ = s.c.Close(1013, "busy") }, speech.ErrRateLimited, "so far"},
		{"error message", func(s socket) {
			s.send(map[string]any{"type": "Error", "variant": "INSUFFICIENT_PERMISSIONS", "description": "no access to " + testKey})
		}, speech.ErrUnauthorized, "so far"},
		{"credits", func(s socket) {
			s.send(map[string]any{"type": "Error", "err_code": "INSUFFICIENT_CREDITS", "message": "out of credit"})
		}, speech.ErrQuotaExceeded, "so far"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			srv := serve(t, listen(t, rec, func(s socket, m incoming, _ int) bool {
				if m.binary {
					s.send(result(tc.final, true, false))
					tc.end(s)
				}
				return false
			}))
			s, err := newClient(t, srv).Recognize(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			_ = s.Write(t.Context(), frame())
			got, err := events(t, s)
			var pe *speech.ProviderError
			if !errors.As(err, &pe) || !errors.Is(err, tc.want) || pe.Provider != "deepgram" {
				t.Fatalf("Events ended with %v, want %v", err, tc.want)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("the key leaked into %q", err)
			}
			// What was heard before the end is not lost.
			if len(got) < 1 || got[len(got)-1].Kind != speech.Final || got[len(got)-1].Text != tc.final {
				t.Errorf("events = %+v, want the pending utterance as a final", got)
			}
		})
	}
}

// TestCancelYieldsContextError: canceling the context passed to Recognize
// ends the stream with the context's error, not with a clean end.
func TestCancelYieldsContextError(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, listen(t, rec, nil))
	ctx, cancel := context.WithCancel(t.Context())
	s, err := newClient(t, srv).Recognize(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	cancel()
	_, err = events(t, s)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Events ended with %v, want context.Canceled", err)
	}
	if err := s.Write(t.Context(), frame()); !errors.Is(err, context.Canceled) {
		t.Errorf("Write after cancel = %v, want context.Canceled", err)
	}
}

func TestRecognizeConnectErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"bad key", 401, `{"err_code":"INVALID_AUTH","err_msg":"Invalid credentials. key ` + testKey + `","request_id":"r"}`, speech.ErrUnauthorized},
		{"forbidden", 403, `{"err_code":"INSUFFICIENT_PERMISSIONS","err_msg":"no"}`, speech.ErrUnauthorized},
		{"no credit", 402, `{"err_code":"INSUFFICIENT_CREDITS","err_msg":"Project balance is too low"}`, speech.ErrQuotaExceeded},
		{"concurrency", 429, `{"err_code":"TOO_MANY_REQUESTS","err_msg":"Too many concurrent requests"}`, speech.ErrRateLimited},
		{"bad query", 400, `{"err_code":"BAD_REQUEST","err_msg":"unknown model"}`, speech.ErrInvalidRequest},
		{"unavailable", 503, "upstream down", speech.ErrUnavailable},
		{"text 500", 500, "boom", speech.ErrUnavailable},
		{"redirect", 307, "", speech.ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newClient(t, serve(t, status(tc.status, tc.body))).Recognize(t.Context())
			var pe *speech.ProviderError
			if !errors.As(err, &pe) || !errors.Is(err, tc.want) || pe.Status != tc.status {
				t.Fatalf("Recognize = %v, want status %d wrapping %v", err, tc.status, tc.want)
			}
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("the key leaked into %q", err)
			}
			if speech.IsFatal(err) != speech.IsFatal(tc.want) {
				t.Errorf("IsFatal(%v) = %v", err, speech.IsFatal(err))
			}
		})
	}
}

func TestRecognizeUnreachable(t *testing.T) {
	t.Parallel()
	srv := serve(t, status(200, ""))
	c := newClient(t, srv)
	srv.Close()
	_, err := c.Recognize(t.Context())
	if !errors.Is(err, speech.ErrUnavailable) || !speech.IsTemporary(err) {
		t.Errorf("Recognize on a closed server = %v, want temporary ErrUnavailable", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Recognize(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Recognize with a canceled context = %v", err)
	}
}

func TestZeroClient(t *testing.T) {
	t.Parallel()
	var c deepgram.Client
	if _, err := c.Recognize(t.Context()); !errors.Is(err, speech.ErrInvalidOption) {
		t.Errorf("Recognize = %v", err)
	}
	if _, err := c.Transcribe(t.Context(), frame()); !errors.Is(err, speech.ErrInvalidOption) {
		t.Errorf("Transcribe = %v", err)
	}
	if c.Name() != "deepgram" {
		t.Errorf("Name = %q", c.Name())
	}
}

package elevenlabs_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
)

func silence(rate, n int) audio.PCM { return audio.PCM{Rate: rate, Samples: make([]int16, n)} }

// events reads every event of s.
func events(t *testing.T, s speech.RecognitionStream) ([]speech.Event, error) {
	t.Helper()
	var out []speech.Event
	for ev, err := range s.Events(t.Context()) {
		if err != nil {
			return out, err
		}
		out = append(out, ev)
	}
	return out, nil
}

// scribe is a fake Scribe realtime server: it answers the first chunk with a
// partial and every committing chunk with a committed transcript.
func scribe(t *testing.T, rec *recorder, extra func(ctx context.Context, c *websocket.Conn, m map[string]any)) http.Handler {
	t.Helper()
	return wsHandler(t, func(ctx context.Context, r *http.Request, c *websocket.Conn) {
		rec.request(r)
		sendMsg(ctx, c, map[string]any{"message_type": "session_started", "session_id": "s1"})
		first := true
		for {
			m, err := readMsg(ctx, c)
			if err != nil {
				return
			}
			rec.add(m)
			if first {
				first = false
				sendMsg(ctx, c, map[string]any{"message_type": "partial_transcript", "text": "turn the"})
			}
			if extra != nil {
				extra(ctx, c, m)
			}
			if m["commit"] == true {
				sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": "turn the lights on", "language_code": "en"})
				sendMsg(ctx, c, map[string]any{
					"message_type": "committed_transcript_with_timestamps", "text": "turn the lights on",
					"words": []any{
						map[string]any{"text": "turn", "start": 0.0, "end": 0.25, "type": "word"},
						map[string]any{"text": " ", "start": 0.25, "end": 0.3, "type": "spacing"},
						map[string]any{"text": "lights", "start": 0.5, "end": 0.75, "type": "word", "speaker_id": "speaker_0"},
					},
				})
			}
		}
	})
}

func TestRecognize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		opts     []elevenlabs.Option
		strategy string
		model    string
		words    bool
	}{
		{"default turn prediction", nil, "turn_prediction", "scribe_v3_live", false},
		{"vad", []elevenlabs.Option{elevenlabs.WithCommitStrategy(elevenlabs.CommitVAD)}, "vad", "scribe_v3_live", false},
		{"manual with language", []elevenlabs.Option{elevenlabs.WithCommitStrategy(elevenlabs.CommitManual), elevenlabs.WithLanguage("en")}, "manual", "scribe_v3_live", false},
		{"other model defaults to vad", []elevenlabs.Option{elevenlabs.WithRealtimeModel("scribe_v2_realtime")}, "vad", "scribe_v2_realtime", false},
		{"words", []elevenlabs.Option{elevenlabs.WithWords(true)}, "turn_prediction", "scribe_v3_live", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := &recorder{}
			srv := serve(t, scribe(t, rec, nil))
			var usage []speech.Usage
			opts := append([]elevenlabs.Option{elevenlabs.WithUsage(func(u speech.Usage) { usage = append(usage, u) })}, tc.opts...)
			s, err := newClient(t, srv, opts...).Recognize(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			// 200 ms at 48 kHz: converted to 16 kHz and cut into 100 ms chunks.
			if err := s.Write(t.Context(), silence(48000, 9600)); err != nil {
				t.Fatal(err)
			}
			if err := s.CloseSend(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, err := events(t, s)
			if err != nil {
				t.Fatal(err)
			}

			u, key := rec.requestURL()
			pu, _ := url.Parse(u)
			if pu.Path != "/v1/speech-to-text/realtime" || key != testKey {
				t.Errorf("request = %q key ok=%v", pu.Path, key == testKey)
			}
			q := pu.Query()
			if q.Get("model_id") != tc.model || q.Get("audio_format") != "pcm_16000" || q.Get("commit_strategy") != tc.strategy {
				t.Errorf("query = %v", q)
			}
			if (q.Get("include_timestamps") == "true") != tc.words {
				t.Errorf("include_timestamps = %q", q.Get("include_timestamps"))
			}
			if tc.name == "manual with language" && q.Get("language_code") != "en" {
				t.Errorf("language_code = %q", q.Get("language_code"))
			}

			var samples int
			var commits int
			for _, m := range rec.all() {
				if m["message_type"] != "input_audio_chunk" || m["sample_rate"] != 16000.0 {
					t.Errorf("message = %v", m)
				}
				samples += len(audioOf(m)) / 2
				if m["commit"] == true {
					commits++
				}
			}
			if samples < 3190 || samples > 3380 { // plus 10 ms of silence that carries the commit
				t.Errorf("server received %d samples, want about 3200 (200 ms at 16 kHz) and a 160-sample tail", samples)
			}
			if commits != 1 {
				t.Errorf("commits = %d, want 1 (at CloseSend)", commits)
			}

			want := []speech.Event{
				{Kind: speech.Partial, Text: "turn the"},
				{Kind: speech.Final, Text: "turn the lights on", Language: "en"},
			}
			if tc.words {
				want[1].Language = ""
				want[1].Words = []speech.Word{
					{Text: "turn", Start: 0, End: 250 * time.Millisecond},
					{Text: "lights", Start: 500 * time.Millisecond, End: 750 * time.Millisecond, Speaker: "speaker_0"},
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("events = %+v, want %+v", got, want)
			}
			if len(usage) != 1 || usage[0].Service != speech.ServiceSTT || usage[0].Unit != "seconds" || usage[0].Amount < 0.19 || usage[0].Amount > 0.21 {
				t.Errorf("usage = %+v", usage)
			}
		})
	}
}

func TestRecognizeNoCommitBeforeCloseSend(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, scribe(t, rec, nil))
	s, err := newClient(t, srv, elevenlabs.WithCommitStrategy(elevenlabs.CommitManual)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for range 3 {
		if err := s.Write(t.Context(), silence(16000, 1600)); err != nil {
			t.Fatal(err)
		}
	}
	// The partial for the first chunk shows the server has the audio.
	for ev, err := range s.Events(t.Context()) {
		if err != nil || ev.Kind != speech.Partial {
			t.Fatalf("event %+v, %v", ev, err)
		}
		break
	}
	for _, m := range rec.all() {
		if m["commit"] == true {
			t.Fatal("committed before CloseSend")
		}
	}
}

func TestRecognizeStreamedFinals(t *testing.T) {
	t.Parallel()
	// With turn prediction the server commits turns on its own; every commit
	// is a Final and the stream goes on.
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		if _, err := readMsg(ctx, c); err != nil {
			return
		}
		for _, text := range []string{"one", "two"} {
			sendMsg(ctx, c, map[string]any{"message_type": "partial_transcript", "text": text})
			sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": text + " done"})
		}
		sendMsg(ctx, c, map[string]any{"message_type": "committed_transcript", "text": "  "})
		sendMsg(ctx, c, map[string]any{"message_type": "partial_transcript", "text": "(silence)"})
		for {
			if _, err := readMsg(ctx, c); err != nil {
				return
			}
		}
	}))
	s, err := newClient(t, srv).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Write(t.Context(), silence(16000, 1600)); err != nil {
		t.Fatal(err)
	}
	var finals []string
	for ev, err := range s.Events(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == speech.Final {
			finals = append(finals, ev.Text)
		}
		if len(finals) == 2 {
			break
		}
	}
	if !reflect.DeepEqual(finals, []string{"one done", "two done"}) {
		t.Errorf("finals = %v", finals)
	}
}

func TestRecognizeNormalEnds(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"session_time_limit_exceeded", "insufficient_audio_activity"} {
		t.Run(typ, func(t *testing.T) {
			t.Parallel()
			srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
				if _, err := readMsg(ctx, c); err != nil {
					return
				}
				sendMsg(ctx, c, map[string]any{"message_type": "partial_transcript", "text": "hello"})
				sendMsg(ctx, c, map[string]any{"message_type": typ, "error": "ended"})
				<-ctx.Done()
			}))
			s, err := newClient(t, srv).Recognize(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if err := s.Write(t.Context(), silence(16000, 1600)); err != nil {
				t.Fatal(err)
			}
			got, err := events(t, s)
			if len(got) != 1 || got[0].Text != "hello" {
				t.Errorf("events = %+v", got)
			}
			var pe *speech.ProviderError
			if !errors.Is(err, speech.ErrSessionEnded) || !errors.As(err, &pe) || pe.Code != typ {
				t.Fatalf("error = %v, want ErrSessionEnded from %s", err, typ)
			}
			if speech.IsFatal(err) || !speech.IsTemporary(err) {
				t.Error("a normal end must not be fatal")
			}
			// A later write reports the end too, not a plain closed stream.
			if err := s.Write(t.Context(), silence(16000, 1600)); !errors.Is(err, speech.ErrSessionEnded) {
				t.Errorf("Write after end = %v", err)
			}
		})
	}
}

func TestRecognizeFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		typ  string
		want error
	}{
		{"auth", "auth_error", speech.ErrUnauthorized},
		{"quota", "quota_exceeded", speech.ErrQuotaExceeded},
		{"rate limited", "rate_limited", speech.ErrRateLimited},
		{"throttled", "commit_throttled", speech.ErrRateLimited},
		{"input", "input_error", speech.ErrInvalidRequest},
		{"chunk size", "chunk_size_exceeded", speech.ErrInvalidRequest},
		{"transcriber", "transcriber_error", speech.ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
				if _, err := readMsg(ctx, c); err != nil {
					return
				}
				sendMsg(ctx, c, map[string]any{"message_type": tc.typ, "error": "details"})
				<-ctx.Done()
			}))
			s, err := newClient(t, srv).Recognize(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			if err := s.Write(t.Context(), silence(16000, 1600)); err != nil {
				t.Fatal(err)
			}
			_, err = events(t, s)
			if !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("server closes", func(t *testing.T) {
		t.Parallel()
		srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
			_, _ = readMsg(ctx, c)
			_ = c.Close(websocket.StatusInternalError, "boom")
		}))
		s, err := newClient(t, srv).Recognize(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		_ = s.Write(t.Context(), silence(16000, 1600))
		if _, err = events(t, s); !errors.Is(err, speech.ErrUnavailable) {
			t.Errorf("error = %v, want ErrUnavailable", err)
		}
	})
}

func TestRecognizeCloseSendWithoutAudio(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, scribe(t, rec, nil))
	s, err := newClient(t, srv).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := events(t, s); err != nil || len(got) != 0 {
		t.Errorf("events = %v, %v", got, err)
	}
}

func TestRecognizeCloseSendPadsEmptyTail(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	srv := serve(t, scribe(t, rec, nil))
	s, err := newClient(t, srv).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	// Exactly one 100 ms chunk: the commit travels in a short silence.
	if err := s.Write(t.Context(), silence(16000, 1600)); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := events(t, s); err != nil {
		t.Fatal(err)
	}
	msgs := rec.all()
	last := msgs[len(msgs)-1]
	if b := audioOf(last); last["commit"] != true || len(b) == 0 {
		t.Errorf("last message = %v", last)
	}
}

func TestRecognizeFlushTimeout(t *testing.T) {
	t.Parallel()
	// The server never answers the commit: the stream ends with an error after
	// the flush timeout instead of hanging.
	srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
		for {
			if _, err := readMsg(ctx, c); err != nil {
				return
			}
		}
	}))
	clk := clock.NewFake(time.Unix(0, 0))
	s, err := newClient(t, srv, elevenlabs.WithClock(clk), elevenlabs.WithFlushTimeout(3*time.Second)).Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), silence(16000, 1600))
	_ = s.CloseSend(t.Context())
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3 * time.Second)
	// Nothing covered the last audio: that is an error, not a clean end.
	got, err := events(t, s)
	if len(got) != 0 || !errors.Is(err, speech.ErrUnavailable) {
		t.Errorf("events = %v, %v; want ErrUnavailable", got, err)
	}
}

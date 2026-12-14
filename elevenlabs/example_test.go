package elevenlabs_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
)

// fakeAPI answers the way ElevenLabs does, so the examples run offline.
func fakeAPI() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/voices":
			_, _ = w.Write([]byte(`{"voices":[{"voice_id":"v1","name":"Rachel","category":"premade"}]}`))
		case "/v1/speech-to-text":
			_, _ = w.Write([]byte(`{"language_code":"en","text":"turn the lights on","words":[{"text":"turn","start":0,"end":0.2,"type":"word"}]}`))
		case "/v1/speech-to-text/realtime":
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = c.CloseNow() }()
			for {
				_, b, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if bytes.Contains(b, []byte(`"commit":true`)) {
					_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"message_type":"committed_transcript","text":"turn the lights on"}`))
				}
			}
		default: // a synthesis socket
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = c.CloseNow() }()
			for {
				_, b, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if bytes.Contains(b, []byte(`"close_socket"`)) {
					_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"audio":"AAAAAAAAAAA=","isFinal":true}`))
					_ = c.Close(websocket.StatusNormalClosure, "")
					return
				}
			}
		}
	}))
}

// Create a client and print it: the API key is never shown, so a Client can
// be logged freely.
func ExampleNew() {
	c, err := elevenlabs.New("xi-secret-key", elevenlabs.WithVoice("voice-id"), elevenlabs.WithOutputRate(48000))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(c, c.Name())
	// Output: elevenlabs.Client{[REDACTED]} elevenlabs
}

// Speak a reply while a language model is still writing it: text goes into a
// stream piece by piece, and speech.Fill collects the audio into a Take that
// a Pacer or a file writer can follow.
func ExampleClient_SynthesizeStream() {
	srv := fakeAPI()
	defer srv.Close()
	ctx := context.Background()
	c, _ := elevenlabs.New("key", elevenlabs.WithBaseURL(srv.URL), elevenlabs.WithVoice("voice-id"), elevenlabs.WithOutputRate(16000))

	stream, err := c.SynthesizeStream(ctx) // returns at once; connects in the background
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = stream.Close() }()
	take := speech.NewTake(16000)
	go func() {
		_ = stream.Write(ctx, "[laughs] Hello there, ") // audio tags work on v3 and v4 models
		_ = stream.Write(ctx, "how are you today?")
		_ = stream.CloseSend(ctx)
	}()
	if err := speech.Fill(ctx, take, stream); err != nil {
		fmt.Println(err)
		return
	}
	line, _ := take.Finished(ctx)
	fmt.Println(line.Audio.Rate, "Hz,", len(line.Audio.Samples), "samples")
	// Output: 16000 Hz, 4 samples
}

// Recognize speech: audio of any rate goes in, Scribe's transcripts come out.
// Wrap the client with speech.NewResilient for retries and a fallback.
func ExampleClient_Recognize() {
	srv := fakeAPI()
	defer srv.Close()
	ctx := context.Background()
	c, _ := elevenlabs.New("key", elevenlabs.WithBaseURL(srv.URL))

	stream, err := c.Recognize(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = stream.Close() }()
	_ = stream.Write(ctx, audio.PCM{Rate: 48000, Samples: make([]int16, 4800)})
	_ = stream.CloseSend(ctx) // commits the rest and waits for the last final
	for ev, err := range stream.Events(ctx) {
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(ev.Kind, ev.Text)
	}
	// Output: final turn the lights on
}

// Transcribe a whole recording in one request.
func ExampleClient_Transcribe() {
	srv := fakeAPI()
	defer srv.Close()
	c, _ := elevenlabs.New("key", elevenlabs.WithBaseURL(srv.URL))
	tr, err := c.Transcribe(context.Background(), audio.PCM{Rate: 16000, Samples: make([]int16, 1600)})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(tr.Language, tr.Text, len(tr.Words))
	// Output: en turn the lights on 1
}

// List the voices of an account, for a settings page.
func ExampleClient_Voices() {
	srv := fakeAPI()
	defer srv.Close()
	c, _ := elevenlabs.New("key", elevenlabs.WithBaseURL(srv.URL))
	voices, err := c.Voices(context.Background())
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, v := range voices {
		fmt.Println(v.ID, v.Name, v.Category)
	}
	// Output: v1 Rachel premade
}

package deepgram_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/deepgram"
	"github.com/aurimasniekis/go-x/speech"
)

// fakeAPI answers the way Deepgram does, so the examples run offline.
func fakeAPI() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Connection"), "Upgrade") {
			_, _ = w.Write([]byte(`{"results":{"channels":[{"alternatives":[{"transcript":"Turn the lights on.","words":[{"word":"turn","start":0,"end":0.2}]}]}]}}`))
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			switch {
			case typ == websocket.MessageBinary:
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"Results","is_final":true,"speech_final":true,"channel":{"alternatives":[{"transcript":"Turn the lights on."}]}}`))
			case strings.Contains(string(b), "CloseStream"):
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"type":"Metadata"}`))
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
		}
	}))
}

// Create a client and print it: the API key is never shown, so a Client can
// be logged freely.
func ExampleNew() {
	c, err := deepgram.New("dg-secret-key", deepgram.WithModel("nova-3"), deepgram.WithLanguage("en"))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(c, c.Name())
	// Output: deepgram.Client{[REDACTED]} deepgram
}

// Recognize speech live: audio of any rate goes in, Deepgram's transcripts
// come out. CloseSend flushes the last words and ends Events when the server
// confirms. Wrap the client with speech.NewResilient for retries and a
// fallback provider.
func ExampleClient_Recognize() {
	srv := fakeAPI()
	defer srv.Close()
	ctx := context.Background()
	c, _ := deepgram.New("key", deepgram.WithBaseURL(srv.URL))

	stream, err := c.Recognize(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = stream.Close() }()
	_ = stream.Write(ctx, audio.PCM{Rate: 48000, Samples: make([]int16, 4800)})
	_ = stream.CloseSend(ctx)
	for ev, err := range stream.Events(ctx) {
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(ev.Kind, ev.Text)
	}
	// Output: final Turn the lights on.
}

// Transcribe a whole recording in one request. Combine it with
// speech.NewSegmented and a voice activity detector to make it streaming.
func ExampleClient_Transcribe() {
	srv := fakeAPI()
	defer srv.Close()
	c, _ := deepgram.New("key", deepgram.WithBaseURL(srv.URL))
	tr, err := c.Transcribe(context.Background(), audio.PCM{Rate: 16000, Samples: make([]int16, 1600)})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(tr.Text, len(tr.Words))
	// Output: Turn the lights on. 1
}

// Deepgram is a speech.Recognizer, so it can sit behind speech.NewResilient
// as the fallback of another provider.
func ExampleClient_Name() {
	c, _ := deepgram.New("key")
	var r speech.Recognizer = c
	fmt.Println(r.Name())
	// Output: deepgram
}

package speech_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/audio/vad"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

// Recognize speech with a fallback: the primary provider rejects the key,
// so the stream switches to the fallback and replays the audio into it.
// Provider failures are handled inside the stream; the application sees
// transcripts, plus health changes through the callback.
func Example() {
	ctx := context.Background()
	primary := speechtest.NewRecognizer("primary", speechtest.Session{
		OpenErr: &speech.ProviderError{Provider: "primary", Status: 401},
	})
	fallback := speechtest.NewRecognizer("fallback", speechtest.Session{Steps: []speechtest.Step{
		{Event: speech.Event{Kind: speech.Final, Text: "turn the lights on"}, OnCloseSend: true},
	}})

	r, err := speech.NewResilient(primary,
		speech.WithFallback(fallback),
		speech.WithReplay(true), // keep the clip so the fallback hears all of it
		speech.WithHealth(func(c speech.HealthChange) {
			fmt.Printf("%s healthy=%v\n", c.Provider, c.Healthy)
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	stream, err := r.Recognize(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = stream.Close() }()

	clip := audio.PCM{Rate: 16000, Samples: make([]int16, 1600)}
	if err := stream.Write(ctx, clip); err != nil {
		fmt.Println(err)
		return
	}
	if err := stream.CloseSend(ctx); err != nil { // end of audio: finals still arrive
		fmt.Println(err)
		return
	}
	for ev, err := range stream.Events(ctx) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		fmt.Println(ev.Kind, ev.Text)
	}
	// Output:
	// primary healthy=false
	// fallback healthy=true
	// final turn the lights on
}

// NewResilient reports an out-of-range option as [speech.ErrInvalidOption].
func ExampleNewResilient() {
	_, err := speech.NewResilient(speechtest.NewRecognizer("a"), speech.WithRetries(-1))
	fmt.Println(errors.Is(err, speech.ErrInvalidOption))
	// Output: true
}

type shout struct{}

// Transcribe pretends to recognize the recording.
func (shout) Transcribe(context.Context, audio.PCM) (speech.Transcript, error) {
	return speech.Transcript{Text: "hello world"}, nil
}

// Segmented makes a batch transcriber stream: voice activity detection cuts
// the audio into utterances and each one becomes a final.
func ExampleSegmented() {
	ctx := context.Background()
	stream, err := speech.Segmented(shout{}, vad.Config{}).Recognize(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = stream.Close() }()

	loud := audio.PCM{Rate: 16000, Samples: make([]int16, 6400)} // 400 ms
	for i := range loud.Samples {
		loud.Samples[i] = 8000
	}
	_ = stream.Write(ctx, loud)
	_ = stream.CloseSend(ctx) // flushes the utterance in progress
	for ev, err := range stream.Events(ctx) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		fmt.Println(strings.TrimSpace(ev.Kind.String() + " " + ev.Text))
	}
	// Output:
	// speech_started
	// final hello world
}

// Classify errors with [speech.IsTemporary] and [speech.IsFatal]; providers
// return a [speech.ProviderError] whose class follows the HTTP status.
func ExampleIsTemporary() {
	rateLimited := &speech.ProviderError{Provider: "acme", Status: 429}
	badKey := &speech.ProviderError{Provider: "acme", Status: 401}
	fmt.Println(speech.IsTemporary(rateLimited), errors.Is(rateLimited, speech.ErrRateLimited))
	fmt.Println(speech.IsTemporary(badKey), speech.IsFatal(badKey))
	// Output:
	// true true
	// false true
}

// Stream a language model's reply into sentences to speak, as soon as each
// one is complete.
func ExampleSplitter() {
	s := speech.NewSplitter(speech.WithMinLength(10))
	for _, delta := range []string{"Sure, I can", " help with that. The ", "meeting is at 3.5 p", "m today. Anything el", "se?"} {
		for _, sentence := range s.Push(delta) {
			fmt.Println(sentence)
		}
	}
	for _, rest := range s.Flush() {
		fmt.Println(rest)
	}
	// Output:
	// Sure, I can help with that.
	// The meeting is at 3.5 pm today.
	// Anything else?
}

// Clean model output for speaking.
func ExampleSpeakable() {
	fmt.Println(speech.Speakable("**Done!** See [the report](https://example.com/r) or https://example.com."))
	fmt.Println(speech.StripTags("[whispers] Come closer."))
	fmt.Println(speech.Blank("[music] ..."))
	// Output:
	// Done! See the report or the link.
	// Come closer.
	// true
}

// Fill collects a streamed synthesis into a [speech.Take]; a [speech.Pacer]
// then plays takes in order, one fixed-size frame per call to Next, which the
// sink's ticker makes every 10 ms.
func ExampleFill() {
	ctx := context.Background()
	synth := &speechtest.Synthesizer{PerChar: 10 * time.Millisecond}
	stream, err := synth.SynthesizeStream(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = stream.Close() }()

	take := speech.NewTake(speechtest.DefaultRate)
	filled := make(chan error, 1)
	go func() { filled <- speech.Fill(ctx, take, stream) }()

	text := "Hello."
	take.AppendText(text)
	_ = stream.Write(ctx, text)
	_ = stream.CloseSend(ctx)
	if err := <-filled; err != nil {
		fmt.Println(err)
		return
	}

	pacer := speech.NewPacer(speechtest.DefaultRate, 10*time.Millisecond)
	pacer.Push("greeting", take)
	frames := 0
	for {
		frame, ended := pacer.Next() // the sink's ticker calls this
		if len(ended) > 0 {
			fmt.Printf("%s played in %d frames of %d samples, %d gaps\n",
				ended[0].ID, frames, len(frame), pacer.Gaps())
			return
		}
		frames++
	}
	// Output: greeting played in 6 frames of 240 samples, 0 gaps
}

// A [speech.Take] is read at each reader's own pace.
func ExampleTake() {
	take := speech.NewTake(24000)
	take.AppendText("Hi.")
	take.Append(speech.Chunk{Audio: audio.PCM{Rate: 24000, Samples: []int16{1, 2, 3, 4}}})

	buf := make([]int16, 3)
	n := take.Read(0, buf) // a reader that keeps its own position
	fmt.Println(buf[:n], take.Snapshot().Done)

	take.Done(nil)
	line, err := take.Finished(context.Background())
	fmt.Println(line.Text, len(line.Audio.Samples), err)
	// Output:
	// [1 2 3] false
	// Hi. 4 <nil>
}

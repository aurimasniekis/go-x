package speechtest_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

// A scripted recognizer: the step fires once the code under test has written
// one chunk of audio.
func ExampleRecognizer() {
	ctx := context.Background()
	rec := speechtest.NewRecognizer("fake", speechtest.Session{Steps: []speechtest.Step{
		{Event: speech.Event{Kind: speech.Partial, Text: "turn"}, AfterWrites: 1},
		{Event: speech.Event{Kind: speech.Final, Text: "turn it off"}, OnCloseSend: true},
	}})
	stream, _ := rec.Recognize(ctx)
	defer func() { _ = stream.Close() }()

	_ = stream.Write(ctx, audio.PCM{Rate: 16000, Samples: make([]int16, 160)})
	_ = stream.CloseSend(ctx)
	for ev, err := range stream.Events(ctx) {
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(ev.Kind, ev.Text)
	}
	fmt.Println("chunks received:", len(rec.Audio()))
	// Output:
	// partial turn
	// final turn it off
	// chunks received: 1
}

// A fake synthesizer speaks a tone, 20 ms per character by default, with one
// aligned character each.
func ExampleSynthesizer() {
	var synth speechtest.Synthesizer
	line, _ := synth.Synthesize(context.Background(), "Hi!")
	fmt.Println(len(line.Align), line.Audio.Duration(), line.Align[2].Start)
	// Output: 3 60ms 40ms
}

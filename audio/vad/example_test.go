package vad_test

import (
	"fmt"
	"math"

	"github.com/aurimasniekis/go-x/audio/vad"
)

// Cut a stream into utterances: feed audio as it arrives and act on the
// events. Here one second of speech-like tone sits between silences.
func Example() {
	const rate = 16000
	tone := make([]int16, rate)
	for i := range tone {
		tone[i] = int16(0.3 * 32767 * math.Sin(2*math.Pi*300*float64(i)/rate))
	}

	d := vad.New(vad.Config{Rate: rate})
	var events []vad.Event
	events = append(events, d.Push(make([]int16, rate/2))...)
	events = append(events, d.Push(tone)...)
	events = append(events, d.Push(make([]int16, 2*rate))...)

	for _, e := range events {
		switch e.Kind {
		case vad.Start:
			fmt.Println("speech started")
		case vad.End:
			fmt.Printf("utterance of %.1f s\n", float64(len(e.Samples))/rate)
		}
	}
	// Output:
	// speech started
	// utterance of 1.5 s
}

// Flush returns the utterance that is still in progress when the stream
// ends, without waiting for silence.
func ExampleDetector_Flush() {
	d := vad.New(vad.Config{Rate: 1000, MinSpeech: 40, Silence: 100})
	loud := make([]int16, 200)
	for i := range loud {
		loud[i] = 10000
	}
	d.Push(loud)
	fmt.Println(d.Speaking(), len(d.Flush()), d.Speaking())
	// Output: true 200 false
}

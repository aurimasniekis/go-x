package oggopus_test

import (
	"fmt"
	"math"
	"os"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/oggopus"
)

// tone returns a second of a 440 Hz sine at 16 kHz.
func tone() audio.PCM {
	s := make([]int16, 16000)
	for i := range s {
		s[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/16000))
	}
	return audio.PCM{Rate: 16000, Samples: s}
}

// Encode PCM of any rate as Ogg Opus and read it back.
func ExampleEncode() {
	ogg, err := oggopus.Encode(tone())
	if err != nil {
		panic(err)
	}
	pcm, err := oggopus.Decode(ogg)
	if err != nil {
		panic(err)
	}
	fmt.Println(pcm.Rate, len(pcm.Samples))
	// Output: 48000 48000
}

// Decode a voice note, here at 16 kHz for speech recognition.
func ExampleDecode() {
	ogg, err := os.ReadFile("testdata/hybrid.opus")
	if err != nil {
		panic(err)
	}
	pcm, err := oggopus.Decode(ogg, oggopus.WithRate(16000))
	if err != nil {
		panic(err)
	}
	fmt.Println(pcm.Rate, pcm.Duration())
	// Output: 16000 3s
}

// Probe reads the duration without decoding.
func ExampleProbe() {
	ogg, err := os.ReadFile("testdata/silk.opus")
	if err != nil {
		panic(err)
	}
	info, err := oggopus.Probe(ogg)
	if err != nil {
		panic(err)
	}
	fmt.Println(info.Channels, info.PreSkip, info.Duration)
	// Output: 1 312 3s
}

// EncodeVoiceNote returns what Telegram's sendVoice needs: the Ogg Opus file,
// the duration in seconds and the packed waveform.
func ExampleEncodeVoiceNote() {
	vn, err := oggopus.EncodeVoiceNote(tone())
	if err != nil {
		panic(err)
	}
	fmt.Println(vn.Duration, len(vn.Waveform))
	// Output: 1 63
}

// Waveform packs peak levels 0..31, five bits each, least significant bit
// first.
func ExampleWaveform() {
	pcm := audio.PCM{Rate: 8000, Samples: []int16{0, 0, 5000, 5000, 10000, 10000, 20000, 20000}}
	w := oggopus.Waveform(pcm, 4)
	fmt.Printf("% x\n", w)
	fmt.Println(oggopus.UnpackWaveform(w)[:4]) //nolint:staticcheck // printing the levels as numbers is the point
	// Output:
	// 00 c1 0f
	// [0 8 16 31]
}

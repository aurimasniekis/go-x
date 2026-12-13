package audio_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/audio"
)

func FuzzDecodeWAV(f *testing.F) {
	f.Add(audio.PCM{Rate: 16000, Samples: []int16{1, -2, 3}}.WAV())
	f.Add([]byte("RIFF\x00\x00\x00\x00WAVEfmt \x10\x00\x00\x00"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := audio.DecodeWAV(b)
		if err == nil && (p.Rate < audio.MinWAVRate || p.Rate > audio.MaxWAVRate) {
			t.Fatalf("success with rate %d", p.Rate)
		}
	})
}

func FuzzResample(f *testing.F) {
	f.Add([]byte{1, 0, 2, 0, 3, 0}, 8000, 16000)
	f.Fuzz(func(t *testing.T, b []byte, from, to int) {
		if from > 1<<20 || to > 1<<20 {
			return
		}
		p := audio.FromBytes(from, b).Resample(to)
		if (from <= 0 || to <= 0) && len(p.Samples) != 0 {
			t.Fatal("invalid rates must give empty audio")
		}
	})
}

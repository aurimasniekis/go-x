package audio_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

func BenchmarkResample(b *testing.B) {
	p := tone(24000, time.Second, 0.5)
	for b.Loop() {
		_ = p.Resample(16000)
	}
}

func BenchmarkChunker(b *testing.B) {
	c := audio.NewChunker(16000, 100*time.Millisecond)
	p := tone(16000, 20*time.Millisecond, 0.5)
	for b.Loop() {
		_ = c.Push(p)
	}
}

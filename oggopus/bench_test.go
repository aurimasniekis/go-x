package oggopus

import "testing"

func BenchmarkEncode60s(b *testing.B) {
	in := speechLike(48000, 60)
	b.SetBytes(int64(len(in.Samples) * 2))
	for b.Loop() {
		if _, err := Encode(in); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDecode60s(b *testing.B) {
	in := speechLike(48000, 60)
	ogg, err := Encode(in)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(in.Samples) * 2))
	for b.Loop() {
		if _, err := Decode(ogg); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWaveform60s(b *testing.B) {
	in := speechLike(16000, 60)
	for b.Loop() {
		Waveform(in, 100)
	}
}

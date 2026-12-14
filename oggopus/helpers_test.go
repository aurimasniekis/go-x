package oggopus

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/audio"
)

// speechLike synthesizes a voiced, speech-like signal: a harmonic series with
// moving pitch, vowel formants and syllable amplitude, with pauses. It is
// deterministic, so tests need no recorded voice.
func speechLike(rate int, seconds float64) audio.PCM {
	n := int(float64(rate) * seconds)
	s := make([]int16, n)
	phase := 0.0
	formants := [][3]float64{{700, 1200, 2600}, {300, 2200, 3000}, {500, 1500, 2500}, {350, 800, 2400}}
	for i := range s {
		t := float64(i) / float64(rate)
		syl := math.Mod(t*3.2, 1) // syllable position
		env := math.Sin(math.Pi*syl) * math.Sin(math.Pi*syl)
		if math.Mod(t, 2.2) > 1.7 { // a pause
			env = 0
		}
		f0 := 110 + 40*math.Sin(2*math.Pi*0.7*t) + 25*syl
		phase += 2 * math.Pi * f0 / float64(rate)
		f := formants[int(t*3.2)%len(formants)]
		var v float64
		for h := 1; h*int(f0) < rate/2 && h < 40; h++ {
			hf := float64(h) * f0
			gain := 0.0
			for _, fc := range f {
				d := (hf - fc) / 180
				gain += math.Exp(-d * d)
			}
			v += gain / float64(h) * math.Sin(float64(h)*phase)
		}
		s[i] = int16(env * v * 5000)
	}
	return audio.PCM{Rate: rate, Samples: s}
}

// correlation returns the normalised cross-correlation of a and b over
// their common length.
func correlation(a, b []int16) float64 {
	n := min(len(a), len(b))
	var ab, aa, bb float64
	for i := range n {
		x, y := float64(a[i]), float64(b[i])
		ab += x * y
		aa += x * x
		bb += y * y
	}
	if aa == 0 || bb == 0 {
		return 0
	}
	return ab / math.Sqrt(aa*bb)
}

// envelopeCorrelation correlates the RMS envelopes of a and b in 20 ms blocks.
func envelopeCorrelation(a, b []int16, rate int) float64 {
	block := rate / 50
	n := min(len(a), len(b)) / block
	ea, eb := make([]int16, n), make([]int16, n)
	for i := range n {
		ea[i] = int16(audio.Level(a[i*block:(i+1)*block]) * 32767)
		eb[i] = int16(audio.Level(b[i*block:(i+1)*block]) * 32767)
	}
	return correlation(ea, eb)
}

func readFixture(tb testing.TB, name string) []byte {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		tb.Fatal(err)
	}
	return b
}

// pages splits an Ogg file into its parsed pages, failing the test on any
// error.
func pages(tb testing.TB, b []byte) []page {
	tb.Helper()
	var out []page
	for len(b) > 0 {
		pg, n, err := parsePage(b)
		if err != nil {
			tb.Fatalf("page %d: %v", len(out), err)
		}
		out = append(out, pg)
		b = b[n:]
	}
	return out
}

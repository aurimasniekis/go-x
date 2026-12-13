package audio_test

import (
	"bytes"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/audio"
)

// Convert provider audio (24 kHz little-endian bytes) to the 16 kHz a
// recognizer wants, and look at it.
func Example() {
	raw := make([]byte, 2*2400) // 100 ms of silence at 24 kHz
	p := audio.FromBytes(24000, raw)
	q := p.Resample(16000)
	fmt.Println(p.Duration(), q.Rate, len(q.Samples), q.Level())
	// Output: 100ms 16000 1600 0
}

// PCM.Resample converts between sample rates with linear interpolation.
func ExamplePCM_Resample() {
	p := audio.PCM{Rate: 100, Samples: []int16{0, 100, 200, 300}}
	fmt.Println(p.Resample(200).Samples)
	// Output: [0 50 100 150 200 250 300 300]
}

// PCM.WAV and DecodeWAV round-trip audio through a WAV file image.
func ExampleDecodeWAV() {
	wav := audio.PCM{Rate: 8000, Samples: []int16{1, -2, 3}}.WAV()
	p, err := audio.DecodeWAV(wav)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Rate, p.Samples)

	_, err = audio.DecodeWAV([]byte("not audio"))
	fmt.Println(err)
	// Output:
	// 8000 [1 -2 3]
	// audio: not a WAV file: missing RIFF/WAVE header
}

// A Chunker turns audio pushed in arbitrary sizes into fixed frames at the
// rate a streaming API expects.
func ExampleChunker() {
	c := audio.NewChunker(16000, 100*time.Millisecond)
	// 24 kHz audio arrives in 60 ms pieces.
	piece := audio.PCM{Rate: 24000, Samples: make([]int16, 1440)}
	for range 5 {
		for _, frame := range c.Push(piece) {
			fmt.Println("send", len(frame), "samples")
		}
	}
	fmt.Println("left over:", len(c.Rest()))
	// Output:
	// send 1600 samples
	// send 1600 samples
	// send 1600 samples
	// left over: 0
}

// A Meter counts the audio sent so that it can be reported as usage.
func ExampleMeter() {
	var m audio.Meter
	m.Add(audio.PCM{Rate: 16000, Samples: make([]int16, 8000)})
	m.Add(audio.PCM{Rate: 16000, Samples: make([]int16, 16000)})
	fmt.Println(m.Take(), m.Take())
	// Output: 1.5s 0s
}

// A WAVWriter records audio as it arrives; Close fixes up the header.
// Any io.WriteSeeker works; here, a file would be typical.
func ExampleWAVWriter() {
	var buf seekBuffer
	w := audio.NewWAVWriter(&buf, 16000)
	_ = w.Write([]int16{1, 2})
	_ = w.Write([]int16{3})
	_ = w.Close()

	p, _ := audio.DecodeWAV(buf.b)
	fmt.Println(p.Rate, p.Samples, bytes.Equal(buf.b, p.WAV()))
	// Output: 16000 [1 2 3] true
}

// seekBuffer is a minimal in-memory io.WriteSeeker.
type seekBuffer struct {
	b   []byte
	pos int
}

func (s *seekBuffer) Write(p []byte) (int, error) {
	if end := s.pos + len(p); end > len(s.b) {
		s.b = append(s.b, make([]byte, end-len(s.b))...)
	}
	copy(s.b[s.pos:], p)
	s.pos += len(p)
	return len(p), nil
}

func (s *seekBuffer) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case 0:
		s.pos = int(off)
	case 1:
		s.pos += int(off)
	default:
		s.pos = len(s.b) + int(off)
	}
	return int64(s.pos), nil
}

package oggopus

import "github.com/aurimasniekis/go-x/audio"

// maxBars bounds the bars Waveform produces.
const maxBars = 1 << 16

// Waveform returns the waveform Telegram shows on a voice note: bars peak
// levels, each the loudest sample of an equal slice of the audio, scaled to
// 0..31 against the loudest bar and packed 5 bits each, least significant bit
// first, into (bars*5+7)/8 bytes. Telegram's apps use 100 bars (63 bytes);
// [EncodeVoiceNote] does the same. Silence and empty audio give all zero
// levels. bars below 1 returns nil; bars is capped at 65536.
func Waveform(pcm audio.PCM, bars int) []byte {
	if bars < 1 {
		return nil
	}
	bars = min(bars, maxBars)
	s := pcm.Samples
	peaks := make([]int32, bars)
	var loudest int32
	for i := range peaks {
		lo, hi := i*len(s)/bars, (i+1)*len(s)/bars
		for _, v := range s[lo:hi] {
			a := int32(v)
			if a < 0 {
				a = -a
			}
			peaks[i] = max(peaks[i], a)
		}
		loudest = max(loudest, peaks[i])
	}
	out := make([]byte, (bars*5+7)/8)
	if loudest == 0 {
		return out
	}
	for i, p := range peaks {
		level := (int64(p)*31 + int64(loudest)/2) / int64(loudest)
		pos := i * 5
		v := int(level) << (pos % 8)
		out[pos/8] |= byte(v)
		if v>>8 != 0 {
			out[pos/8+1] |= byte(v >> 8)
		}
	}
	return out
}

// UnpackWaveform returns the levels (0..31) packed in a Telegram waveform,
// len(b)*8/5 of them, the way Telegram's apps read it.
func UnpackWaveform(b []byte) []byte {
	out := make([]byte, len(b)*8/5)
	for i := range out {
		pos := i * 5
		v := int(b[pos/8]) >> (pos % 8)
		if pos%8 > 3 {
			v |= int(b[pos/8+1]) << (8 - pos%8)
		}
		out[i] = byte(v & 31)
	}
	return out
}

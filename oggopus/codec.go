package oggopus

import (
	"fmt"

	"github.com/thesyncim/gopus"
)

// nativeRates are the sample rates the Opus codec takes directly.
//
//nolint:gochecknoglobals // constant list
var nativeRates = [...]int{8000, 12000, 16000, 24000, 48000}

func isNativeRate(hz int) bool {
	for _, r := range nativeRates {
		if r == hz {
			return true
		}
	}
	return false
}

// maxPacketBytes is the largest Opus packet the decoder accepts: 48 frames of
// 1275 bytes plus headers, rounded up.
const maxPacketBytes = 1 << 16

// maxFrameSamples is the longest packet in samples per channel at 48 kHz
// (120 ms).
const maxFrameSamples = 5760

// guard turns a panic inside the codec into an error. The decoder reads
// untrusted files, so a bug in the third-party codec must not crash the caller.
func guard(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%w: codec failure: %v", ErrInvalidOgg, r)
	}
}

func newDecoder(rate, channels, gainQ8 int) (*gopus.Decoder, error) {
	cfg := gopus.DefaultDecoderConfig(rate, channels)
	cfg.MaxPacketBytes = maxPacketBytes
	dec, err := gopus.NewDecoder(cfg)
	if err != nil {
		return nil, fmt.Errorf("oggopus: decoder: %w", err)
	}
	if err := dec.SetGain(gainQ8); err != nil {
		return nil, fmt.Errorf("%w: output gain: %w", ErrInvalidOgg, err)
	}
	return dec, nil
}

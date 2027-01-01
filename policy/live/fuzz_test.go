package live_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/policy/live"
)

// Whatever a loader answers, the served snapshot is the first with the
// highest sequence seen so far.
func FuzzLoaderAnswers(f *testing.F) {
	f.Add([]byte{1, 2, 3})
	f.Add([]byte{5, 4, 5, 0, 255, 254, 6})
	f.Add([]byte{255, 1, 1, 129})

	f.Fuzz(func(t *testing.T, answers []byte) {
		var answer byte

		// The low 7 bits are the sequence and the high bit the revision;
		// 255 is an error and 254 is ErrUnchanged.
		v := newValue(t, func(context.Context, uint64) (live.Snapshot[byte], error) {
			switch answer {
			case 255:
				return live.Snapshot[byte]{}, errors.New("down")
			case 254:
				return live.Snapshot[byte]{}, live.ErrUnchanged
			}

			return live.Snapshot[byte]{
				Value:    answer,
				Revision: string(rune('a' + answer>>7)),
				Sequence: uint64(answer & 127),
			}, nil
		})

		var want byte

		for _, answer = range answers {
			_, err := v.GetFresh(t.Context(), 0)

			if answer < 254 && answer&127 > want&127 {
				want = answer
			}

			got, getErr := v.Get()
			if want == 0 {
				if !errors.Is(getErr, live.ErrNotLoaded) {
					t.Fatalf("Get() = %+v, %v; want ErrNotLoaded", got, getErr)
				}

				continue
			}

			if got.Value != want || got.Sequence != uint64(want&127) {
				t.Fatalf("after %d (error %v) Get() = %+v, want %d", answer, err, got, want)
			}
		}
	})
}

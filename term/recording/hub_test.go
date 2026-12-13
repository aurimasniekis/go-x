package recording_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/term/recording"
)

func rec(seq uint64) recording.Record {
	return recording.Record{Seq: seq, Kind: recording.KindOutput, Data: []byte("x")}
}

func drain(v *recording.Viewer) []uint64 {
	var got []uint64
	for {
		select {
		case r, ok := <-v.C:
			if !ok {
				return got
			}
			got = append(got, r.Seq)
		default:
			return got
		}
	}
}

func TestHub(t *testing.T) {
	t.Parallel()
	var h recording.Hub
	h.Publish("run", rec(1)) // nobody listens yet
	a := h.Subscribe("run", 0)
	b := h.Subscribe("run", 2)
	other := h.Subscribe("other", 4)
	if h.Viewers("run") != 2 || a.Run() != "run" {
		t.Fatalf("Viewers = %d", h.Viewers("run"))
	}
	h.Publish("run", rec(2), recording.Record{}, rec(3))
	h.Publish("run", rec(4))
	if got := drain(a); !slices.Equal(got, []uint64{2, 3, 4}) || a.Lagged() {
		t.Errorf("a got %v lagged %v", got, a.Lagged())
	}
	if got := drain(b); !slices.Equal(got, []uint64{2, 3}) || !b.Lagged() {
		t.Errorf("b got %v lagged %v", got, b.Lagged())
	}
	if !b.TakeLagged() || b.TakeLagged() || b.Lagged() {
		t.Error("TakeLagged did not clear the mark")
	}
	if got := drain(other); len(got) != 0 {
		t.Errorf("other run got %v", got)
	}

	a.Close()
	a.Close()
	if _, ok := <-a.C; ok {
		t.Error("C open after Close")
	}
	if h.Viewers("run") != 1 {
		t.Errorf("Viewers after Close = %d", h.Viewers("run"))
	}
	h.Publish("run", rec(5))
	h.End("run")
	if got := drain(b); !slices.Equal(got, []uint64{5}) {
		t.Errorf("b after End got %v", got)
	}
	if _, ok := <-b.C; ok {
		t.Error("C open after End")
	}
	b.Close() // after End: nothing to do
	if h.Viewers("run") != 0 {
		t.Errorf("Viewers after End = %d", h.Viewers("run"))
	}
	other.Close()
	if h.Viewers("other") != 0 {
		t.Errorf("Viewers(other) = %d", h.Viewers("other"))
	}
}

// TestHubRace publishes, subscribes and closes concurrently; run with -race.
func TestHubRace(t *testing.T) {
	t.Parallel()
	var h recording.Hub
	var wg sync.WaitGroup
	for p := range 4 {
		wg.Go(func() {
			for i := range 200 {
				h.Publish("run", rec(uint64(p*1000+i+1)))
			}
		})
	}
	for range 8 {
		wg.Go(func() {
			for range 20 {
				v := h.Subscribe("run", 4)
				var last uint64
				for range 3 {
					select {
					case r := <-v.C:
						last = r.Seq
					default:
					}
				}
				_ = last
				_ = v.TakeLagged()
				v.Close()
			}
		})
	}
	wg.Go(func() {
		for range 20 {
			h.End("run")
			_ = h.Viewers("run")
		}
	})
	wg.Wait()
	h.End("run")
	if h.Viewers("run") != 0 {
		t.Errorf("Viewers = %d after End", h.Viewers("run"))
	}
}

func TestHubCopiesData(t *testing.T) {
	t.Parallel()
	var h recording.Hub
	v := h.Subscribe("run", 4)
	buf := []byte("first")
	h.Publish("run", recording.Record{Seq: 1, Kind: recording.KindOutput, Data: buf})
	copy(buf, "XXXXX") // the recorder reuses its read buffer
	if got := <-v.C; string(got.Data) != "first" {
		t.Errorf("viewer got %q, want the data as published", got.Data)
	}
}

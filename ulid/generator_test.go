package ulid_test

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ulid"
)

// counter returns a deterministic entropy source: every byte it fills is
// the next value of a wrapping counter.
func counter(start byte) func([]byte) {
	var mu sync.Mutex
	next := start
	return func(b []byte) {
		mu.Lock()
		defer mu.Unlock()
		for i := range b {
			b[i] = next
			next++
		}
	}
}

// constant returns an entropy source that fills every byte with v.
func constant(v byte) func([]byte) {
	return func(b []byte) {
		for i := range b {
			b[i] = v
		}
	}
}

func fixedClock(t time.Time) func() time.Time { return func() time.Time { return t } }

var epoch2023 = time.UnixMilli(1700000000000)

func TestGeneratorDeterministic(t *testing.T) {
	t.Parallel()
	g := ulid.NewGenerator(ulid.WithClock(fixedClock(epoch2023)), ulid.WithEntropy(counter(0)))
	// First: entropy 00 01 .. 09 with the headroom bit cleared.
	// Second: step = next counter byte (0x0a) + 1 = 11.
	got := []string{g.New().String(), g.New().String()}
	want := []string{"01HF7YAT00000G40R40M30E209", "01HF7YAT00000G40R40M30E20M"}
	if !slices.Equal(got, want) {
		t.Errorf("New() sequence = %q, want %q", got, want)
	}
}

func TestGeneratorMonotonicSameMillisecond(t *testing.T) {
	t.Parallel()
	g := ulid.NewGenerator(ulid.WithClock(fixedClock(epoch2023)))
	prev := g.New()
	for range 10000 {
		next := g.New()
		if next.Compare(prev) <= 0 {
			t.Fatalf("not increasing: %v then %v", prev, next)
		}
		if next.Timestamp() != prev.Timestamp() {
			t.Fatalf("timestamp changed: %v then %v", prev, next)
		}
		prev = next
	}
}

func TestGeneratorHeadroomPreventsOverflow(t *testing.T) {
	t.Parallel()
	// Worst case: all-ones entropy, so the first ULID starts as high as the
	// headroom bit allows and every step is the maximum of 256.
	g := ulid.NewGenerator(ulid.WithEntropy(constant(0xff)))
	first := g.NewAt(epoch2023)
	if !strings.HasPrefix(first.String(), "01HF7YAT00") || first[6]&0x80 != 0 {
		t.Errorf("first ULID %v does not keep the headroom bit clear", first)
	}
	prev := first
	for range 1000 {
		next := g.NewAt(epoch2023)
		if next.Compare(prev) <= 0 || next.Timestamp() != first.Timestamp() {
			t.Fatalf("overflowed or reordered: %v then %v", prev, next)
		}
		prev = next
	}
}

func TestGeneratorInterleavedTimes(t *testing.T) {
	t.Parallel()
	g := ulid.NewGenerator()
	a, b := epoch2023, epoch2023.Add(time.Hour)
	var seqA, seqB []ulid.ULID
	for range 100 {
		seqA = append(seqA, g.NewAt(a))
		seqB = append(seqB, g.NewAt(b))
	}
	for _, seq := range [][]ulid.ULID{seqA, seqB} {
		if !slices.IsSortedFunc(seq, ulid.ULID.Compare) {
			t.Error("IDs of one millisecond are not increasing when times interleave")
		}
	}
}

func TestGeneratorEvictsOldMilliseconds(t *testing.T) {
	t.Parallel()
	// The counter entropy makes the outcome observable: the first ULID's
	// random part starts with byte 0x00. A stepped ULID keeps that byte; a
	// fresh sequence after eviction draws a new one (10 here, because 4096
	// milliseconds x 10 bytes wrap the counter back to 10).
	tests := []struct {
		name      string
		others    int
		wantFresh bool
	}{
		{"still tracked", 4095, false},
		{"evicted", 4096, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := ulid.NewGenerator(ulid.WithEntropy(counter(0)))
			first := g.NewAt(epoch2023)
			for i := range tt.others {
				g.NewAt(epoch2023.Add(time.Duration(i+1) * time.Millisecond))
			}
			again := g.NewAt(epoch2023)
			if fresh := again[6] != first[6]; fresh != tt.wantFresh {
				t.Errorf("after %d other milliseconds: fresh = %v, want %v (first %v, again %v)", tt.others, fresh, tt.wantFresh, first, again)
			}
			if !tt.wantFresh && again.Compare(first) <= 0 {
				t.Errorf("tracked millisecond did not increase: %v then %v", first, again)
			}
		})
	}
}

func TestGeneratorZeroValue(t *testing.T) {
	t.Parallel()
	var g ulid.Generator
	before := time.Now().UnixMilli()
	u := g.New()
	if ts := int64(u.Timestamp()); ts < before || ts > time.Now().UnixMilli() {
		t.Errorf("zero Generator used timestamp %d, want around %d", ts, before)
	}
	if u.Compare(g.New()) >= 0 && u.Timestamp() == g.New().Timestamp() {
		t.Error("zero Generator is not monotonic")
	}
}

func TestGeneratorNilOptionIgnored(t *testing.T) {
	t.Parallel()
	g := ulid.NewGenerator(nil, ulid.WithClock(fixedClock(epoch2023)))
	if got := g.New().Timestamp(); got != 1700000000000 {
		t.Errorf("Timestamp() = %d", got)
	}
}

func TestGeneratorNewAtPanicsOutOfRange(t *testing.T) {
	t.Parallel()
	for _, tm := range []time.Time{
		time.UnixMilli(-1),
		time.UnixMilli(int64(ulid.MaxTimestamp) + 1),
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("NewAt(%v) did not panic", tm)
				}
			}()
			var g ulid.Generator
			g.NewAt(tm)
		}()
	}
	var g ulid.Generator
	if got := g.NewAt(time.UnixMilli(int64(ulid.MaxTimestamp))).Timestamp(); got != ulid.MaxTimestamp {
		t.Errorf("NewAt(max).Timestamp() = %d", got)
	}
}

func TestGeneratorConcurrent(t *testing.T) {
	t.Parallel()
	g := ulid.NewGenerator(ulid.WithClock(fixedClock(epoch2023)))
	const workers, perWorker = 8, 500
	results := make([][]ulid.ULID, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for range perWorker {
				results[w] = append(results[w], g.New())
			}
		})
	}
	wg.Wait()
	seen := make(map[ulid.ULID]bool, workers*perWorker)
	for _, seq := range results {
		if !slices.IsSortedFunc(seq, ulid.ULID.Compare) {
			t.Error("a goroutine observed decreasing ULIDs")
		}
		for _, u := range seq {
			if seen[u] {
				t.Fatalf("duplicate ULID %v", u)
			}
			seen[u] = true
		}
	}
}

func TestNewIDWith(t *testing.T) {
	t.Parallel()
	g := ulid.NewGenerator(ulid.WithClock(fixedClock(epoch2023)), ulid.WithEntropy(counter(0)))
	id := ulid.NewIDWith[userKind](g)
	if got, want := id.String(), "usr_01hf7yat00000g40r40m30e209"; got != want {
		t.Errorf("NewIDWith() = %q, want %q", got, want)
	}
	next := ulid.NewIDAt[userKind](g, epoch2023)
	if next.Compare(id) <= 0 || !next.Time().Equal(epoch2023) {
		t.Errorf("NewIDAt() = %v, want a later ID at %v", next, epoch2023)
	}
	defer func() {
		if recover() == nil {
			t.Error("NewIDWith with an invalid prefix did not panic")
		}
	}()
	ulid.NewIDWith[badKind](g)
}

func TestGeneratorKeepsFrequentlyUsedMillisecond(t *testing.T) {
	t.Parallel()
	// A millisecond in constant use (a frozen clock) must stay tracked while
	// many other milliseconds come and go: eviction is least recently used.
	g := ulid.NewGenerator()
	prev := g.NewAt(epoch2023)
	for i := range 3 * 4096 {
		g.NewAt(epoch2023.Add(time.Duration(i+1) * time.Millisecond))
		next := g.NewAt(epoch2023)
		if next.Compare(prev) <= 0 {
			t.Fatalf("round %d: not increasing: %v then %v", i, prev, next)
		}
		prev = next
	}
}

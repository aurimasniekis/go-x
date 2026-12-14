package objstore

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"testing"
)

// TestLocalPutDeleteSameDirRace puts and deletes distinct keys below one
// prefix from many goroutines: Delete prunes the directory the other puts are
// writing into, which must never fail a put.
func TestLocalPutDeleteSameDirRace(t *testing.T) {
	t.Parallel()
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	body := []byte("x")
	const workers, rounds = 8, 200
	errs := make(chan error, workers*rounds*2)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range rounds {
				key := fmt.Sprintf("a/b/w%d-%d", w, i)
				if err := l.Put(ctx, key, bytes.NewReader(body), int64(len(body)), ""); err != nil {
					errs <- fmt.Errorf("put %s: %w", key, err)
				}
				if err := l.Delete(ctx, key); err != nil {
					errs <- fmt.Errorf("delete %s: %w", key, err)
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for info, err := range l.List(ctx, "") {
		t.Errorf("leftover %v %v", info, err)
	}
}

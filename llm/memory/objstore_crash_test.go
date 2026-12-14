package memory_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/objstore"
)

var errCrash = errors.New("process died")

// hookStore is an object store that runs a hook before deleting a content
// object and can "crash": once crashed, every call fails and changes
// nothing, as if the process had died. Like a network store (S3), it fails
// calls whose context has ended.
type hookStore struct {
	*objstore.Local

	mu           sync.Mutex
	beforeDelete func(ctx context.Context, key string)
	crashAfter   string // crash right after deleting this key
	crashed      bool
}

func (h *hookStore) down(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.crashed {
		return errCrash
	}
	return ctx.Err()
}

func (h *hookStore) Put(ctx context.Context, key string, r io.Reader, size int64, sum string) error {
	if err := h.down(ctx); err != nil {
		return err
	}
	return h.Local.Put(ctx, key, r, size, sum)
}

func (h *hookStore) Open(ctx context.Context, key string) (objstore.Object, error) {
	if err := h.down(ctx); err != nil {
		return nil, err
	}
	return h.Local.Open(ctx, key)
}

func (h *hookStore) Stat(ctx context.Context, key string) (objstore.Info, error) {
	if err := h.down(ctx); err != nil {
		return objstore.Info{}, err
	}
	return h.Local.Stat(ctx, key)
}

func (h *hookStore) Delete(ctx context.Context, key string) error {
	if err := h.down(ctx); err != nil {
		return err
	}
	if fn := h.beforeDelete; fn != nil && strings.Contains(key, "/.blobs/") {
		h.beforeDelete = nil
		fn(ctx, key)
	}
	// The request is already on its way when the hook cancels ctx.
	if err := h.Local.Delete(context.WithoutCancel(ctx), key); err != nil {
		return err
	}
	h.mu.Lock()
	if key == h.crashAfter {
		h.crashed = true
	}
	h.mu.Unlock()
	return nil
}

func objstoreFixture(t *testing.T) (*objstore.Local, *hookStore, *memory.ObjstoreBlobs, [32]byte, []byte) {
	t.Helper()
	local, err := objstore.NewLocal(t.TempDir() + "/objects")
	if err != nil {
		t.Fatal(err)
	}
	hs := &hookStore{Local: local}
	blobs := newObjstoreBlobs(t, hs)
	data := []byte("kept\n")
	sum := sha256.Sum256(data)
	if err := blobs.Put(t.Context(), demo, sum, data); err != nil {
		t.Fatal(err)
	}
	if err := blobs.Touch(t.Context(), demo, sum, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	return local, hs, blobs, sum, data
}

func contentKey(sum [32]byte) string {
	h := hex.EncodeToString(sum[:])
	return demo.String() + "/.blobs/" + h[:2] + "/" + h
}

// TestObjstoreDeleteCanceledKeepsTouched: a commit touches the content
// (and gets nil) while Maintain's Delete runs, and Maintain's context ends
// right then. The content must survive: the re-check and the restore do
// not depend on the context.
func TestObjstoreDeleteCanceledKeepsTouched(t *testing.T) {
	t.Parallel()
	_, hs, blobs, sum, data := objstoreFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	hs.beforeDelete = func(ctx context.Context, _ string) {
		// The commit's own context, not Maintain's.
		if err := blobs.Touch(context.WithoutCancel(ctx), demo, sum, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Errorf("Touch during Delete: %v", err)
		}
		cancel()
	}
	if deleted, _ := blobs.Delete(ctx, demo, sum, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)); deleted {
		t.Fatal("Delete removed content touched after its first check")
	}
	got, err := blobs.Get(t.Context(), demo, sum)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("Get after a canceled Delete = %q, %v", got, err)
	}
}

// TestObjstoreDeleteCrashKeepsTouched: the process dies right after the
// content object is deleted, before Delete could see the racing Touch and
// put it back. After a restart the content must still be readable (from
// the tombstone), so a head that references it is never left dangling.
func TestObjstoreDeleteCrashKeepsTouched(t *testing.T) {
	t.Parallel()
	local, hs, blobs, sum, data := objstoreFixture(t)
	hs.crashAfter = contentKey(sum)
	hs.beforeDelete = func(ctx context.Context, _ string) {
		if err := blobs.Touch(ctx, demo, sum, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Errorf("Touch during Delete: %v", err)
		}
	}
	if _, err := blobs.Delete(t.Context(), demo, sum, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)); !errors.Is(err, errCrash) {
		t.Fatalf("Delete = %v, want the crash", err)
	}
	if _, err := local.Stat(t.Context(), contentKey(sum)); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("content object still there (%v): the crash came too late to test anything", err)
	}
	restarted := newObjstoreBlobs(t, local)
	if err := restarted.Touch(t.Context(), demo, sum, time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("Touch after the crash: %v", err)
	}
	got, err := restarted.Get(t.Context(), demo, sum)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("Get after the crash = %q, %v", got, err)
	}
	if _, err := local.Stat(t.Context(), contentKey(sum)); err != nil {
		t.Fatalf("content not put back: %v", err)
	}
	// A later Delete, once the content is old again, removes it for good.
	deleted, err := restarted.Delete(t.Context(), demo, sum, time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || !deleted {
		t.Fatalf("Delete = %v, %v", deleted, err)
	}
	if _, err := restarted.Get(t.Context(), demo, sum); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Get after the delete: %v, want ErrNotFound", err)
	}
}

// TestObjstoreDeleteCrashNoTouch: a Delete interrupted with no racing Touch
// leaves only garbage (a tombstone), never an error for readers.
func TestObjstoreDeleteCrashNoTouch(t *testing.T) {
	t.Parallel()
	local, hs, blobs, sum, data := objstoreFixture(t)
	hs.crashAfter = contentKey(sum)
	if _, err := blobs.Delete(t.Context(), demo, sum, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)); !errors.Is(err, errCrash) {
		t.Fatalf("Delete = %v, want the crash", err)
	}
	got, err := newObjstoreBlobs(t, local).Get(t.Context(), demo, sum)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("Get after the crash = %q, %v", got, err)
	}
}

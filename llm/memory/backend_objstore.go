package memory

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"iter"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/objstore"
)

// ObjstoreBlobs stores content in an [objstore.Store] (local disk or S3)
// under "<scope>/.blobs/<2 hex>/<64 hex>". Create it with [NewObjstoreBlobs].
// Content is checked against its SHA-256 on put (by the store) and on read.
//
// It implements [Blobs] and [BlobLister]; List needs a store that implements
// [objstore.Lister] (Local and S3 do). Object stores cannot set modification
// times, so a touch is a small marker object under
// "<scope>/.touch/<2 hex>/<64 hex>" holding the time; markers of deleted
// content are left behind. Object stores have no compare-and-swap,
// so there is no objstore [Heads]: pair it with a [Dir] (one host) or [SQL]
// (several hosts) for the heads. ObjstoreBlobs is safe for concurrent use.
type ObjstoreBlobs struct {
	store objstore.Store
	max   int64
}

// NewObjstoreBlobs returns blobs stored in st. It returns an error wrapping
// [ErrInvalidOption] when st is nil.
func NewObjstoreBlobs(st objstore.Store) (*ObjstoreBlobs, error) {
	if st == nil {
		return nil, fmt.Errorf("%w: nil object store", ErrInvalidOption)
	}
	return &ObjstoreBlobs{store: st, max: 1 << 30}, nil
}

func objKey(scope Scope, s sum) (string, error) {
	return objKeyIn(scope, ".blobs", s)
}

func objKeyIn(scope Scope, kind string, s sum) (string, error) {
	if err := checkBackendScope(scope); err != nil {
		return "", err
	}
	h := hexOf(s)
	return scope.String() + "/" + kind + "/" + h[:2] + "/" + h, nil
}

// Put implements [Blobs]: an existing object is left alone.
func (o *ObjstoreBlobs) Put(ctx context.Context, scope Scope, s [32]byte, data []byte) error {
	key, err := objKey(scope, s)
	if err != nil {
		return err
	}
	if _, err := o.store.Stat(ctx, key); err == nil {
		return nil
	} else if !errors.Is(err, objstore.ErrNotFound) {
		return fmt.Errorf("memory: %w", err)
	}
	if err := o.store.Put(ctx, key, bytes.NewReader(data), int64(len(data)), hexOf(s)); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

// Get implements [Blobs], verifying the content.
func (o *ObjstoreBlobs) Get(ctx context.Context, scope Scope, s [32]byte) ([]byte, error) {
	key, err := objKey(scope, s)
	if err != nil {
		return nil, err
	}
	obj, err := o.store.Open(ctx, key)
	if errors.Is(err, objstore.ErrNotFound) {
		return nil, fmt.Errorf("%w: blob %s in %s", ErrNotFound, hexOf(s), scope)
	}
	if err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	defer func() { _ = obj.Close() }()
	data, err := io.ReadAll(io.LimitReader(obj, o.max))
	if err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	if hashOf(data) != s {
		return nil, fmt.Errorf("%w: blob %s in %s", ErrCorrupt, hexOf(s), scope)
	}
	return data, nil
}

// List implements [BlobLister]. It yields an error wrapping
// [ErrInvalidOption] when the store cannot list.
func (o *ObjstoreBlobs) List(ctx context.Context, scope Scope) iter.Seq2[[32]byte, error] {
	return func(yield func([32]byte, error) bool) {
		if err := checkBackendScope(scope); err != nil {
			yield(sum{}, err)
			return
		}
		l, ok := o.store.(objstore.Lister)
		if !ok {
			yield(sum{}, fmt.Errorf("%w: the object store cannot list", ErrInvalidOption))
			return
		}
		prefix := scope.String() + "/.blobs/"
		for info, err := range l.List(ctx, prefix) {
			if err != nil {
				yield(sum{}, fmt.Errorf("memory: %w", err))
				return
			}
			rest := strings.TrimPrefix(info.Key, prefix)
			fan, name, ok := strings.Cut(rest, "/")
			var s sum
			if !ok || len(fan) != 2 || len(name) != 64 || !strings.HasPrefix(name, fan) {
				continue
			}
			if _, err := hex.Decode(s[:], []byte(name)); err != nil {
				continue
			}
			if !yield(s, nil) {
				return
			}
		}
	}
}

// Touch implements [BlobLister]: it writes the time to the content's marker
// object, then checks that the content exists.
func (o *ObjstoreBlobs) Touch(ctx context.Context, scope Scope, s [32]byte, at time.Time) error {
	key, err := objKey(scope, s)
	if err != nil {
		return err
	}
	tkey, _ := objKeyIn(scope, ".touch", s)
	if cur, err := o.touched(ctx, tkey); err != nil {
		return err
	} else if at.After(cur) {
		stamp := []byte(at.UTC().Format(time.RFC3339Nano))
		if err := o.store.Put(ctx, tkey, bytes.NewReader(stamp), int64(len(stamp)), ""); err != nil {
			return fmt.Errorf("memory: %w", err)
		}
	}
	if _, err := o.store.Stat(ctx, key); errors.Is(err, objstore.ErrNotFound) {
		return fmt.Errorf("%w: blob %s in %s", ErrNotFound, hexOf(s), scope)
	} else if err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

// touched reads a marker object; zero when there is none.
func (o *ObjstoreBlobs) touched(ctx context.Context, tkey string) (time.Time, error) {
	obj, err := o.store.Open(ctx, tkey)
	if errors.Is(err, objstore.ErrNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("memory: %w", err)
	}
	defer func() { _ = obj.Close() }()
	data, err := io.ReadAll(io.LimitReader(obj, 64))
	if err != nil {
		return time.Time{}, fmt.Errorf("memory: %w", err)
	}
	t, err := time.Parse(time.RFC3339Nano, string(data))
	if err != nil {
		return time.Time{}, nil //nolint:nilerr // a damaged marker counts as never touched
	}
	return t, nil
}

// Delete implements [BlobLister]. Object stores have no conditional delete,
// so Delete reads the content first, deletes it, and puts it back when the
// marker shows a Touch that raced with it; Touch writes its marker before it
// checks the content, so one of the two always sees the other.
func (o *ObjstoreBlobs) Delete(ctx context.Context, scope Scope, s [32]byte, before time.Time) (bool, error) {
	key, err := objKey(scope, s)
	if err != nil {
		return false, err
	}
	tkey, _ := objKeyIn(scope, ".touch", s)
	if t, err := o.touched(ctx, tkey); err != nil || !t.Before(before) {
		return false, err
	}
	data, err := o.Get(ctx, scope, s)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil && !errors.Is(err, ErrCorrupt) {
		return false, err
	}
	if err := o.store.Delete(ctx, key); err != nil {
		return false, fmt.Errorf("memory: %w", err)
	}
	if t, err := o.touched(ctx, tkey); err != nil || !t.Before(before) {
		if data != nil {
			if perr := o.store.Put(ctx, key, bytes.NewReader(data), int64(len(data)), hexOf(s)); perr != nil {
				return false, fmt.Errorf("memory: restore blob: %w", perr)
			}
		}
		return false, err
	}
	return true, nil
}

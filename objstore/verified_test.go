package objstore_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/objstore/storetest"
)

func TestVerifiedConformance(t *testing.T) {
	t.Parallel()
	storetest.Run(t, func(t *testing.T) objstore.Store {
		t.Helper()
		return objstore.Verified(newLocal(t))
	})
}

// bare hides every optional interface of a store.
type bare struct{ objstore.Store }

func TestVerifiedOptionalInterfaces(t *testing.T) {
	t.Parallel()
	local := newLocal(t)
	tests := []struct {
		name         string
		inner        objstore.Store
		wantL, wantR bool
	}{
		{"local", local, true, true},
		{"bare", bare{local}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			v := objstore.Verified(tt.inner)
			if _, ok := v.(objstore.Lister); ok != tt.wantL {
				t.Errorf("Lister = %v, want %v", ok, tt.wantL)
			}
			if _, ok := v.(objstore.Renamer); ok != tt.wantR {
				t.Errorf("Renamer = %v, want %v", ok, tt.wantR)
			}
		})
	}
}

type onlyLister struct {
	objstore.Store
	objstore.Lister
}

type onlyRenamer struct {
	objstore.Store
	objstore.Renamer
}

func TestVerifiedPartialInterfaces(t *testing.T) {
	t.Parallel()
	l := newLocal(t)
	vl := objstore.Verified(onlyLister{l, l})
	if _, ok := vl.(objstore.Lister); !ok {
		t.Error("lister lost")
	}
	if _, ok := vl.(objstore.Renamer); ok {
		t.Error("renamer invented")
	}
	vr := objstore.Verified(onlyRenamer{l, l})
	if _, ok := vr.(objstore.Renamer); !ok {
		t.Error("renamer lost")
	}
	if _, ok := vr.(objstore.Lister); ok {
		t.Error("lister invented")
	}
}

func TestVerifiedPut(t *testing.T) {
	t.Parallel()
	data := []byte("payload")
	sum := sumOf(data)
	addressed := "blobs/" + sum
	tests := []struct {
		name    string
		key     string
		sum     string
		wantErr error
	}{
		{"plain key with sum", "plain", sum, nil},
		{"plain key without sum", "plain", "", nil},
		{"addressed key without sum uses the address", addressed, "", nil},
		{"addressed key with its sum", addressed, sum, nil},
		{"addressed key with another sum", addressed, sumOf([]byte("x")), objstore.ErrChecksum},
		{"invalid key", "a//b", sum, objstore.ErrInvalidKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := objstore.Verified(newLocal(t))
			err := s.Put(t.Context(), tt.key, bytes.NewReader(data), int64(len(data)), tt.sum)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Put = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestVerifiedOpenDetectsDamage(t *testing.T) {
	t.Parallel()
	good := []byte("the original content, long enough to read in pieces")
	sum := sumOf(good)
	key := "blobs/" + sum
	inner := newLocal(t)
	// Damaged content stored behind the verified store's back.
	if err := inner.Put(t.Context(), key, strings.NewReader("DAMAGED"+string(good[7:])), int64(len(good)), ""); err != nil {
		t.Fatal(err)
	}
	s := objstore.Verified(inner)

	t.Run("put of a damaged body to its address fails", func(t *testing.T) {
		t.Parallel()
		err := s.Put(t.Context(), "other/"+sum, strings.NewReader("wrong"), 5, "")
		if !errors.Is(err, objstore.ErrChecksum) {
			t.Fatalf("Put = %v, want ErrChecksum", err)
		}
	})
	t.Run("sequential read fails at the end", func(t *testing.T) {
		t.Parallel()
		o, err := s.Open(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = o.Close() }()
		got, err := io.ReadAll(o)
		if !errors.Is(err, objstore.ErrChecksum) {
			t.Fatalf("ReadAll = %q, %v, want ErrChecksum", got, err)
		}
		if len(got) >= len(good) {
			t.Fatalf("the damaged content was delivered whole (%d bytes)", len(got))
		}
	})
	t.Run("reading again after a seek to the start checks again", func(t *testing.T) {
		t.Parallel()
		o, err := s.Open(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = o.Close() }()
		_, _ = io.ReadAll(o)
		if _, err := o.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(o); !errors.Is(err, objstore.ErrChecksum) {
			t.Fatalf("second pass: %v, want ErrChecksum", err)
		}
	})
	t.Run("a ranged read passes through", func(t *testing.T) {
		t.Parallel()
		o, err := s.Open(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = o.Close() }()
		if _, err := o.Seek(10, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(o); err != nil {
			t.Fatalf("a read from the middle is unchecked, got %v", err)
		}
	})
	t.Run("a plain key is not checked", func(t *testing.T) {
		t.Parallel()
		mustPut(t, inner, "plain", []byte("anything"))
		if got := mustRead(t, s, "plain"); string(got) != "anything" {
			t.Fatalf("read %q", got)
		}
	})
}

func TestVerifiedOpenGoodContent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"small", []byte("x")},
		{"larger", bytes.Repeat([]byte("abc"), 50_000)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := objstore.Verified(newLocal(t))
			key := "a/" + sumOf(tt.data)
			mustPut(t, s, key, tt.data)
			for pass := range 2 { // a second pass after a seek back also verifies
				got := mustRead(t, s, key)
				if !bytes.Equal(got, tt.data) {
					t.Fatalf("pass %d read %d bytes, want %d", pass, len(got), len(tt.data))
				}
			}
			o, err := s.Open(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = o.Close() }()
			_, _ = io.ReadAll(o)
			if _, err := o.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(o); err != nil || !bytes.Equal(got, tt.data) {
				t.Fatalf("after a seek back: %d bytes, %v", len(got), err)
			}
		})
	}
}

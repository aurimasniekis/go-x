package objstore_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/objstore"
)

var epoch = time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)

func TestCASWriteDeduplicates(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			inner, age := b.new(t)
			counting := &countingStore{Store: inner}
			now := time.Now()
			cas, err := objstore.NewCAS(counting, objstore.WithClock(func() time.Time { return now }), objstore.WithSpoolDir(t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			data := bytes.Repeat([]byte("dedup "), 500)
			sum, size, err := cas.Write(t.Context(), bytes.NewReader(data), 1<<20)
			if err != nil || sum != sumOf(data) || size != int64(len(data)) {
				t.Fatalf("Write = %q, %d, %v", sum, size, err)
			}
			blobKey, _ := cas.Key(sum)
			age(blobKey, now) // the fake S3 stamps a fixed old time
			sum2, _, err := cas.Write(t.Context(), bytes.NewReader(data), 1<<20)
			if err != nil || sum2 != sum {
				t.Fatalf("second Write = %q, %v", sum2, err)
			}
			if n := counting.puts.Load(); n != 1 {
				t.Fatalf("puts = %d, want 1: the second write must deduplicate", n)
			}
			// Different bytes are different blobs.
			if _, _, err := cas.Write(t.Context(), strings.NewReader("other"), 0); err != nil {
				t.Fatal(err)
			}
			if n := counting.puts.Load(); n != 2 {
				t.Fatalf("puts = %d, want 2", n)
			}
			// Time passes: the blob is stored again, which refreshes it.
			now = now.Add(time.Hour)
			if _, _, err := cas.Write(t.Context(), bytes.NewReader(data), 0); err != nil {
				t.Fatal(err)
			}
			if n := counting.puts.Load(); n != 3 {
				t.Fatalf("puts = %d, want 3: old content must be refreshed", n)
			}
			key, _ := cas.Key(sum)
			if key != "sha256/"+sum[:2]+"/"+sum {
				t.Fatalf("Key = %q", key)
			}
			if got := mustRead(t, inner, key); !bytes.Equal(got, data) {
				t.Fatal("stored content differs")
			}
		})
	}
}

func TestCASWriteLimit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		max     int64
		wantErr error
	}{
		{"under", "1234", 5, nil},
		{"exactly", "12345", 5, nil},
		{"over", "123456", 5, objstore.ErrTooLarge},
		{"unlimited", strings.Repeat("x", 100), 0, nil},
		{"negative is unlimited", "abc", -1, nil},
		{"empty", "", 1, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cas := &objstore.CAS{Store: newLocal(t)}
			sum, size, err := cas.Write(t.Context(), strings.NewReader(tt.content), tt.max)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Write = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				if _, err := cas.Open(t.Context(), sumOf([]byte(tt.content))); !errors.Is(err, objstore.ErrNotFound) {
					t.Fatalf("a refused write stored the blob: %v", err)
				}
				return
			}
			if sum != sumOf([]byte(tt.content)) || size != int64(len(tt.content)) {
				t.Fatalf("Write = %q, %d", sum, size)
			}
		})
	}
}

func TestCASWriteErrors(t *testing.T) {
	t.Parallel()
	t.Run("reader fails", func(t *testing.T) {
		t.Parallel()
		cas := &objstore.CAS{Store: newLocal(t)}
		r := io.MultiReader(strings.NewReader("abc"), errReader{})
		if _, _, err := cas.Write(t.Context(), r, 0); !errors.Is(err, errBoom) {
			t.Fatalf("Write = %v, want errBoom", err)
		}
	})
	t.Run("store refuses", func(t *testing.T) {
		t.Parallel()
		cas := &objstore.CAS{Store: failingStore{newLocal(t)}}
		if _, _, err := cas.Write(t.Context(), strings.NewReader("abc"), 0); !errors.Is(err, errBoom) {
			t.Fatalf("Write = %v, want errBoom", err)
		}
	})
	t.Run("stat fails", func(t *testing.T) {
		t.Parallel()
		cas := &objstore.CAS{Store: statFails{newLocal(t)}}
		if _, _, err := cas.Write(t.Context(), strings.NewReader("abc"), 0); !errors.Is(err, errBoom) {
			t.Fatalf("Write = %v, want errBoom", err)
		}
	})
	t.Run("bad spool directory", func(t *testing.T) {
		t.Parallel()
		cas, err := objstore.NewCAS(newLocal(t), objstore.WithSpoolDir("/nonexistent/dir"))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := cas.Write(t.Context(), strings.NewReader("abc"), 0); err == nil {
			t.Fatal("Write succeeded")
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		cas := &objstore.CAS{Store: newLocal(t)}
		ctx, cancel := withCancel(t)
		cancel()
		if _, _, err := cas.Write(ctx, strings.NewReader("abc"), 0); err == nil {
			t.Fatal("Write succeeded")
		}
	})
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errBoom }

func TestNewCAS(t *testing.T) {
	t.Parallel()
	if _, err := objstore.NewCAS(nil); !errors.Is(err, objstore.ErrInvalidOption) {
		t.Fatalf("NewCAS(nil) = %v", err)
	}
	if _, err := objstore.NewCAS(newLocal(t), objstore.WithRefreshAfter(-time.Second)); !errors.Is(err, objstore.ErrInvalidOption) {
		t.Fatalf("NewCAS with a negative refresh = %v", err)
	}
	if _, err := objstore.NewCAS(newLocal(t), objstore.WithRefreshAfter(time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func TestCASRefreshAfter(t *testing.T) {
	t.Parallel()
	inner := &countingStore{Store: newLocal(t)}
	now := time.Now()
	cas, err := objstore.NewCAS(inner, objstore.WithRefreshAfter(10*time.Minute), objstore.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	write := func() {
		t.Helper()
		if _, _, err := cas.Write(t.Context(), strings.NewReader("same"), 0); err != nil {
			t.Fatal(err)
		}
	}
	write()
	now = now.Add(9 * time.Minute)
	write()
	if n := inner.puts.Load(); n != 1 {
		t.Fatalf("puts = %d before the refresh age", n)
	}
	now = now.Add(2 * time.Minute)
	write()
	if n := inner.puts.Load(); n != 2 {
		t.Fatalf("puts = %d after the refresh age", n)
	}
}

func TestCASOpen(t *testing.T) {
	t.Parallel()
	inner := newLocal(t)
	cas := &objstore.CAS{Store: inner}
	sum, _, err := cas.Write(t.Context(), strings.NewReader("content"), 0)
	if err != nil {
		t.Fatal(err)
	}
	o, err := cas.Open(t.Context(), sum)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(o); err != nil || string(got) != "content" {
		t.Fatalf("read %q, %v", got, err)
	}
	_ = o.Close()
	if _, err := cas.Open(t.Context(), sumOf([]byte("absent"))); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Open of a missing blob: %v", err)
	}
	for _, bad := range []string{"", "xyz", strings.ToUpper(sum)} {
		if _, err := cas.Open(t.Context(), bad); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Fatalf("Open(%q) = %v, want ErrInvalidKey", bad, err)
		}
	}
	// A blob damaged on the store fails its verification at the end.
	key, _ := cas.Key(sum)
	if err := inner.Put(t.Context(), key, strings.NewReader("c0ntent"), 7, ""); err != nil {
		t.Fatal(err)
	}
	o, err = cas.Open(t.Context(), sum)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = o.Close() }()
	if _, err := io.ReadAll(o); !errors.Is(err, objstore.ErrChecksum) {
		t.Fatalf("read of damaged content: %v, want ErrChecksum", err)
	}
}

func TestCASRemove(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			store, age := b.new(t)
			cas := &objstore.CAS{Store: store}
			sum, _, err := cas.Write(t.Context(), strings.NewReader("old blob"), 0)
			if err != nil {
				t.Fatal(err)
			}
			key, _ := cas.Key(sum)
			age(key, epoch)
			if removed, err := cas.Remove(t.Context(), sum, epoch.Add(-time.Hour)); err != nil || removed {
				t.Fatalf("Remove with an older cutoff = %v, %v", removed, err)
			}
			if removed, err := cas.Remove(t.Context(), sum, epoch.Add(time.Hour)); err != nil || !removed {
				t.Fatalf("Remove = %v, %v", removed, err)
			}
			if removed, err := cas.Remove(t.Context(), sum, epoch.Add(time.Hour)); err != nil || removed {
				t.Fatalf("Remove of a missing blob = %v, %v", removed, err)
			}
			if _, err := cas.Remove(t.Context(), "nope", epoch); !errors.Is(err, objstore.ErrInvalidKey) {
				t.Fatalf("Remove with a bad sum: %v", err)
			}
		})
	}
	t.Run("stat fails", func(t *testing.T) {
		t.Parallel()
		cas := &objstore.CAS{Store: statFails{newLocal(t)}}
		if _, err := cas.Remove(t.Context(), sumOf([]byte("x")), epoch); !errors.Is(err, errBoom) {
			t.Fatalf("Remove = %v", err)
		}
	})
}

func TestCASGC(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			store, age := b.new(t)
			cas := &objstore.CAS{Store: store}
			write := func(s string, old bool) string {
				t.Helper()
				sum, _, err := cas.Write(t.Context(), strings.NewReader(s), 0)
				if err != nil {
					t.Fatal(err)
				}
				key, _ := cas.Key(sum)
				if old {
					age(key, epoch)
				} else {
					age(key, time.Now())
				}
				return sum
			}
			oldUnref := write("old unreferenced", true)
			oldRef := write("old referenced", true)
			newUnref := write("new unreferenced", false)
			// An object under the prefix that is not a blob is left alone.
			mustPut(t, store, "sha256/zz/not-a-blob", []byte("foreign"))
			age("sha256/zz/not-a-blob", epoch)

			removed, err := cas.GC(t.Context(), epoch.Add(24*time.Hour), func(sum string) bool { return sum == oldRef })
			if err != nil || removed != 1 {
				t.Fatalf("GC = %d, %v, want 1", removed, err)
			}
			for sum, want := range map[string]bool{oldUnref: false, oldRef: true, newUnref: true} {
				_, err := cas.Open(t.Context(), sum)
				if (err == nil) != want {
					t.Errorf("blob %.8s present = %v, want %v", sum, err == nil, want)
				}
			}
			if _, err := store.Stat(t.Context(), "sha256/zz/not-a-blob"); err != nil {
				t.Fatalf("GC removed a foreign object: %v", err)
			}
			// Once the cutoff passes the new blob, an unreferenced one goes too.
			removed, err = cas.GC(t.Context(), time.Now().Add(time.Hour), func(string) bool { return false })
			if err != nil || removed != 2 {
				t.Fatalf("second GC = %d, %v, want 2", removed, err)
			}
		})
	}
}

func TestCASGCErrors(t *testing.T) {
	t.Parallel()
	if _, err := (&objstore.CAS{Store: newLocal(t)}).GC(t.Context(), epoch, nil); !errors.Is(err, objstore.ErrInvalidOption) {
		t.Fatalf("GC with a nil callback = %v", err)
	}
	notLister := &objstore.CAS{Store: bare{newLocal(t)}}
	if _, err := notLister.GC(t.Context(), epoch, func(string) bool { return false }); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("GC on a store that cannot list = %v", err)
	}
	for _, err := range notLister.Sums(t.Context()) {
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("Sums = %v", err)
		}
	}
	// A failing delete stops the collection.
	inner := deleteFails{newLocal(t)}
	cas := &objstore.CAS{Store: inner}
	sum, _, err := cas.Write(t.Context(), strings.NewReader("x"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cas.GC(t.Context(), time.Now().Add(time.Hour), func(string) bool { return false }); !errors.Is(err, errBoom) {
		t.Fatalf("GC = %v, want errBoom (blob %.8s)", err, sum)
	}
}

func TestCASSums(t *testing.T) {
	t.Parallel()
	cas := &objstore.CAS{Store: newLocal(t)}
	var want []string
	for _, s := range []string{"a", "b", "c"} {
		sum, _, err := cas.Write(t.Context(), strings.NewReader(s), 0)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, sum)
	}
	n := 0
	for info, err := range cas.Sums(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		if info.Size != 1 || !strings.HasSuffix(info.Key, "/"+want[0]) && !strings.HasSuffix(info.Key, "/"+want[1]) && !strings.HasSuffix(info.Key, "/"+want[2]) {
			t.Fatalf("Sums yielded %+v", info)
		}
		if n++; n == 2 {
			break
		}
	}
	if n != 2 {
		t.Fatalf("yielded %d", n)
	}
}

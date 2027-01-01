package isolation_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

type closer struct {
	io.Reader
	err    error
	closed *bool
}

func (c closer) Close() error {
	*c.closed = true
	return c.err
}

func TestBlobTransfer(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	sum := sha256.Sum256([]byte("content"))
	tests := []struct {
		name     string
		body     io.Reader
		closeErr error
		size     int64
		want     error
	}{
		{name: "right", body: strings.NewReader("content"), size: 7},
		{name: "one byte at a time", body: iotest.OneByteReader(strings.NewReader("content")), size: 7},
		{name: "short", body: strings.NewReader("conten"), size: 7, want: isolation.ErrBlobMismatch},
		{name: "long", body: strings.NewReader("content!"), size: 7, want: isolation.ErrBlobMismatch},
		{name: "other content", body: strings.NewReader("CONTENT"), size: 7, want: isolation.ErrBlobMismatch},
		{name: "negative size", body: strings.NewReader("content"), size: -1, want: isolation.ErrBlobMismatch},
		{name: "read fails", body: iotest.ErrReader(boom), size: 7, want: boom},
		{name: "read fails after the content", body: io.MultiReader(strings.NewReader("content"), iotest.ErrReader(boom)), size: 7, want: boom},
		{name: "close fails", body: strings.NewReader("content"), size: 7, closeErr: boom, want: boom},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			closed := false
			blob := isolation.Blob{Body: closer{tc.body, tc.closeErr, &closed}, Size: tc.size, SHA256: sum}
			err := blob.Transfer(&out)
			if !errors.Is(err, tc.want) || (tc.want == nil && out.String() != "content") {
				t.Errorf("Transfer = %v, %q; want %v", err, out.String(), tc.want)
			}
			if !closed {
				t.Error("Body was not closed")
			}
		})
	}

	t.Run("no body", func(t *testing.T) {
		t.Parallel()
		if err := (isolation.Blob{}).Transfer(io.Discard); !errors.Is(err, isolation.ErrBlobMismatch) {
			t.Errorf("Transfer = %v", err)
		}
	})
}

func TestTargetString(t *testing.T) {
	t.Parallel()

	for want, target := range map[string]isolation.Target{
		"linux/amd64":  {OS: "linux", Arch: "amd64"},
		"linux/arm/v7": {OS: "linux", Arch: "arm", Variant: "v7"},
	} {
		if got := target.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}

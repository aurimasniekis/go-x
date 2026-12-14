package fsguard

import (
	"errors"
	"testing"
)

func TestCheckLocalInjected(t *testing.T) {
	t.Parallel()
	statErr := errors.New("boom")
	tests := []struct {
		name    string
		fs      string
		err     error
		want    error // errors.Is target
		wantAny bool
	}{
		{name: "ext4", fs: ""},
		{name: "local name", fs: "apfs"},
		{name: "nfs", fs: "nfs", want: ErrNetworkFS},
		{name: "cifs", fs: "cifs", want: ErrNetworkFS},
		{name: "fuse", fs: "fuse", want: ErrNetworkFS},
		{name: "macfuse", fs: "macfuse", want: ErrNetworkFS},
		{name: "9p", fs: "9p", want: ErrNetworkFS},
		{name: "statfs fails", err: statErr, want: statErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := checkLocal("/data", func(string) (string, error) { return tt.fs, tt.err })
			if tt.want == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestCheckLocalTempDir(t *testing.T) {
	t.Parallel()
	if err := CheckLocal(t.TempDir()); err != nil && !errors.Is(err, ErrNetworkFS) {
		t.Fatal(err)
	}
	if err := CheckLocal("/nonexistent/fsguard-test"); err == nil && fsTypeDetects {
		t.Fatal("want error for a missing directory")
	}
}

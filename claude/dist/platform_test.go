package dist_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dist"
)

// elfWithInterp is a minimal 64-bit little-endian ELF executable whose only program header is PT_INTERP.
func elfWithInterp(t *testing.T, interp string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := func(v any) {
		if err := binary.Write(&b, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	b.Write([]byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	w(uint16(2))  // ET_EXEC
	w(uint16(62)) // EM_X86_64
	w(uint32(1))  // version
	w(uint64(0))  // entry
	w(uint64(64)) // phoff
	w(uint64(0))  // shoff
	w(uint32(0))  // flags
	w(uint16(64)) // ehsize
	w(uint16(56)) // phentsize
	w(uint16(1))  // phnum
	w(uint16(64)) // shentsize
	w(uint16(0))  // shnum
	w(uint16(0))  // shstrndx
	data := append([]byte(interp), 0)
	w(uint32(3)) // PT_INTERP
	w(uint32(4)) // flags
	w(uint64(120))
	w(uint64(0))
	w(uint64(0))
	w(uint64(len(data)))
	w(uint64(len(data)))
	w(uint64(1))
	b.Write(data)
	return b.Bytes()
}

func TestPlatformFor(t *testing.T) {
	t.Parallel()
	root := func(t *testing.T, sh []byte) string {
		t.Helper()
		r := t.TempDir()
		if sh != nil {
			if err := os.MkdirAll(filepath.Join(r, "bin"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r, "bin", "sh"), sh, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return r
	}
	tests := []struct {
		name         string
		goos, goarch string
		sh           []byte
		want         string
		wantErr      error
	}{
		{"darwin arm64", "darwin", "arm64", nil, "darwin-arm64", nil},
		{"darwin x64", "darwin", "amd64", nil, "darwin-x64", nil},
		{"linux without a shell counts as glibc", "linux", "amd64", nil, "linux-x64", nil},
		{"linux script shell counts as glibc", "linux", "arm64", []byte("#!/bin/true\n"), "linux-arm64", nil},
		{"linux glibc loader", "linux", "amd64", elfWithInterp(t, "/lib64/ld-linux-x86-64.so.2"), "linux-x64", nil},
		{"linux musl loader", "linux", "amd64", elfWithInterp(t, "/lib/ld-musl-x86_64.so.1"), "linux-x64-musl", nil},
		{"linux musl arm64", "linux", "arm64", elfWithInterp(t, "/lib/ld-musl-aarch64.so.1"), "linux-arm64-musl", nil},
		{"unsupported architecture", "linux", "riscv64", nil, "", dist.ErrUnsupportedPlatform},
		{"unsupported system", "plan9", "amd64", nil, "", dist.ErrUnsupportedPlatform},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := dist.PlatformFor(tc.goos, tc.goarch, root(t, tc.sh))
			if got != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("PlatformFor = %q, %v; want %q, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

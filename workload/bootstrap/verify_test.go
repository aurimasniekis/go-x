package bootstrap_test

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

// patch returns a copy of the amd64 binary with its ELF header changed.
func patch(t *testing.T, change func([]byte)) []byte {
	t.Helper()
	content := bytes.Clone(contentOf(t, "amd64"))
	change(content)
	return content
}

func TestVerifyRefuses(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	other, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	// The offsets of e_type and e_machine, and of the first program header of
	// a 64-bit ELF file.
	const typeAt, machineAt, headersAt = 16, 18, 32
	tests := map[string]struct {
		content []byte
		want    error
	}{
		"empty":                  {nil, bootstrap.ErrInvalidBinary},
		"text":                   {[]byte("#!/bin/sh\n"), bootstrap.ErrInvalidBinary},
		"another Go program":     {other, bootstrap.ErrInvalidBinary},
		"header of another arch": {patch(t, func(b []byte) { binary.LittleEndian.PutUint16(b[machineAt:], uint16(elf.EM_AARCH64)) }), bootstrap.ErrTargetMismatch},
		"unsupported machine":    {patch(t, func(b []byte) { binary.LittleEndian.PutUint16(b[machineAt:], uint16(elf.EM_RISCV)) }), bootstrap.ErrInvalidBinary},
		"position independent":   {patch(t, func(b []byte) { binary.LittleEndian.PutUint16(b[typeAt:], uint16(elf.ET_DYN)) }), bootstrap.ErrInvalidBinary},
		"with an interpreter": {patch(t, func(b []byte) {
			first := binary.LittleEndian.Uint64(b[headersAt:])
			binary.LittleEndian.PutUint32(b[first:], uint32(elf.PT_INTERP))
		}), bootstrap.ErrInvalidBinary},
		"without marker": {bytes.ReplaceAll(contentOf(t, "amd64"), []byte("<go-x-bootstrap-protocol="), []byte("<go-x-bootstrap-nothing==")), bootstrap.ErrInvalidBinary},
		"two protocols":  {append(bytes.Clone(contentOf(t, "amd64")), "<go-x-bootstrap-protocol=7>"...), bootstrap.ErrInvalidBinary},
		"truncated":      {contentOf(t, "amd64")[:4096], bootstrap.ErrInvalidBinary},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := bootstrap.Verify(bytes.NewReader(tt.content), int64(len(tt.content)))
			if !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}

	// One file per rule, each with the reason, so that no other rule can stand
	// in for it.
	replaced := func(arch, old, replacement string) []byte {
		content := contentOf(t, arch)
		if !bytes.Contains(content, []byte(old)) || len(old) != len(replacement) {
			t.Fatalf("cannot replace %q with %q", old, replacement)
		}
		return bytes.ReplaceAll(content, []byte(old), []byte(replacement))
	}
	const command = "path\tgithub.com/aurimasniekis/go-x/workload/bootstrap/cmd/bootstra"
	rules := map[string]struct {
		content []byte
		reason  string
	}{
		"another command": {replaced("amd64", command+"p\n", command+"q\n"), "not the bootstrap command"},
		"with cgo":        {replaced("amd64", "CGO_ENABLED=0", "CGO_ENABLED=1"), "without cgo"},
		"another system":  {replaced("amd64", "GOOS=linux", "GOOS=plan9"), "not built for linux"},
		"amd64 baseline":  {replaced("amd64", "GOAMD64=v1", "GOAMD64=v3"), "baseline of amd64"},
		"arm64 baseline":  {replaced("arm64", "GOARM64=v8.0", "GOARM64=v9.0"), "baseline of arm64"},
		"dynamic": {patch(t, func(b []byte) {
			first := binary.LittleEndian.Uint64(b[headersAt:])
			binary.LittleEndian.PutUint32(b[first:], uint32(elf.PT_DYNAMIC))
		}), "not static"},
	}
	for name, tt := range rules {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := bootstrap.Verify(bytes.NewReader(tt.content), int64(len(tt.content)))
			if !errors.Is(err, bootstrap.ErrInvalidBinary) || !strings.Contains(err.Error(), tt.reason) {
				t.Errorf("error = %v, want ErrInvalidBinary: %s", err, tt.reason)
			}
		})
	}

	content := []byte("short")
	for name, size := range map[string]int64{"longer than the content": 100, "negative": -1, "too large": 1 << 40} {
		if _, err := bootstrap.Verify(bytes.NewReader(content), size); !errors.Is(err, bootstrap.ErrInvalidBinary) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := bootstrap.Verify(nil, 1); !errors.Is(err, bootstrap.ErrInvalidBinary) {
		t.Errorf("nil reader: %v", err)
	}
}

func TestArtifactBlob(t *testing.T) {
	t.Parallel()
	content := contentOf(t, "arm64")
	a, err := bootstrap.Verify(bytes.NewReader(content), int64(len(content)))
	if err != nil {
		t.Fatal(err)
	}
	blob, err := a.Blob()
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := blob.Transfer(&got); err != nil || !bytes.Equal(got.Bytes(), content) {
		t.Fatalf("Transfer: %v", err)
	}
	if _, err := (bootstrap.Artifact{}).Blob(); !errors.Is(err, bootstrap.ErrInvalidBinary) {
		t.Errorf("Blob of the zero Artifact: %v", err)
	}
}

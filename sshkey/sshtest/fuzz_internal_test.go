package sshtest

import (
	"encoding/binary"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzExecCommand(f *testing.F) {
	frame := func(s string) []byte { return append(binary.BigEndian.AppendUint32(nil, uint32(len(s))), s...) }
	f.Add(frame("git-upload-pack '/repo.git'"))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 'x'})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, payload []byte) {
		line, ok := execCommand(payload)
		if ok && len(line) > len(payload) {
			t.Fatalf("decoded %d bytes from %d", len(line), len(payload))
		}
		_ = unquote(line)
	})
}

// FuzzResolve checks that no client path resolves outside the root.
func FuzzResolve(f *testing.F) {
	for _, s := range []string{"/repo.git", "../x", "/etc/passwd", "a/../../b", "-x", "", "'\\''"} {
		f.Add(s)
	}
	root, err := filepath.EvalSymlinks(f.TempDir())
	if err != nil {
		f.Fatal(err)
	}
	s := &server{cfg: config{root: root}}
	f.Fuzz(func(t *testing.T, p string) {
		got, err := s.resolve(p)
		if err == nil && !within(root, got) {
			t.Fatalf("resolve(%q) = %q, outside %q", p, got, root)
		}
		if _, err := (&server{}).resolve(p); err == nil && strings.HasPrefix(p, "-") {
			t.Fatalf("option-like path %q accepted without root", p)
		}
	})
}

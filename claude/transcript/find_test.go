package transcript_test

import (
	"errors"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

func TestFind(t *testing.T) {
	t.Parallel()
	old := time.Unix(1000, 0)
	fsys := fstest.MapFS{
		"projects/-srv-a/s1.jsonl":  {Data: []byte("{}\n"), ModTime: old},
		"projects/-srv-b/s1.jsonl":  {Data: []byte("{}\n"), ModTime: old.Add(time.Hour)},
		"projects/-srv-a/s2.jsonl":  {Data: []byte("{}\n")},
		"projects/stray-file.jsonl": {Data: []byte("x")},
	}
	tests := []struct {
		name, key, id, want string
		wantErr, notFound   bool
		invalid             bool
	}{
		{name: "with key", key: "-srv-a", id: "s1", want: "projects/-srv-a/s1.jsonl"},
		{name: "newest across projects", id: "s1", want: "projects/-srv-b/s1.jsonl"},
		{name: "unique across projects", id: "s2", want: "projects/-srv-a/s2.jsonl"},
		{name: "wrong key", key: "-srv-b", id: "s2", wantErr: true, notFound: true},
		{name: "missing", id: "nope", wantErr: true, notFound: true},
		{name: "empty id", id: "", wantErr: true, invalid: true},
		{name: "id with separator", id: "../s1", wantErr: true, invalid: true},
		{name: "key with separator", key: "a/b", id: "s1", wantErr: true, invalid: true},
		{name: "dot id", id: "..", wantErr: true, invalid: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := transcript.Find(fsys, tc.key, tc.id)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.notFound != errors.Is(err, transcript.ErrNotFound) {
				t.Fatalf("ErrNotFound = %v, want %v (err %v)", !tc.notFound, tc.notFound, err)
			}
			if tc.invalid != errors.Is(err, transcript.ErrInvalidName) {
				t.Fatalf("ErrInvalidName = %v, want %v (err %v)", !tc.invalid, tc.invalid, err)
			}
			if got != tc.want {
				t.Fatalf("path = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFindNoProjectsDir(t *testing.T) {
	t.Parallel()
	_, err := transcript.Find(fstest.MapFS{}, "", "s1")
	if !errors.Is(err, transcript.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

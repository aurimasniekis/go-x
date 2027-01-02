package main

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1" //nolint:gosec // git names its objects by SHA-1; nothing here relies on it for security
	"encoding/hex"
	"net/http"
	"strconv"
)

// The fake git service: one repository with one commit, served as plain files
// (git's "dumb" HTTP protocol), so that neither end needs a git server.
const (
	repositoryPath = "/demo.git/"
	repositoryFile = "a file from the fake repository\n"
)

// repository returns the files of the repository, by their path in it.
func repository() map[string][]byte {
	files := map[string][]byte{"HEAD": []byte("ref: refs/heads/main\n")}
	object := func(kind string, content []byte) []byte {
		raw := append([]byte(kind+" "+strconv.Itoa(len(content))+"\x00"), content...)
		sum := sha1.Sum(raw) //nolint:gosec // see the import
		var packed bytes.Buffer
		w := zlib.NewWriter(&packed)
		_, _ = w.Write(raw) // to memory: does not fail
		_ = w.Close()
		name := hex.EncodeToString(sum[:])
		files["objects/"+name[:2]+"/"+name[2:]] = packed.Bytes()
		return sum[:]
	}
	blob := object("blob", []byte(repositoryFile))
	tree := object("tree", append([]byte("100644 README\x00"), blob...))
	who := " fake <fake@example.com> 0 +0000\n"
	commit := object("commit", []byte("tree "+hex.EncodeToString(tree)+"\nauthor"+who+"committer"+who+"\nfirst\n"))
	files["info/refs"] = []byte(hex.EncodeToString(commit) + "\trefs/heads/main\n")
	return files
}

func serveRepository(files map[string][]byte, w http.ResponseWriter, path string) bool {
	content, ok := files[path]
	if !ok {
		return false
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(content)
	return true
}

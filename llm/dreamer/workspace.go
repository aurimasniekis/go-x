package dreamer

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing/fstest"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// writeWorkspace writes base into dir/memory, with the generated index.
func writeWorkspace(dir string, base tree) error {
	root := filepath.Join(dir, MemoryDir)
	fsys := fstest.MapFS{}
	files := base.clone()
	for p, s := range base {
		if strings.EqualFold(path.Ext(p), ".md") {
			fsys[p] = &fstest.MapFile{Data: []byte(s)}
		}
	}
	if _, ok := files[memory.IndexFile]; !ok {
		if ix, err := memory.BuildIndex(fsys); err == nil {
			files[memory.IndexFile] = memory.Render(ix, memory.RenderOptions{})
		}
	}
	for p, s := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return fmt.Errorf("dreamer: workspace: %w", err)
		}
		if err := os.WriteFile(full, []byte(s), 0o600); err != nil {
			return fmt.Errorf("dreamer: workspace: %w", err)
		}
	}
	return nil
}

// unscanned reports whether p is a path scanWorkspace does not return:
// hidden paths (such as [PolicyFile]) and the root index.
func unscanned(p string) bool {
	if p == memory.IndexFile {
		return true
	}
	for s := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(s, ".") {
			return true
		}
	}
	return false
}

// scanWorkspace reads dir/memory back. Files that cannot be memory (links,
// special files, oversized or binary files, and hidden files the agent
// created, changed or removed) are listed as rejections; hidden files left
// as they were in base, and the root index, are skipped.
func scanWorkspace(dir string, base tree, maxBytes int64) (tree, []Rejection, error) {
	root, err := os.OpenRoot(filepath.Join(dir, MemoryDir))
	if err != nil {
		return nil, nil, fmt.Errorf("dreamer: workspace: %w", err)
	}
	defer func() { _ = root.Close() }()
	out := tree{}
	var bad []Rejection
	reject := func(p, why string) {
		bad = append(bad, Rejection{Op: Op{Kind: OpCreate, Path: p}, Reason: "workspace: " + why})
	}
	seen := map[string]bool{}
	inBase := func(dir string) bool {
		for p := range base {
			if strings.HasPrefix(p, dir+"/") {
				return true
			}
		}
		return false
	}
	err = fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		hidden := strings.HasPrefix(e.Name(), ".")
		switch {
		case e.IsDir() && hidden && !inBase(p):
			reject(p, "hidden directory is not memory; ignored")
			return fs.SkipDir
		case e.IsDir():
			return nil
		case e.Type()&fs.ModeSymlink != 0:
			reject(p, "symbolic link is not memory; ignored")
			return nil
		case !e.Type().IsRegular():
			reject(p, "special file is not memory; ignored")
			return nil
		case p == memory.IndexFile:
			return nil
		}
		f, err := root.Open(p)
		if err != nil {
			return fmt.Errorf("open %s: %w", p, err)
		}
		data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		switch {
		case unscanned(p):
			seen[p] = true
			if b, ok := base[p]; !ok || b != string(data) {
				reject(p, "hidden file is not memory; ignored")
			}
		case maxBytes >= 0 && int64(len(data)) > maxBytes:
			reject(p, "file is too large; ignored")
		case !utf8.Valid(data) || strings.ContainsRune(string(data), 0):
			reject(p, "file is not UTF-8 text; ignored")
		default:
			out[p] = string(data)
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipDir) {
		return nil, nil, fmt.Errorf("dreamer: workspace: %w", err)
	}
	for _, p := range base.paths() {
		if unscanned(p) && p != memory.IndexFile && !seen[p] {
			bad = append(bad, Rejection{Op: Op{Kind: OpDelete, Path: p}, Reason: "workspace: hidden file is not memory; its removal is ignored"})
		}
	}
	return out, bad, nil
}

// changedAny reports whether any of paths differs between before and t.
func changedAny(before map[string]string, t tree, paths []string) bool {
	for _, p := range paths {
		b, bok := before[p]
		a, aok := t[p]
		if bok != aok || a != b {
			return true
		}
	}
	return false
}

// reconcile turns a workspace backend's report into checkable ops: the
// content of each op comes from the workspace, ops whose effect does not
// match the workspace are rejected, and changes no op reported are rejected
// (so they are never proposed).
func reconcile(dir string, base tree, ops []Op, maxBytes int64) ([]Op, []Rejection, error) {
	ws, rejected, err := scanWorkspace(dir, base, maxBytes)
	if err != nil {
		return nil, nil, err
	}
	filled := make([]Op, 0, len(ops))
	for i := range ops {
		op := ops[i]
		switch op.Kind {
		case OpCreate, OpUpdate, OpMerge:
			if c, ok := ws[op.Path]; ok {
				op.Content = c
			}
		case OpMove:
			op.Content = ""
			if c, ok := ws[op.Path]; ok && len(op.From) == 1 && c != base[op.From[0]] {
				op.Content = c
			}
		case OpDelete, OpFlag:
		}
		filled = append(filled, op)
	}
	exp := base.clone()
	var applied []Op
	for i := range filled {
		op := filled[i]
		before := map[string]string{}
		for _, p := range touched(&op) {
			if c, ok := exp[p]; ok {
				before[p] = c
			}
		}
		if r := exp.apply(&op); r != "" {
			rejected = append(rejected, Rejection{Op: op, Reason: "does not apply: " + r})
			continue
		}
		if op.Kind != OpFlag && !changedAny(before, exp, touched(&op)) {
			rejected = append(rejected, Rejection{Op: op, Reason: "the workspace does not match the reported op: no change"})
			continue
		}
		applied = append(applied, op)
	}
	mismatch := map[string]bool{}
	for _, t := range []tree{exp, ws, base} {
		for p := range t {
			if unscanned(p) {
				continue // scanWorkspace reported real changes
			}
			e, eok := exp[p]
			w, wok := ws[p]
			if eok != wok || e != w {
				mismatch[p] = true
			}
		}
	}
	reported := map[string]bool{}
	var kept []Op
	for i := range applied {
		op := applied[i]
		bad := false
		for _, p := range touched(&op) {
			reported[p] = true
			if mismatch[p] {
				bad = true
			}
		}
		if bad {
			rejected = append(rejected, Rejection{Op: op, Reason: "the workspace does not match the reported op"})
			continue
		}
		kept = append(kept, op)
	}
	for _, p := range sortedKeys(mismatch) {
		if reported[p] {
			continue
		}
		b, bok := base[p]
		w, wok := ws[p]
		var op Op
		switch {
		case !bok && wok:
			op = Op{Kind: OpCreate, Path: p}
		case bok && !wok:
			op = Op{Kind: OpDelete, Path: p}
		case b != w:
			op = Op{Kind: OpUpdate, Path: p}
		default:
			continue
		}
		rejected = append(rejected, Rejection{Op: op, Reason: "unreported workspace change; not proposed"})
	}
	return kept, rejected, nil
}

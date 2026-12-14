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

// scanWorkspace reads dir/memory back. Files that cannot be memory (links,
// special or hidden files, oversized or binary files) are listed as
// rejections; the generated index is skipped.
func scanWorkspace(dir string, maxBytes int64) (tree, []Rejection, error) {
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
	err = fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		hidden := strings.HasPrefix(e.Name(), ".")
		switch {
		case e.IsDir() && hidden:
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
		case hidden:
			reject(p, "hidden file is not memory; ignored")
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
	ws, rejected, err := scanWorkspace(dir, maxBytes)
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

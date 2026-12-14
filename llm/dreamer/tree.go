package dreamer

import (
	"maps"
	"slices"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// tree is a collection's files by path.
type tree map[string]string

func (t tree) clone() tree { return maps.Clone(t) }

func (t tree) paths() []string { return slices.Sorted(maps.Keys(t)) }

func (t tree) size() int64 {
	var n int64
	for _, v := range t {
		n += int64(len(v))
	}
	return n
}

// apply applies op to t without any guardrail, returning a reason when the
// op does not apply.
func (t tree) apply(op *Op) string {
	switch op.Kind {
	case OpCreate:
		if _, ok := t[op.Path]; ok {
			return "create of a file that exists"
		}
		if op.Content == "" {
			return "create without content"
		}
		t[op.Path] = op.Content
	case OpUpdate:
		if _, ok := t[op.Path]; !ok {
			return "update of a missing file"
		}
		if op.Content == "" {
			return "update without content"
		}
		t[op.Path] = op.Content
	case OpDelete:
		if _, ok := t[op.Path]; !ok {
			return "delete of a missing file"
		}
		delete(t, op.Path)
	case OpMove:
		if len(op.From) != 1 {
			return "move needs exactly one source in from"
		}
		old, ok := t[op.From[0]]
		if !ok {
			return "move of a missing file"
		}
		if _, ok := t[op.Path]; ok {
			return "move onto a file that exists"
		}
		if op.Content != "" {
			old = op.Content
		}
		delete(t, op.From[0])
		t[op.Path] = old
	case OpMerge:
		if len(op.From) == 0 {
			return "merge without sources"
		}
		if op.Content == "" {
			return "merge without content"
		}
		seen := map[string]bool{}
		for _, f := range op.From {
			if _, ok := t[f]; !ok {
				return "merge of a missing file"
			}
			if seen[f] {
				return "merge names a source twice"
			}
			seen[f] = true
		}
		for _, f := range op.From {
			delete(t, f)
		}
		t[op.Path] = op.Content
	case OpFlag:
		if _, ok := t[op.Path]; !ok {
			return "flag of a missing file"
		}
	default:
		return "unknown op kind"
	}
	return ""
}

// changes returns the changeset that turns base into t, sorted by path.
func changes(base, t tree) []memory.Change {
	var out []memory.Change
	for _, p := range t.paths() {
		if old, ok := base[p]; ok && old == t[p] {
			continue
		}
		out = append(out, memory.Change{Op: memory.OpPut, Path: p, Data: []byte(t[p])})
	}
	for _, p := range base.paths() {
		if _, ok := t[p]; !ok {
			out = append(out, memory.Change{Op: memory.OpDelete, Path: p})
		}
	}
	slices.SortFunc(out, func(a, b memory.Change) int {
		switch {
		case a.Path < b.Path:
			return -1
		case a.Path > b.Path:
			return 1
		}
		return 0
	})
	return out
}

// touched lists the paths op writes or removes.
func touched(op *Op) []string {
	switch op.Kind {
	case OpMove, OpMerge:
		return append([]string{op.Path}, op.From...)
	case OpFlag:
		return nil
	default:
		return []string{op.Path}
	}
}

package memory

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/llm/memory/internal/diff3"
)

type mergeResult struct {
	files    map[string]File
	blobs    map[sum][]byte   // new content made by the merge
	used     map[sum]struct{} // commit content that ended up in files
	events   []MergeEvent
	siblings []string
	notes    []string
}

// commitRun is the state one [Store.Commit] call keeps across its
// attempts: content merges already done, the diff work budget all of its
// merges share, and whether its base revision is gone.
type commitRun struct {
	memo     map[string]memoEntry
	budget   *diff3.Budget
	baseGone bool
}

// memoEntry is the outcome of one content merge, kept across the retries of
// a commit: the base and commit content do not change between attempts, so
// the result only depends on the path and the head's content.
type memoEntry struct {
	merged string
	clean  bool
	events []MergeEvent
}

// merge applies prep (made from base) onto head, file by file. run carries
// content merges from earlier attempts of the same commit and its budget.
func (s *Store) merge(ctx context.Context, scope Scope, base, head map[string]File, prep []prepared, m Meta, run *commitRun) (*mergeResult, error) {
	mr := &mergeResult{files: maps.Clone(head), blobs: map[sum][]byte{}, used: map[sum]struct{}{}}
	for i := range prep {
		c := &prep[i]
		bf, bok := base[c.path]
		switch {
		case c.base == Absent:
			bf, bok = File{}, false
		case c.base != "":
			bf, bok = File{Path: c.path, Blob: c.base}, true
		}
		mf, mok := head[c.path]
		sok := c.op == OpPut
		sf := File{Path: c.path, Blob: hexOf(c.sum), Size: int64(len(c.data))}
		same := func(aok bool, a File, bok bool, b File) bool { return aok == bok && (!aok || a.Blob == b.Blob) }
		take := func() {
			if sok {
				mr.files[c.path] = sf
				mr.used[c.sum] = struct{}{}
			} else {
				delete(mr.files, c.path)
			}
		}
		if !bok && !mok && sok && siblingOf(c.path) != "" {
			return nil, pathErr(c.path, "names of the form stem~name are reserved for conflict siblings")
		}
		switch {
		case run.baseGone && c.base == "" && !sok && mok:
			// The base is gone, so there is no telling whether main edited
			// the file since: keep it rather than drop the delete silently.
			mr.events = append(mr.events, MergeEvent{Path: c.path, Kind: MergeKeptEdit})
			mr.notes = append(mr.notes, c.path+": deleted here, but the base revision was removed by maintenance; the file was kept")
		case same(sok, sf, bok, bf):
			// The commit did not change this file relative to its base.
		case same(mok, mf, bok, bf), same(sok, sf, mok, mf):
			take()
		case !mok && bok:
			take()
			mr.events = append(mr.events, MergeEvent{Path: c.path, Kind: MergeEditBeatsDelete})
			mr.notes = append(mr.notes, c.path+": edited here but deleted on main; the edit was kept")
		case !sok && bok:
			mr.events = append(mr.events, MergeEvent{Path: c.path, Kind: MergeKeptEdit})
			mr.notes = append(mr.notes, c.path+": deleted here but edited on main; the edit was kept")
		default:
			if err := s.mergeFile(ctx, scope, mr, c, bok, bf, mf, m, run); err != nil {
				return nil, err
			}
		}
	}
	return mr, nil
}

// mergeFile merges a file both sides changed (or both created).
func (s *Store) mergeFile(ctx context.Context, scope Scope, mr *mergeResult, c *prepared, bok bool, bf, mf File, m Meta, run *commitRun) error {
	key := c.path + "\x00" + bf.Blob + "\x00" + mf.Blob
	e, ok := run.memo[key]
	if !ok {
		var bdata []byte
		if bok {
			d, err := s.content(ctx, scope, bf.Blob)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
			bdata = d
		}
		mdata, err := s.content(ctx, scope, mf.Blob)
		if err != nil {
			return err
		}
		e.merged, e.clean, e.events, err = mergeContent(ctx, run.budget, c.path, string(bdata), string(mdata), string(c.data))
		if err != nil {
			return fmt.Errorf("memory: merge %q: %w", c.path, err)
		}
		run.memo[key] = e
	}
	merged, clean, events := e.merged, e.clean, slices.Clone(e.events)
	if clean {
		data := []byte(merged)
		sm := hashOf(data)
		mr.files[c.path] = File{Path: c.path, Blob: hexOf(sm), Size: int64(len(data))}
		if sm == c.sum {
			mr.used[sm] = struct{}{}
		} else if hexOf(sm) != mf.Blob {
			mr.blobs[sm] = data
		}
		mr.events = append(mr.events, MergeEvent{Path: c.path, Kind: MergeClean})
		mr.events = append(mr.events, events...)
		return nil
	}
	sib := siblingPath(c.path, sessionTag(m, c.sum), mr.files)
	data := c.data
	if isMarkdown(c.path) {
		if n, err := ParseNote(c.path, c.data); err == nil {
			n.Path = sib
			n.Conflict = c.path
			data = n.Marshal()
		}
	}
	sm := hashOf(data)
	mr.files[sib] = File{Path: sib, Blob: hexOf(sm), Size: int64(len(data))}
	if sm == c.sum {
		mr.used[sm] = struct{}{}
	} else {
		mr.blobs[sm] = data
	}
	mr.siblings = append(mr.siblings, sib)
	mr.events = append(mr.events, MergeEvent{Path: c.path, Kind: MergeSibling, Sibling: sib})
	mr.notes = append(mr.notes, c.path+": overlapping edits; this version was kept as "+sib)
	return nil
}

// sessionTag is the name part of a conflict sibling: the session name made
// path-safe, or a short hash.
func sessionTag(m Meta, s sum) string {
	var b strings.Builder
	for _, r := range strings.ToLower(m.Session) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		}
		if b.Len() >= 40 {
			break
		}
	}
	t := strings.Trim(b.String(), ".")
	if t == "" {
		key := m.Key
		if key == "" {
			key = hexOf(s)
		}
		t = "c" + hexOf(hashOf([]byte(key)))[:8]
	}
	return t
}

func siblingPath(p, tag string, taken map[string]File) string {
	dir, file := path.Split(p)
	ext := path.Ext(file)
	st := strings.TrimSuffix(file, ext)
	for i := 1; ; i++ {
		name := st + "~" + tag
		if i > 1 {
			name += "-" + strconv.Itoa(i)
		}
		cand := dir + name + ext
		if _, ok := taken[cand]; !ok {
			return cand
		}
	}
}

// mergeContent three-way merges file content: Markdown frontmatter key by
// key and the body line by line; other files line by line. A line merge
// that needs more diff steps than budget has left is not clean.
func mergeContent(ctx context.Context, budget *diff3.Budget, p, b, m, s string) (string, bool, []MergeEvent, error) {
	if isMarkdown(p) {
		bf, bb, e1 := splitFrontmatter(b)
		mf, mb, e2 := splitFrontmatter(m)
		sf, sb, e3 := splitFrontmatter(s)
		if e1 == nil && e2 == nil && e3 == nil && (bf != nil || mf != nil || sf != nil) {
			body, ok, err := diff3.Merge(ctx, bb, mb, sb, budget)
			if err != nil || !ok {
				return "", false, nil, err
			}
			fm, events := mergeFrontmatter(p, bf, mf, sf)
			return fm + body, true, events, nil
		}
	}
	out, ok, err := diff3.Merge(ctx, b, m, s, budget)
	return out, ok, nil, err
}

func entryMap(f *frontmatter) map[string]*fmEntry {
	out := map[string]*fmEntry{}
	if f != nil {
		for i := range f.entries {
			out[f.entries[i].key] = &f.entries[i]
		}
	}
	return out
}

// mergeFrontmatter merges frontmatter key by key: one-sided changes win,
// lists merge as sets, and when both sides set a scalar differently the
// commit's (s) value wins and the head's is recorded.
func mergeFrontmatter(p string, b, m, s *frontmatter) (string, []MergeEvent) {
	be, me, se := entryMap(b), entryMap(m), entryMap(s)
	var order []string
	if m != nil {
		for _, e := range m.entries {
			order = append(order, e.key)
		}
	}
	if s != nil {
		for _, e := range s.entries {
			if me[e.key] == nil {
				order = append(order, e.key)
			}
		}
	}
	eq := func(x, y *fmEntry) bool { return (x == nil) == (y == nil) && (x == nil || x.raw == y.raw) }
	var out strings.Builder
	var events []MergeEvent
	for _, k := range order {
		bv, mv, sv := be[k], me[k], se[k]
		var pick *fmEntry
		lead := ""
		if mv != nil {
			lead = mv.lead
		} else if sv != nil {
			lead = sv.lead
		}
		switch {
		case eq(sv, bv):
			pick = mv
		case eq(mv, bv), eq(mv, sv):
			pick = sv
		case mv == nil:
			pick = sv
		case sv == nil:
			pick = mv
		case mv.val.kind == fmList && sv.val.kind == fmList:
			var bl []string
			if bv != nil && bv.val.kind == fmList {
				bl = bv.val.list
			}
			out.WriteString(lead + renderEntry(k, fmValue{kind: fmList, list: mergeSet(bl, mv.val.list, sv.val.list)}))
			continue
		default:
			pick = sv
			events = append(events, MergeEvent{Path: p, Kind: MergeFrontmatter, Key: k, Old: valueText(mv.val)})
		}
		if pick != nil {
			out.WriteString(lead + pick.raw)
		}
	}
	trailer := ""
	switch {
	case m != nil:
		trailer = m.trailer
	case s != nil:
		trailer = s.trailer
	}
	if out.Len() == 0 && trailer == "" && (m == nil || s == nil) {
		return "", events
	}
	return "---\n" + out.String() + trailer + "---\n", events
}

// mergeSet three-way merges lists as sets, keeping m's order.
func mergeSet(b, m, s []string) []string {
	in := slices.Contains[[]string]
	out := []string{}
	for _, x := range m {
		if in(b, x) && !in(s, x) {
			continue // removed by s
		}
		if !in(out, x) {
			out = append(out, x)
		}
	}
	for _, x := range s {
		if !in(b, x) && !in(out, x) {
			out = append(out, x)
		}
	}
	return out
}

func valueText(v fmValue) string {
	switch v.kind {
	case fmScalar:
		return v.s
	case fmList:
		return renderList(v.list)
	case fmMap:
		return strings.TrimSuffix(strings.TrimPrefix(renderEntry("", v), ":\n"), "\n")
	case fmNull:
	}
	return ""
}

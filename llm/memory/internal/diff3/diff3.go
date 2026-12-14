// Package diff3 implements a line-based diff (Myers, linear space) and a
// three-way merge of texts that derive from a common original.
//
// Myers' algorithm takes O((N+M)·D) steps for N and M lines with D
// differences, which is quadratic for texts that share nothing. Every call
// therefore takes a work budget; a diff that would need more steps gives up
// with [ErrBudget], and a merge that gives up is reported as not clean.
package diff3

import (
	"context"
	"errors"
	"fmt"
)

// DefaultBudget is a work budget of about 4 million diff steps, a few
// milliseconds of CPU: enough for any pair of texts with a few thousand
// differing lines, however long they are.
const DefaultBudget = 1 << 22

// ErrBudget is returned by [Match] when the diff needs more steps than its
// budget.
var ErrBudget = errors.New("diff3: work budget exceeded")

// checkEvery is how many steps pass between context checks.
const checkEvery = 1 << 14

// Lines splits s into lines, each keeping its trailing newline; the last line
// may lack one. An empty string has no lines.
func Lines(s string) []string {
	var out []string
	start := 0
	for i := range len(s) {
		if s[i] == '\n' {
			out = append(out, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// Merge merges a and b, which both derive from o, line by line. Changes made on
// only one side are taken; identical changes on both sides are taken once. When
// both sides changed the same region differently, or when either diff needs
// more than budget steps (budget <= 0 means [DefaultBudget]), the merge is not
// clean: Merge returns ("", false, nil). It returns ctx's error when ctx ends
// first.
func Merge(ctx context.Context, o, a, b string, budget int) (string, bool, error) {
	if a == b {
		return a, true, nil
	}
	if a == o {
		return b, true, nil
	}
	if b == o {
		return a, true, nil
	}
	if budget <= 0 {
		budget = DefaultBudget
	}
	ol, al, bl := Lines(o), Lines(a), Lines(b)
	ids := map[string]int{}
	intern := func(ls []string) []int {
		out := make([]int, len(ls))
		for i, l := range ls {
			id, ok := ids[l]
			if !ok {
				id = len(ids)
				ids[l] = id
			}
			out[i] = id
		}
		return out
	}
	oi, ai, bi := intern(ol), intern(al), intern(bl)
	ma, err := Match(ctx, oi, ai, budget)
	if err == nil {
		var mb []int
		mb, err = Match(ctx, oi, bi, budget)
		if err == nil {
			out, ok := zip(ol, al, bl, ma, mb)
			return out, ok, nil
		}
	}
	if errors.Is(err, ErrBudget) {
		return "", false, nil
	}
	return "", false, err
}

// zip walks the original and both matchings, taking one-sided changes.
func zip(ol, al, bl []string, ma, mb []int) (string, bool) {
	var out []byte
	i, x, y := 0, 0, 0
	for {
		if i < len(ol) && ma[i] == x && mb[i] == y {
			out = append(out, ol[i]...)
			i++
			x++
			y++
			continue
		}
		o2 := i
		for o2 < len(ol) && (ma[o2] < 0 || mb[o2] < 0) {
			o2++
		}
		xe, ye := len(al), len(bl)
		if o2 < len(ol) {
			xe, ye = ma[o2], mb[o2]
		}
		if o2 == i && xe == x && ye == y {
			break
		}
		oc, ac, bc := ol[i:o2], al[x:xe], bl[y:ye]
		switch {
		case equal(ac, oc):
			out = appendLines(out, bc)
		case equal(bc, oc), equal(ac, bc):
			out = appendLines(out, ac)
		default:
			return "", false
		}
		i, x, y = o2, xe, ye
	}
	return string(out), true
}

func appendLines(out []byte, ls []string) []byte {
	for _, l := range ls {
		out = append(out, l...)
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Match returns, for every element of a, the index of the element of b it is
// paired with in a longest common subsequence, or -1. The pairs are strictly
// increasing in both sequences. It returns [ErrBudget] when the diff needs
// more than budget steps (budget <= 0 means [DefaultBudget]) and ctx's error
// when ctx ends first.
func Match(ctx context.Context, a, b []int, budget int) ([]int, error) {
	if budget <= 0 {
		budget = DefaultBudget
	}
	m := make([]int, len(a))
	for i := range m {
		m[i] = -1
	}
	d := differ{a: a, b: b, m: m, ctx: ctx, left: budget, next: checkEvery}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("diff3: %w", err)
	}
	d.compare(0, len(a), 0, len(b))
	if d.err != nil {
		return nil, d.err
	}
	return m, nil
}

type differ struct {
	a, b []int
	m    []int
	vf   []int
	vb   []int

	ctx  context.Context //nolint:containedctx // one call's state
	left int             // steps left in the budget
	next int             // steps until the next context check
	err  error
}

// spend charges n steps; it reports false once the budget is gone or the
// context has ended.
func (d *differ) spend(n int) bool {
	d.left -= n
	if d.left < 0 {
		d.err = ErrBudget
		return false
	}
	d.next -= n
	if d.next <= 0 {
		d.next = checkEvery
		if err := d.ctx.Err(); err != nil {
			d.err = fmt.Errorf("diff3: %w", err)
			return false
		}
	}
	return true
}

func (d *differ) compare(aLo, aHi, bLo, bHi int) {
	if d.err != nil {
		return
	}
	for aLo < aHi && bLo < bHi && d.a[aLo] == d.b[bLo] {
		d.m[aLo] = bLo
		aLo++
		bLo++
	}
	for aLo < aHi && bLo < bHi && d.a[aHi-1] == d.b[bHi-1] {
		aHi--
		bHi--
		d.m[aHi] = bHi
	}
	if aLo == aHi || bLo == bHi {
		return
	}
	x0, y0, x1, y1, ok := d.middle(aLo, aHi, bLo, bHi)
	if d.err != nil {
		return
	}
	if !ok || (x0 == aLo && y0 == bLo && x1 == aHi && y1 == bHi) {
		return // no progress possible: treat the region as different
	}
	d.compare(aLo, x0, bLo, y0)
	for k := 0; x0+k < x1; k++ {
		d.m[x0+k] = y0 + k
	}
	d.compare(x1, aHi, y1, bHi)
}

// middle finds the middle snake of the region: the snake from (x0, y0) to
// (x1, y1) in absolute coordinates.
func (d *differ) middle(aLo, aHi, bLo, bHi int) (x0, y0, x1, y1 int, ok bool) {
	n, m := aHi-aLo, bHi-bLo
	delta := n - m
	odd := delta&1 != 0
	maxD := (n + m + 1) / 2
	size := 2*maxD + 3
	if cap(d.vf) < size {
		d.vf = make([]int, size)
		d.vb = make([]int, size)
	}
	if !d.spend(size) {
		return 0, 0, 0, 0, false
	}
	vf, vb := d.vf[:size], d.vb[:size]
	off := maxD + 1
	for i := range vf {
		vf[i] = 0
		vb[i] = 0
	}
	for dd := 0; dd <= maxD; dd++ {
		for k := -dd; k <= dd; k += 2 {
			var x int
			if k == -dd || (k != dd && vf[off+k-1] < vf[off+k+1]) {
				x = vf[off+k+1]
			} else {
				x = vf[off+k-1] + 1
			}
			y := x - k
			sx, sy := x, y
			for x < n && y < m && d.a[aLo+x] == d.b[bLo+y] {
				x++
				y++
			}
			if !d.spend(1 + x - sx) {
				return 0, 0, 0, 0, false
			}
			vf[off+k] = x
			kb := delta - k
			if odd && kb >= -(dd-1) && kb <= dd-1 && vf[off+k]+vb[off+kb] >= n {
				return aLo + sx, bLo + sy, aLo + x, bLo + y, true
			}
		}
		for k := -dd; k <= dd; k += 2 {
			var x int
			if k == -dd || (k != dd && vb[off+k-1] < vb[off+k+1]) {
				x = vb[off+k+1]
			} else {
				x = vb[off+k-1] + 1
			}
			y := x - k
			sx, sy := x, y
			for x < n && y < m && d.a[aHi-1-x] == d.b[bHi-1-y] {
				x++
				y++
			}
			if !d.spend(1 + x - sx) {
				return 0, 0, 0, 0, false
			}
			vb[off+k] = x
			kf := delta - k
			if !odd && kf >= -dd && kf <= dd && vb[off+k]+vf[off+kf] >= n {
				return aHi - x, bHi - y, aHi - sx, bHi - sy, true
			}
		}
	}
	return 0, 0, 0, 0, false
}

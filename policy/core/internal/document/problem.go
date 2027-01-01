package document

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/policy/core/internal/printable"
)

// The bounds of what is reported about one invalid document.
const (
	MaxProblems = 20
	maxName     = 256
	maxMessage  = 1024
)

// Problem is one thing wrong with a document. Package policy describes the
// fields; its Problem type has the same ones.
type Problem struct {
	Document     string
	Layer        string
	Policy       string
	Rule         string
	Path         string
	Line         int
	Column       int
	InExpression bool
	Message      string
}

// Error is an error that also lists its problems. Its text and what it matches
// are those of Err.
type Error struct {
	Err      error
	Problems []Problem
}

// Error implements the error interface.
func (e *Error) Error() string { return e.Err.Error() }

// Unwrap returns Err.
func (e *Error) Unwrap() error { return e.Err }

// Locate attaches to err, the error of decoding a document, what is wrong with
// it. An err that already lists its problems only gets their positions.
// Otherwise they are the breaches the tree reader found and those of the shape,
// and if neither says anything, one at the place the decoder names.
func Locate(err error, tree *Tree, found []Problem, shape *Shape, nulls bool) error {
	if e, ok := errors.AsType[*Error](err); ok {
		for i := range e.Problems {
			p := &e.Problems[i]
			p.Line, p.Column, _ = tree.Find(p.Path)
		}
		return err
	}
	read := len(found)
	for _, p := range tree.Check(shape, nulls) {
		// What the reader refused is not also the wrong type.
		same := func(q Problem) bool { return q.Line == p.Line && q.Column == p.Column }
		if !slices.ContainsFunc(found[:read], same) {
			found = append(found, p)
		}
	}
	if len(found) == 0 {
		p := Problem{Message: "the document cannot be read"}
		if se, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
			p.Path = string(se.JSONPointer)
			p.Line, p.Column, _ = tree.Find(p.Path)
		}
		found = []Problem{p}
	}
	return &Error{Err: err, Problems: found[:min(len(found), MaxProblems)]}
}

// Clean makes a problem safe to show and bounds its size.
func Clean(p Problem) Problem {
	for _, f := range []*string{&p.Document, &p.Layer, &p.Policy, &p.Rule, &p.Path} {
		*f = bounded(*f, maxName)
	}
	p.Message = bounded(p.Message, maxMessage)
	return p
}

// bounded is s escaped by printable.Text and cut to about limit bytes.
func bounded(s string, limit int) string {
	cut := func(s string) (string, bool) {
		if len(s) <= limit {
			return s, false
		}
		n := limit
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		return s[:n], true
	}
	// Cut first, so that a huge text is not escaped in full.
	s, long := cut(s)
	s, longer := cut(printable.Text(s))
	if long || longer {
		s += "..."
	}
	return s
}

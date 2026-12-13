package apperr

import (
	"fmt"
	"slices"
	"strconv"
)

// MaxValidationFields is the number of problems a [Validation] keeps. Later
// problems are counted but dropped, and [Validation.Err] ends Fields with an
// entry saying how many were left out, so a long client-supplied list cannot
// grow the response without bound.
const MaxValidationFields = 100

// Validation collects field problems and reports them as one [CodeInvalid]
// error. It keeps the first [MaxValidationFields] problems. The zero value
// is empty and ready to use. A Validation is not safe for concurrent use.
type Validation struct {
	fields  []FieldError
	dropped int
}

// Add records a problem with field, formatting the message with
// [fmt.Sprintf]. An empty field means the input as a whole.
func (v *Validation) Add(field, format string, args ...any) {
	if len(v.fields) >= MaxValidationFields {
		v.dropped++
		return
	}
	v.fields = append(v.fields, FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
}

// Check records a problem with field when ok is false, and returns ok, so
// a caller can skip further checks of a field that already failed.
func (v *Validation) Check(ok bool, field, format string, args ...any) bool {
	if !ok {
		v.Add(field, format, args...)
	}
	return ok
}

// Len returns the number of problems recorded so far, including those
// dropped beyond [MaxValidationFields].
func (v *Validation) Len() int { return len(v.fields) + v.dropped }

// Err returns nil when no problem was recorded, and otherwise an [*Error]
// with [CodeInvalid] and every problem in Fields, in the order they were
// added; past [MaxValidationFields] the last entry has no field and reads
// "N more problems omitted". Its message names the first problem and counts the rest, for
// example "name: is required (and 2 more problems)". Later calls to Add do
// not change an error Err already returned.
func (v *Validation) Err() error {
	if len(v.fields) == 0 {
		return nil
	}
	first := v.fields[0]
	msg := first.Message
	if first.Field != "" {
		msg = first.Field + ": " + msg
	}
	fields := slices.Clone(v.fields)
	if v.dropped > 0 {
		fields = append(fields, FieldError{Message: strconv.Itoa(v.dropped) + " more problems omitted"})
	}
	switch n := v.Len() - 1; n {
	case 0:
	case 1:
		msg += " (and 1 more problem)"
	default:
		msg += " (and " + strconv.Itoa(n) + " more problems)"
	}
	return &Error{Code: CodeInvalid, Message: msg, Fields: fields}
}

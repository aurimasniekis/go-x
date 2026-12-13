package health

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Error codes set by the checker itself. Checks set their own with [Fail]
// and [Degrade].
const (
	// CodeCheckFailed is reported for an error that carries no valid code.
	CodeCheckFailed = "check_failed"
	// CodeTimeout is reported when a check did not return within its
	// timeout, or when its previous run has still not returned.
	CodeTimeout = "timeout"
	// CodeCanceled is reported when the evaluation's context was canceled.
	CodeCanceled = "canceled"
	// CodePanic is reported when a check panicked.
	CodePanic = "panic"
)

// Limits on names and codes.
const (
	// MaxNameLen is the longest accepted check name, in bytes.
	MaxNameLen = 64
	// MaxCodeLen is the longest accepted error code, in bytes.
	MaxCodeLen = 32
)

// ErrInvalidCheck is returned by [Checker.Add] for a check with an invalid
// name or without a function.
var ErrInvalidCheck = errors.New("health: invalid check")

// ErrDuplicateCheck is returned by [Checker.Add] for a check whose name is
// already taken.
var ErrDuplicateCheck = errors.New("health: duplicate check")

var errStillRunning = errors.New("previous run has not returned")

// Check is a named readiness check.
type Check struct {
	// Name identifies the check in reports, logs and metrics labels. It is
	// public: one or more dot-separated segments of lowercase letters,
	// digits, '_' and '-', starting with a letter, at most [MaxNameLen]
	// bytes ("db", "disk.data", "upstream.billing-api").
	Name string
	// Required makes a failure fail readiness (HTTP 503). A failing
	// optional check only degrades it.
	Required bool
	// Timeout bounds one run; zero or less uses the checker's default
	// ([WithTimeout]).
	Timeout time.Duration
	// Func returns nil when healthy. It should return when ctx ends; one
	// that does not is abandoned at its timeout and not started again
	// until it returns. Return [Fail] or [Degrade] errors to set a public
	// code.
	Func func(ctx context.Context) error
}

// Error is a check failure with a short public code. Readiness responses
// show only the code; the wrapped error is the detail, shown by
// [Checker.Details] and logged.
type Error struct {
	// Code is a lowercase identifier ([a-z][a-z0-9_]*, at most
	// [MaxCodeLen] bytes) such as "disk_full". An invalid code is reported
	// as [CodeCheckFailed].
	Code string
	// Degraded makes the failure degrade readiness even when the check
	// is required.
	Degraded bool
	// Err is the detail; it may be nil.
	Err error
}

// Error returns the code, followed by the detail when there is one.
func (e *Error) Error() string {
	if e.Err == nil {
		return e.Code
	}
	return e.Code + ": " + e.Err.Error()
}

// Unwrap returns the detail.
func (e *Error) Unwrap() error { return e.Err }

// Fail returns a check error with a public code. err is the detail and may
// be nil.
func Fail(code string, err error) error { return &Error{Code: code, Err: err} }

// Degrade returns a check error with a public code that only degrades
// readiness, even when the check is required: a full disk that still
// serves reads, a busy database. err is the detail and may be nil.
func Degrade(code string, err error) error {
	return &Error{Code: code, Degraded: true, Err: err}
}

// Add registers checks. It returns [ErrInvalidCheck] for an invalid name
// or a nil Func, and [ErrDuplicateCheck] for a name already registered or
// repeated in the call; then no check is added. A check added after
// [Checker.MarkReady] takes part from the next evaluation: the cached
// report is discarded.
func (c *Checker) Add(checks ...Check) error {
	for i := range checks {
		chk := &checks[i]
		if !validName(chk.Name) {
			return fmt.Errorf("%w: name %q", ErrInvalidCheck, chk.Name)
		}
		if chk.Func == nil {
			return fmt.Errorf("%w: %q has no Func", ErrInvalidCheck, chk.Name)
		}
		for j := range i {
			if checks[j].Name == chk.Name {
				return fmt.Errorf("%w: %q", ErrDuplicateCheck, chk.Name)
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range checks {
		for _, e := range c.checks {
			if e.Name == checks[i].Name {
				return fmt.Errorf("%w: %q", ErrDuplicateCheck, e.Name)
			}
		}
	}
	for i := range checks {
		c.checks = append(c.checks, &entry{Check: checks[i]})
	}
	c.gen++
	return nil
}

// MustAdd is [Checker.Add] for checks wired at startup. It panics when Add
// returns an error, which is a programming error.
func (c *Checker) MustAdd(checks ...Check) {
	if err := c.Add(checks...); err != nil {
		panic(err)
	}
}

type panicError struct{ value any }

func (p *panicError) Error() string { return fmt.Sprintf("panic: %v", p.value) }

func (c *Checker) runOne(ctx context.Context, e *entry) CheckResult {
	res := CheckResult{Name: e.Name, Required: e.Required, Status: CheckOK}
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = c.cfg.timeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := c.cfg.clock.Now()
	// A run abandoned at its timeout may still be going: wait for it within
	// this run's timeout rather than start a second copy.
	if e.inflight != nil {
		select {
		case <-e.inflight:
		case <-cctx.Done():
			res.DurationMS = elapsedMS(c.cfg.clock.Now().Sub(start))
			return classify(res, Fail(CodeTimeout, errStillRunning))
		}
	}
	finished := make(chan struct{})
	e.inflight = finished
	done := make(chan error, 1) // buffered: an abandoned check must not block on send
	go func() {
		defer close(finished)
		defer func() {
			if v := recover(); v != nil {
				done <- &panicError{value: v}
			}
		}()
		done <- e.Func(cctx)
	}()
	var err error
	select {
	case err = <-done:
	case <-cctx.Done():
		select {
		case err = <-done: // returned at the same moment: keep its result
		default:
			err = context.Cause(cctx)
		}
	}
	res.DurationMS = elapsedMS(c.cfg.clock.Now().Sub(start))
	return classify(res, err)
}

func elapsedMS(d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(d.Microseconds()) / 1000
}

func classify(res CheckResult, err error) CheckResult {
	if err == nil {
		return res
	}
	code, degraded := CodeCheckFailed, !res.Required
	var pe *panicError
	switch he, ok := errors.AsType[*Error](err); {
	case errors.As(err, &pe):
		code = CodePanic
	case ok:
		if validCode(he.Code) {
			code = he.Code
		}
		degraded = degraded || he.Degraded
	case errors.Is(err, context.DeadlineExceeded):
		code = CodeTimeout
	case errors.Is(err, context.Canceled):
		code = CodeCanceled
	}
	res.Status = CheckFailed
	if degraded {
		res.Status = CheckDegraded
	}
	res.Code = code
	res.Detail = err.Error()
	return res
}

func validName(s string) bool {
	if s == "" || len(s) > MaxNameLen {
		return false
	}
	for seg := range strings.SplitSeq(s, ".") {
		if seg == "" {
			return false
		}
		for i := range len(seg) {
			if !nameByte(seg[i]) {
				return false
			}
		}
	}
	return lower(s[0])
}

func validCode(s string) bool {
	if s == "" || len(s) > MaxCodeLen || !lower(s[0]) {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if !lower(b) && !digit(b) && b != '_' {
			return false
		}
	}
	return true
}

func nameByte(b byte) bool { return lower(b) || digit(b) || b == '_' || b == '-' }

func lower(b byte) bool { return b >= 'a' && b <= 'z' }

func digit(b byte) bool { return b >= '0' && b <= '9' }

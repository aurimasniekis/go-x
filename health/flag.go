package health

import "context"

// Flag returns an optional check that passes while ok returns true and
// otherwise reports code with no detail: a feature flag, a "connected"
// bit, a "migrations done" marker. ok is called on every run, from the
// checker's goroutines, and must be safe for concurrent use and quick; a
// nil ok never passes. An invalid code is reported as [CodeCheckFailed].
// Set Required on the returned check to fail readiness instead of
// degrading it.
func Flag(name, code string, ok func() bool) Check {
	return Check{Name: name, Func: func(context.Context) error {
		if ok != nil && ok() {
			return nil
		}
		return Fail(code, nil)
	}}
}

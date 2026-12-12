package headless_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
)

func TestExitError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		err     *headless.ExitError
		is      error
		message string
	}{
		{"not found", &headless.ExitError{Code: 127}, headless.ErrNotFound, "status 127"},
		{"unknown option", &headless.ExitError{Code: 1, Stderr: "error: unknown option '--frob'\n"}, headless.ErrUnsupportedFlag, "unknown option '--frob'"},
		{"resume", &headless.ExitError{Code: 1, Stderr: "No conversation found with session ID: x"}, headless.ErrResumeFailed, "No conversation found"},
		{"signal", &headless.ExitError{Code: 143, Signal: "TERM", Stderr: "a\nb\n\n"}, nil, "status 143 (signal TERM): b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.is != nil && !errors.Is(tt.err, tt.is) {
				t.Errorf("errors.Is(%v, %v) = false", tt.err, tt.is)
			}
			if tt.is == nil && tt.err.Unwrap() != nil {
				t.Errorf("Unwrap() = %v, want nil", tt.err.Unwrap())
			}
			if !strings.Contains(tt.err.Error(), tt.message) {
				t.Errorf("Error() = %q, want it to contain %q", tt.err.Error(), tt.message)
			}
		})
	}
}

func TestErrorTypes(t *testing.T) {
	t.Parallel()
	cause := errors.New("bad json")
	de := &headless.DecodeError{Line: []byte(strings.Repeat("x", 100)), Err: cause}
	if !errors.Is(de, cause) || !strings.Contains(de.Error(), "bad json") || strings.Contains(de.Error(), strings.Repeat("x", 81)) {
		t.Errorf("DecodeError = %q", de.Error())
	}
	ce := &headless.ControlError{Subtype: "set_model", Message: "no such model"}
	if got := ce.Error(); got != "headless: control request set_model: no such model" {
		t.Errorf("ControlError = %q", got)
	}
	ve := &headless.VersionError{Have: headless.Version{Major: 2}, Need: headless.Version{Major: 2, Minor: 1, Patch: 259}}
	if got := ve.Error(); got != "headless: claude 2.0.0 is older than the required 2.1.259" {
		t.Errorf("VersionError = %q", got)
	}
}

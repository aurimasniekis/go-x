package headless

import (
	"errors"
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/hostexec"
)

func TestExitErrorClassification(t *testing.T) {
	t.Parallel()

	// A transport failure whose cause is the ssh client's own exit status.
	transport := &hostexec.TransportError{
		Host: "ssh:build.example.com",
		Op:   "wait",
		Err:  &hostexec.ExitError{Code: 255},
	}

	tests := []struct {
		name      string
		err       error
		wantExit  bool
		wantCode  int
		wantTrans bool
	}{
		{name: "program exit", err: &hostexec.ExitError{Code: 3, Signal: "TERM"}, wantExit: true, wantCode: 3},
		{name: "wrapped program exit", err: fmt.Errorf("wait: %w", &hostexec.ExitError{Code: 1}), wantExit: true, wantCode: 1},
		{name: "transport error", err: transport, wantTrans: true},
		{name: "wrapped transport error", err: fmt.Errorf("wait: %w", transport), wantTrans: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := exitError(tt.err, "boom")
			ee, isExit := errors.AsType[*ExitError](got)
			if isExit != tt.wantExit {
				t.Fatalf("is *ExitError = %v, want %v (err: %v)", isExit, tt.wantExit, got)
			}
			if isExit && (ee.Code != tt.wantCode || ee.Stderr != "boom") {
				t.Errorf("ExitError = %+v", ee)
			}
			if _, isTrans := errors.AsType[*hostexec.TransportError](got); isTrans != tt.wantTrans {
				t.Errorf("is *hostexec.TransportError = %v, want %v (err: %v)", isTrans, tt.wantTrans, got)
			}
			if errors.Is(got, ErrNotFound) {
				t.Errorf("classified as not found: %v", got)
			}
		})
	}
}

func TestStartErrorClassification(t *testing.T) {
	t.Parallel()

	transport := &hostexec.TransportError{Host: "ssh:build.example.com", Op: "connect", Err: &hostexec.ExitError{Code: 255}}
	got := startError(transport)
	if _, ok := errors.AsType[*hostexec.TransportError](got); !ok {
		t.Errorf("transport error lost: %v", got)
	}
	if _, ok := errors.AsType[*ExitError](got); ok {
		t.Errorf("transport error reported as program exit: %v", got)
	}
	if errors.Is(got, ErrNotFound) {
		t.Errorf("transport error reported as not found: %v", got)
	}
	if !errors.Is(startError(hostexec.ErrNotFound), ErrNotFound) {
		t.Error("ErrNotFound not mapped")
	}
}

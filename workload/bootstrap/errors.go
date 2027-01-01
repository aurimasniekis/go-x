package bootstrap

import "fmt"

// errNoOpen is what [Artifact.Blob] returns for an Artifact without content.
var errNoOpen = fmt.Errorf("%w: artifact without content", ErrInvalidBinary)

// wrap says what was being done when err happened.
func wrap(doing string, err error) error {
	return fmt.Errorf("bootstrap: %s: %w", doing, err)
}

// invalidBinary returns an error wrapping [ErrInvalidBinary].
func invalidBinary(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidBinary, fmt.Sprintf(format, a...))
}

// invalidConfig returns an error wrapping [ErrInvalidConfig].
func invalidConfig(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidConfig, fmt.Sprintf(format, a...))
}

// mismatch returns an error wrapping [ErrTargetMismatch].
func mismatch(want, got Target) error {
	return fmt.Errorf("%w: want %s, got %s", ErrTargetMismatch, want, got)
}

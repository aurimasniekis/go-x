package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// maxInput bounds the JSON that [Serve] reads.
const maxInput = 1 << 20

// Serve reads one [Input] as JSON from r, runs it and writes the [Output] as
// JSON to w. It returns an error wrapping [ErrInvalidInput], and writes
// nothing, when the input is not JSON of an Input, has unknown fields, has
// something after it, or is larger than 1 MiB. An error of [Run] or of w is
// returned too; [Run] refuses an input without any target, such as {} or null,
// with [ErrInvalidInput].
//
// Serve does not interrupt the read of r when ctx ends.
func Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	in, err := decode(r)
	if err != nil {
		return err
	}
	out, err := Run(ctx, in)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(w).Encode(out); err != nil {
		return fmt.Errorf("probe: write output: %w", err)
	}
	return nil
}

func decode(r io.Reader) (Input, error) {
	limited := &io.LimitedReader{R: r, N: maxInput + 1}
	d := json.NewDecoder(limited)
	d.DisallowUnknownFields()
	var in Input
	if err := d.Decode(&in); err != nil {
		return Input{}, fmt.Errorf("%w: %w", ErrInvalidInput, err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) || limited.N <= 0 {
		return Input{}, fmt.Errorf("%w: data after the input, or more than %d bytes", ErrInvalidInput, maxInput)
	}
	return in, nil
}

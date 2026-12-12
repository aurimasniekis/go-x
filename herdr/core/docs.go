package core

import (
	"context"
	"encoding/json"
	"fmt"
)

// MaxDocBytes is the largest serialized document value the core keeps
// (1 MiB).
const MaxDocBytes = 1 << 20

// GetDoc reads an opaque JSON document and its version (doc.get). A name
// never written returns a JSON null value and version zero. on selects
// another machine; empty means this core.
//
// Errors: a *Error with KindInvalidParams, KindMachineUnknown,
// KindUnavailable, KindNeedsUpdate or KindDenied; ErrUnsupported.
func (c *Client) GetDoc(ctx context.Context, name, on string) (*Doc, error) {
	var d Doc
	if err := c.do(ctx, "doc.get", docGetParams{Name: name, On: on}, &d); err != nil {
		return nil, err
	}
	if d.Value == nil {
		d.Value = json.RawMessage("null")
	}
	return &d, nil
}

// SetDocRequest writes a document if its version still matches.
type SetDocRequest struct {
	// Name is the document's name, following the terminal name rules.
	Name string
	// Value is any JSON value, at most MaxDocBytes; nil or JSON null
	// deletes the value but keeps its version.
	Value json.RawMessage
	// Version is the current version from GetDoc; zero for a name never
	// written.
	Version uint64
	// On selects another machine; empty means this core.
	On string
}

// SetDoc writes a document if its version still matches and returns the
// new version (doc.set). It persists atomically and emits a doc event.
//
// Errors: a *Error with KindConflict (read again before retrying; the
// message holds the current version), KindInvalidParams, KindInternal,
// KindMachineUnknown, KindUnavailable, KindNeedsUpdate or KindDenied;
// ErrUnsupported; ErrInvalid when Value is not JSON or over MaxDocBytes.
func (c *Client) SetDoc(ctx context.Context, req SetDocRequest) (uint64, error) {
	const method = "doc.set"
	value := req.Value
	if value == nil {
		value = json.RawMessage("null")
	}
	if !json.Valid(value) {
		return 0, fmt.Errorf("core: %s: %w: value is not JSON", method, ErrInvalid)
	}
	if len(value) > MaxDocBytes {
		return 0, fmt.Errorf("core: %s: %w: value of %d bytes, at most %d", method, ErrInvalid, len(value), MaxDocBytes)
	}
	var r docSetResult
	p := docSetParams{Name: req.Name, Value: value, Version: req.Version, On: req.On}
	if err := c.do(ctx, method, p, &r); err != nil {
		return 0, err
	}
	return r.Version, nil
}

//go:build !unix

package endpoint

import "errors"

// Kind is what an endpoint path holds.
type Kind int

// Endpoint kinds.
const (
	Missing Kind = iota
	Socket
	TCP
)

// Classify returns errors.ErrUnsupported outside Unix.
func Classify(string) (Kind, error) { return Missing, errors.ErrUnsupported }

// ReadRecord returns errors.ErrUnsupported outside Unix.
func ReadRecord(string) (Record, error) { return Record{}, errors.ErrUnsupported }

//go:build !linux

package relay

import (
	"errors"
	"syscall"
)

const canBindDevice = false

// bindToDevice is never installed where canBindDevice is false; should it be,
// it fails the listener.
func bindToDevice(string) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, _ syscall.RawConn) error {
		return errors.New("relay: sockets cannot be bound to an interface on this system")
	}
}

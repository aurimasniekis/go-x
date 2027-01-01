package relay

import (
	"errors"
	"fmt"
	"syscall"
)

const canBindDevice = true

// bindToDevice is a net.ListenConfig Control function that binds the socket,
// before it is bound to an address, to one interface. Linux 5.7 and later allow
// that without privileges; older kernels need CAP_NET_RAW.
func bindToDevice(device string) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var bindErr error
		if err := c.Control(func(fd uintptr) {
			bindErr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, device)
		}); err != nil {
			return fmt.Errorf("relay: bind to interface %s: %w", device, err)
		}
		if errors.Is(bindErr, syscall.EPERM) {
			return fmt.Errorf("relay: bind to interface %s (kernels before 5.7 need CAP_NET_RAW): %w", device, bindErr)
		}
		if bindErr != nil {
			return fmt.Errorf("relay: bind to interface %s: %w", device, bindErr)
		}
		return nil
	}
}

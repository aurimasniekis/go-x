//go:build !(linux && amd64)

package gate

// vsock32Exit cannot try the 32-bit entry here.
func vsock32Exit() int { return vsockUnknown }

package gate

import (
	"syscall"
	"unsafe"
)

func int80(nr, a, b, c uintptr) (ret int32)

// The numbers of the 32-bit x86 interface.
const (
	sysSocket32      = 359
	sysSocketcall    = 102
	socketcallSocket = 1
	afVsock          = 40
)

// vsock32Exit tries to open a vsock socket as a 32-bit program does, with
// both system calls there are for it.
func vsock32Exit() int {
	code := judge32(int80(sysSocket32, afVsock, syscall.SOCK_STREAM, 0))
	if code == vsockReached {
		return code
	}
	// socketcall takes its arguments from memory that 32 bits can address.
	page, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE,
		syscall.MAP_PRIVATE|syscall.MAP_ANON|syscall.MAP_32BIT)
	if err != nil {
		return vsockUnknown
	}
	args := (*[3]uint32)(unsafe.Pointer(&page[0])) //nolint:gosec // the arguments of the call
	*args = [3]uint32{afVsock, syscall.SOCK_STREAM, 0}
	second := judge32(int80(sysSocketcall, socketcallSocket, uintptr(unsafe.Pointer(args)), 0)) //nolint:gosec // as above
	if second == vsockReached {
		return second
	}
	return max(code, second)
}

// judge32 reads the result of a system call.
func judge32(r int32) int {
	if r >= 0 {
		return vsockReached
	}
	switch syscall.Errno(-r) {
	case syscall.EPERM, syscall.EACCES, syscall.ENOSYS, syscall.EAFNOSUPPORT:
		return vsockDenied
	default:
		return vsockUnknown
	}
}

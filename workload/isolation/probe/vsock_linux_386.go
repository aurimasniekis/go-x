package probe

import (
	"context"
	"fmt"
	"syscall"
)

// sysSocket is the direct socket call of i386, which syscall does not use.
const sysSocket = 359

// vsockEntries are the ways into the kernel to a vsock socket: the ordinary
// call, which on 386 is socketcall, and the direct one.
func vsockEntries(ordinary func() error) []vsockEntry {
	return []vsockEntry{
		{name: "socketcall", try: func(context.Context) error { return ordinary() }},
		{name: "the direct socket call", try: func(context.Context) error {
			fd, _, errno := syscall.RawSyscall(sysSocket, familyVsock, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
			if errno != 0 {
				return fmt.Errorf("create socket: %w", errno)
			}
			_ = syscall.Close(int(fd))
			return nil
		}},
	}
}

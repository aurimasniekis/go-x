// The probe of the ways into the kernel. See vsock_linux_amd64.go.

#include "textflag.h"

// System calls of amd64.
#define SYS_mmap		9
#define SYS_rt_sigprocmask	14
#define SYS_pause		34
#define SYS_socket		41
#define SYS_clone		56
#define SYS_prctl		157
#define SYS_exit_group		231
#define SYS_io_uring_setup	425
#define SYS_io_uring_enter	426
#define X32_BIT			0x40000000
// System calls of i386, made with int $0x80.
#define I386_getpid		20
#define I386_socketcall		102
#define I386_socket		359

#define SIG_BLOCK	0
#define SIG_SETMASK	2
#define CLONE_FILES	0x400
#define PR_GET_DUMPABLE	3
#define PR_SET_DUMPABLE	4
#define AF_VSOCK	40
// SOCK_STREAM|SOCK_CLOEXEC
#define STREAM		0x80001
// PROT_READ|PROT_WRITE
#define PROT		3
// MAP_PRIVATE|MAP_ANONYMOUS|MAP_32BIT
#define FLAGS		0x62
// The exit status of a child whose call returned. Nothing reads it.
#define DONE		117
// The states of the child, as in vsock_linux_amd64.go.
#define CALLING		1
#define RETURNED	2

// func forkCall(call uintptr, page *childPage) (pid, errno uintptr)
//
// Every signal is blocked around clone, so that no handler of the Go runtime
// runs in the child, where a fault then ends the process.
TEXT ·forkCall(SB),NOSPLIT,$16-32
	MOVQ	$-1, 0(SP)		// the mask of every signal
	MOVQ	$SIG_BLOCK, DI
	LEAQ	0(SP), SI
	LEAQ	8(SP), DX		// the old mask
	MOVQ	$8, R10
	MOVQ	$SYS_rt_sigprocmask, AX
	SYSCALL
	CMPQ	AX, $0xfffffffffffff001
	JCC	failed

	// clone with only CLONE_FILES and no stack is a fork without an exit
	// signal that shares the descriptors.
	MOVQ	$CLONE_FILES, DI
	MOVQ	$0, SI
	MOVQ	$0, DX
	MOVQ	$0, R10
	MOVQ	$0, R8
	MOVQ	$SYS_clone, AX
	SYSCALL
	CMPQ	AX, $0
	JEQ	child
	MOVQ	AX, R12

	MOVQ	$SIG_SETMASK, DI
	LEAQ	8(SP), SI
	MOVQ	$0, DX
	MOVQ	$8, R10
	MOVQ	$SYS_rt_sigprocmask, AX
	SYSCALL

	CMPQ	R12, $0xfffffffffffff001
	JCC	cloneFailed
	MOVQ	R12, pid+16(FP)
	MOVQ	$0, errno+24(FP)
	RET

cloneFailed:
	MOVQ	R12, AX
failed:
	NEGQ	AX
	MOVQ	$0, pid+16(FP)
	MOVQ	AX, errno+24(FP)
	RET

child:
	// R13 holds the shared page: neither SYSCALL nor int 0x80 changes it.
	MOVQ	page+8(FP), R13

	// No core dump, whatever the call does to this process.
	MOVQ	$PR_SET_DUMPABLE, DI
	MOVQ	$0, SI
	MOVQ	$0, DX
	MOVQ	$0, R10
	MOVQ	$0, R8
	MOVQ	$SYS_prctl, AX
	SYSCALL

	MOVQ	call+0(FP), AX
	CMPQ	AX, $1
	JEQ	direct
	CMPQ	AX, $2
	JEQ	multiplexed
	CMPQ	AX, $3
	JEQ	native
	CMPQ	AX, $4
	JEQ	x32
	CMPQ	AX, $5
	JEQ	setup
	CMPQ	AX, $6
	JEQ	enter
	CMPQ	AX, $7
	JEQ	hang
	CMPQ	AX, $8
	JEQ	dumpable

	MOVL	$CALLING, 0(R13)
	MOVL	$I386_getpid, AX
	INT	$0x80
	JMP	done

native:
	MOVQ	$SYS_socket, R12
	JMP	socket
x32:
	MOVQ	$(X32_BIT+SYS_socket), R12
socket:
	MOVQ	$AF_VSOCK, DI
	MOVQ	$STREAM, SI
	MOVQ	$0, DX
	MOVL	$CALLING, 0(R13)
	MOVQ	R12, AX
	SYSCALL
	JMP	done

setup:
	MOVQ	$SYS_io_uring_setup, R12
	MOVQ	$0, DI			// entries
	JMP	ring
enter:
	MOVQ	$SYS_io_uring_enter, R12
	MOVQ	$-1, DI			// no ring
ring:
	MOVQ	$0, SI
	MOVQ	$0, DX
	MOVQ	$0, R10
	MOVQ	$0, R8
	MOVQ	$0, R9
	MOVL	$CALLING, 0(R13)
	MOVQ	R12, AX
	SYSCALL
	JMP	done

hang:
	MOVL	$CALLING, 0(R13)
	MOVQ	$SYS_pause, AX
	SYSCALL
	JMP	done

dumpable:
	MOVQ	$PR_GET_DUMPABLE, DI
	MOVL	$CALLING, 0(R13)
	MOVQ	$SYS_prctl, AX
	SYSCALL
	JMP	done

direct:
	MOVL	$I386_socket, AX
	MOVL	$AF_VSOCK, BX
	MOVL	$STREAM, CX
	MOVL	$0, DX
	MOVL	$CALLING, 0(R13)
	INT	$0x80
	JMP	done

multiplexed:
	// socketcall reads its arguments from memory, at a 32-bit address.
	MOVQ	$0, DI
	MOVQ	$4096, SI
	MOVQ	$PROT, DX
	MOVQ	$FLAGS, R10
	MOVQ	$-1, R8
	MOVQ	$0, R9
	MOVQ	$SYS_mmap, AX
	SYSCALL
	CMPQ	AX, $0xfffffffffffff001
	JCC	exit			// the call was not made
	MOVL	$AF_VSOCK, 0(AX)
	MOVL	$STREAM, 4(AX)
	MOVL	$0, 8(AX)
	MOVL	AX, CX
	MOVL	$1, BX			// SYS_SOCKET
	MOVL	$CALLING, 0(R13)
	MOVL	$I386_socketcall, AX
	INT	$0x80

done:
	// The result is a descriptor or a negated error number.
	MOVL	AX, 4(R13)
	MOVL	$RETURNED, 0(R13)
exit:
	MOVQ	$DONE, DI
	MOVQ	$SYS_exit_group, AX
	SYSCALL
	// A filter that refuses exit_group leaves only a crash.
	INT	$3
	JMP	exit

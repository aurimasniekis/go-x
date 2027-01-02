// The probe of the 32-bit system call entry. See vsock_linux_amd64.go.

#include "textflag.h"

// System calls of amd64.
#define SYS_mmap		9
#define SYS_socket		41
#define SYS_rt_sigprocmask	14
#define SYS_clone		56
#define SYS_exit_group		231
// System calls of i386, made with int $0x80.
#define I386_getpid		20
#define I386_socketcall		102
#define I386_socket		359

#define SIG_BLOCK	0
#define SIG_SETMASK	2
#define AF_VSOCK	40
// SOCK_STREAM|SOCK_CLOEXEC
#define STREAM		0x80001
// PROT_READ|PROT_WRITE
#define PROT		3
// MAP_PRIVATE|MAP_ANONYMOUS|MAP_32BIT
#define FLAGS		0x62

// func forkCall(call uintptr) (pid, errno uintptr)
//
// Every signal is blocked around clone, so that no handler of the Go runtime
// runs in the child, where a fault then ends the process.
TEXT ·forkCall(SB),NOSPLIT,$16-24
	MOVQ	$-1, 0(SP)		// the mask of every signal
	MOVQ	$SIG_BLOCK, DI
	LEAQ	0(SP), SI
	LEAQ	8(SP), DX		// the old mask
	MOVQ	$8, R10
	MOVQ	$SYS_rt_sigprocmask, AX
	SYSCALL
	CMPQ	AX, $0xfffffffffffff001
	JCC	failed

	// clone with no flags and no stack is fork without an exit signal.
	MOVQ	$0, DI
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
	MOVQ	R12, pid+8(FP)
	MOVQ	$0, errno+16(FP)
	RET

cloneFailed:
	MOVQ	R12, AX
failed:
	NEGQ	AX
	MOVQ	$0, pid+8(FP)
	MOVQ	AX, errno+16(FP)
	RET

child:
	MOVQ	call+0(FP), AX
	CMPQ	AX, $1
	JEQ	direct
	CMPQ	AX, $2
	JEQ	multiplexed
	CMPQ	AX, $3
	JEQ	native

	MOVL	$I386_getpid, AX
	INT	$0x80
	JMP	done

native:
	MOVQ	$AF_VSOCK, DI
	MOVQ	$STREAM, SI
	MOVQ	$0, DX
	MOVQ	$SYS_socket, AX
	SYSCALL
	JMP	done

direct:
	MOVL	$I386_socket, AX
	MOVL	$AF_VSOCK, BX
	MOVL	$STREAM, CX
	MOVL	$0, DX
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
	JCC	noMemory
	MOVL	$AF_VSOCK, 0(AX)
	MOVL	$STREAM, 4(AX)
	MOVL	$0, 8(AX)
	MOVL	AX, CX
	MOVL	$1, BX			// SYS_SOCKET
	MOVL	$I386_socketcall, AX
	INT	$0x80

done:
	// The result is a descriptor or a negated error number.
	CMPL	AX, $0
	JLT	refused
	MOVQ	$0, DI
	JMP	exit
refused:
	NEGL	AX
	MOVL	AX, DI
	JMP	exit
noMemory:
	MOVQ	$255, DI
exit:
	MOVQ	$SYS_exit_group, AX
	SYSCALL
	// A filter that refuses exit_group leaves only a crash.
	INT	$3
	JMP	exit

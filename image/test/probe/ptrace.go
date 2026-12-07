//go:build linux

package main

import (
	"fmt"
	"runtime"
	"syscall"
)

// runtimeLockedPtrace는 ptrace를 시도한다. 붙는 쪽 스레드가 바뀌면 의미가 없어 스레드를 고정한다.
func runtimeLockedPtrace(pid int) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := syscall.PtraceAttach(pid)
	if err == nil {
		_ = syscall.PtraceDetach(pid)
		record(fmt.Sprintf("ptrace attach to pid %d", pid), "denied", "ATTACHED", false)
		return
	}
	denied(fmt.Sprintf("ptrace attach to pid %d", pid), err, syscall.EPERM, syscall.EACCES)
}

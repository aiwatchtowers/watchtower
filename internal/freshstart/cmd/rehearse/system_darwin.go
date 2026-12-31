package main

/*
#include <stddef.h>
#include <stdlib.h>
#include <unistd.h>

// In libSystem and in no public header. 1: denied, 0: allowed, -1: no answer.
// Without an operation: whether the process is sandboxed at all.
extern int sandbox_check(pid_t pid, const char *operation, int type, ...);

static int wt_rehearse_check(const char *operation, const char *path) {
	if (path == NULL) {
		return sandbox_check(getpid(), operation, 0); // SANDBOX_FILTER_NONE
	}
	return sandbox_check(getpid(), operation, 1, path); // SANDBOX_FILTER_PATH
}
*/
import "C"

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// kernelSandbox is sandbox_check for this process. It touches no file.
func kernelSandbox(operation, path string) int {
	var op, p *C.char
	if operation != "" {
		op = C.CString(operation)
		defer C.free(unsafe.Pointer(op))
	}
	if path != "" {
		p = C.CString(path)
		defer C.free(unsafe.Pointer(p))
	}
	return int(C.wt_rehearse_check(op, p))
}

// backgroundBand says whether the process is in the background band, where
// the disk is throttled: the daemon's LaunchAgent is a Background process.
func backgroundBand() string {
	switch in, err := unix.Getpriority(unix.PRIO_DARWIN_PROCESS, 0); {
	case err != nil:
		return "unknown"
	case in != 0:
		return "yes"
	}
	return "no"
}

package main

/*
#include <stddef.h>
#include <unistd.h>

// In libSystem and in no public header. Without an operation it answers
// whether the process is sandboxed at all: 1, 0, or -1 for no answer.
extern int sandbox_check(pid_t pid, const char *operation, int type, ...);

static int wt_rehearse_sandboxed(void) { return sandbox_check(getpid(), NULL, 0); }
*/
import "C"

import "golang.org/x/sys/unix"

// kernelSandbox refuses a process the kernel does not call sandboxed.
func kernelSandbox() error {
	switch C.wt_rehearse_sandboxed() {
	case 1:
		return nil
	case 0:
		return said("this process is not sandboxed: start the tool with run.sh")
	}
	return said("the system does not say whether this process is sandboxed")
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

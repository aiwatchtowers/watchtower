//go:build !linux

package extract

import "syscall"

// ownNice is this process's nice value (getpriority returns it as is
// outside Linux).
func ownNice() (int, error) {
	return syscall.Getpriority(syscall.PRIO_PROCESS, 0)
}

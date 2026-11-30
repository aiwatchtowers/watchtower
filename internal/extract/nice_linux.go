package extract

import "syscall"

// ownNice is this process's nice value. Linux's raw getpriority returns
// 20 - nice (1..40), not the nice value itself.
func ownNice() (int, error) {
	raw, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	return 20 - raw, err
}

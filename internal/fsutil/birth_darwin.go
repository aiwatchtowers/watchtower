package fsutil

import (
	"syscall"
	"time"
)

// BirthTime is path's birth time (darwin keeps it in Birthtimespec).
func BirthTime(path string) (time.Time, bool) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return time.Time{}, false
	}
	return time.Unix(st.Birthtimespec.Sec, st.Birthtimespec.Nsec), true
}

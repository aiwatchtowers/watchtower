package sessionhost

import (
	"os"
	"syscall"
	"time"
)

// ctimeOf is st's inode change time: a chmod moves it, size and mtime stay.
func ctimeOf(st os.FileInfo) time.Time {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return time.Unix(sys.Ctimespec.Unix())
	}
	return time.Time{}
}

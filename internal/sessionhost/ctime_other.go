//go:build !darwin && !linux

package sessionhost

import (
	"os"
	"time"
)

// ctimeOf has no inode change time here: a chmod alone does not re-arm an
// approval give-up.
func ctimeOf(os.FileInfo) time.Time { return time.Time{} }

package sessioncleanup

import (
	"time"

	"watchtower/internal/fsutil"
)

// birthTime is fsutil.BirthTime: a worktree admin dir's birth, unknown
// where the filesystem keeps none.
func birthTime(path string) (time.Time, bool) { return fsutil.BirthTime(path) }

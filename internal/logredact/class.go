package logredact

import (
	"context"
	"errors"
	"io/fs"
	"os"
)

// Class names the kind of a local read's error for a log line: "timeout",
// "cancelled", "not_found", "permission" or "other". The error's own text
// names files (an os.PathError) and may quote content, so it stays out
// (FILES-01).
func Class(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, fs.ErrNotExist):
		return "not_found"
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	}
	return "other"
}

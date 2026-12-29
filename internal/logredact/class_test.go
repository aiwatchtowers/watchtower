package logredact

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestClass(t *testing.T) {
	for want, err := range map[string]error{
		"timeout":    fmt.Errorf("reading: %w", context.DeadlineExceeded),
		"cancelled":  context.Canceled,
		"not_found":  &os.PathError{Op: "open", Path: "/tmp/acme", Err: os.ErrNotExist},
		"permission": errors.Join(errors.New("x"), &os.PathError{Op: "open", Path: "/tmp/acme", Err: os.ErrPermission}),
		"other":      errors.New("acme"),
	} {
		if got := Class(err); got != want {
			t.Errorf("Class(%v) = %q, want %q", err, got, want)
		}
	}
}

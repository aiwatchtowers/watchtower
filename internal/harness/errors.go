package harness

import (
	"errors"
	"fmt"
)

// ErrUnknown is a non-empty harness id no module of this build registers: a
// row written by a newer build, or a removed module. It is shown as
// "unknown agent <id>" and never run on another harness (spec P1).
var ErrUnknown = errors.New("harness: unknown id")

func unknown(id ID) error { return fmt.Errorf("%w: unknown agent %q", ErrUnknown, string(id)) }

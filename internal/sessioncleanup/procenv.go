package sessioncleanup

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"

	"watchtower/internal/sessionstart"
)

// EnvSession is what a process's environment says about its session.
type EnvSession struct {
	Hidden bool   // macOS returned no environment: its own programs (/bin/zsh)
	Value  string // WATCHTOWER_TERMINAL_SESSION_ID, "" = not set
}

var errProcArgs = errors.New("the process's arguments are cut short")

// parseProcArgs reads a kern.procargs2 buffer: argc, the executable path,
// zero padding, argc arguments, then the environment. A buffer that ends
// before that is an error, never "not set": the caller treats a process
// without the variable as nobody's.
func parseProcArgs(buf []byte) (EnvSession, error) {
	if len(buf) < 4 {
		return EnvSession{}, errProcArgs
	}
	argc := binary.NativeEndian.Uint32(buf)
	_, rest, ok := bytes.Cut(buf[4:], []byte{0}) // the executable path
	if !ok || argc == 0 {
		return EnvSession{}, errProcArgs
	}
	rest = bytes.TrimLeft(rest, "\x00")
	for ; argc > 0; argc-- {
		if _, rest, ok = bytes.Cut(rest, []byte{0}); !ok {
			return EnvSession{}, errProcArgs
		}
	}
	if len(bytes.Trim(rest, "\x00")) == 0 {
		return EnvSession{Hidden: true}, nil
	}
	if rest[len(rest)-1] != 0 {
		return EnvSession{}, errProcArgs
	}
	for entry := range strings.SplitSeq(string(rest), "\x00") {
		if v, ok := strings.CutPrefix(entry, sessionstart.SessionRowEnv+"="); ok {
			return EnvSession{Value: v}, nil
		}
	}
	return EnvSession{}, nil
}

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

var (
	errProcArgs   = errors.New("the process's arguments are cut short")
	errProcBounds = errors.New("the process's arguments cannot be told from its environment")
)

// procArgsAlign is what the kernel pads the executable path to: a pointer.
const procArgsAlign = 8

// parseProcArgs reads a kern.procargs2 buffer: argc, the executable path,
// zero padding, argc arguments, then the environment. A buffer that ends
// before that is an error, never "not set": the caller treats a process
// without the variable as nobody's. So is one where the arguments may not
// start or end where they seem to: an empty first argument looks like more
// padding, and the count would then take the first variable for an argument.
func parseProcArgs(buf []byte) (EnvSession, error) {
	if len(buf) < 4 {
		return EnvSession{}, errProcArgs
	}
	argc := binary.NativeEndian.Uint32(buf)
	path, rest, ok := bytes.Cut(buf[4:], []byte{0}) // the executable path
	if !ok || argc == 0 {
		return EnvSession{}, errProcArgs
	}
	args := bytes.TrimLeft(rest, "\x00")
	if padding := len(rest) - len(args); padding != (procArgsAlign-(len(path)+1)%procArgsAlign)%procArgsAlign {
		return EnvSession{}, errProcBounds
	}
	rest = args
	variable := []byte(sessionstart.SessionRowEnv + "=")
	for ; argc > 0; argc-- {
		var arg []byte
		if arg, rest, ok = bytes.Cut(rest, []byte{0}); !ok {
			return EnvSession{}, errProcArgs
		}
		if bytes.HasPrefix(arg, variable) {
			return EnvSession{}, errProcBounds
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

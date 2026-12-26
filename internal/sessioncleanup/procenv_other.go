//go:build !darwin

package sessioncleanup

import "errors"

// ProcessEnvSession is macOS's only: elsewhere no process's session is
// known, so none is stopped.
func ProcessEnvSession(int) (EnvSession, error) {
	return EnvSession{}, errors.New("reading a process's environment needs macOS")
}

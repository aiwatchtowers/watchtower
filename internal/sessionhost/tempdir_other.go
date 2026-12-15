//go:build !darwin || !cgo

package sessionhost

import "errors"

// userTempDir has no per-user folder to offer here: off darwin the socket
// folder never reads the temp folder (socketDirFor), and a darwin build
// without cgo keeps os.TempDir().
func userTempDir() (string, error) {
	return "", errors.New("no per-user temp folder on this build")
}

//go:build !darwin || !cgo

package platform

import "errors"

// userTempDir has no per-user folder to offer here: off darwin there is no
// Desktop to agree with, and a darwin build without cgo keeps os.TempDir().
func userTempDir() (string, error) {
	return "", errors.New("no per-user temp folder on this build")
}

//go:build darwin && cgo

package sessionhost

/*
#include <stdlib.h>
#include <unistd.h>
*/
import "C"

import (
	"errors"
	"unsafe"
)

// userTempDir is the per-user temp folder (confstr _CS_DARWIN_USER_TEMP_DIR,
// /var/folders/…/T/): what launchd puts in TMPDIR and what
// NSTemporaryDirectory() falls back to when TMPDIR is unset.
func userTempDir() (string, error) {
	n := C.confstr(C._CS_DARWIN_USER_TEMP_DIR, nil, 0)
	if n == 0 {
		return "", errors.New("confstr(_CS_DARWIN_USER_TEMP_DIR) has no value")
	}
	buf := (*C.char)(C.malloc(n))
	defer C.free(unsafe.Pointer(buf))
	if C.confstr(C._CS_DARWIN_USER_TEMP_DIR, buf, n) == 0 {
		return "", errors.New("confstr(_CS_DARWIN_USER_TEMP_DIR) has no value")
	}
	return C.GoString(buf), nil
}

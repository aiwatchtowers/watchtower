//go:build darwin && cgo

package sessionhost

/*
#include <stdlib.h>
#include <unistd.h>
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// userTempDir is the per-user temp folder (confstr _CS_DARWIN_USER_TEMP_DIR,
// /var/folders/…/T/): what launchd puts in TMPDIR and what
// NSTemporaryDirectory() falls back to when TMPDIR is unset.
func userTempDir() (string, error) {
	n, err := C.confstr(C._CS_DARWIN_USER_TEMP_DIR, nil, 0)
	if n == 0 {
		return "", fmt.Errorf("confstr(_CS_DARWIN_USER_TEMP_DIR): %v", err)
	}
	buf := (*C.char)(C.malloc(n))
	defer C.free(unsafe.Pointer(buf))
	if got, err := C.confstr(C._CS_DARWIN_USER_TEMP_DIR, buf, n); got == 0 {
		return "", fmt.Errorf("confstr(_CS_DARWIN_USER_TEMP_DIR): %v", err)
	}
	return C.GoString(buf), nil
}

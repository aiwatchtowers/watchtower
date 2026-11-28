//go:build !darwin && !linux

package sessioncleanup

import "errors"

// errLeftoversUnsupported: without an atomic no-replace rename the
// removal of a leftover (its move to the trash, putting it back, the
// marker's publish) could replace someone's entry, so it is refused.
var errLeftoversUnsupported = errors.New("removing leftovers is not supported on this platform")

func renameNoReplace(string, string) error { return errLeftoversUnsupported }

func renameAtNoReplace(int, string, string) error { return errLeftoversUnsupported }

func volumeCaseSensitive(string) bool { return false }

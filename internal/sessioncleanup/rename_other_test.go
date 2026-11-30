//go:build !darwin && !linux

package sessioncleanup

import (
	"errors"
	"testing"
)

// TestLeftovers_RemovalIsRefusedWithoutAnAtomicRename: a platform with no
// atomic no-replace rename refuses every move a leftover's removal makes.
func TestLeftovers_RemovalIsRefusedWithoutAnAtomicRename(t *testing.T) {
	t.Parallel()
	if err := renameNoReplace("/a", "/b"); !errors.Is(err, errLeftoversUnsupported) {
		t.Fatalf("rename: %v", err)
	}
	if err := renameAtNoReplace(0, "a", "b"); !errors.Is(err, errLeftoversUnsupported) {
		t.Fatalf("renameat: %v", err)
	}
}

package chat

import (
	"slices"
	"testing"

	"watchtower/internal/chatsandbox"
)

// The gate decides on the TCC-guarded folders from chatsandbox's copy of
// the sandbox's lists; the two must stay the same list.
func TestProtectedDirs_MatchChatsandbox(t *testing.T) {
	if !slices.Equal(protectedHomeDirs, chatsandbox.ProtectedHomeDirs) {
		t.Errorf("protectedHomeDirs and chatsandbox.ProtectedHomeDirs differ:\n%v\n%v", protectedHomeDirs, chatsandbox.ProtectedHomeDirs)
	}
	if !slices.Equal(protectedRoots, chatsandbox.ProtectedRoots) {
		t.Errorf("protectedRoots and chatsandbox.ProtectedRoots differ:\n%v\n%v", protectedRoots, chatsandbox.ProtectedRoots)
	}
}

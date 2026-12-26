//go:build !darwin

package db_test

import (
	"testing"

	"watchtower/internal/dbkey"
)

// Off darwin there is no Keychain: a new workspace is encrypted with a key
// file, and an encrypted database with a mac sidecar copied here is refused
// with the unentitled-build sentence.
func TestOpen_NewWorkspaceEncryptedOffDarwin(t *testing.T) {
	t.Run("new workspace", func(t *testing.T) {
		assertNewWorkspaceDevKey(t, dbkey.SystemKeychain())
	})
	t.Run("mac sidecar", func(t *testing.T) {
		assertMacSidecarRefused(t, dbkey.NewStore(dbkey.SystemKeychain()))
	})
}

//go:build !darwin

package db_test

import (
	"testing"

	"watchtower/internal/dbkey"
)

// Off darwin there is no key provider (spec §5.6, O1 (a)): a new workspace is
// plaintext with no dbkey.* file, and an encrypted database with a mac
// sidecar copied here is refused with the unentitled-build sentence.
func TestOpen_NewWorkspacePlaintextOffDarwin(t *testing.T) {
	t.Run("new workspace", func(t *testing.T) {
		assertNewWorkspacePlaintext(t, dbkey.NewStore(dbkey.SystemKeychain()))
	})
	t.Run("mac sidecar", func(t *testing.T) {
		assertMacSidecarRefused(t, dbkey.NewStore(dbkey.SystemKeychain()))
	})
}

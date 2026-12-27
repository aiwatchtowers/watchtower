package cmd

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/dbkey"
	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

// Every command's wiring installs the sign-in store on the key store: a
// sign-in saved in a plaintext workspace mints that workspace's key.
func TestWireKeySourceInstallsTheSignInStore(t *testing.T) {
	w := newKeyWorkspace(t)
	withTestKeyStore(t, devKeyStore())
	w.writePlaintext(t)
	secretstore.SetBackend(nil)

	wireKeySource()

	it := secretstore.Item{Dir: w.dir, Kind: secretstore.SlackToken, AccountID: 1}
	require.NoError(t, it.Save([]byte("acme-sample")))
	require.FileExists(t, filepath.Join(w.dir, dbkey.DevKeyFile))
	got, err := it.Load()
	require.NoError(t, err)
	require.Equal(t, "acme-sample", string(got))
}

// Without a key store of its own a cmd test still has a sign-in store, under
// the fixed test key: no Keychain, no key file.
func TestCmdTestsHaveASignInStoreWithoutKeyFiles(t *testing.T) {
	w := newKeyWorkspace(t)
	w.writePlaintext(t)
	it := secretstore.Item{Dir: w.dir, Kind: secretstore.SlackToken, AccountID: 1}
	require.NoError(t, it.Save([]byte("acme-sample")))
	require.True(t, secretstoretest.Has(t, it))
	require.NoFileExists(t, filepath.Join(w.dir, dbkey.SidecarFile))
	require.NoFileExists(t, filepath.Join(w.dir, dbkey.DevKeyFile))
}

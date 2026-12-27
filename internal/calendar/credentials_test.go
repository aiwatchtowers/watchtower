package calendar

import (
	"testing"

	"watchtower/internal/secretstore/secretstoretest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCredentialStore_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := NewCredentialStore(dir, 3)

	assert.False(t, secretstoretest.Has(t, store), "fresh dir should have no credentials")

	creds := &Credentials{
		ClientID:     "123.apps.googleusercontent.com",
		ClientSecret: "secret123",
	}
	require.NoError(t, store.Save(creds))
	assert.True(t, secretstoretest.Has(t, store))

	secretstoretest.NoFiles(t, dir)

	loaded, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, creds.ClientID, loaded.ClientID)
	assert.Equal(t, creds.ClientSecret, loaded.ClientSecret)

	require.NoError(t, store.Delete())
	assert.False(t, secretstoretest.Has(t, store))

	// Delete with nothing saved is idempotent.
	require.NoError(t, store.Delete())
}

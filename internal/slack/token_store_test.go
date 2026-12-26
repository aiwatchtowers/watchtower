package slack

import (
	"testing"

	"watchtower/internal/secretstore/secretstoretest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenStore_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir, 3)

	assert.False(t, secretstoretest.Has(t, store), "fresh dir should have no token")

	token := &Token{
		AccessToken: "xoxb-123456",
		TeamID:      "T123456",
		TeamName:    "My Team",
		UserID:      "U123456",
	}
	require.NoError(t, store.Save(token))
	assert.True(t, secretstoretest.Has(t, store))

	secretstoretest.NoFiles(t, dir)

	loaded, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, token.AccessToken, loaded.AccessToken)
	assert.Equal(t, token.TeamID, loaded.TeamID)
	assert.Equal(t, token.TeamName, loaded.TeamName)
	assert.Equal(t, token.UserID, loaded.UserID)

	require.NoError(t, store.Delete())
	assert.False(t, secretstoretest.Has(t, store))

	// Delete with nothing saved is idempotent.
	require.NoError(t, store.Delete())
}

func TestTokenStore_LoadMissing(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir, 3)

	// Load on a missing file should return (nil, nil).
	loaded, err := store.Load()
	assert.NoError(t, err)
	assert.Nil(t, loaded)
}

func TestTokenStore_LoadMalformedJSON(t *testing.T) {
	dir := t.TempDir()
	store := NewTokenStore(dir, 3)

	require.NoError(t, store.Item.Save([]byte("not valid json")))

	loaded, err := store.Load()
	assert.Error(t, err)
	assert.Nil(t, loaded)
}

func TestToken_HasScope(t *testing.T) {
	assert.False(t, (*Token)(nil).HasScope(SendScope))
	assert.False(t, (&Token{}).HasScope(SendScope), "an unrecorded grant is not a grant")
	assert.False(t, (&Token{Scope: "channels:read,chat:write.public"}).HasScope(SendScope), "a prefix is not the scope")
	assert.True(t, (&Token{Scope: "channels:read, chat:write,im:write"}).HasScope(SendScope))
}

func TestTokenStore_RoundTripsScope(t *testing.T) {
	store := NewTokenStore(t.TempDir(), 1)
	require.NoError(t, store.Save(&Token{AccessToken: "xoxp-1", Scope: "chat:write"}))
	loaded, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, "chat:write", loaded.Scope)
}

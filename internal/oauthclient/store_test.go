package oauthclient

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/secretstore"
	"watchtower/internal/secretstore/secretstoretest"
)

func TestMain(m *testing.M) {
	secretstore.SetBackend(secretstoretest.New())
	os.Exit(m.Run())
}

// It reads back what was saved, and no file holds the client secret.
func TestOAuthClientStore_RoundTrip(t *testing.T) {
	ws := t.TempDir()
	s := NewStore(ws, "jira", 7)
	assert.Equal(t, secretstore.Item{Dir: ws, Kind: secretstore.JiraClient, AccountID: 7}, s.Item)

	_, ok, err := s.Load()
	require.NoError(t, err)
	assert.False(t, ok, "nothing saved is no client")

	want := Client{ClientID: "acme-client", ClientSecret: "acme-secret"}
	require.NoError(t, s.Save(want))
	secretstoretest.NoFiles(t, ws)

	got, ok, err := s.Load()
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, want, got)

	raw, err := s.Item.Load()
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"client_id"`)
	assert.Contains(t, string(raw), `"client_secret"`)

	require.NoError(t, s.Delete())
	require.NoError(t, s.Delete(), "deleting with nothing saved is not an error")
	_, ok, err = s.Load()
	require.NoError(t, err)
	assert.False(t, ok)
}

// A damaged value, or one without a client id, is an error — never an empty
// client the resolver would send to the vendor.
func TestOAuthClientStore_DamagedIsError(t *testing.T) {
	ws := t.TempDir()
	s := NewStore(ws, "jira", 1)
	for _, body := range []string{"{", `{"client_secret":"x"}`, `{"client_id":"a","extra":1}`} {
		require.NoError(t, s.Item.Save([]byte(body)))
		_, _, err := s.Load()
		assert.Error(t, err, body)
	}
	assert.Error(t, s.Save(Client{}), "saving no client id is refused")
}

// The vendor strings of the callers are kinds the move knows.
func TestOAuthClientStore_VendorsAreKinds(t *testing.T) {
	for _, vendor := range []string{"jira", "linear", "outlook"} {
		assert.Contains(t, secretstore.Kinds(), NewStore("ws", vendor, 1).Kind)
	}
}

package oauth

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/db"
)

// TestAOHAccountsViewKeyQueriesTheDB: a key function that itself reads the
// database (the CLI's AccountKey) must not wait on View's open rows, even
// on a one-connection pool; the accounts get their host state, a host-only
// sign-in and connection stay listed, and as_of/relay_now carry through.
func TestAOHAccountsViewKeyQueriesTheDB(t *testing.T) {
	d := db.OpenTestDB(t)
	d.DB.SetMaxOpenConns(1)
	a, err := d.CreateGoogleAccount(db.GoogleAccount{Email: "a@example.com", CalendarEnabled: true})
	require.NoError(t, err)
	_, err = d.CreateGoogleAccount(db.GoogleAccount{Email: "b@example.com", CalendarEnabled: true})
	require.NoError(t, err)

	key := func(source string, id int64) string {
		var email string
		if d.DB.QueryRow(`SELECT email FROM google_accounts WHERE id = ?`, id).Scan(&email) != nil {
			return ""
		}
		return source + ":" + email
	}
	asOf := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	host := HostList{Found: true, AsOf: asOf, RelayNow: asOf.Add(time.Minute),
		Accounts: []journal.HostAccount{
			{Key: "google:a@example.com", Source: "google", Display: "a@example.com", State: StateSignedIn},
			{Key: "google:c@example.com", Source: "google", Display: "c@example.com", State: StateRevoked},
		},
		Connections: []journal.HostConnection{{URL: "https://mcp.example.com", Name: "x", State: StateSignedIn}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	v, err := View(ctx, d.DB, key, host)
	require.NoError(t, err)
	require.Len(t, v.Accounts, 2)
	assert.Equal(t, a, v.Accounts[0].ID)
	assert.Equal(t, StateSignedIn, v.Accounts[0].HostState)
	assert.Equal(t, HostNone, v.Accounts[1].HostState)
	require.Len(t, v.HostOnly, 1)
	assert.Equal(t, "c@example.com", v.HostOnly[0].Display)
	require.Len(t, v.HostConnections, 1)
	assert.True(t, v.AsOf.Equal(asOf))

	host.Found = false
	v, err = View(ctx, d.DB, key, host)
	require.NoError(t, err)
	assert.Equal(t, HostUnknown, v.Accounts[0].HostState, "no list read: unknown, not none")
}

// TestAOHAccountsViewConnectionsByNameAndURL: two Mac connections at one
// URL under different names take each its own state from the AOH.
func TestAOHAccountsViewConnectionsByNameAndURL(t *testing.T) {
	d := db.OpenTestDB(t)
	for _, name := range []string{"work", "personal"} {
		_, err := d.InsertExternalConnection(db.ExternalConnection{Name: name, Kind: "http", URL: "https://mcp.example.com/mcp"})
		require.NoError(t, err)
	}
	host := HostList{Found: true, Connections: []journal.HostConnection{
		{Name: "work", URL: "https://mcp.example.com/mcp", State: StateSignedIn},
	}}
	v, err := View(t.Context(), d.DB, func(string, int64) string { return "" }, host)
	require.NoError(t, err)
	got := map[string]string{}
	for _, c := range v.Connections {
		got[c.Name] = c.HostState
	}
	assert.Equal(t, map[string]string{"work": StateSignedIn, "personal": HostNone}, got)
	assert.Empty(t, v.HostConnections)
}

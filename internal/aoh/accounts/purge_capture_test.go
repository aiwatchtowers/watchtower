package accounts_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/journal"
)

// The purge's map step leaves the account's key and generation in
// handback_purge_pending (the trigger); Verify's re-key delete, which is
// no purge, leaves nothing.
func TestAOHPurgeCaptureTriggerSkipsRekey(t *testing.T) {
	a := openDB(t, journal.RoleAOH)
	ctx := context.Background()
	exec(t, a, `INSERT INTO google_accounts (id, email) VALUES (1, 'alice@example.com')`)
	require.NoError(t, accounts.Verify(ctx, a, "google", 1, "alice@example.com"))
	exec(t, a, `UPDATE google_accounts SET email = 'carol@example.com' WHERE id = 1`)
	require.NoError(t, accounts.Verify(ctx, a, "google", 1, "carol@example.com"))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_purge_pending`), "a re-key is no purge")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_map_rekey`), "the guard row never outlives Verify")

	exec(t, a, `UPDATE handback_account_map SET generation = 4 WHERE account_id = 1`)
	purge(t, a, "google", 1)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_purge_pending
		WHERE account_key = 'google:carol@example.com' AND account_source = 'google' AND generation = 4`))
}

// Verify starts a key's map row at the generation a purge left: from the
// generation the purge runner left (converted) and from a purge still pending (not converted yet),
// whichever is higher; an existing row is raised to that floor, never
// lowered.
func TestAOHVerifyGenerationFloor(t *testing.T) {
	a := openDB(t, journal.RoleAOH)
	ctx := context.Background()
	gen := func(key string) int {
		return count(t, a, `SELECT generation FROM handback_account_map WHERE account_key = ?`, key)
	}
	exec(t, a, `INSERT INTO google_accounts (id, email) VALUES (1, 'alice@example.com'), (2, 'bob@example.com')`)
	require.NoError(t, accounts.Verify(ctx, a, "google", 1, "alice@example.com"))
	require.NoError(t, accounts.Verify(ctx, a, "google", 2, "bob@example.com"))
	assert.Equal(t, 1, gen("google:alice@example.com"))

	// Pending: purged at generation 2, not converted yet.
	exec(t, a, `UPDATE handback_account_map SET generation = 2 WHERE account_id = 1`)
	purge(t, a, "google", 1)
	exec(t, a, `INSERT INTO google_accounts (id, email) VALUES (3, 'alice@example.com')`)
	require.NoError(t, accounts.Verify(ctx, a, "google", 3, "alice@example.com"))
	assert.Equal(t, 3, gen("google:alice@example.com"))

	// Converted: the purge runner left generation 5 for the key's hash.
	h, ok, err := accounts.SeenHash(ctx, a, "google:bob@example.com")
	require.NoError(t, err)
	require.True(t, ok)
	exec(t, a, `INSERT INTO handback_purge_generation (account_source, key_hash, generation) VALUES ('google', ?, 5)`, h)
	require.NoError(t, accounts.Verify(ctx, a, "google", 2, "bob@example.com"))
	assert.Equal(t, 5, gen("google:bob@example.com"), "an existing row is raised to the floor")
	exec(t, a, `UPDATE handback_account_map SET generation = 7 WHERE account_id = 2`)
	require.NoError(t, accounts.Verify(ctx, a, "google", 2, "bob@example.com"))
	assert.Equal(t, 7, gen("google:bob@example.com"), "never lowered")
}

// SeenHash answers no hash before any Verify (no host secret yet).
func TestAOHSeenHashBeforeAnyVerify(t *testing.T) {
	a := openDB(t, journal.RoleAOH)
	_, ok, err := accounts.SeenHash(context.Background(), a, "google:alice@example.com")
	require.NoError(t, err)
	assert.False(t, ok)
}

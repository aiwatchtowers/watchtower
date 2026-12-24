package db

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func workspaceRowCount(t *testing.T, d *DB) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM workspace`).Scan(&n))
	return n
}

// TestWorkspaceSingletonWriters_FreshDB covers the fresh install: no code
// inserts the workspace row any more, so each writer of a value that must
// persist creates it. Before the fix every one of these UPDATEs matched no
// row: the value was lost (or, for the profiles, the call failed).
func TestWorkspaceSingletonWriters_FreshDB(t *testing.T) {
	writers := []struct {
		name  string
		write func(d *DB) error
		read  func(d *DB) (any, error)
		want  any
	}{
		{"inbox cursor", func(d *DB) error { return d.SetInboxLastProcessedTS(42) },
			func(d *DB) (any, error) { return d.GetInboxLastProcessedTS() }, float64(42)},
		{"memory watermark", func(d *DB) error { return d.SetMemoryWatermark(43) },
			func(d *DB) (any, error) { return d.MemoryWatermark() }, float64(43)},
		{"memory chat floor", func(d *DB) error { return d.SetMemoryChatTurnFloor(44) },
			func(d *DB) (any, error) { return d.MemoryChatTurnFloor() }, int64(44)},
		{"memory calendar watermark", func(d *DB) error { return d.SetMemoryCalendarWatermark(45) },
			func(d *DB) (any, error) { return d.MemoryCalendarWatermark() }, float64(45)},
		{"focus fingerprint", func(d *DB) error { return d.SetFocusFingerprint("fp") },
			func(d *DB) (any, error) { return d.FocusFingerprint() }, "fp"},
		{"digest fast-forward", func(d *DB) error { return d.SetDigestFastForwardTS(46) },
			func(d *DB) (any, error) { return d.GetDigestFastForwardTS() }, float64(46)},
		{"secretary profile", func(d *DB) error { return d.SetSecretaryProfile("brief") },
			func(d *DB) (any, error) { return d.GetSecretaryProfile() }, "brief"},
		{"style profile", func(d *DB) error { return d.SetStyleProfile("style") },
			func(d *DB) (any, error) { return d.GetStyleProfile() }, "style"},
	}
	for _, w := range writers {
		t.Run(w.name, func(t *testing.T) {
			d := openTestDB(t)
			require.NoError(t, w.write(d))
			got, err := w.read(d)
			require.NoError(t, err)
			assert.Equal(t, w.want, got)
			assert.Equal(t, 1, workspaceRowCount(t, d))
		})
	}

	t.Run("synced_at", func(t *testing.T) {
		d := openTestDB(t)
		require.NoError(t, d.TouchSyncedAt())
		ws, err := d.GetWorkspace()
		require.NoError(t, err)
		require.NotNil(t, ws)
		assert.Empty(t, ws.ID, "the row a fresh install gets names no Slack team")
		assert.NotEmpty(t, ws.SyncedAt)
	})
}

// TestEnsureWorkspaceRow_KeepsTheExistingRow: an install that predates
// multi-account Slack already has its row (with the legacy team id that
// SlackAccountHomeTeam reads); creating the singleton must neither add a
// second row nor touch that one.
func TestEnsureWorkspaceRow_KeepsTheExistingRow(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, d.UpsertWorkspace(Workspace{ID: "T1", Name: "acme", Domain: "acme"}))

	require.NoError(t, d.EnsureWorkspaceRow())
	require.NoError(t, d.SetInboxLastProcessedTS(7))
	require.NoError(t, d.EnsureWorkspaceRow())

	assert.Equal(t, 1, workspaceRowCount(t, d))
	ws, err := d.GetWorkspace()
	require.NoError(t, err)
	assert.Equal(t, "T1", ws.ID)
	ts, err := d.GetInboxLastProcessedTS()
	require.NoError(t, err)
	assert.Equal(t, float64(7), ts)
}

// The row a writer creates starts the ideas floors at the top of their
// tables, as 00050/00154 seeded them: history is never mined (IDEA-01).
func TestEnsureWorkspaceRow_SeedsIdeasFloorsAtTop(t *testing.T) {
	d := openTestDB(t)
	_, err := d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('c', 0, 0)`)
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (1, 'user', 'x', 0)`)
	require.NoError(t, err)
	turn, err := res.LastInsertId()
	require.NoError(t, err)

	require.NoError(t, d.SetInboxLastProcessedTS(1))
	chat, err := d.GetIdeasChatFloor()
	require.NoError(t, err)
	assert.Equal(t, turn, chat)
	dg, sd, tr, err := d.GetIdeasFloors()
	require.NoError(t, err)
	assert.Zero(t, dg+sd+tr, "empty tables: floors at 0")
}

// The Desktop creates the row with the same statement (SecretaryProfileQueries
// .ensureWorkspaceRow): a Swift twin seeding the ideas floors at 0 would have
// the next ideas run mine the history (IDEA-01).
func TestEnsureWorkspaceRow_SwiftTwinIsTheSameStatement(t *testing.T) {
	src, err := os.ReadFile("../../WatchtowerDesktop/Sources/WatchtowerCore/Database/Queries/SecretaryProfileQueries.swift")
	require.NoError(t, err)
	body := string(src)
	i := strings.Index(body, "func ensureWorkspaceRow(")
	require.GreaterOrEqual(t, i, 0, "the Swift twin is gone")
	body = body[i:]
	start := strings.Index(body, `"""`)
	require.GreaterOrEqual(t, start, 0)
	body = body[start+3:]
	end := strings.Index(body, `"""`)
	require.GreaterOrEqual(t, end, 0)
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	assert.Equal(t, norm(ensureWorkspaceRowSQL), norm(body[:end]))
}

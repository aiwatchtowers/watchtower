package journal

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// folderHosts is the primary and the always-on host, foreign keys on, both
// holding the same automation 3 (run 1) and Inbox folders 10 and 11.
func folderHosts(t *testing.T) (p, a *sql.DB) {
	t.Helper()
	p, a = journalDB(t), aohDB(t)
	for _, d := range []*sql.DB{p, a} {
		unlogged(t, d, `INSERT INTO automations (id, slug, scope, path, origin, builtin_id, name) VALUES (3, 'brief', 'personal', 'builtin:brief', 'builtin', 'brief', 'Brief')`)
		mustExec(t, d, `INSERT INTO inbox_folders (id, kind, parent_id, slug, title) SELECT 10, 'owner', id, 'work', 'Work' FROM inbox_folders WHERE kind = 'root'`)
		mustExec(t, d, `INSERT INTO inbox_folders (id, kind, parent_id, slug, title) SELECT 11, 'owner', id, 'news', 'News' FROM inbox_folders WHERE kind = 'root'`)
		mustExec(t, d, `PRAGMA foreign_keys = ON`)
	}
	return p, a
}

// hostCard is a card the always-on host's run wrote into folder.
func hostCard(t *testing.T, a *sql.DB, run, folder int, title string) {
	t.Helper()
	mustExec(t, a, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (?, 3, 'manual', 'succeeded')`, run)
	mustExec(t, a, `INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, folder_id) VALUES (3, ?, 'inbox', ?, '', ?)`, run, title, folder)
}

// shownIn is the slug of the folder the card titled title is shown in.
func shownIn(t *testing.T, d *sql.DB, title string) string {
	t.Helper()
	return str(t, d, `SELECT f.slug FROM automation_outputs o JOIN inbox_artifact_folders af ON af.output_id = o.id
		JOIN inbox_folders f ON f.id = af.folder_id WHERE o.title = ?`, title)
}

// A card the always-on host wrote into a folder the primary deleted since
// arrives at once and holds up no batch: it goes where its automation is
// routed, else to the main Inbox. A folder that is still there is kept.
func TestApply_CardIntoADeletedFolder(t *testing.T) {
	for _, tc := range []struct{ name, route, want string }{
		{"no route", "", "inbox"},
		{"routed", `INSERT INTO inbox_folder_routes (automation_id, folder_id) VALUES (3, 11)`, "news"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, a := folderHosts(t)
			mustExec(t, p, `DELETE FROM inbox_folders WHERE id = 10`)
			if tc.route != "" {
				mustExec(t, p, tc.route)
			}
			hostCard(t, a, 21, 10, "into the deleted one")
			hostCard(t, a, 22, 11, "into a live one")

			for _, b := range send(t, aohWriter(a), &fakeSaver{}) {
				require.Equal(t, ApplyResult{Applied: true}, apply(t, p, atPrimary, b))
			}
			assert.Equal(t, tc.want, shownIn(t, p, "into the deleted one"))
			assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM automation_outputs WHERE title = 'into the deleted one' AND folder_id IS NULL`))
			assert.Equal(t, "news", shownIn(t, p, "into a live one"))
			assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_apply_skipped`))
		})
	}
}

// A card the primary already holds was moved to the deleted folder's parent
// (FOLDER-01); a change of it from the always-on host, which still names the
// deleted folder, leaves it there.
func TestApply_ChangeOfACardMovedOffADeletedFolder(t *testing.T) {
	p, a := folderHosts(t)
	s := &fakeSaver{}
	hostCard(t, a, 21, 10, "card")
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	require.Equal(t, "work", shownIn(t, p, "card"))
	unlogged(t, p, `UPDATE automation_outputs SET folder_id = 11 WHERE folder_id = 10`)
	mustExec(t, p, `DELETE FROM inbox_folders WHERE id = 10`)

	mustExec(t, a, `UPDATE automation_outputs SET read_at = '2026-12-01T10:05:00Z' WHERE title = 'card'`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "news", shownIn(t, p, "card"))
	assert.Equal(t, "2026-12-01T10:05:00Z", str(t, p, `SELECT read_at FROM automation_outputs WHERE title = 'card'`))
}

// The always-on host gets the folders from the primary's config record: a
// folder it does not hold may still come, so there the card waits for it
// and keeps its place.
func TestApply_CardIntoAFolderStillToCome(t *testing.T) {
	p, a := folderHosts(t)
	mustExec(t, a, `DELETE FROM inbox_folders WHERE id = 10`)
	hostCard(t, p, 21, 10, "card")
	bs := send(t, testWriter(p), &fakeSaver{})
	require.Len(t, bs, 1)
	require.Equal(t, ApplyResult{Waiting: WaitMissingParent}, apply(t, a, atAOH, bs[0]))

	mustExec(t, a, `INSERT INTO inbox_folders (id, kind, parent_id, slug, title) SELECT 10, 'owner', id, 'work', 'Work' FROM inbox_folders WHERE kind = 'root'`)
	applyAll(t, a, atAOH, bs)
	assert.Equal(t, "work", shownIn(t, a, "card"))
}

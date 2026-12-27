package inboxtune

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/inboxfolders"
	"watchtower/internal/tools"
	"watchtower/internal/tower/api"
)

// The conflict copy of sub-project B (inboxfolders.ConflictError).
const conflictCopy = "the Inbox menu changed — reload it and try again"

func newRouteFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	require.NoError(t, f.reg.Register(RouteTool()))
	return f
}

func (f *fixture) revision(t *testing.T) int64 {
	t.Helper()
	var rev int64
	require.NoError(t, f.d.QueryRow(`SELECT revision FROM inbox_folder_state WHERE id = 1`).Scan(&rev))
	return rev
}

func (f *fixture) setRevision(t *testing.T, rev int64) {
	t.Helper()
	f.exec(t, `UPDATE inbox_folder_state SET revision = ? WHERE id = 1`, rev)
}

// routes is every inbox_folder_routes row, automation id → folder id.
func (f *fixture) routes(t *testing.T) map[int64]int64 {
	t.Helper()
	rows, err := f.d.Query(`SELECT automation_id, folder_id FROM inbox_folder_routes`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var a, fo int64
		require.NoError(t, rows.Scan(&a, &fo))
		out[a] = fo
	}
	require.NoError(t, rows.Err())
	return out
}

func (f *fixture) folderCount(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM inbox_folders`).Scan(&n))
	return n
}

// folder creates an owner folder at the root through the store (one
// revision bump) and returns its id.
func (f *fixture) folder(t *testing.T, title string) int64 {
	t.Helper()
	_, fo, err := inboxfolders.NewStore(f.d).Create(context.Background(),
		inboxfolders.CreateRequest{Title: title, ExpectRevision: f.revision(t)})
	require.NoError(t, err)
	return fo.ID
}

func (f *fixture) approvalsFolder(t *testing.T) int64 {
	t.Helper()
	var id int64
	require.NoError(t, f.d.QueryRow(`SELECT id FROM inbox_folders WHERE kind = 'approvals'`).Scan(&id))
	return id
}

func (f *fixture) propose(t *testing.T, args string) (tools.Receipt, error) {
	t.Helper()
	return f.reg.Propose(context.Background(), routeToolName, json.RawMessage(args), f.binding(""))
}

func (f *fixture) mustPropose(t *testing.T, args string) int64 {
	t.Helper()
	rc, err := f.propose(t, args)
	require.NoError(t, err)
	require.Equal(t, "pending", rc.Status)
	return rc.ActionID
}

func (f *fixture) action(t *testing.T, id int64) *db.AgentAction {
	t.Helper()
	row, err := f.d.GetAgentAction(id)
	require.NoError(t, err)
	require.NotNil(t, row)
	return row
}

// approveApply is the owner's Approve and the apply that follows it, as
// `watchtower actions approve` runs them in the owner's process.
func (f *fixture) approveApply(t *testing.T, id int64) *db.AgentAction {
	t.Helper()
	ok, err := f.reg.Approve(context.Background(), id, nil)
	require.NoError(t, err)
	require.True(t, ok)
	row, err := f.reg.Apply(context.Background(), id)
	require.NoError(t, err)
	return row
}

func (f *fixture) storedArgs(t *testing.T, id int64) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(f.action(t, id).ArgsJSON), &m))
	return m
}

func routeTo(automation, folder int64) string {
	return fmt.Sprintf(`{"automation_id": %d, "folder_id": %d, "reason": "its cards are release noise"}`, automation, folder)
}

func routeNew(automation int64, title string) string {
	return fmt.Sprintf(`{"automation_id": %d, "new_folder_title": %q, "reason": "a folder of its own"}`, automation, title)
}

// TestFolder02_RouteToolWritesNothing: proposing a route, to an existing
// folder or a new one, leaves the routes, the folders and the revision as
// they were; the only write is one pending agent_actions row.
func TestFolder02_RouteToolWritesNothing(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	release := f.folder(t, "Release")
	rev, routes, folders := f.revision(t), f.routes(t), f.folderCount(t)

	for _, args := range []string{routeTo(1, release), routeNew(1, "Digests")} {
		id := f.mustPropose(t, args)
		row := f.action(t, id)
		assert.Equal(t, routeToolName, row.Tool)
		assert.Equal(t, "pending", row.Status)
		assert.Equal(t, tools.SurfaceInboxTuning, row.Surface)
	}
	assert.Equal(t, rev, f.revision(t), "the revision is unchanged")
	assert.Equal(t, routes, f.routes(t), "no route written")
	assert.Equal(t, folders, f.folderCount(t), "no folder created")
	var n int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE status = 'pending'`).Scan(&n))
	assert.Equal(t, 2, n)
}

// TestFolder02_RouteRunsOnlyOnApprove: a pending, a rejected and a failed
// row never route through the apply path — the failed one not even when
// the revision it carries is current again (a retry would re-run a
// proposal the owner saw against another menu); only an approved row
// routes. agent_actions has no expired status.
func TestFolder02_RouteRunsOnlyOnApprove(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	release := f.folder(t, "Release")
	rev := f.revision(t)

	t.Run("pending", func(t *testing.T) {
		id := f.mustPropose(t, routeTo(1, release))
		_, err := f.reg.Apply(ctx, id)
		require.ErrorIs(t, err, tools.ErrBadTransition)
		assert.Equal(t, "pending", f.action(t, id).Status)
		assert.Empty(t, f.routes(t))
		assert.Equal(t, rev, f.revision(t))
	})
	t.Run("rejected", func(t *testing.T) {
		id := f.mustPropose(t, routeTo(1, release))
		ok, err := f.reg.Reject(id)
		require.NoError(t, err)
		require.True(t, ok)
		_, err = f.reg.Apply(ctx, id)
		require.ErrorIs(t, err, tools.ErrBadTransition)
		assert.Equal(t, "rejected", f.action(t, id).Status)
		assert.Empty(t, f.routes(t))
		assert.Equal(t, rev, f.revision(t))
	})
	t.Run("failed", func(t *testing.T) {
		id := f.mustPropose(t, routeTo(1, release))
		f.setRevision(t, rev+1)
		row := f.approveApply(t, id)
		require.Equal(t, "failed", row.Status)
		first := row.Error
		wantConflict := fmt.Sprintf("%s (revision %d, you had %d)", conflictCopy, rev+1, rev)
		assert.Contains(t, first, wantConflict)
		// The menu is back at the proposal's revision: only the refusal
		// of a retry keeps the failed row from routing now. Pressed twice,
		// Apply refuses before its claim and the row keeps its own failure.
		f.setRevision(t, rev)
		for range 2 {
			_, err := f.reg.Apply(ctx, id)
			require.ErrorIs(t, err, tools.ErrBadTransition)
		}
		row = f.action(t, id)
		assert.Equal(t, "failed", row.Status)
		assert.Equal(t, first, row.Error)
		assert.Equal(t, wantConflict, row.Error)
		assert.Empty(t, f.routes(t))
		assert.Equal(t, rev, f.revision(t))
	})
	t.Run("approved", func(t *testing.T) {
		id := f.mustPropose(t, routeTo(1, release))
		row := f.approveApply(t, id)
		require.Equal(t, "applied", row.Status, row.Error)
		assert.Equal(t, map[int64]int64{1: release}, f.routes(t))
		assert.Equal(t, rev+1, f.revision(t))
	})
}

// TestFolder02_ApprovedRouteRunsInProcess: the approved row routes through
// inboxfolders.Store.Route in the applying process with the revision the
// proposal stored. No `watchtower` subprocess runs: PATH holds no binary,
// and every agent marker is set, under which the `inbox folders route` CLI
// would refuse — yet the route lands and the revision moves by one.
func TestFolder02_ApprovedRouteRunsInProcess(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	release := f.folder(t, "Release")
	rev := f.revision(t)

	t.Setenv("PATH", t.TempDir())
	// The markers of cmd/actions.go's agentEnvMarkers (~line 486), under
	// which `inbox folders route` refuses; cmd is not importable here.
	for _, marker := range []string{"CLAUDECODE", "CODEX_THREAD_ID", "CODEX_SANDBOX", "COPILOT_CLI",
		"OPENCODE_SESSION_ID", tools.TerminalSessionEnv, "WATCHTOWER_AUTOMATION_RUN_ID"} {
		t.Setenv(marker, "1")
	}
	id := f.mustPropose(t, routeTo(1, release))
	assert.EqualValues(t, rev, f.storedArgs(t, id)["expect_revision"], "the proposal pins the revision it read")

	row := f.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, map[int64]int64{1: release}, f.routes(t))
	assert.Equal(t, rev+1, f.revision(t), "one compare-and-set write")
	var res map[string]any
	require.NoError(t, json.Unmarshal([]byte(row.ResultJSON), &res))
	assert.EqualValues(t, rev+1, res["revision"])
	assert.EqualValues(t, release, res["folder_id"])
	assert.Equal(t, false, res["created"])
}

// TestInboxRouteAction_StaleRevision: proposed at revision 3, the menu at 4
// when the owner approves: the action fails with the conflict copy and no
// route changes.
func TestInboxRouteAction_StaleRevision(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	release := f.folder(t, "Release")
	f.setRevision(t, 3)
	id := f.mustPropose(t, routeTo(1, release))
	assert.EqualValues(t, 3, f.storedArgs(t, id)["expect_revision"])

	f.setRevision(t, 4)
	row := f.approveApply(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, conflictCopy+" (revision 4, you had 3)", row.Error)
	assert.Empty(t, f.routes(t))
	assert.EqualValues(t, 4, f.revision(t))
}

// TestInboxRouteAction_PastCardsCountedAndExplicitStay: past_cards counts
// the automation's open Inbox cards without an explicit folder; after the
// route those follow it and the card a recipe placed explicitly stays.
func TestInboxRouteAction_PastCardsCountedAndExplicitStay(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	f.automation(t, 2, "other", "Other")
	release := f.folder(t, "Release")
	pinned := f.folder(t, "Pinned")
	for range 6 {
		f.output(t, 1, "inbox", day, press{read: true})
	}
	f.output(t, 1, "inbox", day, press{done: true})      // closed: not a card that moves in view
	f.output(t, 1, "inbox", day, press{dismissed: true}) // closed
	f.output(t, 1, "report", day, press{})               // not an Inbox card
	f.output(t, 2, "inbox", day, press{})                // another automation's
	f.output(t, 1, "inbox", day, press{})
	var explicit int64
	require.NoError(t, f.d.QueryRow(`SELECT MAX(id) FROM automation_outputs`).Scan(&explicit))
	f.exec(t, `UPDATE automation_outputs SET folder_id = ? WHERE id = ?`, pinned, explicit)

	id := f.mustPropose(t, routeTo(1, release))
	args := f.storedArgs(t, id)
	assert.EqualValues(t, 6, args["past_cards"])
	assert.Equal(t, "Standup digest", args["automation_name"])
	assert.Equal(t, "Release", args["folder_title"])

	row := f.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	var inRelease int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM inbox_artifact_folders v JOIN automation_outputs o ON o.id = v.output_id
		WHERE o.automation_id = 1 AND v.folder_id = ? AND o.done_at IS NULL AND o.dismissed_at IS NULL`, release).Scan(&inRelease))
	assert.Equal(t, 6, inRelease)
	var explicitFolder int64
	require.NoError(t, f.d.QueryRow(`SELECT folder_id FROM inbox_artifact_folders WHERE output_id = ?`, explicit).Scan(&explicitFolder))
	assert.Equal(t, pinned, explicitFolder, "the explicitly placed card keeps its folder")
}

// TestInboxRoute_TrustCannotBeExecute: the tool is AlwaysAsk, a write, on
// the inbox_tuning surface only; execute trust is refused.
func TestInboxRoute_TrustCannotBeExecute(t *testing.T) {
	f := newRouteFixture(t)
	tl, ok := f.reg.Get(routeToolName)
	require.True(t, ok)
	assert.Equal(t, tools.AccessWrite, tl.Access)
	assert.True(t, tl.AlwaysAsk)
	assert.True(t, tl.NoRetry, "a failed route card offers no Retry")
	assert.False(t, tl.External)
	assert.Equal(t, []string{tools.SurfaceInboxTuning}, tl.Surfaces)
	require.ErrorIs(t, f.reg.SetTrust(routeToolName, tools.SurfaceInboxTuning, tools.TrustExecute), tools.ErrAlwaysAsk)
	require.ErrorIs(t, f.reg.SetTrust(routeToolName, "main", tools.TrustExecute), tools.ErrAlwaysAsk)
}

// TestInboxRouteAction_FolderDeleted: the folder was deleted between the
// proposal and the Approve: the action fails naming the folder, and the
// automation gets no route.
func TestInboxRouteAction_FolderDeleted(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	release := f.folder(t, "Release")
	id := f.mustPropose(t, routeTo(1, release))
	_, _, err := inboxfolders.NewStore(f.d).Delete(context.Background(), release, f.revision(t))
	require.NoError(t, err)
	rev := f.revision(t)

	row := f.approveApply(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, `the folder “Release” was deleted after this route was proposed; nothing was routed`, row.Error)
	assert.Empty(t, f.routes(t))
	assert.Equal(t, rev, f.revision(t))
}

// TestInboxRouteAction_AutomationDeleted: the automation was deleted (its
// row gone; a deletion does not move the revision) before the Approve.
func TestInboxRouteAction_AutomationDeleted(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	release := f.folder(t, "Release")
	id := f.mustPropose(t, routeTo(1, release))
	f.exec(t, `DELETE FROM automations WHERE id = 1`)
	rev := f.revision(t)

	row := f.approveApply(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, `the automation “Standup digest” was deleted after this route was proposed; nothing was routed`, row.Error)
	assert.Empty(t, f.routes(t))
	assert.Equal(t, rev, f.revision(t))
}

// TestInboxRouteAction_NewFolderUnderRevision: new_folder_title creates the
// folder in the route's own compare-and-set write; at a stale revision no
// folder is created.
func TestInboxRouteAction_NewFolderUnderRevision(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	f.automation(t, 2, "pr-watch", "PR watch")
	rev := f.revision(t)

	id := f.mustPropose(t, routeNew(1, "  Digests "))
	args := f.storedArgs(t, id)
	assert.Equal(t, "Digests", args["new_folder_title"], "the title is cleaned when proposed")
	assert.Equal(t, "Digests", args["folder_title"])
	row := f.approveApply(t, id)
	require.Equal(t, "applied", row.Status, row.Error)
	assert.Equal(t, rev+1, f.revision(t), "folder and route are one write")
	var digests int64
	require.NoError(t, f.d.QueryRow(`SELECT id FROM inbox_folders WHERE title = 'Digests'`).Scan(&digests))
	assert.Equal(t, map[int64]int64{1: digests}, f.routes(t))

	folders := f.folderCount(t)
	id = f.mustPropose(t, routeNew(2, "Later"))
	f.folder(t, "Elsewhere")
	folders++
	row = f.approveApply(t, id)
	assert.Equal(t, "failed", row.Status)
	assert.Contains(t, row.Error, conflictCopy)
	assert.Equal(t, folders, f.folderCount(t), "no folder Later")
	assert.Equal(t, map[int64]int64{1: digests}, f.routes(t))
}

// TestInboxRoute_ProposalRefusals: a call the route could never apply is
// refused when proposed, with a message for the model, and writes no row.
func TestInboxRoute_ProposalRefusals(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	f.automation(t, 3, "approvals", "Needs approval")
	f.exec(t, `UPDATE automations SET origin = 'builtin', builtin_id = 'needs-approval' WHERE id = 3`)
	release := f.folder(t, "Release")
	approvals := f.approvalsFolder(t)
	routed := f.mustPropose(t, routeTo(1, release))
	f.approveApply(t, routed)

	for _, c := range []struct{ name, args, want string }{
		{"both targets", fmt.Sprintf(`{"automation_id": 1, "folder_id": %d, "new_folder_title": "X", "reason": "r"}`, release),
			"either folder_id or new_folder_title"},
		{"no target", `{"automation_id": 1, "reason": "r"}`, "either folder_id or new_folder_title"},
		{"unknown automation", routeTo(99, release), "no automation 99"},
		{"unknown folder", routeTo(1, 999), "no folder 999"},
		{"needs approval", routeTo(1, approvals), "Needs approval holds only its own approvals"},
		{"already there", routeTo(1, release), "already goes to “Release”"},
		{"needs approval built-in", routeTo(3, release), "Needs approval's automation stays in Needs approval"},
		{"bad title", routeNew(1, "a\nb"), "a folder title is 1 to"},
		{"title taken", routeNew(1, "release"), "a folder named “Release” already exists"},
		{"pinned fields", fmt.Sprintf(`{"automation_id": 1, "folder_id": %d, "expect_revision": 99, "reason": "r"}`, release),
			"expect_revision"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var before int
			require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&before))
			_, err := f.propose(t, c.args)
			var ve *tools.ValidationError
			require.ErrorAs(t, err, &ve)
			assert.Contains(t, err.Error(), c.want)
			var after int
			require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&after))
			assert.Equal(t, before, after, "no row written")
		})
	}
}

// TestInboxRoute_NotOnOtherSurfaces: the main chat cannot propose a route.
func TestInboxRoute_NotOnOtherSurfaces(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	release := f.folder(t, "Release")
	_, err := f.reg.Propose(context.Background(), routeToolName, json.RawMessage(routeTo(1, release)),
		tools.Binding{Surface: "main", ConversationID: 1})
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "not available on the main surface")
}

func (f *fixture) rootFolder(t *testing.T) int64 {
	t.Helper()
	var id int64
	require.NoError(t, f.d.QueryRow(`SELECT id FROM inbox_folders WHERE kind = 'root'`).Scan(&id))
	return id
}

// TestInboxRoute_EffectiveFolderRefused: an automation without a route row
// already lands in the root, so a route to the root is refused; once routed
// elsewhere the root is a real move, and its route folder is refused.
func TestInboxRoute_EffectiveFolderRefused(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	root := f.rootFolder(t)
	release := f.folder(t, "Release")

	_, err := f.propose(t, routeTo(1, root))
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "already goes to “Inbox”")

	f.approveApply(t, f.mustPropose(t, routeTo(1, release)))
	_, err = f.propose(t, routeTo(1, release))
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "already goes to “Release”")
	id := f.mustPropose(t, routeTo(1, root))
	assert.Equal(t, []any{"Inbox"}, f.storedArgs(t, id)["folder_path"])
}

// TestInboxRoute_PinsFolderPath: two folders of one title read apart on the
// card: the stored path names each one's parents below the root.
func TestInboxRoute_PinsFolderPath(t *testing.T) {
	ctx := context.Background()
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	store := inboxfolders.NewStore(f.d)
	work := f.folder(t, "Work")
	_, nested, err := store.Create(ctx, inboxfolders.CreateRequest{Title: "Release", ParentID: &work, ExpectRevision: f.revision(t)})
	require.NoError(t, err)
	top := f.folder(t, "Release")

	args := f.storedArgs(t, f.mustPropose(t, routeTo(1, nested.ID)))
	assert.Equal(t, []any{"Work", "Release"}, args["folder_path"])
	assert.Equal(t, "Release", args["folder_title"])
	args = f.storedArgs(t, f.mustPropose(t, routeTo(1, top)))
	assert.Equal(t, []any{"Release"}, args["folder_path"])
	args = f.storedArgs(t, f.mustPropose(t, routeNew(1, "Digests")))
	assert.Equal(t, []any{"Digests"}, args["folder_path"])
}

// TestInboxRoute_NewFolderAtTheCapRefused: at MaxOwnerFolders owner folders
// a new_folder_title proposal is refused when proposed, writing no row; a
// route to an existing folder still proposes.
func TestInboxRoute_NewFolderAtTheCapRefused(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	var last int64
	for i := range inboxfolders.MaxOwnerFolders {
		last = f.folder(t, fmt.Sprintf("Folder %d", i))
	}
	_, err := f.propose(t, routeNew(1, "One more"))
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "the Inbox holds at most 100 folders")
	var n int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM agent_actions`).Scan(&n))
	assert.Zero(t, n)
	f.mustPropose(t, routeTo(1, last))
}

func (f *fixture) awaiting(t *testing.T, id int64) bool {
	t.Helper()
	var n int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM agent_actions WHERE id = ? AND `+db.AwaitingOwnerClause(), id).Scan(&n))
	return n == 1
}

// TestInboxRouteAction_FailedRouteIsDismissed: a failed route has no Retry,
// so the owner's Dismiss (inboxfeed.DismissAction, the one rule of inbox.act
// and the hub) stamps dismissed_at and it stops waiting on the owner — off
// the count, the badge and Needs approval (owner-approved 2026-11-30, ask
// #1971); the status and error stay, and a second Dismiss is already. A
// pending or approved route is refused dismiss.
func TestInboxRouteAction_FailedRouteIsDismissed(t *testing.T) {
	f := newRouteFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	release := f.folder(t, "Release")
	id := f.mustPropose(t, routeTo(1, release))
	_, err := inboxfeed.DismissAction(f.d, f.reg, id)
	require.Error(t, err, "a pending route is not dismissed")
	ok, err := f.reg.Approve(context.Background(), id, nil)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = inboxfeed.DismissAction(f.d, f.reg, id)
	require.Error(t, err, "an approved route is not dismissed")
	assert.Empty(t, f.action(t, id).DismissedAt)

	f.setRevision(t, f.revision(t)+1)
	row, err := f.reg.Apply(context.Background(), id)
	require.NoError(t, err)
	require.Equal(t, "failed", row.Status)
	failure := row.Error
	require.True(t, f.awaiting(t, id), "a failed route waits on the owner")

	_, err = inboxfeed.DismissAction(f.d, f.reg, id)
	require.NoError(t, err)
	row = f.action(t, id)
	assert.NotEmpty(t, row.DismissedAt)
	assert.Equal(t, "failed", row.Status)
	assert.Equal(t, failure, row.Error)
	assert.False(t, f.awaiting(t, id), "a dismissed failed route no longer waits on the owner (ask #1971)")
	feed, err := inboxfeed.Build(context.Background(), f.d, inboxfeed.Options{Now: testNow})
	require.NoError(t, err)
	for _, fo := range feed.Folders {
		assert.Zero(t, fo.Waiting, "folder %s still waits on the dismissed route", fo.Slug)
	}
	for _, c := range feed.Cards {
		assert.NotEqual(t, fmt.Sprintf("a%d", id), c.ID, "the dismissed route is not drawn")
	}
	res, err := inboxfeed.DismissAction(f.d, f.reg, id)
	require.NoError(t, err)
	assert.True(t, res.Already)
}

// Two Dismisses of one failed route at once: exactly one stamps it, the
// other answers already (never two fresh dismisses).
func TestInboxRouteAction_ConcurrentDismissesAnswerAlreadyOnce(t *testing.T) {
	f := newRouteFixture(t)
	release := f.folder(t, "Release")
	const rows, racers = 8, 6
	var ids []int64
	for i := int64(1); i <= rows; i++ {
		f.automation(t, i, fmt.Sprintf("auto-%d", i), fmt.Sprintf("Automation %d", i))
		id := f.mustPropose(t, routeTo(i, release))
		ok, err := f.reg.Approve(context.Background(), id, nil)
		require.NoError(t, err)
		require.True(t, ok)
		ids = append(ids, id)
	}
	f.setRevision(t, f.revision(t)+1)
	for _, id := range ids {
		row, err := f.reg.Apply(context.Background(), id)
		require.NoError(t, err)
		require.Equal(t, "failed", row.Status)
	}
	for _, id := range ids {
		var wg sync.WaitGroup
		results := make([]api.ActResult, racers)
		errs := make([]error, racers)
		start := make(chan struct{})
		for i := range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				results[i], errs[i] = inboxfeed.DismissAction(f.d, f.reg, id)
			}()
		}
		close(start)
		wg.Wait()
		fresh := 0
		for i := range racers {
			require.NoError(t, errs[i])
			if !results[i].Already {
				fresh++
			}
		}
		assert.Equal(t, 1, fresh, "action %d: one dismiss stamps it, the rest answer already", id)
	}
}

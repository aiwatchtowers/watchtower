package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const pushTestText = "---\r\nname: Acme digest\r\n---\r\nПривет 🚀\r\n"

// seenHash is the owner's look at a row seedAutomationRow made with approval.
func seenHash(approval string) AutomationSeen {
	return AutomationSeen{ApprovalHash: approval, ContentHash: "c-" + approval}
}

// pushRecipe indexes a workbench recipe the way the indexer does.
func pushRecipe(t *testing.T, d *DB, wb int64, slug, text, approval, content string) *Automation {
	t.Helper()
	id, err := d.UpsertAutomationIndex(Automation{
		Slug: slug, Scope: "workbench", ProjectID: wb, Path: "/acme/repo/.watchtower/automations/" + slug + ".md",
		Name: slug, TriggerKind: "manual", RecipeText: text, ContentHash: content, ApprovalHash: approval,
	})
	require.NoError(t, err)
	return mustGetAutomation(t, d, id)
}

func confirmPush(t *testing.T, d *DB, a *Automation, savedHere bool, now time.Time) {
	t.Helper()
	require.NoError(t, d.ConfirmAutomation(a.ID, AutomationSeen{
		ApprovalHash: a.ApprovalHash, ContentHash: a.ContentHash, SavedHere: savedHere,
	}, now))
}

func mustGetPush(t *testing.T, d *DB, path string) *AutomationPush {
	t.Helper()
	p, err := d.GetAutomationPush(path)
	require.NoError(t, err)
	return p
}

func TestConfirm_EnqueuesPushInOneTransaction(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := pushRecipe(t, d, wb, "digest", pushTestText, "h1", "c1")
	confirmPush(t, d, a, true, runTestNow)

	p := mustGetPush(t, d, a.Path)
	assert.Equal(t, AutomationPush{
		Path: a.Path, WorkbenchID: wb, Op: PushOpWrite, RecipeText: pushTestText, State: PushPending,
		SavedHere: true, Generation: 1, QueuedAt: runTestNow, UpdatedAt: runTestNow,
	}, *p)

	_, err := d.Exec(`CREATE TRIGGER refuse_push BEFORE INSERT ON automation_pushes
		BEGIN SELECT RAISE(ABORT, 'no room'); END`)
	require.NoError(t, err)
	b := pushRecipe(t, d, wb, "other", "x", "h2", "c2")
	err = d.ConfirmAutomation(b.ID, AutomationSeen{ApprovalHash: "h2", ContentHash: "c2"}, runTestNow)
	require.ErrorContains(t, err, "no room")
	got := mustGetAutomation(t, d, b.ID)
	assert.Empty(t, got.ConfirmedHash, "the confirmation goes with its push, or not at all")
	assert.Nil(t, got.LastScheduledFor)
}

func TestConfirm_RefusesAnotherContentHash(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	pushRecipe(t, d, wb, "digest", "description: old", "h1", "c1")
	a := pushRecipe(t, d, wb, "digest", "description: new", "h1", "c2")

	for _, content := range []string{"c1", ""} {
		err := d.ConfirmAutomation(a.ID, AutomationSeen{ApprovalHash: "h1", ContentHash: content, SavedHere: true}, runTestNow)
		require.ErrorIs(t, err, ErrHashMismatch, "content hash %q", content)
		assert.Empty(t, mustGetAutomation(t, d, a.ID).ConfirmedHash)
		_, err = d.GetAutomationPush(a.Path)
		require.ErrorIs(t, err, ErrAutomationPushNotFound)
	}
}

func TestConfirm_PersonalEnqueuesNothing(t *testing.T) {
	d := openTestDB(t)
	id := seedAutomationRow(t, d, "digest", "/acme/automations/digest.md", "h1")
	require.NoError(t, d.ConfirmAutomation(id, AutomationSeen{ApprovalHash: "h1", ContentHash: "c-h1", SavedHere: true}, runTestNow))

	builtin := seedAutomationRow(t, d, "tracks", "/acme/automations/.builtin/tracks.md", "h2")
	_, err := d.Exec(`UPDATE automations SET origin = 'builtin', builtin_id = 'tracks', overridden = 1 WHERE id = ?`, builtin)
	require.NoError(t, err)
	require.NoError(t, d.ConfirmAutomation(builtin, AutomationSeen{ApprovalHash: "h2", ContentHash: "c-h2", SavedHere: true}, runTestNow))

	require.NoError(t, d.EnqueueAutomationPushes([]int64{id, builtin}, runTestNow))
	assert.Equal(t, 0, countAutomationTableRows(t, d, "automation_pushes"))
}

func TestConfirm_SameTextKeepsSavedHere(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := pushRecipe(t, d, wb, "digest", "one", "h1", "c1")
	confirmPush(t, d, a, true, runTestNow)
	confirmPush(t, d, a, false, runTestNow)
	p := mustGetPush(t, d, a.Path)
	assert.True(t, p.SavedHere, "a bare confirm of the saved text")
	assert.Equal(t, int64(2), p.Generation)

	a = pushRecipe(t, d, wb, "digest", "two", "h2", "c2")
	confirmPush(t, d, a, false, runTestNow)
	assert.False(t, mustGetPush(t, d, a.Path).SavedHere, "a bare confirm of another text")

	require.NoError(t, d.DeleteIdleAutomation(a.ID, runTestNow))
	require.True(t, mustGetPush(t, d, a.Path).SavedHere)
	a = pushRecipe(t, d, wb, "digest", "two", "h2", "c2")
	confirmPush(t, d, a, false, runTestNow)
	p = mustGetPush(t, d, a.Path)
	assert.Equal(t, PushOpWrite, p.Op)
	assert.False(t, p.SavedHere, "a bare confirm after a deletion of the same text")
}

func TestDeleteIdle_EnqueuesDelete(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := pushRecipe(t, d, wb, "digest", pushTestText, "h1", "c1")
	run, _ := mustEnqueueAutomationRun(t, d, EnqueueRequest{AutomationID: a.ID, Trigger: TriggerManual})
	mustClaimAutomationRun(t, d, run)

	require.ErrorIs(t, d.DeleteIdleAutomation(a.ID, runTestNow), ErrAutomationActive)
	assert.Equal(t, 0, countAutomationTableRows(t, d, "automation_pushes"), "a refused delete enqueues nothing")

	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunFailed, ErrorKind: ErrKindInterrupted}, nil)
	later := runTestNow.Add(time.Minute)
	require.NoError(t, d.DeleteIdleAutomation(a.ID, later))
	p := mustGetPush(t, d, a.Path)
	assert.Equal(t, AutomationPush{
		Path: a.Path, WorkbenchID: wb, Op: PushOpDelete, RecipeText: pushTestText, State: PushPending,
		SavedHere: true, Generation: 1, QueuedAt: later, UpdatedAt: later,
	}, *p)

	personal := seedAutomationRow(t, d, "mine", "/acme/automations/mine.md", "h2")
	require.NoError(t, d.DeleteIdleAutomation(personal, later))
	assert.Equal(t, 1, countAutomationTableRows(t, d, "automation_pushes"), "a personal delete enqueues nothing")
}

func TestEnqueue_WinsOverARunningPush(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := pushRecipe(t, d, wb, "digest", "one", "h1", "c1")
	confirmPush(t, d, a, true, runTestNow)
	next := runTestNow.Add(time.Minute)
	refused := AutomationPushResult{
		State: PushRefusedHook, Detail: "the check said no", Attempts: 3, NextAttemptAt: &next,
		PushedBlob: "blob0", PushedCommit: "commit0", Synced: true,
	}
	ok, err := d.FinishAutomationPush(a.Path, 1, refused, runTestNow)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.MarkAutomationPushNotified(a.Path, 1, next))
	read := mustGetPush(t, d, a.Path)
	require.Equal(t, &next, read.NotifiedAt)
	require.Equal(t, &next, read.NextAttemptAt)
	require.Equal(t, 3, read.Attempts)
	require.True(t, read.Synced)

	later := runTestNow.Add(time.Hour)
	require.NoError(t, d.EnqueueAutomationPushes([]int64{a.ID}, later))
	queued := AutomationPush{
		Path: a.Path, WorkbenchID: wb, Op: PushOpWrite, RecipeText: "one", State: PushPending, SavedHere: true,
		Generation: 2, PushedBlob: "blob0", PushedCommit: "commit0", QueuedAt: later, UpdatedAt: later,
	}
	assert.Equal(t, queued, *mustGetPush(t, d, a.Path))

	ok, err = d.FinishAutomationPush(a.Path, read.Generation, AutomationPushResult{State: PushPushed, PushedBlob: "blob1"}, later)
	require.NoError(t, err)
	assert.False(t, ok, "the newer save wins")
	require.NoError(t, d.MarkAutomationPushNotified(a.Path, read.Generation, later))
	assert.Equal(t, queued, *mustGetPush(t, d, a.Path), "an older push's result and notice change nothing")

	require.NoError(t, d.RecordPushedBlob(a.Path, "blob1", "commit1"))
	queued.PushedBlob, queued.PushedCommit = "blob1", "commit1"
	assert.Equal(t, queued, *mustGetPush(t, d, a.Path))
	require.ErrorIs(t, d.RecordPushedBlob("/acme/none.md", "b", "c"), ErrAutomationPushNotFound)
}

func TestEnqueue_TakesOnlyConfirmedText(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	fresh := pushRecipe(t, d, wb, "fresh", "never confirmed", "h1", "c1")
	require.NoError(t, d.EnqueueAutomationPushes([]int64{fresh.ID, fresh.ID + 100}, runTestNow))
	list, err := d.ListAutomationPushes()
	require.NoError(t, err)
	assert.Empty(t, list)
}

func TestAutomationPush_FinishWritesEveryField(t *testing.T) {
	d := openTestDB(t)
	a := pushRecipe(t, d, newTestWorkbench(t, d), "digest", "one", "h1", "c1")
	confirmPush(t, d, a, true, runTestNow)
	require.NoError(t, d.MarkAutomationPushNotified(a.Path, 1, runTestNow))

	finish := func(r AutomationPushResult) *AutomationPush {
		t.Helper()
		ok, err := d.FinishAutomationPush(a.Path, 1, r, runTestNow)
		require.NoError(t, err)
		require.True(t, ok)
		return mustGetPush(t, d, a.Path)
	}
	p := finish(AutomationPushResult{State: PushRefusedSetup, Detail: "x", Attempts: 1, NextAttemptAt: &runTestNow, KeepNotified: true})
	assert.NotNil(t, p.NotifiedAt)
	p = finish(AutomationPushResult{State: PushPushed, PushedBlob: "b", PushedCommit: "c"})
	assert.Equal(t, AutomationPush{
		Path: a.Path, WorkbenchID: p.WorkbenchID, Op: PushOpWrite, RecipeText: "one", State: PushPushed, SavedHere: true,
		Generation: 1, PushedBlob: "b", PushedCommit: "c", QueuedAt: runTestNow, UpdatedAt: runTestNow,
	}, *p)

	ok, err := d.FinishAutomationPush("/acme/none.md", 1, AutomationPushResult{State: PushPushed}, runTestNow)
	require.NoError(t, err)
	assert.False(t, ok, "a row that is gone takes no result")
}

func TestAutomationPush_ResolveWritesTheOwnersChoice(t *testing.T) {
	d := openTestDB(t)
	a := pushRecipe(t, d, newTestWorkbench(t, d), "digest", "one", "h1", "c1")
	require.NoError(t, d.DeleteIdleAutomation(a.ID, runTestNow))
	p := *mustGetPush(t, d, a.Path)
	stale := p
	later := runTestNow.Add(time.Hour)
	p.Op, p.RecipeText, p.State, p.SavedHere, p.Synced = PushOpWrite, "main's", PushConflict, false, true
	p.PushedBlob, p.PushedCommit, p.Detail, p.Attempts = "b", "c", "d", 2
	p.NextAttemptAt, p.NotifiedAt = &later, &later
	require.NoError(t, d.ResolveAutomationPush(p, later))
	p.Generation, p.UpdatedAt = 2, later
	assert.Equal(t, p, *mustGetPush(t, d, a.Path))

	require.ErrorIs(t, d.ResolveAutomationPush(stale, later), ErrAutomationPushChanged, "a save since the read wins")
	assert.Equal(t, p, *mustGetPush(t, d, a.Path))
	stale.Path = "/acme/none.md"
	require.ErrorIs(t, d.ResolveAutomationPush(stale, later), ErrAutomationPushNotFound)
}

func TestAutomationPush_ListOrder(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	for _, r := range []struct {
		slug string
		at   time.Time
	}{{"c", runTestNow}, {"b", runTestNow}, {"a", runTestNow.Add(time.Second)}} {
		confirmPush(t, d, pushRecipe(t, d, wb, r.slug, r.slug, "h-"+r.slug, "c-"+r.slug), true, r.at)
	}
	list, err := d.ListAutomationPushes()
	require.NoError(t, err)
	var texts []string
	for _, p := range list {
		texts = append(texts, p.RecipeText)
	}
	assert.Equal(t, []string{"b", "c", "a"}, texts)
}

func TestAutomationPush_WorkbenchDeleteCascades(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := pushRecipe(t, d, wb, "digest", "one", "h1", "c1")
	require.NoError(t, d.DeleteIdleAutomation(a.ID, runTestNow))
	require.Equal(t, 1, countAutomationTableRows(t, d, "automation_pushes"))
	require.NoError(t, d.DeleteWorkbench(wb))
	assert.Equal(t, 0, countAutomationTableRows(t, d, "automation_pushes"))
}

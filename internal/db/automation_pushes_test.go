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
	}, NoPushBase, now))
}

func mustEnqueuePushes(t *testing.T, d *DB, ids []int64, now time.Time) []int64 {
	t.Helper()
	queued, err := d.EnqueueAutomationPushes(ids, NoPushBase, now)
	require.NoError(t, err)
	return queued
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
	err = d.ConfirmAutomation(b.ID, AutomationSeen{ApprovalHash: "h2", ContentHash: "c2"}, NoPushBase, runTestNow)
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
		err := d.ConfirmAutomation(a.ID, AutomationSeen{ApprovalHash: "h1", ContentHash: content, SavedHere: true}, NoPushBase, runTestNow)
		require.ErrorIs(t, err, ErrHashMismatch, "content hash %q", content)
		assert.Empty(t, mustGetAutomation(t, d, a.ID).ConfirmedHash)
		_, err = d.GetAutomationPush(a.Path)
		require.ErrorIs(t, err, ErrAutomationPushNotFound)
	}
}

func TestConfirm_PersonalEnqueuesNothing(t *testing.T) {
	d := openTestDB(t)
	id := seedAutomationRow(t, d, "digest", "/acme/automations/digest.md", "h1")
	require.NoError(t, d.ConfirmAutomation(id, AutomationSeen{ApprovalHash: "h1", ContentHash: "c-h1", SavedHere: true}, NoPushBase, runTestNow))

	builtin := seedAutomationRow(t, d, "tracks", "/acme/automations/.builtin/tracks.md", "h2")
	_, err := d.Exec(`UPDATE automations SET origin = 'builtin', builtin_id = 'tracks', overridden = 1 WHERE id = ?`, builtin)
	require.NoError(t, err)
	require.NoError(t, d.ConfirmAutomation(builtin, AutomationSeen{ApprovalHash: "h2", ContentHash: "c-h2", SavedHere: true}, NoPushBase, runTestNow))

	mustEnqueuePushes(t, d, []int64{id, builtin}, runTestNow)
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

	_, err := d.Exec(`UPDATE automation_pushes SET main_exact = 1`)
	require.NoError(t, err)
	require.NoError(t, d.DeleteIdleAutomation(a.ID, NoPushBase, runTestNow))
	require.True(t, mustGetPush(t, d, a.Path).SavedHere)
	assert.False(t, mustGetPush(t, d, a.Path).MainExact, "a deletion is a new decision")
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

	require.ErrorIs(t, d.DeleteIdleAutomation(a.ID, NoPushBase, runTestNow), ErrAutomationActive)
	assert.Equal(t, 0, countAutomationTableRows(t, d, "automation_pushes"), "a refused delete enqueues nothing")

	mustFinishAutomationRun(t, d, run, RunFinish{Status: RunFailed, ErrorKind: ErrKindInterrupted}, nil)
	later := runTestNow.Add(time.Minute)
	require.NoError(t, d.DeleteIdleAutomation(a.ID, NoPushBase, later))
	p := mustGetPush(t, d, a.Path)
	assert.Equal(t, AutomationPush{
		Path: a.Path, WorkbenchID: wb, Op: PushOpDelete, RecipeText: pushTestText, State: PushPending,
		SavedHere: true, Generation: 1, QueuedAt: later, UpdatedAt: later,
	}, *p)

	personal := seedAutomationRow(t, d, "mine", "/acme/automations/mine.md", "h2")
	require.NoError(t, d.DeleteIdleAutomation(personal, NoPushBase, later))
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
	ok, err := d.FinishAutomationPush(*mustGetPush(t, d, a.Path), refused, runTestNow)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, d.MarkAutomationPushNotified(*mustGetPush(t, d, a.Path), next))
	read := mustGetPush(t, d, a.Path)
	require.Equal(t, &next, read.NotifiedAt)
	require.Equal(t, &next, read.NextAttemptAt)
	require.Equal(t, 3, read.Attempts)
	require.True(t, read.Synced)
	_, err = d.Exec(`UPDATE automation_pushes SET main_exact = 1`)
	require.NoError(t, err)

	later := runTestNow.Add(time.Hour)
	mustEnqueuePushes(t, d, []int64{a.ID}, later)
	queued := AutomationPush{
		Path: a.Path, WorkbenchID: wb, Op: PushOpWrite, RecipeText: "one", State: PushPending, SavedHere: true,
		Generation: 2, PushedBlob: "blob0", PushedCommit: "commit0", QueuedAt: later, UpdatedAt: later,
	}
	assert.Equal(t, queued, *mustGetPush(t, d, a.Path))

	ok, err = d.FinishAutomationPush(*read, AutomationPushResult{State: PushPushed, PushedBlob: "blob1"}, later)
	require.NoError(t, err)
	assert.False(t, ok, "the newer save wins")
	require.NoError(t, d.MarkAutomationPushNotified(*read, later))
	assert.Equal(t, queued, *mustGetPush(t, d, a.Path), "an older push's result and notice change nothing")

	require.NoError(t, d.RecordPushedBlob(*read, "blob1", "commit1"))
	queued.PushedBlob, queued.PushedCommit = "blob1", "commit1"
	assert.Equal(t, queued, *mustGetPush(t, d, a.Path))
	require.ErrorIs(t, d.RecordPushedBlob(AutomationPush{Path: "/acme/none.md", WorkbenchID: wb}, "b", "c"), ErrAutomationPushNotFound)
}

func TestEnqueue_TakesOnlyConfirmedText(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	fresh := pushRecipe(t, d, wb, "fresh", "never confirmed", "h1", "c1")
	mustEnqueuePushes(t, d, []int64{fresh.ID, fresh.ID + 100}, runTestNow)
	list, err := d.ListAutomationPushes()
	require.NoError(t, err)
	assert.Empty(t, list)
}

// A row holding another text of a write says the current one was not approved
// in the app (the approval hash leaves some fields out), so it is not queued;
// the answer names only what was written.
func TestEnqueue_SkipsATextTheAppDidNotApprove(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	edited := pushRecipe(t, d, wb, "edited", "approved", "h1", "c1")
	confirmPush(t, d, edited, true, runTestNow)
	edited = pushRecipe(t, d, wb, "edited", "another description", "h1", "c2")
	require.True(t, edited.Confirmed())
	before := *mustGetPush(t, d, edited.Path)

	deleted := pushRecipe(t, d, wb, "deleted", "old", "h2", "c3")
	require.NoError(t, d.DeleteIdleAutomation(deleted.ID, NoPushBase, runTestNow))
	deleted = pushRecipe(t, d, wb, "deleted", "new", "h2", "c4")
	_, err := d.Exec(`UPDATE automations SET confirmed_hash = approval_hash WHERE id = ?`, deleted.ID)
	require.NoError(t, err)

	queued := mustEnqueuePushes(t, d, []int64{edited.ID, deleted.ID, deleted.ID + 100}, runTestNow)
	assert.Equal(t, []int64{deleted.ID}, queued, "a deletion's text is not compared")
	assert.Equal(t, before, *mustGetPush(t, d, edited.Path))
	assert.Equal(t, "new", mustGetPush(t, d, deleted.Path).RecipeText)
}

// Nothing named takes no write lock: a query-only handle refuses one.
func TestEnqueue_NothingNamedStartsNoTransaction(t *testing.T) {
	d := openTestDB(t)
	require.NoError(t, d.SetReadOnly())
	queued, err := d.EnqueueAutomationPushes(nil, NoPushBase, runTestNow)
	require.NoError(t, err)
	assert.Empty(t, queued)
}

func TestAutomationPush_FinishWritesEveryField(t *testing.T) {
	d := openTestDB(t)
	a := pushRecipe(t, d, newTestWorkbench(t, d), "digest", "one", "h1", "c1")
	confirmPush(t, d, a, true, runTestNow)
	read := *mustGetPush(t, d, a.Path)

	finish := func(r AutomationPushResult) *AutomationPush {
		t.Helper()
		ok, err := d.FinishAutomationPush(read, r, runTestNow)
		require.NoError(t, err)
		require.True(t, ok)
		return mustGetPush(t, d, a.Path)
	}
	_, err := d.Exec(`UPDATE automation_pushes SET main_exact = 1`)
	require.NoError(t, err)
	for _, state := range []string{PushPending, PushRefusedRemote, PushConflict} {
		assert.True(t, finish(AutomationPushResult{State: state}).MainExact, "%s keeps the owner's choice", state)
	}
	require.NoError(t, d.MarkAutomationPushNotified(read, runTestNow))
	p := finish(AutomationPushResult{State: PushRefusedSetup, Detail: "x", Attempts: 1, NextAttemptAt: &runTestNow, KeepNotified: true})
	assert.NotNil(t, p.NotifiedAt)
	assert.True(t, p.MainExact)
	p = finish(AutomationPushResult{State: PushPushed, PushedBlob: "b", PushedCommit: "c"})
	assert.Equal(t, AutomationPush{
		Path: a.Path, WorkbenchID: p.WorkbenchID, Op: PushOpWrite, RecipeText: "one", State: PushPushed, SavedHere: true,
		Generation: 1, PushedBlob: "b", PushedCommit: "c", QueuedAt: runTestNow, UpdatedAt: runTestNow,
	}, *p)

	read.Path = "/acme/none.md"
	ok, err := d.FinishAutomationPush(read, AutomationPushResult{State: PushPushed}, runTestNow)
	require.NoError(t, err)
	assert.False(t, ok, "a row that is gone takes no result")
}

func TestAutomationPush_ResolveWritesTheOwnersChoice(t *testing.T) {
	d := openTestDB(t)
	a := pushRecipe(t, d, newTestWorkbench(t, d), "digest", "one", "h1", "c1")
	require.NoError(t, d.DeleteIdleAutomation(a.ID, NoPushBase, runTestNow))
	read := *mustGetPush(t, d, a.Path)
	p := read
	later := runTestNow.Add(time.Hour)
	p.Op, p.RecipeText, p.State, p.SavedHere, p.Synced = PushOpWrite, "main's", PushConflict, false, true
	p.PushedBlob, p.PushedCommit, p.MainExact, p.Detail, p.Attempts = "b", "c", true, "d", 2
	p.NextAttemptAt, p.NotifiedAt = &later, &later
	require.NoError(t, d.ResolveAutomationPush(read, p, later))
	p.Generation, p.UpdatedAt = 2, later
	assert.Equal(t, p, *mustGetPush(t, d, a.Path))

	require.ErrorIs(t, d.ResolveAutomationPush(read, read, later), ErrAutomationPushChanged, "a save since the read wins")
	assert.Equal(t, p, *mustGetPush(t, d, a.Path))
	read.Path = "/acme/none.md"
	require.ErrorIs(t, d.ResolveAutomationPush(read, read, later), ErrAutomationPushNotFound)
}

// A push that ended after the owner's panel read the row keeps the generation,
// so its result is compared too, or the choice would bring the old one back.
func TestAutomationPush_ResolveRefusesAfterAPushEnded(t *testing.T) {
	for name, end := range map[string]func(*DB, AutomationPush) error{
		"finished with a blob": func(d *DB, read AutomationPush) error {
			_, err := d.FinishAutomationPush(read, AutomationPushResult{State: read.State, PushedBlob: "b1", PushedCommit: "c0"}, runTestNow)
			return err
		},
		"finished with a commit": func(d *DB, read AutomationPush) error {
			_, err := d.FinishAutomationPush(read, AutomationPushResult{State: read.State, PushedBlob: "b0", PushedCommit: "c1"}, runTestNow)
			return err
		},
		"finished with a state": func(d *DB, read AutomationPush) error {
			_, err := d.FinishAutomationPush(read, AutomationPushResult{State: PushConflict, PushedBlob: "b0", PushedCommit: "c0"}, runTestNow)
			return err
		},
		"recorded a blob": func(d *DB, read AutomationPush) error { return d.RecordPushedBlob(read, "b1", "c1") },
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			a := pushRecipe(t, d, newTestWorkbench(t, d), "digest", "one", "h1", "c1")
			confirmPush(t, d, a, true, runTestNow)
			require.NoError(t, d.RecordPushedBlob(*mustGetPush(t, d, a.Path), "b0", "c0"))
			read := *mustGetPush(t, d, a.Path)
			require.NoError(t, end(d, read))
			ended := *mustGetPush(t, d, a.Path)

			choice := read
			choice.State, choice.Detail = PushIdle, "the owner's"
			require.ErrorIs(t, d.ResolveAutomationPush(read, choice, runTestNow), ErrAutomationPushChanged)
			assert.Equal(t, ended, *mustGetPush(t, d, a.Path))
		})
	}
}

// The path and the generation of a recreated row can equal the old one's; the
// workbench's id is never used again.
func TestAutomationPush_LateResultMissesARecreatedWorkbench(t *testing.T) {
	d := openTestDB(t)
	folder := t.TempDir()
	add := func() AutomationPush {
		t.Helper()
		wb, err := d.CreateWorkbench("acme", folder)
		require.NoError(t, err)
		a := pushRecipe(t, d, wb, "digest", "one", "h1", "c1")
		confirmPush(t, d, a, true, runTestNow)
		return *mustGetPush(t, d, a.Path)
	}
	old := add()
	require.NoError(t, d.DeleteWorkbench(old.WorkbenchID))
	fresh := add()
	require.Equal(t, old.Path, fresh.Path)
	require.Equal(t, old.Generation, fresh.Generation)
	require.NotEqual(t, old.WorkbenchID, fresh.WorkbenchID)

	late := AutomationPushResult{State: PushPushed, PushedBlob: "b", PushedCommit: "c", Synced: true}
	for name, write := range map[string]func(t *testing.T){
		"finish": func(t *testing.T) {
			ok, err := d.FinishAutomationPush(old, late, runTestNow)
			require.NoError(t, err)
			assert.False(t, ok)
		},
		"record": func(t *testing.T) {
			assert.ErrorIs(t, d.RecordPushedBlob(old, "b", "c"), ErrAutomationPushNotFound)
		},
		"notified": func(t *testing.T) { require.NoError(t, d.MarkAutomationPushNotified(old, runTestNow)) },
		"resolve": func(t *testing.T) {
			assert.ErrorIs(t, d.ResolveAutomationPush(old, old, runTestNow), ErrAutomationPushChanged)
		},
	} {
		t.Run(name, func(t *testing.T) {
			write(t)
			assert.Equal(t, fresh, *mustGetPush(t, d, fresh.Path))
		})
	}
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
	require.NoError(t, d.DeleteIdleAutomation(a.ID, NoPushBase, runTestNow))
	require.Equal(t, 1, countAutomationTableRows(t, d, "automation_pushes"))
	require.NoError(t, d.DeleteWorkbench(wb))
	assert.Equal(t, 0, countAutomationTableRows(t, d, "automation_pushes"))
}

// Every approval carries the commit it was made on, in place of the last one.
func TestEnqueue_StoresTheBase(t *testing.T) {
	d := openTestDB(t)
	wb := newTestWorkbench(t, d)
	a := pushRecipe(t, d, wb, "digest", "one", "h1", "c1")
	base := func() PushBase { t.Helper(); return mustGetPush(t, d, a.Path).BaseCommit }

	require.NoError(t, d.ConfirmAutomation(a.ID, AutomationSeen{ApprovalHash: "h1", ContentHash: "c1"}, "confirmed on", runTestNow))
	assert.Equal(t, PushBase("confirmed on"), base())
	_, err := d.EnqueueAutomationPushes([]int64{a.ID}, "queued on", runTestNow)
	require.NoError(t, err)
	assert.Equal(t, PushBase("queued on"), base())
	read := *mustGetPush(t, d, a.Path)
	require.NoError(t, d.ResolveAutomationPush(read, read, runTestNow))
	assert.Equal(t, PushBase("queued on"), base(), "a choice in a conflict approves no new text")
	require.NoError(t, d.DeleteIdleAutomation(a.ID, NoPushBase, runTestNow))
	assert.Equal(t, NoPushBase, base(), "an unknown base replaces a known one")
}

// A pull and a rescan while the owner looks at the delete dialog.
func TestDeleteShown_RefusesAnotherText(t *testing.T) {
	d := openTestDB(t)
	a := pushRecipe(t, d, newTestWorkbench(t, d), "digest", "theirs", "h2", "c2")
	require.ErrorIs(t, d.DeleteShownAutomation(a.ID, "c1", NoPushBase, runTestNow), ErrHashMismatch)
	assert.Equal(t, 0, countAutomationTableRows(t, d, "automation_pushes"))
	assert.Equal(t, 1, countAutomationTableRows(t, d, "automations"))

	require.NoError(t, d.DeleteShownAutomation(a.ID, "c2", NoPushBase, runTestNow))
	assert.Equal(t, PushOpDelete, mustGetPush(t, d, a.Path).Op)

	personal := seedAutomationRow(t, d, "mine", "/acme/automations/mine.md", "h2")
	require.NoError(t, d.DeleteShownAutomation(personal, "another", NoPushBase, runTestNow), "nobody else writes a personal recipe")
}

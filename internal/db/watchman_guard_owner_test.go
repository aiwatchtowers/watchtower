package db

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ownerStopDB(t *testing.T) *DB {
	t.Helper()
	d := OpenTestDB(t)
	_, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	return d
}

// ownerStop parks a stop of the owner's in session and returns its id.
func ownerStop(t *testing.T, d *DB, session int64, key string, at time.Time, change func(*WatchmanItem)) int64 {
	t.Helper()
	it := WatchmanItem{WorkbenchID: 1, SessionID: session, Question: "main_ref — Bash: x", ParkReason: "main_ref", GuardKey: key, GuardText: "x"}
	if change != nil {
		change(&it)
	}
	require.NoError(t, d.ParkWatchmanGuard(it, at))
	var id int64
	require.NoError(t, d.QueryRow(`SELECT MAX(id) FROM watchman_items`).Scan(&id))
	return id
}

func allowStop(t *testing.T, d *DB, id int64, key string, now time.Time) (settled bool) {
	t.Helper()
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		settled, err = d.AllowGuardStopTx(tx, id, key, now)
		return err
	}))
	return settled
}

func guardItem(t *testing.T, d *DB, id int64) WatchmanItem {
	t.Helper()
	it, err := d.WatchmanItemByID(context.Background(), id)
	require.NoError(t, err)
	return it
}

func TestAllowGuardStop(t *testing.T) {
	d := ownerStopDB(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	first := ownerStop(t, d, 1, "k", now.Add(-time.Minute), nil)
	id := ownerStop(t, d, 1, "k", now, nil)
	other := ownerStop(t, d, 1, "other", now, nil)
	elsewhere := ownerStop(t, d, 2, "k", now, nil)

	assert.False(t, allowStop(t, d, id, "k", now))
	it := guardItem(t, d, id)
	assert.Equal(t, GuardByOwner, it.PassBy)
	assert.Equal(t, now.Add(GuardPassFor), *it.PassUntil)
	assert.Equal(t, "x", it.GuardText, "kept until the pass is used")
	assert.Empty(t, guardItem(t, d, first).GuardText, "the same call's older stop is settled")
	assert.Empty(t, guardItem(t, d, first).PassBy)
	assert.NotEmpty(t, guardItem(t, d, other).GuardText)
	assert.NotEmpty(t, guardItem(t, d, elsewhere).GuardText)

	assert.True(t, allowStop(t, d, id, "k", now), "a second press")
	assert.True(t, allowStop(t, d, first, "k", now), "a press on the settled one")
	for _, want := range []bool{true, false} { // one pass
		state, err := d.TakeGuardPass(1, []string{"k"}, GuardByOwner, now)
		require.NoError(t, err)
		assert.Equal(t, want, state.Passed)
	}
	assert.True(t, allowStop(t, d, id, "k", now.Add(time.Hour)), "used")

	// A pass that ran out unused opens the stop again.
	assert.False(t, allowStop(t, d, other, "other", now))
	assert.False(t, allowStop(t, d, other, "other", now.Add(31*time.Minute)))
}

// A yes is for one run: the pass Watchman gave for the same call before ends with
// it, and the next call is checked anew.
func TestAllowGuardStop_EndsWatchmansPass(t *testing.T) {
	d := ownerStopDB(t)
	wmGuardCheck(t, d, 1, "k1", true, "", wmGuardNow)
	wmGuardCheck(t, d, 1, "k2", true, "", wmGuardNow)
	wmGuardCheck(t, d, 2, "k1", true, "", wmGuardNow)
	require.False(t, allowStop(t, d, ownerStop(t, d, 1, "k1", wmGuardNow, nil), "k1", wmGuardNow))
	later := wmGuardNow.Add(time.Minute)
	assert.True(t, wmTakePass(t, d, 1, GuardByOwner, later, "k1").Passed)
	assert.Equal(t, GuardState{}, wmTakePass(t, d, 1, GuardByWatchman, later, "k1"), "the second run")
	assert.True(t, wmTakePass(t, d, 1, GuardByWatchman, later, "k2").Passed, "another call")
	assert.True(t, wmTakePass(t, d, 2, GuardByWatchman, later, "k1").Passed, "another session")
}

func TestAllowGuardStop_Refuses(t *testing.T) {
	d := ownerStopDB(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	check, _, err := d.QueueGuardCheck(GuardCall{WorkbenchID: 1, SessionID: 1, Key: "c", Text: "x"}, now)
	require.NoError(t, err)
	for name, id := range map[string]int64{
		"no key":         ownerStop(t, d, 1, "", now, nil),
		"no head":        ownerStop(t, d, 1, "m", now, func(it *WatchmanItem) { it.MergePR = &GuardPR{Repo: "acme/x", Number: 48} }),
		"Watchman's own": check,
		"no such item":   999,
	} {
		assert.Error(t, d.WithTx(func(tx *sql.Tx) error {
			_, err := d.AllowGuardStopTx(tx, id, "z", now)
			return err
		}), name)
	}
	var passes int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE pass_by != ''`).Scan(&passes))
	assert.Zero(t, passes)
}

func TestAllowGuardStop_MergeHasItsOwnKey(t *testing.T) {
	d := ownerStopDB(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	merge := func(it *WatchmanItem) { it.MergePR = &GuardPR{Repo: "acme/x", Number: 48, Head: "abc"} }
	id := ownerStop(t, d, 1, "call", now, merge)
	assert.False(t, allowStop(t, d, id, "pinned", now))
	state, err := d.TakeGuardPass(1, []string{"call"}, GuardByOwner, now)
	require.NoError(t, err)
	assert.False(t, state.Passed, "never the stopped command as it stood")
	// It ran out; the same call was stopped again meanwhile: one press settles both.
	later := now.Add(40 * time.Minute)
	again := ownerStop(t, d, 1, "call", later, merge)
	assert.False(t, allowStop(t, d, again, "pinned", later))
	assert.Empty(t, guardItem(t, d, id).GuardText)
}

func TestDenyGuardStop(t *testing.T) {
	d := ownerStopDB(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	deny := func(id int64, at time.Time) (settled bool) {
		require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
			settled, err = d.DenyGuardStopTx(tx, id, at)
			return err
		}))
		return settled
	}
	id := ownerStop(t, d, 1, "k", now, nil)
	twin := ownerStop(t, d, 1, "k", now, nil)
	assert.False(t, deny(id, now))
	assert.Empty(t, guardItem(t, d, twin).GuardText)
	assert.True(t, deny(id, now))
	assert.True(t, allowStop(t, d, twin, "k", now))

	late := ownerStop(t, d, 1, "l", now, nil)
	assert.False(t, allowStop(t, d, late, "l", now))
	assert.True(t, deny(late, now), "the pass is running")
	assert.False(t, deny(late, now.Add(time.Hour)), "it ran out")
	assert.True(t, allowStop(t, d, late, "l", now.Add(2*time.Hour)))
}

func TestTakePushPass(t *testing.T) {
	d := ownerStopDB(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	zero := strings.Repeat("0", 40)
	allowed := GuardPush{Remote: "origin", URLs: []string{"u"}, GitDir: "/r/.git", Refs: []GuardRef{{Ref: "refs/heads/main", Commit: "aa"}, {Ref: "refs/heads/old", Commit: zero}}}
	text, err := allowed.Encode()
	require.NoError(t, err)
	stop := func(allow bool) int64 {
		id := ownerStop(t, d, 1, "k", now, func(it *WatchmanItem) { it.PushRefs = text })
		if allow {
			require.False(t, allowStop(t, d, id, "k", now))
		}
		return id
	}
	take := func(p GuardPush, at time.Time) bool {
		ok, err := d.TakePushPass(p, at)
		require.NoError(t, err)
		return ok
	}
	stop(false)
	assert.False(t, take(allowed, now), "not allowed yet")
	id := stop(true)
	for name, change := range map[string]func(*GuardPush){
		"commit":   func(p *GuardPush) { p.Refs = []GuardRef{{Ref: "refs/heads/main", Commit: "bb"}} },
		"ref":      func(p *GuardPush) { p.Refs = []GuardRef{{Ref: "refs/heads/master", Commit: "aa"}} },
		"extra":    func(p *GuardPush) { p.Refs = append(p.Refs[:2:2], GuardRef{Ref: "refs/heads/y", Commit: "aa"}) },
		"delete":   func(p *GuardPush) { p.Refs = []GuardRef{{Ref: "refs/heads/main", Commit: zero}} },
		"forced":   func(p *GuardPush) { p.Refs = []GuardRef{{Ref: "refs/heads/main", Commit: "aa", Forced: true}} },
		"nothing":  func(p *GuardPush) { p.Refs = nil },
		"remote":   func(p *GuardPush) { p.Remote = "fork" },
		"address":  func(p *GuardPush) { p.URLs = []string{"v"} },
		"worktree": func(p *GuardPush) { p.GitDir = "/other/.git" },
	} {
		p := allowed
		change(&p)
		assert.False(t, take(p, now), name)
	}
	assert.False(t, take(allowed, now.Add(31*time.Minute)))
	assert.True(t, take(allowed, now.Add(29*time.Minute)))
	assert.False(t, take(allowed, now), "a second push")
	used := guardItem(t, d, id)
	assert.NotNil(t, used.PushUsedAt)
	assert.NotNil(t, used.PassUsedAt, "it was the owner's yes")
	assert.Empty(t, used.GuardText)

	stop(true)
	_, err = d.Exec(`UPDATE watchman_items SET pass_by = 'watchman' WHERE push_used_at IS NULL AND pass_by = 'owner'`)
	require.NoError(t, err)
	assert.False(t, take(allowed, now), "Watchman's pass")

	allowed.Refs[0].Forced = true
	text, err = allowed.Encode()
	require.NoError(t, err)
	stop(true)
	plain := allowed
	plain.Refs = []GuardRef{{Ref: "refs/heads/main", Commit: "aa"}}
	assert.True(t, take(plain, now), "a yes to a forced push covers the milder one")

	stop(true) // git names no ref the remote has already
	assert.True(t, take(GuardPush{Remote: "origin", URLs: []string{"u"}, GitDir: "/r/.git", Refs: allowed.Refs[:1]}, now))
}

// One push to a remote with several addresses asks once for each: every one of
// them has its turn once, soon after the first.
func TestTakePushPass_EachAddressOnce(t *testing.T) {
	d := ownerStopDB(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	allowed := GuardPush{Remote: "origin", URLs: []string{"u", "v", "v"}, GitDir: "/r/.git", Refs: []GuardRef{{Ref: "refs/heads/main", Commit: "aa"}}}
	text, err := allowed.Encode()
	require.NoError(t, err)
	stop := func() int64 {
		id := ownerStop(t, d, 1, "k", now, func(it *WatchmanItem) { it.PushRefs = text })
		require.False(t, allowStop(t, d, id, "k", now))
		return id
	}
	take := func(url string, at time.Time) bool {
		p := allowed
		p.URLs = []string{url}
		ok, err := d.TakePushPass(p, at)
		require.NoError(t, err)
		return ok
	}
	id := stop()
	assert.False(t, take("w", now))
	assert.True(t, take("v", now))
	assert.True(t, take("u", now.Add(time.Minute)))
	assert.False(t, take("u", now.Add(time.Minute)), "once")
	assert.Nil(t, guardItem(t, d, id).PushUsedAt, "one is left")
	assert.NotNil(t, guardItem(t, d, id).PassUsedAt, "the yes is used with the first")
	assert.True(t, take("v", now.Add(2*time.Minute)), "listed twice")
	assert.False(t, take("v", now.Add(2*time.Minute)))
	assert.NotNil(t, guardItem(t, d, id).PushUsedAt)

	stop()
	assert.True(t, take("u", now))
	assert.False(t, take("v", now.Add(PushAddressesFor+time.Second)), "another push by then")
}

// A push uses the yes up, whoever ran it; a row that still counts as unused
// after one (an older version left it so) gets a yes for the whole push again.
func TestAllowGuardStop_SecondYesCoversEachAddress(t *testing.T) {
	d := ownerStopDB(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	push := GuardPush{Remote: "origin", URLs: []string{"u", "v"}, GitDir: "/r/.git", Refs: []GuardRef{{Ref: "refs/heads/main", Commit: "aa"}}}
	text, err := push.Encode()
	require.NoError(t, err)
	id := ownerStop(t, d, 1, "k", now, func(it *WatchmanItem) { it.PushRefs = text })
	for range 3 {
		require.False(t, allowStop(t, d, id, "k", now))
		for _, url := range push.URLs {
			p := push
			p.URLs = []string{url}
			ok, err := d.TakePushPass(p, now)
			require.NoError(t, err)
			assert.True(t, ok, url)
			ok, err = d.TakePushPass(p, now)
			require.NoError(t, err)
			assert.False(t, ok, "%s twice", url)
		}
		require.True(t, allowStop(t, d, id, "k", now.Add(time.Hour)), "used")
		_, err := d.Exec(`UPDATE watchman_items SET pass_used_at = NULL, guard_text = 'git push' WHERE id = ?`, id)
		require.NoError(t, err)
		now = now.Add(time.Hour)
	}
	empty := ownerStop(t, d, 1, "e", now, func(it *WatchmanItem) { it.PushRefs = `{"remote":"origin","urls":[],"refs":[]}` })
	err = d.WithTx(func(tx *sql.Tx) error {
		_, err := d.AllowGuardStopTx(tx, empty, "e", now)
		return err
	})
	assert.Error(t, err, "no pass for a push to nowhere")
	assert.Empty(t, guardItem(t, d, empty).PassBy)
}

func TestGuardPRsToRead(t *testing.T) {
	d := ownerStopDB(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	pr := func(p GuardPR) func(*WatchmanItem) { return func(it *WatchmanItem) { it.MergePR = &p } }
	unread := GuardPR{Repo: "acme/x", Number: 48}
	id := ownerStop(t, d, 1, "a", now, pr(unread))
	ownerStop(t, d, 1, "b", now, pr(GuardPR{Repo: "acme/x", Number: 49, Head: "aa"}))
	ownerStop(t, d, 1, "c", now, nil)
	garbled := ownerStop(t, d, 1, "d", now, nil)
	_, err := d.Exec(`UPDATE watchman_items SET merge_pr = '{' WHERE id = ?`, garbled)
	require.NoError(t, err)
	list, err := d.GuardPRsToRead()
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, id, list[0].ID)

	failed := unread
	at := now
	failed.ReadAt, failed.Tries, failed.Error = &at, 1, "HTTP 500"
	ok, err := d.StoreGuardPR(id, unread, failed)
	require.NoError(t, err)
	assert.True(t, ok)
	ok, err = d.StoreGuardPR(id, unread, GuardPR{Repo: "acme/x", Number: 48, Head: "old"})
	require.NoError(t, err)
	assert.False(t, ok, "changed meanwhile")
	assert.Equal(t, failed, *guardItem(t, d, id).MergePR)
	read := failed
	read.Head = "aa"
	ok, err = d.StoreGuardPR(id, *guardItem(t, d, id).MergePR, read)
	require.NoError(t, err)
	assert.True(t, ok)
}

// The owner allows a call between the hook's look for his pass and its check:
// one yes is one run, so no check is queued beside the pass.
func TestQueueGuardCheck_NotBesideTheOwnersPass(t *testing.T) {
	d, now := ownerStopDB(t), wmGuardNow
	stop := ownerStop(t, d, 1, "k", now, nil)
	allowStop(t, d, stop, "k", now)
	queue := func(session int64, key string, at time.Time) error {
		id, inserted, err := d.QueueGuardCheck(GuardCall{WorkbenchID: 1, SessionID: session, Key: key, Text: "x"}, at)
		assert.Equal(t, err == nil, inserted)
		assert.Equal(t, err == nil, id != 0)
		return err
	}
	require.ErrorIs(t, queue(1, "k", now), ErrOwnersPassWaits)
	require.NoError(t, queue(2, "k", now), "another session")
	require.NoError(t, queue(1, "other", now), "another call")
	require.NoError(t, queue(1, "k", now.Add(GuardPassFor)), "the pass ran out")

	_, _, err := d.QueueGuardCheck(GuardCall{WorkbenchID: 1, SessionID: 1, Key: "a merge's check", PassKeys: []string{"x", "k"}, Text: "x"}, now)
	require.ErrorIs(t, err, ErrOwnersPassWaits, "the pass has another key than the check")

	d = ownerStopDB(t)
	stop = ownerStop(t, d, 1, "k", now, nil)
	allowStop(t, d, stop, "k", now)
	require.True(t, wmTakePass(t, d, 1, GuardByOwner, now, "k").Passed)
	require.NoError(t, queue(1, "k", now), "the pass is used")
}

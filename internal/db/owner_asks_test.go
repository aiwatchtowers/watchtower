package db

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
)

func questionAsk(workbenchID int64, title string) OwnerAsk {
	return OwnerAsk{WorkbenchID: workbenchID, Kind: "question", Title: title}
}

func insertTestAsk(t *testing.T, d *DB, a OwnerAsk) (id, superseded int64, err error) {
	t.Helper()
	err = d.WithTx(func(tx *sql.Tx) error {
		var err error
		id, superseded, err = d.InsertOwnerAsk(tx, a)
		return err
	})
	return id, superseded, err
}

func mustInsertAsk(t *testing.T, d *DB, a OwnerAsk) int64 {
	t.Helper()
	id, _, err := insertTestAsk(t, d, a)
	require.NoError(t, err)
	return id
}

// markAskAnswered stands in for the Desktop, the only writer of answered.
func markAskAnswered(t *testing.T, d *DB, id int64) {
	t.Helper()
	_, err := d.Exec(`UPDATE owner_asks SET status = 'answered', answer = '{"note":"ok"}',
		answered_at = strftime('%Y-%m-%dT%H:%M:%SZ','now') WHERE id = ? AND status = 'open'`, id)
	require.NoError(t, err)
}

func askStatus(t *testing.T, d *DB, id int64) (status, reason string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT status, withdrawn_reason FROM owner_asks WHERE id = ?`, id).Scan(&status, &reason))
	return status, reason
}

func newTestSession(t *testing.T, d *DB, workbenchID int64) int64 {
	t.Helper()
	// Migration tests call this below 00255, where the id column still had
	// its old name.
	idCol := "agent_session_id"
	if ok, err := d.HasColumns("terminal_sessions", idCol); err == nil && !ok {
		idCol = "claude_session_id"
	}
	res, err := d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, `+idCol+`)
		VALUES (?, 'claude', 'New session', '/tmp/acme', 'uuid')`, workbenchID)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func TestInsertOwnerAsk_FilesAnOpenAsk(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	tid := insertWorkbenchTargetRow(t, d, pid, "board item")
	sid := newTestSession(t, d, pid)

	id, superseded, err := insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(sid), TargetID: nullID(tid),
		Kind: "review", Title: "Spec", Summary: "Read it", Payload: `{"focus":[]}`,
		DocPath: "docs/spec.md", DocSnapshot: "# Spec\n", Status: "answered", Answer: `{"verdict":"approved"}`})
	require.NoError(t, err)
	assert.Zero(t, superseded)

	a, err := d.GetOwnerAsk(pid, id)
	require.NoError(t, err)
	assert.Equal(t, OwnerAsk{ID: id, WorkbenchID: pid, SessionID: nullID(sid), TargetID: nullID(tid),
		Kind: "review", Title: "Spec", Summary: "Read it", Payload: `{"focus":[]}`,
		DocPath: "docs/spec.md", DocSnapshot: "# Spec\n", Status: "open", CreatedAt: a.CreatedAt,
		Level: asks.LevelFull, Origin: asks.OriginAgent}, *a,
		"an insert is always open and unanswered, whatever the caller passed")
	assert.NotEmpty(t, a.CreatedAt)

	id, _, err = insertTestAsk(t, d, questionAsk(pid, "Which?"))
	require.NoError(t, err)
	a, err = d.GetOwnerAsk(pid, id)
	require.NoError(t, err)
	assert.Equal(t, "{}", a.Payload, "an empty payload is stored as {}")
	assert.False(t, a.SessionID.Valid)
}

func TestInsertOwnerAsk_RefusesThe31stOpenAsk(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)

	answered := mustInsertAsk(t, d, questionAsk(pid, "Old"))
	markAskAnswered(t, d, answered)
	var first int64
	for range asks.MaxOpenPerWorkbench {
		id := mustInsertAsk(t, d, questionAsk(pid, "Q"))
		if first == 0 {
			first = id
		}
	}
	_, _, err = insertTestAsk(t, d, questionAsk(pid, "One too many"))
	assert.ErrorIs(t, err, ErrTooManyOpenAsks)
	assert.EqualError(t, err, "too many open asks (30) — withdraw or wait for answers")

	_, _, err = insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "question", Title: "Re-ask",
		PreviousAskID: nullID(answered)})
	assert.ErrorIs(t, err, ErrTooManyOpenAsks, "superseding an answered ask frees no slot")

	_, _, err = insertTestAsk(t, d, questionAsk(other, "Elsewhere"))
	assert.NoError(t, err, "the cap is per workbench")

	id, superseded, err := insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "question", Title: "Replacement",
		PreviousAskID: nullID(first)})
	require.NoError(t, err, "superseding an open ask at the cap keeps the count")
	assert.Equal(t, first, superseded)
	assert.NotZero(t, id)

	require.NoError(t, d.WithdrawOwnerAsk(pid, id, WithdrawnByAgent))
	_, _, err = insertTestAsk(t, d, questionAsk(pid, "Fits again"))
	assert.NoError(t, err, "a withdrawn ask frees its slot")
}

func TestInsertOwnerAsk_SupersedesOnlyAnOpenPrevious(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)

	prev := mustInsertAsk(t, d, questionAsk(pid, "Round 1"))
	id, superseded, err := insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "question", Title: "Round 2",
		Changes: "narrowed", PreviousAskID: nullID(prev)})
	require.NoError(t, err)
	assert.Equal(t, prev, superseded)
	status, reason := askStatus(t, d, prev)
	assert.Equal(t, []string{"withdrawn", WithdrawnSuperseded}, []string{status, reason})
	a, err := d.GetOwnerAsk(pid, id)
	require.NoError(t, err)
	assert.Equal(t, nullID(prev), a.PreviousAskID)
	assert.Equal(t, "narrowed", a.Changes)

	markAskAnswered(t, d, id)
	_, superseded, err = insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "question", Title: "Round 3",
		PreviousAskID: nullID(id)})
	require.NoError(t, err)
	assert.Zero(t, superseded, "an answered previous ask is not superseded")
	status, _ = askStatus(t, d, id)
	assert.Equal(t, "answered", status, "an answered previous ask is left alone")
}

func TestInsertOwnerAsk_RefusesReferencesOutsideTheWorkbench(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	foreignAsk := mustInsertAsk(t, d, questionAsk(other, "Theirs"))
	foreignTarget := insertWorkbenchTargetRow(t, d, other, "their item")
	foreignSession := newTestSession(t, d, other)
	ownCheck := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "check", Title: "Run it"})

	_, _, err = insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "question", Title: "Q", PreviousAskID: nullID(foreignAsk)})
	assert.ErrorIs(t, err, ErrAskNotFound, "another workbench's ask is not found")
	status, _ := askStatus(t, d, foreignAsk)
	assert.Equal(t, "open", status, "another workbench's ask is never superseded")

	_, _, err = insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "question", Title: "Q", PreviousAskID: nullID(ownCheck)})
	assert.ErrorContains(t, err, "previous_ask_id: ask")
	status, _ = askStatus(t, d, ownCheck)
	assert.Equal(t, "open", status, "an ask of another kind is never superseded")

	_, _, err = insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "question", Title: "Q", TargetID: nullID(foreignTarget)})
	assert.ErrorIs(t, err, ErrNotInWorkbench, "another workbench's target")
	_, _, err = insertTestAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "question", Title: "Q", SessionID: nullID(foreignSession)})
	assert.ErrorIs(t, err, ErrNotInWorkbench, "another workbench's session")
}

func TestGetOwnerAsk_AnotherWorkbenchsAskIsNotFound(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	id := mustInsertAsk(t, d, questionAsk(other, "Theirs"))

	_, err = d.GetOwnerAsk(pid, id)
	assert.ErrorIs(t, err, ErrAskNotFound)
	_, err = d.GetOwnerAsk(pid, id+100)
	assert.ErrorIs(t, err, ErrAskNotFound)
	a, err := d.GetOwnerAsk(other, id)
	require.NoError(t, err)
	assert.Equal(t, "Theirs", a.Title)
}

func TestGetOwnerAskByID_AnyWorkbench(t *testing.T) {
	d := openTestDB(t)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	id := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: other, Kind: "review", Title: "Spec", DocPath: "docs/a.md", DocSnapshot: "# A", DocType: "spec"})

	a, err := d.GetOwnerAskByID(id)
	require.NoError(t, err)
	assert.Equal(t, other, a.WorkbenchID)
	assert.Equal(t, "# A", a.DocSnapshot)
	assert.Equal(t, "spec", a.DocType)
	_, err = d.GetOwnerAskByID(id + 100)
	assert.ErrorIs(t, err, ErrAskNotFound)

	m, err := d.GetOwnerAskMetaByID(id)
	require.NoError(t, err)
	assert.Equal(t, "", m.DocSnapshot, "the meta read leaves the snapshot out")
	assert.Equal(t, "spec", m.DocType)
	assert.Equal(t, "docs/a.md", m.DocPath)
	assert.Equal(t, "open", m.Status)
	_, err = d.GetOwnerAskMetaByID(id + 100)
	assert.ErrorIs(t, err, ErrAskNotFound)
}

func TestListOwnerAsks_FiltersAndOrders(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	s1 := newTestSession(t, d, pid)
	s2 := newTestSession(t, d, pid)

	open1 := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(s1), Kind: "question", Title: "open 1"})
	answered1 := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(s2), Kind: "question", Title: "answered 1"})
	markAskAnswered(t, d, answered1)
	review := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(s1), Kind: "review", Title: "spec",
		DocPath: "docs/spec.md", DocSnapshot: "big text"})
	delivered := mustInsertAsk(t, d, questionAsk(pid, "delivered"))
	markAskAnswered(t, d, delivered)
	ok, err := d.MarkOwnerAskDelivered(pid, delivered)
	require.NoError(t, err)
	require.True(t, ok)
	withdrawn := mustInsertAsk(t, d, questionAsk(pid, "withdrawn"))
	require.NoError(t, d.WithdrawOwnerAsk(pid, withdrawn, WithdrawnByAgent))
	answered2 := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(s1), Kind: "question", Title: "answered 2"})
	markAskAnswered(t, d, answered2)
	mustInsertAsk(t, d, questionAsk(other, "elsewhere"))

	ids := func(f OwnerAskFilter) []int64 {
		t.Helper()
		list, err := d.ListOwnerAsks(pid, f)
		require.NoError(t, err)
		out := []int64{}
		for _, a := range list {
			assert.Empty(t, a.DocSnapshot, "a list leaves the snapshot out")
			out = append(out, a.ID)
		}
		return out
	}
	assert.Equal(t, []int64{answered2, answered1, review, open1}, ids(OwnerAskFilter{}),
		"default: answered (not delivered) first, then open, newest first")
	assert.Equal(t, []int64{answered2, answered1, review, open1, withdrawn, delivered},
		ids(OwnerAskFilter{Statuses: []string{"open", "answered", "delivered", "withdrawn"}}))
	assert.Equal(t, []int64{review, open1}, ids(OwnerAskFilter{Statuses: []string{"open"}}))
	assert.Equal(t, []int64{answered2, review, open1}, ids(OwnerAskFilter{SessionID: s1}))
	assert.Equal(t, []int64{answered2, answered1}, ids(OwnerAskFilter{Limit: 2}))

	a, err := d.GetOwnerAsk(pid, review)
	require.NoError(t, err)
	assert.Equal(t, "big text", a.DocSnapshot, "a get carries the snapshot")
}

func TestWithdrawOwnerAsk_OnlyAnOpenAsk(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)

	id := mustInsertAsk(t, d, questionAsk(pid, "Q"))
	assert.Error(t, d.WithdrawOwnerAsk(pid, id, ""), "a withdrawal names its reason")
	require.NoError(t, d.WithdrawOwnerAsk(pid, id, WithdrawnByAgent))
	status, reason := askStatus(t, d, id)
	assert.Equal(t, []string{"withdrawn", WithdrawnByAgent}, []string{status, reason})

	err = d.WithdrawOwnerAsk(pid, id, WithdrawnByAgent)
	assert.ErrorIs(t, err, ErrAskNotOpen)
	assert.ErrorContains(t, err, "is withdrawn")

	answered := mustInsertAsk(t, d, questionAsk(pid, "A"))
	markAskAnswered(t, d, answered)
	err = d.WithdrawOwnerAsk(pid, answered, WithdrawnByAgent)
	assert.ErrorIs(t, err, ErrAskNotOpen)
	assert.ErrorContains(t, err, "is answered")
	status, _ = askStatus(t, d, answered)
	assert.Equal(t, "answered", status)

	theirs := mustInsertAsk(t, d, questionAsk(other, "Theirs"))
	assert.ErrorIs(t, d.WithdrawOwnerAsk(pid, theirs, WithdrawnByAgent), ErrAskNotFound)
	status, _ = askStatus(t, d, theirs)
	assert.Equal(t, "open", status, "another workbench's ask is untouched")
}

func TestMarkOwnerAskDelivered_OnlyAnAnsweredAskOnce(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)

	id := mustInsertAsk(t, d, questionAsk(pid, "Q"))
	ok, err := d.MarkOwnerAskDelivered(pid, id)
	require.NoError(t, err)
	assert.False(t, ok, "an open ask is not delivered")
	status, _ := askStatus(t, d, id)
	assert.Equal(t, "open", status)

	markAskAnswered(t, d, id)
	ok, err = d.MarkOwnerAskDelivered(other, id)
	require.NoError(t, err)
	assert.False(t, ok, "another workbench cannot deliver it")

	ok, err = d.MarkOwnerAskDelivered(pid, id)
	require.NoError(t, err)
	assert.True(t, ok)
	a, err := d.GetOwnerAsk(pid, id)
	require.NoError(t, err)
	assert.Equal(t, "delivered", a.Status)
	assert.NotEmpty(t, a.DeliveredAt)
	assert.Equal(t, `{"note":"ok"}`, a.Answer, "delivery keeps the answer")

	ok, err = d.MarkOwnerAskDelivered(pid, id)
	require.NoError(t, err)
	assert.False(t, ok, "a second delivery is a no-op")
}

func TestOwnerAsk_DeletedSessionSetsSessionNull(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newTestSession(t, d, pid)
	id := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(sid), Kind: "question", Title: "Q"})

	_, err := d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, sid)
	require.NoError(t, err)
	a, err := d.GetOwnerAsk(pid, id)
	require.NoError(t, err)
	assert.False(t, a.SessionID.Valid, "the ask outlives its session, unbound")
}

func TestAnsweredAsksForBrief_OwnSessionUnboundAndGone(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	mine := newTestSession(t, d, pid)
	theirs := newTestSession(t, d, pid)

	answer := func(a OwnerAsk) int64 {
		t.Helper()
		id := mustInsertAsk(t, d, a)
		markAskAnswered(t, d, id)
		return id
	}
	own := answer(OwnerAsk{WorkbenchID: pid, SessionID: nullID(mine), Kind: "question", Title: "own"})
	unbound := answer(questionAsk(pid, "unbound"))
	answer(OwnerAsk{WorkbenchID: pid, SessionID: nullID(theirs), Kind: "question", Title: "theirs"})
	gone := answer(questionAsk(pid, "gone session"))
	// A session id naming no row: a writer that ran with foreign keys off.
	_, err = d.Exec(`PRAGMA foreign_keys = OFF`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE owner_asks SET session_id = 9999 WHERE id = ?`, gone)
	require.NoError(t, err)
	_, err = d.Exec(`PRAGMA foreign_keys = ON`)
	require.NoError(t, err)
	mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(mine), Kind: "question", Title: "still open"})
	delivered := answer(OwnerAsk{WorkbenchID: pid, SessionID: nullID(mine), Kind: "question", Title: "delivered"})
	_, err = d.MarkOwnerAskDelivered(pid, delivered)
	require.NoError(t, err)
	answer(questionAsk(other, "other workbench"))

	list, others, err := d.AnsweredAsksForBrief(pid, mine)
	require.NoError(t, err)
	var ids []int64
	for _, a := range list {
		ids = append(ids, a.ID)
	}
	assert.Equal(t, []int64{own, unbound, gone}, ids)
	assert.Equal(t, 1, others, "the other session's answered ask is only counted")

	list, others, err = d.AnsweredAsksForBrief(pid, 0)
	require.NoError(t, err)
	assert.Len(t, list, 2, "no session: the unbound and gone-session asks")
	assert.Equal(t, 2, others)
}

// Spec 2026-10-10-owner-asks-v2 Part 3.4: origin chat iff chat_asked_at is
// set; an empty level or origin stores the column default.
func TestInsertOwnerAskOriginInvariant(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	const askedAt = "2026-10-10T12:00:00.000Z"

	for _, tc := range []struct {
		name        string
		origin      string
		chatAskedAt string
	}{
		{"origin chat without chat_asked_at", asks.OriginChat, ""},
		{"origin agent with chat_asked_at", asks.OriginAgent, askedAt},
		{"no origin with chat_asked_at", "", askedAt},
	} {
		a := questionAsk(pid, "Q")
		a.Origin, a.ChatAskedAt = tc.origin, tc.chatAskedAt
		_, _, err := insertTestAsk(t, d, a)
		require.Error(t, err, tc.name)
		assert.Contains(t, err.Error(), "chat_asked_at", tc.name)
	}
	n, err := d.CountOpenOwnerAsks(pid)
	require.NoError(t, err)
	assert.Zero(t, n, "a refused ask writes nothing")

	plain, err := d.GetOwnerAsk(pid, mustInsertAsk(t, d, questionAsk(pid, "Plain")))
	require.NoError(t, err)
	assert.Equal(t, asks.LevelFull, plain.Level)
	assert.Equal(t, asks.OriginAgent, plain.Origin)
	assert.Equal(t, "", plain.ChatAskedAt)

	chat := questionAsk(pid, "From chat")
	chat.Level, chat.Origin, chat.ChatAskedAt = asks.LevelQuick, asks.OriginChat, askedAt
	got, err := d.GetOwnerAsk(pid, mustInsertAsk(t, d, chat))
	require.NoError(t, err)
	assert.Equal(t, asks.LevelQuick, got.Level)
	assert.Equal(t, asks.OriginChat, got.Origin)
	assert.Equal(t, askedAt, got.ChatAskedAt)
	list, err := d.ListOwnerAsks(pid, OwnerAskFilter{})
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, asks.OriginChat, list[0].Origin, "the list readers carry the new columns")

	bad := questionAsk(pid, "Bad level")
	bad.Level = "x"
	_, _, err = insertTestAsk(t, d, bad)
	assert.Error(t, err, "the CHECK refuses an unknown level")
}

// setAskCreatedAt backdates ask id's filing time.
func setAskCreatedAt(t *testing.T, d *DB, id int64, at time.Time) {
	t.Helper()
	_, err := d.Exec(`UPDATE owner_asks SET created_at = ? WHERE id = ?`, at.UTC().Format(askCreatedAtLayout), id)
	require.NoError(t, err)
}

func TestLastWithdrawnByTitle(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	other := newTestWorkbench(t, d)
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-7 * 24 * time.Hour)
	norm := asks.NormalizeTitle("Pick the DB")
	stamp := func(at time.Time) string { return at.UTC().Format(askCreatedAtLayout) }

	// withdrawn files an ask at filed and withdraws it with reason at
	// withdrawnAt ('' = withdrawn before 00107).
	withdrawn := func(project int64, title, reason string, filed time.Time, withdrawnAt string) int64 {
		t.Helper()
		id := mustInsertAsk(t, d, questionAsk(project, title))
		setAskCreatedAt(t, d, id, filed)
		_, err := d.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = ?, withdrawn_at = ? WHERE id = ?`,
			reason, withdrawnAt, id)
		require.NoError(t, err)
		return id
	}
	got, err := d.LastWithdrawnByTitle(pid, "question", norm, since)
	require.NoError(t, err)
	assert.Nil(t, got, "nothing withdrawn")

	hourAgo := stamp(now.Add(-time.Hour))
	withdrawn(pid, "Pick the DB", WithdrawnByAgent, now.Add(-9*24*time.Hour), stamp(now.Add(-8*24*time.Hour)))
	withdrawn(pid, "Pick the DB", WithdrawnByAgent, now.Add(-2*time.Hour), "")
	withdrawn(pid, "Pick the DB", WithdrawnSuperseded, now.Add(-2*time.Hour), hourAgo)
	withdrawn(other, "Pick the DB", WithdrawnByAgent, now.Add(-2*time.Hour), hourAgo)
	withdrawn(pid, "Pick the cache", WithdrawnByAgent, now.Add(-2*time.Hour), hourAgo)
	open := mustInsertAsk(t, d, questionAsk(pid, "Pick the DB"))
	got, err = d.LastWithdrawnByTitle(pid, "question", norm, since)
	require.NoError(t, err)
	assert.Nil(t, got, "withdrawn 8 days ago, before 00107, superseded, another workbench's, another title or open: none matches")

	// The window runs from the withdrawal, not the filing.
	first := withdrawn(pid, "pick  the db?", WithdrawnByAgent, now.Add(-10*24*time.Hour), stamp(now.Add(-2*time.Hour)))
	got, err = d.LastWithdrawnByTitle(pid, "question", norm, since)
	require.NoError(t, err)
	require.NotNil(t, got, "filed 10 days ago, withdrawn 2 h ago")
	assert.Equal(t, first, got.ID, "matched in normalised form")
	// An older filing withdrawn later is the newer withdrawal.
	newest := withdrawn(pid, "Pick the DB.", WithdrawnByAgent, now.Add(-12*24*time.Hour), hourAgo)
	got, err = d.LastWithdrawnByTitle(pid, "question", norm, since)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, newest, got.ID, "the most recent withdrawal")
	assert.NotEqual(t, open, got.ID)

	// Kind is part of the match, both ways.
	check := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, Kind: "check", Title: "Run the suite",
		Payload: `{"checklist":["a"]}`})
	_, err = d.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = ?, withdrawn_at = ? WHERE id = ?`,
		WithdrawnByAgent, hourAgo, check)
	require.NoError(t, err)
	runNorm := asks.NormalizeTitle("Run the suite")
	got, err = d.LastWithdrawnByTitle(pid, "question", runNorm, since)
	require.NoError(t, err)
	assert.Nil(t, got, "a withdrawn check never matches a question")
	got, err = d.LastWithdrawnByTitle(pid, "check", runNorm, since)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, check, got.ID)
	got, err = d.LastWithdrawnByTitle(pid, "check", norm, since)
	require.NoError(t, err)
	assert.Nil(t, got, "a withdrawn question never matches a check")
}

// Both withdraw paths stamp withdrawn_at; an open ask keeps ”.
func TestOwnerAskWithdrawalsStampWithdrawnAt(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	before := time.Now().UTC().Add(-time.Second).Format(askCreatedAtLayout)

	byAgent := mustInsertAsk(t, d, questionAsk(pid, "Mine"))
	require.NoError(t, d.WithdrawOwnerAsk(pid, byAgent, WithdrawnByAgent))
	prev := mustInsertAsk(t, d, questionAsk(pid, "Round 1"))
	next := questionAsk(pid, "Round 2")
	next.PreviousAskID = nullID(prev)
	open := mustInsertAsk(t, d, next)

	after := time.Now().UTC().Add(time.Second).Format(askCreatedAtLayout)
	for _, id := range []int64{byAgent, prev} {
		a, err := d.GetOwnerAsk(pid, id)
		require.NoError(t, err)
		assert.Equal(t, "withdrawn", a.Status)
		assert.True(t, a.WithdrawnAt >= before && a.WithdrawnAt <= after, "ask %d withdrawn_at %q", id, a.WithdrawnAt)
	}
	a, err := d.GetOwnerAsk(pid, open)
	require.NoError(t, err)
	assert.Equal(t, "", a.WithdrawnAt)
}

func TestRecentOpenQuestionAsk(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	sid := newTestSession(t, d, pid)
	other := newTestSession(t, d, pid)
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-10 * time.Minute)

	got, err := d.RecentOpenQuestionAsk(sid, since, 0)
	require.NoError(t, err)
	assert.Nil(t, got, "no ask")

	old := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(sid), Kind: "question", Title: "Old"})
	setAskCreatedAt(t, d, old, now.Add(-11*time.Minute))
	mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(other), Kind: "question", Title: "Theirs"})
	mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(sid), Kind: "check", Title: "Check",
		Payload: `{"checklist":["a"]}`})
	answered := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(sid), Kind: "question", Title: "Done"})
	markAskAnswered(t, d, answered)
	got, err = d.RecentOpenQuestionAsk(sid, since, 0)
	require.NoError(t, err)
	assert.Nil(t, got, "too old, another session's, a check and an answered ask: none")

	recent := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(sid), Kind: "question", Title: "Recent"})
	got, err = d.RecentOpenQuestionAsk(sid, since, 0)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, recent, got.ID)

	// Excluding the newest (the ask being superseded) finds the one before.
	newest := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: pid, SessionID: nullID(sid), Kind: "question", Title: "Newest"})
	got, err = d.RecentOpenQuestionAsk(sid, since, newest)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, recent, got.ID)
	got, err = d.RecentOpenQuestionAsk(sid, since, recent)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, newest, got.ID, "excluding an older ask keeps the newest")
}

func TestInsertOwnerAsk_StoresAutomationRunID(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	runID := seedGrantRun(t, d, seedAutomationRow(t, d, "digest", "/tmp/acme/digest.md", "h1"), "h1")

	a := questionAsk(pid, "Which?")
	a.AutomationRunID = nullID(runID)
	id := mustInsertAsk(t, d, a)
	got, err := d.GetOwnerAsk(pid, id)
	require.NoError(t, err)
	assert.Equal(t, nullID(runID), got.AutomationRunID)

	id = mustInsertAsk(t, d, questionAsk(pid, "Plain"))
	got, err = d.GetOwnerAsk(pid, id)
	require.NoError(t, err)
	assert.False(t, got.AutomationRunID.Valid)
}

// TestAskInSpecLoopSQLFixture pins the hidden-ask predicate; the Desktop's
// OwnerAskQueries.notInSpecLoop reads the same fixture.
func TestAskInSpecLoopSQLFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "spec_loop_asks.json"))
	require.NoError(t, err)
	var f struct {
		Asks []struct {
			ID   int64   `json:"id"`
			Loop *string `json:"loop"`
		} `json:"asks"`
		Visible []int64 `json:"visible"`
	}
	require.NoError(t, json.Unmarshal(raw, &f))
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	for _, a := range f.Asks {
		_, err := d.Exec(`INSERT INTO owner_asks (id, project_id, kind, title, payload) VALUES (?, ?, 'question', 'q', '{}')`, a.ID, pid)
		require.NoError(t, err)
		if a.Loop != nil {
			_, err := d.Exec(`INSERT INTO spec_reviews (ask_id, status, queued_at, loop) VALUES (?, 'running', '2026-10-01T00:00:00Z', ?)`, a.ID, *a.Loop)
			require.NoError(t, err)
		}
	}
	rows, err := d.Query(`SELECT id FROM owner_asks a WHERE NOT ` + AskInSpecLoopSQL("a") + ` ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var got []int64
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		got = append(got, id)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, f.Visible, got)

	listed, err := d.ListOwnerAsks(pid, OwnerAskFilter{ExcludeSpecLoop: true})
	require.NoError(t, err)
	var ids []int64
	for _, a := range listed {
		ids = append(ids, a.ID)
	}
	assert.ElementsMatch(t, f.Visible, ids)
}

// TestSpecLoopRoundSQL pins the loop round's edges (#1945); the Desktop's
// TerminalSessionQueriesTests.testSpecLoopRoundEdges plants the same rows.
func TestSpecLoopRoundSQL(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	for s := int64(1); s <= 4; s++ {
		_, err := d.Exec(`INSERT INTO terminal_sessions (id, project_id, kind, title, folder_path, agent_session_id)
			VALUES (?, ?, 'claude', 't', '/tmp/acme', ?)`, s, pid, "sid-"+strconv.FormatInt(s, 10))
		require.NoError(t, err)
	}
	ask := func(session int64, status, loop string, round int) {
		t.Helper()
		answer := ""
		if status == "answered" {
			answer = `{"verdict":"approve"}`
		}
		res, err := d.Exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, payload, doc_path, status, answer)
			VALUES (?, ?, 'review', 'Spec', '{}', 'docs/spec.md', ?, ?)`, pid, session, status, answer)
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		_, err = d.Exec(`INSERT INTO spec_reviews (ask_id, status, queued_at, loop, round)
			VALUES (?, 'running', '2026-10-01T00:00:00Z', ?, ?)`, id, loop, round)
		require.NoError(t, err)
	}
	// 1: no rows. 2: closed asks still in the author loop. 3: an open ask
	// the loop handed to the owner. 4: two open loop asks.
	ask(2, "answered", "author", 5)
	ask(2, "withdrawn", "author", 6)
	ask(3, "open", "owner", 4)
	ask(4, "open", "author", 1)
	ask(4, "open", "author", 3)
	for session, want := range map[int64]int{1: 0, 2: 0, 3: 0, 4: 3} {
		var got int
		require.NoError(t, d.QueryRow(`SELECT `+SpecLoopRoundSQL("t.id")+` FROM terminal_sessions t WHERE t.id = ?`, session).Scan(&got))
		assert.Equal(t, want, got, "session %d", session)
	}
}

func TestOwnerAskWorkbenchID_ReadsTheAsksWorkbench(t *testing.T) {
	d := openTestDB(t)
	pid := newTestWorkbench(t, d)
	id := mustInsertAsk(t, d, questionAsk(pid, "Which cache?"))
	got, err := d.OwnerAskWorkbenchID(id)
	require.NoError(t, err)
	assert.Equal(t, pid, got)
	_, err = d.OwnerAskWorkbenchID(id + 1000)
	require.ErrorIs(t, err, ErrAskNotFound)
}

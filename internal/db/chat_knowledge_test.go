package db

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 00154: idea_mentions.source accepts 'chat' (the rebuild keeps the
// rows and the AUTOINCREMENT mark), ideas.chat_born defaults 0, the chat floor
// is seeded to the newest chat message id at migration time (no backfill of
// history), and kept artifacts follow their conversation's deletion.
func TestMigration00154_ChatKnowledge(t *testing.T) {
	t.Parallel()
	d, err := Open(filepath.Join(t.TempDir(), "chat-knowledge.db"))
	require.NoError(t, err)
	defer d.Close()

	require.NoError(t, gooseDownTo(d.DB, "migrations", 153))
	_, err = d.Exec(`INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
	require.NoError(t, err)
	res, err := d.Exec(`INSERT INTO ideas (kind, title) VALUES ('decision', 'pre-existing')`)
	require.NoError(t, err)
	ideaID, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO idea_mentions (id, idea_id, source, ref) VALUES (5, ?, 'slack', 'C1:1.1'), (70, ?, 'jira', 'X-1')`, ideaID, ideaID)
	require.NoError(t, err)
	// Only sqlite_sequence still remembers 70 once the row is gone.
	_, err = d.Exec(`DELETE FROM idea_mentions WHERE id = 70`)
	require.NoError(t, err)
	conv := insertChatConversation(t, d, "", "")
	insertChatMessage(t, d, conv, "user", "one", 1)
	lastMsg := insertChatMessage(t, d, conv, "assistant", "two", 2)

	require.NoError(t, gooseUp(d.DB, "migrations"))

	floor, err := d.GetIdeasChatFloor()
	require.NoError(t, err)
	assert.Equal(t, lastMsg, floor, "the chat floor starts at the newest message: history is not mined")

	var src string
	require.NoError(t, d.QueryRow(`SELECT source FROM idea_mentions WHERE id = 5`).Scan(&src))
	assert.Equal(t, "slack", src, "existing mentions survive the rebuild")

	res, err = d.Exec(`INSERT INTO idea_mentions (idea_id, source, ref) VALUES (?, 'chat', 'chat:1:2')`, ideaID)
	require.NoError(t, err)
	mid, err := res.LastInsertId()
	require.NoError(t, err)
	assert.Greater(t, mid, int64(70), "the AUTOINCREMENT mark is carried")
	_, err = d.Exec(`INSERT INTO idea_mentions (idea_id, source, ref) VALUES (?, 'bogus', 'x')`, ideaID)
	require.Error(t, err, "the CHECK still rejects unknown sources")

	var chatBorn int
	require.NoError(t, d.QueryRow(`SELECT chat_born FROM ideas WHERE id = ?`, ideaID).Scan(&chatBorn))
	assert.Equal(t, 0, chatBorn)

	_, err = d.Exec(`INSERT INTO chat_knowledge_artifacts (conversation_id, artifact_key, version, kept_at)
		VALUES (?, 'plan', 1, '2026-10-24T10:00:00Z')`, conv)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM chat_conversations WHERE id = ?`, conv)
	require.NoError(t, err)
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM chat_knowledge_artifacts`).Scan(&n))
	assert.Equal(t, 0, n, "deleting a conversation deletes its kept artifacts")

	// Down drops the chat mentions and the new columns; Up again works.
	require.NoError(t, gooseDownTo(d.DB, "migrations", 153))
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM idea_mentions WHERE source = 'chat'`).Scan(&n))
	assert.Equal(t, 0, n)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM idea_mentions WHERE id = 5`).Scan(&n))
	assert.Equal(t, 1, n)
	require.NoError(t, gooseUp(d.DB, "migrations"))
}

func TestIdeasChatFloor_RoundTrip(t *testing.T) {
	d := openTestDB(t)
	_, err := d.Exec(`INSERT INTO workspace (id, name, domain) VALUES ('T1', 'acme', 'acme')`)
	require.NoError(t, err)
	tx, err := d.Begin()
	require.NoError(t, err)
	require.NoError(t, d.SetIdeasChatFloorTx(tx, 42))
	require.NoError(t, tx.Commit())
	got, err := d.GetIdeasChatFloor()
	require.NoError(t, err)
	assert.Equal(t, int64(42), got)
}

func TestIdeasChatFloor_NoWorkspaceRow(t *testing.T) {
	d := openTestDB(t)
	got, err := d.GetIdeasChatFloor()
	require.NoError(t, err)
	assert.Equal(t, int64(0), got)
	tx, err := d.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	require.Error(t, d.SetIdeasChatFloorTx(tx, 1), "a missing workspace row is an error, not a silent no-op")
}

func TestCreateIdeaTx_WritesChatBorn(t *testing.T) {
	d := openTestDB(t)
	tx, err := d.Begin()
	require.NoError(t, err)
	id, err := d.CreateIdeaTx(tx, Idea{Kind: "decision", Title: "from a chat", ChatBorn: true})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	idea, err := d.GetIdea(id)
	require.NoError(t, err)
	assert.True(t, idea.ChatBorn)
}

func TestListChatTurnsForIdeas(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) float64 { return float64(cutoff.Add(offset).Unix()) }

	plain := insertChatConversation(t, d, "", "")
	_, err := d.Exec(`UPDATE chat_conversations SET title = 'Rollout plan' WHERE id = ?`, plain)
	require.NoError(t, err)
	ideaConv := insertChatConversation(t, d, "idea", "3")

	below := insertChatMessage(t, d, plain, "user", "already mined", at(-time.Hour))
	first := insertChatMessage(t, d, plain, "user", "we ship on Monday", at(-time.Hour))
	insertChatMessage(t, d, ideaConv, "user", "discussing an idea", at(-time.Hour))
	// A workbench code question never leaves its Questions tab (spec
	// 2026-10-02 §9.4): its turns are never mined.
	codeConv := insertChatConversation(t, d, "code_question", "4:main.go")
	insertChatMessage(t, d, codeConv, "user", "we decided to inline this helper", at(-time.Hour))
	// Branch review's reviewer quotes the folder's code too (board #1025).
	reviewerConv := insertChatConversation(t, d, "review_reviewer", "4:feature/a")
	insertChatMessage(t, d, reviewerConv, "user", "we decided the fallback stays fixed", at(-time.Hour))
	second := insertChatMessage(t, d, plain, "assistant", "agreed", at(0))
	insertChatMessage(t, d, plain, "tool", "noise", at(-time.Minute))
	failed := insertChatMessage(t, d, plain, "assistant", "half an error", at(-time.Minute))
	_, err = d.Exec(`UPDATE chat_messages SET status = 'error' WHERE id = ?`, failed)
	require.NoError(t, err)
	stopped := insertChatMessage(t, d, plain, "assistant", "stopped reply", at(-time.Minute))
	_, err = d.Exec(`UPDATE chat_messages SET status = 'partial' WHERE id = ?`, stopped)
	require.NoError(t, err)

	// A branched conversation: root → (offBranch | onBranch), active leaf onBranch.
	branched := insertChatConversation(t, d, "target", "7")
	root := insertBranchMessage(t, d, branched, 0, "user", "root", "t1")
	insertBranchMessage(t, d, branched, root, "assistant", "abandoned reply", "t2")
	onBranch := insertBranchMessage(t, d, branched, root, "assistant", "kept reply", "t3")
	setActiveLeaf(t, d, branched, onBranch)
	_, err = d.Exec(`UPDATE chat_messages SET created_at = ? WHERE conversation_id = ?`, at(-time.Minute), branched)
	require.NoError(t, err)

	// A message past the cutoff stops the listing: a later id stamped older
	// (clock skew) is not returned above it, so a floor can never pass it.
	insertChatMessage(t, d, plain, "user", "too fresh", at(time.Second))
	insertChatMessage(t, d, plain, "user", "skewed older", at(-time.Hour))

	ids := func(turns []ChatTurnForIdeas) []int64 {
		out := make([]int64, len(turns))
		for i, turn := range turns {
			out[i] = turn.ID
		}
		return out
	}
	got, err := d.ListChatTurnsForIdeas(below, cutoff.Format(time.RFC3339), 100)
	require.NoError(t, err)
	assert.Equal(t, []int64{first, second, stopped, root, onBranch}, ids(got),
		"error replies are left out, a stopped (partial) reply is kept")
	assert.Equal(t, ChatTurnForIdeas{
		ID: first, ConversationID: plain, ConversationTitle: "Rollout plan",
		Role: "user", Text: "we ship on Monday", CreatedAt: cutoff.Add(-time.Hour).Format(time.RFC3339),
	}, got[0])

	limited, err := d.ListChatTurnsForIdeas(below, cutoff.Format(time.RFC3339), 1)
	require.NoError(t, err)
	require.Len(t, limited, 1)
	assert.Equal(t, first, limited[0].ID)

	_, err = d.ListChatTurnsForIdeas(0, "not a time", 10)
	require.Error(t, err)
	_, err = d.ListChatTurnsForIdeas(below, cutoff.Format(time.RFC3339), 0)
	require.Error(t, err, "a non-positive limit is refused, never read as no limit")
}

// TestListChatTurnsForIdeas_SkipsSpecReviewThreads: a spec review thread
// (spec 2026-11-08 §3) stays in its card: its turns are never mined, and its
// pending image never holds the main floor.
func TestListChatTurnsForIdeas_SkipsSpecReviewThreads(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	old := float64(cutoff.Add(-time.Hour).Unix())
	require.NoError(t, d.SetMediaStartAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))

	plain := insertChatConversation(t, d, "", "")
	thread := insertChatConversation(t, d, SpecReviewThreadContextType, "4:7:ag:abc")
	before := insertChatMessage(t, d, plain, "user", "we ship on Monday", old)
	owner := insertChatMessage(t, d, thread, "user", "we decided to drop the cache", old)
	insertChatMessage(t, d, thread, "assistant", "the finding holds", old)
	attachChatImage(t, d, thread, owner, "shot.png")
	after := insertChatMessage(t, d, plain, "user", "after", old)

	got, err := d.ListChatTurnsForIdeas(0, cutoff.Format(time.RFC3339), 10)
	require.NoError(t, err)
	var ids []int64
	for _, g := range got {
		ids = append(ids, g.ID)
	}
	assert.Equal(t, []int64{before, after}, ids)
}

// TestListChatTurnsForIdeas_SkipsAskExplainChats: a "Not clear?" chat on an
// ask stays on its panel: its turns are never mined.
func TestListChatTurnsForIdeas_SkipsAskExplainChats(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	old := float64(cutoff.Add(-time.Hour).Unix())
	require.NoError(t, d.SetMediaStartAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))

	plain := insertChatConversation(t, d, "", "")
	explain := insertChatConversation(t, d, AskExplainContextType, "4:7")
	discuss := insertChatConversation(t, d, SessionDecisionDiscussContextType, "4:8")
	before := insertChatMessage(t, d, plain, "user", "we ship on Monday", old)
	owner := insertChatMessage(t, d, explain, "user", "we decided to drop the cache", old)
	insertChatMessage(t, d, explain, "assistant", "the ask means this", old)
	attachChatImage(t, d, explain, owner, "shot.png")
	insertChatMessage(t, d, discuss, "user", "why did we pick the queue", old)
	after := insertChatMessage(t, d, plain, "user", "after", old)

	got, err := d.ListChatTurnsForIdeas(0, cutoff.Format(time.RFC3339), 10)
	require.NoError(t, err)
	var ids []int64
	for _, g := range got {
		ids = append(ids, g.ID)
	}
	assert.Equal(t, []int64{before, after}, ids)
}

// TestListChatTurnsForIdeas_SkipsWatchmanChats: a target's Watchman chat
// repeats its sessions' text, so its turns are never mined, and its pending
// image holds no other chat back.
func TestListChatTurnsForIdeas_SkipsWatchmanChats(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	old := float64(cutoff.Add(-time.Hour).Unix())
	require.NoError(t, d.SetMediaStartAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))

	plain := insertChatConversation(t, d, "", "")
	watchman := insertChatConversation(t, d, WatchmanGoalContextType, "7")
	before := insertChatMessage(t, d, plain, "user", "we ship on Monday", old)
	owner := insertChatMessage(t, d, watchman, "user", "we decided to drop the cache", old)
	insertChatMessage(t, d, watchman, "assistant", "the session says it dropped the cache", old)
	attachChatImage(t, d, watchman, owner, "shot.png")
	after := insertChatMessage(t, d, plain, "user", "after", old)

	got, err := d.ListChatTurnsForIdeas(0, cutoff.Format(time.RFC3339), 10)
	require.NoError(t, err)
	var ids []int64
	for _, g := range got {
		ids = append(ids, g.ID)
	}
	assert.Equal(t, []int64{before, after}, ids)
}

// TestListChatTurnsForIdeas_SkipsTuningChats: a tuning chat is never mined.
func TestListChatTurnsForIdeas_SkipsTuningChats(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	old := float64(cutoff.Add(-time.Hour).Unix())
	require.NoError(t, d.SetMediaStartAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)))

	plain := insertChatConversation(t, d, "", "")
	tuning := insertChatConversation(t, d, "analytics_tuning", "main")
	inboxTune := insertChatConversation(t, d, "inbox_tuning", "1")
	before := insertChatMessage(t, d, plain, "user", "we ship on Monday", old)
	insertChatMessage(t, d, tuning, "user", "решили: drop the cache", old)
	insertChatMessage(t, d, tuning, "assistant", "ok", old)
	insertChatMessage(t, d, inboxTune, "user", "решили: no briefs on weekends", old)
	insertChatMessage(t, d, inboxTune, "assistant", "ok", old)
	after := insertChatMessage(t, d, plain, "user", "after", old)

	got, err := d.ListChatTurnsForIdeas(0, cutoff.Format(time.RFC3339), 10)
	require.NoError(t, err)
	var ids []int64
	for _, g := range got {
		ids = append(ids, g.ID)
	}
	assert.Equal(t, []int64{before, after}, ids)
}

func TestKnowledgeVisibleIdeaCond(t *testing.T) {
	assert.Equal(t, "NOT (chat_born = 1 AND status IN ('proposed','not_now','rejected','dropped'))", KnowledgeVisibleIdeaCond(""))
	assert.Equal(t, "NOT (i.chat_born = 1 AND i.status IN ('proposed','not_now','rejected','dropped'))", KnowledgeVisibleIdeaCond("i"))

	d := openTestDB(t)
	for _, row := range []struct {
		title    string
		chatBorn int
		status   string
	}{
		{"mined proposal", 0, "proposed"},
		{"chat proposal", 1, "proposed"},
		{"chat approved", 1, "active"},
		{"chat rejected", 1, "rejected"},
		{"chat superseded", 1, "superseded"},
		{"chat reversed", 1, "reversed"},
	} {
		_, err := d.Exec(`INSERT INTO ideas (kind, title, chat_born, status) VALUES ('decision', ?, ?, ?)`, row.title, row.chatBorn, row.status)
		require.NoError(t, err)
	}
	rows, err := d.Query(`SELECT i.title FROM ideas i WHERE ` + KnowledgeVisibleIdeaCond("i") + ` ORDER BY i.id`)
	require.NoError(t, err)
	defer rows.Close()
	var titles []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		titles = append(titles, s)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"mined proposal", "chat approved", "chat superseded", "chat reversed"}, titles)
}

// attachChatImage stores an image attachment on a message; migration 00156's
// trigger opens its pending media item.
func attachChatImage(t *testing.T, d *DB, conv, msg int64, name string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
		VALUES (?, ?, ?, 'image/png', 3, ?, ?, 1)`, conv, msg, name, "/ws/chat_files/"+name, name)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func setChatImageStatus(t *testing.T, d *DB, attachment int64, status, title, body string) {
	t.Helper()
	_, err := d.Exec(`UPDATE media_items SET status = ?, title = ?, body = ? WHERE chat_attachment_id = ?`,
		status, title, body, attachment)
	require.NoError(t, err)
}

func TestListChatTurnsForIdeas_AppendsImageDescriptions(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	old := float64(cutoff.Add(-time.Hour).Unix())
	conv := insertChatConversation(t, d, "", "")
	msg := insertChatMessage(t, d, conv, "user", "see these", old)
	other := insertChatMessage(t, d, conv, "user", "no images", old)
	b := attachChatImage(t, d, conv, msg, "b.png")
	a := attachChatImage(t, d, conv, msg, "a.png")
	skipped := attachChatImage(t, d, conv, msg, "junk.png")
	// Attachment id order, not name order: b was stored first.
	setChatImageStatus(t, d, b, "ok", "Chart", "revenue by month")
	setChatImageStatus(t, d, a, "ok", "Error dialog", "disk full")
	setChatImageStatus(t, d, skipped, "unavailable", "", "")

	got, err := d.ListChatTurnsForIdeas(0, cutoff.Format(time.RFC3339), 10)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "see these", got[0].Text, "the typed text stays the owner's alone")
	assert.Equal(t, []string{
		`[image "b.png" — ` + ChatImageLabel + `: Chart — revenue by month]`,
		`[image "a.png" — ` + ChatImageLabel + `: Error dialog — disk full]`,
	}, got[0].ImageLines)
	assert.Empty(t, got[1].ImageLines)
	assert.Equal(t, other, got[1].ID)
	assert.Equal(t, "no images", got[1].Text)
}

// IDEA-01: the floor never passes material that is not complete.
func TestIdeas01_PendingChatImageHoldsTheFloor(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	old := float64(cutoff.Add(-time.Hour).Unix())
	conv := insertChatConversation(t, d, "", "")
	before := insertChatMessage(t, d, conv, "user", "before", old)
	held := insertChatMessage(t, d, conv, "user", "with a screenshot", old)
	after := insertChatMessage(t, d, conv, "user", "after", old)
	att := attachChatImage(t, d, conv, held, "shot.png")

	ids := func() []int64 {
		got, err := d.ListChatTurnsForIdeas(0, cutoff.Format(time.RFC3339), 10)
		require.NoError(t, err)
		var out []int64
		for _, g := range got {
			out = append(out, g.ID)
		}
		return out
	}
	assert.Equal(t, []int64{before}, ids(), "the turn and every later id wait while the image is pending")

	setChatImageStatus(t, d, att, "ok", "Chart", "numbers")
	assert.Equal(t, []int64{before, held, after}, ids())
	got, err := d.ListChatTurnsForIdeas(held-1, cutoff.Format(time.RFC3339), 10)
	require.NoError(t, err)
	assert.Equal(t, []string{`[image "shot.png" — ` + ChatImageLabel + `: Chart — numbers]`}, got[0].ImageLines)

	setChatImageStatus(t, d, att, "failed", "", "")
	got, err = d.ListChatTurnsForIdeas(held-1, cutoff.Format(time.RFC3339), 10)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "with a screenshot", got[0].Text, "a failed image holds nothing and adds no line")
	assert.Empty(t, got[0].ImageLines)
}

// The hold is bounded: it must never freeze mining when the describe pass
// cannot run (IDEA-01 floor honesty without a forever-stuck floor).
func TestIdeas01_ChatImageHoldIsBounded(t *testing.T) {
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	old := float64(cutoff.Add(-time.Hour).Unix())
	pastStart := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

	type setup func(t *testing.T, d *DB, conv, msg, att int64)
	for name, tc := range map[string]struct {
		ctx   string
		setup setup
	}{
		"holds when fresh, in range and in a plain chat": {setup: func(t *testing.T, d *DB, _, _, _ int64) {
			require.NoError(t, d.SetMediaStartAt(pastStart))
		}},
		"older than start_at does not hold": {setup: func(t *testing.T, d *DB, _, _, _ int64) {
			require.NoError(t, d.SetMediaStartAt(time.Now().Add(time.Hour)))
		}},
		"past the max age does not hold": {setup: func(t *testing.T, d *DB, _, _, att int64) {
			require.NoError(t, d.SetMediaStartAt(pastStart))
			_, err := d.Exec(`UPDATE media_items SET content_at = ? WHERE chat_attachment_id = ?`,
				mediaTime(time.Now().Add(-maxChatImageHold-time.Minute)), att)
			require.NoError(t, err)
		}},
		"an unavailable item does not hold": {setup: func(t *testing.T, d *DB, _, _, att int64) {
			require.NoError(t, d.SetMediaStartAt(pastStart))
			setChatImageStatus(t, d, att, "unavailable", "", "")
		}},
		"a code_question chat does not hold the main floor": {ctx: "code_question", setup: func(t *testing.T, d *DB, _, _, _ int64) {
			require.NoError(t, d.SetMediaStartAt(pastStart))
		}},
		"a spec review thread does not hold the main floor": {ctx: SpecReviewThreadContextType, setup: func(t *testing.T, d *DB, _, _, _ int64) {
			require.NoError(t, d.SetMediaStartAt(pastStart))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			plain := insertChatConversation(t, d, "", "")
			before := insertChatMessage(t, d, plain, "user", "before", old)
			conv := plain
			if tc.ctx != "" {
				conv = insertChatConversation(t, d, tc.ctx, "4:main.go")
			}
			msg := insertChatMessage(t, d, conv, "user", "with a screenshot", old)
			after := insertChatMessage(t, d, plain, "user", "after", old)
			att := attachChatImage(t, d, conv, msg, "shot.png")
			tc.setup(t, d, conv, msg, att)

			got, err := d.ListChatTurnsForIdeas(0, cutoff.Format(time.RFC3339), 10)
			require.NoError(t, err)
			var ids []int64
			for _, g := range got {
				ids = append(ids, g.ID)
			}
			if name == "holds when fresh, in range and in a plain chat" {
				assert.Equal(t, []int64{before}, ids)
				return
			}
			assert.Contains(t, ids, after, "mining goes on past the image")
			for _, g := range got {
				assert.Empty(t, g.ImageLines, "an undescribed image adds no line")
			}
		})
	}
}

func TestListChatTurnsForIdeas_AssistantTurnsGetNoImageLines(t *testing.T) {
	d := openTestDB(t)
	cutoff := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	conv := insertChatConversation(t, d, "", "")
	msg := insertChatMessage(t, d, conv, "assistant", "reply", float64(cutoff.Add(-time.Hour).Unix()))
	att := attachChatImage(t, d, conv, msg, "x.png")
	setChatImageStatus(t, d, att, "ok", "T", "B")
	got, err := d.ListChatTurnsForIdeas(0, cutoff.Format(time.RFC3339), 10)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Empty(t, got[0].ImageLines)
}

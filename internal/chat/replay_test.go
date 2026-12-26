package chat

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/harness/codex"
)

func msg(id int64, role, text, turn string) db.ChatMessage {
	return db.ChatMessage{ID: id, Role: role, Text: text, TurnID: turn, Status: "complete",
		ParentID: sql.NullInt64{Int64: id - 1, Valid: id > 1}}
}

func TestBuildReplay_Empty(t *testing.T) {
	assert.Equal(t, "", BuildReplay(nil, ReplayCapChars))
}

func TestBuildReplay_RendersRolesAndFrame(t *testing.T) {
	out := BuildReplay([]db.ChatMessage{
		msg(1, "user", "What slipped?", "t1"),
		msg(2, "assistant", "The refunds launch.", "t1"),
		msg(3, "system", "Action applied: created target", ""),
	}, ReplayCapChars)
	assert.True(t, strings.HasPrefix(out, replayHeader+"\n"))
	assert.True(t, strings.HasSuffix(out, replayFooter+"\n\n"), "the caller prepends it to the turn text")
	assert.Contains(t, out, "Owner: What slipped?\n")
	assert.Contains(t, out, "Assistant: The refunds launch.\n")
	assert.Contains(t, out, "System: Action applied: created target\n")
	assert.NotContains(t, out, "omitted")
}

// The empty partial reply the Desktop writes under a legacy unanswered owner
// question (and any other text-less, step-less reply) carries nothing and is
// not replayed as a blank "Assistant" line; a text-less reply WITH steps is.
func TestBuildReplaySteps_SkipsEmptyAssistantRows(t *testing.T) {
	placeholder := msg(2, "assistant", "", "t1")
	placeholder.Status = "partial"
	stepsOnly := msg(4, "assistant", "  ", "t2")
	stepsOnly.Status = "partial"
	out := BuildReplaySteps([]db.ChatMessage{
		msg(1, "user", "Legacy question", "t1"), placeholder,
		msg(3, "user", "Newer question", "t2"), stepsOnly,
	}, map[int64][]string{4: {"search_knowledge: 2 hits"}}, ReplayCapChars)
	assert.Equal(t, 1, strings.Count(out, "Assistant"), "only the reply with steps is replayed: %q", out)
	assert.Contains(t, out, "Owner: Legacy question\nOwner: Newer question\n")
	assert.Contains(t, out, "search_knowledge: 2 hits")
	assert.NotContains(t, out, "omitted")

	lone := msg(1, "assistant", "", "t1")
	assert.Equal(t, "", BuildReplay([]db.ChatMessage{lone}, ReplayCapChars), "nothing left to say → no block")
}

func TestBuildReplay_MarksStoppedAnswers(t *testing.T) {
	m := msg(2, "assistant", "Half an answer", "t1")
	m.Status = "partial"
	out := BuildReplay([]db.ChatMessage{msg(1, "user", "q", "t1"), m}, ReplayCapChars)
	assert.Contains(t, out, "Assistant (stopped early): Half an answer")
}

func TestBuildReplaySteps_OneLinePerStep(t *testing.T) {
	out := BuildReplaySteps([]db.ChatMessage{msg(1, "user", "q", "t1"), msg(2, "assistant", "a", "t1")},
		map[int64][]string{2: {"search_knowledge: 3 results", "get_jira_issue (failed): no such issue"}}, ReplayCapChars)
	assert.Contains(t, out, "Assistant: a\n  · step: search_knowledge: 3 results\n  · step: get_jira_issue (failed): no such issue\n")
}

func TestBuildReplay_CapKeepsNewestAndCountsOmitted(t *testing.T) {
	var path []db.ChatMessage
	for i := int64(1); i <= 10; i++ {
		path = append(path, msg(i, "user", strings.Repeat("x", 90)+string(rune('a'+i-1)), "t"))
	}
	out := BuildReplay(path, 300) // each entry ≈ 98 runes + newline → three fit
	assert.Contains(t, out, "[7 earlier messages omitted — get_chat_history reads them, list_chat_artifacts lists the artifacts]")
	assert.Contains(t, out, strings.Repeat("x", 90)+"j", "the newest message is kept")
	assert.NotContains(t, out, strings.Repeat("x", 90)+"g")
}

func TestBuildReplay_SingleHugeMessageIsTruncatedNotDropped(t *testing.T) {
	out := BuildReplay([]db.ChatMessage{msg(1, "user", strings.Repeat("я", 50_000), "t")}, ReplayCapChars)
	body := strings.TrimSuffix(strings.TrimPrefix(out, replayHeader+"\n"), replayFooter+"\n\n")
	assert.LessOrEqual(t, utf8.RuneCountInString(body), ReplayCapChars+1)
	assert.Contains(t, out, "Owner: яяя")
	assert.True(t, utf8.ValidString(out))
}

func TestHistoryBefore_DropsTheCurrentTurn(t *testing.T) {
	path := []db.ChatMessage{msg(1, "user", "a", "t1"), msg(2, "assistant", "b", "t1"), msg(3, "user", "c", "t2")}
	assert.Len(t, HistoryBefore(path, "t2"), 2, "the user message persisted before the turn is not replayed twice")
	assert.Len(t, HistoryBefore(path, "t9"), 3)
	assert.Len(t, HistoryBefore(path, ""), 3)
	assert.Empty(t, HistoryBefore([]db.ChatMessage{msg(1, "user", "c", "t2")}, "t2"))
}

// TestHistoryBefore_RegenerateDoesNotDuplicateOwnerQuestion pins preflight
// ruling A13: on regenerate the owner's message row is reused under the OLD
// turn id (t1) and only a new assistant row is inserted under the NEW turn id
// (t2). HistoryBefore(path, "t2") strips the trailing assistant(t2) row by
// turn id as usual, but must also drop the now-trailing user(t1) row — it is
// the same text as the turn about to be sent, so replaying it would duplicate
// the owner's question.
func TestHistoryBefore_RegenerateDoesNotDuplicateOwnerQuestion(t *testing.T) {
	path := []db.ChatMessage{msg(1, "user", "q", "t1"), msg(2, "assistant", "", "t2")}
	before := HistoryBefore(path, "t2")
	assert.Empty(t, before, "both the pending regenerate answer and the reused owner question are excluded")
}

func TestReplayFromDB_UsesActivePathAndSteps(t *testing.T) {
	d := db.OpenTestDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
	require.NoError(t, err)
	conv, err := res.LastInsertId()
	require.NoError(t, err)
	insert := func(parent any, role, text, turn string) int64 {
		r, err := d.Exec(`INSERT INTO chat_messages (conversation_id, parent_id, role, text, turn_id, created_at)
			VALUES (?, ?, ?, ?, ?, 1)`, conv, parent, role, text, turn)
		require.NoError(t, err)
		id, err := r.LastInsertId()
		require.NoError(t, err)
		return id
	}
	q := insert(nil, "user", "what slipped?", "t1")
	a := insert(q, "assistant", "refunds", "t1")
	insert(a, "user", "why?", "t2") // the running turn, persisted before it was sent
	_, err = d.Exec(`INSERT INTO chat_turn_steps (message_id, seq, tool_id, name, ok, summary, started_at)
		VALUES (?, 1, 'x', 'search_knowledge', 1, '2 results', 1)`, a)
	require.NoError(t, err)

	out, err := ReplayFromDB(d, conv, "t2", nil)
	require.NoError(t, err)
	assert.Contains(t, out, "Owner: what slipped?")
	assert.Contains(t, out, "  · step: search_knowledge: 2 results")
	assert.NotContains(t, out, "why?", "the running turn is sent as the turn text, not replayed")
}

func TestReplayFailedEmptyAssistantIncludesOnlyPriorPathReceipts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	_, err = d.Exec(`INSERT INTO chat_conversations(id,created_at,updated_at) VALUES(1,1,1),(2,1,1)`)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO chat_messages(id,conversation_id,parent_id,role,text,turn_id,status,created_at) VALUES
 (1,1,NULL,'user','previous question','prior','complete',1),
 (2,1,1,'assistant','','prior','error',2),
 (3,1,2,'user','current question','current','complete',3),
 (4,1,3,'assistant','','current','partial',4),
 (5,1,1,'assistant','abandoned','branch','complete',5)`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id=4 WHERE id=1`)
	require.NoError(t, err)
	receipt, err := d.InsertAgentAction(db.AgentAction{Tool: "create_target", ArgsJSON: `{"secret":"do not replay"}`, Reason: "private reason", Surface: "main", ConversationID: 1, TurnID: "prior"})
	require.NoError(t, err)
	_, err = d.TransitionAgentAction(receipt, []string{"pending"}, "failed", `{"secret":"private result"}`, "private error")
	require.NoError(t, err)
	for _, a := range []db.AgentAction{
		{Tool: "current_tool", ConversationID: 1, TurnID: "current"},
		{Tool: "branch_tool", ConversationID: 1, TurnID: "branch"},
		{Tool: "other_conversation", ConversationID: 2, TurnID: "prior"},
	} {
		a.ArgsJSON = "{}"
		_, err = d.InsertAgentAction(a)
		require.NoError(t, err)
	}
	require.NoError(t, d.Close())
	d, err = db.Open(path)
	require.NoError(t, err)
	out, err := ReplayFromDB(d, 1, "current", nil)
	require.NoError(t, err)
	require.Contains(t, out, "create_target: failed")
	require.Contains(t, out, "persisted receipt; do not repeat")
	require.Contains(t, out, "result recorded; error recorded")
	for _, s := range []string{"current_tool", "branch_tool", "other_conversation", "current question", "private", "do not replay", "abandoned"} {
		require.NotContains(t, out, s)
	}
	// Regenerate removes both the new assistant and reused owner row. A receipt
	// belonging to that owner turn cannot become prior history accidentally.
	_, err = d.Exec(`DELETE FROM chat_messages WHERE id=5`)
	require.NoError(t, err)
	_, err = d.Exec(`UPDATE chat_messages SET turn_id='regenerate' WHERE id=4`)
	require.NoError(t, err)
	out, err = ReplayFromDB(d, 1, "regenerate", nil)
	require.NoError(t, err)
	require.NotContains(t, out, "current_tool")
	require.NotContains(t, out, "current question")
}

// Earlier turns' text files are replayed newest first within the byte
// budget; what does not fit, an image and a file gone from disk are named
// with the reason instead, and the running turn's files are never replayed.
func TestReplayFiles_NewestFirstWithinBudget(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, data, 0o600))
		return p
	}
	hist := []db.ChatMessage{
		msg(1, "user", "old", "t1"), msg(2, "assistant", "ok", "t1"),
		msg(3, "user", "new", "t2"), msg(4, "assistant", "ok", "t2"),
	}
	files := map[int64][]db.ChatProjectFile{
		1: {{Name: "old.csv", Mime: "text/csv", Path: write("old.csv", []byte(strings.Repeat("o", 60)))}},
		3: {
			{Name: "new.csv", Mime: "text/csv", Path: write("new.csv", []byte(strings.Repeat("n", 60)))},
			{Name: "shot.png", Mime: "image/png", Path: write("shot.png", fixturePNG)},
			{Name: "gone.txt", Mime: "text/plain", Path: filepath.Join(dir, "gone.txt")},
		},
	}
	out, _ := replayFiles(hist, files, nil, 100)
	assert.True(t, strings.HasPrefix(out, replayFilesHeader+"\n"), out)
	assert.True(t, strings.HasSuffix(out, replayFilesFooter+"\n\n"), out)
	assert.Contains(t, out, "<file name=\"new.csv\">\n"+strings.Repeat("n", 60)+"\n</file>")
	assert.NotContains(t, out, strings.Repeat("o", 60), "the older file is over the budget")
	assert.Contains(t, out, `[file "old.csv" not replayed: over the replay's 100-byte budget for earlier files]`)
	assert.Contains(t, out, `[file "shot.png" not replayed: images and PDFs are not replayed]`)
	assert.Contains(t, out, `[file "gone.txt" not replayed: file not found or unreadable]`)
	assert.Less(t, strings.Index(out, "new.csv"), strings.Index(out, "old.csv"), "newest first")

	none, _ := replayFiles(hist, nil, nil, 100)
	assert.Empty(t, none, "no files → no block")
}

func TestReplayFromDB_ReplaysEarlierTextFiles(t *testing.T) {
	d, conv := seedConversation(t)
	ids := map[string]int64{}
	for _, turn := range []string{"t1", "t2"} {
		var id int64
		require.NoError(t, d.QueryRow(`SELECT id FROM chat_messages WHERE role = 'user' AND turn_id = ?`, turn).Scan(&id))
		ids[turn] = id
	}
	linkAttachment(t, d, conv, ids["t1"], "a.csv", "text/csv", writeAttachmentFixture(t, "a.csv", []byte("a,b\n1,2")))
	linkAttachment(t, d, conv, ids["t2"], "now.csv", "text/csv", writeAttachmentFixture(t, "now.csv", []byte("sent with the running turn")))

	out, err := ReplayFromDB(d, conv, "t2", nil)
	require.NoError(t, err)
	assert.Contains(t, out, "<file name=\"a.csv\">\na,b\n1,2\n</file>")
	assert.NotContains(t, out, "now.csv", "the running turn's files travel with the turn, not the replay")
	assert.Less(t, strings.Index(out, replayFilesFooter), strings.Index(out, replayHeader), "files first, the transcript ends the block")
}

// A file sent again shares its stored copy (one per content): it is replayed
// once, at its newest place, never inlined twice or noted as over the budget.
func TestReplayFiles_ResentFileIsReplayedOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.csv")
	require.NoError(t, os.WriteFile(p, []byte(strings.Repeat("a", 60)), 0o600))
	f := db.ChatProjectFile{Name: "a.csv", Mime: "text/csv", Path: p, Size: 60}
	hist := []db.ChatMessage{msg(1, "user", "here", "t1"), msg(2, "assistant", "ok", "t1"), msg(3, "user", "again", "t2")}
	out, _ := replayFiles(hist, map[int64][]db.ChatProjectFile{1: {f}, 3: {f}}, nil, 100)
	assert.Equal(t, 1, strings.Count(out, `<file name="a.csv">`), out)
	assert.NotContains(t, out, "not replayed")
}

// The stored size rules a file out before it is read.
func TestReplayFiles_StoredSizeOverBudgetIsNotRead(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "big.csv") // never created: a read would say "unreadable"
	hist := []db.ChatMessage{msg(1, "user", "here", "t1")}
	out, _ := replayFiles(hist, map[int64][]db.ChatProjectFile{1: {{Name: "big.csv", Mime: "text/csv", Path: gone, Size: 101}}}, nil, 100)
	assert.Contains(t, out, `[file "big.csv" not replayed: over the replay's 100-byte budget for earlier files]`)
}

// A file the owner attaches again with the running turn travels inlined
// with the turn: the replay leaves it out instead of sending it twice.
func TestReplayFromDB_FileResentWithTheTurnIsNotReplayed(t *testing.T) {
	d, conv := seedConversation(t)
	var id int64
	require.NoError(t, d.QueryRow(`SELECT id FROM chat_messages WHERE role = 'user' AND turn_id = 't1'`).Scan(&id))
	p := writeAttachmentFixture(t, "a.csv", []byte("a,b\n1,2"))
	linkAttachment(t, d, conv, id, "a.csv", "text/csv", p)

	out, err := ReplayFromDB(d, conv, "t2", []Attachment{{Path: p, Mime: "text/csv", Name: "a.csv"}})
	require.NoError(t, err)
	assert.NotContains(t, out, `<file name="a.csv">`)
	assert.NotContains(t, out, "not replayed")
	assert.Contains(t, out, "  · attached: a.csv", "the transcript still says where it was first sent")
}

// The files a replay leaves out are counted by class for the log line
// (counts only, FILES-01): gone or unreadable, refused (here: not UTF-8);
// images and PDFs, left out on purpose, and budget misses are not counted.
func TestReplayFiles_CountsLeftOutFiles(t *testing.T) {
	dir := t.TempDir()
	png := filepath.Join(dir, "shot.png")
	require.NoError(t, os.WriteFile(png, fixturePNG, 0o600))
	latin := filepath.Join(dir, "latin1.txt")
	require.NoError(t, os.WriteFile(latin, []byte("caf\xe9 au lait"), 0o600))
	hist := []db.ChatMessage{msg(1, "user", "here", "t1")}
	_, skips := replayFiles(hist, map[int64][]db.ChatProjectFile{1: {
		{Name: "secret-plan.txt", Mime: "text/plain", Path: filepath.Join(dir, "secret-plan.txt")},
		{Name: "gone.csv", Mime: "text/csv", Path: filepath.Join(dir, "gone.csv")},
		{Name: "latin1.txt", Mime: "text/plain", Path: latin},
		{Name: "shot.png", Mime: "image/png", Path: png},
		{Name: "big.csv", Mime: "text/csv", Path: filepath.Join(dir, "big.csv"), Size: 101},
	}}, nil, 100)
	assert.Equal(t, replaySkips{unreadable: 2, rejected: 1}, skips)
}

// The turn backend hands the turn's attachments to the replay: a file sent
// again with the turn reaches codex once, inlined with the turn.
func TestTurnBackend_ResentFileReachesTheProviderOnce(t *testing.T) {
	d, conv := seedConversation(t)
	var id int64
	require.NoError(t, d.QueryRow(`SELECT id FROM chat_messages WHERE role = 'user' AND turn_id = 't1'`).Scan(&id))
	p := writeAttachmentFixture(t, "a.csv", []byte("a,b\n1,2"))
	linkAttachment(t, d, conv, id, "a.csv", "text/csv", p)
	stdin := filepath.Join(t.TempDir(), "stdin")
	bin := filepath.Join(t.TempDir(), "codex")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"+
		`if [ "$1" = --version ]; then echo 'codex-cli 0.166.0'; exit; fi`+"\n"+
		"cat > '"+stdin+"'\n"+
		`echo '{"type":"item.completed","item":{"id":"i0","type":"agent_message","text":"ok"}}'`+"\n"+
		`echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'`+"\n"), 0o755))

	h := startSession(t, NewTurnBackend(codex.NewClient("gpt-x", "", bin), d, conv), nil)
	h.next(EventSessionReady)
	h.send(Command{Type: CommandTurn, TurnID: "t2", Text: "again", Attachments: []Attachment{{Path: p, Mime: "text/csv", Name: "a.csv"}}})
	h.next(EventTurnDone)
	require.NoError(t, h.finish())
	sent, err := os.ReadFile(stdin)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(sent), `<file name="a.csv">`), string(sent))
}

func head(key string, version int) db.ChatArtifactHead {
	return db.ChatArtifactHead{Key: key, Version: version}
}

func TestBuildReplay_ArtifactVersionLines(t *testing.T) {
	path := []db.ChatMessage{msg(1, "user", "q", "t1"), msg(2, "assistant", "here it is", "t1")}
	build := func(current []db.ChatArtifactHead, shown map[int64]map[string]int, p []db.ChatMessage, capChars int) string {
		return buildReplay(p, nil, nil, replayArtifacts{current: current, byMsg: shown}, capChars)
	}
	const line = `artifact "q4" is now at v5; read it with get_chat_artifact` + "\n"

	t.Run("the history shows v4, v5 is current", func(t *testing.T) {
		out := build([]db.ChatArtifactHead{head("q4", 5)}, map[int64]map[string]int{2: {"q4": 4}}, path, ReplayCapChars)
		assert.Contains(t, out, "Assistant: here it is\n"+line+replayFooter, "the line closes the transcript")
	})
	t.Run("the history shows v5", func(t *testing.T) {
		out := build([]db.ChatArtifactHead{head("q4", 5)}, map[int64]map[string]int{2: {"q4": 5}}, path, ReplayCapChars)
		assert.NotContains(t, out, "is now at")
	})
	t.Run("an artifact the history does not show has no line", func(t *testing.T) {
		out := build([]db.ChatArtifactHead{head("other", 3)}, map[int64]map[string]int{2: {"q4": 5}}, path, ReplayCapChars)
		assert.NotContains(t, out, "is now at")
	})
	t.Run("the newest shown version of a key counts", func(t *testing.T) {
		p := []db.ChatMessage{msg(1, "user", "q", "t1"), msg(2, "assistant", "a", "t1"), msg(3, "assistant", "b", "t2")}
		out := build([]db.ChatArtifactHead{head("q4", 5)}, map[int64]map[string]int{2: {"q4": 2}, 3: {"q4": 5}}, p, ReplayCapChars)
		assert.NotContains(t, out, "is now at")
	})
	t.Run("a message the cap dropped shows nothing", func(t *testing.T) {
		p := []db.ChatMessage{msg(1, "assistant", "old "+strings.Repeat("x", 200), "t1"), msg(2, "user", strings.Repeat("y", 200), "t2")}
		out := build([]db.ChatArtifactHead{head("q4", 5)}, map[int64]map[string]int{1: {"q4": 4}}, p, 300)
		assert.Contains(t, out, "earlier messages omitted")
		assert.NotContains(t, out, "is now at")
	})
	t.Run("25 keys: the 20 newest", func(t *testing.T) {
		var current []db.ChatArtifactHead
		shown := map[string]int{}
		for i := range 25 {
			k := fmt.Sprintf("k%02d", i) // newest first, as CurrentChatArtifacts returns them
			current = append(current, head(k, 2))
			shown[k] = 1
		}
		assert.Len(t, artifactVersionLines(current, shown), 20)
		assert.Contains(t, artifactVersionLines(current, shown)[19], `"k19"`)
	})
	t.Run("the lines are paid for inside the cap", func(t *testing.T) {
		current, byKey := staleKeys(25)
		const capChars = 2000
		lineRunes := utf8.RuneCountInString(strings.Join((replayArtifacts{current: current, byMsg: map[int64]map[string]int{2: byKey}}).lines([]int64{2}), ""))
		// The older message fits only when the lines are not paid for.
		older := strings.Repeat("o", capChars-lineRunes/2-len("Assistant: a\n")-len("Owner: \n"))
		p := []db.ChatMessage{msg(1, "user", older, "t1"), msg(2, "assistant", "a", "t1")}
		out := build(current, map[int64]map[string]int{2: byKey}, p, capChars)
		assert.Contains(t, out, "1 earlier messages omitted", "the older message made room for the lines")
		assert.Contains(t, out, `artifact "k00" is now at v2`)
		assert.LessOrEqual(t, utf8.RuneCountInString(replayBody(out)), capChars)
	})
	t.Run("a newest message over the cap is truncated beside the lines", func(t *testing.T) {
		current, byKey := staleKeys(25)
		const capChars = 2000
		p := []db.ChatMessage{msg(2, "assistant", strings.Repeat("z", 3*capChars), "t1")}
		out := build(current, map[int64]map[string]int{2: byKey}, p, capChars)
		assert.Contains(t, out, `artifact "k19" is now at v2`)
		assert.NotContains(t, out, `"k20"`)
		assert.LessOrEqual(t, utf8.RuneCountInString(replayBody(out)), capChars)
	})
	t.Run("a dropped message cannot swap short lines for longer ones", func(t *testing.T) {
		// Five short keys shown only in the older message, then 20 long keys
		// shown in the newer one: dropping the older one puts 20 long lines in.
		const capChars = 6000
		long := strings.Repeat("L", 150)
		var current []db.ChatArtifactHead
		older, newer := map[string]int{}, map[string]int{}
		for i := range 5 {
			k := fmt.Sprintf("s%d", i)
			current = append(current, head(k, 2))
			older[k] = 1
		}
		for i := range 20 {
			k := fmt.Sprintf("%s%02d", long, i)
			current = append(current, head(k, 2))
			newer[k] = 1
		}
		byMsg := map[int64]map[string]int{1: older, 2: newer}
		art := replayArtifacts{current: current, byMsg: byMsg}
		fullRunes := utf8.RuneCountInString(strings.Join(art.lines([]int64{1, 2}), ""))
		body := capChars - fullRunes - 50 - len("Assistant: \n")
		p := []db.ChatMessage{msg(1, "user", strings.Repeat("o", 300), "t1"), msg(2, "assistant", strings.Repeat("n", body), "t1")}
		out := build(current, byMsg, p, capChars)
		assert.Contains(t, out, "1 earlier messages omitted")
		assert.Contains(t, out, strings.Repeat("L", 150)+"19\" is now at")
		assert.LessOrEqual(t, utf8.RuneCountInString(replayBody(out)), capChars)
	})
	t.Run("a key whose newest message shows the current version costs nothing", func(t *testing.T) {
		const capChars = 2000
		current, _ := staleKeys(5)
		byMsg := map[int64]map[string]int{1: {}, 2: {}}
		for _, h := range current {
			byMsg[1][h.Key] = 1 // v1 in the old reply
			byMsg[2][h.Key] = 2 // the current version in the newest
		}
		p := []db.ChatMessage{msg(1, "assistant", "old", "t1"), msg(2, "assistant", strings.Repeat("n", capChars-len("Assistant: \n")-len("Assistant: old\n")), "t2")}
		out := build(current, byMsg, p, capChars)
		assert.NotContains(t, out, "earlier messages omitted")
		assert.NotContains(t, out, "is now at")
		assert.Contains(t, out, strings.Repeat("n", 100), "the newest reply is whole")
		assert.Equal(t, 0, replayArtifacts{current: current, byMsg: byMsg}.reserve([]int64{1, 2}))
	})
	t.Run("a key the history holds only through an edit has a line", func(t *testing.T) {
		out := build([]db.ChatArtifactHead{head("q4", 2)}, map[int64]map[string]int{2: {"q4": 0}}, path, ReplayCapChars)
		assert.Contains(t, out, `artifact "q4" is now at v2`)
	})
}

// staleKeys is n keys at v2 and, for message 2's view, v1 of each.
func staleKeys(n int) ([]db.ChatArtifactHead, map[string]int) {
	var current []db.ChatArtifactHead
	byKey := map[string]int{}
	for i := range n {
		k := fmt.Sprintf("k%02d", i)
		current = append(current, head(k, 2))
		byKey[k] = 1
	}
	return current, byKey
}

// replayBody is the transcript between the header and the footer, without
// the "N earlier messages omitted" notice, which the cap never counted.
func replayBody(out string) string {
	body := strings.TrimSuffix(strings.TrimPrefix(out, replayHeader+"\n"), replayFooter+"\n\n")
	if strings.HasPrefix(body, "[") {
		_, body, _ = strings.Cut(body, "\n")
	}
	return body
}

func TestArtifactVersionLines_KeyIsPrintedAsStored(t *testing.T) {
	line := func(key string) string {
		got := artifactVersionLines([]db.ChatArtifactHead{head(key, 3)}, map[string]int{key: 1})
		require.Len(t, got, 1)
		assert.NotContains(t, got[0], "\n", "one line")
		return got[0]
	}
	assert.Equal(t, `artifact "q4" is now at v3; read it with get_chat_artifact`, line("q4"))
	assert.Equal(t, `artifact "a\"b" is now at v3; read it with get_chat_artifact`, line(`a"b`), "a quote is escaped, not replaced")
	assert.Equal(t, `artifact "a  b" is now at v3; read it with get_chat_artifact`, line("a  b"), "spaces are kept")
	assert.Equal(t, `artifact "a\nb" is now at v3; read it with get_chat_artifact`, line("a\nb"))
	unprintable := line(strings.Repeat("\u00a0", 100)) // 6 runes each once quoted
	assert.Contains(t, unprintable, "list_chat_artifacts")
	assert.Less(t, utf8.RuneCountInString(unprintable), 200)
	long := line(strings.Repeat("k", 201))
	assert.Contains(t, long, "list_chat_artifacts")
	assert.NotContains(t, long, strings.Repeat("k", 50), "no altered key")
	titled := artifactVersionLine(db.ChatArtifactHead{Key: strings.Repeat("k", 201), Title: strings.Repeat("\u00a0", 40), Version: 3})
	assert.Less(t, utf8.RuneCountInString(titled), 200, "the quoted title is bounded too")
}

// The number comes from the visible branch: v5 on another branch is not the
// current version, and an owner's edit of the shown answer is.
func TestReplayFromDB_VersionOnBranch(t *testing.T) {
	d := db.OpenTestDB(t)
	res, err := d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
	require.NoError(t, err)
	conv, _ := res.LastInsertId()
	insert := func(parent any, role, text, turn string) int64 {
		r, err := d.Exec(`INSERT INTO chat_messages (conversation_id, parent_id, role, text, turn_id, created_at)
			VALUES (?, ?, ?, ?, ?, 1)`, conv, parent, role, text, turn)
		require.NoError(t, err)
		id, _ := r.LastInsertId()
		return id
	}
	art := func(msgID int64, version int, edited bool) {
		_, err := d.Exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, content, edited, created_at)
			VALUES (?, ?, 'q4', ?, 'document', 'x', ?, ?)`, conv, msgID, version, edited, version)
		require.NoError(t, err)
	}
	u1 := insert(nil, "user", "write q4", "t1")
	a2 := insert(u1, "assistant", "done", "t1")
	art(a2, 4, false)
	insert(a2, "user", "again", "t2") // the running turn
	a4 := insert(u1, "assistant", "another take", "t1b")
	art(a4, 5, false) // v5 sits on a branch the owner does not see
	_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = (SELECT MAX(id) FROM chat_messages WHERE role = 'user' AND parent_id = ?) WHERE id = ?`, a2, conv)
	require.NoError(t, err)

	out, err := ReplayFromDB(d, conv, "t2", nil)
	require.NoError(t, err)
	assert.NotContains(t, out, "is now at", "v5 is on another branch: v4 is current here")

	art(a2, 6, true) // the owner's edit of v4's answer makes v6 here
	out, err = ReplayFromDB(d, conv, "t2", nil)
	require.NoError(t, err)
	assert.Contains(t, out, `artifact "q4" is now at v6; read it with get_chat_artifact`)
}

// Only a version whose whole text is in the message counts as shown: a
// version made by artifact_edit leaves the old fence and a receipt.
func TestReplayFromDB_EditedVersionIsNotShown(t *testing.T) {
	setup := func(t *testing.T) (d *db.DB, conv, a2 int64, add func(msgID int64, version int, passages any)) {
		d = db.OpenTestDB(t)
		res, err := d.Exec(`INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 1, 1)`)
		require.NoError(t, err)
		conv, _ = res.LastInsertId()
		insert := func(parent any, role, text, turn string) int64 {
			r, err := d.Exec(`INSERT INTO chat_messages (conversation_id, parent_id, role, text, turn_id, created_at)
				VALUES (?, ?, ?, ?, ?, 1)`, conv, parent, role, text, turn)
			require.NoError(t, err)
			id, _ := r.LastInsertId()
			return id
		}
		u1 := insert(nil, "user", "write q4", "t1")
		a2 = insert(u1, "assistant", "done", "t1")
		u3 := insert(a2, "user", "tweak it", "t2")
		a4 := insert(u3, "assistant", "tweaked", "t2")
		u5 := insert(a4, "user", "again", "t3") // the running turn
		_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, u5, conv)
		require.NoError(t, err)
		add = func(msgID int64, version int, passages any) {
			_, err := d.Exec(`INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, content, edit_passages, created_at)
				VALUES (?, ?, 'q4', ?, 'document', 'x', ?, ?)`, conv, msgID, version, passages, version)
			require.NoError(t, err)
		}
		return d, conv, a2, add
	}
	const line = `artifact "q4" is now at v2; read it with get_chat_artifact`

	t.Run("an edit in the same answer", func(t *testing.T) {
		d, conv, a2, add := setup(t)
		add(a2, 1, nil)
		add(a2, 2, 1)
		out, err := ReplayFromDB(d, conv, "t3", nil)
		require.NoError(t, err)
		assert.Contains(t, out, line)
	})
	t.Run("a key held only through an edit", func(t *testing.T) {
		d, conv, a2, add := setup(t)
		add(a2, 2, 1)
		out, err := ReplayFromDB(d, conv, "t3", nil)
		require.NoError(t, err)
		assert.Contains(t, out, line)
	})
	t.Run("an edit, then the same key written in full", func(t *testing.T) {
		d, conv, a2, add := setup(t)
		add(a2, 1, nil)
		add(a2, 2, 1) // approved late, under the first answer
		var a4 int64
		require.NoError(t, d.QueryRow(`SELECT id FROM chat_messages WHERE conversation_id = ? AND turn_id = 't2' AND role = 'assistant'`, conv).Scan(&a4))
		add(a4, 3, nil)
		out, err := ReplayFromDB(d, conv, "t3", nil)
		require.NoError(t, err)
		assert.NotContains(t, out, "is now at", "the later full text is the current version")
	})
}

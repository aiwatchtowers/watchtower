package cmd

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/memory"
)

// processed is the word every processed text of seedProcessed holds. An answer
// with it came from a seeded row: it is not empty and not a refusal.
const processed = "zephyr"

// seedProcessed fills the places of processed text, beside the raw text of
// seedTools: what the AI wrote, the owner's own rows, a workbench with its
// sessions, asks and reviews, a chat, issues and memory pages. It returns the
// workbench.
func seedProcessed(t *testing.T, e *proofEnv) int64 {
	t.Helper()
	now := time.Now()
	at := utc(now)
	today := now.Format("2006-01-02")
	owner, err := e.d.RequireOwner()
	require.NoError(t, err)
	list := func(key string) string { return fmt.Sprintf(`[{%q:%q}]`, key, processed) }

	// The owner's targets: one made from the marked Inbox message, and one on
	// the board of the workbench.
	wb := proofWorkbench(t, e)
	const target = `INSERT INTO targets (text, intent, notes, next_step, sub_items, level, period_start, period_end, status, priority, ownership, source_type, source_id, project_id)
		VALUES (?, 'why', ?, ?, ?, 'day', ?, ?, 'todo', 'high', 'mine', ?, ?, ?)`
	step := fmt.Sprintf(`{"text":%q}`, processed+" step")
	e.add(t, "target", target, processed+" target", fmt.Sprintf(`[{"text":%q,"created_at":%q}]`, processed+" note", at), step, list("text"),
		today, today, "inbox", e.id("inbox slack"), nil)
	e.add(t, "board target", target, processed+" target", "[]", step, "[]", today, today, "manual", "", wb)
	e.exec(t, `UPDATE inbox_items SET target_id = ? WHERE id = ?`, e.ids["target"], e.ids["inbox slack"])

	// What the AI wrote.
	midnight := now.UTC().Truncate(24 * time.Hour) // `people` shows the week that ends there
	e.exec(t, `INSERT INTO people_cards (user_id, period_from, period_to, message_count, summary, communication_style) VALUES ('U002', ?, ?, 5, ?, 'direct')`,
		midnight.AddDate(0, 0, -7).Unix(), midnight.Unix(), processed)
	e.exec(t, `INSERT INTO briefings (user_id, date, attention) VALUES (?, ?, ?)`, owner.ID, today, list("text"))
	plan := e.add(t, "plan", `INSERT INTO day_plans (user_id, plan_date, generated_at) VALUES (?, ?, ?)`, owner.ID, today, at)
	e.exec(t, `INSERT INTO day_plan_items (day_plan_id, kind, source_type, title) VALUES (?, 'backlog', 'manual', ?)`, plan, processed)
	e.add(t, "catchup", `INSERT INTO catchup_recaps (period_from, period_to, status, tldr, body_json) VALUES (?, ?, 'ready', ?, ?)`,
		now.Add(-time.Hour).Unix(), now.Unix(), processed,
		`{"topics":[{"title":"`+processed+`","narrative":"agreed","refs":[{"area":"inbox","id":`+e.id("inbox slack")+`}]}]}`)
	decisions := fmt.Sprintf(`[{"text":%q,"by":"@bob","message_ts":"1.1"}]`, processed)
	e.exec(t, `UPDATE digests SET summary = ?, decisions = ?`, processed+" summary", decisions)
	e.exec(t, `UPDATE digest_topics SET title = ?, decisions = ?`, processed+" topic", decisions)
	e.exec(t, `UPDATE ideas SET title = title || ' ' || ?`, processed)
	e.exec(t, `UPDATE tracks SET text = ?`, processed+" track")
	require.NoError(t, e.d.SetStyleProfile(processed))
	e.exec(t, `UPDATE slack_accounts SET team_name = ?`, processed)
	e.exec(t, `INSERT INTO track_events (track_id, summary, source_type, source_id, source_refs) VALUES (?, ?, 'inbox', ?, '[{"kind":"inbox","id":1}]')`,
		e.ids["track"], processed, e.id("inbox slack"))
	require.NoError(t, e.d.SaveMeetingPrepCache(db.MeetingPrepCache{EventID: "evt",
		ResultJSON: fmt.Sprintf(`{"event_id":"evt","title":"Budget sync","start_time":%q,"talking_points":%s}`, at, list("text"))}))

	// The owner's day and profile.
	e.exec(t, `INSERT INTO calendar_events (id, calendar_id, title, start_time, end_time, attendees) VALUES ('next', 'primary', ?, ?, ?,
		'[{"email":"bob@example.com","display_name":"Bob","slack_user_id":"U002"}]')`, processed+" sync", utc(now.Add(time.Hour)), utc(now.Add(2*time.Hour)))
	e.exec(t, `UPDATE calendar_events SET title = ? WHERE id = 'evt'`, processed+" review")
	e.exec(t, `INSERT INTO meeting_notes (event_id, type, text) VALUES ('evt', 'note', ?)`, processed)
	e.exec(t, `INSERT INTO user_profile (slack_user_id, role) VALUES (?, ?)`, owner.ID, processed)
	e.exec(t, `INSERT INTO reminders (note, remind_at) VALUES (?, ?)`, processed, utc(now.Add(time.Hour)))
	e.exec(t, `INSERT INTO reaction_commands (account_id, channel_id, message_ts, emoji, status) VALUES (1, 'C1', '1.1', ?, 'dispatched')`, processed)
	require.NoError(t, e.d.UpsertUser(db.User{ID: "U003", Name: processed}))
	require.NoError(t, e.d.UpsertChannel(db.Channel{ID: "C3", Name: processed, Type: "public"}))
	e.exec(t, `UPDATE automations SET name = ?`, processed)
	e.exec(t, `INSERT INTO inbox_folders (kind, parent_id, slug, title) SELECT 'owner', id, 'acme', ? FROM inbox_folders WHERE kind = 'root'`, processed)

	seedTrackers(t, e, at)
	seedWorkbenchRows(t, e, wb, at)

	// A chat: a turn of a cloud model, and one of the model on this Mac.
	conv := e.add(t, "conversation", `INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('Planning', 1, 1)`)
	e.exec(t, `INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, provider, created_at) VALUES (1, ?, NULL, 'user', ?, NULL, 1),
		(2, ?, 1, 'assistant', ?, 'claude', 2), (3, ?, 2, 'user', 'and the budget?', NULL, 3), (4, ?, 3, 'assistant', ?, 'ollama', 4)`,
		conv, processed+"?", conv, processed, conv, conv, "budget "+mark("slack", "localturn"))
	e.exec(t, `UPDATE chat_conversations SET active_leaf_message_id = 4 WHERE id = ?`, conv)
	e.exec(t, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
		VALUES (?, 2, 'note', 1, 'document', 'Note', ?, 2), (?, 4, 'plan', 1, 'document', 'Plan', ?, 4)`, conv, processed, conv, mark("slack", "localartifact"))

	// Skills, instructions, usage and an agent's session.
	home, err := os.UserHomeDir() // the test's own (writeActionsConfig)
	require.NoError(t, err)
	var folder string
	require.NoError(t, e.d.QueryRow(`SELECT folder_path FROM projects WHERE id = ?`, wb).Scan(&folder))
	for path, body := range map[string]string{
		filepath.Join(home, ".claude", "CLAUDE.md"):                       processed,
		filepath.Join(home, ".claude", "skills", processed, "SKILL.md"):   "---\nname: " + processed + "\ndescription: Budget\n---\nBudget.\n",
		filepath.Join(folder, ".claude", "skills", processed, "SKILL.md"): "---\nname: " + processed + "\ndescription: Budget\n---\nBudget.\n",
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	e.exec(t, `INSERT INTO llm_calls (call_id, at, surface, purpose, provider, model, input_tokens) VALUES ('0123456789abcdef', ?, 'watchtower', 'digest.channel', 'claude', ?, 5)`, at, processed)
	seedCoachAgentSession(t, openAgentsTestLog(t), "claude", processed, wb, e.ids["board target"], 0)

	seedMemoryPages(t, e)
	return wb
}

// seedTrackers adds what the Jira and Linear tools read beside the issue of seedTools.
func seedTrackers(t *testing.T, e *proofEnv, at string) {
	t.Helper()
	var account int64
	require.NoError(t, e.d.QueryRow(`SELECT id FROM jira_accounts LIMIT 1`).Scan(&account))
	e.exec(t, `UPDATE jira_issues SET summary = ?`, processed+" numbers")
	e.exec(t, `INSERT INTO jira_boards (account_id, id, name, project_key, is_selected) VALUES (?, 1, ?, 'PROJ', 1)`, account, processed)
	e.exec(t, `INSERT INTO jira_sprints (account_id, id, board_id, name, state) VALUES (?, 1, 1, ?, 'active')`, account, processed)
	e.exec(t, `INSERT INTO jira_releases (account_id, id, project_key, name) VALUES (?, 1, 'PROJ', ?)`, account, processed)
	e.exec(t, `INSERT INTO jira_user_map (jira_account_id, display_name, slack_user_id, match_method) VALUES ('j1', ?, 'U002', 'email')`, processed)
	e.exec(t, `INSERT INTO jira_issue_changelog (account_id, issue_key, history_id, field, from_string, to_string, author_display_name, changed_at)
		VALUES (?, 'PROJ-1', '1', 'status', ?, 'To Do', 'Bob', ?)`, account, processed, at)
	e.exec(t, `UPDATE jira_issues SET created_at = ?, assignee_display_name = 'Bob'`, utc(time.Now().AddDate(0, 0, -2)))
	e.exec(t, `INSERT INTO jira_changelog_sync (account_id, issue_key, issue_updated_at, synced_at) SELECT account_id, key, updated_at, ? FROM jira_issues`, at)

	linear := db.SeedLinearTestAccount(t, e.d)
	e.exec(t, `INSERT INTO linear_teams (account_id, id, key, name, is_selected) VALUES (?, 'team', 'ACME', ?, 1)`, linear, processed)
	db.SeedLinearTestIssue(t, e.d, db.LinearIssue{AccountID: linear, ID: "i1", Key: "ACME-1", TeamID: "team", TeamKey: "ACME", Title: processed + " issue",
		StateName: "Todo", StatusCategory: "todo", CreatedAt: at, UpdatedAt: at}, "U001", "U002")
	e.exec(t, `INSERT INTO linear_cycles (account_id, id, team_id, number, name) VALUES (?, 'c1', 'team', 1, ?)`, linear, processed)
	e.exec(t, `INSERT INTO linear_issue_history (account_id, id, field, issue_id, from_string, to_string, changed_at) VALUES (?, 'h1', 'status', 'i1', ?, 'Todo', ?)`,
		linear, processed, at)
}

// seedWorkbenchRows adds a session of workbench wb with its asks, a reviewed
// spec, a code review, a comment, a channel post and a coach proposal.
func seedWorkbenchRows(t *testing.T, e *proofEnv, wb int64, at string) {
	t.Helper()
	session := e.add(t, "session", `INSERT INTO terminal_sessions (project_id, kind, title, target_id, folder_path, claude_session_id, finish_summary)
		VALUES (?, 'claude', ?, ?, '/w', 's1', ?)`, wb, processed+" session", e.ids["board target"], processed)
	e.add(t, "question", `INSERT INTO owner_asks (project_id, session_id, kind, title, payload) VALUES (?, ?, 'question', ?, '{"questions":[]}')`,
		wb, session, processed+" question")
	e.add(t, "spec", `INSERT INTO owner_asks (project_id, session_id, kind, title, doc_path, doc_snapshot, doc_type) VALUES (?, ?, 'review', ?, 'spec.md', ?, 'spec')`,
		wb, session, processed+" spec", specReviewDoc)
	result, err := json.Marshal(map[string]any{"summary": processed, "brief": processed,
		"blind_spots": []map[string]any{{"key": "bs:0123456789ab", "text": processed + " gap", "why": "it matters", "chapter": "ch:1"}}})
	require.NoError(t, err)
	e.exec(t, `INSERT INTO spec_reviews (ask_id, status, result, queued_at, finished_at, findings, loop, round, open_items) VALUES (?, 'done', ?, ?, ?, 1, 'author', 1, ?)`,
		e.ids["spec"], string(result), at, at, `[{"key":"bs:0123456789ab","kind":"blind_spot","text":"`+processed+` gap","note":"why","round":1}]`)
	round, err := e.d.CreateReviewRound(db.ReviewRound{ProjectID: wb, SessionID: sql.NullInt64{Int64: session, Valid: true}, FolderRoot: "/w", BaseSHA: "b", BaseLabel: "main", TreeSHA: "t"})
	require.NoError(t, err)
	e.exec(t, `INSERT INTO review_comments (round_id, path, start_line, end_line, quote, body) VALUES (?, 'a.go', 1, 1, 'x', ?)`, round, processed)
	_, sent, err := e.d.SendReviewRound(wb, round)
	require.NoError(t, err)
	require.True(t, sent)
	e.ids["round"] = round
	e.exec(t, `INSERT INTO project_comments (project_id, target_id, author, body) VALUES (?, ?, 'owner', ?)`, wb, e.ids["board target"], processed)
	e.exec(t, `INSERT INTO channel_posts (workbench_id, channel, from_session_id, text) VALUES (?, 'bench', ?, ?)`, wb, session, processed)
	_, err = e.d.InsertCoachProposal(db.CoachProposal{Fingerprint: "f", Kind: "add", Destination: "session", WorkbenchID: wb, Title: processed,
		Why: "faster", Metric: "corrections", AfterText: "Be brief.", Sources: 3}, time.Now())
	require.NoError(t, err)
}

// seedMemoryPages writes memory pages that name the marked messages by their
// ids, as a consolidation does.
func seedMemoryPages(t *testing.T, e *proofEnv) {
	t.Helper()
	var ts string
	require.NoError(t, e.d.QueryRow(`SELECT ts FROM messages ORDER BY ts_unix LIMIT 1`).Scan(&ts))
	vault, err := memory.OpenVault(memoryVaultPath(e.cfg))
	require.NoError(t, err)
	_, err = vault.WriteNodes([]memory.Node{
		{ID: memory.NewID("entity"), Type: "entity", Tier: "long", Status: "active", Title: processed + " team", Aliases: []string{processed + "-team"},
			Body: "# " + processed + " team\n\n## What\nOwns the " + processed + " budget.\n"},
		{ID: memory.NewID("episode"), Type: "episode", Tier: "short", Status: "active", Title: processed + " plan",
			Body: "# " + processed + " plan\n\n## Story\nA review.\n\n## Outcome\nDone.\n\n## Provenance\n- C1 " + ts + "\n"},
	}, memory.CommitMsg{Op: "extract", Summary: "pages", Cause: "seed"})
	require.NoError(t, err)
	_, err = memory.Reconcile(vault, e.d, t.Logf)
	require.NoError(t, err)
}

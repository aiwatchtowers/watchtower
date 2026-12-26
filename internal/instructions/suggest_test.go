package instructions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlog"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/llmusage"
	"watchtower/internal/prompts"
	"watchtower/internal/sessionfeed"
)

// TestMain installs the db schema template cache so db.Open(":memory:")
// skips the full migration run per test.
func TestMain(m *testing.M) {
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

var minerNow = time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

type fakeGen struct {
	out            string
	err            error
	calls          int
	source         string
	system, stdin  string
	sessionIDGiven string
}

func (g *fakeGen) Generate(ctx context.Context, system, user, sessionID string) (string, *digest.Usage, string, error) {
	g.calls++
	g.source, _ = digest.SourceFromContext(ctx)
	g.system, g.stdin, g.sessionIDGiven = system, user, sessionID
	if g.err != nil {
		return "", nil, "", g.err
	}
	return g.out, &digest.Usage{Tokens: llmusage.Tokens{Input: 10, Output: 5}}, "", nil
}

type minerFixture struct {
	t     *testing.T
	d     *db.DB
	feeds map[int64][]sessionfeed.Entry
}

func newMinerFixture(t *testing.T) *minerFixture {
	t.Helper()
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return &minerFixture{t: t, d: d, feeds: map[int64][]sessionfeed.Entry{}}
}

func (f *minerFixture) workbench(name string) int64 {
	f.t.Helper()
	id, err := f.d.CreateWorkbench(name, f.t.TempDir())
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// session plants a claude session active at activeAt whose feed is entries.
func (f *minerFixture) session(wb int64, activeAt time.Time, entries ...sessionfeed.Entry) int64 {
	f.t.Helper()
	res, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, last_active_at)
		VALUES (?, 'claude', 't', '/tmp/acme', 'uuid', ?)`, wb, activeAt.UTC().Format(time.RFC3339))
	if err != nil {
		f.t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		f.t.Fatal(err)
	}
	f.feeds[id] = entries
	return id
}

func (f *minerFixture) miner(gen *fakeGen) *Miner {
	return &Miner{DB: f.d, Gen: gen, Now: func() time.Time { return minerNow },
		Read: func(s db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) { return f.feeds[s.ID], nil }}
}

func owner(text string) sessionfeed.Entry {
	return sessionfeed.Entry{Kind: sessionfeed.KindOwner, Text: text, At: minerNow.Add(-time.Hour)}
}

func reply(sugs ...string) string {
	return `{"suggestions":[` + strings.Join(sugs, ",") + `]}`
}

func sug(text, field string, sessions ...int64) string {
	labels := make([]string, len(sessions))
	for i, s := range sessions {
		labels[i] = fmt.Sprintf("%q", fmt.Sprintf("s%d", s))
	}
	return fmt.Sprintf(`{"text":%q,"field":%q,"sessions":[%s]}`, text, field, strings.Join(labels, ","))
}

func (f *minerFixture) suggestions() []db.InstructionSuggestion {
	f.t.Helper()
	var n int64
	if err := f.d.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM instruction_suggestions`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	var out []db.InstructionSuggestion
	for id := int64(1); id <= n; id++ {
		s, err := f.d.GetInstructionSuggestion(id)
		if err != nil {
			f.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestMiner_WritesValidatedSuggestion(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-24 * time.Hour)
	s1 := f.session(wb, recent, owner("please run the linter before you commit"),
		sessionfeed.Entry{Kind: sessionfeed.KindAgent, Text: "agent says hello"})
	s2 := f.session(wb, recent, owner("run the linter first"),
		sessionfeed.Entry{Kind: sessionfeed.KindAskAnswer, Text: "answer text from an ask"})
	s3 := f.session(wb, recent, owner("lint before commit, as always"),
		sessionfeed.Entry{Kind: sessionfeed.KindBrief, Text: "the session brief"})
	f.session(wb, minerNow.Add(-15*24*time.Hour), owner("too old to count")) // outside the 14 days

	gen := &fakeGen{out: "```json\n" + reply(sug("  Run the linter before every commit ", "session", s1, s2, s3)) + "\n```"}
	written, usage, err := f.miner(gen).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if written != 1 || usage == nil || usage.InputTokens() != 10 {
		t.Fatalf("written=%d usage=%+v", written, usage)
	}
	if gen.calls != 1 || gen.source != "instructions.suggest" || gen.sessionIDGiven != "" {
		t.Fatalf("calls=%d source=%q session=%q", gen.calls, gen.source, gen.sessionIDGiven)
	}
	if gen.system != prompts.Defaults[prompts.InstructionSuggestions] {
		t.Fatalf("system prompt is not the registered default")
	}
	for _, want := range []string{fmt.Sprintf("s%d: please run the linter before you commit", s1), fmt.Sprintf("s%d: run the linter first", s2)} {
		if !strings.Contains(gen.stdin, want) {
			t.Errorf("stdin lacks %q:\n%s", want, gen.stdin)
		}
	}
	for _, unwanted := range []string{"agent says hello", "answer text from an ask", "the session brief", "too old to count"} {
		if strings.Contains(gen.stdin, unwanted) {
			t.Errorf("stdin carries non-owner or old text %q", unwanted)
		}
	}
	got := f.suggestions()
	if len(got) != 1 {
		t.Fatalf("got %d suggestions", len(got))
	}
	s := got[0]
	want := "Run the linter before every commit"
	if s.Text != want || s.Field != db.InstructionSession || s.Status != "open" ||
		s.WorkbenchID != (sql.NullInt64{Int64: wb, Valid: true}) || s.SessionCount != 3 || s.WorkbenchCount != 1 ||
		s.Fingerprint != Fingerprint(want) || s.FirstSeenAt != "2026-10-17T12:00:00Z" {
		t.Fatalf("suggestion = %+v", s)
	}
}

func TestMiner_OwnerLinesTruncatedAndPastesSkipped(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	long := strings.Repeat("ж", 600)
	f.session(wb, recent, owner(long))
	f.session(wb, recent, owner("look:\n```\npanic: boom\n```"), owner("keep answers short"))
	f.session(wb, recent, owner(strings.Repeat("trace line\n", 16)), owner("second\nline"))

	gen := &fakeGen{out: reply()}
	if _, _, err := f.miner(gen).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gen.stdin, strings.Repeat("ж", 500)+"…") || strings.Contains(gen.stdin, strings.Repeat("ж", 501)) {
		t.Errorf("a long entry is not truncated to 500 runes")
	}
	if strings.Contains(gen.stdin, "panic: boom") || strings.Contains(gen.stdin, "trace line") {
		t.Errorf("a pasted block reached the model:\n%s", gen.stdin)
	}
	if !strings.Contains(gen.stdin, "keep answers short") || !strings.Contains(gen.stdin, "second / line") {
		t.Errorf("owner lines missing or not on one line:\n%s", gen.stdin)
	}
}

func TestCleanOwnerText_DropsAppStartPrompts(t *testing.T) {
	for _, in := range []string{
		"Work on target #12 using the watchtower-workbench skill.",
		"Work on group #7 using the watchtower-workbench skill.",
		"Work on target #12 using the watchtower-workbench skill.\n\nPlan first: put the plan on the board, then ask me with ask_owner before you change any code.",
	} {
		if got, ok := cleanOwnerText(in); ok {
			t.Errorf("app start prompt kept: %q", got)
		}
	}
	got, ok := cleanOwnerText("Work on target #12 using the watchtower-workbench skill.\nalways run lint first")
	if !ok || got != "always run lint first" {
		t.Errorf("owner text after the start prompt: got %q, %v", got, ok)
	}
	got, ok = cleanOwnerText("Plan first: sketch the API")
	if !ok || got != "Plan first: sketch the API" {
		t.Errorf("owner-typed Plan first line dropped: got %q, %v", got, ok)
	}
}

func TestMiner_DropsUnknownSessionsAndUnderThree(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	s1 := f.session(wb, recent, owner("a"))
	s2 := f.session(wb, recent, owner("b"))
	s3 := f.session(wb, recent, owner("c"))
	const unknown = 9999

	gen := &fakeGen{out: reply(
		sug("Keep three known", "procedure", s1, s2, s3, unknown), // unknown dropped, 3 remain
		sug("Two known only", "session", s1, s2, unknown),         // under three
		sug("Repeated label", "session", s1, s1, s2, s2),          // two distinct
		sug(strings.Repeat("x", MaxSuggestionRunes+1), "session", s1, s2, s3),
		sug("Bad field", "other", s1, s2, s3),
		sug("   ", "session", s1, s2, s3),
		sug("keep three known!", "procedure", s1, s2, s3), // same fingerprint as the first
	)}
	written, _, err := f.miner(gen).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := f.suggestions()
	if written != 1 || len(got) != 1 {
		t.Fatalf("written=%d got=%+v", written, got)
	}
	if got[0].Text != "Keep three known" || got[0].Field != db.InstructionProcedure || got[0].SessionCount != 3 {
		t.Fatalf("suggestion = %+v", got[0])
	}
}

func TestMiner_ScopeOneWorkbenchVsGlobal(t *testing.T) {
	f := newMinerFixture(t)
	a, b := f.workbench("acme"), f.workbench("beta")
	recent := minerNow.Add(-time.Hour)
	a1 := f.session(a, recent, owner("x"))
	a2 := f.session(a, recent, owner("y"))
	a3 := f.session(a, recent, owner("z"))
	b1 := f.session(b, recent, owner("w"))

	gen := &fakeGen{out: reply(sug("Only acme", "session", a1, a2, a3), sug("Everywhere", "session", a1, a2, b1))}
	written, _, err := f.miner(gen).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := f.suggestions()
	if written != 2 || len(got) != 2 {
		t.Fatalf("written=%d got=%+v", written, got)
	}
	if got[0].WorkbenchID != (sql.NullInt64{Int64: a, Valid: true}) || got[0].WorkbenchCount != 1 {
		t.Errorf("one-workbench scope = %+v", got[0])
	}
	if got[1].WorkbenchID.Valid || got[1].WorkbenchCount != 2 || got[1].SessionCount != 3 {
		t.Errorf("global scope = %+v", got[1])
	}
}

func TestMiner_DismissedFingerprintStaysDismissed(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	s1 := f.session(wb, recent, owner("a"))
	s2 := f.session(wb, recent, owner("b"))
	s3 := f.session(wb, recent, owner("c"))
	const text = "Write tests first"
	if err := f.d.UpsertInstructionSuggestion(db.InstructionSuggestion{Text: text, Field: db.InstructionSession,
		SessionCount: 3, WorkbenchCount: 1, Fingerprint: Fingerprint(text)}, minerNow.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	old := f.suggestions()[0]
	if err := f.d.DecideInstructionSuggestion(old.ID, "dismissed", minerNow.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := f.d.SetOwnerInstruction(db.InstructionProcedure, "open a branch per target"); err != nil {
		t.Fatal(err)
	}

	gen := &fakeGen{out: reply(sug("write tests FIRST.", "session", s1, s2, s3))}
	written, _, err := f.miner(gen).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gen.stdin, text) || !strings.Contains(gen.stdin, "open a branch per target") {
		t.Errorf("stdin lacks the dismissed suggestion or the current texts:\n%s", gen.stdin)
	}
	got := f.suggestions()
	if written != 0 || len(got) != 1 || got[0].Status != "dismissed" || got[0].Text != text || got[0].LastSeenAt != old.LastSeenAt {
		t.Fatalf("written=%d got=%+v", written, got)
	}
}

func TestMiner_NoModelCallUnderThreeSessions(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	f.session(wb, recent, owner("a"))
	f.session(wb, recent, owner("b"))
	f.session(wb, recent, sessionfeed.Entry{Kind: sessionfeed.KindAgent, Text: "agent only"})
	f.session(wb, recent, owner("```\ncode only\n```"))

	gen := &fakeGen{out: reply()}
	written, usage, err := f.miner(gen).Run(context.Background())
	if err != nil || written != 0 || usage != nil || gen.calls != 0 {
		t.Fatalf("written=%d usage=%v err=%v calls=%d", written, usage, err, gen.calls)
	}
}

func TestMiner_ModelErrorWritesNothing(t *testing.T) {
	for name, gen := range map[string]*fakeGen{
		"generate error": {err: errors.New("provider down")},
		"not json":       {out: "I could not find anything"},
		"no list":        {out: `{"other": []}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMinerFixture(t)
			wb := f.workbench("acme")
			recent := minerNow.Add(-time.Hour)
			f.session(wb, recent, owner("a"))
			f.session(wb, recent, owner("b"))
			f.session(wb, recent, owner("c"))
			written, _, err := f.miner(gen).Run(context.Background())
			if err == nil || written != 0 || len(f.suggestions()) != 0 {
				t.Fatalf("written=%d err=%v rows=%d", written, err, len(f.suggestions()))
			}
		})
	}
}

func TestMiner_UnreadableSessionIsSkipped(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	s1 := f.session(wb, recent, owner("a"))
	s2 := f.session(wb, recent, owner("b"))
	s3 := f.session(wb, recent, owner("c"))
	bad := f.session(wb, recent, owner("never read"))
	m := f.miner(&fakeGen{out: reply(sug("Keep going", "session", s1, s2, s3))})
	read := m.Read
	m.Read = func(s db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) {
		if s.ID == bad {
			return nil, errors.New("transcript unreadable")
		}
		return read(s)
	}
	written, _, err := m.Run(context.Background())
	if err != nil || written != 1 {
		t.Fatalf("written=%d err=%v", written, err)
	}
}

func TestNewFeedReader_ReadsClaudeTranscript(t *testing.T) {
	f := newMinerFixture(t)
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wb, err := f.d.CreateWorkbench("acme", folder)
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id)
		VALUES (?, 'claude', 't', ?, 'conv-1')`, wb, folder)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	claudeHome := t.TempDir()
	dir := filepath.Join(claudeHome, "projects", agentlog.Slug(folder))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := `{"type":"user","uuid":"u1","timestamp":"2026-10-17T10:00:00Z","message":{"role":"user","content":"always run the tests"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "conv-1.jsonl"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}

	read := NewFeedReader(context.Background(), f.d, feedEnv(claudeHome, t.TempDir()))
	entries, err := read(db.RecentWorkbenchSession{ID: id, WorkbenchID: wb, Kind: "claude", FolderPath: folder, AgentSessionID: "conv-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Kind != sessionfeed.KindOwner || entries[0].Text != "always run the tests" {
		t.Fatalf("entries = %+v", entries)
	}
}

func chatSug(text, field string, labels ...string) string {
	q := make([]string, len(labels))
	for i, l := range labels {
		q[i] = fmt.Sprintf("%q", l)
	}
	return fmt.Sprintf(`{"text":%q,"field":%q,"sessions":[%s]}`, text, field, strings.Join(q, ","))
}

func TestParseSuggestions_ChatsOnlyIsChatField(t *testing.T) {
	out, err := parseSuggestions(reply(chatSug("Answer briefly", "session", "c1", "c2", "c3")),
		map[int64]int64{}, map[int64]bool{1: true, 2: true, 3: true})
	if err != nil || len(out) != 1 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if out[0].Field != db.InstructionChat || out[0].WorkbenchID.Valid || out[0].SessionCount != 3 || out[0].WorkbenchCount != 0 {
		t.Fatalf("%+v", out[0])
	}
}

func TestParseSuggestions_MixedIsGlobal(t *testing.T) {
	out, err := parseSuggestions(reply(chatSug("Run the linter", "procedure", "s1", "s2", "c3")),
		map[int64]int64{1: 9, 2: 9}, map[int64]bool{3: true})
	if err != nil || len(out) != 1 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if out[0].Field != db.InstructionSession || out[0].WorkbenchID.Valid || out[0].SessionCount != 3 || out[0].WorkbenchCount != 1 {
		t.Fatalf("%+v", out[0])
	}
}

func TestParseSuggestions_UnknownChatLabelDropped(t *testing.T) {
	out, err := parseSuggestions(reply(chatSug("Answer briefly", "session", "c1", "c2", "c99", "s7")),
		map[int64]int64{}, map[int64]bool{1: true, 2: true})
	if err != nil || len(out) != 0 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func (f *minerFixture) chatTurn(conv int64, role, text string, at time.Time) {
	f.t.Helper()
	if _, err := f.d.Exec(`INSERT INTO chat_messages (conversation_id, role, text, created_at) VALUES (?, ?, ?, ?)`,
		conv, role, text, float64(at.Unix())); err != nil {
		f.t.Fatal(err)
	}
}

func (f *minerFixture) chat() int64 {
	f.t.Helper()
	res, err := f.d.Exec(`INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
		VALUES ('', 'situation', '', 0, 0)`)
	if err != nil {
		f.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestMinerRun_CountsChatsTowardThree(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	f.session(wb, recent, owner("keep answers short"))
	f.session(wb, recent, owner("keep answers short please"))
	c := f.chat()
	f.chatTurn(c, "user", "keep answers short", recent)

	gen := &fakeGen{out: reply(chatSug("Keep answers short", "session", "s1", "s2", fmt.Sprintf("c%d", c)))}
	written, _, err := f.miner(gen).Run(context.Background())
	if err != nil || gen.calls != 1 || written != 1 {
		t.Fatalf("written=%d calls=%d err=%v", written, gen.calls, err)
	}
	for _, want := range []string{"=== OWNER MESSAGES BY CHAT ===", fmt.Sprintf("# chat c%d", c), fmt.Sprintf("c%d: keep answers short", c), "[All chats — chat]"} {
		if !strings.Contains(gen.stdin, want) {
			t.Errorf("stdin lacks %q:\n%s", want, gen.stdin)
		}
	}
}

func TestMinerRun_SkipsRememberTurns(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	f.session(wb, recent, owner("a"))
	f.session(wb, recent, owner("b"))
	c := f.chat()
	f.chatTurn(c, "user", "remember: always reply in Russian", recent)
	f.chatTurn(c, "user", "Запомни: be brief", recent)

	gen := &fakeGen{out: reply()}
	if _, _, err := f.miner(gen).Run(context.Background()); err != nil || gen.calls != 0 {
		t.Fatalf("calls=%d err=%v", gen.calls, err)
	}
	f.chatTurn(c, "user", "plain remark", recent)
	if _, _, err := f.miner(gen).Run(context.Background()); err != nil || gen.calls != 1 {
		t.Fatalf("calls=%d err=%v", gen.calls, err)
	}
	if strings.Contains(gen.stdin, "Russian") || strings.Contains(gen.stdin, "be brief") {
		t.Errorf("remember turns reached the model:\n%s", gen.stdin)
	}
}

// TestCollectOwnerLines_SameAsMiner: the exported collector returns what the
// miner mines (cleaned, pastes skipped, grouped by session), and the miner
// puts exactly those lines on stdin.
func TestCollectOwnerLines_SameAsMiner(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	recent := minerNow.Add(-time.Hour)
	s1 := f.session(wb, recent, owner("keep answers short"), owner("look:\n```\npanic: boom\n```"))
	s2 := f.session(wb, recent, owner("second\nline"))
	f.session(wb, recent, owner("third")) // the miner needs three sessions to call the model

	lines, err := CollectOwnerLines(f.d, f.miner(&fakeGen{}).Read, minerNow.Add(-suggestWindow))
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[0].SessionID != s1 || lines[0].Text != "keep answers short" ||
		lines[1].SessionID != s2 || lines[1].Text != "second / line" || lines[0].WorkbenchID != wb ||
		!lines[0].At().Equal(recent) {
		t.Fatalf("unexpected lines: %+v", lines)
	}

	gen := &fakeGen{out: reply()}
	if _, _, err := f.miner(gen).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if !strings.Contains(gen.stdin, fmt.Sprintf("s%d: %s", l.SessionID, l.Text)) {
			t.Errorf("miner stdin lacks %q", l.Text)
		}
	}
}

// feedEnv points the Claude and Codex modules at the test's homes.
func feedEnv(claudeHome, codexHome string) harness.Env {
	return harness.Env{Overrides: map[harness.ID]harness.Override{
		harness.ID(agentkind.Claude): {Home: func() string { return claudeHome }},
		harness.ID(agentkind.Codex):  {Home: func() string { return codexHome }},
	}}
}

// The lines of a session read in part count: each stands alone, and no mark
// says they were read. One that cannot be read at all is left out.
func TestCollectOwnerLines_PartialSession(t *testing.T) {
	f := newMinerFixture(t)
	wb := f.workbench("acme")
	partial := f.session(wb, minerNow.Add(-time.Hour), owner("keep answers short"))
	unread := f.session(wb, minerNow.Add(-time.Hour), owner("lost"))
	read := func(s db.RecentWorkbenchSession) ([]sessionfeed.Entry, error) {
		if s.ID == unread {
			return f.feeds[s.ID], errors.New("busy")
		}
		return f.feeds[s.ID], fmt.Errorf("session %d: %w", s.ID, ErrPartialFeed)
	}
	lines, err := CollectOwnerLines(f.d, read, minerNow.Add(-suggestWindow))
	if err != nil || len(lines) != 1 || lines[0].SessionID != partial {
		t.Fatalf("lines %+v err=%v", lines, err)
	}
}

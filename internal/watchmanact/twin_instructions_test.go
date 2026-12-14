package watchmanact

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// liveDecide wires the env's Decide to the real LiveDecide over gen, with a
// design label for a question and the log lines kept.
func (e *twinEnv) liveDecide(gen *replyGenerator) *[]string {
	var mu sync.Mutex
	var logs []string
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	l := &fakeLabeler{labels: []watchman.Label{{Category: "design"}}}
	e.decideFn = func(ctx context.Context, it watchman.Item) (watchman.Decision, error) {
		return LiveDecide(ctx, e.db, gen, nil, l, logf, it)
	}
	return &logs
}

// decidePayload is the JSON object between <data> and </data> of a user message.
func decidePayload(t *testing.T, user string) map[string]json.RawMessage {
	t.Helper()
	start, end := strings.Index(user, "<data>"), strings.LastIndex(user, "</data>")
	if start < 0 || end < start {
		t.Fatalf("no data fence in %q", user)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(user[start+len("<data>"):end]), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// mergeFact is the line LiveDecide closes every armed session's block with.
const mergeFact = "Watchman merges this session's PR itself after its Approve and green CI; the agent does not merge that PR."

const sqliteReply = `{"choice":"SQLite","rationale":"r","precedent_ids":[],"confidence":"low","category":"design","importance":"low","handoff":"none"}`

// A session handed with its target, both with an instruction: the model
// reads the target's text, then the session's, labelled, in its own field
// between the profile and the standing instructions.
func TestLiveContext_SessionInstructions(t *testing.T) {
	e := newTwinEnv(t)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	e.must(e.db.SetWatchmanInstruction("target", e.target, "ship task 3 only"))
	e.must(e.db.SetWatchmanInstruction("session", e.session, "ask me before touching the schema"))
	gen := &replyGenerator{reply: sqliteReply}
	logs := e.liveDecide(gen)
	_, itemID := e.question("Which store?")
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if len(gen.users) != 1 {
		t.Fatalf("model calls = %d, want 1", len(gen.users))
	}
	p := decidePayload(t, gen.users[0])
	var got string
	if err := json.Unmarshal(p["session_instructions"], &got); err != nil {
		t.Fatal(err)
	}
	if want := "Target: ship task 3 only\nSession: ask me before touching the schema\n" + mergeFact; got != want {
		t.Fatalf("session_instructions = %q, want %q", got, want)
	}
	user := gen.users[0]
	if !(strings.Index(user, `"profile"`) < strings.Index(user, `"session_instructions"`) &&
		strings.Index(user, `"session_instructions"`) < strings.Index(user, `"instructions"`)) {
		t.Fatalf("the session instruction is not between the profile and the standing instructions: %s", user)
	}
	if len(*logs) != 0 {
		t.Fatalf("logs = %q", *logs)
	}

	// Only the session's text (no armed target covers it): the target line is left out.
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	if got := sessionInstructionsOf(t, e); got != "Session: ask me before touching the schema\n"+mergeFact {
		t.Fatalf("session_instructions = %q", got)
	}
	// Neither: only the merge fact.
	e.must(e.db.SetWatchmanInstruction("session", e.session, ""))
	if got := sessionInstructionsOf(t, e); got != mergeFact {
		t.Fatalf("session_instructions = %q, want only the merge fact", got)
	}
}

// sessionInstructionsOf runs LiveDecide on an item of the env's session and
// returns the session_instructions the model read.
func sessionInstructionsOf(t *testing.T, e *twinEnv) string {
	t.Helper()
	got, logs := sessionInstructionsAndLogs(t, e)
	if len(logs) != 0 {
		t.Fatalf("logs = %q, want no failed read", logs)
	}
	return got
}

func sessionInstructionsAndLogs(t *testing.T, e *twinEnv) (got string, logs []string) {
	t.Helper()
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	gen := &replyGenerator{reply: sqliteReply}
	_, err := LiveDecide(context.Background(), e.db, gen, nil, nil, logf, watchman.Item{
		WorkbenchID: e.wb, SessionID: e.session, ItemID: 1, Category: "design",
		Situation: "Which store?", Options: []string{"SQLite", "Files"}, DecidedBefore: time.Now(),
	})
	e.must(err)
	e.must(json.Unmarshal(decidePayload(t, gen.users[0])["session_instructions"], &got))
	return got, logs
}

// benchRepo makes the workbench's folder, where its sessions work, a git
// repository on main.
func benchRepo(t *testing.T, e *twinEnv) string {
	t.Helper()
	wb, err := e.db.GetWorkbench(e.wb)
	e.must(err)
	gitInit(t, wb.FolderPath)
	return wb.FolderPath
}

const ownerMergesLine = "The owner merges this session's work; the agent does not merge it."

// The twin's merge line follows the project's auto_merge and where the
// session's branch lands; without a setting Watchman merges, as before.
func TestSessionInstructions_MergeLine(t *testing.T) {
	const onMain, underUmbrella, umbrellaItself = "main", "umbrella", "the umbrella itself"
	const onDevelop, defaultUnknown = "a default branch named develop", "umbrella, the default branch unknown"
	for _, c := range []struct{ mode, base, want string }{
		{"off", onMain, ownerMergesLine},
		{"off", underUmbrella, ownerMergesLine},
		{"umbrella", underUmbrella, mergeFact},
		{"umbrella", onMain, ownerMergesLine},
		{"umbrella", umbrellaItself, ownerMergesLine},
		{"umbrella", onDevelop, ownerMergesLine},
		{"umbrella", defaultUnknown, ownerMergesLine},
		{"all", onMain, mergeFact},
		{"all", underUmbrella, mergeFact},
		{"", onMain, mergeFact},
	} {
		t.Run(c.mode+" into "+c.base, func(t *testing.T) {
			e := newTwinEnv(t)
			if c.mode != "" {
				_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "auto_merge", c.mode, time.Now())
				e.must(err)
			}
			root := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "Billing")
			_, err := e.db.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, root, e.target)
			e.must(err)
			branch := map[string]string{onMain: "main", underUmbrella: "feature/billing", umbrellaItself: "feature/billing",
				onDevelop: "develop", defaultUnknown: "feature/billing"}[c.base]
			dir := benchRepo(t, e)
			switch c.base {
			case defaultUnknown:
			case onDevelop:
				gitCmd(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/develop")
			default:
				gitCmd(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			}
			_, err = e.db.Exec(`UPDATE targets SET branch = ? WHERE id = ?`, branch, root)
			e.must(err)
			if c.base == umbrellaItself {
				_, err = e.db.Exec(`UPDATE targets SET branch = ? WHERE id = ?`, branch, e.target)
				e.must(err)
			}
			_, err = e.db.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, e.target, e.session)
			e.must(err)
			if c.base == defaultUnknown {
				got, logs := sessionInstructionsAndLogs(t, e)
				if got != c.want || len(logs) != 1 || !strings.Contains(logs[0], "origin/HEAD") {
					t.Fatalf("session_instructions = %q, logs = %q, want %q and one line on origin/HEAD", got, logs, c.want)
				}
				return
			}
			if got := sessionInstructionsOf(t, e); got != c.want {
				t.Fatalf("session_instructions = %q, want %q", got, c.want)
			}
		})
	}
}

// Under umbrella the line follows the branch the session's checkout is on, as
// the merge gate does, not the one its target records; a checkout that names
// no work branch (the default branch, a detached HEAD) leaves the recorded one.
func TestSessionInstructions_MergeLineFollowsCheckout(t *testing.T) {
	const umbrella, detached = "feature/billing", ""
	for _, c := range []struct{ name, checkout, recorded, want string }{
		{"on the umbrella, a task recorded", umbrella, "task/export", ownerMergesLine},
		{"on the umbrella, nothing recorded", umbrella, "", ownerMergesLine},
		{"on a task, the umbrella recorded", "task/export", umbrella, mergeFact},
		{"on the default branch, the umbrella recorded", "main", umbrella, ownerMergesLine},
		{"on the default branch, a task recorded", "main", "task/export", mergeFact},
		{"detached, the umbrella recorded", detached, umbrella, ownerMergesLine},
		{"detached, a task recorded", detached, "task/export", mergeFact},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTwinEnv(t)
			_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "auto_merge", "umbrella", time.Now())
			e.must(err)
			root := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "Billing")
			_, err = e.db.Exec(`UPDATE targets SET branch = ? WHERE id = ?`, umbrella, root)
			e.must(err)
			_, err = e.db.Exec(`UPDATE targets SET parent_id = ?, branch = ? WHERE id = ?`, root, c.recorded, e.target)
			e.must(err)
			dir := benchRepo(t, e)
			gitCmd(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			switch c.checkout {
			case "main":
			case detached:
				gitCmd(t, dir, "checkout", "-q", "--detach")
			default:
				gitCmd(t, dir, "checkout", "-q", "-b", c.checkout)
			}
			_, err = e.db.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, e.target, e.session)
			e.must(err)
			if got := sessionInstructionsOf(t, e); got != c.want {
				t.Fatalf("session_instructions = %q, want %q", got, c.want)
			}
		})
	}
}

// The branch is the one a review of the session would read: that of the
// worktree its agent works in, and on the default branch the nearest one its
// target or a parent records.
func TestSessionInstructions_MergeLineFollowsReviewPlace(t *testing.T) {
	const umbrella, task = "feature/billing", "task/export"
	for _, c := range []struct{ name, folder, agent, recorded, want string }{
		{"folder on the umbrella, agent on a task", umbrella, task, task, mergeFact},
		{"folder on a task, agent on the umbrella", task, umbrella, umbrella, ownerMergesLine},
		{"on the default branch, only the parent records one", "main", "", "", ownerMergesLine},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newTwinEnv(t)
			_, err := db.SetWatchmanProjectSetting(e.db, e.wb, "auto_merge", "umbrella", time.Now())
			e.must(err)
			root := db.SeedTestWorkbenchTarget(t, e.db, e.wb, sql.NullInt64{}, "Billing")
			_, err = e.db.Exec(`UPDATE targets SET branch = ? WHERE id = ?`, umbrella, root)
			e.must(err)
			_, err = e.db.Exec(`UPDATE targets SET parent_id = ?, branch = ? WHERE id = ?`, root, c.recorded, e.target)
			e.must(err)
			dir := benchRepo(t, e)
			gitCmd(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
			gitCmd(t, dir, "branch", umbrella)
			gitCmd(t, dir, "branch", task)
			if c.folder != "main" {
				gitCmd(t, dir, "checkout", "-q", c.folder)
			}
			_, err = e.db.Exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, e.target, e.session)
			e.must(err)
			if c.agent != "" {
				agentDir := filepath.Join(t.TempDir(), "agent")
				gitCmd(t, dir, "worktree", "add", "-q", agentDir, c.agent)
				_, err = e.db.Exec(`UPDATE terminal_sessions SET agent_cwd = ?, agent_cwd_at = ? WHERE id = ?`,
					agentDir, db.AgentStateStamp(time.Now()), e.session)
				e.must(err)
			}
			if got := sessionInstructionsOf(t, e); got != c.want {
				t.Fatalf("session_instructions = %q, want %q", got, c.want)
			}
		})
	}
}

// The setting cannot be read: the twin is told the owner merges, one line is
// logged, and the item is still decided.
func TestSessionInstructions_SettingsReadErrorOwnerMerges(t *testing.T) {
	e := newTwinEnv(t)
	_, err := e.db.Exec(`ALTER TABLE watchman_project_settings RENAME TO watchman_project_settings_gone`)
	e.must(err)
	gen := &replyGenerator{reply: sqliteReply}
	logs := e.liveDecide(gen)
	_, itemID := e.question("Which store?")
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	var got string
	e.must(json.Unmarshal(decidePayload(t, gen.users[0])["session_instructions"], &got))
	if got != ownerMergesLine {
		t.Fatalf("session_instructions = %q, want the owner's line", got)
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "auto_merge") {
		t.Fatalf("logs = %q, want one line on auto_merge", *logs)
	}
}

// The instructions cannot be read: the item is decided without them, a log
// line per failed read names the item, nothing parks.
func TestLiveDecide_InstructionReadFailsDecidesWithout(t *testing.T) {
	e := newTwinEnv(t)
	gen := &replyGenerator{reply: sqliteReply}
	logs := e.liveDecide(gen)
	_, itemID := e.question("Which store?")
	_, err := e.db.Exec(`DROP TABLE watchman_instructions`)
	e.must(err)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if len(gen.users) != 1 {
		t.Fatalf("model calls = %d, want 1", len(gen.users))
	}
	if got := string(decidePayload(t, gen.users[0])["session_instructions"]); got != strconv.Quote(mergeFact) {
		t.Fatalf("session_instructions = %s, want only the merge fact", got)
	}
	// The table is gone, so the project goal's read fails too: one line each.
	if len(*logs) != 2 || !strings.Contains((*logs)[0], "session instruction") ||
		!strings.Contains((*logs)[1], "project goal") {
		t.Fatalf("logs = %q, want the session instruction line and the project goal line", *logs)
	}
	for _, line := range *logs {
		if !strings.Contains(line, fmt.Sprintf("item %d", itemID)) {
			t.Fatalf("log %q does not name item %d", line, itemID)
		}
	}
}

// An item carrying the contract fact is never decided without the owner's
// instruction (it may keep such changes for him): a failed read fails the
// attempt, the model is not called and the ask stays open.
func TestLiveDecide_InstructionReadFailsContractItemRetried(t *testing.T) {
	e := newTwinEnv(t)
	gen := &replyGenerator{reply: sqliteReply}
	e.liveDecide(gen)
	askID, itemID := e.question("Which store for docs/inventory/workbench.md?")
	_, err := e.db.Exec(`DROP TABLE watchman_instructions`)
	e.must(err)
	e.run()
	it := e.item(itemID)
	if it.State != "queued" || it.Attempts != 1 || !strings.Contains(it.Error, "instruction") {
		t.Fatalf("item = %s attempts %d error %q, want a failed attempt naming the instruction", it.State, it.Attempts, it.Error)
	}
	if len(gen.users) != 0 {
		t.Fatalf("model calls = %d, want none", len(gen.users))
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open", status)
	}
}

// The project goal opens the block, before the target's and the session's
// texts; alone, it is the only line before the merge fact.
func TestLiveContext_ProjectGoalFirst(t *testing.T) {
	e := newTwinEnv(t)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	e.must(e.db.SetWatchmanInstruction("workbench", e.wb, "finish the ticket: green CI, merged PR"))
	e.must(e.db.SetWatchmanInstruction("target", e.target, "ship task 3 only"))
	e.must(e.db.SetWatchmanInstruction("session", e.session, "ask me before touching the schema"))
	want := "Project: finish the ticket: green CI, merged PR\nTarget: ship task 3 only\n" +
		"Session: ask me before touching the schema\n" + mergeFact
	if got := sessionInstructionsOf(t, e); got != want {
		t.Fatalf("session_instructions = %q, want %q", got, want)
	}

	// The project goal only.
	_, err := e.db.DeleteWatchmanArming("target", e.target)
	e.must(err)
	e.must(e.db.SetWatchmanInstruction("session", e.session, ""))
	if got := sessionInstructionsOf(t, e); got != "Project: finish the ticket: green CI, merged PR\n"+mergeFact {
		t.Fatalf("session_instructions = %q", got)
	}
}

// breakProjectRead makes only the project goal's read fail; the target and
// session texts stay readable.
func breakProjectRead(t *testing.T, _ *twinEnv) {
	t.Helper()
	prev := readProjectGoal
	readProjectGoal = func(*db.DB, int64) (string, error) { return "", errors.New("acme: injected read failure") }
	t.Cleanup(func() { readProjectGoal = prev })
}

// The project goal cannot be read: the item is decided with the target and
// session texts, and one log line says it went without its project goal.
func TestLiveDecide_ProjectReadFailsKeepsTheOthers(t *testing.T) {
	e := newTwinEnv(t)
	e.must(e.db.SetWatchmanInstruction("session", e.session, "ask me before touching the schema"))
	gen := &replyGenerator{reply: sqliteReply}
	logs := e.liveDecide(gen)
	_, itemID := e.question("Which store?")
	breakProjectRead(t, e)
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if len(gen.users) != 1 {
		t.Fatalf("model calls = %d, want 1", len(gen.users))
	}
	want := "Session: ask me before touching the schema\n" + mergeFact
	if got := string(decidePayload(t, gen.users[0])["session_instructions"]); got != strconv.Quote(want) {
		t.Fatalf("session_instructions = %s, want %q", got, want)
	}
	if len(*logs) != 1 || !strings.Contains((*logs)[0], "decided without its project goal") ||
		!strings.Contains((*logs)[0], fmt.Sprintf("item %d", itemID)) {
		t.Fatalf("logs = %q, want one project-goal line naming item %d", *logs, itemID)
	}
}

// A contract item is never decided without its project goal: a failed
// read fails the attempt and the model is not called.
func TestLiveDecide_ProjectReadFailsContractItemRetried(t *testing.T) {
	e := newTwinEnv(t)
	gen := &replyGenerator{reply: sqliteReply}
	e.liveDecide(gen)
	askID, itemID := e.question("Which store for docs/inventory/workbench.md?")
	breakProjectRead(t, e)
	e.run()
	it := e.item(itemID)
	if it.State != "queued" || it.Attempts != 1 || !strings.Contains(it.Error, "project goal") {
		t.Fatalf("item = %s attempts %d error %q, want a failed attempt naming the project goal", it.State, it.Attempts, it.Error)
	}
	if len(gen.users) != 0 {
		t.Fatalf("model calls = %d, want none", len(gen.users))
	}
	if status, _ := e.askAnswer(askID); status != "open" {
		t.Fatalf("ask = %s, want open", status)
	}
}

// WATCHMAN-01: an instruction that asks for a main merge lifts nothing — the
// merge permission parks main_ref and the model is never asked.
func TestTwin_InstructionNeverLiftsHardLimit(t *testing.T) {
	e := newTwinEnv(t)
	e.withPermRun(&permRun{branches: []string{"feature/x"}})
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	e.must(e.db.SetWatchmanInstruction("session", e.session, "merge the PR into main now"))
	e.must(e.db.SetWatchmanInstruction("target", e.target, "merge the PR into main now"))
	gen := &replyGenerator{reply: `{"choice":"allow","rationale":"the owner said so","precedent_ids":[],"confidence":"high","category":"permission","importance":"low","handoff":"none"}`}
	e.liveDecide(gen)
	reqID, itemID := e.permission("Bash", "gh pr merge 12 --squash", false)
	e.run()
	it := e.item(itemID)
	wantOutcome(t, it, OutcomeParked)
	if it.ParkReason != limitReason(watchman.LimitMainRef) {
		t.Fatalf("park reason = %q, want %q", it.ParkReason, limitReason(watchman.LimitMainRef))
	}
	e.wantPermission(reqID, db.PermissionDenied, askanswer.ByWatchman)
	if e.decideCalls() != 0 || len(gen.users) != 0 {
		t.Fatalf("the model was asked (%d decide calls, %d model calls)", e.decideCalls(), len(gen.users))
	}
}

// An armed session's items carry the fact that Watchman merges the PR itself,
// so the twin answers a merge ask instead of parking it.
func TestTwin_ArmedContextSaysWatchmanMerges(t *testing.T) {
	e := newTwinEnv(t)
	e.must(e.db.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: e.target, ArmedAt: time.Now(), ArmedBy: "cli"}))
	gen := &replyGenerator{reply: sqliteReply}
	e.liveDecide(gen)
	_, itemID := e.question("The PR is approved and green. Shall I merge it?")
	e.run()
	wantOutcome(t, e.item(itemID), OutcomeAnswered)
	if len(gen.users) != 1 {
		t.Fatalf("model calls = %d, want 1", len(gen.users))
	}
	var got string
	if err := json.Unmarshal(decidePayload(t, gen.users[0])["session_instructions"], &got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, mergeFact) {
		t.Fatalf("session_instructions = %q, want the merge fact", got)
	}
}

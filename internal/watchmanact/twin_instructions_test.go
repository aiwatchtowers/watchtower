package watchmanact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	gen := &replyGenerator{reply: sqliteReply}
	_, err := LiveDecide(context.Background(), e.db, gen, nil, nil, nil, watchman.Item{
		WorkbenchID: e.wb, SessionID: e.session, ItemID: 1, Category: "design",
		Situation: "Which store?", Options: []string{"SQLite", "Files"}, DecidedBefore: time.Now(),
	})
	e.must(err)
	var got string
	if err := json.Unmarshal(decidePayload(t, gen.users[0])["session_instructions"], &got); err != nil {
		t.Fatal(err)
	}
	return got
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

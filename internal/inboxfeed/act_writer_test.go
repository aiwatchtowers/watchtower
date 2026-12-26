package inboxfeed

import (
	"fmt"
	"strings"
	"testing"

	"watchtower/internal/automations"
	"watchtower/internal/db"
	"watchtower/internal/tower/api"
)

// The always-on hub's writer lease in inbox.act (AOH spec §6.1): a reply
// press of a personal or built-in recipe's card, and the reminder's Needs
// approval fire, queue a journalled run, so a host without the lease
// (ActDeps.Writer false) queues neither; a workbench recipe's reply run is
// local and still queues.

// replyCardSeed is replyRecipe indexed in scope (with its workbench when
// scope is workbench), one succeeded run and one Inbox card with a reply
// button.
func replyCardSeed(t *testing.T, scope automations.ScopeKind) []string {
	t.Helper()
	sc := automations.Scope{Kind: scope}
	if scope == automations.ScopeWorkbench {
		sc.WorkbenchID = 1
	}
	r, err := automations.ParseRecipe("triage", []byte(replyRecipe), sc)
	if err != nil {
		t.Fatal(err)
	}
	hash := automations.ApprovalHash(r)
	project := "NULL"
	var seed []string
	if scope == automations.ScopeWorkbench {
		project = "1"
		seed = append(seed, `INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/work/acme')`)
	}
	return append(seed,
		fmt.Sprintf(`INSERT INTO automations (id, slug, scope, project_id, path, name, enabled, origin, recipe_text, approval_hash, confirmed_hash)
			VALUES (1, 'triage', '%s', %s, '/recipes/triage.md', 'Triage', 1, 'owner', '%s', '%s', '%s')`,
			scope, project, escapeSQL(replyRecipe), hash, hash),
		`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')`,
		`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, content_hash, actions_json)
			VALUES (1, 1, 1, 'inbox', 'Bug A-1', 'body', 'h1', '[{"label":"Backlog","kind":"reply","reply":"backlog"}]')`,
	)
}

func TestInboxAct_ReplyPressNeedsWriterLease(t *testing.T) {
	notHeld := func() bool { return false }
	t.Run("personal recipe, no lease: refused, nothing written", func(t *testing.T) {
		d := seeded(t, replyCardSeed(t, automations.ScopePersonal))
		wakes := 0
		tw := actTower(d, actNow, ActDeps{Wake: func() { wakes++ }, Writer: notHeld})
		index := 0
		resp := callAct(t, tw, actParams(t, "o1", api.ActPress, api.ActParams{ContentHash: "h1", Index: &index, ActionKind: "reply"}), socket)
		if resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeUnsupported ||
			!strings.Contains(resp.Refusal.Sentence, "always-on host is writing now") {
			t.Fatalf("press %s %+v, want refused unsupported naming the always-on host", resp.Status, resp.Refusal)
		}
		if n := count(t, d, `SELECT COUNT(*) FROM automation_runs WHERE trigger = 'reply'`); n != 0 {
			t.Errorf("%d reply runs, want none", n)
		}
		if r := row(t, d, "automation_outputs", 1); r["pressed_action"] != "" || r["pressed_run_id"] != "" {
			t.Errorf("card pressed: %v", r)
		}
		if wakes != 0 {
			t.Errorf("%d wakes, want none", wakes)
		}
	})
	t.Run("workbench recipe, no lease: queued", func(t *testing.T) {
		d := seeded(t, replyCardSeed(t, automations.ScopeWorkbench))
		tw := actTower(d, actNow, ActDeps{Wake: func() {}, Writer: notHeld})
		index := 0
		res := actResult(t, callAct(t, tw, actParams(t, "o1", api.ActPress, api.ActParams{ContentHash: "h1", Index: &index, ActionKind: "reply"}), socket))
		if res.RunID == 0 {
			t.Fatalf("result %+v, want a queued run", res)
		}
	})
	t.Run("personal recipe, lease held: queued", func(t *testing.T) {
		d := seeded(t, replyCardSeed(t, automations.ScopePersonal))
		tw := actTower(d, actNow, ActDeps{Wake: func() {}, Writer: func() bool { return true }})
		index := 0
		res := actResult(t, callAct(t, tw, actParams(t, "o1", api.ActPress, api.ActParams{ContentHash: "h1", Index: &index, ActionKind: "reply"}), socket))
		if res.RunID == 0 {
			t.Fatalf("result %+v, want a queued run", res)
		}
	})
}

// TestInboxAct_ReminderFireNeedsWriterLease: without the lease the
// reminder's Done lands (the reminder row is the owner's write) but the
// Needs approval built-in's run is not queued; the holder's approval sweep
// redraws the card.
func TestInboxAct_ReminderFireNeedsWriterLease(t *testing.T) {
	d := seeded(t, reminderSeed())
	id := needsApproval(t, d)
	wakes := 0
	if res := actResult(t, reminderDone(t, d, ActDeps{Wake: func() { wakes++ }, Writer: func() bool { return false }})); res.Already {
		t.Fatalf("Done answered %+v, want a write", res)
	}
	if r := row(t, d, "reminders", 1); r["status"] != "done" {
		t.Errorf("reminder %v, want done", r)
	}
	runs, err := d.ListAutomationRuns(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 || wakes != 0 {
		t.Errorf("runs %+v, %d wakes; want none without the lease", runs, wakes)
	}
}

// TestInboxAct_ReplyPressMacOnlyOnTheAlwaysOnHost (Task 21, AUTO-10
// amendment): on the always-on host (ActDeps.OnAOH) a Reply on a workbench
// or slack:live recipe's card is refused before any write — the press left
// unused, no run queued, no wake — as `automations reply` refuses it
// there; a plain personal recipe's Reply queues, and on the Mac a
// workbench recipe's Reply queues.
func TestInboxAct_ReplyPressMacOnlyOnTheAlwaysOnHost(t *testing.T) {
	onAOH := func() bool { return true }
	press := func(t *testing.T, d *db.DB, deps ActDeps) api.Response {
		t.Helper()
		index := 0
		return callAct(t, actTower(d, actNow, deps), actParams(t, "o1", api.ActPress, api.ActParams{ContentHash: "h1", Index: &index, ActionKind: "reply"}), socket)
	}
	refused := func(t *testing.T, d *db.DB, resp api.Response, wakes int) {
		t.Helper()
		if resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeUnsupported ||
			!strings.Contains(resp.Refusal.Sentence, "runs only on your Mac") {
			t.Fatalf("press %s %+v, want refused unsupported naming the Mac", resp.Status, resp.Refusal)
		}
		if n := count(t, d, `SELECT COUNT(*) FROM automation_runs WHERE trigger = 'reply'`); n != 0 {
			t.Errorf("%d reply runs, want none", n)
		}
		if r := row(t, d, "automation_outputs", 1); r["pressed_action"] != "" || r["pressed_run_id"] != "" {
			t.Errorf("card pressed: %v", r)
		}
		if wakes != 0 {
			t.Errorf("%d wakes, want none", wakes)
		}
	}
	t.Run("workbench recipe: refused", func(t *testing.T) {
		d := seeded(t, replyCardSeed(t, automations.ScopeWorkbench))
		wakes := 0
		refused(t, d, press(t, d, ActDeps{Wake: func() { wakes++ }, OnAOH: onAOH}), wakes)
	})
	t.Run("slack:live recipe: refused", func(t *testing.T) {
		d := seeded(t, append(replyCardSeed(t, automations.ScopePersonal),
			`UPDATE automations SET permissions_json = '["llm:light","inbox:reply","slack:live"]' WHERE id = 1`))
		wakes := 0
		refused(t, d, press(t, d, ActDeps{Wake: func() { wakes++ }, Writer: func() bool { return true }, OnAOH: onAOH}), wakes)
	})
	t.Run("personal recipe: queued", func(t *testing.T) {
		d := seeded(t, replyCardSeed(t, automations.ScopePersonal))
		if res := actResult(t, press(t, d, ActDeps{Wake: func() {}, Writer: func() bool { return true }, OnAOH: onAOH})); res.RunID == 0 {
			t.Fatalf("result %+v, want a queued run", res)
		}
	})
	t.Run("workbench recipe on the Mac: queued", func(t *testing.T) {
		d := seeded(t, replyCardSeed(t, automations.ScopeWorkbench))
		if res := actResult(t, press(t, d, ActDeps{Wake: func() {}, OnAOH: func() bool { return false }})); res.RunID == 0 {
			t.Fatalf("result %+v, want a queued run", res)
		}
	})
}

package automations_test

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

func setState(t *testing.T, d *db.DB, automationID int64, state string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO automation_state (automation_id, state_json) VALUES (?, ?)
		ON CONFLICT(automation_id) DO UPDATE SET state_json = excluded.state_json`, automationID, state); err != nil {
		t.Fatal(err)
	}
}

func stateOf(t *testing.T, d *db.DB, automationID int64) string {
	t.Helper()
	s, err := d.GetAutomationState(automationID)
	if err != nil {
		t.Fatal(err)
	}
	return string(s)
}

// Text a run kept with state.set still counts as its source's in a later run,
// whatever is ticked: agent() learns of it from state.get and state.all.
func TestState_LaterRunKnowsWhereAValueCameFrom(t *testing.T) {
	const mail = `tool("list_emails"); `
	email := []string{"email"}
	for _, tc := range []struct {
		name string
		runs []string // one script per run, all of one automation
		want []string
	}{
		{"get", []string{mail + `state.set("mail", "text")`, `agent(state.get("mail"))`}, email},
		{"all", []string{mail + `state.set("mail", {body: "text"})`, `agent(JSON.stringify(state.all()))`}, email},
		{"copied by a run that read nothing", []string{mail + `state.set("mail", "text")`,
			`state.set("copy", state.get("mail"))`, `agent(state.get("copy"))`}, email},
		{"text in the key", []string{mail + `state.set("Budget for acme", true)`, `agent(JSON.stringify(state.all()))`}, email},
		{"an address in the key", []string{mail + `state.set("anna@example.com", true)`, `agent(JSON.stringify(state.all()))`}, email},
		{"text without spaces in the key", []string{mail + `state.set("预算审批", true)`, `agent(JSON.stringify(state.all()))`}, email},
		{"a slug or an id in the key", []string{mail + `state.set("gmail:1/m-1_a.b", true)`, `agent(JSON.stringify(state.all()))`}, email},
		{"one word in the key", []string{mail + `state.set("Acquisition", true)`, `agent(JSON.stringify(state.all()))`}, email},
		{"a key set before the read", []string{`state.set("Acquisition", true); ` + mail, `agent(JSON.stringify(state.all()))`}, nil},
		{"set before the read", []string{`state.set("name", "text"); ` + mail, `agent(state.get("name"))`}, nil},
		{"replaced by a run that read nothing", []string{mail + `state.set("mail", "text")`, `state.set("mail", "own words")`,
			`agent(state.get("mail"))`}, nil},
		{"another key read", []string{`state.set("name", "text"); ` + mail + `state.set("mail", "text")`, `agent(state.get("name"))`}, nil},
		{"a key that is not there", []string{mail + `state.set("mail", "text")`, `agent(String(state.get("other")))`}, nil},
		{"cursors", []string{mail + `state.set("ts", "1758000000.000100"); state.set("n", 3); state.set("on", true); state.set("none", null);
			state.set("at", new Date().toISOString()); state.set("day", "2026-10-14"); state.set("empty", "")`,
			`["ts", "n", "on", "none", "at", "day", "empty"].forEach(k => state.get(k)); agent("own words")`}, nil},
		{"cursors, listed", []string{mail + `state.set("ts", "1758000000.000100")`, `state.all(); agent("own words")`}, email},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &automationstest.FakeAgent{}
			f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
			for _, script := range tc.runs {
				a := f.seedText(t, "raw", rawToolRecipe(script+"; return 1"), false)
				id := f.enqueue(t, a, db.TriggerManual)
				f.step(t, 1)
				f.wantRun(t, id, db.RunSucceeded, "")
			}
			if reqs := agent.Requests(); len(reqs) != 1 || !slices.Equal(reqs[0].RawSources, tc.want) {
				t.Errorf("requests = %+v; want raw sources %v", reqs, tc.want)
			}
		})
	}
}

// ranBefore records an earlier run of a with the recipe text it had then.
func (f *exFixture) ranBefore(t *testing.T, a db.Automation, trigger, text string) {
	t.Helper()
	at := exStart.Add(-time.Hour)
	id := f.enqueueReq(t, db.EnqueueRequest{AutomationID: a.ID, Trigger: trigger, Now: at})
	if ok, err := f.d.ClaimAutomationRun(id, automations.ContentHash([]byte(text)), text, 50000, 5, at); err != nil || !ok {
		t.Fatalf("claim = (%v, %v)", ok, err)
	}
	if err := f.d.FinishAutomationRun(id, db.RunFinish{Status: db.RunSucceeded, Now: at}, nil); err != nil {
		t.Fatal(err)
	}
}

// withoutMail is recipe without its right to read mail.
func withoutMail(recipe string) string {
	return strings.ReplaceAll(recipe, "  - tool:list_emails\n", "")
}

// A value from before the origin was kept counts as what the recipe may read or
// could read in any earlier run, and as every source when no run tells.
func TestState_ValueWithoutANote(t *testing.T) {
	const script = `agent(JSON.stringify(state.get("v"))); return 1`
	reader := rawToolRecipe(script)
	clean := withoutMail(reader)
	live := strings.ReplaceAll(reader, "tool:list_emails", "slack:live")
	email, every := []string{"email"}, []string{"email", "meetings", "slack"}
	for _, tc := range []struct {
		name, state, recipe string
		past                []string // the recipe of each earlier run
		want                []string
	}{
		{"text", `{"v":"text"}`, reader, []string{reader}, email},
		{"an object", `{"v":{"m1":true}}`, reader, []string{reader}, email},
		{"a cursor", `{"v":"1758000000.000100"}`, reader, []string{reader}, nil},
		{"a cursor and no earlier run", `{"v":"1758000000.000100"}`, reader, nil, nil},
		{"a recipe that reads no raw text, and no earlier run", `{"v":"text"}`, clean, nil, every},
		{"a recipe that never read raw text", `{"v":"text"}`, clean, []string{clean, clean}, nil},
		{"the right was there in a past run, now withdrawn", `{"v":"text"}`, clean, []string{clean, reader, clean}, email},
		{"a right given since", `{"v":"text"}`, reader, []string{clean}, email},
		{"two rights in two past runs", `{"v":"text"}`, clean, []string{live, reader}, []string{"email", "slack"}},
		{"an earlier recipe that does not parse", `{"v":"text"}`, clean, []string{"not a recipe", clean}, every},
		{"an earlier run without its recipe", `{"v":"text"}`, clean, []string{"", clean}, every},
		{"a tool that is gone", `{"v":"text"}`, clean, []string{strings.ReplaceAll(reader, "list_emails", "gone"), clean}, every},
		{"a recipe with Live Slack", `{"v":"text"}`, live, []string{live}, []string{"slack"}},
		{"a damaged note", `{"v":"text","$raw_sources":[1]}`, reader, []string{reader}, email},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &automationstest.FakeAgent{}
			f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
			a := f.seedText(t, "raw", tc.recipe, false)
			for _, text := range tc.past {
				f.ranBefore(t, a, db.TriggerCatchUp, text)
			}
			setState(t, f.d, a.ID, tc.state)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			f.wantRun(t, id, db.RunSucceeded, "")
			if reqs := agent.Requests(); len(reqs) != 1 || !slices.Equal(reqs[0].RawSources, tc.want) {
				t.Errorf("requests = %+v; want raw sources %v", reqs, tc.want)
			}
		})
	}
}

// An earlier build kept no note of a flag or a cursor. state.all() gives their
// keys, so they count as any value without a note.
func TestState_AllCountsEntriesWithoutANote(t *testing.T) {
	reader := rawToolRecipe(`agent(JSON.stringify(state.all())); return 1`)
	clean := withoutMail(reader)
	const state = `{"Acquisition":true,"mail":"text","$raw_sources":{"mail":["slack"]}}`
	for _, tc := range []struct {
		name, recipe string
		past         []string
		want         []string
	}{
		{"the recipe reads mail", reader, []string{reader}, []string{"email", "slack"}},
		{"it did once", clean, []string{reader, clean}, []string{"email", "slack"}},
		{"it never did", clean, []string{clean}, []string{"slack"}},
		{"no earlier run", clean, nil, []string{"email", "meetings", "slack"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agent := &automationstest.FakeAgent{}
			f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
			a := f.seedText(t, "raw", tc.recipe, false)
			for _, text := range tc.past {
				f.ranBefore(t, a, db.TriggerCatchUp, text)
			}
			setState(t, f.d, a.ID, state)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			f.wantRun(t, id, db.RunSucceeded, "")
			if reqs := agent.Requests(); len(reqs) != 1 || !slices.Equal(reqs[0].RawSources, tc.want) {
				t.Errorf("requests = %+v; want raw sources %v", reqs, tc.want)
			}
		})
	}
}

// A dry run keeps no state, so it neither tells where a value came from nor adds
// a source to it.
func TestState_DryRunsAreNoHistory(t *testing.T) {
	reader := rawToolRecipe(`agent(JSON.stringify(state.get("v"))); return 1`)
	clean := withoutMail(reader)
	for name, tc := range map[string]struct {
		past []string
		want []string
	}{
		"only a dry run":        {nil, []string{"email", "meetings", "slack"}},
		"a dry run beside runs": {[]string{clean}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			agent := &automationstest.FakeAgent{}
			f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
			a := f.seedText(t, "raw", clean, false)
			f.ranBefore(t, a, db.TriggerDryRun, reader)
			for _, text := range tc.past {
				f.ranBefore(t, a, db.TriggerCatchUp, text)
			}
			setState(t, f.d, a.ID, `{"v":"text"}`)
			id := f.enqueue(t, a, db.TriggerManual)
			f.step(t, 1)
			f.wantRun(t, id, db.RunSucceeded, "")
			if reqs := agent.Requests(); len(reqs) != 1 || !slices.Equal(reqs[0].RawSources, tc.want) {
				t.Errorf("requests = %+v; want raw sources %v", reqs, tc.want)
			}
		})
	}
}

// A recipe that lost its right to read mail is not held for ever: what it sets
// after that carries no source, in the same run and in the next one.
func TestState_SetAgainAfterTheRightIsGone(t *testing.T) {
	agent := &automationstest.FakeAgent{}
	f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
	for _, recipe := range []string{
		rawToolRecipe(`tool("list_emails"); state.set("v", "text"); return 1`),
		withoutMail(rawToolRecipe(`state.set("v", "own words"); agent(state.get("v")); return 1`)),
		withoutMail(rawToolRecipe(`agent(state.get("v")); return 1`)),
	} {
		id := f.enqueue(t, f.seedText(t, "raw", recipe, false), db.TriggerManual)
		f.step(t, 1)
		f.wantRun(t, id, db.RunSucceeded, "")
	}
	reqs := agent.Requests()
	if len(reqs) != 2 || len(reqs[0].RawSources) != 0 || len(reqs[1].RawSources) != 0 {
		t.Errorf("requests = %+v; want two without raw sources", reqs)
	}
}

// The first run of a recipe without raw rights has no earlier run to ask, and
// what it set itself needs none.
func TestState_FirstRunReadsWhatItSet(t *testing.T) {
	agent := &automationstest.FakeAgent{}
	f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
	a := f.seedText(t, "raw", withoutMail(rawToolRecipe(`state.set("v", "own words"); agent(state.get("v")); return 1`)), false)
	id := f.enqueue(t, a, db.TriggerManual)
	f.step(t, 1)
	f.wantRun(t, id, db.RunSucceeded, "")
	if reqs := agent.Requests(); len(reqs) != 1 || len(reqs[0].RawSources) != 0 {
		t.Errorf("requests = %+v; want one without raw sources", reqs)
	}
	if got, want := stateOf(t, f.d, a.ID), `{"v":"own words"}`; got != want {
		t.Errorf("state = %s; want %s", got, want)
	}
}

// What a watch wrote into its track follows the same rule: a right it had in any
// earlier run counts.
func TestRecipeRawSources_RightsOfEarlierRuns(t *testing.T) {
	reader := rawToolRecipe("return 1")
	clean := withoutMail(reader)
	for name, tc := range map[string]struct {
		state string
		past  []string
		want  []string
	}{
		"never had it":                   {`{"v":"text"}`, []string{clean}, nil},
		"had it":                         {`{}`, []string{reader, clean}, []string{"email"}},
		"does not parse":                 {`{}`, []string{"not a recipe", clean}, tools.AllLocalSources()},
		"never ran":                      {`{}`, nil, nil},
		"state of unknown origin":        {`{"v":"text"}`, nil, tools.AllLocalSources()},
		"state of known origin, no runs": {`{"v":"text","$raw_sources":{"v":["slack"]}}`, nil, []string{"slack"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newExFixture(t, exOpts{backends: rawToolBackends(&automationstest.FakeAgent{})})
			a := f.seedText(t, "raw", clean, false)
			for _, text := range tc.past {
				f.ranBefore(t, a, db.TriggerCatchUp, text)
			}
			setState(t, f.d, a.ID, tc.state)
			got := automations.RecipeRawSources(f.d, &a, f.reg)
			slices.Sort(got)
			if want := slices.Sorted(slices.Values(tc.want)); !slices.Equal(slices.Compact(got), want) {
				t.Errorf("%v; want %v", got, want)
			}
		})
	}
}

// A recipe that lost its read permission can still quote what it kept in state.
func TestRecipeRawSources_TextKeptInState(t *testing.T) {
	f := newExFixture(t, exOpts{backends: rawToolBackends(&automationstest.FakeAgent{})})
	a := f.seedText(t, "raw", strings.ReplaceAll(rawToolRecipe("return 1"), "  - tool:list_emails\n", ""), false)
	for _, tc := range []struct {
		state string
		want  []string
	}{
		{`{}`, nil},
		{`{"seen":"own words","$raw_sources":{"seen":[]}}`, nil},
		{`{"seen":"text","more":"text","$raw_sources":{"seen":["email"],"more":["slack","email"]}}`, []string{"email", "slack"}},
		{`{"seen":`, tools.AllLocalSources()},
	} {
		setState(t, f.d, a.ID, tc.state)
		got := automations.RecipeRawSources(f.d, &a, f.reg)
		slices.Sort(got)
		want := slices.Sorted(slices.Values(tc.want))
		if !slices.Equal(slices.Compact(got), want) {
			t.Errorf("%s: %v; want %v", tc.state, got, want)
		}
	}
}

// The note is the engine's: a script neither sees nor writes it, and a dry run
// leaves it as it was.
func TestState_ScriptNeverSeesTheNote(t *testing.T) {
	agent := &automationstest.FakeAgent{}
	f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
	a := f.seedText(t, "raw", rawToolRecipe(`tool("list_emails"); state.set("mail", "text"); return 1`), false)
	id := f.enqueue(t, a, db.TriggerManual)
	f.step(t, 1)
	f.wantRun(t, id, db.RunSucceeded, "")
	const kept = `{"$raw_sources":{"mail":["email"]},"mail":"text"}`
	if got := stateOf(t, f.d, a.ID); got != kept {
		t.Fatalf("state = %s; want %s", got, kept)
	}

	a = f.seedText(t, "raw", rawToolRecipe(`let refused = "";
try { state.set("$raw_sources", {}) } catch (e) { refused = e.name + ": " + e.message }
state.set("mail", "own words");
return [Object.keys(state.all()).join(), String(state.get("$raw_sources")), refused].join("|")`), false)
	r, err := f.e.ExecuteInline(t.Context(), f.enqueue(t, a, db.TriggerDryRun))
	if err != nil {
		t.Fatal(err)
	}
	if want := `mail|undefined|ValidationError: state.set("$raw_sources"): Watchtower keeps this key for itself; use another name`; r.Summary != want {
		t.Errorf("script saw %q; want %q", r.Summary, want)
	}
	if got := stateOf(t, f.d, a.ID); got != kept {
		t.Errorf("state after a dry run = %s; want %s", got, kept)
	}
}

// session() is refused after such a read, before the Desktop is asked, and says
// which call brought the text in.
func TestSession_RefusedAfterStateGaveKeptText(t *testing.T) {
	s := newSessFixture(t, "claude")
	markRaw(s.reg)
	s.reg.Hidden = []string{"email"}
	a := s.seedSession(t, []string{"session:start", "tool:list_emails"}, "", `return session({prompt: state.get("mail")}).status`)
	setState(t, s.d, a.ID, `{"$raw_sources":{"mail":["email"]},"mail":"text"}`)
	id := s.enqueue(t, a, db.TriggerManual)
	s.step(t, 1)
	if r := s.run(t, id); r.Status != db.RunFailed || !strings.Contains(r.Error, "session(): Email is kept on this Mac") ||
		!strings.Contains(r.Error, "with state.get()") {
		t.Fatalf("run = %s (%s); want it refused", r.Status, r.Error)
	}
	if pending, err := s.d.PendingAutomationSessionSteps(); err != nil || len(pending) != 0 {
		t.Errorf("pending = %+v, %v; want none", pending, err)
	}
}

// A resumed run gets the value from its log: the source comes from there too,
// also when another run changed the state meanwhile, and its own state.set
// keeps it.
func TestAuto08_ResumedRunRemembersWhatStateGave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent := &automationstest.FakeAgent{}
		w := newWriteFixtureOpts(t, exOpts{backends: rawToolBackends(agent)})
		a := w.seedText(t, "raw", rawToolRecipe(`state.set("copy", state.get("mail"));
tool("create_target", {text: "Reply to acme", reason: "scheduled"}, {wait: true});
agent("a"); return 1`), false)
		setState(t, w.d, a.ID, `{"$raw_sources":{"mail":["email"]},"mail":"text"}`)
		id := w.enqueue(t, a, db.TriggerManual)
		w.stopWhileWaiting(t, id)
		action := w.onlyAction(t)
		setState(t, w.d, a.ID, `{"mail":3}`)
		w.restart()
		stop := runExecutor(t, w.exFixture)
		defer stop()
		w.waitStatus(t, id, db.RunWaiting)
		w.approveAndApply(t, action.ID)
		w.e.Wake()
		if r := w.waitEnded(t, id); r.Status != db.RunSucceeded {
			t.Fatalf("run = %s (%s)", r.Status, r.Error)
		}
		if reqs := agent.Requests(); len(reqs) != 1 || !slices.Equal(reqs[0].RawSources, []string{"email"}) {
			t.Errorf("requests = %+v; want raw source email", reqs)
		}
		if got, want := stateOf(t, w.d, a.ID), `{"$raw_sources":{"copy":["email"]},"copy":"text","mail":3}`; got != want {
			t.Errorf("state = %s; want %s", got, want)
		}
	})
}

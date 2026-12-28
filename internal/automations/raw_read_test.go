package automations_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// markRaw makes list_emails of reg a tool that returns Email's raw text.
func markRaw(reg *automationstest.FakeRegistry) {
	t := *reg.Tools["list_emails"]
	t.RawText, t.RawSources = tools.RawRefuse, []string{"email"}
	reg.Tools["list_emails"] = &t
}

func rawToolBackends(agent automations.AgentRunner) func(f *exFixture, b *automations.Backends) {
	return func(f *exFixture, b *automations.Backends) {
		markRaw(f.reg)
		b.Agent = agent
	}
}

const rawToolPerms = "permissions:\n  - tool:list_emails\n  - tool:list_targets\n  - tool:create_target\n  - agent:run\n  - llm:light\n"

func rawToolRecipe(script string) string {
	return "---\nname: Raw read\ntrigger:\n  manual: true\n" + rawToolPerms + "outputs: [report]\n---\nReads mail.\n\n```js\n" + script + "\n```\n"
}

// The script reads as a reader on this Mac, and agent() learns of every source
// it read before, a failed read included; a tool with no raw text marks nothing.
func TestTool_AgentKnowsRawTextRead(t *testing.T) {
	for _, tc := range []struct {
		script  string
		readErr error
		want    []string
	}{
		{script: `agent("a"); tool("list_emails"); return 1`},
		{script: `tool("list_targets"); agent("a"); return 1`},
		{script: `tool("list_emails"); agent("a"); return 1`, want: []string{"email"}},
		{script: `tool("list_emails"); tool("list_targets"); llm("x"); agent("a"); return 1`, want: []string{"email"}},
		{script: `let s; try { tool("list_emails") } catch (e) { s = e.message } agent("a " + s); return 1`,
			readErr: errors.New("mail 7 says: secret"), want: []string{"email"}},
	} {
		agent := &automationstest.FakeAgent{}
		f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
		f.reg.ReadErrors = map[string]error{"list_emails": tc.readErr}
		a := f.seedText(t, "raw", rawToolRecipe(tc.script), false)
		id := f.enqueue(t, a, db.TriggerManual)
		f.step(t, 1)
		f.wantRun(t, id, db.RunSucceeded, "")
		if reqs := agent.Requests(); len(reqs) != 1 || !slices.Equal(reqs[0].RawSources, tc.want) {
			t.Errorf("%s: requests = %+v; want raw sources %v", tc.script, reqs, tc.want)
		} else if reqs[0].Binding.LocalModel {
			t.Errorf("%s: agent() is bound as a model on this Mac", tc.script)
		}
		for _, r := range f.reg.ReadCalls() {
			if !r.Binding.LocalModel {
				t.Errorf("%s: %s was read for a cloud model", tc.script, r.Name)
			}
		}
	}
}

// A search that names its sources marks only those: the step's own arguments
// prove it.
func TestTool_SearchMarksOnlyTheSourcesItNamed(t *testing.T) {
	for args, want := range map[string][]string{
		`{queries: ["acme"], sources: ["jira", "digest"]}`: nil,
		`{queries: ["acme"], sources: ["jira", "gmail"]}`:  {"email"},
		`{queries: ["acme"]}`:                              tools.AllLocalSources(),
		// Arguments too long for the log prove nothing.
		`{queries: ["a".repeat(5000)], sources: ["jira"]}`: tools.AllLocalSources(),
	} {
		agent := &automationstest.FakeAgent{}
		f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
		f.reg.Tools["search_knowledge"] = tools.NewSearchKnowledge()
		script := `tool("search_knowledge", ` + args + `); agent("a"); return 1`
		a := f.seedText(t, "raw", strings.ReplaceAll(rawToolRecipe(script), "tool:list_emails", "tool:search_knowledge"), false)
		id := f.enqueue(t, a, db.TriggerManual)
		f.step(t, 1)
		f.wantRun(t, id, db.RunSucceeded, "")
		if reqs := agent.Requests(); len(reqs) != 1 || !slices.Equal(reqs[0].RawSources, want) {
			t.Errorf("%s: requests = %+v; want raw sources %v", args, reqs, want)
		}
	}
}

// A run resumed after a restart gets the read's answer from its log, and agent()
// still knows of it.
func TestTool_ResumedRunRemembersRawTextRead(t *testing.T) {
	testResumedRunRemembers(t, `tool("list_messages", {query: "acme"})`, 1)
}

// So it does after an agent() on this Mac that read by itself.
func TestAgent_ResumedRunRemembersRawTextRead(t *testing.T) {
	testResumedRunRemembers(t, `agent("read")`, 2)
}

func testResumedRunRemembers(t *testing.T, read string, agents int) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		agent := &automationstest.FakeAgent{Result: automations.AgentResult{RawRead: []string{"slack"}}}
		w := newWriteFixtureOpts(t, exOpts{backends: rawToolBackends(agent)})
		if err := w.reg.Register(tools.NewListMessages()); err != nil {
			t.Fatal(err)
		}
		a := w.seedText(t, "raw", strings.ReplaceAll(rawToolRecipe(read+`;
tool("create_target", {text: "Reply to acme", reason: "scheduled"}, {wait: true});
agent("a"); return 1`), "tool:list_emails", "tool:list_messages"), false)
		id := w.enqueue(t, a, db.TriggerManual)
		w.stopWhileWaiting(t, id)
		action := w.onlyAction(t)
		w.restart()
		stop := runExecutor(t, w.exFixture)
		defer stop()
		w.waitStatus(t, id, db.RunWaiting)
		w.approveAndApply(t, action.ID)
		w.e.Wake()
		if r := w.waitEnded(t, id); r.Status != db.RunSucceeded {
			t.Fatalf("run = %s (%s)", r.Status, r.Error)
		}
		if reqs := agent.Requests(); len(reqs) != agents || !slices.Equal(reqs[agents-1].RawSources, []string{"slack"}) {
			t.Errorf("requests = %+v; want raw source slack", reqs)
		}
	})
}

// What an agent() read is kept in its step's summary, failed calls included. A
// summary too long to keep whole counts as any source; one with no read as none.
func TestAgent_StepKeepsWhatTheAgentRead(t *testing.T) {
	email := []string{"email"}
	for _, tc := range []struct {
		name   string
		result automations.AgentResult
		err    error
		want   []string
	}{
		{"read", automations.AgentResult{Text: "ok", RawRead: email}, nil, email},
		{"read and failed", automations.AgentResult{RawRead: email}, errors.New("stopped"), email},
		{"read nothing", automations.AgentResult{Text: "ok"}, nil, nil},
		{"failed before a read", automations.AgentResult{}, errors.New("stopped"), nil},
		// The text makes way: a cloud agent read nothing raw, however long its reply.
		{"long reply", automations.AgentResult{Text: strings.Repeat("\x01", 2000), RawRead: email}, nil, email},
		{"long reply, read nothing", automations.AgentResult{Text: strings.Repeat("\x01", 2000)}, nil, nil},
		{"many reads", automations.AgentResult{Text: "ok", RawRead: slices.Repeat(email, 2000)}, nil, email},
		{"many reads and failed", automations.AgentResult{RawRead: slices.Repeat(email, 2000)}, errors.New("stopped"), email},
	} {
		agent := &automationstest.FakeAgent{Result: tc.result, Err: tc.err}
		f := newExFixture(t, exOpts{backends: rawToolBackends(agent)})
		a := f.seedText(t, "raw", rawToolRecipe(`for (const s of ["a", "b"]) { try { agent(s) } catch (e) {} } return 1`), false)
		id := f.enqueue(t, a, db.TriggerManual)
		f.step(t, 1)
		f.wantRun(t, id, db.RunSucceeded, "")
		if reqs := agent.Requests(); len(reqs) != 2 || reqs[0].RawSources != nil || !slices.Equal(reqs[1].RawSources, tc.want) {
			t.Errorf("%s: requests = %+v; want the second with raw sources %v", tc.name, reqs, tc.want)
		}
	}
}

// session() starts a cloud agent, so after a read of a source kept on this Mac
// it is refused, in a dry run too.
func TestSession_RefusedAfterAToolReadKeptText(t *testing.T) {
	const read = `tool("list_emails"); return session({prompt: "x"}).status`
	const start = `const s = session({prompt: "x", wait: "none"}); tool("list_emails"); return s.status`
	for _, tc := range []struct {
		name, script string
		hidden       []string
		refused      bool
	}{
		{"kept", read, []string{"email"}, true},
		{"another source kept", read, []string{"slack"}, false},
		{"nothing kept", read, nil, false},
		{"started before the read", start, []string{"email"}, false},
	} {
		d := db.OpenTestDB(t)
		wb, _ := newWorkbench(t, d)
		r, err := automations.ParseRecipe("review", []byte(sessRecipeText([]string{"session:start", "tool:list_emails"}, "", tc.script)), sessWorkbenchScope(wb))
		if err != nil {
			t.Fatal(err)
		}
		reg := fakeTools()
		markRaw(reg)
		reg.Hidden = tc.hidden
		rep, err := automations.DryRunInMemory(context.Background(), automations.Backends{DB: d, Registry: reg,
			Clock:     automationstest.NewFakeClock(exStart),
			Workbench: automations.NewWorkbenchResolver(d, func() string { return "claude" }, func(string) bool { return false })}, r, automations.DryRunOptions{})
		if err != nil {
			t.Fatal(err)
		}
		refused := rep.Status == db.RunFailed && strings.Contains(rep.Error, "session(): Email is kept on this Mac")
		if refused != tc.refused || !refused && rep.Status != db.RunSucceeded {
			t.Errorf("%s: %s (%s); want refused %v", tc.name, rep.Status, rep.Error, tc.refused)
		}
	}
}

// A live run is refused before the Desktop is asked for a session, also when the
// prompt is only what llm() made of the text.
func TestSession_RefusedBeforeTheDesktopIsAsked(t *testing.T) {
	s := newSessFixture(t, "claude")
	markRaw(s.reg)
	s.reg.Hidden = []string{"email"}
	a := s.seedSession(t, []string{"session:start", "tool:list_emails", "llm:light"}, "", `const s = llm("Sum up: " + JSON.stringify(tool("list_emails"))); return session({prompt: s}).status`)
	id := s.enqueue(t, a, db.TriggerManual)
	s.step(t, 1)
	if r := s.run(t, id); r.Status != db.RunFailed || !strings.Contains(r.Error, "Email is kept on this Mac") {
		t.Fatalf("run = %s (%s); want it refused", r.Status, r.Error)
	}
	if pending, err := s.d.PendingAutomationSessionSteps(); err != nil || len(pending) != 0 {
		t.Errorf("pending = %+v, %v; want none", pending, err)
	}
}

// The engine's own words are shown; anything like them that is not on the list
// can be the script's.
func TestKnownStep_EngineWords(t *testing.T) {
	for _, name := range []string{"log", "light", "strong"} {
		if !automations.KnownStepName(name, nil) {
			t.Errorf("name %q is hidden", name)
		}
	}
	for _, entry := range []string{"llm:light", "llm:strong"} {
		if !automations.KnownStepPermission(entry, nil) {
			t.Errorf("permission %q is hidden", entry)
		}
	}
	for _, word := range []string{"", "light ", "llm:secret", "mcp:log/light"} {
		if automations.KnownStepName(word, nil) || automations.KnownStepPermission(word, nil) {
			t.Errorf("%q is shown", word)
		}
	}
}

// The wait for the app can last days, so the request carries what the run read:
// the Desktop checks it against the setting as it is when it starts the session,
// and its refusal is the run's error. AutomationQueries reads the same shape.
func TestSession_RequestCarriesWhatTheRunRead(t *testing.T) {
	for script, want := range map[string]string{
		`tool("list_emails"); return session({prompt: "x"}).status`: `{"raw_reads":[{"source":"email","by":"list_emails"}]}`,
		`return session({prompt: "x"}).status`:                      `{"raw_reads":[]}`,
	} {
		synctest.Test(t, func(t *testing.T) {
			s := newSessFixture(t, "claude")
			markRaw(s.reg)
			runID, p := s.startSession(t, s.seedSession(t, []string{"session:start", "tool:list_emails"}, "", script))
			if st := s.sessionStep(t, runID); st.ResultSummary != want {
				t.Errorf("%s: summary = %q; want %q", script, st.ResultSummary, want)
			}
			const refusal = "session(): Email is kept on this Mac"
			if ok, err := s.d.EndAutomationSessionStep(p.StepID, db.SessionStepLaunchFailed, refusal); err != nil || !ok {
				t.Fatalf("end = %v, %v", ok, err)
			}
			if r := s.finish(t, runID, db.RunFailed, db.ErrKindScript); !strings.Contains(r.Error, refusal) {
				t.Errorf("run error = %q; want the Desktop's refusal", r.Error)
			}
		})
	}
}

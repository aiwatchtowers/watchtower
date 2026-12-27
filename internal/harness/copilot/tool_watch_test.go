package copilot

import (
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"watchtower/internal/ai"
	"watchtower/internal/digest"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

func sent(body string) string {
	return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{` + body + `}}}` + "\n"
}

func says(messageID, text string) string {
	id := ""
	if messageID != "" {
		id = `"messageId":"` + messageID + `",`
	}
	return sent(`"sessionUpdate":"agent_message_chunk",` + id + `"content":{"type":"text","text":"` + text + `"}`)
}

const (
	toolStep = `"sessionUpdate":"tool_call","toolCallId":"c1","kind":"other","status":"pending","rawInput":{},"title":`
	endTurn  = `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`
)

func wantRefused(t *testing.T, err error) {
	t.Helper()
	got := failureOf(t, err)
	if got.Category != providers.InvalidOutput || !errors.Is(err, ErrToolRefused) {
		t.Errorf("%s %v, want a refused tool", got.Category, err)
	}
	if text := logredact.Full(err); !strings.Contains(text, "permission") && !strings.Contains(text, "tool") {
		t.Errorf("text %q does not say what happened", text)
	}
}

// With our server only its tools exist and run unasked; its name is new at
// each launch, so no server of the same name can be waiting for it.
func TestCopilotToolsServer(t *testing.T) {
	f, got := scripted(t, nil)
	t.Setenv("WT_TEST_SOCKET", "sock")
	t.Setenv(homeVar, "/owner/copilot")
	temp := t.TempDir()
	t.Setenv(tempVar, temp)
	c := NewClient("auto", "x.db", f.cfg)
	c.SetMCPArgs([]string{"--chat"})
	c.SetMCPEnvVars([]string{"WT_TEST_SOCKET", "WT_TEST_UNSET"})
	for range 2 {
		if _, _, err := c.QuerySync(ctxFor(t), "", "hi", ""); err != nil {
			t.Fatal(logredact.Full(err))
		}
	}
	raw, _ := os.ReadFile(got)
	if s := string(raw); !strings.Contains(s, `"args":["mcp","--db-path","x.db","--chat","--ready-file","`+temp+`/wt-agent-call-`) || !strings.Contains(s, `{"name":"WT_TEST_SOCKET","value":"sock"}`) ||
		!strings.Contains(s, `{"name":"COPILOT_HOME","value":"/owner/copilot"}`) || !strings.Contains(s, `{"name":"TMPDIR","value":"`+temp+`"}`) || strings.Contains(s, "WT_TEST_UNSET") {
		t.Errorf("session/new %s", s)
	}
	names := regexp.MustCompile(`"name":"(watchtower_[0-9a-f]{12})"`).FindAllStringSubmatch(string(raw), -1)
	launches := f.launches(t)
	if len(names) != 2 || len(launches) != 2 || names[0][1] == names[1][1] {
		t.Fatalf("server names %q in %d launches, want a new one each", names, len(launches))
	}
	for i, l := range launches {
		name := names[i][1]
		if want := "args=--acp --disable-builtin-mcps --no-auto-update --sync-session=off --disallow-temp-dir --deny-tool=shell --deny-tool=write" +
			" --allow-tool=" + name + " --available-tools=" + name + " home="; !strings.HasPrefix(l, want) {
			t.Errorf("launch %q, want %q", l, want)
		}
	}
}

// Our server must not take the call's TMPDIR for its own, also when there is
// no other to give it.
func TestCopilotServerGetsAnUnsetTempFolderBack(t *testing.T) {
	f, got := scripted(t, nil)
	c := NewClient("auto", "x.db", f.cfg)
	c.SetChildEnv(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, tempVar+"=") }))
	if _, _, err := c.QuerySync(ctxFor(t), "", "hi", ""); err != nil {
		t.Fatal(logredact.Full(err))
	}
	if raw, _ := os.ReadFile(got); !strings.Contains(string(raw), `{"name":"TMPDIR","value":""}`) {
		t.Errorf("session/new %s", raw)
	}
}

func TestCopilotWithoutServerAllowsNoTool(t *testing.T) {
	f, _ := scripted(t, nil)
	noMCP := NewClient("auto", "x.db", f.cfg)
	noMCP.SetNoMCPServers()
	if _, err := generateOn(t, f); err != nil {
		t.Fatal(logredact.Full(err))
	}
	if _, _, err := noMCP.QuerySync(ctxFor(t), "", "hi", ""); err != nil {
		t.Fatal(logredact.Full(err))
	}
	for _, l := range f.launches(t) {
		if strings.Contains(l, "--allow-tool") || !regexp.MustCompile(` --deny-tool=shell --deny-tool=write --available-tools=watchtower_[0-9a-f]{12} `).MatchString(l) {
			t.Errorf("launch %q", l)
		}
	}
}

// captured is the agent's side of a recorded turn, before and after our answer
// to its permission request, for a scripted agent.
func captured(t *testing.T, name string) (before, after string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/capture-1.0.125/permission/" + name + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	to := &before
	for line := range strings.Lines(strings.ReplaceAll(string(raw), "00000000-0000-4000-8000-000000000001", "s")) {
		if msg, ok := strings.CutPrefix(line, `{"dir":"agent->client","msg":`); ok {
			*to += strings.TrimSuffix(strings.TrimSpace(msg), "}") + "\n"
		} else if strings.Contains(line, `"outcome"`) {
			to = &after
		}
	}
	if !strings.Contains(before+after, `"id":3,"result"`) {
		t.Fatalf("%s: no end of the turn", name)
	}
	return before, after
}

// Copilot ends a turn at a refused permission as if it were done. The refusal
// goes out, and the call fails with a text for the owner, not with half an
// answer. The recorded turns, with a text put ahead of them.
func TestCopilotRefusedPermissionIsNoAnswer(t *testing.T) {
	for _, name := range []string{"reject", "unknown-tool"} {
		t.Run(name, func(t *testing.T) {
			before, after := captured(t, name)
			f, got := scripted(t, map[string]string{"session/prompt": says("m1", "Let me see.") + before, "refused": after})
			c := NewClient("auto", "x.db", f.cfg)
			_, _, err := c.QuerySync(ctxFor(t), "", "hi", "")
			wantRefused(t, err)

			c.EmitToolEvents()
			calls := ledger(t)
			chunks, errs, _ := c.Query(ctxFor(t), "", "hi", "")
			text := ""
			for chunk := range chunks {
				text += chunk.Text
			}
			wantRefused(t, <-errs)
			if strings.Contains(text, "cancelled by user") {
				t.Errorf("text %q blames the owner", text)
			}
			if got := calls(); len(got) != 1 || got[0].OK {
				t.Errorf("ledger %+v, want one failed row", got)
			}
			if raw, _ := os.ReadFile(got); strings.Count(string(raw), `"optionId":"reject_once"`) != 2 || strings.Contains(string(raw), "allow_") {
				t.Errorf("the answers to the requests: %s", raw)
			}
		})
	}
}

// The recorded turn of an allowed server: no request, and the answer is whole.
func TestCopilotAllowedServerRunsUnasked(t *testing.T) {
	turn, _ := captured(t, "allow")
	f, _ := scripted(t, map[string]string{"session/prompt": turn})
	text, _, err := NewClient("auto", "x.db", f.cfg).QuerySync(ctxFor(t), "", "hi", "")
	if err != nil || text != "exampleexample" {
		t.Errorf("answer %q, %v", text, err)
	}
	// Without a server the same turn is one that must not happen.
	_, err = generateOn(t, f)
	wantRefused(t, err)
}

// Also when the request never reached the gate, as the kit refuses some itself.
func TestCopilotCancelledNoticeIsNoAnswer(t *testing.T) {
	f, _ := scripted(t, map[string]string{"session/prompt": says("", cancelledNotice) + endTurn})
	_, err := generateOn(t, f)
	wantRefused(t, err)
}

func TestCopilotToolInAToolFreeCallFailsIt(t *testing.T) {
	f, _ := scripted(t, map[string]string{"session/prompt": sent(toolStep+`"Viewing a file"`) + says("m1", "Hello") + endTurn})
	_, err := generateOn(t, f)
	wantRefused(t, err)
	// And one that never ends its turn is stopped at the step.
	f, _ = scripted(t, map[string]string{"session/prompt": sent(toolStep+`"Viewing a file"`) +
		sent(`"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed"`)})
	_, err = generateOn(t, f)
	wantRefused(t, err)
}

func TestCopilotToolNamesAreTheOtherProviders(t *testing.T) {
	w := toolWatch{tools: "watchtower_0", mounted: true}
	for in, want := range map[string]string{
		"watchtower_0-create_target": "mcp__watchtower__create_target", "watchtower_1-x": "watchtower_1-x", "boxes-x": "boxes-x",
	} {
		c, show := w.pass(ai.StreamChunk{Tool: &ai.ToolEvent{Name: in}})
		if !show || c.Tool.Name != want {
			t.Errorf("%s: %q, want %q", in, c.Tool.Name, want)
		}
	}
	if w.err() != nil {
		t.Error(w.err())
	}
}

// The model is a flag only when somebody chose one: "auto" is Copilot's own
// default.
func TestCopilotModelFlagOnlyForAChosenModel(t *testing.T) {
	for model, want := range map[string]string{"": "", "auto": "", "gpt-x": "--model gpt-x"} {
		argv := strings.Join(launchArgs("copilot", model, "w", true), " ")
		if got := strings.Contains(argv, "--model"); got != (want != "") || !strings.Contains(argv, want) {
			t.Errorf("model %q: %s", model, argv)
		}
	}
}

// Without our server the notice is expected (the test below). With it our
// tools are missing: the call fails as an outage and is not charged to the
// item it was made for.
func TestCopilotToolsThatDidNotStartFailTheCall(t *testing.T) {
	for name, answers := range map[string]map[string]string{
		// The turn never ends on its own.
		"notice": {"session/prompt": says("", `Info: Unknown tool name in the tool allowlist: \"%SERVER%\"`)},
		// A server that exits at once gives no notice, only an answer without tools.
		"no notice": {"server": "exits"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := scripted(t, answers)
			wantToolsNotStarted(t, f)
		})
	}
}

func wantToolsNotStarted(t *testing.T, f *fakeCopilot) {
	t.Helper()
	calls := ledger(t)
	_, _, err := NewClient("auto", "x.db", f.cfg).QuerySync(ctxFor(t), "", "hi", "")
	if got := failureOf(t, err); got.Category != providers.Transport || !errors.Is(err, acpkit.ErrToolsNotStarted) || !errors.Is(err, digest.ErrAICall) {
		t.Errorf("%s %v, want an outage", got.Category, err)
	}
	if text := logredact.Full(err); !strings.Contains(text, "Watchtower's tools did not start") {
		t.Errorf("text %q", text)
	}
	if rows := calls(); len(rows) != 1 || rows[0].OK {
		t.Errorf("ledger %+v, want one failed row", rows)
	}
}

// Copilot waits for a server that is slow to start, and so does the check.
// A call without a server has nothing to wait for.
func TestCopilotToolsThatStartedLateAreFine(t *testing.T) {
	f, _ := scripted(t, map[string]string{"server": "slow"})
	if text, _, err := NewClient("auto", "x.db", f.cfg).QuerySync(ctxFor(t), "", "hi", ""); err != nil || text != "Hello" {
		t.Errorf("answer %q, %v", text, err)
	}
	f, _ = scripted(t, map[string]string{"server": "exits"})
	if text, err := generateOn(t, f); err != nil || text != "Hello" {
		t.Errorf("without a server: answer %q, %v", text, err)
	}
}

// Copilot's note on a name in its allowlist is not a part of the answer.
func TestCopilotAllowlistNoticeIsNotTheAnswer(t *testing.T) {
	w := toolWatch{tools: "watchtower_0"}
	got := ""
	for _, text := range []string{`Info: Unknown tool name in the tool allowlist: "watchtower_0"`, "\n\nHello", "\n\nbye"} {
		if c, show := w.pass(ai.StreamChunk{Text: text}); show {
			got += c.Text
		}
	}
	if got != "Hello\n\nbye" || w.err() != nil {
		t.Errorf("answer %q, %v", got, w.err())
	}
	other := `Info: Unknown tool name in the tool allowlist: "x"`
	if c, show := w.pass(ai.StreamChunk{Text: other}); !show || c.Text != other {
		t.Error("another text was cut")
	}
}

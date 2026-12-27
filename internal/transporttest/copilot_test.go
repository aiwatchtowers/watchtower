package transporttest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/harness/copilot"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// copilotAdapter drives the fake CLI as `copilot --acp`. A turn is one
// process and a chat turn replays the history. Its token usage never says
// which limit was hit, so a spent allowance is a rate limit (no Quota).
var copilotAdapter = &Adapter{
	Name:     "copilot",
	Provider: "copilot",
	Caps: Caps{Tools: "watchtower", ToolEvents: true, TextStream: "token", Usage: "split",
		Images: true, ReadFolder: "folder_tools", TurnCap: "counted", Interrupt: "kill_turn", ChildProcess: true,
		FailureSignal: "none", InterruptSignal: "pull", PhoneInput: true, Analytics: true,
		SessionStart: true, OwnerText: true, ToolState: true},
	Batch: func(r *run) digest.Generator { return copilot.NewGenerator(fakeModel, fakeModel, copilotConfig()) },
	Stream: func(r *run) chat.Querier {
		c := copilotClient(r)
		if r.maxTurns > 0 {
			c.SetMaxTurns(r.maxTurns)
			r.capApplied = true
		}
		c.SetReadFolder(r.readFolder)
		return c
	},
	Chat: func(r *run) chat.Backend {
		return chat.NewTurnBackend(copilotClient(r), r.chatDB(), r.conv, chat.WithSystemPrompt(sysPrompt))
	},
	Session: copilotSession,
}

// TestCopilot_FolderToolsGone: a folder call whose tool server was not there
// to the end is no good answer, though Copilot gave one.
func TestCopilot_FolderToolsGone(t *testing.T) {
	for file, want := range map[string]string{
		"read_folder_not_started": "Watchtower's tools did not start in Copilot",
		"read_folder_stopped":     "Watchtower's tools stopped during the answer",
	} {
		t.Run(file, func(t *testing.T) {
			o := runCell(t, copilotAdapter, &Scenario{Fixture: Fixture{File: file, ReadFolder: true}}, LevelStream)
			for _, e := range o.FakeErrors {
				t.Error(e)
			}
			var f *providers.Failure
			if !errors.As(o.Err, &f) || f.Category != providers.Transport {
				t.Fatalf("got %v, want a transport failure", o.Err)
			}
			if full := logredact.Full(o.Err); !strings.Contains(full, want) {
				t.Errorf("got %q, want %q", full, want)
			}
			if !strings.Contains(o.text(), "It says hello.") {
				t.Errorf("the answer is missing: %q", o.text())
			}
		})
	}
}

// copilotConfig names the fake binary and a workspace under the suite's
// HOME, where the background roles' private Copilot home goes.
func copilotConfig() *config.Config {
	return &config.Config{ActiveWorkspace: "test",
		Agents: map[string]config.AgentConfig{"copilot": {Path: bins.copilot}}}
}

// copilotClient always mounts the watchtower server, as the chat does:
// without it a tool step fails the call. The fake only marks
// it as started.
func copilotClient(r *run) *copilot.Client {
	c := copilot.NewClient(fakeModel, filepath.Join(r.dir, "mcp.db"), copilotConfig())
	c.EmitToolEvents()
	return c
}

// copilotHooks is the folder of the captured hook payloads (CAPTURE.md 0.4),
// from cmd/testdata.
const copilotHooks = "../../internal/harness/copilot/testdata/capture-1.0.125/hooks/"

var copilotSession = &sessionAgent{
	kind:      "copilot",
	hooks:     installCopilotHooks,
	installed: installCopilotHooks,
	// Only the source "new" is captured; the others are Copilot's documented
	// names, sent in the captured payload.
	sessionStart: func(source string) hookCall {
		return hookCall{event: "sessionStart", payload: copilotHooks + "sessionStart.stdin.json",
			set: map[string]any{"source": source}}
	},
	events: map[sessionStep][]hookCall{
		stepPrompt: {{event: "userPromptSubmitted", payload: copilotHooks + "userPromptSubmitted.stdin.json"}},
		stepTool:   {{event: "postToolUse", payload: copilotHooks + "postToolUse.stdin.json"}},
		stepPermission: {
			{event: "PermissionRequest", payload: copilotHooks + "PermissionRequest.stdin.json"},
			{event: "Notification", payload: copilotHooks + "Notification.stdin.json"},
		},
		stepStop: {{event: "agentStop", payload: copilotHooks + "agentStop.stdin.json"}},
		stepForeignPrompt: {{event: "userPromptSubmitted", payload: copilotHooks + "userPromptSubmitted.stdin.json",
			set: map[string]any{"sessionId": foreignSessionID}}},
		// stepFailure, stepSubagentStart, stepSubagentStop: no captured hook.
	},
	pull: copilotPull,
	transcriptPath: func(e *sessionEnv) string {
		return filepath.Join(copilotHome(e), "session-state", sessionID, "events.jsonl")
	},
	transcript: writeCopilotEvents,
	agentHome:  copilotHome,
}

func copilotHome(e *sessionEnv) string { return filepath.Join(e.home, ".copilot") }

// installCopilotHooks installs the user hook file and returns its commands.
func installCopilotHooks(t *testing.T, _ string, _ int64) map[string][]string {
	t.Helper()
	home := t.TempDir()
	env := harness.Env{Overrides: map[harness.ID]harness.Override{
		copilot.ID: {Home: func() string { return home }}}}
	if err := (copilot.Module{}).InstallUser(env, bins.watchtower); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, "hooks", "watchtower.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Hooks map[string][]struct {
			Bash string `json:"bash"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for event, hooks := range file.Hooks {
		for _, h := range hooks {
			out[event] = append(out[event], h.Bash)
		}
	}
	return out
}

// copilotPull: a cancelled turn fires no hook, so `workbench session-probe`
// reads its abort line (the file is written first, the abort stamped now).
func copilotPull(t *testing.T, e *sessionEnv, step sessionStep, _ *sessionResult) error {
	if step != stepInterrupt {
		return fmt.Errorf("copilot: no hook reports %q and no pull signal reads it", step)
	}
	writeCopilotEvents(t, e.transcript, "aborted")
	restampRollout(t, e.transcript, time.Now())
	return sessionProbe(e)
}

// writeCopilotEvents writes an events.jsonl at path: the aborted turn for
// "aborted", else one answered turn. Copilot's feed has no subagents list,
// so "subagents" is the same turn.
func writeCopilotEvents(t *testing.T, path, kind string) {
	src := "ok"
	if kind == "aborted" {
		src = kind
	}
	writeTranscript(t, path, kind, filepath.Join("testdata", "copilot", "session_events_"+src+".jsonl"))
}

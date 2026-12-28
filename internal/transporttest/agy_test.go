package transporttest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/devpack"
	"watchtower/internal/digest"
	"watchtower/internal/harness"
	"watchtower/internal/harness/agy"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// agyAdapter drives the fake CLI as `agy acp`. A chat keeps one process and
// session over its turns; every other call is a process of its own, under a
// private root in the suite's HOME.
//
// Its unsupported cells: no PDF or web search (agy's llm_caps), no Quick
// Connections (the tool guard allows the watchtower server alone).
var agyAdapter = &Adapter{
	Name:     "agy",
	Provider: "agy",
	// A spent limit is typed as a quota (harness/agy/failure.go). No quota
	// refusal has been captured: the words in testdata/agy/fail_quota*.jsonl
	// are made up, so fail-quota shows that our words are typed, not that agy
	// says them.
	Caps: Caps{Quota: true, Tools: "watchtower", ToolEvents: true, TextStream: "token", Usage: "split",
		Images: true, ReadFolder: "folder_tools", TurnCap: "counted", Interrupt: "in_turn", WarmSession: true, ChildProcess: true,
		FailureSignal: "hook", InterruptSignal: "pull", PhoneInput: true, Analytics: true, SubagentFeed: true,
		SessionStart: true, OwnerText: true, ToolState: true},
	Batch: func(*run) digest.Generator {
		return agy.NewGenerator(fakeModel, fakeModel, agyConfig())
	},
	Stream: func(r *run) chat.Querier {
		c := agyClient(r)
		if r.maxTurns > 0 {
			c.SetMaxTurns(r.maxTurns)
			r.capApplied = true
		}
		c.SetReadFolder(r.readFolder)
		return c
	},
	Chat: func(r *run) chat.Backend {
		return chat.NewTurnBackend(agyClient(r), r.chatDB(), r.conv, chat.WithSystemPrompt(sysPrompt))
	},
	Session: agySession,
}

// TestAgy_FolderToolsGone: a folder call whose tool server was not there to the
// end is no good answer, though agy gave one.
func TestAgy_FolderToolsGone(t *testing.T) {
	for file, want := range map[string]string{
		"read_folder_not_started": "Watchtower's tools did not start in Antigravity CLI",
		"read_folder_stopped":     "Watchtower's tools stopped during the answer",
	} {
		t.Run(file, func(t *testing.T) {
			o := runCell(t, agyAdapter, &Scenario{Fixture: Fixture{File: file, ReadFolder: true}}, LevelStream)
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

// agyConfig names the fake binary: an agy installed on the machine is never
// looked up.
func agyConfig() *config.Config {
	return &config.Config{ActiveWorkspace: "test",
		Agents: map[string]config.AgentConfig{"agy": {Path: bins.agy}}}
}

// agyClient mounts the watchtower server, as the chat does: without it a tool
// step fails the call. The fake starts no server: for a folder turn it only
// marks it as started.
func agyClient(r *run) *agy.Client {
	c := agy.NewClient(fakeModel, filepath.Join(r.dir, "mcp.db"), agyConfig())
	c.EmitToolEvents()
	return c
}

// agyCaptures is the folder of the captured hook payloads and transcripts of
// the terminal program, from this package.
const agyCaptures = "../harness/agy/testdata/l0/tui-1.6.4/"

// agyCall is one captured hook call: a line of the capture's payloads.
func agyCall(event, capture string, line int, set map[string]any) hookCall {
	return hookCall{event: event, payload: "../../internal/transporttest/" + agyCaptures + "hooks_" + capture + ".golden.jsonl",
		line: line, set: set}
}

var agySession = &sessionAgent{
	kind:      "agy",
	hooks:     installAgyHooks,
	installed: installAgyHooks,
	// agy names no source. A resumed conversation has no SessionStart: its
	// first hook is the PreInvocation of its first prompt. Only a new
	// conversation's SessionStart is captured; "clear" and "compact" send it
	// under the next id.
	sessionStart: func(source string) hookCall {
		if source == "resume" {
			return agyCall("PreInvocation", "resumed_turn", 1, nil)
		}
		return agyCall("SessionStart", "plain_turn", 1, nil)
	},
	events: map[sessionStep][]hookCall{
		stepPrompt: {agyCall("PreInvocation", "plain_turn", 2, nil)},
		stepTool:   {agyCall("PreToolUse", "tool_run", 3, nil), agyCall("PostToolUse", "tool_run", 4, nil)},
		stepStop:   {agyCall("Stop", "plain_turn", 4, nil)},
		// No failed turn was captured: the captured Stop, with the error the
		// hook contract names.
		stepFailure: {agyCall("Stop", "plain_turn", 4, map[string]any{"error": "acme failed", "terminationReason": "ERROR"})},
		// The prompt of a subagent, and the Stop of a conversation the row is
		// not on. A prompt of another main conversation is no foreign one: it
		// is how /clear shows, and the row follows it
		// (cmd's TestAgyRunMovesToTheNewConversation).
		stepForeignPrompt: {
			agyCall("PreInvocation", "subagent_turn", 7, map[string]any{"conversationId": foreignSessionID}),
			agyCall("Stop", "plain_turn", 4, map[string]any{"conversationId": foreignSessionID, "rootConversationId": foreignSessionID}),
		},
		// No stepPermission or stepIdle: agy has no such hook. No
		// stepSubagentStart: a subagent's start is a SessionStart under its own
		// conversation id, which the row ignores. No stepSubagentStop: no
		// subagent end was captured.
	},
	noPermissionHook: true,
	toolWindow:       true,
	pull:             agyPull,
	transcriptPath: func(e *sessionEnv) string {
		return agyTranscriptPath(filepath.Join(agyHome(e), "brain"), sessionID)
	},
	transcript: writeAgyTranscript,
	agentHome:  agyHome,
}

func agyHome(e *sessionEnv) string { return filepath.Join(e.home, ".gemini", "antigravity-cli") }

func agyTranscriptPath(brain, conversation string) string {
	return filepath.Join(brain, conversation, ".system_generated", "logs", "transcript_full.jsonl")
}

// installAgyHooks sets the folder up as a workbench's and returns the commands
// of the hooks file. A tool event has them one level down, under a matcher.
func installAgyHooks(t *testing.T, dir string, wb int64) map[string][]string {
	t.Helper()
	h, err := harness.Lookup(agy.ID)
	if err != nil {
		t.Fatal(err)
	}
	setup, ok := harness.As[devpack.FolderInstaller](h)
	if !ok {
		t.Fatal("agy sets up no workbench folder")
	}
	if _, err := setup.InstallFolder(context.Background(), devpack.WorkbenchInstallOptions{
		WorkbenchID: wb, Folder: dir, Bin: bins.watchtower}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".agents", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	type handler struct {
		Command string `json:"command"`
	}
	var file map[string]map[string][]struct {
		handler
		Hooks []handler `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, group := range file {
		for event, entries := range group {
			for _, e := range entries {
				if e.Command != "" {
					out[event] = append(out[event], e.Command)
				}
				for _, h := range e.Hooks {
					out[event] = append(out[event], h.Command)
				}
			}
		}
	}
	return out
}

// agyPull: an interrupted turn fires no hook, so `workbench session-probe`
// reads its canceled step. The step has no time of its end, so the file's
// own time counts: it is written here, after the prompt. It does not run the
// watch over a lost transcript: sessionhost's TestAgyWatch_MarksALostTranscript
// covers the mark that leaves.
func agyPull(t *testing.T, e *sessionEnv, step sessionStep, _ *sessionResult) error {
	if step == stepWatchGiveUp {
		return errors.New("agy: the session host marks a lost transcript, and this suite does not run its watch")
	}
	if step != stepInterrupt {
		return fmt.Errorf("agy: no hook reports %q and no pull signal reads it", step)
	}
	writeAgyTranscript(t, e.transcript, "rollout_aborted")
	return sessionProbe(e)
}

var agyFirstPrompt = regexp.MustCompile(`(<USER_REQUEST>\\n).*?(\\n</USER_REQUEST>)`)

// writeAgyTranscript writes the captured transcript for kind at path: the
// interrupted answer, a turn with a subagent (whose own transcript is beside
// its parent's), else one turn with a tool under the suite's prompt. agy
// never compresses it, so "zstd" is that turn compressed in place.
func writeAgyTranscript(t *testing.T, path, kind string) {
	t.Helper()
	lines := func(capture string, n int) []byte {
		raw, err := os.ReadFile(agyCaptures + "transcript_" + capture + ".golden.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		all := bytes.SplitAfter(raw, []byte("\n"))
		return bytes.Join(all[:min(n, len(all))], nil)
	}
	const parentID, childID = "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"
	switch kind {
	case "missing":
	case "rollout_aborted":
		writeFile(t, path, string(lines("interrupted_answer", 2))) // the two after them are the next turn
	case "subagents":
		brain := strings.TrimSuffix(path, agyTranscriptPath("", sessionID))
		for id, capture := range map[string]string{sessionID: "subagent_parent", childID: "subagent_child"} {
			writeFile(t, agyTranscriptPath(brain, id),
				strings.ReplaceAll(string(lines(capture, 99)), parentID, sessionID))
		}
	default:
		raw := lines("tool_run", 4)
		at := agyFirstPrompt.FindSubmatchIndex(raw)
		if at == nil {
			t.Fatal("the captured turn has no owner prompt")
		}
		raw = bytes.Join([][]byte{raw[:at[3]], []byte("please add a flag"), raw[at[4]:]}, nil)
		if kind == "zstd" {
			raw = zstdOf(t, raw)
		}
		writeFile(t, path, string(raw))
	}
}

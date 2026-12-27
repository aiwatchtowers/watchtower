package transporttest

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/agy"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// agyAdapter drives the fake CLI as `agy acp`. A chat keeps one process and
// session over its turns; every other call is a process of its own, under a
// private root in the suite's HOME. It has no session row yet: the module is
// LaunchPending.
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
		Images: true, ReadFolder: "folder_tools", TurnCap: "counted", Interrupt: "in_turn", WarmSession: true, ChildProcess: true},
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

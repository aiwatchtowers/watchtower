package transporttest

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// opencodeAdapter drives the fake CLI as `opencode acp`. A chat keeps one
// process and session over its turns; every other call is a process of its own.
var opencodeAdapter = &Adapter{
	Name:     "opencode",
	Provider: "opencode",
	// The capture types the free limit (provider.free-limit) and gives no
	// reset time (harness/opencode/failure.go).
	QuotaWithoutPlan: true,
	Caps: Caps{Tools: "watchtower", ToolEvents: true, TextStream: "token", Usage: "split", CostReported: true,
		Images: true, ReadFolder: "none", TurnCap: "counted", Interrupt: "in_turn", WarmSession: true, ChildProcess: true,
		OwnerText: true, FailureSignal: "hook", InterruptSignal: "none", SubagentFeed: true, PhoneInput: true, Analytics: true},
	Batch: func(r *run) digest.Generator {
		return opencode.NewGenerator(fakeModel, fakeModel, opencodeConfig())
	},
	Stream: func(r *run) chat.Querier { return readFolderRefusal(r, "opencode", opencodeStream(r)) },
	Chat: func(r *run) chat.Backend {
		return chat.NewTurnBackend(opencodeClient(r), r.chatDB(), r.conv, chat.WithSystemPrompt(sysPrompt))
	},
	Session: opencodeSession,
}

func opencodeStream(r *run) chat.Querier {
	c := opencodeClient(r)
	if r.maxTurns > 0 {
		c.SetMaxTurns(r.maxTurns)
		r.capApplied = true
	}
	c.SetReadFolder(r.readFolder)
	return c
}

// opencodeFolderCell runs a folder call on the client itself: the provider's
// row reads no folder yet, so the suite's own cell is a refusal (#3712).
func opencodeFolderCell(t *testing.T, file string) *Outcome {
	t.Helper()
	direct := *opencodeAdapter
	direct.Stream = opencodeStream
	o := runCell(t, &direct, &Scenario{Fixture: Fixture{File: file, ReadFolder: true}}, LevelStream)
	for _, e := range o.FakeErrors {
		t.Error(e)
	}
	return o
}

// TestOpencode_FolderTools is the read-folder cell on the client itself.
func TestOpencode_FolderTools(t *testing.T) {
	o := opencodeFolderCell(t, "read_folder")
	if err := (&Cell{O: o, Supported: true}).completed(); err != nil {
		t.Fatal(err)
	}
}

// TestOpencode_FolderToolsGone: a folder call whose tool server was not there
// to the end is no good answer, though OpenCode gave one.
func TestOpencode_FolderToolsGone(t *testing.T) {
	for file, want := range map[string]string{
		"read_folder_not_started": "Watchtower's tools did not start in OpenCode",
		"read_folder_stopped":     "Watchtower's tools stopped during the answer",
	} {
		t.Run(file, func(t *testing.T) {
			o := opencodeFolderCell(t, file)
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

// opencodeConfig names the fake binary: an opencode installed on the machine
// is never looked up.
func opencodeConfig() *config.Config {
	return &config.Config{ActiveWorkspace: "test",
		Agents: map[string]config.AgentConfig{"opencode": {Path: bins.opencode}}}
}

// opencodeClient mounts the watchtower server, as the chat does. The fake
// only marks it as started.
func opencodeClient(r *run) *opencode.Client {
	c := opencode.NewClient(fakeModel, filepath.Join(r.dir, "mcp.db"), opencodeConfig())
	c.EmitToolEvents()
	return c
}

// opencodeAnswers is what OpenCode 2.5.1 says to the questions its transport
// asks before a call, in the captured shapes
// (internal/harness/opencode/testdata/l0): its version, and one signed-in
// provider.
const opencodeAnswers = `{
"opencode --version": "opencode v2.5.1",
"opencode auth list --format json --standalone": "[{\"id\":\"anthropic\",\"name\":\"Anthropic\",\"connections\":[{\"type\":\"credential\",\"id\":\"cred_0\",\"label\":\"Anthropic\",\"method\":\"key\"}]}]"
}`

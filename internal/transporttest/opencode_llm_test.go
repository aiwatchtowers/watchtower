package transporttest

import (
	"path/filepath"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/opencode"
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
	Stream: func(r *run) chat.Querier {
		c := opencodeClient(r)
		if r.maxTurns > 0 {
			c.SetMaxTurns(r.maxTurns)
			r.capApplied = true
		}
		return readFolderRefusal(r, c)
	},
	Chat: func(r *run) chat.Backend {
		return chat.NewTurnBackend(opencodeClient(r), r.chatDB(), r.conv, chat.WithSystemPrompt(sysPrompt))
	},
	Session: opencodeSession,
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

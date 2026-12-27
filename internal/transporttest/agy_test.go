package transporttest

import (
	"path/filepath"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/agy"
)

// agyAdapter drives the fake CLI as `agy acp`. A chat keeps one process and
// session over its turns; every other call is a process of its own, under a
// private root in the suite's HOME. It has no session row yet: the module is
// LaunchPending.
//
// Its unsupported cells: no PDF, web search or read folder (agy's llm_caps),
// no Quick Connections (the tool guard allows the watchtower server alone), and
// no Caps.Quota: no quota refusal has been captured.
var agyAdapter = &Adapter{
	Name:     "agy",
	Provider: "agy",
	// A spent limit is typed as a quota (harness/agy/failure.go). No quota
	// refusal has been captured, so no plan numbers or reset time are known.
	QuotaWithoutPlan: true,
	Caps: Caps{Tools: "watchtower", ToolEvents: true, TextStream: "token", Usage: "split",
		Images: true, ReadFolder: "none", TurnCap: "counted", Interrupt: "in_turn", WarmSession: true, ChildProcess: true},
	Batch: func(*run) digest.Generator {
		return agy.NewGenerator(fakeModel, fakeModel, agyConfig())
	},
	Stream: func(r *run) chat.Querier {
		c := agyClient(r)
		if r.maxTurns > 0 {
			c.SetMaxTurns(r.maxTurns)
			r.capApplied = true
		}
		return readFolderRefusal(r, "agy", c)
	},
	Chat: func(r *run) chat.Backend {
		return chat.NewTurnBackend(agyClient(r), r.chatDB(), r.conv, chat.WithSystemPrompt(sysPrompt))
	},
}

// agyConfig names the fake binary: an agy installed on the machine is never
// looked up.
func agyConfig() *config.Config {
	return &config.Config{ActiveWorkspace: "test",
		Agents: map[string]config.AgentConfig{"agy": {Path: bins.agy}}}
}

// agyClient mounts the watchtower server, as the chat does: without it a tool
// step fails the call. The fake starts no server.
func agyClient(r *run) *agy.Client {
	c := agy.NewClient(fakeModel, filepath.Join(r.dir, "mcp.db"), agyConfig())
	c.EmitToolEvents()
	return c
}

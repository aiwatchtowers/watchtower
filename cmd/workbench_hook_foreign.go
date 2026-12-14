package cmd

import (
	"os"

	"watchtower/internal/harness"
)

// hookUnderForeignAgent says module h's hook was started by another
// agent, so it must do nothing (spec P4): GitHub Copilot CLI runs a trusted
// folder's Claude Code hooks (`.claude/settings.json`, C0 capture 0.3) in
// its own session, with the env var of its own row and its own session id.
// The test is an env var the running agent sets in every process it starts
// (harness.ForeignHookRunner), read before any handler acts — no database
// read, so it adds no wait to any hook and a Claude Code or Codex hook of
// a session no such agent started runs exactly as before. It is decided
// by process ancestry, not by the row: an agent started inside such an
// agent's session is that session's, as its env var row is.
//
// Writers: in a Copilot session the copilot hook handlers are the only
// writers of its row's state; a Claude Code hook fired there writes
// nothing, so it can never win a race against them.
func hookUnderForeignAgent(h harness.Harness) bool {
	for _, m := range harness.With[harness.ForeignHookRunner]() {
		if m.ID() == h.ID() {
			continue
		}
		r, _ := harness.As[harness.ForeignHookRunner](m)
		if _, set := os.LookupEnv(r.HookProcessEnv()); set {
			return true
		}
	}
	return false
}

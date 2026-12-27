package cmd

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
)

// copilotStub is a GitHub Copilot CLI whose `--acp` answers every prompt with
// turn.
type copilotStub struct {
	acpStub
	bin string
}

// newCopilotFolderStub is the stub that does with the tool server of a folder
// call what server says (the lines beside newOpenCodeFolderStub).
func newCopilotFolderStub(t *testing.T, turn, server string) (*copilotStub, *config.Config) {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(home, ".copilot"), 0o700))
	t.Setenv("HOME", home)
	for _, name := range []string{"COPILOT_HOME", "COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	script := acpStubScript(t, dir, server, map[string]string{
		"initialize": `{"jsonrpc":"2.0","id":%ID%,"result":{"protocolVersion":1,"agentCapabilities":{"promptCapabilities":{"image":true}},"agentInfo":{"name":"Copilot","version":"1.0.125"}}}`,
		"new": `{"jsonrpc":"2.0","id":%ID%,"result":{"sessionId":"ses_1","configOptions":[{"type":"select","id":"allow_all","name":"Permissions","category":"permissions",` +
			`"currentValue":"off","options":[{"value":"off","name":"Manual"},{"value":"on","name":"Allow All"}]}]}}`,
		"prompt": turn + `{"jsonrpc":"2.0","id":%ID%,"result":{"stopReason":"end_turn"}}`,
	})
	bin := filepath.Join(dir, "copilot")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\" >> '"+dir+"/calls'\n"+script+"\n"), 0o700))
	return &copilotStub{acpStub: acpStub{name: "Copilot", dir: dir}, bin: bin}, &config.Config{
		ActiveWorkspace: "acme", AI: config.AIConfig{Provider: "copilot"},
		Agents: map[string]config.AgentConfig{"copilot": {Path: bin}},
	}
}

func (s *copilotStub) launches(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(s.dir, "calls"))
	require.NoError(t, err)
	return strings.Count(string(raw), "--acp")
}

// copilotResponse marks the start of a model response: Copilot reports its
// usage at each.
const copilotResponse = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"sessionUpdate":"usage_update","used":10,"size":100}}}` + "\n"

// copilotSays is an answer of one model turn with text.
func copilotSays(text string) string { return copilotResponse + openCodeSays(text) }

// copilotTurns is an answer of n model turns, one tool call in each but the
// last.
func copilotTurns(n int) string {
	var b strings.Builder
	for i := range n - 1 {
		head := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_1","update":{"toolCallId":"t` + strconv.Itoa(i) + `","sessionUpdate":`
		b.WriteString(copilotResponse + head + `"tool_call","title":"folder_list","kind":"other","status":"pending","rawInput":{}}}}` + "\n")
		b.WriteString(head + `"tool_call_update","status":"completed","rawOutput":{"content":"none"}}}}` + "\n")
	}
	return b.String() + copilotSays("done")
}

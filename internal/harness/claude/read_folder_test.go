package claude

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
)

// TestBuildArgs_WithoutReadFolderIsUnchanged pins today's argv byte for byte:
// neither the read-folder option nor the chat built-ins (a run without the
// chat's gate) move a single flag of an ordinary run.
func TestBuildArgs_WithoutReadFolderIsUnchanged(t *testing.T) {
	c := NewClient("claude-sonnet-4-6", "", "")
	args, stdin, err := buildArgsT(t, c, "sys", "hello", "stream-json")
	require.NoError(t, err)
	assert.Equal(t, "hello", stdin)
	assert.Equal(t, []string{
		"-p",
		"--output-format", "stream-json",
		"--model", "claude-sonnet-4-6",
		"--allowedTools", "mcp__watchtower",
		"--tools", "ToolSearch",
		"--disallowedTools", "Edit,Write,NotebookEdit,TodoWrite,Task,TodoRead," +
			"Bash,BashOutput,KillShell,WebFetch,Read,Grep,Glob,LS," +
			"ExitPlanMode,SlashCommand,Skill," +
			"CronCreate,CronDelete,CronList,RemoteTrigger,ScheduleWakeup,PushNotification,Workflow,Monitor," +
			"EnterWorktree,ExitWorktree,ListAgents,SendMessage,TaskCreate,TaskGet,TaskList,TaskStop,TaskUpdate," +
			"ListMcpResourcesTool,ReadMcpResourceTool,ReadMcpResourceDirTool," +
			"Agent,AskUserQuestion,EnterPlanMode,PowerShell,SendUserMessage,SubagentHandback,StructuredOutput," +
			"Artifact,ArtifactCheck,ArtifactComments,ArtifactData,ConnectGitHub,DesignSync,ReportFindings," +
			"ShareOnboardingGuide,WaitForMcpServers,WebSearch",
		"--setting-sources", "project,local",
		"--strict-mcp-config",
		"--verbose",
		"--no-session-persistence",
		"--system-prompt-file", flagValue(t, args, "--system-prompt-file"),
	}, args)
}

// ReadOnlyFolderDisallowedTools is DisallowedTools with exactly the four
// file-read tools taken out — everything else stays hidden.
func TestReadOnlyFolderDisallowedTools_DropsOnlyTheReadTools(t *testing.T) {
	readOnly := strings.Split(ai.ReadOnlyFolderDisallowedTools, ",")
	all := strings.Split(ai.DisallowedTools, ",")
	for _, tool := range []string{"Read", "Grep", "Glob", "LS"} {
		assert.NotContains(t, readOnly, tool)
	}
	assert.ElementsMatch(t, append(slices.Clone(readOnly), "Read", "Grep", "Glob", "LS"), all)
}

func TestBuildArgs_ReadFolderUnhidesOnlyTheReadTools(t *testing.T) {
	c := NewClient("m", "", "")
	c.SetReadFolder("/work/acme")
	args, _, err := buildArgsT(t, c, "sys", "hello", "stream-json")
	require.NoError(t, err)

	disallowed := strings.Split(flagValue(t, args, "--disallowedTools"), ",")
	for _, tool := range []string{"Read", "Grep", "Glob", "LS"} {
		assert.NotContains(t, disallowed, tool)
	}
	for _, tool := range []string{"Edit", "Write", "NotebookEdit", "Bash", "WebFetch", "WebSearch", "Task"} {
		assert.Contains(t, disallowed, tool)
	}
	// The folder's own .claude settings (a workbench carries hooks that
	// write session state and run the drift check) never load in a read run.
	assertFlagValue(t, args, "--setting-sources", "")
	assertFlagValue(t, args, "--tools", "ToolSearch,Read,Grep,Glob,LS")
	assertFlagValue(t, args, "--allowedTools", "mcp__watchtower")
	assert.Contains(t, args, "--strict-mcp-config")
}

// With the chat built-ins on, a gated read-folder run is the chat set in
// the folder: its reads are not pre-allowed (the gate passes those inside
// the folder without a card), and the folder's settings still never load.
func TestBuildArgs_ReadFolderGatedIsTheChatSetInTheFolder(t *testing.T) {
	args, _, err := buildArgsT(t, gatedChatClient(t, "/work/acme"), "sys", "hello", "stream-json")
	require.NoError(t, err)
	assertFlagValue(t, args, "--tools", ai.ChatBuiltinTools)
	assertFlagValue(t, args, "--disallowedTools", ai.ChatDisallowedTools)
	assertFlagValue(t, args, "--allowedTools", "mcp__watchtower,"+ai.ChatPreAllowed)
	assertFlagValue(t, args, "--setting-sources", "")
	assert.Contains(t, args, "--strict-mcp-config")
}

// The external servers' deny list still rides on the read-folder value.
func TestBuildArgs_ReadFolderKeepsExternalDenyList(t *testing.T) {
	c := NewClient("m", "/tmp/db.sqlite", "")
	c.SetReadFolder("/work/acme")
	c.SetExternalMCPServers([]ai.ExternalMCPServer{{Name: "trello", Kind: "stdio", Command: "x", DenyTools: []string{"create_card"}}})
	args, _, err := buildArgsT(t, c, "sys", "hello", "stream-json")
	require.NoError(t, err)
	assertFlagValue(t, args, "--disallowedTools", ai.ReadOnlyFolderDisallowedTools+",mcp__trello__create_card")

	g := gatedChatClient(t, "/work/acme")
	g.SetExternalMCPServers([]ai.ExternalMCPServer{{Name: "trello", Kind: "stdio", Command: "x", DenyTools: []string{"create_card"}}})
	args, _, err = buildArgsT(t, g, "sys", "hello", "stream-json")
	require.NoError(t, err)
	assertFlagValue(t, args, "--disallowedTools", ai.ChatDisallowedTools+",mcp__trello__create_card")
}

// The CLI runs in the folder for a read run, and in the TCC-neutral temp
// dir otherwise — both the streaming and the sync path.
func TestQuery_ReadFolderIsTheWorkingDirectory(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	mockPath := writeMockClaude(t, `printf '{"type":"result","result":"%s"}\n' "$(pwd -P)"`)

	c := NewClient("m", "", "")
	c.claudeCmd = mockPath
	c.SetReadFolder(folder)
	got, _, err := c.QuerySync(context.Background(), "", "hi", "")
	require.NoError(t, err)
	assert.Equal(t, folder, got)

	streamMock := writeMockClaude(t, `printf '{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}\n' "$(pwd -P)"
printf '{"type":"result","subtype":"success","result":"","session_id":"s1"}\n'`)
	c.claudeCmd = streamMock
	textCh, errCh, sidCh := c.Query(context.Background(), "", "hi", "")
	var text strings.Builder
	for chunk := range textCh {
		text.WriteString(chunk.Text)
	}
	for err := range errCh {
		require.NoError(t, err)
	}
	for range sidCh {
	}
	assert.Equal(t, folder, text.String())

	plain := NewClient("m", "", "")
	plain.claudeCmd = mockPath
	got, _, err = plain.QuerySync(context.Background(), "", "hi", "")
	require.NoError(t, err)
	assert.NotEqual(t, folder, got, "without a read folder the CLI never runs in it")

	// A gated chat run (stream-json input) runs in the folder too.
	gated := gatedChatClient(t, folder)
	gated.claudeCmd = writeMockClaude(t, `read -r msg
printf '{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}\n' "$(pwd -P)"
printf '{"type":"result","subtype":"success","result":"","session_id":"s1"}\n'`)
	textCh, errCh, sidCh = gated.Query(context.Background(), "", "hi", "")
	text.Reset()
	for chunk := range textCh {
		text.WriteString(chunk.Text)
	}
	for err := range errCh {
		require.NoError(t, err)
	}
	for range sidCh {
	}
	assert.Equal(t, folder, text.String())
}

// TestChatRun_NoSettingSources (#2595 Task 8): a one-shot chat run runs its
// CLI in the chat's folder (SetChatWorkDir) and loads no settings source,
// gated or not, so a workbench's .claude hooks and agents never run on a
// chat turn; a read folder still decides the cwd; an ordinary run keeps
// project,local.
func TestChatRun_NoSettingSources(t *testing.T) {
	own := filepath.Join(t.TempDir(), "chat-work", "7")
	for name, cl := range map[string]*Client{"plain": NewClient("sonnet", "/tmp/w.db", ""),
		"gated": gatedChatClient(t, "")} {
		cl.SetChatWorkDir(own)
		args, _, err := buildArgsT(t, cl, "sys", "hi", "stream-json")
		require.NoError(t, err)
		assertFlagValue(t, args, "--setting-sources", "")
		assert.Equal(t, own, cl.workDir(), name)
	}
	folder := NewClient("sonnet", "/tmp/w.db", "")
	folder.SetReadFolder("/work/acme")
	folder.SetChatWorkDir(own)
	assert.Equal(t, "/work/acme", folder.workDir(), "the read folder wins")
	ordinary, _, err := buildArgsT(t, NewClient("sonnet", "/tmp/w.db", ""), "sys", "hi", "stream-json")
	require.NoError(t, err)
	assertFlagValue(t, ordinary, "--setting-sources", "project,local")
}

// TestClient_ChildWrapStartsBothRunsInside (#2595 final review I-1): a run
// without stream-json input given a wrap (SetChildWrap) starts its CLI
// through it — QuerySync and Query alike — so a read-folder run with no
// chat gate still reads inside the file sandbox.
func TestClient_ChildWrapStartsBothRunsInside(t *testing.T) {
	bin := writeMockClaude(t, `cat >/dev/null
if [ "$WRAPPED" = 1 ]; then w=inside; else w=outside; fi
case "$*" in
*"--output-format json"*) printf '{"type":"result","subtype":"success","result":"%s"}\n' "$w" ;;
*) printf '{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}\n{"type":"result","subtype":"success","result":""}\n' "$w" ;;
esac
`)
	wrap := func(b string, args []string) (string, []string) {
		return "/usr/bin/env", append([]string{"WRAPPED=1", b}, args...)
	}
	for _, wrapped := range []bool{false, true} {
		c := NewClient("m", "", bin)
		c.SetReadFolder(t.TempDir())
		want := "outside"
		if wrapped {
			c.SetChildWrap(wrap)
			want = "inside"
		}
		out, _, err := c.QuerySync(context.Background(), "sys", "msg", "")
		require.NoError(t, err)
		assert.Equal(t, want, out, "QuerySync")
		chunks, errc, _ := c.Query(context.Background(), "sys", "msg", "")
		var text strings.Builder
		for ch := range chunks {
			text.WriteString(ch.Text)
		}
		require.NoError(t, <-errc)
		assert.Equal(t, want, text.String(), "Query")
	}
}

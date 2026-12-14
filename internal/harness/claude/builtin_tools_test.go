package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
)

// approvedLegacyBuiltins pins, per chat run with the chat built-ins off
// (ChatBuiltinsOn false: the kill switch, the release before #2595), every
// Claude Code built-in tool the model may see. Changing it is an owner decision: a built-in here is
// reachable from prompt-injected synced content.
//   - ToolSearch (every chat): loads the deferred watchtower tool schemas;
//   - WebSearch (warm `ai session` only, the main chat): public web search,
//     the SessionDisallowedTools rule — WebFetch stays hidden everywhere;
//   - Read, Grep, Glob, LS (a workbench code question, `ai query
//     --read-folder` only): the owner decision of 2026-10-03 (ruling R55);
//   - Artifact, Write (warm `ai session` in claude.ai mode only): publishing
//     to the owner's claude.ai account, the source file written inside the
//     conversation's publish dir — spec 2026-10-16 D8, approved ask #325.
//     Read and Edit stay hidden (the gate cannot confine a read-only
//     built-in the CLI runs without asking).
var approvedLegacyBuiltins = map[string][]string{
	"one-shot ai query":                {"ToolSearch"},
	"warm ai session":                  {"ToolSearch", "WebSearch"},
	"warm ai session (claude.ai mode)": {"ToolSearch", "WebSearch", "Artifact", "Write"},
	"code question (read folder)":      {"ToolSearch", "Read", "Grep", "Glob", "LS"},
}

// chatSet is the one chat built-in set with the chat built-ins on (spec
// 2026-12-03-chat-workbench-parity §2, D3/D5, asks #2068, #2069): every
// name but the path-free ones reaches the chat's permission gate, which
// asks the owner (a command, an edit, a fetch, a read outside the chat's
// folder) unless an Allow always rule matches.
var chatSet = []string{"ToolSearch", "Bash", "BashOutput", "KillShell", "Read", "Grep", "Glob", "LS", "Edit",
	"Write", "NotebookEdit", "WebFetch", "WebSearch", "TodoWrite", "Agent", "Skill"}

// approvedChatBuiltins pins, per chat run with the chat built-ins on, every
// built-in the model may see: the chat set everywhere, plus Artifact in
// claude.ai mode. A pipeline or any run without the chat's gate keeps
// approvedLegacyBuiltins' one-shot set.
var approvedChatBuiltins = map[string][]string{
	"one-shot ai query":                chatSet,
	"warm ai session":                  chatSet,
	"warm ai session (claude.ai mode)": append(slices.Clone(chatSet), "Artifact"),
	"code question (read folder)":      chatSet,
}

// approvedBuiltins is the approved map for the chat built-ins on or off.
func approvedBuiltins(on bool) map[string][]string {
	if on {
		return approvedChatBuiltins
	}
	return approvedLegacyBuiltins
}

// chatRun is one chat run's built-in allowlist (--tools), deny list
// (--disallowedTools) and pre-allowed list (--allowedTools); env is what
// the live check adds to the CLI's environment for the run.
type chatRun struct {
	tools, deny, allowed string
	env                  []string
}

// nopGate is a StreamGate that answers nothing: the argv tests need a gate
// only to be one.
type nopGate struct{}

func (nopGate) Control(string, func(string) error) {}
func (nopGate) ToolResult(string, bool, string)    {}
func (nopGate) Ended()                             {}

// unwrapped is a StreamJSONHooks.Wrap that runs the CLI as is.
func unwrapped(bin string, args []string) (string, []string) { return bin, args }

// gatedChatClient is a one-shot chat client with its permission gate, as
// cmd's newClaudeQueryChatGate builds it.
func gatedChatClient(t *testing.T, readFolder string) *Client {
	t.Helper()
	cl := NewClient("sonnet", "/tmp/w.db", "")
	cl.SetMCPArgs([]string{"--chat", "--surface", "target"})
	if readFolder != "" {
		cl.SetReadFolder(readFolder)
	}
	cl.SetStreamJSONInput(true)
	cl.SetStreamJSONHooks(ai.StreamJSONHooks{Gate: nopGate{}, Wrap: unwrapped})
	return cl
}

// useBuiltinsSwitch runs the rest of t with the chat built-ins on — the
// shipped value, no override — or off (the kill switch's other position).
func useBuiltinsSwitch(t *testing.T, on bool) {
	t.Helper()
	if !on {
		ai.SetChatBuiltinsForTest(t, false)
		return
	}
	require.True(t, ai.ChatBuiltinsShipped, "the chat built-ins ship on (#2595 Task 8)")
	ai.ClearChatBuiltinsForTest(t)
}

// chatBuiltinRuns is each chat run's lists, as buildArgs and cmd's session
// wiring (SessionBuiltins) pass them, with the chat built-ins on or off.
func chatBuiltinRuns(t *testing.T, on bool) map[string]chatRun {
	t.Helper()
	useBuiltinsSwitch(t, on)
	oneShot := func(readFolder string) chatRun {
		cl := gatedChatClient(t, readFolder)
		if !on {
			// Off, cmd builds no gate: today's one-shot run.
			cl = NewClient("sonnet", "/tmp/w.db", "")
			if readFolder != "" {
				cl.SetReadFolder(readFolder)
			}
		}
		args, _, err := buildArgsT(t, cl, "sys", "hi", "stream-json")
		require.NoError(t, err)
		return chatRun{tools: flagValue(t, args, "--tools"), deny: flagValue(t, args, "--disallowedTools"),
			allowed: flagValue(t, args, "--allowedTools")}
	}
	session := func(claudeAI bool, env []string) chatRun {
		b := ai.SessionBuiltins(claudeAI)
		return chatRun{tools: b.Tools, deny: b.Disallowed, allowed: ai.AllowedTools(nil) + "," + b.PreAllowed, env: env}
	}
	return map[string]chatRun{
		"one-shot ai query": oneShot(""),
		"warm ai session":   session(false, nil),
		// The CLI registers Artifact in print mode only with this set (the
		// warm session sets it in claude.ai mode).
		"warm ai session (claude.ai mode)": session(true, []string{"CLAUDE_CODE_ARTIFACT=1"}),
		"code question (read folder)":      oneShot("/work/acme"),
	}
}

const builtinsSnapshot = "testdata/claude_builtins.txt"

// knownBuiltins reads the pinned snapshot of the CLI's built-in tool names.
func knownBuiltins(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(builtinsSnapshot)
	require.NoError(t, err)
	var names []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			names = append(names, line)
		}
	}
	require.NotEmpty(t, names)
	return names
}

// exposedBuiltins is what a run shows the model out of the built-ins in
// names: allowed by --tools and not hidden by --disallowedTools.
func exposedBuiltins(names []string, tools, deny string) []string {
	allow, hidden := strings.Split(tools, ","), strings.Split(deny, ",")
	var out []string
	for _, n := range names {
		if slices.Contains(allow, n) && !slices.Contains(hidden, n) {
			out = append(out, n)
		}
	}
	return out
}

// TestChatBuiltins_OnlyApprovedNamesExposed: every chat run exposes exactly
// its approved built-ins, out of every built-in the CLI is known to have — a
// new built-in in the snapshot is not exposed unless --tools names it. Every
// --tools name must be a known built-in (a typo or a CLI rename would
// otherwise silently drop a tool the chat relies on). Pinned with the chat
// built-ins on — the shipped value since #2595 Task 8 (the chat set;
// WebFetch allowed now, behind the gate) — and off (the kill switch: the
// earlier sets).
func TestChatBuiltins_OnlyApprovedNamesExposed(t *testing.T) {
	require.True(t, ai.ChatBuiltinsShipped, "the chat built-ins ship on (#2595 Task 8, asks #2068, #2069)")
	require.True(t, ai.ChatBuiltinsOn(), "no test override is left in place")
	known := knownBuiltins(t)
	for _, on := range []bool{true, false} {
		approved := approvedBuiltins(on)
		for run, r := range chatBuiltinRuns(t, on) {
			for n := range strings.SplitSeq(r.tools, ",") {
				assert.Contains(t, known, n, "on=%v %s: --tools names %q, which is not a known built-in", on, run, n)
				assert.Contains(t, approved[run], n, "on=%v %s: --tools names unapproved %q", on, run, n)
			}
			assert.ElementsMatch(t, approved[run], exposedBuiltins(known, r.tools, r.deny),
				"on=%v %s: exposed built-ins differ from the approved set", on, run)
		}
	}
	assert.Equal(t, strings.Join(chatSet, ","), ai.ChatBuiltinTools)
	assert.Equal(t, ai.ChatBuiltinTools, ai.SessionBuiltinTools)
	assert.Equal(t, ai.ChatBuiltinTools+",Artifact", ai.ClaudeAISessionBuiltinTools)
	// Off, the earlier rules hold: web search is the warm session's alone,
	// WebFetch is never exposed.
	ai.SetChatBuiltinsForTest(t, false)
	for _, claudeAI := range []bool{false, true} {
		assert.NotContains(t, strings.Split(ai.SessionBuiltins(claudeAI).Tools, ","), "WebFetch")
	}
	assert.NotContains(t, strings.Split(ai.LegacyChatBuiltinTools, ","), ai.WebSearchTool)
}

// TestChatBuiltins_NoGateKeepsTheEarlierSet: with the chat built-ins on, a
// run without the chat's gate — a pipeline, an automation agent(), a Live
// Slack run (a gate-less stream-json run) — still sees ToolSearch alone.
func TestChatBuiltins_NoGateKeepsTheEarlierSet(t *testing.T) {
	plain := NewClient("sonnet", "/tmp/w.db", "")
	live := NewClient("sonnet", "/tmp/w.db", "")
	live.SetStreamJSONInput(true)
	live.SetStreamJSONHooks(ai.StreamJSONHooks{OnControl: func(string) string { return "" }, Wrap: unwrapped})
	for name, cl := range map[string]*Client{"plain": plain, "live": live} {
		args, _, err := buildArgsT(t, cl, "sys", "hi", "stream-json")
		require.NoError(t, err)
		assertFlagValue(t, args, "--tools", ai.LegacyChatBuiltinTools)
		assertFlagValue(t, args, "--disallowedTools", ai.DisallowedTools)
		assert.Equal(t, "mcp__watchtower", flagValue(t, args, "--allowedTools"), name)
	}
}

// TestChatClaudeAI_OneShotHasGateAndStrictMCPConfig: claude.ai mode belongs
// to the warm main-chat session alone (decision Q2). With the chat
// built-ins on, every one-shot chat run (an embedded chat, a read-folder
// code question) answers its permission requests through the chat's gate
// (--permission-prompt-tool stdio over the stream-json input) and still
// loads only Watchtower's MCP servers (--strict-mcp-config) and keeps the
// Artifact family hidden; off, it never answers a permission request.
func TestChatClaudeAI_OneShotHasGateAndStrictMCPConfig(t *testing.T) {
	for _, readFolder := range []string{"", t.TempDir()} {
		args, stdin, err := buildArgsT(t, gatedChatClient(t, readFolder), "sys", "hi", "stream-json")
		require.NoError(t, err)
		assert.Empty(t, stdin, "the message goes as a stream-json line")
		assert.Contains(t, args, "--strict-mcp-config", "readFolder=%q", readFolder)
		assertFlagValue(t, args, "--permission-prompt-tool", "stdio")
		assertFlagValue(t, args, "--input-format", "stream-json")
		hidden := strings.Split(flagValue(t, args, "--disallowedTools"), ",")
		for _, n := range []string{"Artifact", "ArtifactCheck", "ArtifactComments", "ArtifactData", "AskUserQuestion"} {
			assert.Contains(t, hidden, n, "readFolder=%q", readFolder)
		}
	}
	ai.SetChatBuiltinsForTest(t, false)
	for _, readFolder := range []bool{false, true} {
		cl := NewClient("sonnet", "/tmp/w.db", "")
		cl.SetMCPArgs([]string{"--chat", "--surface", "target"})
		if readFolder {
			cl.SetReadFolder(t.TempDir())
		}
		args, _, err := buildArgsT(t, cl, "sys", "hi", "stream-json")
		require.NoError(t, err)
		assert.Contains(t, args, "--strict-mcp-config", "readFolder=%v", readFolder)
		assert.NotContains(t, args, "--permission-prompt-tool", "readFolder=%v", readFolder)
		hidden := strings.Split(flagValue(t, args, "--disallowedTools"), ",")
		for _, n := range []string{"Artifact", "Write", "ArtifactComments", "ArtifactData"} {
			assert.Contains(t, hidden, n, "readFolder=%v", readFolder)
		}
	}
	for _, n := range []string{"Artifact", "Write", "Edit", "Read"} {
		assert.Contains(t, strings.Split(ai.DisallowedTools, ","), n, "one-shot deny list")
		assert.Contains(t, strings.Split(ai.SessionDisallowedTools, ","), n, "session deny list outside claude.ai mode")
	}
	for _, n := range []string{"Edit", "Read", "ArtifactCheck", "ArtifactComments", "ArtifactData", "WebFetch"} {
		assert.Contains(t, strings.Split(ai.ClaudeAISessionDisallowedTools, ","), n, "claude.ai mode deny list")
	}
}

// TestChatBuiltins_DenyListCoversSnapshot: the deny list, defence in depth
// behind --tools, hides every known built-in a run does not approve, so even
// a CLI that ignored --tools would expose nothing new.
func TestChatBuiltins_DenyListCoversSnapshot(t *testing.T) {
	known := knownBuiltins(t)
	for _, on := range []bool{true, false} {
		approved := approvedBuiltins(on)
		for run, r := range chatBuiltinRuns(t, on) {
			hidden := strings.Split(r.deny, ",")
			for _, n := range known {
				if alias, ok := approvedToolAliases[n]; on && ok && slices.Contains(approved[run], alias) {
					// Another name of an approved tool: denying it hides
					// the approved one.
					assert.NotContains(t, hidden, n, "on=%v %s: %q names approved %q", on, run, n, alias)
					continue
				}
				if !slices.Contains(approved[run], n) {
					assert.Contains(t, hidden, n, "on=%v %s: built-in %q is neither approved nor in the deny list", on, run, n)
				}
			}
		}
	}
}

// approvedToolAliases pins, apart from production's chatToolAliases, every
// other name of an approved chat tool the CLI matches a deny entry against:
// Task is Agent's former name (live, claude 2.1.336: denying Task hid Agent).
var approvedToolAliases = map[string]string{"Task": "Agent"}

// TestChatBuiltins_AliasesPinned: Task is known to the deny snapshot, so
// the alias rule above is exercised.
func TestChatBuiltins_AliasesPinned(t *testing.T) {
	assert.Contains(t, knownBuiltins(t), "Task")
	assert.NotContains(t, strings.Split(ai.ChatDisallowedTools, ","), "Task")
	assert.Contains(t, strings.Split(ai.DisallowedTools, ","), "Task", "a run without the chat set still denies it")
}

// gatedBuiltins are the chat built-ins the gate decides: never in
// --allowedTools, so a sub-agent's or a skill's call of one reaches the
// gate like the parent's.
var gatedBuiltins = []string{"Bash", "BashOutput", "KillShell", "Edit", "Write", "NotebookEdit", "WebFetch",
	"Read", "Grep", "Glob", "LS", "Skill"}

// TestAllowedTools_NeverPreAllowsGatedTools: no chat run's --allowedTools
// names a gated built-in, with the chat built-ins on or off; on, it names
// exactly the path-free ones.
func TestAllowedTools_NeverPreAllowsGatedTools(t *testing.T) {
	for _, on := range []bool{true, false} {
		for run, r := range chatBuiltinRuns(t, on) {
			allowed := strings.Split(r.allowed, ",")
			for _, n := range gatedBuiltins {
				assert.NotContains(t, allowed, n, "on=%v %s pre-allows gated %q", on, run, n)
			}
			if on {
				for _, n := range strings.Split(ai.ChatPreAllowed, ",") {
					assert.Contains(t, allowed, n, "%s: %q needs no card", run, n)
				}
			}
		}
	}
	assert.Equal(t, "ToolSearch,WebSearch,TodoWrite,Agent", ai.ChatPreAllowed)
}

// TestBuildArgs_ToolsAllowlist: every one-shot spawn — fresh, resumed, or
// with the prompt on stdin — passes the built-in allowlist exactly once:
// the chat set on a gated chat run with the chat built-ins on, ToolSearch
// alone otherwise.
func TestBuildArgs_ToolsAllowlist(t *testing.T) {
	cases := map[string]struct{ msg, session string }{
		"fresh":   {"hi", ""},
		"resume":  {"hi", "sess-1"},
		"stdin":   {"-dash-led", ""},
		"chatMCP": {"hi", ""},
		"gated":   {"hi", ""},
	}
	for _, on := range []bool{true, false} {
		useBuiltinsSwitch(t, on)
		for name, c := range cases {
			cl := NewClient("sonnet", "/tmp/w.db", "")
			want := ai.LegacyChatBuiltinTools
			switch name {
			case "chatMCP":
				cl.SetMCPArgs([]string{"--chat", "--surface", "target"})
				cl.SetExternalMCPServers([]ai.ExternalMCPServer{{Name: "acme", Kind: "stdio", Command: "x",
					AllowTools: []string{"getIssue"}, DenyTools: []string{"createIssue"}}})
			case "gated":
				cl = gatedChatClient(t, "")
				if on {
					want = ai.ChatBuiltinTools
				}
			}
			args, _, err := buildArgsT(t, cl, "sys", c.msg, "stream-json")
			require.NoError(t, err, name)
			assertFlagValue(t, args, "--tools", want)
			n := 0
			for _, a := range args {
				if a == "--tools" {
					n++
				}
			}
			assert.Equal(t, 1, n, "on=%v %s: --tools passed once", on, name)
		}
	}
}

// liveCheckEnv opts into TestChatBuiltins_LiveCLI ("check" or "update"); see
// scripts/check-claude-builtins.sh.
const liveCheckEnv = "WATCHTOWER_CHECK_CLAUDE_BUILTINS"

// TestChatBuiltins_LiveCLI checks the locally installed claude CLI (opt-in,
// never in CI): its full built-in set must be in the pinned snapshot ("update"
// adds the missing names), and launched with each chat run's real argv it
// must expose exactly that run's approved built-ins. The CLI has no offline tool
// listing, so each launch is a real `claude -p` run read up to its init
// event and then killed.
func TestChatBuiltins_LiveCLI(t *testing.T) {
	mode := os.Getenv(liveCheckEnv)
	if mode == "" {
		t.Skipf("set %s=check (or update) to compare against the installed claude CLI", liveCheckEnv)
	}
	bin := FindBinary("")
	require.NotEmpty(t, bin, "claude CLI not found")

	all := builtinNames(liveInitTools(t, bin, []string{"-p", "ok", "--output-format", "stream-json", "--verbose",
		"--model", "haiku", "--tools", "default", "--setting-sources", "project,local", "--strict-mcp-config"}))
	require.NotEmpty(t, all, "the CLI reported no built-in tools")
	known := knownBuiltins(t)
	var missing []string
	for _, n := range all {
		if !slices.Contains(known, n) {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 && mode == "update" {
		addToSnapshot(t, missing)
		t.Logf("added to %s: %v — add them to the deny list too", builtinsSnapshot, missing)
	} else {
		assert.Empty(t, missing, "built-ins missing from %s (rerun with update, then extend the deny list)", builtinsSnapshot)
	}

	cl := NewClient("haiku", "", "")
	base, _, err := buildArgsT(t, cl, "sys", "ok", "stream-json")
	require.NoError(t, err)
	for _, on := range []bool{true, false} {
		for run, r := range chatBuiltinRuns(t, on) {
			args := slices.Clone(base)
			setFlag(t, args, "--tools", r.tools)
			setFlag(t, args, "--disallowedTools", r.deny)
			exposed := builtinNames(liveInitTools(t, bin, args, r.env...))
			// Two-way: an unapproved built-in exposed fails, and so does an
			// approved one missing (a CLI dropping or renaming ToolSearch).
			assert.ElementsMatch(t, approvedBuiltins(on)[run], exposed, "on=%v %s: built-ins the CLI exposes", on, run)
			t.Logf("on=%v %s exposes %v", on, run, exposed)
		}
	}
}

// addToSnapshot adds names to the snapshot file, keeping its header comment
// and its names sorted.
func addToSnapshot(t *testing.T, names []string) {
	t.Helper()
	raw, err := os.ReadFile(builtinsSnapshot)
	require.NoError(t, err)
	var header []string
	for line := range strings.SplitSeq(strings.TrimRight(string(raw), "\n"), "\n") {
		if strings.HasPrefix(line, "#") {
			header = append(header, line)
		}
	}
	all := append(knownBuiltins(t), names...)
	slices.Sort(all)
	all = slices.Compact(all)
	out := strings.Join(append(header, all...), "\n") + "\n"
	require.NoError(t, os.WriteFile(builtinsSnapshot, []byte(out), 0o644))
}

// setFlag replaces the value following flag in args.
func setFlag(t *testing.T, args []string, flag, value string) {
	t.Helper()
	i := slices.Index(args, flag)
	require.GreaterOrEqual(t, i, 0, "flag %s missing", flag)
	args[i+1] = value
}

// builtinNames drops MCP tools (mcp__<server>__<tool>) from an init tool list.
func builtinNames(tools []string) []string {
	var out []string
	for _, n := range tools {
		if !strings.HasPrefix(n, "mcp__") {
			out = append(out, n)
		}
	}
	return out
}

// liveInitTools launches the CLI in an empty directory, with env added to its
// environment, returns the tool list of its stream-json init event and kills
// the process group right after. The group is killed and reaped on every
// path, timeout included. The launch leaves no CLI state behind:
// --no-session-persistence writes no transcript, and the per-cwd project
// directory the CLI still creates under ~/.claude/projects is removed at
// cleanup.
func liveInitTools(t *testing.T, bin string, args []string, env ...string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, append(slices.Clone(args), "--no-session-persistence")...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), env...)
	removeCLIProjectDir(t, cmd.Dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	errLog, err := os.Create(filepath.Join(t.TempDir(), "stderr.log"))
	require.NoError(t, err)
	cmd.Stderr = errLog
	require.NoError(t, cmd.Start())
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		_ = errLog.Close()
	}()

	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		var ev struct {
			Type    string   `json:"type"`
			Subtype string   `json:"subtype"`
			Tools   []string `json:"tools"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Type == "system" && ev.Subtype == "init" {
			return ev.Tools
		}
	}
	stderr, _ := os.ReadFile(errLog.Name())
	t.Fatalf("no init event from %s %v (scan err %v); stderr: %s", bin, args, sc.Err(), stderr)
	return nil
}

// nonProjectDirChars is what the CLI replaces with '-' when it names a cwd's
// directory under ~/.claude/projects (/private/tmp/a_b/001 →
// -private-tmp-a-b-001).
var nonProjectDirChars = regexp.MustCompile(`[^A-Za-z0-9]`)

// removeCLIProjectDir removes, at cleanup, the directory the CLI creates under
// ~/.claude/projects for the temp cwd dir — named after both its symlinked and
// its resolved path (macOS /var → /private/var). The names derive from the
// test's own unique temp dir, so no other project's state is touched.
func removeCLIProjectDir(t *testing.T, dir string) {
	t.Helper()
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	paths := []string{dir}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != dir {
		paths = append(paths, resolved)
	}
	t.Cleanup(func() {
		for _, p := range paths {
			name := nonProjectDirChars.ReplaceAllString(p, "-")
			if err := os.RemoveAll(filepath.Join(home, ".claude", "projects", name)); err != nil {
				t.Logf("removing the CLI project dir for %s: %v", p, err)
			}
		}
	})
}

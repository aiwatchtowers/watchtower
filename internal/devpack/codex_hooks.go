package devpack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"watchtower/internal/agentkind"
	"watchtower/internal/codex"
	"watchtower/internal/config"
	"watchtower/internal/sessionagent"
)

// ErrCodexNotFound means no codex binary could be resolved: neither
// codex_path from config nor the binary lookup gave an absolute path to a
// file. `workbench launch-args` turns it into exit code 3 and
// {"error":"codex_not_found"}.
var ErrCodexNotFound = errors.New("codex binary not found")

// CodexMCPServerName is the MCP server name the workbench mounts in codex.
// Codex names its tools mcp__<name with '-' as '_'>__<tool>.
const CodexMCPServerName = "watchtower-workbench"

// codexSessionEnvVar is the environment variable that names the terminal
// session row. Codex hands it to every hook command, but starts an MCP server
// with a filtered environment, so the MCP launch overrides list it in
// env_vars.
const codexSessionEnvVar = "WATCHTOWER_TERMINAL_SESSION_ID"

// codexNoUpdateCheck keeps codex's startup update notice off screen.
const codexNoUpdateCheck = "check_for_update_on_startup=false"

// CodexHook is one hook handler of the codex workbench hook set. Group is the
// index of the matcher group within Event; codex's trust key for a
// launch-flag hook is /<session-flags>/config.toml:<event_snake>:<group>:<handler>,
// so Event, Group and the handler's place in its group must stay stable.
type CodexHook struct {
	Event, Matcher, Command string
	TimeoutSec, Group       int
}

// CodexHookSet is the codex workbench hook set for the watchtower binary bin:
// the codex session adapter's install rows (sessionagent.Adapter.HookSpecs,
// spec 2026-10-12 §4.3's table in its fixed order), each command the quoted
// binary and the row's subcommand. No command names a workbench: one trusted
// hash per event and group then covers every folder, and the hook finds its
// row through WATCHTOWER_TERMINAL_SESSION_ID. The launch flags and the
// installer's trust step both build from it, so the strings codex hashes are
// the strings it runs (spec I5). Codex runs a command through a shell, so bin
// is single-quoted when it needs to be (the CLI store sits under
// "Application Support").
func CodexHookSet(bin string) []CodexHook {
	rows := sessionagent.MustFor(agentkind.Codex).HookSpecs()
	hooks := make([]CodexHook, 0, len(rows))
	for _, r := range rows {
		hooks = append(hooks, CodexHook{
			Event:      r.Event,
			Matcher:    r.Matcher,
			Command:    shellQuote(bin) + " " + r.Subcommand,
			TimeoutSec: r.TimeoutSec,
			Group:      r.Group,
		})
	}
	return hooks
}

// CodexHookOverrides renders hooks as codex launch flags: one
// "-c", "hooks.<Event>=[…]" pair per event, events in first-appearance order,
// each value a TOML inline array of matcher groups
// [{matcher?, hooks=[{type="command", command, timeout}]}] ordered by Group.
// Hooks of one event and group become handlers of that group, in order.
func CodexHookOverrides(hooks []CodexHook) []string {
	var events []string
	groups := map[string]map[int][]CodexHook{}
	for _, h := range hooks {
		if _, ok := groups[h.Event]; !ok {
			events = append(events, h.Event)
			groups[h.Event] = map[int][]CodexHook{}
		}
		groups[h.Event][h.Group] = append(groups[h.Event][h.Group], h)
	}
	out := make([]string, 0, 2*len(events))
	for _, ev := range events {
		out = append(out, "-c", "hooks."+ev+"="+codexEventGroups(groups[ev]))
	}
	return out
}

// codexEventGroups renders one event's groups, by ascending group index.
func codexEventGroups(byGroup map[int][]CodexHook) string {
	idx := make([]int, 0, len(byGroup))
	for g := range byGroup {
		idx = append(idx, g)
	}
	slices.Sort(idx)
	parts := make([]string, 0, len(idx))
	for _, g := range idx {
		// Group indexes are part of the trust key. Preserve the slots of
		// retired handlers so a surviving hook keeps its installed trust.
		for len(parts) < g {
			parts = append(parts, "{hooks=[]}")
		}
		parts = append(parts, codexGroup(byGroup[g]))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func codexGroup(handlers []CodexHook) string {
	hs := make([]string, 0, len(handlers))
	for _, h := range handlers {
		hs = append(hs, fmt.Sprintf(`{type="command",command=%s,timeout=%d}`, codex.TOMLString(h.Command), h.TimeoutSec))
	}
	matcher := ""
	if m := handlers[0].Matcher; m != "" {
		matcher = "matcher=" + codex.TOMLString(m) + ","
	}
	return "{" + matcher + "hooks=[" + strings.Join(hs, ",") + "]}"
}

// CodexMCPOverrides mounts the workbench MCP server (`<bin> mcp --workbench N
// --agent codex`) as codex launch flags: "-c", "<key>=<TOML value>" pairs.
// Every tool is pre-approved (spec D3; codex otherwise asks before each MCP
// call), and WATCHTOWER_TERMINAL_SESSION_ID is passed through, since codex
// starts MCP servers with a filtered environment. scope is the server's
// --config and --workspace when they are not the default ones.
func CodexMCPOverrides(bin string, workbenchID int64, scope ...string) []string {
	key := "mcp_servers." + CodexMCPServerName + "."
	args := append([]string{"mcp", "--workbench", strconv.FormatInt(workbenchID, 10), "--agent", "codex"}, scope...)
	return []string{
		"-c", key + "command=" + codex.TOMLString(bin),
		"-c", key + "args=" + codex.TOMLStringArray(args),
		"-c", key + `default_tools_approval_mode="approve"`,
		"-c", key + "env_vars=" + codex.TOMLStringArray([]string{codexSessionEnvVar}),
	}
}

// LaunchArgs is how the Desktop starts codex for a workbench terminal
// session (sessionagent.LaunchArgs, which the codex adapter's start command
// reads).
type LaunchArgs = sessionagent.LaunchArgs

// CodexLaunchArgs resolves the codex binary and builds its launch flags for
// workbench workbenchID, with bin the watchtower binary the MCP server and the
// hooks run. The binary is cfg.CodexPath when that names a file, else find's
// answer (an absolute path to a file). find returns ErrCodexNotFound (or any error) when it has none.
// Codex starts through `<bin> workbench codex-run -- <codex> <flags>`, which
// runs its app-server and the screen through a relay so lines reach the
// session natively (it runs plain Codex where it cannot: a line it cannot
// split, no guard on this system). Args: the codex-run prefix, codex, then
// its flags: the update check off, the MCP overrides, then the hook
// overrides (spec §4.2). scope goes to the MCP server (CodexMCPOverrides).
// The caller appends `[resume <id>] -- <prompt>`.
func CodexLaunchArgs(cfg *config.Config, bin string, workbenchID int64, find func() (string, error), scope ...string) (LaunchArgs, error) {
	codexBin, err := resolveCodexBinary(cfg, find)
	if err != nil {
		return LaunchArgs{}, err
	}
	// The update notice takes Enter as consent to `npm install -g`, and the
	// Desktop types owner answers into the TUI with Enter.
	args := []string{"workbench", "codex-run", "--", codexBin, "-c", codexNoUpdateCheck}
	args = append(args, CodexMCPOverrides(bin, workbenchID, scope...)...)
	args = append(args, CodexHookOverrides(CodexHookSet(bin))...)
	// PathPrepend stays codex's folder: the npm shim finds its node there.
	return LaunchArgs{Binary: bin, PathPrepend: filepath.Dir(codexBin), Args: args}, nil
}

func resolveCodexBinary(cfg *config.Config, find func() (string, error)) (string, error) {
	if cfg != nil && isAbsFile(cfg.CodexPath) {
		return cfg.CodexPath, nil
	}
	p, err := find()
	if err != nil {
		return "", err
	}
	if !isAbsFile(p) {
		// codex.FindBinary answers a bare "codex" when it finds nothing.
		return "", fmt.Errorf("%w: lookup gave %q", ErrCodexNotFound, p)
	}
	return p, nil
}

// isAbsFile: p is an absolute path to a file. A relative path would make
// PathPrepend depend on the Desktop's working directory.
func isAbsFile(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

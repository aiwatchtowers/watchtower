package copilot

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"watchtower/internal/devpack"
	"watchtower/internal/harness"
)

// mcpServer is one entry of an --additional-mcp-config file. The shape is
// from Copilot's documentation (research "MCP"), not from a capture.
type mcpServer struct {
	Type    string            `json:"type"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Tools   []string          `json:"tools"`
	Env     map[string]string `json:"env,omitempty"`
}

// CLILaunchArgs is one start of a Copilot session: its binary
// (agents.copilot.path, else the lookup) and the flags after the session
// id, which LaunchCommand writes. It writes the session's MCP file, the
// workbench server run by s.CLI; a file that cannot be written refuses the
// start (never a session without its MCP). The server is pre-approved, as
// Codex's is (spec D3): Copilot otherwise asks before each call. The binary
// is resolved first, so a start without one leaves no file. The answer turns
// Copilot's MCP tool cache off (noToolCache), and names the home the hook
// file goes to, pinned in the child's environment when it is chosen or
// recorded, and whether the session ever ran: the row's word (s.Ran), then
// the trace it left (sessionHome). The login shell is asked here only when
// the caller did not (e.LaunchHome).
func (Module) CLILaunchArgs(e harness.Env, s harness.SessionLaunch) (harness.LaunchArgs, error) {
	bin, _ := setup{}.Binary(e)
	if !filepath.IsAbs(bin) || !runnable(bin) {
		return harness.LaunchArgs{}, fmt.Errorf("%w: copilot lookup gave %q", harness.ErrBinaryNotFound, bin)
	}
	if s.CLI == "" || s.RuntimeDir == "" || s.WorkbenchID <= 0 {
		return harness.LaunchArgs{}, errors.New("copilot: a launch needs the watchtower CLI, a runtime folder and a workbench")
	}
	rec := ""
	if o, ok := e.Overrides[ID]; !ok || o.Home == nil {
		rec = recordedHome(s.RuntimeDir, s.SessionID)
	}
	chosen := launchHomeOf(e)
	home, neverRan := sessionHome(e, chosen, rec, s.SessionID)
	neverRan = neverRan && !s.Ran
	unchecked := ""
	if neverRan && launchedBefore(s.RuntimeDir, s.SessionID) { // asked before this launch writes the file
		unchecked = uncheckedHome(chosen, rec, s.SessionID)
	}
	cfg, err := sessionMCPConfig(s, home)
	if err != nil {
		return harness.LaunchArgs{}, err
	}
	path, err := writeMCPConfig(s.RuntimeDir, s.SessionID, cfg)
	if err != nil {
		return harness.LaunchArgs{}, err
	}
	env := []string{noToolCache}
	if home.Chosen {
		env = append(env, homeVar+"="+home.Dir)
	}
	return harness.LaunchArgs{Binary: bin, PathPrepend: filepath.Dir(bin), Env: env, Home: &home,
		NeverRan: neverRan, Unchecked: unchecked,
		Args: launchFlags(launchSpec{MCPConfig: path, AllowTools: []string{devpack.WorkbenchMCPServerName}})}, nil
}

// sessionMCPConfig is the session's MCP file: the workbench server, run by
// the launching binary (s.MCPCLI, else s.CLI) with s.MCPArgs, and with
// s.Env written into its entry (whether Copilot passes its own environment
// to an MCP server is not established). home, when it is certain, is in the
// entry too, as recordVar: recordedHome finds it for the next launch and for
// everything that looks for the session later. A guess (a login shell that
// gave no answer) is never recorded.
func sessionMCPConfig(s harness.SessionLaunch, home harness.LaunchHome) ([]byte, error) {
	env := map[string]string{}
	for _, kv := range s.Env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			return nil, errors.New("copilot: a launch environment entry is not NAME=value")
		}
		env[name] = value
	}
	if home.Dir != "" && (home.Chosen || home.LoginKnown) {
		env[recordVar] = home.Dir
	}
	raw, err := json.Marshal(map[string]any{"mcpServers": map[string]mcpServer{devpack.WorkbenchMCPServerName: {
		Type: "local", Command: cmp.Or(s.MCPCLI, s.CLI), Tools: []string{"*"}, Env: env,
		Args: append([]string{"mcp", "--workbench", strconv.FormatInt(s.WorkbenchID, 10), "--agent", string(ID)}, s.MCPArgs...),
	}}})
	if err != nil {
		return nil, fmt.Errorf("copilot: building the session's MCP file: %w", err)
	}
	return raw, nil
}

var _ harness.CLILauncher = Module{}

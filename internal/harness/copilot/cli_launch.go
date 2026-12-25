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
// is resolved first, so a start without one leaves no file. The answer also
// names the home the hook file goes to, pinned in the child's environment
// when the owner chose it (launchHomeDir), and whether the session's
// conversation was ever created (sessionNeverRan).
func (Module) CLILaunchArgs(e harness.Env, s harness.SessionLaunch) (harness.LaunchArgs, error) {
	bin, _ := setup{}.Binary(e)
	if !filepath.IsAbs(bin) || !runnable(bin) {
		return harness.LaunchArgs{}, fmt.Errorf("%w: copilot lookup gave %q", harness.ErrBinaryNotFound, bin)
	}
	if s.CLI == "" || s.RuntimeDir == "" || s.WorkbenchID <= 0 {
		return harness.LaunchArgs{}, errors.New("copilot: a launch needs the watchtower CLI, a runtime folder and a workbench")
	}
	cfg, err := sessionMCPConfig(s)
	if err != nil {
		return harness.LaunchArgs{}, err
	}
	path, err := writeMCPConfig(s.RuntimeDir, s.SessionID, cfg)
	if err != nil {
		return harness.LaunchArgs{}, err
	}
	home := launchHomeDir(e)
	var env []string
	if home.chosen {
		env = []string{homeVar + "=" + home.dir}
	}
	return harness.LaunchArgs{Binary: bin, PathPrepend: filepath.Dir(bin), Env: env, Home: home.dir,
		NeverRan: sessionNeverRan(e, home, s.SessionID),
		Args:     launchFlags(launchSpec{MCPConfig: path, AllowTools: []string{devpack.WorkbenchMCPServerName}})}, nil
}

// sessionMCPConfig is the session's MCP file: the workbench server, run by
// the launching binary (s.MCPCLI, else s.CLI) with s.MCPArgs, and with
// s.Env written into its entry (whether Copilot passes its own environment
// to an MCP server is not established).
func sessionMCPConfig(s harness.SessionLaunch) ([]byte, error) {
	env := map[string]string{}
	for _, kv := range s.Env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			return nil, errors.New("copilot: a launch environment entry is not NAME=value")
		}
		env[name] = value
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

package claude

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// userMCPServer is one MCP server `integrate claude-code` registers with
// Claude Code: its name there and the `watchtower` arguments it runs.
type userMCPServer struct {
	name string
	args []string
}

// userMCPServers are the servers `integrate claude-code` registers and
// `integrate remove` takes out: the read-only one and the personal targets
// one (`mcp --targets`, whose changes wait for the owner's Approve).
var userMCPServers = []userMCPServer{
	{name: "watchtower", args: []string{"mcp"}},
	{name: "watchtower-targets", args: []string{"mcp", "--targets"}},
}

// UnregisterUserMCP removes every userMCPServers entry from
// Claude Code. The skill pack removal already happened; a missing claude CLI
// or a failed removal is reported with the command to run, not failed.
func (module) UnregisterUserMCP(w io.Writer, cli string) {
	if _, err := exec.LookPath(cli); err != nil {
		fmt.Fprintln(w, "\nclaude CLI not found — remove the MCP servers yourself with:")
		for _, srv := range userMCPServers {
			fmt.Fprintf(w, "  claude mcp remove %s\n", srv.name)
		}
		return // a missing claude CLI is reported, not a failure
	}
	for _, srv := range userMCPServers {
		out, err := exec.Command(cli, "mcp", "remove", srv.name).CombinedOutput()
		if err != nil && mcpServerNotRegistered(out) {
			// An install from before watchtower-targets existed has only
			// the plain server: nothing to remove is not a failure.
			fmt.Fprintf(w, "\nMCP server %s was not registered.\n", srv.name)
			continue
		}
		if err != nil {
			fmt.Fprintf(w, "\nCould not unregister the MCP server %s (%v). Remove it with:\n", srv.name, err)
			fmt.Fprintf(w, "  claude mcp remove %s\n", srv.name)
			fmt.Fprintf(w, "%s\n", out)
			continue
		}
		fmt.Fprintf(w, "\nMCP server %s unregistered.\n", srv.name)
	}
}

// RegisterUserMCP registers bin as every userMCPServers
// server. When the claude CLI is absent we print the exact commands instead
// of failing: the skills are already installed and useful, and the user may
// be configuring a different client.
func (module) RegisterUserMCP(w io.Writer, cli, bin string) error {
	if _, err := exec.LookPath(cli); err != nil {
		// The skills are already installed and useful on their own, and the
		// user may be configuring a different client — report the commands
		// they'd need instead of failing the whole integrate step.
		fmt.Fprintln(w, "\nclaude CLI not found. Register the MCP servers yourself with:")
		for _, srv := range userMCPServers {
			fmt.Fprintf(w, "  %s\n", mcpAddLine(srv, bin))
		}
		return nil // a missing claude CLI is reported, not a failure
	}
	for _, srv := range userMCPServers {
		if err := registerOneMCPServer(w, cli, bin, srv); err != nil {
			return err
		}
	}
	return nil
}

// mcpServerNotRegistered reports whether `claude mcp remove`'s output says
// there is no server of that name (`No MCP server named "…"`; older CLIs:
// "No MCP server found with name: …"), which leaves the server as removed as
// a successful remove would.
func mcpServerNotRegistered(out []byte) bool {
	text := strings.ToLower(string(out))
	return strings.Contains(text, "no mcp server named") || strings.Contains(text, "no mcp server found")
}

// mcpAddLine is the `claude mcp add` command that registers srv.
func mcpAddLine(srv userMCPServer, bin string) string {
	return "claude mcp add " + srv.name + " -- " + bin + " " + strings.Join(srv.args, " ")
}

// registerOneMCPServer runs `claude mcp add` for srv.
func registerOneMCPServer(w io.Writer, cli, bin string, srv userMCPServer) error {
	argv := append([]string{"mcp", "add", srv.name, "--", bin}, srv.args...)
	out, err := exec.Command(cli, argv...).CombinedOutput()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// claude mcp add's exit code and output do not distinguish
			// "already registered" from a malformed invocation, a corrupted
			// config, or a permissions problem — so say plainly that this
			// did NOT succeed rather than guessing which one it was. The
			// skill pack install above already succeeded and the message
			// below is actionable, so the command still exits 0 instead of
			// failing the whole invocation over the MCP half alone — but
			// nothing here reads as success.
			fmt.Fprintf(w, "\nMCP registration of %s did not succeed (%v):\n%s\n", srv.name, err, out)
			fmt.Fprintf(w, "The most common cause is that %s is already registered. Check with:\n", srv.name)
			fmt.Fprintln(w, "  claude mcp list")
			fmt.Fprintf(w, "If it is not registered, run:\n  %s\n", mcpAddLine(srv, bin))
			return nil
		}
		return fmt.Errorf("registering the MCP server %s: %w", srv.name, err)
	}
	fmt.Fprintf(w, "\nMCP server %s registered: %s %s\n", srv.name, bin, strings.Join(srv.args, " "))
	return nil
}

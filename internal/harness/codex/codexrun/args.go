package codexrun

import "slices"

// Plan is a Codex launch line split between the app-server and the screen.
type Plan struct {
	// Codex is the codex binary.
	Codex string
	// ServerFlags are the leading `-c value` pairs: the MCP server and the
	// hooks run in the app-server, so only it gets them.
	ServerFlags []string
	// Screen is what follows them, unchanged: `[resume <id>] [-- <prompt>]`.
	Screen []string
}

// ParseArgs splits `<codex> [-c value]… [resume <id>] [-- <prompt>]`. False
// means args hold anything else, whose place (server or screen) is not
// known: run them as plain Codex.
func ParseArgs(args []string) (Plan, bool) {
	if len(args) == 0 {
		return Plan{}, false
	}
	n := 1
	for n+1 < len(args) && args[n] == "-c" {
		n += 2
	}
	screen := args[n:]
	rest := screen
	if len(rest) > 1 && rest[0] == "resume" && rest[1] != "" && rest[1][0] != '-' {
		rest = rest[2:]
	}
	if len(rest) != 0 && (len(rest) != 2 || rest[0] != "--") {
		return Plan{}, false
	}
	return Plan{Codex: args[0], ServerFlags: args[1:n], Screen: screen}, true
}

func (p Plan) serverArgs(socket string) []string {
	return slices.Concat([]string{"app-server", "--listen", "unix://" + socket}, p.ServerFlags)
}

// screenArgs turns the update check off again: the screen does not get the
// server's flags, and its update notice takes Enter as consent.
func (p Plan) screenArgs(socket string) []string {
	return slices.Concat([]string{"--remote", "unix://" + socket, "-c", "check_for_update_on_startup=false"}, p.Screen)
}

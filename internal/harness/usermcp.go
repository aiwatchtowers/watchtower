package harness

import "io"

// UserMCP is a harness whose CLI registers MCP servers for the user, in
// every folder (`watchtower integrate <harness>`). cli is its resolved
// binary, bin this watchtower; both print what they did, or the commands to
// run by hand when cli is missing or refuses (no failure then).
type UserMCP interface {
	RegisterUserMCP(w io.Writer, cli, bin string) error
	UnregisterUserMCP(w io.Writer, cli string)
}

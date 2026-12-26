package agy

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"watchtower/internal/ai"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// serverName is the name of our MCP server in a session.
const serverName = "watchtower"

// agy's own tools that a chat with our server needs (capture
// acp_prompt_mcp_turn): the first runs a tool of an MCP server, the second
// reads that tool's description from a file agy wrote under its root.
const (
	mcpTool  = "call_mcp_tool"
	readTool = "read_file"
)

// allowedTools is acpkit.Spec.Tools: any other tool ends the run. A call
// without our server has none.
func allowedTools(mounted bool) func(string) bool {
	return func(name string) bool { return mounted && (name == mcpTool || name == readTool) }
}

// toolGuard bounds the two tools of a chat: mcpTool to our own server, and
// readTool to the descriptions of our own tools. Anything else ends the run:
// the process group is killed and the turn fails, whatever it answered.
//
// The kit's MustAsk cannot do this: agy reads the description unasked before
// its first MCP call, so MustAsk would kill every chat that uses a tool. The
// guard therefore looks at the tool steps too, and not only at the permission
// requests. It is a second line for the reads: agy tells of one when it is
// done.
type toolGuard struct {
	mounted bool
	roots   []string // the private root, as written and with links resolved
	kill    func()

	mu     sync.Mutex
	failed error
	hidden map[string]bool   // steps the reader does not see
	names  map[string]string // of our tools, by step
}

var _ acpkit.PermissionGate = (*toolGuard)(nil)

func newToolGuard(mounted bool, root string, kill func()) *toolGuard {
	g := &toolGuard{mounted: mounted, roots: []string{root}, kill: kill, hidden: map[string]bool{}, names: map[string]string{}}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != root {
		g.roots = append(g.roots, resolved)
	}
	return g
}

// Decide implements acpkit.PermissionGate: yes to a call of our own server.
func (g *toolGuard) Decide(_ context.Context, r acpkit.PermissionRequest) (bool, error) {
	if r.Name == mcpTool && g.mounted {
		if _, _, ok := ownCall(r.RawInput); ok {
			return g.err() == nil, nil
		}
	}
	g.refuse("it asked for something else than a Watchtower tool")
	return false, nil
}

func (g *toolGuard) refuse(why string) {
	g.mu.Lock()
	if g.failed == nil {
		g.failed = failure(providers.Capability, logredact.Errorf("Antigravity CLI was stopped (%w): "+why, acpkit.ErrToolRefused))
	}
	g.mu.Unlock()
	g.kill()
}

// err is why the turn fails whatever its answer; nil while all is well.
func (g *toolGuard) err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failed
}

// pass is c as the reader sees it: our tools named as the other providers name
// them, and no step that reads a description, whose input and result are agy's
// own business and hold a path of the owner's home.
func (g *toolGuard) pass(c ai.StreamChunk) (_ ai.StreamChunk, show bool) {
	if g.err() != nil {
		return c, false
	}
	if c.Tool == nil {
		return c, true
	}
	named := *c.Tool
	c.Tool = &named
	if named.Done {
		named.Name = g.names[named.ID]
		show = !g.hidden[named.ID] && named.Name != ""
		delete(g.names, named.ID)
		delete(g.hidden, named.ID)
		return c, show
	}
	switch named.Name {
	case mcpTool:
		tool, args, ok := ownCall(named.Args)
		if !g.mounted || !ok {
			g.refuse("it called a tool that is not Watchtower's")
			return c, false
		}
		named.Name, named.Args = "mcp__"+serverName+"__"+tool, args
		g.names[named.ID] = named.Name
		return c, true
	case readTool:
		if g.mounted && g.ownDescription(named.Args) {
			g.hidden[named.ID] = true
			return c, false
		}
	}
	g.refuse("it used a tool of its own")
	return c, false
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ownCall reads the input of a mcpTool call; ok only for our own server.
func ownCall(input json.RawMessage) (tool string, args json.RawMessage, ok bool) {
	var in struct {
		ServerName string
		ToolName   string
		Arguments  json.RawMessage
	}
	if json.Unmarshal(input, &in) != nil || in.ServerName != serverName || !toolName.MatchString(in.ToolName) {
		return "", nil, false
	}
	if len(in.Arguments) == 0 || string(in.Arguments) == "null" {
		in.Arguments = json.RawMessage(`{}`)
	}
	return in.ToolName, in.Arguments, true
}

// ownDescription reports whether a readTool call reads the description of one
// of our tools: <private root>/…/mcp/watchtower/<tool>.json. UNVERIFIED: the
// capture is of the owner's root, .gemini/antigravity-cli/mcp/<server>/. Were
// the place another one in a private root, every chat that uses a tool would
// be stopped here, and nothing more would be let through.
func (g *toolGuard) ownDescription(input json.RawMessage) bool {
	var in struct{ Path string }
	if json.Unmarshal(input, &in) != nil || in.Path != filepath.Clean(in.Path) {
		return false
	}
	dir, file := filepath.Split(in.Path)
	if tool, isJSON := strings.CutSuffix(file, ".json"); !isJSON || !toolName.MatchString(tool) ||
		!strings.HasSuffix(dir, "/mcp/"+serverName+"/") {
		return false
	}
	for _, root := range g.roots {
		if strings.HasPrefix(dir, root+"/") {
			return true
		}
	}
	return false
}

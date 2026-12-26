package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

	boundary bool // held back; only the reader's goroutine uses it
}

var _ acpkit.PermissionGate = (*toolGuard)(nil)

func newToolGuard(mounted bool, root string, kill func()) *toolGuard {
	g := &toolGuard{mounted: mounted, roots: []string{root}, kill: kill, hidden: map[string]bool{}, names: map[string]string{}}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != root {
		g.roots = append(g.roots, resolved)
	}
	return g
}

// Decide implements acpkit.PermissionGate: yes to a call of our own server and
// to a read of the description of one of its tools.
func (g *toolGuard) Decide(_ context.Context, r acpkit.PermissionRequest) (bool, error) {
	ours := false
	switch r.Name {
	case mcpTool:
		_, _, ours = ownCall(r.RawInput)
	case readTool:
		ours = g.ownDescription(r.RawInput)
	}
	if g.mounted && ours {
		return g.err() == nil, nil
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

// pass is what the reader sees of c: our tools named as the other providers
// name them, and no step that reads a description, whose input and result are
// agy's own business and hold a path of the owner's home. The kit sends a
// step's boundary ahead of the step, and a reader starts the answer over at it.
// So the boundary waits until the step is known: it goes out ahead of a shown
// one and is dropped with a hidden one.
func (g *toolGuard) pass(c ai.StreamChunk) []ai.StreamChunk {
	if g.err() != nil {
		return nil
	}
	if c.ToolBoundary && c.Tool == nil && c.Text == "" {
		g.boundary = true
		return nil
	}
	held := g.boundary
	g.boundary = false
	if c.Tool != nil {
		var show bool
		if c, show = g.step(c); !show {
			return nil
		}
	}
	if held {
		return []ai.StreamChunk{{ToolBoundary: true}, c}
	}
	return []ai.StreamChunk{c}
}

// step is a tool step as the reader sees it, if it does.
func (g *toolGuard) step(c ai.StreamChunk) (_ ai.StreamChunk, show bool) {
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
	in, ok := capturedFields(input, "ServerName", "ToolName", "Arguments")
	if !ok || text(in["ServerName"]) != serverName || !toolName.MatchString(text(in["ToolName"])) {
		return "", nil, false
	}
	args = in["Arguments"]
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	return text(in["ToolName"]), args, true
}

// ownDescription reports whether a readTool call reads the description of one
// of our tools: <private root>/…/mcp/watchtower/<tool>.json, that is there and,
// with its links resolved, is still a file directly in such a folder.
// Live runs of 2026-12-26 showed them at <data folder>/mcp/<server>/<tool>.json.
// UNVERIFIED: that the short --app-data-dir (dataFolder) keeps that place in a
// signed-in turn. Were it another one, every chat that uses a tool would be
// stopped here, and nothing more would be let through.
func (g *toolGuard) ownDescription(input json.RawMessage) bool {
	in, ok := capturedFields(input, "Path")
	path := text(in["Path"])
	if !ok || path != filepath.Clean(path) {
		return false
	}
	tool, isJSON := strings.CutSuffix(filepath.Base(path), ".json")
	if !isJSON || !toolName.MatchString(tool) || !g.inDescriptions(path) {
		return false
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil || !g.inDescriptions(target) {
		return false
	}
	info, err := os.Lstat(target)
	return err == nil && info.Mode().IsRegular()
}

// inDescriptions reports whether path is directly in a folder of the root that
// agy keeps our tools' descriptions in.
func (g *toolGuard) inDescriptions(path string) bool {
	dir, _ := filepath.Split(path)
	for _, root := range g.roots {
		if rest, in := strings.CutPrefix(dir, root); in && strings.HasSuffix(rest, "/mcp/"+serverName+"/") {
			return true
		}
	}
	return false
}

// capturedFields is the fields of a tool's input. The names are matched as
// they were captured, unlike in encoding/json, which takes any case and the
// last of two: agy may read another one than that. So a name spelled in
// another way, a name that comes twice and a name that was not captured
// (acp_prompt_mcp_turn has no other in either tool) all refuse the input. What
// is inside Arguments is our own server's to read.
func capturedFields(input json.RawMessage, names ...string) (map[string]json.RawMessage, bool) {
	if !json.Valid(input) { // one value, nothing behind it
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(input))
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return nil, false
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		token, err := d.Token()
		name, isName := token.(string)
		if err != nil || !isName || fields[name] != nil || !slices.Contains(names, name) {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		fields[name] = value
	}
	return fields, true
}

// text is value when it is a JSON string, else "".
func text(value json.RawMessage) string {
	var s string
	if json.Unmarshal(value, &s) != nil {
		return ""
	}
	return s
}

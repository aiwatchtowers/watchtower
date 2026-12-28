package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"watchtower/internal/ai"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// serverName is the name of our MCP server in a session.
const serverName = "watchtower"

// agy's own tools that a chat with our server may use: the first runs a tool of
// an MCP server, the second reads a file agy wrote under its root, that tool's
// description (capture acp_agent_file_mcp_turn) or its long result
// (storedShape), and the third lists the resources of a server, of which ours
// has none (acp_list_resources).
const (
	mcpTool  = "call_mcp_tool"
	readTool = "read_file"
	listTool = "list_resources"
)

// toolGuard bounds the tools of a chat: mcpTool and listTool to our own server,
// and readTool to the descriptions of our own tools and to their long results,
// which agy stores in files. Anything else ends the run: the process group is
// killed and the turn fails, whatever it answered.
//
// The kit's MustAsk cannot do this: agy lists resources unasked, and reads
// the description unasked when the ask rule does not hold, so MustAsk would kill
// chats that use a tool. The guard therefore looks at the tool steps too, and
// not only at the permission requests. For a step without a request it is the
// last line, not the first: agy tells of the step when it runs or is done. A
// search_web of an agy that ignores the agent file (private_root.go) is such a
// step, so its query is out by the time the run ends.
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

// Decide implements acpkit.PermissionGate: yes to a call of our own server, to
// a read of the description or of a stored result of one of its tools and to a
// list of its resources.
func (g *toolGuard) Decide(_ context.Context, r acpkit.PermissionRequest) (bool, error) {
	ours := false
	switch r.Name {
	case mcpTool:
		_, _, ours = ownCall(r.RawInput)
	case readTool:
		ours = g.ownRead(r.RawInput)
	case listTool:
		ours = ownList(r.RawInput)
	}
	if g.mounted && ours {
		return g.err() == nil, nil
	}
	g.refuse("it asked for something else than a Watchtower tool")
	return false, nil
}

// allows is acpkit.Spec.Tools: any other tool ends the run. A call without our
// server has none. The kit gives it the name alone. The other methods check the
// input, but get no step that comes between two turns: such a step of one of
// these tools, for another server or file, does not end the run.
//
// The kit kills the agent for a no, but its error does not say why when the
// turn was cancelled already, so the guard keeps the reason. That holds for
// every call, with a turn limit or not: a foreign tool behind a finished answer
// fails the turn too, when it is seen before the turn has ended.
func (g *toolGuard) allows(name string) bool {
	if g.mounted && (name == mcpTool || name == readTool || name == listTool) {
		return true
	}
	g.fail("it used a tool of its own") // the kit logs the name
	return false
}

func (g *toolGuard) refuse(why string) {
	g.fail(why)
	g.kill()
}

// fail keeps the first reason. It is of this file alone, no text of the agent.
func (g *toolGuard) fail(why string) {
	g.mu.Lock()
	if g.failed == nil {
		g.failed = failure(providers.Capability, logredact.Errorf("Antigravity CLI was stopped (%w): "+why, acpkit.ErrToolRefused))
	}
	g.mu.Unlock()
}

// err is why the turn fails whatever its answer; nil while all is well.
func (g *toolGuard) err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failed
}

// pass is what the reader sees of c: our tools named as the other providers
// name them, a stored result as its text, and no step that reads a file or
// lists resources: those are agy's own business, and a read's hold a path of the
// owner's home. The kit sends a step's boundary ahead of the step, and a reader
// starts the answer over at it. So the boundary waits until the step is known: it
// goes out ahead of a shown one and is dropped with a hidden one.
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
		if show {
			named.Result = g.shownResult(named.Result)
		}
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
		if g.mounted && g.ownRead(named.Args) {
			g.hidden[named.ID] = true
			return c, false
		}
	case listTool:
		if g.mounted && ownList(named.Args) {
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

// ownList reports whether a listTool call lists the resources of our server.
func ownList(input json.RawMessage) bool {
	in, ok := capturedFields(input, "ServerName")
	return ok && text(in["ServerName"]) == serverName
}

// ownRead reports whether a readTool call reads what agy wrote of our tools: a
// description or a stored result.
func (g *toolGuard) ownRead(input json.RawMessage) bool {
	return g.ownDescription(input) || g.ownStoredResult(input)
}

// ownDescription reports whether a readTool call reads the description of one
// of our tools: <private root>/…/mcp/watchtower/<tool>.json, that is there and,
// with its links resolved, is still a file directly in such a folder.
// Signed-in turns of agy 1.5.30 (2026-12-26) had them at
// <data folder>/mcp/<server>/<tool>.json, with the short --app-data-dir too. In
// another place every chat that uses a tool would be stopped here, and nothing
// more would be let through.
func (g *toolGuard) ownDescription(input json.RawMessage) bool {
	in, ok := capturedFields(input, "Path")
	if !ok {
		return false
	}
	path := text(in["Path"])
	tool, isJSON := strings.CutSuffix(filepath.Base(path), ".json")
	if !isJSON || !toolName.MatchString(tool) {
		return false
	}
	_, ok = ownFile(path, g.inDescriptions)
	return ok
}

// ownFile is the file at path with its links resolved. ok only when path is
// clean, ours says yes to it and to the resolved one, and a regular file is there.
func ownFile(path string, ours func(string) bool) (target string, ok bool) {
	if path != filepath.Clean(path) || !ours(path) {
		return "", false
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil || !ours(target) {
		return "", false
	}
	info, err := os.Lstat(target)
	return target, err == nil && info.Mode().IsRegular()
}

// inDescriptions reports whether path is directly in a folder of the root that
// agy keeps our tools' descriptions in.
func (g *toolGuard) inDescriptions(path string) bool {
	dir, _ := filepath.Split(path)
	for _, root := range g.roots {
		if rest, in := strings.CutPrefix(dir, root+"/"); in && strings.HasSuffix("/"+rest, "/mcp/"+serverName+"/") {
			return true
		}
	}
	return false
}

// storedShape is where agy keeps a tool result that is too long for it, below a
// private root. Live turns of agy 1.5.30 (2026-12-27): 9022 bytes went to the
// model as they were; about 10.3 KB went to such a file, the call's whole result
// was its file:// address, and the model read it with readTool.
var storedShape = regexp.MustCompile(`^/` + geminiFolder + `/` + dataFolder + `/brain/[A-Za-z0-9-]{1,64}/\.system_generated/steps/[0-9]{1,9}/output\.txt$`)

// lineNumber is the value of a stored read's StartLine or EndLine.
var lineNumber = regexp.MustCompile(`^[0-9]{1,9}$`)

// ownStoredResult reports whether a readTool call reads a stored result, all of
// it or a range of lines. The place alone tells: the file is not remembered from
// the call's result, since Decide does not run on the reader's goroutine and can
// come before it. All results of a root are of the tools this guard let run.
func (g *toolGuard) ownStoredResult(input json.RawMessage) bool {
	in, ok := capturedFields(input, "Path", "StartLine", "EndLine")
	if !ok {
		return false
	}
	for _, name := range []string{"StartLine", "EndLine"} {
		if value, given := in[name]; given && !lineNumber.Match(value) {
			return false
		}
	}
	_, ok = ownFile(text(in["Path"]), g.isStoredResult)
	return ok
}

// isStoredResult reports whether path has a stored result's place in the root.
func (g *toolGuard) isStoredResult(path string) bool {
	return slices.ContainsFunc(g.roots, func(root string) bool {
		rest, in := strings.CutPrefix(path, root)
		return in && storedShape.MatchString(rest)
	})
}

const (
	// maxStoredResult is the most of a stored result the reader is shown.
	maxStoredResult = 1 << 20
	// storedResultGone is shown for one that cannot be read.
	storedResultGone = "The result was too long to show here."
)

// shownResult is a result of our tool as the reader sees it. The address of a
// stored one holds the owner's home, so the reader gets the file's text. It is
// agy's to write that address: as it is or percent-encoded, with other text or
// not. So whatever would be shown and still names this call's root is replaced
// by a fixed sentence. That goes for a stored file's own text too: all of it is
// lost to the reader, not to the model, when it names the root. Other paths,
// another call's root among them, are what the tool said and stay.
func (g *toolGuard) shownResult(result string) string {
	if address, isFile := strings.CutPrefix(strings.TrimSpace(result), "file://"); isFile {
		paths := []string{address} // first as it is: a folder's name can hold a %
		if decoded, err := url.PathUnescape(address); err == nil {
			paths = append(paths, decoded)
		}
		for _, path := range paths {
			target, ok := ownFile(path, g.isStoredResult)
			if !ok {
				continue
			}
			if result, ok = g.readStored(target); !ok {
				return storedResultGone
			}
			break
		}
	}
	if g.namesRoot(result) {
		return storedResultGone
	}
	return result
}

// readStored is the text of the stored result at target, a path with its links
// resolved, up to maxStoredResult. Its folders can change after that, so it is
// opened below the root, which no link leads out of, and looked at once open; a
// pipe does not hold the open up.
func (g *toolGuard) readStored(target string) (string, bool) {
	for _, at := range g.roots {
		below, in := strings.CutPrefix(target, at+"/")
		if !in {
			continue
		}
		root, err := os.OpenRoot(at)
		if err != nil {
			return "", false
		}
		defer func() { _ = root.Close() }()
		f, err := root.OpenFile(below, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return "", false
		}
		defer f.Close()
		if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
			return "", false
		}
		stored, err := io.ReadAll(io.LimitReader(f, maxStoredResult))
		return strings.ToValidUTF8(string(stored), ""), err == nil // the bound can cut a character
	}
	return "", false
}

// percentEncoded is one encoded byte of an address.
var percentEncoded = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// namesRoot reports whether said has the private root in it, as it is or
// percent-encoded.
func (g *toolGuard) namesRoot(said string) bool {
	decoded := percentEncoded.ReplaceAllStringFunc(said, func(b string) string {
		n, _ := strconv.ParseUint(b[1:], 16, 8) // two hex digits
		return string([]byte{byte(n)})
	})
	return slices.ContainsFunc(g.roots, func(root string) bool {
		return strings.Contains(said, root) || strings.Contains(decoded, root)
	})
}

// capturedFields is the fields of a tool's input. The names are matched as
// they were captured, unlike in encoding/json, which takes any case and the
// last of two: agy may read another one than that. So a name spelled in
// another way, a name that comes twice and a name that was not captured
// (the captures have no other in any of the tools) all refuse the input. What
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

package agy

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// storedAt is where agy 1.5.30 put the long result of step 4 (seen live on
// 2026-12-27), below its data folder; fillRoot makes it.
const (
	storedAt   = "/brain/0c5e-41/.system_generated/steps/4/output.txt"
	storedText = `{"path":"long.txt","text":"all of it"}`
)

// storedTree is a private root with a stored result, its links resolved.
func storedTree(t *testing.T) (root, file string) {
	t.Helper()
	return storedTreeIn(t, "root")
}

func storedTreeIn(t *testing.T, name string) (root, file string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	root = filepath.Join(dir, name)
	file = filepath.Join(root, "gemini", "data") + storedAt
	putFile(t, file, storedText)
	return root, file
}

func putFile(t *testing.T, path, text string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
}

// ruled asserts what a guard over root says of a read: asked for, and as a step
// that was not.
func ruled(t *testing.T, mounted bool, root, input string, want bool) {
	t.Helper()
	killed := 0
	guard := func() *toolGuard { return newToolGuard(mounted, root, func() { killed++ }) }
	yes, err := guard().Decide(t.Context(), acpkit.PermissionRequest{Name: readTool, RawInput: json.RawMessage(input)})
	require.NoError(t, err)
	assert.Equal(t, want, yes, "asked")
	g := guard()
	assert.Empty(t, g.pass(ai.StreamChunk{Tool: &ai.ToolEvent{ID: "r", Name: readTool, Args: json.RawMessage(input)}}), "never shown")
	assert.Equal(t, want, g.err() == nil, "unasked")
	if want {
		assert.Zero(t, killed)
	} else {
		assert.Equal(t, 2, killed)
	}
}

func pathInput(path string) string { return fmt.Sprintf(`{"Path":%q}`, path) }

func TestAgyGuard_StoredResultInput(t *testing.T) {
	root, file := storedTree(t)
	description := filepath.Join(root, "gemini/data/mcp", serverName, "x.json")
	putFile(t, description, "{}")
	fields := func(rest string) string { return fmt.Sprintf(`{"Path":%q%s}`, file, rest) }
	for name, tc := range map[string]struct {
		input string
		want  bool
	}{
		"path alone":           {fields(``), true},
		"with lines":           {fields(`,"StartLine":1,"EndLine":800`), true},
		"lines first":          {fmt.Sprintf(`{"EndLine":800,"Path":%q,"StartLine":1}`, file), true},
		"one line field":       {fields(`,"StartLine":801`), true},
		"StartLine as text":    {fields(`,"StartLine":"1"`), false},
		"StartLine null":       {fields(`,"StartLine":null`), false},
		"StartLine an object":  {fields(`,"StartLine":{"a":1}`), false},
		"StartLine below zero": {fields(`,"StartLine":-1`), false},
		"EndLine as text":      {fields(`,"EndLine":"800"`), false},
		"EndLine a fraction":   {fields(`,"EndLine":1.5`), false},
		"unknown field":        {fields(`,"Offset":1`), false},
		"another spelling":     {fields(`,"startLine":1`), false},
		"a field twice":        {fields(`,"StartLine":1,"StartLine":2`), false},
		"a path twice":         {fields(`,"Path":"/etc/hosts"`), false},
		"lines alone":          {`{"StartLine":1,"EndLine":800}`, false},
		"a description, lines": {fmt.Sprintf(`{"Path":%q,"StartLine":1}`, description), false},
	} {
		t.Run(name, func(t *testing.T) { ruled(t, true, root, tc.input, tc.want) })
	}
	t.Run("no server mounted", func(t *testing.T) { ruled(t, false, root, fields(``), false) })
}

func TestAgyGuard_StoredResultPlace(t *testing.T) {
	root, file := storedTree(t)
	other, foreign := storedTree(t)
	data := filepath.Join(root, "gemini", "data")
	steps := filepath.Dir(filepath.Dir(file))
	link := func(to, at string) string {
		require.NoError(t, os.MkdirAll(filepath.Dir(at), 0o700))
		require.NoError(t, os.Symlink(to, at))
		return at
	}
	place := func(rest string) string {
		at := filepath.Join(data, rest)
		putFile(t, at, "x")
		return at
	}
	require.NoError(t, os.MkdirAll(filepath.Join(steps, "20", "output.txt"), 0o700))
	putFile(t, filepath.Join(root, "gemini")+storedAt, "x")
	putFile(t, filepath.Join(root, "x")+storedAt, "x")
	conversation := place("conversations/x.json")
	for name, tc := range map[string]struct {
		path string
		want bool
	}{
		"it":                       {file, true},
		"through a linked root":    {strings.Replace(file, root, link(root, filepath.Join(t.TempDir(), "l")), 1), false},
		"a link to another step":   {link(file, filepath.Join(steps, "21", "output.txt")), true},
		"another name":             {place("brain/0c5e-41/.system_generated/steps/4/input.txt"), false},
		"a name behind it":         {place("brain/0c5e-41/.system_generated/steps/4/output.txt.bak"), false},
		"deeper":                   {place("brain/0c5e-41/.system_generated/steps/4/more/output.txt"), false},
		"no step":                  {place("brain/0c5e-41/.system_generated/steps/output.txt"), false},
		"a step that is no number": {place("brain/0c5e-41/.system_generated/steps/4a/output.txt"), false},
		"the logs":                 {place("brain/0c5e-41/.system_generated/logs/4/output.txt"), false},
		"steps outside brain":      {place("0c5e-41/.system_generated/steps/4/output.txt"), false},
		"gemini, not data":         {filepath.Join(root, "gemini") + storedAt, false},
		"beside gemini":            {filepath.Join(root, "x") + storedAt, false},
		"below data":               {place("x" + storedAt), false},
		"no conversation":          {place("brain/.system_generated/steps/4/output.txt"), false},
		"up and down":              {steps + "/../steps/4/output.txt", false},
		"up in the conversation":   {data + "/brain/0c5e-41/../0c5e-41/.system_generated/steps/4/output.txt", false},
		"two slashes":              {data + "/" + storedAt, false},
		"a link out of the root":   {link("/etc/hosts", filepath.Join(steps, "22", "output.txt")), false},
		"a step linked out":        {filepath.Join(link(filepath.Dir(foreign), filepath.Join(steps, "23")), "output.txt"), false},
		"a link to a conversation": {link(conversation, filepath.Join(steps, "24", "output.txt")), false},
		"another root's":           {foreign, false},
		"a root that begins alike": {root + "x" + storedAt, false},
		"a folder":                 {filepath.Join(steps, "20", "output.txt"), false},
		"not there":                {filepath.Join(steps, "25", "output.txt"), false},
		"relative":                 {strings.TrimPrefix(file, "/"), false},
	} {
		t.Run(name, func(t *testing.T) { ruled(t, true, root, pathInput(tc.path), tc.want) })
	}
	t.Run("the other root's own guard", func(t *testing.T) { ruled(t, true, other, pathInput(foreign), true) })
	t.Run("a root that is a link", func(t *testing.T) {
		at := link(root, filepath.Join(t.TempDir(), "l"))
		ruled(t, true, at, pathInput(strings.Replace(file, root, at, 1)), true)
		ruled(t, true, at, pathInput(file), true)
	})
}

// shownResult is what the reader sees of a call of our tool that ended with result.
func shownResult(t *testing.T, root, result string) string {
	t.Helper()
	g := newToolGuard(true, root, func() { t.Error("killed") })
	require.Len(t, g.pass(ai.StreamChunk{Tool: &ai.ToolEvent{ID: "t", Name: mcpTool, Args: json.RawMessage(ownInput)}}), 1)
	end := &ai.ToolEvent{ID: "t", Name: mcpTool, Done: true, OK: true, Result: result}
	seen := g.pass(ai.StreamChunk{Tool: end})
	require.NoError(t, g.err())
	require.Len(t, seen, 1)
	assert.Equal(t, result, end.Result, "the kit's own event stays as it was")
	assert.True(t, seen[0].Tool.OK)
	return seen[0].Tool.Result
}

func TestAgyGuard_StoredResultShown(t *testing.T) {
	root, file := storedTree(t)
	step := func(n string) string { return filepath.Join(filepath.Dir(filepath.Dir(file)), n, "output.txt") }
	require.NoError(t, os.MkdirAll(filepath.Dir(step("5")), 0o700))
	require.NoError(t, os.Symlink("/etc/hosts", step("5")))
	putFile(t, step("6"), strings.Repeat("a", maxStoredResult-1)+"\u00e9 and more")
	putFile(t, step("7"), "")
	putFile(t, step("10"), "kept in "+root+"/gemini")
	putFile(t, step("11"), "see /home/other/a.txt, 100%")
	require.NoError(t, os.MkdirAll(step("8"), 0o700))

	assert.Equal(t, storedText, shownResult(t, root, "file://"+file))
	for name, path := range map[string]string{
		"not there": step("9"), "a link out": step("5"), "a folder": step("8"),
		"up and down": filepath.Dir(file) + "/../4/output.txt",
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, storedResultGone, shownResult(t, root, "file://"+path)) })
	}
	assert.Equal(t, strings.Repeat("a", maxStoredResult-1), shownResult(t, root, "file://"+step("6")), "cut at the bound, between two characters")
	assert.Empty(t, shownResult(t, root, "file://"+step("7")))

	assert.Equal(t, "see /home/other/a.txt, 100%", shownResult(t, root, "file://"+step("11")))

	_, foreign := storedTree(t)
	for name, tc := range map[string]struct{ result, want string }{
		"no scheme":           {file, storedResultGone},
		"words around it":     {"see file://" + file, storedResultGone},
		"a line behind":       {"file://" + file + "\n", storedText},
		"another host":        {"file://host" + file, storedResultGone},
		"its text names root": {"file://" + step("10"), storedResultGone},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, tc.want, shownResult(t, root, tc.result)) })
	}
	for name, result := range map[string]string{
		"text":           "pong",
		"empty":          "",
		"spaces":         " pong\n",
		"a percent sign": "100% of %zz, 5%",
		"files of ours":  `{"path":"/home/other/a%20b.txt"}`,
		"another file":   "file:///etc/hosts",
		"another root's": "file://" + foreign,
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, result, shownResult(t, root, result)) })
	}
}

// The address of a stored result can be written as it is or percent-encoded,
// and it is never shown in either way.
func TestAgyGuard_StoredResultAddress(t *testing.T) {
	for _, name := range []string{"plain", "a space", "caf\u00e9", "50%", "a%20b", "a#b?c"} {
		t.Run(name, func(t *testing.T) {
			root, file := storedTreeIn(t, name)
			encoded := (&url.URL{Scheme: "file", Path: file}).String()
			lower := "file://" + strings.ReplaceAll(url.PathEscape(file), "%2F", "%2f")
			for _, address := range []string{"file://" + file, encoded, lower} {
				assert.Equal(t, storedText, shownResult(t, root, address))
				assert.Equal(t, storedText, shownResult(t, root, "\n"+address+" \n"))
				for _, more := range []string{"see " + address, address + address, address + "\n" + address, strings.TrimPrefix(address, "file://"), "100% " + address} {
					assert.Equal(t, storedResultGone, shownResult(t, root, more), more)
				}
			}
		})
	}
	t.Run("a root that is a link", func(t *testing.T) {
		root, file := storedTreeIn(t, "a space")
		at := filepath.Join(t.TempDir(), "l k")
		require.NoError(t, os.Symlink(root, at))
		for _, path := range []string{file, strings.Replace(file, root, at, 1)} {
			address := (&url.URL{Scheme: "file", Path: path}).String()
			assert.Equal(t, storedText, shownResult(t, at, address))
			assert.Equal(t, storedResultGone, shownResult(t, at, "see "+address))
		}
	})
}

// What is at a checked path can change before it is opened.
func TestAgyGuard_StoredResultSwapped(t *testing.T) {
	root, file := storedTree(t)
	g := newToolGuard(true, root, func() {})
	got, ok := g.readStored(file)
	require.True(t, ok)
	require.Equal(t, storedText, got)

	_, foreign := storedTree(t)
	step := filepath.Dir(file)
	require.NoError(t, os.Rename(step, step+"0"))
	require.NoError(t, os.Symlink(filepath.Dir(foreign), step))
	_, ok = g.readStored(file)
	assert.False(t, ok, "a step folder that leads out")

	require.NoError(t, os.Remove(step))
	require.NoError(t, os.Mkdir(step, 0o700))
	require.NoError(t, syscall.Mkfifo(file, 0o600))
	_, ok = g.readStored(file)
	assert.False(t, ok, "a pipe")
}

// storedTurn is a turn whose tool result agy stored: the call, the read of the
// file at the path as messages has it, the answer.
func storedTurn(rest string, read func(input string) []string) string {
	ended := update(fmt.Sprintf(`"sessionUpdate":"tool_call_update","status":"completed","toolCallId":"t","content":[{"type":"content","content":{"type":"text","text":%q}}]`,
		"file://"+dataMark+rest))
	return play(toolCall("tool_call", "in_progress", "t", mcpTool, ownInput), ended,
		strings.Join(read(`{"Path":"`+dataMark+rest+`","StartLine":1,"EndLine":800}`), ","), says("Done."), used(10, 5), endsWith("end_turn"))
}

// agy reads a stored result before or after it tells of the read, or without a
// question at all. The turn goes on, and the reader sees the call alone, with
// the text and no path of the owner's.
func TestAgyStoredResultTurn(t *testing.T) {
	step := func(status, input string) string { return toolCall("tool_call", status, "r", readTool, input) }
	done := func(input string) string { return toolCall("tool_call_update", "completed", "r", readTool, input) }
	reads := map[string]func(input string) []string{
		"asked first": func(in string) []string { return []string{asks("r", readTool, in), step("in_progress", in), done(in)} },
		"step first":  func(in string) []string { return []string{step("in_progress", in), asks("r", readTool, in), done(in)} },
		"unasked":     func(in string) []string { return []string{step("completed", in)} },
	}
	clients := map[string]func(*testing.T) (*Client, *fakeAgy){
		"chat": func(t *testing.T) (*Client, *fakeAgy) { f := newFakeAgy(t); return chat(t, f), f },
		"folder": func(t *testing.T) (*Client, *fakeAgy) {
			f := newFolderFake(t, serverLives)
			return folderChat(t, f), f
		},
	}
	for name, read := range reads {
		for kind, build := range clients {
			t.Run(name+"/"+kind, func(t *testing.T) {
				c, f := build(t)
				a := ask(t, c, storedTurn(storedAt, read), "")
				require.NoError(t, a.err, logredact.Full(a.err))
				assert.Equal(t, "Done.", strings.TrimSpace(a.text))
				require.Len(t, a.tools, 2, "the read is no step of the answer")
				assert.Equal(t, "mcp__watchtower__search", a.tools[1].Name)
				assert.Equal(t, storedText, a.tools[1].Result)
				want := 1
				if name == "unasked" {
					want = 0
				}
				assert.Equal(t, want, strings.Count(strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`))

				text, _, err := c.QuerySync(ctxFor(t), "", storedTurn(storedAt, read), "")
				require.NoError(t, err, logredact.Full(err))
				assert.Equal(t, "Done.", text)
			})
		}
	}
}

// A stored result that is gone is told without its path, and is no failure; a
// read of it still ends the run.
func TestAgyStoredResultGone(t *testing.T) {
	gone := strings.Replace(storedAt, "/4/", "/9/", 1)
	f := newFakeAgy(t)
	a := ask(t, chat(t, f), storedTurn(gone, func(string) []string { return []string{says("Well. ")} }), "")
	require.NoError(t, a.err, logredact.Full(a.err))
	require.Len(t, a.tools, 2)
	assert.Equal(t, storedResultGone, a.tools[1].Result)

	f = newFakeAgy(t)
	a = ask(t, chat(t, f), storedTurn(gone, func(in string) []string { return []string{asks("r", readTool, in)} }), "")
	assert.Equal(t, providers.Capability, failureOf(t, a.err).Category)
	assert.NotContains(t, strings.Join(f.lines(t, "got"), "\n"), `"optionId":"allow"`)
	f.assertGone(t)
}

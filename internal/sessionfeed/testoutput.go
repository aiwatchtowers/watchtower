package sessionfeed

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	testTranscriptMax = 32 << 20  // of one transcript, its end
	testFilesMax      = 400       // transcripts of one read, the newest
	testReadMax       = 512 << 20 // of them together
	testResultMax     = 64 << 10  // of one command's output, its end
)

// testRunRe matches a shell command that runs a test runner: the runner
// starts a command of its own, after assignments, time or timeout.
var testRunRe = regexp.MustCompile(`(?m)(?:^|[;&|({])\s*(?:(?:[A-Za-z_]\w*=(?:'[^']*'|"[^"]*"|\S*)|env|time|command|npx|timeout\s+\S+)\s+)*` +
	`(?:go\s+test|swift\s+test|cargo\s+(?:nextest|test)|(?:python3?\s+-m\s+)?pytest|python3?\s+-m\s+unittest|jest|vitest|` +
	`(?:npm|pnpm|yarn|bun)\s+(?:run\s+)?test[\w:-]*|make\s+(?:[^\s;&|]+\s+)*?[\w-]*test[\w-]*|xcodebuild\s[^\n;&|]*\btest|` +
	`(?:\./)?(?:gradlew|gradle|mvn)\s+[^\n;&|]*test|dotnet\s+test|rspec|phpunit)(?:\s|$|[;&|)])`)

// TestRun is one command that ran a test runner.
type TestRun struct {
	At time.Time // when it started
	// Dir is the directory its runner worked in; "" when the transcript does
	// not tell (a cd to a variable, two runners in two places).
	Dir     string
	Command string // whole, redacted
	Output  string // redacted, its end
}

// TreeEdit is one change of the files on disk an agent made: a file, or the
// directory of a command that writes the tree around it.
type TreeEdit struct {
	At   time.Time
	Path string
}

// TestEvidence is what the transcripts show of the test runs, oldest first,
// and of the edits a run may be older than.
type TestEvidence struct {
	Runs  []TestRun
	Edits []TreeEdit
	// Unread is the latest moment a limit left something out of: an edit
	// before it may be missing. Zero = everything was read.
	Unread time.Time
}

// TestOutput reads the test runners the conversations ran and the edits they
// made, their subagents' included. The runs are the newest ones, limit bytes
// together. A command that sent its output elsewhere shows none of it. redact
// sees each command and output whole, before either is cut.
//
// An edit is a file tool's call, a patch, or a shell command that plainly
// writes the tree (readShell). One that hides in a script file, a build step
// or a variable is not seen: a run before it looks current.
func TestOutput(ctx context.Context, convs []Conversation, redact func(string) string, limit int) (TestEvidence, error) {
	files, err := testFiles(convs)
	if err != nil {
		return TestEvidence{}, err
	}
	c := testReader{redact: redact}
	unread := func(at time.Time) {
		if at.After(c.ev.Unread) {
			c.ev.Unread = at
		}
	}
	total := 0
	for i, f := range files {
		if ctx.Err() != nil {
			return TestEvidence{}, ctx.Err()
		}
		if i >= testFilesMax || total >= testReadMax {
			unread(f.mod) // the newest of those left out
			break
		}
		buf, cut, err := readTailCut(f.path, testTranscriptMax)
		if err != nil {
			return TestEvidence{}, err // it may hold the edit that makes a run stale
		}
		total += len(buf)
		if cut {
			unread(firstStamp(buf, f.mod))
		}
		c.open = map[string]testCall{}
		if f.codex {
			c.codex(buf)
		} else {
			c.claude(buf)
		}
		for _, call := range c.open { // no result: cut short, or still running
			c.edit(call.at, call.before...)
			c.edit(call.at, call.after...)
		}
	}
	slices.SortStableFunc(c.ev.Runs, func(a, b TestRun) int { return a.At.Compare(b.At) })
	size, first := 0, len(c.ev.Runs)
	for first > 0 {
		r := c.ev.Runs[first-1]
		if size += len(r.Command) + len(r.Output); size > limit {
			break
		}
		first--
	}
	c.ev.Runs = c.ev.Runs[first:]
	return c.ev, nil
}

type testFile struct {
	path  string
	codex bool
	mod   time.Time
}

// testFiles are the conversations' transcripts and their subagents', the
// newest first. A subagent's symlink is never read.
func testFiles(convs []Conversation) ([]testFile, error) {
	var out []testFile
	for _, c := range convs {
		fi, err := os.Stat(c.Path)
		switch {
		case err == nil:
			out = append(out, testFile{path: c.Path, codex: c.Codex, mod: fi.ModTime()})
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		}
		if c.Codex {
			continue
		}
		dir := filepath.Join(strings.TrimSuffix(c.Path, ".jsonl"), "subagents")
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			continue
		}
		subs, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
		for _, f := range subs {
			if fi, err := os.Lstat(f); err == nil && fi.Mode().IsRegular() {
				out = append(out, testFile{path: f, mod: fi.ModTime()})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b testFile) int { return b.mod.Compare(a.mod) })
	return out, nil
}

// firstStamp is the time of buf's first line that has one, else def.
func firstStamp(buf []byte, def time.Time) time.Time {
	for line := range bytes.Lines(buf) {
		var r struct {
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(line, &r) == nil && !r.Timestamp.IsZero() {
			return r.Timestamp
		}
	}
	return def
}

// testCall is a tool call that waits for its result.
type testCall struct {
	at       time.Time
	command  string
	fileTool bool
	shellFacts
}

type testReader struct {
	redact func(string) string
	ev     TestEvidence
	open   map[string]testCall
}

// notCodeRe matches the files whose change ages no test run.
var notCodeRe = regexp.MustCompile(`(?i)\.(?:md|log|diff|patch)$`)

func (c *testReader) edit(at time.Time, paths ...string) {
	for _, p := range paths {
		if p != "" && !notCodeRe.MatchString(p) {
			c.ev.Edits = append(c.ev.Edits, TreeEdit{At: at, Path: p})
		}
	}
}

// result closes a call. An edit counts from the moment it was surely there;
// one in front of the runner, in the runner's own command, from the run's
// start.
func (c *testReader) result(id, stamp, output string, failed bool) {
	call, ok := c.open[id]
	if !ok {
		return
	}
	delete(c.open, id)
	if call.fileTool && failed {
		return // nothing was written
	}
	end, _ := time.Parse(time.RFC3339Nano, stamp)
	c.edit(end, call.after...)
	if !call.runs {
		c.edit(end, call.before...)
		return
	}
	c.edit(call.at, call.before...)
	output = strings.ToValidUTF8(strings.TrimSpace(c.redact(output)), "")
	if len(output) > testResultMax {
		output = string(dropPartialHead([]byte(output[len(output)-testResultMax:]), true))
	}
	c.ev.Runs = append(c.ev.Runs, TestRun{At: call.at, Dir: call.dir, Command: c.redact(call.command), Output: output})
}

func (c *testReader) claude(buf []byte) {
	for line := range bytes.Lines(buf) {
		var r record
		var blocks []block
		if json.Unmarshal(line, &r) != nil || json.Unmarshal(r.Message.Content, &blocks) != nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
		for _, b := range blocks {
			switch {
			case r.Type == "user" && b.Type == "tool_result":
				c.result(b.ToolUseID, r.Timestamp, resultText(b.Content), b.IsError)
			case r.Type == "assistant" && b.Type == "tool_use":
				var in struct {
					Command  string `json:"command"`
					FilePath string `json:"file_path"`
					Notebook string `json:"notebook_path"`
				}
				if json.Unmarshal(b.Input, &in) != nil {
					continue
				}
				switch b.Name {
				case "Bash":
					c.open[b.ID] = testCall{at: at, command: in.Command, shellFacts: readShell(in.Command, r.Cwd)}
				case "Edit", "Write", "MultiEdit", "NotebookEdit":
					path := under(r.Cwd, cmp.Or(in.FilePath, in.Notebook))
					c.open[b.ID] = testCall{at: at, fileTool: true, shellFacts: shellFacts{after: []string{path}}}
				}
			}
		}
	}
}

func (c *testReader) codex(buf []byte) {
	cwd := ""
	for line := range bytes.Lines(buf) {
		var l codexLine
		var p struct {
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			Cwd       string          `json:"cwd"`
			Arguments string          `json:"arguments"`
			Input     string          `json:"input"`
			CallID    string          `json:"call_id"`
			Output    json.RawMessage `json:"output"`
		}
		if json.Unmarshal(line, &l) != nil || json.Unmarshal(l.Payload, &p) != nil {
			continue
		}
		if l.Type == "session_meta" || l.Type == "turn_context" {
			cwd = cmp.Or(p.Cwd, cwd)
			continue
		}
		if l.Type != "response_item" {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
		call := testCall{at: at}
		switch p.Type {
		case "function_call":
			var args struct {
				Workdir string `json:"workdir"`
			}
			_ = json.Unmarshal([]byte(p.Arguments), &args)
			call.command = codexCommand(p.Arguments)
			dir := under(cwd, args.Workdir)
			call.shellFacts = readShell(call.command, dir)
			if !call.patched {
				call.after = append(call.after, patchFiles(p.Arguments, dir)...)
			}
		case "custom_tool_call":
			if p.Name == "apply_patch" {
				call.after = patchFiles(p.Input, cwd)
			} else {
				call.command, call.shellFacts = readScript(p.Input, cwd)
			}
		case "function_call_output", "custom_tool_call_output":
			c.result(p.CallID, l.Timestamp, codexRunOutput(p.Output), false)
			continue
		default:
			continue
		}
		c.open[p.CallID] = call
	}
}

// patchFileRe finds the files of a patch, in its plain text or inside a
// string literal.
var patchFileRe = regexp.MustCompile(`\*\*\* (?:(?:Update|Add|Delete) File|Move to): ([^\n"'\\` + "`" + `]+)`)

func patchFiles(text, dir string) []string {
	var out []string
	for _, m := range patchFileRe.FindAllStringSubmatch(text, -1) {
		out = append(out, under(dir, strings.TrimSpace(m[1])))
	}
	return out
}

// A command and a workdir in a script; the group is empty when the value is
// not a literal.
var (
	scriptCmdRe = regexp.MustCompile(`\bcmd\b["']?(?:\s*:\s*("(?:[^"\\]|\\.)*"|` + "`(?:[^`\\\\]|\\\\[\\s\\S])*`" + `))?`)
	scriptDirRe = regexp.MustCompile(`\bworkdir\b["']?(?:\s*:\s*("(?:[^"\\]|\\.)*"))?`)
)

// readScript reads the shell commands in a custom tool call's JS source. They
// share one output, so they are one run. Which command names which workdir is
// not read: unless all of them work in one place, the run has no directory
// and an edit counts in each place.
func readScript(src, cwd string) (string, shellFacts) {
	var cmds []string
	calls := scriptCmdRe.FindAllStringSubmatch(src, -1)
	for _, m := range calls {
		var cmd string
		if strings.HasPrefix(m[1], "`") {
			cmd = templateEscapes.Replace(m[1][1 : len(m[1])-1])
		} else if json.Unmarshal([]byte(m[1]), &cmd) != nil {
			continue
		}
		cmds = append(cmds, cmd)
	}
	named := scriptDirRe.FindAllStringSubmatch(src, -1)
	patchTool := strings.Contains(src, "apply_patch(")
	var dirs []string
	if len(named) == 0 || len(named) < len(calls) || patchTool {
		dirs = append(dirs, cwd)
	}
	for _, m := range named {
		var dir string
		if json.Unmarshal([]byte(m[1]), &dir) != nil {
			dirs = append(dirs, cwd, "") // not a literal: anywhere
			continue
		}
		dirs = append(dirs, under(cwd, dir))
	}
	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	var all shellFacts
	for _, dir := range dirs {
		var one shellFacts
		for _, cmd := range cmds { // each in a shell of its own
			one.then(readShell(cmd, dir))
		}
		if patchTool || !one.patched {
			one.after = append(one.after, patchFiles(src, dir)...)
		}
		all.runs, all.dir = one.runs, one.dir
		all.before = append(all.before, one.before...)
		all.after = append(all.after, one.after...)
	}
	if len(dirs) > 1 {
		all.dir = ""
	}
	return strings.Join(cmds, "\n"), all
}

// then adds the facts of a command that ran after f's.
func (f *shellFacts) then(g shellFacts) {
	f.patched = f.patched || g.patched
	switch {
	case !f.runs:
		f.before = append(f.before, g.before...)
		f.after, f.runs, f.dir = g.after, g.runs, g.dir
		return
	case g.runs && g.dir != f.dir:
		f.dir = ""
	}
	f.after = append(append(f.after, g.before...), g.after...)
}

var templateEscapes = strings.NewReplacer("\\\\", "\\", "\\`", "`", "\\$", "$", "\\n", "\n")

// codexRunOutput is the text a shell call printed: a string, or text blocks,
// one of which may be the call's result object.
func codexRunOutput(raw json.RawMessage) string {
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		text, _ := codexOutputText(raw)
		blocks = append(blocks[:0], struct {
			Text string `json:"text"`
		}{text})
	}
	var out []string
	for _, b := range blocks {
		var res struct {
			Output string `json:"output"`
		}
		if json.Unmarshal([]byte(b.Text), &res) == nil {
			b.Text = res.Output
		}
		out = append(out, b.Text)
	}
	return strings.Join(out, "\n")
}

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
// writes the tree (readShell). One that hides in a script, a build step or a
// variable is not seen: a run before it looks current.
func TestOutput(ctx context.Context, convs []Conversation, redact func(string) string, limit int) (TestEvidence, error) {
	files, errs := testFiles(convs)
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
			unread(f.mod)
			errs = append(errs, err)
			continue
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
	return c.ev, errors.Join(errs...)
}

type testFile struct {
	path  string
	codex bool
	mod   time.Time
}

// testFiles are the conversations' transcripts and their subagents', the
// newest first. A subagent's symlink is never read.
func testFiles(convs []Conversation) (out []testFile, errs []error) {
	for _, c := range convs {
		fi, err := os.Stat(c.Path)
		switch {
		case err == nil:
			out = append(out, testFile{path: c.Path, codex: c.Codex, mod: fi.ModTime()})
		case !errors.Is(err, fs.ErrNotExist):
			errs = append(errs, err)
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
	return out, errs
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

func (c *testReader) edit(at time.Time, paths ...string) {
	for _, p := range paths {
		if p != "" && !strings.EqualFold(filepath.Ext(p), ".md") { // prose is not code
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
			call.shellFacts = readShell(call.command, under(cwd, args.Workdir))
		case "custom_tool_call":
			call.command, call.shellFacts = readScript(p.Input, cwd)
		case "function_call_output", "custom_tool_call_output":
			c.result(p.CallID, l.Timestamp, codexRunOutput(p.Output), false)
			continue
		default:
			continue
		}
		for _, m := range patchFileRe.FindAllStringSubmatch(p.Arguments+"\n"+p.Input, -1) {
			call.after = append(call.after, under(cwd, strings.TrimSpace(m[1])))
		}
		c.open[p.CallID] = call
	}
}

// patchFileRe finds the files of a patch, in its plain text or inside a
// string literal.
var patchFileRe = regexp.MustCompile(`\*\*\* (?:(?:Update|Add|Delete) File|Move to): ([^\n"'\\` + "`" + `]+)`)

var (
	scriptCmdRe = regexp.MustCompile(`\bcmd["']?\s*:\s*("(?:[^"\\]|\\.)*"|` + "`(?:[^`\\\\]|\\\\[\\s\\S])*`" + `)`)
	scriptDirRe = regexp.MustCompile(`\bworkdir\b["']?(?:\s*:\s*("(?:[^"\\]|\\.)*"))?`)
)

// readScript reads the shell commands in a custom tool call's JS source. They
// share one output, so they are one command.
func readScript(src, cwd string) (string, shellFacts) {
	var cmds []string
	for _, m := range scriptCmdRe.FindAllStringSubmatch(src, -1) {
		var cmd string
		if m[1][0] == '`' {
			cmd = templateEscapes.Replace(m[1][1 : len(m[1])-1])
		} else if json.Unmarshal([]byte(m[1]), &cmd) != nil {
			continue
		}
		cmds = append(cmds, cmd)
	}
	dirs := map[string]bool{}
	for _, m := range scriptDirRe.FindAllStringSubmatch(src, -1) {
		var dir string
		_ = json.Unmarshal([]byte(m[1]), &dir) // not a literal: ""
		if dir != "" {
			dir = under(cwd, dir)
		}
		dirs[dir] = true
	}
	command := strings.Join(cmds, "\n")
	if len(dirs) == 0 {
		return command, readShell(command, cwd)
	}
	var all shellFacts
	for dir := range dirs {
		f := readShell(command, dir)
		all.runs, all.dir = f.runs, f.dir
		all.before = append(all.before, f.before...)
		all.after = append(all.after, f.after...)
	}
	if len(dirs) > 1 {
		all.dir = "" // which command ran where is not told
	}
	return command, all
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

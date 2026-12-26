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
	"strconv"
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
	// Failed: the command did not end cleanly. It ended badly (an error, an
	// exit code, stopped), or its result said it still runs and the transcript
	// shows no clean end since.
	Failed bool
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
	// A PulledFeed's conversation is all unread: its runs are not looked for.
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
	files, pulled, err := testFiles(convs)
	if err != nil {
		return TestEvidence{}, err
	}
	c := testReader{redact: redact}
	unread := func(at time.Time) {
		if at.After(c.ev.Unread) {
			c.ev.Unread = at
		}
	}
	unread(pulled)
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
		c.open, c.live, c.cells, c.runs = map[string]testCall{}, map[string]*openRun{}, map[string][]string{}, nil
		if f.codex {
			c.codex(buf)
		} else {
			c.claude(buf)
		}
		for _, call := range c.open { // no result: cut short, or still running
			c.edit(call.at, call.before...)
			c.edit(call.at, call.after...)
		}
		for _, run := range c.runs {
			c.ev.Runs = append(c.ev.Runs, c.closed(run))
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
// newest first, and the last write of a PulledFeed's conversation (now when it
// has no file), which is not among them. A subagent's symlink is never read.
func testFiles(convs []Conversation) (out []testFile, pulled time.Time, err error) {
	for _, c := range convs {
		if c.Pulled() {
			at := time.Now()
			if fi, err := os.Lstat(c.Path); err == nil {
				at = fi.ModTime()
			}
			if at.After(pulled) {
				pulled = at
			}
			continue
		}
		if err := c.known(); err != nil {
			return nil, pulled, err
		}
		fi, err := os.Stat(c.Path)
		switch {
		case err == nil:
			out = append(out, testFile{path: c.Path, codex: c.Rollout(), mod: fi.ModTime()})
		case !errors.Is(err, fs.ErrNotExist):
			return nil, pulled, err
		}
		if c.Rollout() {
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
	return out, pulled, nil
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
	polls    []string // the keys in live it asks for news
	shellFacts
}

// openRun is a run of the transcript being read: more may come to it.
type openRun struct {
	TestRun
	output []string // raw, a piece of each result
	going  int      // its keys in live: what has not ended
}

type testReader struct {
	redact func(string) string
	ev     TestEvidence
	open   map[string]testCall
	runs   []*openRun
	// live are the parts of runs that still run: a Claude call in the
	// background by its id, a Codex session or script cell.
	live  map[string]*openRun
	cells map[string][]string // a cell that goes on with a poll: what it polls
}

// goesOn notes that the part key of run still runs.
func (c *testReader) goesOn(run *openRun, key string) {
	if c.live[key] != run {
		c.live[key] = run
		run.going++
	}
}

// ended closes the part key of a run; only its first end counts.
func (c *testReader) ended(key string, failed bool) {
	if run := c.live[key]; run != nil {
		delete(c.live, key)
		run.going--
		run.Failed = run.Failed || failed
	}
}

// closed is run as the transcript leaves it. What it printed is put together
// before redact sees it, and cut last.
func (c *testReader) closed(run *openRun) TestRun {
	run.Failed = run.Failed || run.going > 0
	out := strings.ToValidUTF8(strings.TrimSpace(c.redact(strings.Join(run.output, "\n"))), "")
	if len(out) > testResultMax {
		out = string(DropPartialHead([]byte(out[len(out)-testResultMax:]), true))
	}
	run.Output = out
	return run.TestRun
}

// notCodeRe matches the files whose change ages no test run.
var notCodeRe = regexp.MustCompile(`(?i)\.(?:md|log|diff)$`)

func (c *testReader) edit(at time.Time, paths ...string) {
	for _, p := range paths {
		if p != "" && !notCodeRe.MatchString(p) {
			c.ev.Edits = append(c.ev.Edits, TreeEdit{At: at, Path: p})
		}
	}
}

// result closes a call. An edit counts from the moment it was surely there;
// one in front of the runner, in the runner's own command, from the run's
// start. The run it was comes back, nil when it was none.
func (c *testReader) result(id, stamp, output string, failed bool) *openRun {
	call, ok := c.open[id]
	if !ok {
		return nil
	}
	delete(c.open, id)
	if call.fileTool && failed {
		return nil // nothing was written
	}
	end, _ := time.Parse(time.RFC3339Nano, stamp)
	c.edit(end, call.after...)
	if !call.runs {
		c.edit(end, call.before...)
		return nil
	}
	c.edit(call.at, call.before...)
	run := &openRun{TestRun: TestRun{At: call.at, Dir: call.dir, Command: c.redact(call.command), Failed: failed}, output: []string{output}}
	c.runs = append(c.runs, run)
	return run
}

// noticeLead starts the text Claude Code may put in front of a notice.
const noticeLead = "[SYSTEM NOTIFICATION"

// notices closes the background commands a user record's content says ended:
// cleanly only with the exit code 0.
func (c *testReader) notices(content json.RawMessage) {
	msg, _, _ := decodeUserContent(content)
	for _, text := range msg.texts {
		i := strings.Index(text, taskOpen)
		if i < 0 || strings.TrimSpace(text[:i]) != "" && !strings.HasPrefix(text, noticeLead) {
			continue
		}
		kids, _ := parseTaskChildren(text[i:])
		if t := taskRef(taskFields(kids)); t != nil && t.Status != "" {
			c.ended(t.ToolUseID, t.Status != "completed" || t.ExitCode == nil || *t.ExitCode != 0)
		}
	}
}

func (c *testReader) claude(buf []byte) {
	for line := range bytes.Lines(buf) {
		var r struct {
			record
			Result json.RawMessage `json:"toolUseResult"`
		}
		var blocks []block
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		switch r.Type {
		case "user":
			c.notices(r.Message.Content)
		case "attachment":
			var att struct {
				Prompt json.RawMessage `json:"prompt"`
			}
			if json.Unmarshal(r.Attachment, &att) == nil {
				c.notices(att.Prompt)
			}
		}
		if json.Unmarshal(r.Message.Content, &blocks) != nil {
			continue
		}
		var res struct {
			Interrupted bool   `json:"interrupted"`
			Background  string `json:"backgroundTaskId"`
		}
		_ = json.Unmarshal(r.Result, &res) // a text when the tool failed
		at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
		for _, b := range blocks {
			switch {
			case r.Type == "user" && b.Type == "tool_result":
				run := c.result(b.ToolUseID, r.Timestamp, resultText(b.Content), b.IsError || res.Interrupted)
				if run != nil && res.Background != "" {
					c.goesOn(run, b.ToolUseID)
				}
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
		var l RolloutLine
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
				Workdir string      `json:"workdir"`
				Session json.Number `json:"session_id"`
				Cell    string      `json:"cell_id"`
			}
			_ = json.Unmarshal([]byte(p.Arguments), &args)
			call.command = codexCommand(p.Arguments)
			switch p.Name {
			case "write_stdin":
				call.polls = []string{sessionKey + args.Session.String()}
			case "wait":
				if call.polls = c.cells[cellKey+args.Cell]; call.polls == nil {
					call.polls = []string{cellKey + args.Cell}
				}
			}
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
				if strings.Contains(p.Input, "write_stdin") {
					for _, m := range sessionRe.FindAllStringSubmatch(p.Input, -1) {
						if key := sessionKey + m[1]; !slices.Contains(call.polls, key) {
							call.polls = append(call.polls, key)
						}
					}
				}
			}
		case "function_call_output", "custom_tool_call_output":
			c.codexResult(p.CallID, l.Timestamp, readCodexResult(p.Output))
			continue
		default:
			continue
		}
		c.open[p.CallID] = call
	}
}

// codexResult closes a call: a run of its own, or news of one that still runs.
func (c *testReader) codexResult(id, stamp string, res codexResult) {
	all := c.open[id].polls
	run := c.result(id, stamp, res.output, res.failed)
	if len(all) > 1 || len(all) == 1 && run != nil {
		c.mixedResult(all, run, res)
		return
	}
	polls := strings.Join(all, "") // the one, or none
	polled := c.live[polls]
	if polled != nil {
		polled.output = append(polled.output, res.output)
		if !slices.Contains(res.going, polls) && res.ends(polls) {
			c.ended(polls, res.failed)
		}
	}
	for _, key := range res.going {
		delete(c.cells, key)
		switch {
		case key == polls:
		case run != nil:
			c.goesOn(run, key)
		case polls == "":
			delete(c.live, key) // another command has the id now
		case polled != nil && strings.HasPrefix(polls, cellKey) && c.live[key] == nil:
			c.goesOn(polled, key)
		case polled != nil && strings.HasPrefix(key, cellKey):
			c.cells[key] = all
		}
	}
}

// mixedResult reads a result that is about more than one run: the script
// polled several sessions, or polled and started a runner (run). Which text
// and which end is whose is not told, so it proves nothing for any of them:
// its text goes to no run and it ends none cleanly, but a bad end in it is the
// end of each. A later result about one of them alone counts as usual.
func (c *testReader) mixedResult(polls []string, run *openRun, res codexResult) {
	started := run != nil
	if started {
		run.output = nil
	}
	cell := "" // the runner's, when the script went on as one
	for _, key := range polls {
		polled := c.live[key]
		if polled == nil {
			continue
		}
		polled.Failed = polled.Failed || res.failed && res.ends(key)
		if strings.HasPrefix(key, cellKey) {
			cell, run = key, polled
		}
	}
	for _, key := range res.going {
		if slices.Contains(polls, key) {
			continue
		}
		if strings.HasPrefix(key, cellKey) { // the same script: still mixed
			delete(c.live, key)
			c.cells[key] = append(slices.Clone(polls), key)
		}
		if run != nil && c.live[key] == nil {
			c.goesOn(run, key)
		}
	}
	switch {
	case started && run.going == 0:
		run.Failed = true // no later result can be about it
	case cell != "" && run.going > 1 && res.scriptEnded:
		c.ended(cell, false) // its session's end decides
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
	patchToolRe = regexp.MustCompile(`\bapply_patch\s*\(`)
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
	patchTool := patchToolRe.MatchString(src)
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

// The keys of what still runs, in front of its id.
const (
	sessionKey = "session "
	cellKey    = "cell "
)

var (
	sessionRe = regexp.MustCompile(`\bsession_id["']?\s*:\s*(\d+)`)
	// codexHeadRe matches the lines a tool puts in front of what was printed.
	codexHeadRe = regexp.MustCompile(`\A(?:(?:Chunk ID|Wall time|Exit code|Process (?:exited|running)|Script (?:completed|failed|terminated|running)|Original token count|Total output lines|Warning: truncated output|command timed out|aborted by user)[^\n]*(?:\n|\z))*`)
	codexExitRe = regexp.MustCompile(`(?m)^(?:Exit code:|Process exited with code) (-?\d+)`)
	codexGoesRe = regexp.MustCompile(`(?m)^(?:Process running with (session) ID|Script running with (cell) ID) (\S+)`)
	scriptEndRe = regexp.MustCompile(`(?m)^Script (?:completed|failed|terminated)`)
	codexStopRe = regexp.MustCompile(`(?m)^(?:Script (?:failed|terminated)|command timed out|aborted by user)`)
	// cutObjectRe matches a result object that was cut inside its output.
	cutObjectRe = regexp.MustCompile(`\A(?:Warning: truncated output[^\n]*\n(?:Total output lines[^\n]*\n)?\s*)?(\{"chunk_id":"\w*"(?:,"\w+":-?[\d.]+)+),"output":"`)
)

// codexResult is what a call's result says.
type codexResult struct {
	output      string
	going       []string // the keys of what still runs
	exited      bool     // an exit code stands in it
	scriptEnded bool
	failed      bool
}

func (r *codexResult) exit(code int) {
	r.exited = true
	r.failed = r.failed || code != 0
}

// ends tells whether what key names has ended, when nothing says it goes on.
// A session has only if an exit code says so: the end of the script that
// polled it is none of it.
func (r *codexResult) ends(key string) bool {
	return r.exited || r.scriptEnded && strings.HasPrefix(key, cellKey)
}

// readCodexResult reads a string, or text blocks: the tool's header, then what
// its script printed, a command's result object among it. A status is read
// from the header and the objects, never from what a command printed.
func readCodexResult(raw json.RawMessage) codexResult {
	type textBlock struct {
		Text string `json:"text"`
	}
	var blocks []textBlock
	var r codexResult
	if json.Unmarshal(raw, &blocks) != nil {
		text, failed := codexOutputText(raw)
		blocks, r.failed = []textBlock{{text}}, failed
	}
	var out []string
	for i, b := range blocks {
		if texts, ok := r.object([]byte(b.Text)); ok {
			out = append(out, texts...)
			continue
		}
		out = append(out, b.Text)
		if m := cutObjectRe.FindStringSubmatch(b.Text); m != nil {
			r.object([]byte(m[1] + "}"))
		} else if i == 0 {
			r.head(codexHeadRe.FindString(b.Text))
		}
	}
	r.output = strings.Join(out, "\n")
	return r
}

func (r *codexResult) head(head string) {
	if m := codexExitRe.FindStringSubmatch(head); m != nil {
		code, err := strconv.Atoi(m[1])
		if err != nil {
			code = -1
		}
		r.exit(code)
	}
	if m := codexGoesRe.FindStringSubmatch(head); m != nil {
		r.going = append(r.going, m[1]+m[2]+" "+m[3])
	}
	r.scriptEnded = scriptEndRe.MatchString(head)
	r.failed = r.failed || codexStopRe.MatchString(head)
}

// object reads a command's result object, or a list with some in it, and
// returns what the commands printed; false when raw is neither.
func (r *codexResult) object(raw json.RawMessage) ([]string, bool) {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) == nil {
		var out []string
		found := false
		for _, e := range list {
			texts, ok := r.object(e)
			out, found = append(out, texts...), found || ok
		}
		return out, found
	}
	var o struct {
		Output   *string     `json:"output"`
		Session  json.Number `json:"session_id"`
		ExitCode *int        `json:"exit_code"`
		Metadata struct {
			ExitCode *int `json:"exit_code"`
		} `json:"metadata"`
		Value json.RawMessage `json:"value"` // of a settled promise
	}
	if json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	if o.Value != nil {
		return r.object(o.Value)
	}
	code := cmp.Or(o.ExitCode, o.Metadata.ExitCode)
	switch {
	case code != nil:
		r.exit(*code)
	case o.Session != "":
		r.going = append(r.going, sessionKey+o.Session.String())
	case o.Output == nil:
		return nil, false
	}
	if o.Output == nil {
		return nil, true
	}
	return []string{*o.Output}, true
}

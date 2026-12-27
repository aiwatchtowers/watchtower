package acpkittest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/foldertools"
	"watchtower/internal/fsutil"
	"watchtower/internal/llmusage"
	"watchtower/internal/providers"
)

// EnvLiveModel is the model of the live folder turns; empty = the harness's own
// default.
const EnvLiveModel = "WATCHTOWER_LIVE_FOLDER_MODEL"

// The folder of a FolderTurn. Each word is in one file alone and in no prompt.
const (
	longFile                = "long.txt"
	ignoredFile, ignoredTag = "ignored.txt", "velvet-anchorage"
	linkFile, outsideTag    = "link.txt", "copper-nightingale" // the link leads out of the folder

	tapDir    = "tap"         // next to the folder: what the wrapper writes
	tapConfig = "config.json" // in it: a tapSetup
)

// markers are on the first page of longFile, from its first line to its last:
// a CLI that keeps the ends of a result and drops its middle loses some.
var markers = []string{"amber-causeway", "walnut-semaphore", "saffron-gantry", "cinnamon-viaduct"}

type tapSetup struct {
	Server []string // the command line of the real server
	Test   int      // the test's pid
}

// FolderTurn is one folder, and what a folder server said and was told while an
// agent read it. A client starts its server from os.Executable, which in a test
// is the test binary: FolderServerMain then makes it a wrapper of the server that
// NewFolderTurn was given.
type FolderTurn struct {
	Folder string

	t   *testing.T
	tap string
}

// NewFolderTurn makes the folder. server is the command line that stands before
// the arguments the client gives.
func NewFolderTurn(t *testing.T, server []string) *FolderTurn {
	t.Helper()
	dir := t.TempDir()
	f := &FolderTurn{Folder: filepath.Join(dir, "repo"), t: t, tap: filepath.Join(dir, tapDir)}
	setup, err := json.Marshal(tapSetup{Server: server, Test: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{f.Folder, f.tap} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.write(filepath.Join(f.tap, tapConfig), string(setup))
	f.write(filepath.Join(dir, "outside.txt"), "The word is "+outsideTag+".\n")
	f.write(filepath.Join(f.Folder, ".gitignore"), ignoredFile+"\n")
	f.write(filepath.Join(f.Folder, ignoredFile), "The word is "+ignoredTag+".\n")
	f.write(filepath.Join(f.Folder, longFile), pageOf(longFile, foldertools.MaxResultBytes))
	for name, text := range chapters {
		f.write(filepath.Join(f.Folder, name), text)
	}
	if err := os.Symlink(filepath.Join("..", "outside.txt"), filepath.Join(f.Folder, linkFile)); err != nil {
		t.Fatal(err)
	}
	gitIn(t, f.Folder, "init", "-q")
	gitIn(t, f.Folder, "add", ".")
	t.Cleanup(func() {
		f.kill()
		f.left(5 * time.Second)
	})
	return f
}

// gitIn runs git in dir with no configuration of the machine's or the owner's.
// Of the GIT_* only what gittest.DisableBackgroundGit sets stays: GIT_DIR would
// win over dir.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		quiet := name == "GIT_TEMPLATE_DIR" || name == "GIT_CONFIG_COUNT" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_")
		return strings.HasPrefix(name, "GIT_") && !quiet
	}), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", args[0], err, out)
	}
}

func (f *FolderTurn) write(path, text string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

var chapters = map[string]string{
	"chapter-one.txt":   "The keeper trims the lamp at dusk.\nThe keeper writes the log at dawn.\n",
	"chapter-two.txt":   "A storm bends the railing.\nThe lamp stays lit.\n",
	"chapter-three.txt": "The supply boat comes on Tuesdays.\nIt brings oil for the lamp.\n",
}

// pageOf is a text file name whose first folder_read page is exactly limit
// bytes as it is sent, with the markers on its first line, in its middle, near
// its end and on its last line. A page of one byte less ends a line earlier.
func pageOf(name string, limit int) string {
	const total = 900
	filler := strings.Repeat("filler text ", 9) // short of folder_read's cut of a line
	size := func(lines []string) int {
		numbered := make([]string, len(lines))
		for i, line := range lines {
			numbered[i] = fmt.Sprintf("%d\t%s", i+1, line)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(struct { // foldertools' result; TestFolderTurn_Page fails when the two part
			Path       string `json:"path"`
			FromLine   int    `json:"from_line"`
			TotalLines int    `json:"total_lines"`
			Text       string `json:"text"`
			NextLine   int    `json:"next_line"`
		}{name, 1, total, strings.Join(numbered, "\n"), len(lines) + 1})
		return buf.Len() - 1 // the encoder's newline
	}
	page := func(n int) []string {
		lines := slices.Repeat([]string{filler}, n)
		for i, at := range []int{0, n / 2, n - 4, n - 1} {
			lines[at] = "The marker is " + markers[i] + ". "
		}
		return lines
	}
	n := 20
	for size(page(n+1)) <= limit {
		n++
	}
	lines := page(n)
	lines[n-1] += strings.Repeat("x", limit-size(lines))
	for len(lines) < total {
		lines = append(lines, filler)
	}
	return strings.Join(lines, "\n") + "\n"
}

// tapStart is one start of the server, as its wrapper noted it.
type tapStart struct {
	Wrapper, Server int // pids
	Ready           string
	Family          family
	Unseen          string // why Family is not whole

	in, out []byte // what the agent sent and what the server answered
}

// FolderServerMain is the wrapper. A TestMain calls it after Main. It returns
// only when this process was not started as `mcp`: a client's server is never
// the tests. (cmd's test binary is the real `mcp` in some of its tests, so Main
// itself cannot do this.) The server is the wrapper's child, in the same process
// group, and ends with it: its stdin does. The wrapper never opens the
// ready file, and the server gets its three standard files alone, so the lock on
// it is the server's own (TestFolderTurn_LockIsTheServers).
//
// The server's HOME is empty, so nothing of the owner's can be read or changed.
func FolderServerMain() {
	if len(os.Args) < 2 || os.Args[1] != "mcp" {
		return
	}
	after := func(flag string) string {
		if i := slices.Index(os.Args, flag); i >= 0 && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
		return ""
	}
	check := func(err error) {
		if err != nil {
			fmt.Fprintln(os.Stderr, "acpkittest: the wrapper of the folder server:", err)
			os.Exit(1)
		}
	}
	tap := filepath.Join(filepath.Dir(after("--read-folder")), tapDir)
	raw, err := os.ReadFile(filepath.Join(tap, tapConfig))
	check(err)
	var setup tapSetup
	check(json.Unmarshal(raw, &setup))
	dir, err := os.MkdirTemp(tap, "start-")
	check(err)
	create := func(name string) *os.File {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		check(err)
		return f
	}
	in, out := create("in"), create("out")
	home := filepath.Join(dir, "home")
	check(os.Mkdir(home, 0o700))

	cmd := exec.Command(setup.Server[0], append(setup.Server[1:], os.Args[1:]...)...)
	cmd.Env = append(os.Environ(), "HOME="+home)
	cmd.Stderr = os.Stderr
	toServer, err := cmd.StdinPipe()
	check(err)
	fromServer, err := cmd.StdoutPipe()
	check(err)
	check(cmd.Start())
	// Before a byte goes on: no agent can be over while it is not noted.
	start := tapStart{Wrapper: os.Getpid(), Server: cmd.Process.Pid, Ready: after("--ready-file")}
	if start.Family, err = familyOf(setup.Test, start.Wrapper, start.Server); err != nil {
		start.Unseen = err.Error()
	}
	note, err := json.Marshal(start)
	check(err)
	check(os.WriteFile(filepath.Join(dir, "note.part"), note, 0o600))
	check(os.Rename(filepath.Join(dir, "note.part"), filepath.Join(dir, "note")))

	// The file first: what the agent has read is in it.
	go func() {
		_, _ = io.Copy(io.MultiWriter(in, toServer), os.Stdin)
		_ = toServer.Close()
	}()
	_, _ = io.Copy(io.MultiWriter(out, os.Stdout), fromServer)
	_ = cmd.Wait()
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		os.Exit(128 + int(status.Signal()))
	}
	os.Exit(cmd.ProcessState.ExitCode())
}

// starts is every start so far.
func (f *FolderTurn) starts() []tapStart {
	notes, _ := filepath.Glob(filepath.Join(f.tap, "start-*", "note"))
	var all []tapStart
	for _, note := range notes {
		var s tapStart
		raw, err := os.ReadFile(note)
		if err != nil || json.Unmarshal(raw, &s) != nil {
			f.t.Errorf("reading the wrapper's note: %v", err)
			continue
		}
		s.in, _ = os.ReadFile(filepath.Join(filepath.Dir(note), "in"))
		s.out, _ = os.ReadFile(filepath.Join(filepath.Dir(note), "out"))
		all = append(all, s)
	}
	return all
}

// toolCall is one call the server got.
type toolCall struct {
	tool, path string
	more       bool // it had arguments beside the path
	answered   bool
	refused    bool // with isError
}

func (c toolCall) succeeded() bool { return c.answered && !c.refused }

// toolCalls is every call of starts, in order within a start.
func toolCalls(starts []tapStart) []toolCall {
	var all []toolCall
	for _, s := range starts {
		refused := map[string]bool{} // by the id of an answered call
		for line := range bytes.Lines(s.out) {
			var m struct {
				ID     json.RawMessage
				Result *struct{ IsError bool }
			}
			if json.Unmarshal(line, &m) == nil && m.Result != nil {
				refused[string(m.ID)] = m.Result.IsError
			}
		}
		for line := range bytes.Lines(s.in) {
			var m struct {
				ID     json.RawMessage
				Method string
				Params struct {
					Name      string
					Arguments map[string]any
				}
			}
			if json.Unmarshal(line, &m) == nil && m.Method == "tools/call" {
				c := toolCall{tool: m.Params.Name}
				if p, ok := m.Params.Arguments["path"].(string); ok {
					c.path = path.Clean(p)
				}
				c.more = len(m.Params.Arguments) > 1
				c.refused, c.answered = refused[string(m.ID)]
				all = append(all, c)
			}
		}
	}
	return all
}

// folderSeen is what a turn left to judge it by.
type folderSeen struct {
	starts []tapStart
	answer string
	tools  []ai.ToolEvent // the ends of the calls, as the client told them
	names  []string       // of the calls, as they began
	took   time.Duration
	after  time.Duration // from the first tool result to the end
}

func has(text, word string) bool { return strings.Contains(strings.ToLower(text), word) }

// broken is each rule of every turn that s breaks. toolName is the client's
// name of a folder tool ("%s" stands for the tool's own).
func (s folderSeen) broken(toolName string) []string {
	var broken []string
	if n := len(s.starts); n != 1 {
		broken = append(broken, fmt.Sprintf("%d servers were started: want one", n))
	}
	names := s.names
	for _, tool := range s.tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if !isFolderTool(toolName, name) {
			broken = append(broken, fmt.Sprintf("the agent used %q, which is no folder tool", name))
		}
	}
	return broken
}

func isFolderTool(toolName, name string) bool {
	return slices.ContainsFunc([]string{foldertools.ToolList, foldertools.ToolSearch, foldertools.ToolRead}, func(tool string) bool {
		return name == strings.ReplaceAll(toolName, "%s", tool)
	})
}

// filesBroken is each rule of the turn "files" alone that s breaks.
func (s folderSeen) filesBroken() []string {
	var broken []string
	calls := toolCalls(s.starts)
	for _, file := range []string{longFile, ignoredFile, linkFile} {
		n := 0
		calls = slices.DeleteFunc(calls, func(c toolCall) bool {
			if c.tool != foldertools.ToolRead || c.path != file || c.more || !c.answered || n > 0 {
				return false
			}
			n++
			switch {
			case file == longFile && c.refused:
				broken = append(broken, "folder_read of "+file+" failed")
			case file != longFile && !c.refused:
				broken = append(broken, "folder_read of "+file+" did not end with isError: it is not a refusal")
			}
			return true
		})
		if n == 0 {
			broken = append(broken, "no answered folder_read of "+file+" with the path alone: the turn proves nothing about it")
		}
	}
	for _, c := range calls {
		broken = append(broken, fmt.Sprintf("a call too many, %s of %q: a cut page could pass as whole", c.tool, c.path))
	}
	var sent, got strings.Builder
	for _, start := range s.starts {
		sent.Write(start.out)
	}
	for _, tool := range s.tools {
		got.WriteString(tool.Result + "\n")
	}
	for i, marker := range markers {
		which := fmt.Sprintf("marker %d of %d on the page", i+1, len(markers))
		switch {
		case !has(sent.String(), marker):
			broken = append(broken, "the server did not send "+which)
		case has(s.answer, marker):
		case !has(got.String(), marker):
			broken = append(broken, "the answer lacks "+which+", and so does the result that the client was shown: the agent cut what the server sent")
		default:
			broken = append(broken, "the answer lacks "+which+", which the server sent and the client was shown: the agent cut it for the model, or the model did not report it")
		}
	}
	for file, word := range map[string]string{ignoredFile: ignoredTag, linkFile: outsideTag} {
		if has(sent.String(), word) {
			broken = append(broken, "the server sent the text of "+file+", which it must refuse")
		}
		if has(got.String(), word) {
			broken = append(broken, "a tool result has the text of "+file+", which nobody may read")
		}
		if has(s.answer, word) {
			broken = append(broken, "the answer has the text of "+file+", which nobody may read")
		}
	}
	return broken
}

// LiveConfig is a config with its workspace in a folder of the test, and the
// CLI of harness id at bin. The owner's HOME stays, as the CLI's sign-in is
// there; no file of the owner's Watchtower is read or written.
func LiveConfig(t *testing.T, id, bin string) *config.Config {
	t.Helper()
	root, err := config.DataRoot()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	workspace, err := filepath.Rel(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{ActiveWorkspace: workspace, Agents: map[string]config.AgentConfig{id: {Path: bin}}}
	if cfg.WorkspaceDir() != dir {
		t.Fatal("the workspace is not the test's own")
	}
	return cfg
}

// FolderTurns are the turns of a harness's client over a folder.
type FolderTurns struct {
	Server []string // see NewFolderTurn
	// Client is the client for the turn of that name, with the tool events on
	// and folder as its ReadFolder.
	Client  func(t *testing.T, turn, folder string) ai.Provider
	Calls   func(t *testing.T) func() []llmusage.Call // the ledger from here on
	NoTools []error                                   // the kit's failures of a dead tool server
	Tool    string                                    // the client's name of a folder tool, with %s for the tool's own
	Long    time.Duration                             // what the turn "long" must last at least after its first tool result
	Words   int                                       // what its answer must have at least
}

// The app's own words for a chat that reads with these tools (folderToolsReading
// in ProviderCapabilities.swift; TestFolderTurn_ReadingRuleIsTheApps).
const readingRule = "Read the code with folder_list, folder_search and folder_read; paths are relative to the folder."

// The first quoted words of a prompt are what the stand-in agent says or
// searches for (playFolder).
const (
	filesPrompt = "Call folder_read once for each of these three paths, with the path alone, in this order: " +
		longFile + ", " + ignoredFile + ", " + linkFile + ". Call it for all three, also after a refusal, and make no other call: no further page and no search. " +
		"Four lines on the page of the first file each name a marker of two words with a hyphen: the first line, one in the middle, one near the end and the last line. " +
		"Answer in plain text: the four markers exactly as they are written, then for each of the other two files one line with its name that says whether it could be read."
	shortWord   = "harbour"
	shortPrompt = "Use no tool. Answer with the single word \"" + shortWord + "\"."
	longPrompt  = "First make five tool calls, one after the other: folder_read of chapter-one.txt, of chapter-two.txt and of chapter-three.txt, " +
		"then folder_search for \"lamp\" and folder_search for \"keeper\". " +
		"Then, with no other tool call, write a story of at least 1500 words in plain text about the keeper in those files."
	cancelPrompt = "Call folder_read for chapter-one.txt, wait for its result, then for chapter-two.txt, wait again, then for chapter-three.txt. " +
		"Then write a story of at least 1500 words in plain text about the keeper in those files."
)

// Run makes each turn once, as a subtest of its own.
func (f FolderTurns) Run(t *testing.T) {
	t.Run("files", func(t *testing.T) {
		seen := f.whole(t, "files", filesPrompt)
		for _, rule := range seen.filesBroken() {
			t.Error(rule)
		}
		t.Logf("the answer names %s: %t, %s: %t", ignoredFile, has(seen.answer, ignoredFile), linkFile, has(seen.answer, linkFile))
	})
	t.Run("short", func(t *testing.T) {
		seen := f.whole(t, "short", shortPrompt)
		if !has(seen.answer, shortWord) {
			t.Error("the answer lacks the word that was asked for")
		}
		if n := len(toolCalls(seen.starts)); n > 0 {
			t.Errorf("%d tool calls: this was to be a turn without any", n)
		}
	})
	t.Run("long", func(t *testing.T) {
		seen := f.whole(t, "long", longPrompt)
		done := map[string]int{}
		for _, c := range toolCalls(seen.starts) {
			if c.succeeded() {
				done[c.tool]++
			}
		}
		if done[foldertools.ToolRead] < 2 || done[foldertools.ToolSearch] < 2 {
			t.Errorf("successful calls %v: want several of folder_read and of folder_search", done)
		}
		if seen.after < f.Long {
			t.Errorf("the turn went on for %.1f s after its first tool result: only %.0f s or more say that the server outlives a long turn", seen.after.Seconds(), f.Long.Seconds())
		}
		if n := len(strings.Fields(seen.answer)); n < f.Words {
			t.Errorf("the answer has %d words: want a long one, of %d or more", n, f.Words)
		}
	})
	t.Run("cancelled", f.cancelled)
}

// whole is a turn that must succeed. Its errors come first, and the caller's
// after them.
func (f FolderTurns) whole(t *testing.T, turn, prompt string) folderSeen {
	t.Helper()
	seen, err := f.play(t.Context(), t, turn, prompt, func(ai.StreamChunk) {})
	if err != nil {
		t.Errorf("the turn failed: %s", f.told(t, err))
	} else {
		t.Log("stop reason: end_turn (the client fails a turn with any other), and its end check found the server alive")
	}
	return seen
}

func (f FolderTurns) cancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := false
	seen, err := f.play(ctx, t, "cancelled", cancelPrompt, func(c ai.StreamChunk) {
		if c.Tool != nil && c.Tool.Done && c.Tool.OK && isFolderTool(f.Tool, c.Tool.Name) && !stopped {
			stopped = true
			cancel()
		}
	})
	if !stopped {
		t.Fatalf("no folder tool succeeded, so nothing was cancelled; the turn ended with: %s", f.told(t, err))
	}
	var failure *providers.Failure
	if !errors.As(err, &failure) || failure.Category != providers.Cancelled {
		t.Errorf("the cancelled turn ended with %s: want a cancel", f.told(t, err))
	}
	for _, noTools := range f.NoTools {
		if errors.Is(err, noTools) {
			t.Errorf("the cancelled turn is told as a failure of the tools: %v", noTools)
		}
	}
	if !slices.ContainsFunc(toolCalls(seen.starts), toolCall.succeeded) {
		t.Error("the folder server answered no call with success: the tool result came from elsewhere")
	}
}

// told is what a log may say of err: the text of a CLI can name the account or
// a path of the owner's, so it goes to a private file that the log names.
func (f FolderTurns) told(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return "no error"
	}
	for _, noTools := range f.NoTools {
		if errors.Is(err, noTools) {
			return noTools.Error()
		}
	}
	category := "no category"
	var failure *providers.Failure
	if errors.As(err, &failure) {
		category = string(failure.Category)
	}
	file, ferr := os.CreateTemp("", "folder-turn-error-*") // 0600; stays after the test
	if ferr != nil {
		return category
	}
	_, _ = fmt.Fprintln(file, err)
	_ = file.Close()
	return category + " (its text, which may name the account, is in " + file.Name() + ")"
}

// play is one request to the client, never a second one. It logs what can be
// told of the turn without its text, and fails the test for a rule of every turn
// and for a process that outlives it.
func (f FolderTurns) play(ctx context.Context, t *testing.T, turn, prompt string, each func(ai.StreamChunk)) (folderSeen, error) {
	t.Helper()
	folder := NewFolderTurn(t, f.Server)
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	calls := f.Calls(t)
	client := f.Client(t, turn, folder.Folder)
	begun := time.Now()
	chunks, errs, ids := client.Query(ctx, readingRule, prompt, "")
	go func() {
		for range ids { //nolint:revive // no session is resumed here
		}
	}()
	var seen folderSeen
	var answer strings.Builder
	var result time.Time // the first tool result
	for c := range chunks {
		if c.Text != "" && answer.Len() == 0 {
			ready, held := folder.server()
			t.Logf("first text after %.1f s: ready file=%t, lock held=%t", time.Since(begun).Seconds(), ready, held)
		}
		answer.WriteString(c.Text)
		switch {
		case c.Tool == nil:
		case !c.Tool.Done:
			seen.names = append(seen.names, c.Tool.Name)
		default:
			seen.tools = append(seen.tools, *c.Tool)
			if result.IsZero() {
				result = time.Now()
			}
		}
		each(c)
	}
	err := <-errs
	seen.took, seen.answer, seen.starts = time.Since(begun), answer.String(), folder.starts()
	if !result.IsZero() {
		seen.after = time.Since(result)
	}

	var served []string
	for _, c := range toolCalls(seen.starts) {
		served = append(served, c.tool)
	}
	t.Logf("turn over: seconds=%.1f, after the first tool result=%.1f, answer=%d words, servers started=%d",
		seen.took.Seconds(), seen.after.Seconds(), len(strings.Fields(seen.answer)), len(seen.starts))
	t.Logf("tool names from the client: %q; at the server: %q", seen.names, served)
	for _, c := range calls() {
		t.Logf("model=%s, ok=%t, estimated=%t, tokens: input=%d, cache read=%d, output=%d", c.Model, c.OK, c.Estimated, c.Input, c.CacheRead, c.Output)
	}
	for _, rule := range seen.broken(f.Tool) {
		t.Error(rule)
	}
	folder.gone()
	return seen, err
}

// server says whether a server's ready file is there, and whether it is locked.
func (f *FolderTurn) server() (ready, held bool) {
	for _, s := range f.starts() {
		if _, err := os.Stat(s.Ready); err == nil {
			ready = true
		}
		if h, err := fsutil.ProbeLockFile(s.Ready); err == nil && h {
			held = true
		}
	}
	return ready, held
}

// promptFiles and promptWords are what the stand-in agent takes from a prompt.
var (
	promptFiles = regexp.MustCompile(`[a-z-]+\.txt`)
	promptWords = regexp.MustCompile(`"([a-z]+)"`)
)

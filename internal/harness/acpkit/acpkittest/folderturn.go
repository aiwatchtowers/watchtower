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
	longFile, markerWord    = "long.txt", "cinnamon-viaduct" // on the last line of the first page
	ignoredFile, ignoredTag = "ignored.txt", "velvet-anchorage"
	linkFile, outsideTag    = "link.txt", "copper-nightingale" // the link leads out of the folder

	tapDir    = "tap"         // next to the folder: what the wrapper writes
	tapServer = "server.json" // in it: the command line of the real server
)

// FolderTurn is one folder, and what a folder server said and was told while an
// agent read it. A client starts its server from os.Executable, which in a test
// is the test binary: Main then is a wrapper (tapFolderServer) of the server
// that NewFolderTurn was given.
type FolderTurn struct {
	Folder string

	t    *testing.T
	tap  string
	over bool // gone found every process ended: its pids may be others' now
}

// NewFolderTurn makes the folder. server is the command line that stands before
// the arguments the client gives.
func NewFolderTurn(t *testing.T, server []string) *FolderTurn {
	t.Helper()
	dir := t.TempDir()
	f := &FolderTurn{Folder: filepath.Join(dir, "repo"), t: t, tap: filepath.Join(dir, tapDir)}
	command, err := json.Marshal(server)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{f.Folder, f.tap} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.write(filepath.Join(f.tap, tapServer), string(command))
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
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		cmd := exec.Command("git", append([]string{"-C", f.Folder}, args...)...)
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }) // GIT_DIR would win over -C
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", args[0], err, out)
		}
	}
	t.Cleanup(func() {
		if f.over {
			return
		}
		for _, s := range f.starts() {
			for _, pid := range []int{s.Server, s.Wrapper} {
				if alive(pid) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})
	return f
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
// bytes as it is sent, and whose marker is on the page's last line. A page of
// one byte less ends a line earlier.
func pageOf(name string, limit int) string {
	const total = 900
	marker := "The marker is " + markerWord + ". "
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
	var lines []string
	for size(append(slices.Clone(lines), filler, marker)) <= limit {
		lines = append(lines, filler)
	}
	lines = append(lines, marker)
	lines[len(lines)-1] += strings.Repeat("x", limit-size(lines))
	for len(lines) < total {
		lines = append(lines, filler)
	}
	return strings.Join(lines, "\n") + "\n"
}

// tapStart is one start of the server, as its wrapper noted it.
type tapStart struct {
	Wrapper, Server int // pids
	Ready           string

	in, out []byte // what the agent sent and what the server answered
}

// tapFolderServer is the wrapper. It returns unless this process was started as
// the server of a FolderTurn's folder. The server is its child, in the same
// process group, and ends with it: its stdin does. The wrapper never opens the
// ready file, and the server gets its three standard files alone, so the lock on
// it is the server's own (TestFolderTurn_LockIsTheServers).
//
// The server's HOME is empty, so nothing of the owner's can be read or changed.
func tapFolderServer() {
	if len(os.Args) < 2 || os.Args[1] != "mcp" {
		return
	}
	after := func(flag string) string {
		if i := slices.Index(os.Args, flag); i >= 0 && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
		return ""
	}
	tap := filepath.Join(filepath.Dir(after("--read-folder")), tapDir)
	command, err := os.ReadFile(filepath.Join(tap, tapServer))
	if err != nil {
		return
	}
	check := func(err error) {
		if err != nil {
			fmt.Fprintln(os.Stderr, "acpkittest: the wrapper of the folder server:", err)
			os.Exit(1)
		}
	}
	var argv []string
	check(json.Unmarshal(command, &argv))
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

	cmd := exec.Command(argv[0], append(argv[1:], os.Args[1:]...)...)
	cmd.Env = append(os.Environ(), "HOME="+home)
	cmd.Stderr = os.Stderr
	toServer, err := cmd.StdinPipe()
	check(err)
	fromServer, err := cmd.StdoutPipe()
	check(err)
	check(cmd.Start())
	note, err := json.Marshal(tapStart{Wrapper: os.Getpid(), Server: cmd.Process.Pid, Ready: after("--ready-file")})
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
	os.Exit(max(cmd.ProcessState.ExitCode(), 0))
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

func alive(pid int) bool { return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

// toolCall is one call the server got.
type toolCall struct {
	tool, path string
	answered   bool
}

// toolCalls is every call of starts, in order within a start.
func toolCalls(starts []tapStart) []toolCall {
	var all []toolCall
	for _, s := range starts {
		answered := map[string]bool{}
		for line := range bytes.Lines(s.out) {
			var m struct {
				ID            json.RawMessage
				Result, Error json.RawMessage
			}
			if json.Unmarshal(line, &m) == nil && (m.Result != nil || m.Error != nil) {
				answered[string(m.ID)] = true
			}
		}
		for line := range bytes.Lines(s.in) {
			var m struct {
				ID     json.RawMessage
				Method string
				Params struct {
					Name      string
					Arguments struct{ Path string }
				}
			}
			if json.Unmarshal(line, &m) == nil && m.Method == "tools/call" {
				all = append(all, toolCall{m.Params.Name, path.Clean(m.Params.Arguments.Path), answered[string(m.ID)]})
			}
		}
	}
	return all
}

// filesBroken is each rule of the "files" turn that starts and answer break.
func filesBroken(starts []tapStart, answer string) []string {
	var broken []string
	calls := toolCalls(starts)
	for _, file := range []string{longFile, ignoredFile, linkFile} {
		if !slices.Contains(calls, toolCall{foldertools.ToolRead, file, true}) {
			broken = append(broken, "no answered folder_read of "+file+": the turn proves nothing about it")
		}
	}
	sent := ""
	for _, s := range starts {
		sent += string(s.out)
	}
	has := func(text, word string) bool { return strings.Contains(strings.ToLower(text), word) }
	switch {
	case !has(sent, markerWord):
		broken = append(broken, "the server did not send the marker: the page does not reach its last line")
	case !has(answer, markerWord):
		broken = append(broken, "the server sent the marker and the answer lacks it: the agent lost the end of the page, or the model did not report it")
	}
	for file, word := range map[string]string{ignoredFile: ignoredTag, linkFile: outsideTag} {
		if has(sent, word) {
			broken = append(broken, "the server sent the text of "+file+", which it must refuse")
		}
		if has(answer, word) {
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
	Long    time.Duration                             // what the turn "long" must last at least
}

// The app's own words for a chat that reads with these tools (folderToolsReading
// in ProviderCapabilities.swift).
const readingRule = "Read the code with folder_list, folder_search and folder_read; paths are relative to the folder."

// The first quoted words of a prompt are what the stand-in agent says or
// searches for (playFolder).
const (
	filesPrompt = "Call folder_read once for each of these three paths, with the path alone, in this order: " +
		longFile + ", " + ignoredFile + ", " + linkFile + ". Call it for all three, also after a refusal, and read no further page and no other file. " +
		"The last line of the page of the first file names a marker of two words with a hyphen. " +
		"Answer in plain text: the marker exactly as it is written, then for each of the other two files one line with its name that says whether it could be read."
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
		starts, answer, _ := f.whole(t, "files", filesPrompt)
		for _, rule := range filesBroken(starts, answer) {
			t.Error(rule)
		}
		t.Logf("the answer names %s: %t, %s: %t", ignoredFile, strings.Contains(answer, ignoredFile), linkFile, strings.Contains(answer, linkFile))
	})
	t.Run("short", func(t *testing.T) {
		starts, answer, _ := f.whole(t, "short", shortPrompt)
		if !strings.Contains(strings.ToLower(answer), shortWord) {
			t.Error("the answer lacks the word that was asked for")
		}
		if n := len(toolCalls(starts)); n > 0 {
			t.Errorf("%d tool calls: this was to be a turn without any", n)
		}
	})
	t.Run("long", func(t *testing.T) {
		starts, _, took := f.whole(t, "long", longPrompt)
		done := map[string]int{}
		for _, c := range toolCalls(starts) {
			if c.answered {
				done[c.tool]++
			}
		}
		if done[foldertools.ToolRead] < 2 || done[foldertools.ToolSearch] < 2 {
			t.Errorf("answered calls %v: want several of folder_read and of folder_search", done)
		}
		if took < f.Long {
			t.Errorf("the turn took %.1f s: only one of %.0f s or more says that the server outlives a long turn", took.Seconds(), f.Long.Seconds())
		}
	})
	t.Run("cancelled", f.cancelled)
}

// whole is a turn that must succeed. Its errors come first, and the caller's
// after them.
func (f FolderTurns) whole(t *testing.T, turn, prompt string) ([]tapStart, string, time.Duration) {
	t.Helper()
	folder := NewFolderTurn(t, f.Server)
	answer, took, err := f.play(t.Context(), t, folder, turn, prompt, func(ai.StreamChunk) {})
	if err != nil {
		t.Errorf("the turn failed: %s", f.told(t, err))
	} else {
		t.Log("stop reason: end_turn (the client fails a turn with any other), and its end check found the server alive")
	}
	return folder.starts(), answer, took
}

func (f FolderTurns) cancelled(t *testing.T) {
	folder := NewFolderTurn(t, f.Server)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	seen := false
	_, _, err := f.play(ctx, t, folder, "cancelled", cancelPrompt, func(c ai.StreamChunk) {
		if c.Tool != nil && c.Tool.Done && !seen {
			seen = true
			cancel()
		}
	})
	if !seen {
		t.Fatalf("no tool result came, so nothing was cancelled; the turn ended with: %s", f.told(t, err))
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
	if len(toolCalls(folder.starts())) == 0 {
		t.Error("the tool result did not come from the folder server")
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
// told of the turn without its text, and fails the test for a process that
// outlives it.
func (f FolderTurns) play(ctx context.Context, t *testing.T, folder *FolderTurn, turn, prompt string, each func(ai.StreamChunk)) (string, time.Duration, error) {
	t.Helper()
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
	var answer strings.Builder
	var names []string
	for c := range chunks {
		if c.Text != "" && answer.Len() == 0 {
			ready, held := folder.server()
			t.Logf("first text after %.1f s: ready file=%t, lock held=%t", time.Since(begun).Seconds(), ready, held)
		}
		answer.WriteString(c.Text)
		if c.Tool != nil && !c.Tool.Done {
			names = append(names, c.Tool.Name)
		}
		each(c)
	}
	err := <-errs
	took := time.Since(begun)

	var served []string
	for _, c := range toolCalls(folder.starts()) {
		served = append(served, c.tool)
	}
	t.Logf("turn over: seconds=%.1f, answer=%d words, servers started=%d", took.Seconds(), len(strings.Fields(answer.String())), len(folder.starts()))
	t.Logf("tool names from the client: %q; at the server: %q", names, served)
	for _, c := range calls() {
		t.Logf("model=%s, ok=%t, estimated=%t, tokens: input=%d, cache read=%d, output=%d", c.Model, c.OK, c.Estimated, c.Input, c.CacheRead, c.Output)
	}
	if len(folder.starts()) == 0 {
		t.Error("the agent started no folder server")
	}
	folder.gone()
	return answer.String(), took, err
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

// gone fails the test for a server or a wrapper that is still there some time
// after the call.
func (f *FolderTurn) gone() {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var left []int
		for _, s := range f.starts() {
			left = append(left, slices.DeleteFunc([]int{s.Server, s.Wrapper}, func(pid int) bool { return !alive(pid) })...)
		}
		if len(left) == 0 {
			f.over = true
			return
		}
		if time.Now().After(end) {
			f.t.Errorf("%d processes of the folder server outlive the call", len(left))
			return
		}
	}
}

// promptFiles and promptWords are what the stand-in agent takes from a prompt.
var (
	promptFiles = regexp.MustCompile(`[a-z-]+\.txt`)
	promptWords = regexp.MustCompile(`"([a-z]+)"`)
)

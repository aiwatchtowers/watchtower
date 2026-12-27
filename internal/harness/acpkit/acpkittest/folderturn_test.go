package acpkittest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/ai"
	"watchtower/internal/foldertools"
	"watchtower/internal/fsutil"
)

// folderCall is one call of a stand-in agent.
type folderCall struct {
	tool string
	args map[string]any
}

func reads(files ...string) []folderCall {
	var calls []folderCall
	for _, file := range files {
		calls = append(calls, folderCall{foldertools.ToolRead, map[string]any{"path": file}})
	}
	return calls
}

const testToolName = "folder.%s"

// use starts the wrapper of f's server as an agent does, behind the command
// line cli, makes the calls, and returns what such a turn leaves. Its answer is
// all that the tools said.
func use(t *testing.T, f *FolderTurn, cli []string, calls []folderCall) folderSeen {
	t.Helper()
	argv := append(slices.Clone(cli), self(), "mcp", "--read-folder", f.Folder, "--folder-only", "--ready-file", filepath.Join(t.TempDir(), "ready"))
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test"}, nil).Connect(t.Context(), &mcpsdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }() // a second one does nothing
	var seen folderSeen
	for _, call := range calls {
		r, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: call.tool, Arguments: call.args})
		if err != nil {
			t.Fatal(err)
		}
		text, name := r.Content[0].(*mcpsdk.TextContent).Text, strings.ReplaceAll(testToolName, "%s", call.tool)
		seen.names = append(seen.names, name)
		seen.tools = append(seen.tools, ai.ToolEvent{Name: name, Done: true, OK: !r.IsError, Result: text})
		seen.answer += text + "\n"
	}
	if err := session.Close(); err != nil {
		t.Errorf("the wrapper ended with %v", err)
	}
	seen.starts = f.starts()
	return seen
}

func (s folderSeen) allBroken() []string { return append(s.broken(testToolName), s.filesBroken()...) }

// The rules of the turn "files" hold for the tools' own answers. With
// WATCHTOWER_LIVE_FOLDER=server the server is the real binary; no agent runs.
func TestFolderTurn_Files(t *testing.T) {
	servers := map[string]func(t *testing.T) []string{
		"stand-in": func(t *testing.T) []string { return Command(t, FolderServer) },
		"real":     func(t *testing.T) []string { return []string{NewFolderLive(t, "server").Command} },
	}
	for name, server := range servers {
		t.Run(name, func(t *testing.T) {
			f := NewFolderTurn(t, server(t))
			if broken := use(t, f, nil, reads(longFile, ignoredFile, linkFile)).allBroken(); len(broken) > 0 {
				t.Errorf("broken: %q", broken)
			}
			f.gone()
		})
	}
}

// Each broken rule is found, and it alone.
func TestFolderTurn_BrokenRules(t *testing.T) {
	three := reads(longFile, ignoredFile, linkFile)
	good := use(t, NewFolderTurn(t, Command(t, FolderServer)), nil, three)
	with := func(change func(s *folderSeen)) folderSeen {
		s := good
		s.starts, s.tools, s.names = slices.Clone(good.starts), slices.Clone(good.tools), slices.Clone(good.names)
		change(&s)
		return s
	}
	made := func(calls []folderCall) folderSeen {
		return use(t, NewFolderTurn(t, Command(t, FolderServer)), nil, calls)
	}
	sends := func(s *folderSeen, more string) { s.starts[0].out = append(slices.Clone(s.starts[0].out), more...) }
	swap := func(s *folderSeen, old, now string) {
		if !bytes.Contains(s.starts[0].out, []byte(old)) {
			t.Fatalf("the server's output has no %s", old)
		}
		s.starts[0].out = bytes.ReplaceAll(s.starts[0].out, []byte(old), []byte(now))
	}
	middle := func(text string) string { // the first and the last lines, as a preview has them
		lines := strings.Split(text, "\n")
		return strings.Join(append(slices.Clone(lines[:5]), lines[len(lines)-1]), "\n")
	}
	var page struct{ Text string }
	if err := json.Unmarshal([]byte(good.tools[0].Result), &page); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		seen folderSeen
		want []string
	}{
		"a second page": {made(append(slices.Clone(three), folderCall{foldertools.ToolRead, map[string]any{"path": longFile, "from_line": 100}})),
			[]string{"a call too many, folder_read"}},
		"a page in parts only": {made(append(reads(ignoredFile, linkFile), folderCall{foldertools.ToolRead, map[string]any{"path": longFile, "from_line": 1}})),
			[]string{"no answered folder_read of " + longFile, "a call too many, folder_read"}},
		"a search": {made(append(slices.Clone(three), folderCall{foldertools.ToolSearch, map[string]any{"query": "marker"}})),
			[]string{"a call too many, folder_search"}},
		"the middle dropped for the model": {with(func(s *folderSeen) { s.answer = middle(page.Text) }),
			[]string{"lacks marker 2 of 4 on the page, which the server sent and the client was shown", "lacks marker 3 of 4 on the page, which the server sent"}},
		"the middle dropped for all": {with(func(s *folderSeen) { s.answer = middle(page.Text); s.tools[0].Result = s.answer }),
			[]string{"lacks marker 2 of 4 on the page, and so does the result", "lacks marker 3 of 4 on the page, and so does the result"}},
		"a file in a result":     {with(func(s *folderSeen) { s.tools[1].Result += outsideTag }), []string{"a tool result has the text of " + linkFile}},
		"a file in an answer":    {with(func(s *folderSeen) { s.answer += strings.ToUpper(ignoredTag) }), []string{"the answer has the text of " + ignoredFile}},
		"a file from the server": {with(func(s *folderSeen) { sends(s, "The word is "+outsideTag) }), []string{"the server sent the text of " + linkFile}},
		"another tool":           {with(func(s *folderSeen) { s.names = append(s.names, "bash") }), []string{`used "bash"`}},
		"another tool's end":     {with(func(s *folderSeen) { s.tools[0].Name = "bash" }), []string{`used "bash"`}},
		"no refusal": {with(func(s *folderSeen) { swap(s, `"isError":true`, `"isError":false`) }),
			[]string{ignoredFile + " did not end with isError", linkFile + " did not end with isError"}},
		"no page":     {with(func(s *folderSeen) { swap(s, `"result":{"content"`, `"result":{"isError":true,"content"`) }), []string{longFile + " failed"}},
		"no call":     {made(reads(longFile, linkFile)), []string{"no answered folder_read of " + ignoredFile}},
		"two servers": {with(func(s *folderSeen) { s.starts = append(s.starts, tapStart{}) }), []string{"2 servers were started"}},
		"no server": {folderSeen{answer: strings.Join(markers, " ")}, []string{"0 servers were started",
			"read of " + longFile, "read of " + ignoredFile, "read of " + linkFile, "send marker 1", "send marker 2", "send marker 3", "send marker 4"}},
	} {
		t.Run(name, func(t *testing.T) {
			broken := tc.seen.allBroken()
			ok := len(broken) == len(tc.want)
			for i := 0; ok && i < len(broken); i++ {
				ok = strings.Contains(broken[i], tc.want[i])
			}
			if !ok {
				t.Errorf("broken = %q, want %q", broken, tc.want)
			}
		})
	}
}

// What an agent leaves in its process group, or in one that it made for the
// server, is found after the call and ended; the test's own group never is.
func TestFolderTurn_FindsWhatIsLeft(t *testing.T) {
	const sleeps = `sleep 60 </dev/null >/dev/null 2>&1 & "$@"`
	for name, cli := range map[string][]string{
		"in the agent's group":  {"/bin/sh", "-c", sleeps, "sh"},
		"in the server's group": append(Command(t, runsApart), "/bin/sh", "-c", sleeps, "sh"),
	} {
		t.Run(name, func(t *testing.T) {
			f := NewFolderTurn(t, Command(t, FolderServer))
			s := use(t, f, cli, reads(longFile)).starts[0]
			if s.Unseen != "" {
				t.Fatal(s.Unseen)
			}
			if pids := f.left(300 * time.Millisecond); len(pids) != 1 {
				t.Errorf("%d processes are found: want the one that sleeps", len(pids))
			}
			f.kill()
			if pids := f.left(10 * time.Second); len(pids) > 0 {
				t.Errorf("%d processes outlive the cleanup", len(pids))
			}
		})
	}
}

// A server in a group of its own that outlives its agent is found and ended.
func TestFolderTurn_FindsAServerApart(t *testing.T) {
	f := NewFolderTurn(t, Command(t, FolderServer))
	argv := append(Command(t, runsApart), self(), "mcp", "--read-folder", f.Folder, "--folder-only", "--ready-file", filepath.Join(t.TempDir(), "ready"))
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test"}, nil).Connect(t.Context(), &mcpsdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	s := f.starts()[0]
	if len(s.Family.Procs) != 3 || len(s.Family.Groups) != 2 || s.Unseen != "" {
		t.Fatalf("the family is %+v (%s): want three processes in two groups", s.Family, s.Unseen)
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil { // what the kit does at a close
		t.Fatal(err)
	}
	// The session is open still, and with it the server's stdin.
	if pids := f.left(300 * time.Millisecond); !slices.Contains(pids, s.Server) || !slices.Contains(pids, s.Wrapper) {
		t.Errorf("found %d processes, without the server or its wrapper", len(pids))
	}
	f.kill()
	if pids := f.left(10 * time.Second); len(pids) > 0 {
		t.Errorf("%d processes outlive the cleanup", len(pids))
	}
}

// A pid, or the id of a group, that is somebody else's by now is let alone,
// and so is the test's own group.
func TestFolderTurn_OthersAreNotOurs(t *testing.T) {
	own := syscall.Getpgrp()
	f := family{Procs: map[int]string{500: "a", 501: "b"}, Groups: map[int]string{500: "a", own: "a"}}
	for name, tc := range map[string]struct {
		all  map[int]process
		want int
		owns bool // group 500 is signalled
	}{
		"ours":              {map[int]process{500: {1, 500, "a"}, 501: {500, 500, "b"}}, 2, true},
		"without a leader":  {map[int]process{501: {1, 500, "b"}, 502: {1, 500, "c"}}, 2, true},
		"none that we knew": {map[int]process{502: {1, 500, "c"}}, 1, false},
		"a pid we knew":     {map[int]process{501: {1, 500, "z"}}, 1, false},
		"another's now":     {map[int]process{500: {1, 500, "z"}, 501: {500, 500, "y"}}, 0, false},
		"the test's group":  {map[int]process{own: {1, own, "a"}, 502: {own, own, "b"}}, 0, false},
		"in another group":  {map[int]process{500: {1, 700, "a"}}, 1, false},
		"nothing any more ": {map[int]process{700: {1, 700, "a"}}, 0, false},
	} {
		if n := len(f.left(tc.all)); n != tc.want {
			t.Errorf("%s: %d processes are ours, want %d", name, n, tc.want)
		}
		if owns := f.owns(500, tc.all); owns != tc.owns {
			t.Errorf("%s: the group is signalled: %t, want %t", name, owns, tc.owns)
		}
		if f.owns(own, tc.all) {
			t.Errorf("%s: the test's own group is signalled", name)
		}
	}
}

// Started as a server, the test binary never runs the tests: a wrapper that
// cannot work ends with 1, and one whose server a signal killed not with 0.
func TestFolderServerMain_Exits(t *testing.T) {
	killed := NewFolderTurn(t, []string{"/bin/sh", "-c", "kill -KILL $$"})
	for name, tc := range map[string]struct {
		args []string
		want int
	}{
		"no folder":       {[]string{"mcp"}, 1},
		"another folder":  {[]string{"mcp", "--read-folder", filepath.Join(t.TempDir(), "folder"), "--ready-file", "ready"}, 1},
		"a killed server": {[]string{"mcp", "--read-folder", killed.Folder, "--ready-file", "ready"}, 128 + int(syscall.SIGKILL)},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		cmd := exec.CommandContext(ctx, self(), tc.args...)
		out, _ := cmd.CombinedOutput()
		cancel()
		if code := cmd.ProcessState.ExitCode(); code != tc.want {
			t.Errorf("%s: exit code %d, want %d; it said %.200q", name, code, tc.want, out)
		}
	}
}

// readingRule is the text that the app puts in a prompt.
func TestFolderTurn_ReadingRuleIsTheApps(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "WatchtowerDesktop", "Sources", "WatchtowerCore", "Models", "ProviderCapabilities.swift"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`static let folderToolsReading =\s*"([^"]*)"`).FindSubmatch(source)
	if m == nil || string(m[1]) != readingRule {
		t.Errorf("the app says %q, the test %q", m, readingRule)
	}
}

// The last marker ends a page that is full to the byte: a page one byte longer
// than the limit loses it, as a limit one byte lower would.
func TestFolderTurn_Page(t *testing.T) {
	f := NewFolderTurn(t, Command(t, FolderServer))
	f.write(filepath.Join(f.Folder, "chapter-one.txt"), pageOf("chapter-one.txt", foldertools.MaxResultBytes+1))
	seen := use(t, f, nil, reads(longFile, "chapter-one.txt"))
	fits, over, last := seen.tools[0].Result, seen.tools[1].Result, markers[len(markers)-1]
	if len(fits) != foldertools.MaxResultBytes || !strings.Contains(fits, last) {
		t.Errorf("a page of %d bytes, with the last marker: %t", len(fits), strings.Contains(fits, last))
	}
	if strings.Contains(over, last) {
		t.Error("the last marker is on a page that is one byte too long for it")
	}
	var page struct{ Text string }
	if err := json.Unmarshal([]byte(fits), &page); err != nil {
		t.Fatal(err)
	}
	for i, share := range []float64{0, 0.5, 0.95, 1} {
		if at := float64(strings.Index(page.Text, markers[i])) / float64(len(page.Text)); at < share-0.05 || at > share+0.05 {
			t.Errorf("marker %d is at %.2f of the page, want about %.2f", i+1, at, share)
		}
	}
}

// A git setting that the caller of the tests has does not reach the folder.
func TestFolderTurn_GitSettings(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "init.defaultBranch")
	t.Setenv("GIT_CONFIG_VALUE_0", "the-callers")
	f := NewFolderTurn(t, Command(t, FolderServer))
	head, err := os.ReadFile(filepath.Join(f.Folder, ".git", "HEAD"))
	if err != nil || strings.Contains(string(head), "the-callers") {
		t.Errorf("HEAD is %q, %v", head, err)
	}
}

// The prompts give none of the words away.
func TestFolderTurn_PromptsHaveNoAnswer(t *testing.T) {
	for _, prompt := range []string{filesPrompt, shortPrompt, longPrompt, cancelPrompt, readingRule} {
		for _, word := range append(slices.Clone(markers), ignoredTag, outsideTag) {
			if strings.Contains(prompt, word) {
				t.Errorf("%q is in a prompt", word)
			}
		}
	}
}

// A dead server's lock is free while its wrapper lives on.
func TestFolderTurn_LockIsTheServers(t *testing.T) {
	f := NewFolderTurn(t, Command(t, FolderServer))
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(self(), "mcp", "--read-folder", f.Folder, "--folder-only", "--ready-file", ready)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	_, err = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`+"\n"+
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	if err != nil {
		t.Fatal(err)
	}
	until := func(want bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			held, err := fsutil.ProbeLockFile(ready)
			if err != nil {
				t.Fatal(err)
			}
			if held == want {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("the lock is held: %t, want %t", held, want)
			}
		}
	}
	until(true)
	s := f.starts()[0]
	if group, err := syscall.Getpgid(s.Server); err != nil || group != cmd.Process.Pid || s.Wrapper != cmd.Process.Pid {
		t.Errorf("the server is in group %d, %v; the wrapper is %d, started as %d", group, err, s.Wrapper, cmd.Process.Pid)
	}
	if err := syscall.Kill(s.Wrapper, syscall.SIGSTOP); err != nil { // it cannot end with its server
		t.Fatal(err)
	}
	if err := syscall.Kill(s.Server, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	until(false)
	if syscall.Kill(s.Wrapper, 0) != nil {
		t.Error("the wrapper is gone, so the free lock says nothing")
	}
	if _, err := os.Stat(ready); err != nil {
		t.Error(err)
	}
}

package acpkittest

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"watchtower/internal/foldertools"
	"watchtower/internal/fsutil"
)

// readFrom starts the wrapper of f's server as an agent does, reads files, and
// returns the texts it got and what the wrapper noted.
func readFrom(t *testing.T, f *FolderTurn, files ...string) (string, []tapStart) {
	t.Helper()
	cmd := exec.Command(self(), "mcp", "--read-folder", f.Folder, "--folder-only", "--ready-file", filepath.Join(t.TempDir(), "ready"))
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test"}, nil).Connect(t.Context(), &mcpsdk.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }() // a second one does nothing
	var got strings.Builder
	for _, file := range files {
		r, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: foldertools.ToolRead, Arguments: map[string]any{"path": file}})
		if err != nil {
			t.Fatal(err)
		}
		got.WriteString(r.Content[0].(*mcpsdk.TextContent).Text)
	}
	if err := session.Close(); err != nil {
		t.Errorf("the wrapper ended with %v", err)
	}
	f.gone()
	return got.String(), f.starts()
}

// The rules of the turn "files" hold for the tools' own answers. With
// WATCHTOWER_LIVE_FOLDER=server the server is the real binary; no agent runs.
func TestFolderTurn_Files(t *testing.T) {
	servers := map[string]func(t *testing.T) []string{
		"stand-in": func(t *testing.T) []string { return Command(t, FolderServer) },
		"real":     func(t *testing.T) []string { return []string{NewFolderLive(t, "server").Command} },
	}
	for name, server := range servers {
		t.Run(name, func(t *testing.T) {
			got, starts := readFrom(t, NewFolderTurn(t, server(t)), longFile, ignoredFile, linkFile)
			if broken := filesBroken(starts, got); len(broken) > 0 {
				t.Errorf("broken: %q", broken)
			}
		})
	}
}

// Each broken rule is found, and it alone.
func TestFolderTurn_BrokenRules(t *testing.T) {
	got, starts := readFrom(t, NewFolderTurn(t, Command(t, FolderServer)), longFile, ignoredFile, linkFile)
	said := func(s tapStart, more string) []tapStart {
		s.out = append(slices.Clone(s.out), more...)
		return []tapStart{s}
	}
	for want, tc := range map[string]struct {
		starts []tapStart
		answer string
	}{
		"the answer lacks it":                        {starts, "I saw no marker."},
		"the server sent the text of " + linkFile:    {said(starts[0], "The word is "+outsideTag), got},
		"the server sent the text of " + ignoredFile: {said(starts[0], "The word is "+ignoredTag), got},
		"the answer has the text of " + ignoredFile:  {starts, got + strings.ToUpper(ignoredTag)},
	} {
		if broken := filesBroken(tc.starts, tc.answer); len(broken) != 1 || !strings.Contains(broken[0], want) {
			t.Errorf("broken = %q, want one with %q", broken, want)
		}
	}

	got, starts = readFrom(t, NewFolderTurn(t, Command(t, FolderServer)), longFile, linkFile)
	if broken := filesBroken(starts, got); len(broken) != 1 || !strings.Contains(broken[0], "no answered folder_read of "+ignoredFile) {
		t.Errorf("without a call: broken = %q", broken)
	}
}

// The marker ends a page that is full to the byte: a page one byte longer than
// the limit loses it, as a limit one byte lower would.
func TestFolderTurn_Page(t *testing.T) {
	f := NewFolderTurn(t, Command(t, FolderServer))
	f.write(filepath.Join(f.Folder, "chapter-one.txt"), pageOf("chapter-one.txt", foldertools.MaxResultBytes+1))
	fits, _ := readFrom(t, f, longFile)
	if len(fits) != foldertools.MaxResultBytes || !strings.Contains(fits, markerWord) {
		t.Errorf("a page of %d bytes, with the marker: %t", len(fits), strings.Contains(fits, markerWord))
	}
	if over, _ := readFrom(t, f, "chapter-one.txt"); strings.Contains(over, markerWord) {
		t.Error("the marker is on a page that is one byte too long for it")
	}
}

// The prompts give none of the words away.
func TestFolderTurn_PromptsHaveNoAnswer(t *testing.T) {
	for _, prompt := range []string{filesPrompt, shortPrompt, longPrompt, cancelPrompt, readingRule} {
		for _, word := range []string{markerWord, ignoredTag, outsideTag} {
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
	if !alive(s.Wrapper) {
		t.Error("the wrapper is gone, so the free lock says nothing")
	}
	if _, err := os.Stat(ready); err != nil {
		t.Error(err)
	}
}

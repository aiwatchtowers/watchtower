package acpkittest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/fsutil"
)

// EnvLiveFolder names the one harness, by its id, whose TestFolderLive_* may
// run: it starts the real CLI, and Copilot's costs a request of the account.
const EnvLiveFolder = "WATCHTOWER_LIVE_FOLDER"

// FolderLive is what a live folder turn needs: a repository with one file, and
// the command of a `watchtower mcp --read-folder` server for it.
type FolderLive struct {
	Command string
	Args    []string
	Prompt  string // asks for one folder_read, then for an answer of about a page

	t             *testing.T
	ready, starts string
	begun         time.Time
}

// liveWord is only in the repository's file: an answer with it came through
// the server.
const liveWord = "marmalade-lighthouse"

// NewFolderLive skips the test unless EnvLiveFolder is id.
func NewFolderLive(t *testing.T, id string) *FolderLive {
	t.Helper()
	if os.Getenv(EnvLiveFolder) != id {
		t.Skipf("live: set %s=%s", EnvLiveFolder, id)
	}
	dir := t.TempDir()
	repo, bin := filepath.Join(dir, "repo"), filepath.Join(dir, "watchtower")
	f := &FolderLive{
		Command: filepath.Join(dir, "server"),
		Prompt: "Call the tool folder_read once, for the file notes.md. Then explain in about 500 words, " +
			"in plain text and with no other tool call, what a lighthouse keeper does. Begin with the code word from the file.",
		t: t, ready: filepath.Join(dir, "ready"), starts: filepath.Join(dir, "starts"),
	}
	f.Args = []string{"mcp", "--read-folder", repo, "--folder-only", "--ready-file", f.ready}
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	// Each start of the server leaves a line, then the script becomes it.
	script := "#!/bin/sh\necho start >> '" + f.starts + "'\nexec '" + bin + "' \"$@\"\n"
	for path, text := range map[string]string{
		filepath.Join(repo, "notes.md"): "The code word is " + liveWord + ".\n",
		f.Command:                       script,
	} {
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, argv := range [][]string{{"git", "init", "-q", repo}, {"go", "build", "-o", bin, "watchtower"}} {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }) // GIT_DIR would win over repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", argv[0], err, out)
		}
	}
	f.begun = time.Now()
	return f
}

// Version logs what version of the CLI runs with env. The time of Report starts
// after it.
func (f *FolderLive) Version(env []string, argv ...string) {
	f.t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		f.t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(out), "\n")
	f.t.Logf("version: %s", line)
	f.begun = time.Now()
}

// Closed fails the test when the server outlives its agent, which has been
// closed: "held" then says nothing about the agent.
func (f *FolderLive) Closed() {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		held, err := fsutil.ProbeLockFile(f.ready)
		if err != nil {
			f.t.Fatal(err)
		}
		if !held {
			return
		}
		if time.Now().After(end) {
			f.t.Fatal("the server is still there after its agent was closed")
		}
	}
}

// Report logs the server's state when the turn is over, before the agent is
// closed, and fails the test when the server is gone, was started anew or was
// not used.
func (f *FolderLive) Report(answer string) {
	f.t.Helper()
	held, err := fsutil.ProbeLockFile(f.ready)
	if err != nil {
		f.t.Error(err)
	}
	_, missing := os.Stat(f.ready)
	log, _ := os.ReadFile(f.starts)
	starts := bytes.Count(log, []byte("\n"))
	f.t.Logf("turn over: ready file=%t, lock held=%t, servers started=%d, seconds=%.1f, answer=%d words",
		missing == nil, held, starts, time.Since(f.begun).Seconds(), len(strings.Fields(answer)))
	if !held {
		f.t.Error("the server was gone at the end of the turn")
	}
	if starts != 1 {
		f.t.Error("not one server: the one there at the end may not be the one that answered")
	}
	if !strings.Contains(answer, liveWord) {
		f.t.Error("the answer lacks the file's code word: the tool was not used")
	}
}

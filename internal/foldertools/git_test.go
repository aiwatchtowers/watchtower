package foldertools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/codewalk"
	"watchtower/internal/gitbin"
)

// gitGoneEnv names the folder with usr/bin/git for the child test process:
// gitbin looks for git once per process.
const gitGoneEnv = "FOLDERTOOLS_TEST_GIT_GONE"

// Git can be replaced while the server runs, by an update of the developer
// tools. That is a failure of git, not a missing file.
func TestFolderTools01_GitGone(t *testing.T) {
	if tools := os.Getenv(gitGoneEnv); tools != "" {
		gitGone(t, filepath.Join(tools, "usr", "bin", "git"))
		return
	}
	actual, ok := gitbin.Locate()
	if !ok {
		t.Skip("no git binary")
	}
	tools := t.TempDir()
	bin := filepath.Join(tools, "usr", "bin")
	must(t, os.MkdirAll(bin, 0o755))
	must(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nexec '"+actual+"' \"$@\"\n"), 0o700))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFolderTools01_GitGone$", "-test.v")
	child.Env = append(os.Environ(), gitGoneEnv+"="+tools, "DEVELOPER_DIR="+tools,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var out bytes.Buffer
	child.Stdout, child.Stderr = &out, &out
	// Its own group, so that the git it runs is stopped with it.
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	child.Cancel = func() error { return syscall.Kill(-child.Process.Pid, syscall.SIGKILL) }
	child.WaitDelay = 10 * time.Second
	must(t, child.Start())
	wait := sync.OnceValue(child.Wait)
	t.Cleanup(func() {
		// ESRCH: the group is gone. EPERM: darwin's answer for a group
		// whose remaining members are exiting zombies.
		if err := syscall.Kill(-child.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EPERM) {
			t.Errorf("stopping the child's group: %v", err)
		}
		_ = wait() // reported below, unless the test ended before
	})
	if err := wait(); err != nil || !strings.Contains(out.String(), "--- PASS: TestFolderTools01_GitGone") {
		t.Errorf("the child process: %v\n%s", err, &out)
	}
}

func TestIsRefusal_MissingGit(t *testing.T) {
	if isRefusal(fmt.Errorf("%w: %w", codewalk.ErrGit, os.ErrNotExist)) {
		t.Error("a missing git is taken for a missing file")
	}
}

func gitGone(t *testing.T, bin string) {
	if located, _ := gitbin.Locate(); located != bin {
		t.Fatalf("git is %s, want %s", located, bin)
	}
	dir := plainDir(t)
	gitInit(t, dir)
	write(t, dir, "a.txt", "needle\n")
	hide := func(string) {
		if err := os.Rename(bin, bin+".old"); err != nil && !os.IsNotExist(err) {
			t.Error(err)
		}
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	for _, during := range []bool{false, true} {
		for _, tool := range []string{ToolList, ToolSearch, ToolRead} {
			if during && tool == ToolList {
				continue // it asks git once
			}
			f := openFolder(t, dir)
			call := threeTools(f, "a.txt")[tool]
			if _, err := call(); err != nil {
				t.Fatalf("%s with git there: %v", tool, err)
			}
			if during {
				f.afterResolve = hide
			} else {
				hide("")
			}
			logged.Reset()
			got, err := call()
			wantError(t, tool+" "+got, err, "git could not list this folder")
			if !strings.Contains(logged.String(), "no such file or directory") {
				t.Errorf("%s logged %q, want the cause", tool, logged.String())
			}
			must(t, os.Rename(bin+".old", bin))
		}
	}
}

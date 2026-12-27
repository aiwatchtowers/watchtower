package devpack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// linkedWorktree lays out a main checkout and a linked worktree the way git
// does (a `.git` file naming an admin dir whose `commondir` points back).
func linkedWorktree(t *testing.T) (main, wt string) {
	t.Helper()
	root := t.TempDir()
	main = filepath.Join(root, "main")
	wt = filepath.Join(root, "main", ".claude", "worktrees", "s1")
	admin := filepath.Join(main, ".git", "worktrees", "s1")
	for _, d := range []string{filepath.Join(main, ".git", "info"), admin, wt} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(admin, "commondir"), "../..\n")
	write(filepath.Join(wt, ".git"), "gitdir: "+admin+"\n")
	write(filepath.Join(admin, "gitdir"), filepath.Join(wt, ".git")+"\n")
	return main, wt
}

// useClaudeConfig points the config seam at a temp file holding the main
// checkout's entry (nil = no file at all, "raw" = written verbatim).
func useClaudeConfig(t *testing.T, project string, server map[string]any, raw string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "claude.json")
	switch {
	case raw != "":
		if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	case server != nil:
		b, _ := json.Marshal(map[string]any{"projects": map[string]any{
			project: map[string]any{"mcpServers": map[string]any{WorkbenchMCPServerName: server}},
		}})
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// An absolute config dir of the test's own: a developer's relative or
	// unset CLAUDE_CONFIG_DIR never decides whether the fast path runs.
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(path))
	prev := claudeConfigPath
	claudeConfigPath = func() string { return path }
	t.Cleanup(func() { claudeConfigPath = prev })
}

func TestSPARE09_LinkedWorktreeInstallSkipsAddWhenRegistered(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newFakeClaude()
	o := workbenchOpts(wt, f)
	o.NewFolder = true
	useClaudeConfig(t, main, map[string]any{
		"type": "stdio", "command": o.Bin, "args": []string{"mcp", "--workbench", "7"},
	}, "")
	rep, err := InstallWorkbench(context.Background(), o)
	if err != nil || !rep.MCPRegistered {
		t.Fatalf("install: registered=%v err=%v", rep.MCPRegistered, err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("a registered main checkout needs no claude process, got %v", f.calls)
	}
}

func TestSPARE12_LinkedWorktreeAddsUnlessExactMatch(t *testing.T) {
	cases := []struct {
		name   string
		server map[string]any
		raw    string
	}{
		{name: "no config file"},
		{name: "unreadable json", raw: "{not json"},
		{name: "another command path", server: map[string]any{"command": "/tmp/moved/watchtower", "args": []string{"mcp", "--workbench", "9"}}},
		{name: "another workbench", server: map[string]any{"command": "/tmp/acme bin/watchtower", "args": []string{"mcp", "--workbench", "7"}}},
		{name: "extra arg", server: map[string]any{"command": "/tmp/acme bin/watchtower", "args": []string{"mcp", "--workbench", "9", "--x"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			main, wt := linkedWorktree(t)
			f := newFakeClaude()
			o := workbenchOpts(wt, f)
			o.WorkbenchID = 9
			o.NewFolder = true
			useClaudeConfig(t, main, c.server, c.raw)
			rep, err := InstallWorkbench(context.Background(), o)
			if err != nil || !rep.MCPRegistered {
				t.Fatalf("install: registered=%v err=%v", rep.MCPRegistered, err)
			}
			adds := 0
			for _, call := range f.calls {
				if call[0] != main {
					t.Fatalf("every claude call runs in the main checkout %s: %v", main, call)
				}
				if slices.Contains(call, "add") {
					adds++
				}
			}
			if adds != 1 {
				t.Fatalf("want exactly one `claude mcp add`, got %v", f.calls)
			}
			if got := f.registered[main]; len(got) != len(o.mcpAddArgs()) || got[len(got)-1] != "9" || got[6] != o.Bin {
				t.Fatalf("registration under main = %v", got)
			}
		})
	}
}

func TestMainCheckout(t *testing.T) {
	main, wt := linkedWorktree(t)
	if got, linked := MainCheckout(wt); !linked || got != main {
		t.Fatalf("worktree top: %q %v", got, linked)
	}
	sub := filepath.Join(wt, "pkg", "x")
	if got, linked := MainCheckout(sub); !linked || got != main {
		t.Fatalf("a folder below the worktree top maps to the repository root: %q %v", got, linked)
	}
	if _, linked := MainCheckout(main); linked {
		t.Fatal("a plain checkout is not linked")
	}
	if _, linked := MainCheckout(t.TempDir()); linked {
		t.Fatal("a folder outside git is not linked")
	}
}

// A folder with an admin dir of its own that names the repository is not one
// of its worktrees: the repository does not list it.
func TestMainCheckoutRejectsAForgedAdminDir(t *testing.T) {
	main, _ := linkedWorktree(t)
	dir := t.TempDir()
	admin := filepath.Join(dir, "worktrees", "s1")
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		filepath.Join(dir, ".git"):        "gitdir: " + admin,
		filepath.Join(admin, "gitdir"):    filepath.Join(dir, ".git"),
		filepath.Join(admin, "commondir"): filepath.Join(main, ".git"),
	} {
		if err := os.WriteFile(path, []byte(text+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, linked := MainCheckout(dir); linked {
		t.Fatalf("a forged admin dir made the folder a worktree of %s", got)
	}
}

func TestMainCheckoutRejectsACopiedWorktree(t *testing.T) {
	_, wt := linkedWorktree(t)
	// The admin dir's backlink names another checkout: this folder was copied.
	admin := filepath.Join(filepath.Dir(filepath.Dir(wt)), "..", ".git", "worktrees", "s1")
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte("/elsewhere/.git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, linked := MainCheckout(wt); linked {
		t.Fatal("a worktree whose backlink names another checkout is not linked")
	}
}

func TestSubfolderWorkbenchRegistersUnderTheRepositoryRoot(t *testing.T) {
	main, wt := linkedWorktree(t)
	sub := filepath.Join(wt, "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newFakeClaude()
	o := workbenchOpts(sub, f)
	o.NewFolder = true
	useClaudeConfig(t, main, map[string]any{"command": o.Bin, "args": []string{"mcp", "--workbench", "7"}}, "")
	if _, err := InstallWorkbench(context.Background(), o); err != nil || len(f.calls) != 0 {
		t.Fatalf("the root's entry is looked up by the repository root: err=%v calls=%v", err, f.calls)
	}
	useClaudeConfig(t, main, nil, "")
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || f.calls[0][0] != main {
		t.Fatalf("the add runs in the repository root %s: %v", main, f.calls)
	}
}

func TestClaudeUserConfigPathFollowsClaudeConfigDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/acme-claude")
	if got := ClaudeUserConfigPath(); got != "/tmp/acme-claude/.claude.json" {
		t.Fatalf("with CLAUDE_CONFIG_DIR: %q", got)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", "/tmp/acme-home")
	if got := ClaudeUserConfigPath(); got != "/tmp/acme-home/.claude.json" {
		t.Fatalf("without it: %q", got)
	}
}

func TestLinkedWorktreeLegacyServerForcesTheFullPath(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newFakeClaude()
	f.legacy[main] = true
	o := workbenchOpts(wt, f)
	path := filepath.Join(t.TempDir(), "claude.json")
	b, _ := json.Marshal(map[string]any{"projects": map[string]any{main: map[string]any{"mcpServers": map[string]any{
		WorkbenchMCPServerName: map[string]any{"command": o.Bin, "args": []string{"mcp", "--workbench", "7"}},
		LegacyMCPServerName:    map[string]any{"command": "/old", "args": []string{}},
	}}}})
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	prev := claudeConfigPath
	claudeConfigPath = func() string { return path }
	t.Cleanup(func() { claudeConfigPath = prev })
	f.registered[main] = o.mcpAddArgs()
	rep, err := InstallWorkbench(context.Background(), o)
	if err != nil || !rep.LegacyMCPRemoved || f.legacy[main] {
		t.Fatalf("the legacy registration must be cleaned: rep=%+v err=%v legacy=%v", rep, err, f.legacy[main])
	}
}

func TestLinkedWorktreeStaleEntryIsReplacedWithoutAWastedAdd(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newFakeClaude()
	o := workbenchOpts(wt, f)
	o.NewFolder = true
	stale := []string{"mcp", "add", "--scope", "local", WorkbenchMCPServerName, "--", "/tmp/moved/watchtower", "mcp", "--workbench", "7"}
	f.registered[main] = stale
	useClaudeConfig(t, main, map[string]any{"command": "/tmp/moved/watchtower", "args": []string{"mcp", "--workbench", "7"}}, "")
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	var verbs []string
	for _, c := range f.calls {
		if c[0] != main {
			t.Fatalf("every call runs in the main checkout: %v", c)
		}
		verbs = append(verbs, c[slices.Index(c, "mcp")+1])
	}
	if got := strings.Join(verbs, " "); !strings.HasPrefix(got, "get remove add") || strings.Count(got, "add") != 1 {
		t.Fatalf("want get, remove, one add: %v", f.calls)
	}
	if f.registered[main][6] != o.Bin {
		t.Fatalf("not replaced: %v", f.registered[main])
	}
}

func TestMainCheckoutAcceptsARelativeBacklink(t *testing.T) {
	main, wt := linkedWorktree(t)
	admin := filepath.Join(main, ".git", "worktrees", "s1")
	rel, err := filepath.Rel(admin, filepath.Join(wt, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(rel+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, linked := MainCheckout(wt); !linked || got != main {
		t.Fatalf("worktree.useRelativePaths layout: %q %v", got, linked)
	}
}

func TestLinkedWorktreeLegacyOnlyEntryTakesTheFullPath(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newFakeClaude()
	f.legacy[main] = true
	o := workbenchOpts(wt, f)
	o.NewFolder = true
	path := filepath.Join(t.TempDir(), "claude.json")
	b, _ := json.Marshal(map[string]any{"projects": map[string]any{main: map[string]any{"mcpServers": map[string]any{
		LegacyMCPServerName: map[string]any{"command": "/old", "args": []string{}},
	}}}})
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	prev := claudeConfigPath
	claudeConfigPath = func() string { return path }
	t.Cleanup(func() { claudeConfigPath = prev })
	rep, err := InstallWorkbench(context.Background(), o)
	if err != nil || !rep.MCPRegistered || !rep.LegacyMCPRemoved || f.legacy[main] {
		t.Fatalf("the old server must go: rep=%+v err=%v legacy=%v", rep, err, f.legacy[main])
	}
}

func TestLinkedWorktreeConfirmedEmptyMainTakesOneAddEvenWhenNotNew(t *testing.T) {
	main, wt := linkedWorktree(t)
	f := newFakeClaude()
	o := workbenchOpts(wt, f) // NewFolder false: a repaired existing worktree
	useClaudeConfig(t, main, nil, `{"projects":{}}`)
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || f.calls[0][0] != main || f.calls[0][3] != "add" {
		t.Fatalf("want one add in main, got %v", f.calls)
	}
}

func TestRelativeClaudeConfigDirSkipsTheFastPath(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "rel/dir")
	if got := claudeConfigPath(); got != "" {
		t.Fatalf("a relative CLAUDE_CONFIG_DIR cannot be identified: %q", got)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/tmp/acme-claude")
	if got := claudeConfigPath(); got != "/tmp/acme-claude/.claude.json" {
		t.Fatalf("absolute: %q", got)
	}
}

func TestRelativeClaudeConfigDirKeepsTheFolderUnredirected(t *testing.T) {
	_, wt := linkedWorktree(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "rel/dir")
	f := newFakeClaude()
	o := workbenchOpts(wt, f)
	o.NewFolder = true
	if _, err := InstallWorkbench(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) == 0 || f.calls[0][0] != wt {
		t.Fatalf("today's behaviour: claude runs in the worktree folder %s, got %v", wt, f.calls)
	}
}

func TestLegacyClaudeConfigFileMakesTheConfigUnknown(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if got := claudeConfigPath(); got != filepath.Join(home, ".claude.json") {
		t.Fatalf("no legacy file: %q", got)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(home, ".claude", ".config.json")
	if err := os.WriteFile(legacy, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := claudeConfigPath(); got == "" {
		t.Fatal("an empty legacy file is ignored")
	}
	if err := os.WriteFile(legacy, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := claudeConfigPath(); got != "" {
		t.Fatalf("a non-empty legacy file may be the active config: %q", got)
	}
}

func TestMainCheckoutBacklinkThroughASymlinkThenDotDot(t *testing.T) {
	main, wt := linkedWorktree(t)
	admin := filepath.Join(main, ".git", "worktrees", "s1")
	// <admin>/link -> the worktree's parent's child, so "link/../.." differs lexically from the OS walk.
	deepDir := filepath.Join(filepath.Dir(wt), "deep", "er")
	if err := os.MkdirAll(deepDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(deepDir, filepath.Join(admin, "link")); err != nil {
		t.Fatal(err)
	}
	// link/../s1/.git: the OS resolves link first, then "..", landing in deep/.
	if err := os.MkdirAll(filepath.Join(filepath.Dir(deepDir), "s1x"), 0o755); err != nil {
		t.Fatal(err)
	}
	rel := "link/../../s1/.git"
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(rel+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, linked := MainCheckout(wt); !linked || got != main {
		t.Fatalf("symlink then ..: %q %v", got, linked)
	}
}

// WorktreeOf tells a certain "no" from a look that failed.
func TestWorktreeOf(t *testing.T) {
	main, wt := linkedWorktree(t)
	other, otherWT := linkedWorktree(t)
	for name, c := range map[string]struct {
		folder, main string
		want         bool
	}{
		"its worktree":                  {wt, main, true},
		"a folder in its worktree":      {filepath.Join(wt, "pkg", "x"), main, true},
		"the repository itself":         {main, main, false},
		"another repository":            {other, main, false},
		"another repository's worktree": {otherWT, main, false},
		"no repository":                 {t.TempDir(), main, false},
	} {
		if got, err := WorktreeOf(c.folder, c.main); err != nil || got != c.want {
			t.Errorf("%s: %v %v, want %v", name, got, err, c.want)
		}
	}
	list := filepath.Join(main, ".git", "worktrees")
	for _, dir := range []string{wt, list} {
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		got, err := WorktreeOf(wt, main)
		_ = os.Chmod(dir, 0o755)
		if err == nil || got {
			t.Errorf("%s cannot be read: %v %v, want an error", filepath.Base(dir), got, err)
		}
	}
}

// A FIFO in the place of a git file is no worktree, and is not waited on: the
// caller may hold the trust lock.
func TestMainCheckoutDoesNotWaitOnAFIFO(t *testing.T) {
	for _, name := range []string{".git", "commondir", "gitdir"} {
		t.Run(name, func(t *testing.T) {
			main, wt := linkedWorktree(t)
			path := filepath.Join(wt, ".git")
			if name != ".git" {
				path = filepath.Join(main, ".git", "worktrees", "s1", name)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			done := make(chan bool, 1)
			go func() {
				_, linked := MainCheckout(wt)
				done <- linked
			}()
			select {
			case linked := <-done:
				if linked {
					t.Error("a FIFO made a linked worktree")
				}
			case <-time.After(5 * time.Second):
				t.Error("still waiting on the FIFO")
				f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0) // lets the reader end
				if err != nil {
					t.Fatal(err)
				}
				_ = f.Close()
				<-done
			}
		})
	}
}

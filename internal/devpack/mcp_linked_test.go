package devpack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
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
			if len(f.calls) != 1 || f.calls[0][0] != main || f.calls[0][3] != "add" {
				t.Fatalf("want one `claude mcp add` in the main checkout %s, got %v", main, f.calls)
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
	if got, linked := MainCheckout(sub); !linked || got != filepath.Join(main, "pkg", "x") {
		t.Fatalf("a folder below the worktree top keeps its relative path: %q %v", got, linked)
	}
	if _, linked := MainCheckout(main); linked {
		t.Fatal("a plain checkout is not linked")
	}
	if _, linked := MainCheckout(t.TempDir()); linked {
		t.Fatal("a folder outside git is not linked")
	}
}

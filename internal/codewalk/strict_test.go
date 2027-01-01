package codewalk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/gitbin"
)

// openRoot opens dir as the folder of a strict call.
func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

// plainDir is a temporary folder outside any repository.
func plainDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if gitbin.InsideRepository(dir) {
		t.Skip("the temp dir is inside a repository")
	}
	return dir
}

// gitStub is a locateGit whose git is the shell script body.
func gitStub(t *testing.T, body string) func() (string, bool) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() (string, bool) { return bin, true }
}

func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

// strictList is StrictFiles' sorted paths and the error that ended it.
func strictList(root *os.Root, locateGit func() (string, bool)) ([]string, error) {
	out := []string{}
	for f, err := range strictFiles(context.Background(), root, locateGit) {
		if err != nil {
			return out, err
		}
		out = append(out, f.Rel)
	}
	slices.Sort(out)
	return out, nil
}

func wantStrictList(t *testing.T, dir string, want ...string) {
	t.Helper()
	got, err := strictList(openRoot(t, dir), gitbin.Locate)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("StrictFiles = %q, %v; want %q", got, err, want)
	}
}

func TestStrictFiles_WhatGitCanAnswer(t *testing.T) {
	repo := t.TempDir()
	git := gitInit(t, repo)
	write(t, repo, ".gitignore", []byte("ignored/\n*.log\n"))
	write(t, repo, "a.go", []byte("package a\n"))
	write(t, repo, "debug.log", []byte("ignored\n"))
	write(t, repo, "ignored/x.go", []byte("package x\n"))
	write(t, repo, "ignored/part/kept.go", []byte("package x\n"))
	write(t, repo, "ignored/part/other.go", []byte("package x\n"))
	git("add", ".gitignore", "a.go")
	git("add", "-f", "ignored/part/kept.go")
	write(t, repo, "ignored/none/x.go", []byte("package x\n"))

	empty := t.TempDir()
	gitInit(t, empty)

	plain := plainDir(t)
	write(t, plain, ".gitignore", []byte("*.log\n"))
	write(t, plain, "debug.log", []byte("no ignore rules here\n"))
	write(t, plain, "src/a.go", []byte("package a\n"))
	write(t, plain, "node_modules/x.js", []byte("var x\n"))
	write(t, plain, "Node_Modules2/x.js", []byte("var x\n"))

	const ignoreFails = `case "$*" in *check-ignore*) exit 128;; *--get-regexp*) exit 1;; esac; exit 0`
	cases := []struct {
		name, dir string
		git       func() (string, bool)
		want      []string
		wantErr   error
	}{
		{"no repository", plain, gitbin.Locate, []string{".gitignore", "Node_Modules2/x.js", "debug.log", "src/a.go"}, nil},
		{"no repository, no git", plain, noGit, []string{".gitignore", "Node_Modules2/x.js", "debug.log", "src/a.go"}, nil},
		{"repository", repo, gitbin.Locate, []string{".gitignore", "a.go", "ignored/part/kept.go"}, nil},
		{"git missing", repo, noGit, nil, ErrGit},
		{"git exit 128", repo, gitStub(t, "echo 'fatal: no' >&2; exit 128\n"), nil, ErrGit},
		{"empty list, check-ignore fails", repo, gitStub(t, ignoreFails), nil, ErrGit},
		{"ignored folder", filepath.Join(repo, "ignored", "none"), gitbin.Locate, nil, ErrFolderIgnored},
		{"empty repository", empty, gitbin.Locate, nil, nil},
		{"ignored folder, one tracked file", filepath.Join(repo, "ignored", "part"), gitbin.Locate, []string{"kept.go"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := strictList(openRoot(t, tc.dir), tc.git)
			if !errors.Is(err, tc.wantErr) || !slices.Equal(got, tc.want) {
				t.Errorf("StrictFiles = %q, %v; want %q, %v", got, err, tc.want, tc.wantErr)
			}
		})
	}

	// Reading one path gives the same refusal as the list.
	for _, tc := range []struct {
		name, dir, rel string
		git            func() (string, bool)
		wantErr        error
	}{
		{"git missing", repo, "a.go", noGit, ErrGit},
		{"git exit 128", repo, "a.go", gitStub(t, "exit 128\n"), ErrGit},
		{"ignored folder", filepath.Join(repo, "ignored", "none"), "x.go", gitbin.Locate, ErrFolderIgnored},
		{"ignored folder, one tracked file", filepath.Join(repo, "ignored", "part"), "other.go", gitbin.Locate, ErrNotListed},
	} {
		if got, err := strictResolve(context.Background(), openRoot(t, tc.dir), tc.rel, tc.git); got != "" || !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: StrictResolve(%q) = %q, %v; want %v", tc.name, tc.rel, got, err, tc.wantErr)
		}
	}
}

func TestStrictFiles_NoLinksNoHiddenNames(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "secret.txt", []byte("secret\n"))
	repo := t.TempDir()
	git := gitInit(t, repo)
	write(t, repo, ".gitignore", []byte("*.log\n"))
	write(t, repo, "src/a.txt", []byte("a\n"))
	write(t, repo, "debug.log", []byte("ignored\n"))
	write(t, repo, "node_modules/x.js", []byte("var x\n"))
	write(t, repo, "gone.txt", []byte("tracked, then deleted\n"))
	write(t, repo, "moved/x.txt", []byte("tracked under a folder that becomes a link\n"))
	symlink(t, "src/a.txt", filepath.Join(repo, "to-listed"))
	symlink(t, "debug.log", filepath.Join(repo, "to-ignored"))
	symlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(repo, "to-outside"))
	symlink(t, "src", filepath.Join(repo, "to-folder"))
	git("add", "-A")
	if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(repo, "moved"), filepath.Join(repo, ".build")); err != nil {
		t.Fatal(err)
	}
	symlink(t, ".build", filepath.Join(repo, "moved"))

	wantStrictList(t, repo, ".gitignore", "src/a.txt")
}

func TestStrictFiles_SubfolderAndLinkedRoot(t *testing.T) {
	repo := t.TempDir()
	git := gitInit(t, repo)
	write(t, repo, ".gitignore", []byte("*.log\n"))
	write(t, repo, "top.go", []byte("package top\n"))
	write(t, repo, "app/main.go", []byte("package main\n"))
	write(t, repo, "app/sub/new.go", []byte("package sub\n"))
	write(t, repo, "app/debug.log", []byte("ignored\n"))
	git("add", "app/main.go")
	link := filepath.Join(plainDir(t), "link")
	symlink(t, filepath.Join(repo, "app"), link)

	for _, dir := range []string{filepath.Join(repo, "app"), link} {
		wantStrictList(t, dir, "main.go", "sub/new.go")
		root := openRoot(t, dir)
		if got, err := StrictResolve(context.Background(), root, "sub/new.go"); got != "sub/new.go" || err != nil {
			t.Errorf("StrictResolve(sub/new.go) = %q, %v", got, err)
		}
		if got, err := StrictResolve(context.Background(), root, "debug.log"); !errors.Is(err, ErrNotListed) {
			t.Errorf("StrictResolve(debug.log) = %q, %v; want ErrNotListed", got, err)
		}
	}
}

func TestStrictResolve(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "secret.txt", []byte("secret\n"))
	repo := t.TempDir()
	git := gitInit(t, repo)
	write(t, repo, ".gitignore", []byte("*.log\ndist/\n"))
	names := []string{"src/a.txt", "w[1]/a*.txt", "a b.txt", "é.txt", ":(glob)x.txt"}
	for _, n := range names {
		write(t, repo, n, []byte("text\n"))
	}
	// Names the special ones would match if git read them as patterns.
	write(t, repo, "w1/abc.txt", []byte("text\n"))
	write(t, repo, "debug.log", []byte("ignored\n"))
	write(t, repo, "dist/new.js", []byte("var x\n"))
	write(t, repo, "dist/kept.js", []byte("var x\n"))
	write(t, repo, "blob.bin", []byte("a\x00b"))
	git("add", "-f", "dist/kept.js")
	link := func(target, name string) { symlink(t, target, filepath.Join(repo, name)) }
	link("src/a.txt", "to-a")
	link("to-a", "to-a-twice")
	link("src", "to-src")
	link(filepath.Join(repo, "src"), "abs-src")
	link("debug.log", "to-log")
	link("dist/new.js", "to-new")
	link(".git/config", "to-config")
	link(filepath.Join(outside, "secret.txt"), "to-secret")
	link(outside, "to-outside")
	link("..", "to-parent")
	link(".", "to-self")
	link("loop", "loop")
	link("missing", "dangling")

	root := openRoot(t, repo)
	cases := []struct {
		rel, want string
		wantErr   error
	}{
		{"../x", "", ErrOutside},
		{"src/../../x", "", ErrOutside},
		{"/etc/hosts", "", ErrOutside},
		{filepath.Join(repo, "src/a.txt"), "", ErrOutside},
		{".", "", ErrOutside},
		{"", "", ErrOutside},
		{"to-self", "", ErrOutside},
		{"to-secret", "", ErrOutside},
		{"to-outside/secret.txt", "", ErrOutside},
		{"to-parent/x", "", ErrOutside},
		{"debug.log", "", ErrNotListed},
		{"dist/new.js", "", ErrNotListed},
		{".git/config", "", ErrNotListed},
		{"to-log", "", ErrNotListed},
		{"to-new", "", ErrNotListed},
		{"to-config", "", ErrNotListed},
		{"loop", "", ErrNotListed},
		{"src", "", ErrSkipped},
		{"blob.bin", "", ErrSkipped},
		{"missing", "", fs.ErrNotExist},
		{"src/a.txt/x", "", fs.ErrNotExist},
		{"dangling", "", fs.ErrNotExist},
		{"a\x00b", "", fs.ErrNotExist},
		{"to-a", "src/a.txt", nil},
		{"to-a-twice", "src/a.txt", nil},
		{"to-src/a.txt", "src/a.txt", nil},
		{"abs-src/a.txt", "src/a.txt", nil},
		{"./src//a.txt", "src/a.txt", nil},
		{"dist/kept.js", "dist/kept.js", nil},
	}
	for _, n := range names {
		cases = append(cases, struct {
			rel, want string
			wantErr   error
		}{n, n, nil})
	}
	for _, tc := range cases {
		got, err := StrictResolve(context.Background(), root, tc.rel)
		if got != tc.want || !errors.Is(err, tc.wantErr) {
			t.Errorf("StrictResolve(%q) = %q, %v; want %q, %v", tc.rel, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestStrictResolve_OtherSpellingIsRefused(t *testing.T) {
	fill := func(dir string) {
		write(t, dir, "local.env", []byte("KEY=1\n"))
		write(t, dir, "node_modules/x.js", []byte("var x\n"))
		write(t, dir, "src/a.txt", []byte("a\n"))
	}
	repo := t.TempDir()
	gitInit(t, repo)
	write(t, repo, ".gitignore", []byte("local.env\n"))
	fill(repo)
	// git told that the disk tells letter cases apart, whatever it does.
	sensitive := t.TempDir()
	git := gitInit(t, sensitive)
	git("config", "core.ignorecase", "false")
	write(t, sensitive, ".gitignore", []byte("local.env\nprivate/\n"))
	fill(sensitive)
	plain := plainDir(t)
	fill(plain)
	for _, dir := range []string{repo, sensitive, plain} {
		write(t, dir, "private/key.txt", []byte("key\n"))
	}

	for name, dir := range map[string]string{"repository": repo, "case-sensitive repository": sensitive, "no repository": plain} {
		root := openRoot(t, dir)
		for _, rel := range []string{"LOCAL.ENV", ".GIT/config", "Node_Modules/x.js", "SRC/a.txt", "src/A.TXT", "PRIVATE/key.txt"} {
			if got, err := StrictResolve(context.Background(), root, rel); err == nil {
				t.Errorf("%s: StrictResolve(%q) = %q, want an error", name, rel, got)
			}
		}
		if got, err := StrictResolve(context.Background(), root, "src/a.txt"); got != "src/a.txt" || err != nil {
			t.Errorf("%s: StrictResolve(src/a.txt) = %q, %v", name, got, err)
		}
	}

	// A hidden folder that the disk itself spells another way.
	odd := plainDir(t)
	write(t, odd, "Node_Modules/x.js", []byte("var x\n"))
	write(t, odd, "a.txt", []byte("a\n"))
	wantStrictList(t, odd, "a.txt")
	if got, err := StrictResolve(context.Background(), openRoot(t, odd), "Node_Modules/x.js"); !errors.Is(err, ErrNotListed) {
		t.Errorf("StrictResolve(Node_Modules/x.js) = %q, %v; want ErrNotListed", got, err)
	}
}

func TestStrictResolve_NestedRepository(t *testing.T) {
	module := t.TempDir()
	git := gitInit(t, module)
	write(t, module, "in.txt", []byte("in\n"))
	git("add", "-A")
	git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "in")

	repo := t.TempDir()
	git = gitInit(t, repo)
	write(t, repo, "a.txt", []byte("a\n"))
	git("-c", "protocol.file.allow=always", "submodule", "add", "-q", module, "sub")
	plain := plainDir(t)
	write(t, plain, "a.txt", []byte("a\n"))
	for _, dir := range []string{repo, plain} {
		write(t, dir, "nested/own.txt", []byte("own\n"))
		gitInit(t, filepath.Join(dir, "nested"))
	}

	wantStrictList(t, repo, ".gitmodules", "a.txt")
	wantStrictList(t, plain, "a.txt")
	for _, tc := range []struct{ dir, rel string }{{repo, "sub/in.txt"}, {repo, "nested/own.txt"}, {plain, "nested/own.txt"}} {
		if got, err := StrictResolve(context.Background(), openRoot(t, tc.dir), tc.rel); !errors.Is(err, ErrNotListed) {
			t.Errorf("StrictResolve(%q) = %q, %v; want ErrNotListed", tc.rel, got, err)
		}
	}
}

func TestStrictAgree(t *testing.T) {
	const decomposed = "o\u0308.txt" // git on macOS prints it composed
	fill := func(t *testing.T, dir string) {
		outside := t.TempDir()
		write(t, outside, "secret.txt", []byte("secret\n"))
		for _, n := range []string{
			"a.txt", "src/a.txt", "src/deep/b.go", "w[1]/a*.txt", "a b.txt", "é.txt", decomposed, "line\nbreak.txt",
			"debug.log", "dist/new.js", "dist/kept.js", "node_modules/x.js", "src/Node_Modules/y.js", ".build/z.o",
			"nested/own.txt",
		} {
			write(t, dir, n, []byte("text\n"))
		}
		write(t, dir, ".gitignore", []byte("*.log\ndist/\n"))
		write(t, dir, "empty.txt", nil)
		write(t, dir, "blob.bin", []byte{0})
		write(t, dir, "big.txt", bytes.Repeat([]byte("a"), MaxSearchBytes+1))
		mkfifo(t, filepath.Join(dir, "pipe"))
		symlink(t, "src", filepath.Join(dir, "to-src"))
		symlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(dir, "to-secret"))
		gitInit(t, filepath.Join(dir, "nested"))
	}
	agree := func(t *testing.T, dir string, wantListed, wantRefused []string) {
		root := openRoot(t, dir)
		listed, err := strictList(root, gitbin.Locate)
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range listed {
			if i > 0 && listed[i-1] == p {
				t.Errorf("%q is listed twice", p)
			}
			if got, err := StrictResolve(context.Background(), root, p); got != p || err != nil {
				t.Errorf("listed %q, but StrictResolve = %q, %v", p, got, err)
			}
		}
		for _, p := range wantListed {
			if !slices.Contains(listed, p) {
				t.Errorf("%q is not listed", p)
			}
		}
		var refused []string
		err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil || d.Type()&fs.ModeSymlink != 0 || slices.Contains(listed, rel) {
				return err
			}
			refused = append(refused, rel)
			if got, err := StrictResolve(context.Background(), root, rel); err == nil {
				t.Errorf("%q is not listed, but StrictResolve = %q", rel, got)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range wantRefused {
			if !slices.Contains(refused, p) {
				t.Errorf("%q is on disk and was not refused", p)
			}
		}
	}
	both := []string{"a.txt", "src/deep/b.go", "w[1]/a*.txt", "a b.txt", "é.txt", "line\nbreak.txt", "empty.txt", "dist/kept.js"}
	never := []string{"node_modules/x.js", "src/Node_Modules/y.js", ".build/z.o", "nested/own.txt", "blob.bin", "big.txt", "pipe", "src"}

	t.Run("repository", func(t *testing.T) {
		repo := t.TempDir()
		git := gitInit(t, repo)
		fill(t, repo)
		write(t, repo, "gone.txt", []byte("deleted\n"))
		write(t, repo, "Renamed.txt", []byte("tracked in another letter case\n"))
		git("add", "-f", "a.txt", "gone.txt", "Renamed.txt", "dist/kept.js", "node_modules/x.js", "to-src")
		if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(repo, "Renamed.txt"), filepath.Join(repo, "renamed.txt")); err != nil {
			t.Fatal(err)
		}
		agree(t, repo, both, append([]string{"debug.log", "dist/new.js", ".git/config"}, never...))
	})
	t.Run("repository that does not compose names", func(t *testing.T) {
		repo := t.TempDir()
		git := gitInit(t, repo)
		git("config", "core.precomposeunicode", "false")
		const hidden = "se\u0301cret"
		fill(t, repo)
		write(t, repo, ".gitignore", []byte("*.log\ndist/\n"+hidden+"/\n"))
		write(t, repo, hidden+"/key.txt", []byte("key\n"))
		git("add", "-f", "dist/kept.js")
		agree(t, repo, append([]string{decomposed}, both...), append([]string{hidden + "/key.txt"}, never...))
		if got, err := StrictResolve(context.Background(), openRoot(t, repo), "s\u00e9cret/key.txt"); err == nil {
			t.Errorf("the other spelling of an ignored file: StrictResolve = %q", got)
		}
	})
	for _, below := range []string{".", "src"} {
		t.Run("sparse checkout, root "+below, func(t *testing.T) {
			dir := filepath.Join(sparseRepo(t), below)
			a, _ := filepath.Rel(below, "src/a.txt")
			key, _ := filepath.Rel(below, "src/my.key")
			agree(t, dir, []string{a}, []string{key})
		})
	}
	t.Run("folder in another letter case than tracked", func(t *testing.T) {
		agree(t, recasedRepo(t), []string{"Src/a.txt", "src/new.txt"}, []string{"src/a.txt", "src/my.key"})
		// Below the folder git has no name for the tracked file.
		agree(t, filepath.Join(recasedRepo(t), "src"), []string{"new.txt"}, []string{"a.txt", "my.key"})
	})
	t.Run("no repository", func(t *testing.T) {
		plain := plainDir(t)
		fill(t, plain)
		agree(t, plain, append([]string{"debug.log", "dist/new.js", decomposed}, both...), never)
	})
}

// commitRules makes dir a repository whose committed .gitignore files ignore
// *.key everywhere and *.pem in src, with one text file in src and in lib.
func commitRules(t *testing.T, dir string) (git func(args ...string)) {
	t.Helper()
	git = gitInit(t, dir)
	write(t, dir, ".gitignore", []byte("*.key\n"))
	write(t, dir, "src/.gitignore", []byte("*.pem\n"))
	write(t, dir, "src/a.txt", []byte("a\n"))
	write(t, dir, "lib/b.txt", []byte("b\n"))
	git("add", "-A")
	git("-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "-m", "x")
	return git
}

// sparseRepo has its root .gitignore only in the index: the sparse checkout
// leaves it off the disk. src/my.key is ignored by it.
func sparseRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git := commitRules(t, repo)
	git("sparse-checkout", "set", "--no-cone", "/src/")
	if _, err := os.Lstat(filepath.Join(repo, ".gitignore")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf(".gitignore is still on disk (%v)", err)
	}
	write(t, repo, "src/my.key", []byte("key\n"))
	return repo
}

// recasedRepo tracks Src/a.txt while the disk's folder is src.
func recasedRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git := gitInit(t, repo)
	write(t, repo, ".gitignore", []byte("*.key\n"))
	write(t, repo, "Src/a.txt", []byte("a\n"))
	if _, err := os.Lstat(filepath.Join(repo, "src")); err != nil {
		t.Skip("the disk tells letter case apart")
	}
	git("config", "core.ignorecase", "true")
	git("add", "-A")
	if err := os.Rename(filepath.Join(repo, "Src"), filepath.Join(repo, "src")); err != nil {
		t.Fatal(err)
	}
	write(t, repo, "src/new.txt", []byte("new\n"))
	write(t, repo, "src/my.key", []byte("key\n"))
	return repo
}

// Ignore rules that a sparse checkout keeps only in the index still hide
// files, whichever folder of the repository is asked about.
func TestStrict_RulesOnlyInTheIndex(t *testing.T) {
	check := func(t *testing.T, dir, ignored string, want ...string) {
		t.Helper()
		wantStrictList(t, dir, want...)
		root := openRoot(t, dir)
		if got, err := StrictResolve(context.Background(), root, ignored); !errors.Is(err, ErrNotListed) {
			t.Errorf("StrictResolve(%q) = %q, %v; want ErrNotListed", ignored, got, err)
		}
		for _, rel := range want {
			if got, err := StrictResolve(context.Background(), root, rel); got != rel || err != nil {
				t.Errorf("StrictResolve(%q) = %q, %v", rel, got, err)
			}
		}
	}
	checkBoth := func(t *testing.T, repo string) {
		t.Helper()
		check(t, repo, "src/my.key", "src/.gitignore", "src/a.txt")
		check(t, filepath.Join(repo, "src"), "my.key", ".gitignore", "a.txt")
	}
	t.Run("repository", func(t *testing.T) { checkBoth(t, sparseRepo(t)) })
	t.Run("linked worktree", func(t *testing.T) {
		repo := t.TempDir()
		commitRules(t, repo)("worktree", "add", "-q", "wt", "-b", "wt")
		wt := filepath.Join(repo, "wt")
		inWorktree(t, wt)("sparse-checkout", "set", "--no-cone", "/src/")
		write(t, wt, "src/my.key", []byte("key\n"))
		checkBoth(t, wt)
	})
	t.Run("submodule", func(t *testing.T) {
		from, super := t.TempDir(), t.TempDir()
		commitRules(t, from)
		gitInit(t, super)("-c", "protocol.file.allow=always", "submodule", "add", "-q", from, "sub")
		sub := filepath.Join(super, "sub")
		inWorktree(t, sub)("sparse-checkout", "set", "--no-cone", "/src/")
		write(t, sub, "src/my.key", []byte("key\n"))
		checkBoth(t, sub)
	})
	t.Run("a folder's own rules", func(t *testing.T) {
		repo := t.TempDir()
		commitRules(t, repo)("sparse-checkout", "set", "--no-cone", "/src/a.txt")
		write(t, repo, "src/deep/x.pem", []byte("key\n"))
		write(t, repo, "src/deep/new.txt", []byte("new\n"))
		check(t, repo, "src/deep/x.pem", "src/a.txt", "src/deep/new.txt")
		check(t, filepath.Join(repo, "src/deep"), "x.pem", "new.txt")
	})
	t.Run("sparse index", func(t *testing.T) {
		repo := t.TempDir()
		commitRules(t, repo)("sparse-checkout", "set", "--cone", "--sparse-index", "lib")
		write(t, repo, "src/deep/x.pem", []byte("key\n"))
		write(t, repo, "src/deep/new.txt", []byte("new\n"))
		check(t, repo, "src/deep/x.pem", ".gitignore", "lib/b.txt", "src/deep/new.txt")
		check(t, filepath.Join(repo, "src/deep"), "x.pem", "new.txt")
	})
}

// inWorktree is a git runner for a folder that is already a checkout.
func inWorktree(t *testing.T, dir string) func(args ...string) {
	t.Helper()
	info, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf(".git of %s is not a file: %v", dir, err)
	}
	return gitInit(t, dir) // git init on a checkout changes nothing
}

// A folder whose letter case changed on disk since it was tracked: git lists
// its files under the tracked name, and only that name resolves.
func TestStrict_FolderInAnotherLetterCase(t *testing.T) {
	repo := recasedRepo(t)
	wantStrictList(t, repo, ".gitignore", "Src/a.txt", "src/new.txt")
	root := openRoot(t, repo)
	for rel, want := range map[string]error{"Src/a.txt": nil, "src/new.txt": nil, "src/a.txt": ErrNotListed, "Src/new.txt": ErrNotListed, "src/my.key": ErrNotListed} {
		if _, err := StrictResolve(context.Background(), root, rel); !errors.Is(err, want) {
			t.Errorf("StrictResolve(%q) err = %v, want %v", rel, err, want)
		}
	}
}

// hangingGit is a git stub that hangs in a process group of its own: it runs
// start, reports that it is ready, then runs hang; it answers the filter
// listing (exit 1: no filter driver configured). started yields its pid, also
// its group's id, and gone is closed when no process of the group is left. The
// cleanup kills the group and waits for it.
func hangingGit(t *testing.T, start, hang string) (stub func() (string, bool), started <-chan int, gone <-chan struct{}) {
	t.Helper()
	fifo := filepath.Join(t.TempDir(), "alive")
	mkfifo(t, fifo)
	// Every process of the group holds the pipe's write end as fd 9.
	stub = gitStub(t, `case "$*" in *--get-regexp*) exit 1;; esac
if [ -z "$STUB_GROUP" ]; then STUB_GROUP=1 exec perl -e 'setpgrp(0, 0); exec @ARGV' "$0" "$@"; fi
exec 9> '`+fifo+`'
`+start+`
echo $$ >&9
`+hang+"\n")
	pids, ended := make(chan int, 1), make(chan struct{})
	var group atomic.Int64
	go func() {
		defer close(ended)
		f, err := os.Open(fifo) // waits for the stub, or for the cleanup
		if err != nil {
			return
		}
		defer f.Close()
		var pid int
		if _, err := fmt.Fscanln(f, &pid); err != nil {
			return
		}
		group.Store(int64(pid))
		pids <- pid
		_, _ = io.Copy(io.Discard, f)
	}()
	t.Cleanup(func() {
		if w, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
			w.Close() // releases a reader the stub never reached
		}
		if pid := int(group.Load()); pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("a process of the git stub is still there")
		}
	})
	return stub, pids, ended
}

// A cancelled call returns at once and leaves no git behind, also when
// something git started still holds its output.
func TestStrictFiles_CancelStopsGit(t *testing.T) {
	for _, tc := range []struct {
		name, start, hang string
		leftover          bool
	}{
		{"git hangs", "", "exec sleep 60", false},
		{"its output is held", "sleep 60 &", "wait", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			write(t, repo, ".git/HEAD", []byte("ref: refs/heads/main\n"))
			write(t, repo, "a.txt", []byte("a\n"))
			stub, started, gone := hangingGit(t, tc.start, tc.hang)
			root := openRoot(t, repo)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			done := make(chan error, 1)
			go func() {
				var last error
				for _, err := range strictFiles(ctx, root, stub) {
					last = err
				}
				done <- last
			}()
			select {
			case <-started:
			case err := <-done:
				t.Fatalf("ended before the stub hung: %v", err)
			case <-time.After(20 * time.Second):
				t.Fatal("the stub did not start")
			}

			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) || errors.Is(err, ErrGit) {
					t.Errorf("err = %v, want context.Canceled", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("still running 2 s after the cancel")
			}
			if tc.leftover {
				return // git's own child: the cleanup ends it
			}
			select {
			case <-gone:
			case <-time.After(2 * time.Second):
				t.Error("git is still there after the call returned")
			}
		})
	}
}

// One file may be asked for in either Unicode normalisation: the answer is
// the list's, whatever core.precomposeunicode makes git print.
func TestStrictResolve_OtherNormalisation(t *testing.T) {
	const composed, decomposed = "s\u00e9cret", "se\u0301cret"
	for _, precompose := range []string{"true", "false", "unset"} {
		for _, onDisk := range []string{composed, decomposed} {
			t.Run(fmt.Sprintf("%s, disk %+q", precompose, onDisk), func(t *testing.T) {
				repo := t.TempDir()
				git := gitInit(t, repo)
				git("config", "core.precomposeunicode", "true")
				if precompose == "unset" {
					git("config", "--unset", "core.precomposeunicode")
				} else {
					git("config", "core.precomposeunicode", precompose)
				}
				write(t, repo, ".gitignore", []byte(onDisk+"/\n"+onDisk+".log\n"))
				write(t, repo, onDisk+"/key.txt", []byte("key\n"))
				write(t, repo, onDisk+"-open/a.txt", []byte("a\n"))
				write(t, repo, "src/"+onDisk+".txt", []byte("a\n"))
				write(t, repo, "src/"+onDisk+".log", []byte("a\n"))
				write(t, repo, onDisk+"-tracked/"+onDisk+".txt", []byte("a\n"))
				git("add", onDisk+"-tracked")
				root := openRoot(t, repo)
				listed, err := strictList(root, gitbin.Locate)
				if err != nil {
					t.Fatal(err)
				}
				// git told to compose names may miss a decomposed rule: then
				// the file is not ignored, for the list and for one path.
				if (precompose != "true" || onDisk == composed) && slices.ContainsFunc(listed, func(p string) bool { return strings.HasSuffix(p, "/key.txt") || strings.HasSuffix(p, ".log") }) {
					t.Errorf("StrictFiles lists the ignored file: %+q", listed)
				}
				if len(listed) < 4 {
					t.Errorf("StrictFiles = %+q, want .gitignore and the three files not ignored", listed)
				}
				for _, dir := range []string{composed, decomposed} {
					for _, rel := range []string{
						dir + "/key.txt", dir + "-open/a.txt", "src/" + dir + ".txt", "src/" + dir + ".log",
						dir + "-tracked/" + composed + ".txt", dir + "-tracked/" + decomposed + ".txt",
					} {
						got, err := StrictResolve(context.Background(), root, rel)
						if slices.Contains(listed, rel) {
							if got != rel || err != nil {
								t.Errorf("listed %+q, but StrictResolve = %+q, %v", rel, got, err)
							}
						} else if err == nil {
							t.Errorf("%+q is not listed, but StrictResolve = %+q", rel, got)
						}
					}
				}
			})
		}
	}
}

// The caller's pathspec settings do not reach git.
func TestStrictResolve_InheritedPathspecSettings(t *testing.T) {
	repo := t.TempDir()
	gitInit(t, repo)
	write(t, repo, "src/a.txt", []byte("a\n"))
	root := openRoot(t, repo)
	for _, name := range []string{"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "1")
			if got, err := StrictResolve(context.Background(), root, "src/a.txt"); got != "src/a.txt" || err != nil {
				t.Errorf("StrictResolve(src/a.txt) = %q, %v", got, err)
			}
		})
	}
}

// An ignored file is refused as ignored, not for its content.
func TestStrictResolve_IgnoredBeforeContent(t *testing.T) {
	repo := t.TempDir()
	gitInit(t, repo)
	write(t, repo, ".gitignore", []byte("*.log\n"))
	write(t, repo, "bin.log", []byte{0})
	write(t, repo, "big.log", bytes.Repeat([]byte("a"), MaxSearchBytes+1))
	write(t, repo, "dir.log/a.txt", []byte("a\n"))
	write(t, repo, "blob.bin", []byte{0})
	root := openRoot(t, repo)
	for rel, want := range map[string]error{"bin.log": ErrNotListed, "dir.log": ErrNotListed, "big.log": ErrNotListed, "blob.bin": ErrSkipped} {
		if got, err := StrictResolve(context.Background(), root, rel); got != "" || !errors.Is(err, want) {
			t.Errorf("StrictResolve(%q) = %q, %v; want %v", rel, got, err, want)
		}
	}
}

// A refused path does not cost a listing of the whole folder.
func TestStrictResolve_RefusalListsOnePath(t *testing.T) {
	bin, ok := gitbin.Locate()
	if !ok {
		t.Skip("no git")
	}
	repo := t.TempDir()
	gitInit(t, repo)
	write(t, repo, ".gitignore", []byte("*.log\n"))
	write(t, repo, "a.log", []byte("a\n"))
	calls := filepath.Join(t.TempDir(), "calls")
	stub := gitStub(t, fmt.Sprintf("echo \"$*\" >> '%s'\nexec '%s' \"$@\"\n", calls, bin))
	if _, err := strictResolve(context.Background(), openRoot(t, repo), "a.log", stub); !errors.Is(err, ErrNotListed) {
		t.Fatalf("err = %v, want ErrNotListed", err)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	listings := 0
	for line := range strings.Lines(string(log)) {
		if strings.Contains(line, "ls-files") {
			listings++
			if !strings.Contains(line, ":(literal)a.log") {
				t.Errorf("the whole folder was listed: git %s", line)
			}
		}
	}
	if listings != 1 {
		t.Errorf("%d listings, want 1:\n%s", listings, log)
	}
}

// A pipe in a folder's place fails the read instead of blocking it.
func TestReadNames_PipeDoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	mkfifo(t, filepath.Join(dir, "pipe"))
	root := openRoot(t, dir)
	done := make(chan error, 1)
	go func() {
		_, err := readNames(root, "pipe")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a pipe was read as a folder")
		}
	case <-time.After(2 * time.Second):
		t.Error("the open blocks on the pipe")
		if w, err := os.OpenFile(filepath.Join(dir, "pipe"), os.O_RDWR, 0); err == nil {
			w.Close()
		}
	}
}

func TestOpenText(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.txt", []byte("text\n"))
	write(t, dir, "empty.txt", nil)
	write(t, dir, "max.txt", bytes.Repeat([]byte("a"), MaxSearchBytes))
	write(t, dir, "over.txt", bytes.Repeat([]byte("a"), MaxSearchBytes+1))
	nulAt := func(i int) []byte {
		b := bytes.Repeat([]byte("a"), headBytes+10)
		b[i] = 0
		return b
	}
	write(t, dir, "nul-in.txt", nulAt(8191))
	write(t, dir, "nul-after.txt", nulAt(8192))
	write(t, dir, "sub/a.txt", []byte("inside\n"))
	mkfifo(t, filepath.Join(dir, "pipe"))
	root := openRoot(t, dir)

	for _, tc := range []struct {
		rel     string
		size    int64
		wantErr error
	}{
		{"a.txt", 5, nil},
		{"empty.txt", 0, nil},
		{"max.txt", MaxSearchBytes, nil},
		{"nul-after.txt", headBytes + 10, nil},
		{"over.txt", 0, ErrSkipped},
		{"nul-in.txt", 0, ErrSkipped},
		{"sub", 0, ErrSkipped},
		{"missing", 0, fs.ErrNotExist},
	} {
		f, info, err := OpenText(root, tc.rel)
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("OpenText(%q) err = %v, want %v", tc.rel, err, tc.wantErr)
		}
		if err != nil {
			if f != nil || info != nil {
				t.Errorf("OpenText(%q) returned a handle with an error", tc.rel)
			}
			continue
		}
		n, err := io.Copy(io.Discard, f)
		if err != nil || n != tc.size || info.Size() != tc.size {
			t.Errorf("OpenText(%q): read %d bytes from the handle, info says %d, %v; want %d", tc.rel, n, info.Size(), err, tc.size)
		}
		f.Close()
	}

	done := make(chan error, 1)
	go func() {
		_, _, err := OpenText(root, "pipe")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrSkipped) {
			t.Errorf("OpenText(pipe) err = %v, want ErrSkipped", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OpenText hangs on a named pipe")
	}

	// The folder of a checked path is swapped for a link leading out.
	outside := t.TempDir()
	write(t, outside, "a.txt", []byte("outside\n"))
	if err := os.Rename(filepath.Join(dir, "sub"), filepath.Join(dir, "was-sub")); err != nil {
		t.Fatal(err)
	}
	symlink(t, outside, filepath.Join(dir, "sub"))
	if f, _, err := OpenText(root, "sub/a.txt"); err == nil {
		f.Close()
		t.Error("OpenText followed a link out of the folder")
	}
}

// git reads a leading ":" in a path as pathspec magic: asked about ":secret"
// it would answer about "secret".
func TestStrictMissing_ColonNameIsLiteral(t *testing.T) {
	repo := t.TempDir()
	git := gitInit(t, repo)
	write(t, repo, ".gitignore", []byte(":secret\n"))
	write(t, repo, ":secret", []byte("TOKEN\n"))
	git("add", "-f", "--", "./:secret")
	git("rm", "-q", "-f", "--", "./:secret")
	root := openRoot(t, repo)
	if got, err := StrictMissing(context.Background(), root, ":secret"); !errors.Is(err, ErrNotListed) {
		t.Errorf("StrictMissing(:secret) = %q, %v; want %v", got, err, ErrNotListed)
	}
	if got, err := StrictMissing(context.Background(), root, "secret"); got != "secret" || err != nil {
		t.Errorf("StrictMissing(secret) = %q, %v", got, err)
	}
	got := Ignored(context.Background(), repo, []string{":secret", "./:secret", "secret"})
	if len(got) != 2 || got["secret"] {
		t.Errorf("Ignored = %v, want the two spellings of :secret", got)
	}
}

// In a partial clone git fetches a blob it lacks unless told not to.
func TestStrict_GitNeverFetches(t *testing.T) {
	repo := t.TempDir()
	gitInit(t, repo)
	write(t, repo, "a.txt", []byte("a\n"))
	bin, _ := gitbin.Locate()
	log := filepath.Join(t.TempDir(), "log")
	stub := gitStub(t, `echo "$GIT_NO_LAZY_FETCH,${GIT_ALLOW_PROTOCOL-unset}, $*" >> '`+log+`'; exec '`+bin+`' "$@"`)
	t.Setenv("GIT_NO_LAZY_FETCH", "0")
	t.Setenv("GIT_ALLOW_PROTOCOL", "https")
	root := openRoot(t, repo)
	if _, err := strictResolve(context.Background(), root, "a.txt", stub); err != nil {
		t.Fatal(err)
	}
	if _, err := strictMissing(context.Background(), root, "gone.txt", stub); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for line := range strings.Lines(string(raw)) {
		for _, command := range []string{" ls-files ", " check-ignore "} {
			if !strings.Contains(line, command) {
				continue
			}
			seen[command] = true
			if !strings.HasPrefix(line, "1,, ") {
				t.Errorf("git may fetch: %s", line)
			}
		}
	}
	if len(seen) != 2 {
		t.Errorf("want ls-files and check-ignore, git ran:\n%s", raw)
	}
}

// TestStrictMissing: a path where nothing is passes only where a file would
// be listed.
func TestStrictMissing(t *testing.T) {
	outside := t.TempDir()
	for _, repo := range []bool{true, false} {
		dir := plainDir(t)
		if repo {
			gitInit(t, dir)
			write(t, dir, ".gitignore", []byte("*.log\nbuild/\n"))
		}
		write(t, dir, "sub/there.txt", []byte("x"))
		if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(outside, "none"), filepath.Join(dir, "dangling")); err != nil {
			t.Fatal(err)
		}
		root := openRoot(t, dir)
		for rel, want := range map[string]error{
			"gone.txt":      nil,
			"sub/gone.txt":  nil,
			"no/gone.txt":   nil,
			"../gone.txt":   ErrOutside,
			".":             ErrNotListed,
			"sub/there.txt": ErrNotListed,
			"sub":           ErrNotListed,
			"link/gone.txt": ErrNotListed,
			"dangling":      ErrNotListed,
			".git/gone":     ErrNotListed,
		} {
			got, err := StrictMissing(context.Background(), root, rel)
			if !errors.Is(err, want) || (want == nil && got != rel) {
				t.Errorf("repository %v, %s: %q, %v, want %v", repo, rel, got, err, want)
			}
		}
		if !repo {
			continue
		}
		for _, rel := range []string{"gone.log", "build/gone.txt"} {
			if _, err := StrictMissing(context.Background(), root, rel); !errors.Is(err, ErrNotListed) {
				t.Errorf("ignored %s: %v", rel, err)
			}
		}
	}
}

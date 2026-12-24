// Package claude provides utilities for resolving and locating the Claude CLI binary.
package claude

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/harness"
	"watchtower/internal/providers"
)

var (
	cachedBinary   string
	cachedBinaryMu sync.Once

	cachedPATH   string
	cachedPATHMu sync.Once
)

// FindBinary looks up the Claude CLI binary.
// If override is non-empty and points to an executable file, it is used directly
// (bypasses cache — M1 fix).
// Otherwise tries exec.LookPath, then falls back to a login shell lookup
// (needed when launched from a macOS .app bundle where PATH is minimal).
// The result (without override) is cached after the first call.
func FindBinary(override string) string {
	// M1 fix: always check override first, even after cache is populated
	if override != "" {
		if info, err := os.Stat(override); err == nil && !info.IsDir() {
			return override
		}
	}

	cachedBinaryMu.Do(func() { cachedBinary = findBinary(loginShellWhich) })

	return cachedBinary
}

// findBinaryIn is FindBinary("") for one caller that cannot wait for a slow
// profile: its login shell ends at l and the answer is not kept.
func findBinaryIn(l *harness.LoginShellLimit) string {
	return findBinary(func(name string) string { return loginShellWhichIn(l, name) })
}

func findBinary(which func(name string) string) string {
	// Fast path: already in PATH.
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	// Login shell: NVM/fnm/volta init → full PATH. Non-interactive, so it
	// reads .zprofile/.zshenv but NOT .zshrc — PATH exports living there
	// (a common setup) are invisible here.
	if p := which("claude"); p != "" {
		return p
	}
	// Well-known install locations — covers the .zshrc-only PATH case above,
	// which hits every GUI-app launch (Finder apps get a minimal PATH).
	if p := wellKnownBinary("claude"); p != "" {
		return p
	}
	return "claude" // fallback — let exec report the error
}

// KeepStartFolderEnv is the environment entry that makes Claude Code put
// its shell back in the start folder after every Bash call
// (CLAUDE_BASH_MAINTAIN_PROJECT_WORKING_DIR: "every call starts in the start
// folder: a `cd` does not carry over", checked in the CLI 2.1.x). Every chat
// child gets it (#2595 final review): the permission gate places a
// command's relative paths in the chat's folder, so a `cd` an earlier call
// made must not move where the next one runs.
const KeepStartFolderEnv = "CLAUDE_BASH_MAINTAIN_PROJECT_WORKING_DIR=1"

// RichPATH returns a PATH that includes the directory of the resolved claude
// binary plus common Node.js locations, so that `#!/usr/bin/env node` in the
// Claude CLI shebang can resolve `node` even from a macOS .app bundle.
// The result is cached after the first call.
func RichPATH() string {
	if p := richPATHForTest.Load(); p != nil {
		return *p
	}
	cachedPATHMu.Do(func() {
		// Merge the login-shell PATH (nvm, fnm, volta init) with the well-known
		// dirs rather than trusting either source alone: a non-interactive
		// login shell skips .zshrc, where PATH exports often live.
		cachedPATH = mergePATH(loginShellPATH(), fallbackPATH())
	})

	return cachedPATH
}

// wellKnownBinary checks common install locations for a binary — the places
// installers use, in wellKnownDirs' order.
func wellKnownBinary(name string) string {
	for _, dir := range wellKnownDirs() {
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// wellKnownDirs are the install folders FindBinary and UsageCommand search
// after the inherited and login-shell PATH, in this order.
func wellKnownDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".claude", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
		filepath.Join(home, ".volta", "bin"),
	}
}

// mergePATH joins PATH strings, deduplicating entries and dropping empties.
func mergePATH(paths ...string) string {
	seen := make(map[string]bool)
	var parts []string
	for _, ps := range paths {
		for p := range strings.SplitSeq(ps, ":") {
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ":")
}

func fallbackPATH() string {
	existing := os.Getenv("PATH")
	home, _ := os.UserHomeDir()
	extra := []string{
		"/usr/local/bin",
		"/opt/homebrew/bin",
	}
	if home != "" {
		nvmDir := filepath.Join(home, ".nvm", "versions", "node")
		if entries, err := os.ReadDir(nvmDir); err == nil {
			for i := len(entries) - 1; i >= 0; i-- {
				extra = append(extra, filepath.Join(nvmDir, entries[i].Name(), "bin"))
			}
		}
		extra = append(extra,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".fnm", "current", "bin"),
			filepath.Join(home, ".claude", "bin"),
		)
	}

	seen := make(map[string]bool)
	for p := range strings.SplitSeq(existing, ":") {
		seen[p] = true
	}
	var parts []string
	for _, p := range extra {
		if !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	if existing != "" {
		parts = append(parts, existing)
	}
	return strings.Join(parts, ":")
}

// loginShell returns the path to the user's login shell.
func loginShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	return "/bin/bash"
}

// loginShellWhich runs `which <name>` inside a login interactive shell to
// resolve a binary using the user's full PATH (including nvm/fnm/volta init).
// name must be a simple binary name (no shell metacharacters).
func loginShellWhich(name string) string { return loginShellWhichIn(nil, name) }

// loginShellWhichIn is loginShellWhich with its shell ended at l.
func loginShellWhichIn(l *harness.LoginShellLimit, name string) string {
	// Reject anything that isn't a simple binary name to prevent injection.
	for _, c := range name {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return ""
		}
	}
	sh := loginShell()
	// L1 fix: removed -i (interactive) flag — login shell (-l) is sufficient for PATH
	out, err := harness.LoginShellOutput(l, sh, "which "+name)
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(out)
	if p == "" {
		return ""
	}
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		return p
	}
	return ""
}

// loginShellPATH gets the full PATH from a login interactive shell.
func loginShellPATH() string {
	sh := loginShell()
	out, err := harness.LoginShellOutput(nil, sh, "echo $PATH")
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(out)
	if p == "" || p == os.Getenv("PATH") {
		return ""
	}
	return p
}

var (
	loginEnvOnce sync.Once
	loginEnv     map[string]string
)

// LoginShellEnv is the owner's login shell environment (`$SHELL -l -c env
// -0`, the loginShellPATH precedent), read once per process and cached: a
// process the Desktop starts has a reduced environment. A shell that fails
// or takes over 5 s yields none; its process group is killed.
func LoginShellEnv() map[string]string {
	loginEnvOnce.Do(func() { loginEnv = readLoginShellEnv(loginShell(), 5*time.Second) })
	return loginEnv
}

// loginEnvMarker separates what the shell's startup files print from the
// environment dump.
const loginEnvMarker = "__WATCHTOWER_ENV__"

// readLoginShellEnv runs shell as a login shell that prints its
// environment; nil when it fails or takes longer than timeout (its whole
// process group is then killed).
func readLoginShellEnv(shell string, timeout time.Duration) map[string]string {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return readLoginShellEnvUntil(ctx, shell)
}

// readLoginShellEnvUntil is readLoginShellEnv bounded by ctx: when ctx ends
// the shell's process group is killed and it yields nil.
func readLoginShellEnvUntil(ctx context.Context, shell string) map[string]string {
	cmd := exec.CommandContext(ctx, shell, "-l", "-c", "printf '\\n"+loginEnvMarker+"\\n'; env -0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	return parseLoginShellEnv(out)
}

// parseLoginShellEnv reads the NUL-separated `env -0` dump after the
// marker line; nil without the marker.
func parseLoginShellEnv(out []byte) map[string]string {
	_, after, ok := bytes.Cut(out, []byte("\n"+loginEnvMarker+"\n"))
	if !ok {
		return nil
	}
	env := map[string]string{}
	for _, kv := range bytes.Split(after, []byte{0}) {
		if k, v, ok := strings.Cut(string(kv), "="); ok && k != "" {
			env[k] = v
		}
	}
	return env
}

// AbsolutePATH is p with every empty or relative entry dropped (".",
// "node_modules/.bin"): the PATH a gated chat child gets, so a bare program
// name never runs a file in the folder its shell stands in (#2874).
func AbsolutePATH(p string) string {
	var parts []string
	for e := range strings.SplitSeq(p, ":") {
		if filepath.IsAbs(e) {
			parts = append(parts, e)
		}
	}
	return strings.Join(parts, ":")
}

// richPATHForTest, when set, is what RichPATH returns (SetRichPATHForTest).
var richPATHForTest atomic.Pointer[string]

// SetRichPATHForTest makes RichPATH return p until the test ends.
func SetRichPATHForTest(t testing.TB, p string) {
	if !testing.Testing() {
		panic("claude.SetRichPATHForTest called outside a test binary")
	}
	prev := richPATHForTest.Swap(&p)
	t.Cleanup(func() { richPATHForTest.Store(prev) })
}

// GatedChildEnvDrop names the variables a gated chat child never gets
// (#2874): CDPATH would send the leading "cd sub" the Bash gate placed in
// the chat's folder elsewhere, GREP_OPTIONS adds options to every grep
// (BSD grep), MAGIC points file at a magic file (a relative one read from
// the cd folder), POSIXLY_CORRECT makes GNU tools stop reading options at
// the first operand. Unset, not empty: file fails on an empty MAGIC, and
// GNU tools honour POSIXLY_CORRECT set to anything.
var GatedChildEnvDrop = []string{"CDPATH", "GREP_OPTIONS", "MAGIC", "POSIXLY_CORRECT"}

// GitNoOptionalLocksEnv is appended to a gated chat child's environment
// after WithoutEnv dropped any inherited GIT_OPTIONAL_LOCKS: git status and
// other read subcommands then never refresh and write .git/index in a
// repository only a Read rule reaches (#2874).
const GitNoOptionalLocksEnv = "GIT_OPTIONAL_LOCKS=0"

// WithoutEnv is a copy of env with every entry for one of keys left out
// ("KEY=…", or a bare "KEY").
func WithoutEnv(env []string, keys []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		name, _, _ := strings.Cut(e, "=")
		if !slices.Contains(keys, name) {
			out = append(out, e)
		}
	}
	return out
}

// inheritedEnv is base, or for a nil base this process's environment plus
// the stored API key (`aoh llm set-key`), last, so it wins. A replaced
// environment (a probe, agent()'s allowlist) stays as its caller built it:
// an empty one is an empty non-nil slice.
func inheritedEnv(base []string) []string {
	if base != nil {
		return base
	}
	return append(os.Environ(), providers.ChildAPIKeyEnv(string(ID))...)
}

// ChildEnv is a claude child's environment: base (nil = this process's) without
// the drop variables, its PATH the rich PATH.
func ChildEnv(base []string, drop ...string) []string {
	return append(WithoutEnv(inheritedEnv(base), append(drop, "PATH")), "PATH="+RichPATH())
}

// GatedChildEnv is a gated chat child's environment: base (nil = this
// process's) with the rich PATH in place of its own, then extra (a later
// entry of a key wins), without the drop variables. It keeps its shell in the
// start folder (KeepStartFolderEnv), gets only the absolute PATH entries (a
// relative one would run a file of a cd folder, #2874) and none of
// GatedChildEnvDrop, so a leading `cd` and the programs after it run as the
// Bash gate read them, and GIT_OPTIONAL_LOCKS=0 (git never refreshes
// .git/index).
func GatedChildEnv(base, extra, drop []string) []string {
	env := append(WithoutEnv(inheritedEnv(base), []string{"PATH"}), "PATH="+AbsolutePATH(RichPATH()), KeepStartFolderEnv)
	drop = slices.Concat(GatedChildEnvDrop, []string{"GIT_OPTIONAL_LOCKS"}, drop)
	return append(WithoutEnv(append(env, extra...), drop), GitNoOptionalLocksEnv)
}

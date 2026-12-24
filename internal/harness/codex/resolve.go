// Package codex provides utilities for resolving and invoking the Codex CLI binary.
package codex

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"watchtower/internal/harness"
)

var (
	cachedBinary   string
	cachedBinaryMu sync.Once

	cachedPATH   string
	cachedPATHMu sync.Once
)

// FindBinary looks up the Codex CLI binary.
// If override is non-empty and points to an executable file, it is used directly
// (bypasses cache).
// Otherwise tries exec.LookPath, then falls back to a login shell lookup
// (needed when launched from a macOS .app bundle where PATH is minimal).
// The result (without override) is cached after the first call.
func FindBinary(override string) string {
	if override != "" {
		if info, err := os.Stat(override); err == nil && !info.IsDir() {
			return override
		}
	}

	cachedBinaryMu.Do(func() {
		// Use RichPATH so version-manager binaries (nvm, volta, fnm)
		// are found before stale system-wide installs (e.g. /usr/local/bin).
		cachedBinary = findBinary(RichPATH(), loginShellWhich)
	})

	return cachedBinary
}

// findBinaryIn is FindBinary("") for one caller that cannot wait for a slow
// profile: its login shells end at l and the answers are not kept.
func findBinaryIn(l *harness.LoginShellLimit) string {
	return findBinary(richPATHOn(loginShellPATHIn(l)),
		func(name string) string { return loginShellWhichIn(l, name) })
}

func findBinary(richPATH string, which func(name string) string) string {
	if p, err := lookPathIn("codex", richPATH); err == nil {
		return p
	}
	// Login shell: loads .zshrc/.bash_profile → full PATH.
	if p := which("codex"); p != "" {
		return p
	}
	return "codex" // fallback — let exec report the error
}

// RuntimePATH adds known version-manager and system tool directories to the
// inherited PATH without running a login shell. This keeps an explicit CLI
// path independent of shell startup when only its runtime needs discovery.
func RuntimePATH() string { return enrichPATH(os.Getenv("PATH")) }

// RichPATH returns a PATH that includes common tool locations so that
// subprocess invocations can find node, npx, etc. even from a macOS .app bundle.
// It combines the login shell PATH with well-known tool directories (nvm, volta,
// fnm, Homebrew) prepended so that the correct node version is used for tools
// installed via version managers.
// The result is cached after the first call.
func RichPATH() string {
	cachedPATHMu.Do(func() { cachedPATH = richPATHOn(loginShellPATH()) })

	return cachedPATH
}

// richPATHOn enriches the login shell's PATH, the inherited one when the
// shell gave none.
func richPATHOn(login string) string {
	if login == "" {
		login = os.Getenv("PATH")
	}
	return enrichPATH(login)
}

// enrichPATH prepends well-known tool directories (nvm, volta, fnm, Homebrew)
// to the given base PATH, deduplicating entries. nvm/volta/fnm paths come first
// so that version-manager-installed node is preferred over system node.
func enrichPATH(base string) string {
	home, _ := os.UserHomeDir()

	// Paths prepended in order — version managers first, then system locations.
	var extra []string
	if home != "" {
		// nvm — newest version last so it appears first after reversal.
		nvmDir := filepath.Join(home, ".nvm", "versions", "node")
		if entries, err := os.ReadDir(nvmDir); err == nil {
			for i := len(entries) - 1; i >= 0; i-- {
				extra = append(extra, filepath.Join(nvmDir, entries[i].Name(), "bin"))
			}
		}
		extra = append(extra,
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".fnm", "current", "bin"),
			filepath.Join(home, ".local", "bin"),
		)
	}
	extra = append(extra,
		"/opt/homebrew/bin",
		"/usr/local/bin",
	)

	// Build result: extra paths first (deduplicated), then base paths (deduplicated).
	seen := make(map[string]bool)
	var parts []string
	for _, p := range extra {
		if !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	for p := range strings.SplitSeq(base, ":") {
		if !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ":")
}

// lookPathIn searches for an executable in the given PATH string
// (colon-separated directories), similar to exec.LookPath but using
// a custom PATH instead of the process environment.
func lookPathIn(name, pathEnv string) (string, error) {
	for dir := range strings.SplitSeq(pathEnv, ":") {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
			return p, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

func loginShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	return "/bin/bash"
}

func loginShellWhich(name string) string { return loginShellWhichIn(nil, name) }

// loginShellWhichIn is loginShellWhich with its shell ended at l.
func loginShellWhichIn(l *harness.LoginShellLimit, name string) string {
	for _, c := range name {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return ""
		}
	}
	sh := loginShell()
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

func loginShellPATH() string { return loginShellPATHIn(nil) }

// loginShellPATHIn is loginShellPATH with its shell ended at l.
func loginShellPATHIn(l *harness.LoginShellLimit) string {
	sh := loginShell()
	out, err := harness.LoginShellOutput(l, sh, "echo $PATH")
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(out)
	if p == "" || p == os.Getenv("PATH") {
		return ""
	}
	return p
}

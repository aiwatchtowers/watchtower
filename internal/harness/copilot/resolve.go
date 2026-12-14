package copilot

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The binary lookup mirrors the codex module's (codex/resolve.go): a GUI or
// launchd process inherits a minimal PATH, so an npm (nvm, volta, fnm),
// install-script (~/.local/bin) or Homebrew copilot is looked for on a
// PATH that adds the login shell's PATH and those directories.

var (
	// loginPATH is the login shell's PATH ("" when it cannot be read or
	// equals the inherited one), read once per process. Tests replace it.
	loginPATH = sync.OnceValue(func() string { return readLoginPATH(loginShell()) })
	// systemBinDirs are the absolute install roots added after the home
	// ones (Homebrew on Apple silicon and Intel). Tests replace it.
	systemBinDirs = []string{"/opt/homebrew/bin", "/usr/local/bin"}
	// loginShellTimeout bounds the login shell a slow profile would hang.
	loginShellTimeout = 5 * time.Second
)

// findBinary is the copilot binary on richPATH; "" when none is found.
func findBinary() string {
	for dir := range strings.SplitSeq(richPATH(), ":") {
		if dir == "" {
			continue
		}
		p := filepath.Join(dir, bare)
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// richPATH is the version-manager and install-script directories under the
// home folder (nvm newest first, volta, fnm, ~/.local/bin), then
// systemBinDirs, then the login shell's PATH (the inherited one when it has
// none), each directory once.
func richPATH() string {
	base := loginPATH()
	if base == "" {
		base = os.Getenv("PATH")
	}
	var extra []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		nvm := filepath.Join(home, ".nvm", "versions", "node")
		if entries, err := os.ReadDir(nvm); err == nil {
			for i := len(entries) - 1; i >= 0; i-- {
				extra = append(extra, filepath.Join(nvm, entries[i].Name(), "bin"))
			}
		}
		extra = append(extra,
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".fnm", "current", "bin"),
			filepath.Join(home, ".local", "bin"),
		)
	}
	extra = append(extra, systemBinDirs...)
	seen := map[string]bool{}
	var parts []string
	for _, p := range append(extra, strings.Split(base, ":")...) {
		if !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ":")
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

// readLoginPATH runs `<shell> -l -c 'echo $PATH'` in its own process group,
// killed whole after loginShellTimeout; "" on any failure or when it adds
// nothing to the inherited PATH.
func readLoginPATH(shell string) string {
	ctx, cancel := context.WithTimeout(context.Background(), loginShellTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-l", "-c", "echo $PATH")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(string(out))
	if p == "" || p == os.Getenv("PATH") {
		return ""
	}
	return p
}

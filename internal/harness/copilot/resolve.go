package copilot

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"watchtower/internal/harness"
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
	loginShellTimeout = harness.LoginShellTimeout
)

// findBinary is the copilot binary on richPATH; "" when none is found.
// Only absolute directories count: a relative PATH entry would resolve
// against whatever folder the caller runs in (the auth probe runs from
// os.TempDir()), so the path found would not name the same file later.
func findBinary() string {
	for dir := range strings.SplitSeq(richPATH(), ":") {
		if !filepath.IsAbs(dir) {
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
// systemBinDirs, then the login shell's PATH, then the inherited PATH, each
// directory once.
func richPATH() string {
	var extra []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		nvm := filepath.Join(home, ".nvm", "versions", "node")
		if entries, err := os.ReadDir(nvm); err == nil {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			slices.SortFunc(names, func(a, b string) int { return compareNodeVersions(b, a) })
			for _, n := range names {
				extra = append(extra, filepath.Join(nvm, n, "bin"))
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
	extra = append(extra, strings.Split(loginPATH(), ":")...)
	for _, p := range append(extra, strings.Split(os.Getenv("PATH"), ":")...) {
		if p == "" {
			continue
		}
		if !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ":")
}

// compareNodeVersions orders nvm folder names ("v22.10.0") by their
// numeric parts, so v22.10.0 sorts after v22.9.0; a part that is no number
// sorts below any numeric one (richPATH's newest-first order tries it
// last), and two such parts compare as text.
func compareNodeVersions(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(a, "v"), ".")
	pb := strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		na, errA := strconv.Atoi(pa[i])
		nb, errB := strconv.Atoi(pb[i])
		switch {
		case errA == nil && errB == nil:
			if c := cmp.Compare(na, nb); c != 0 {
				return c
			}
		case errA == nil:
			return 1
		case errB == nil:
			return -1
		default:
			if c := strings.Compare(pa[i], pb[i]); c != 0 {
				return c
			}
		}
	}
	return cmp.Compare(len(pa), len(pb))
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

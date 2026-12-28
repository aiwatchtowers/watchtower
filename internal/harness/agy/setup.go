package agy

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"watchtower/internal/harness"
)

// setup finds, installs and signs in to the Antigravity CLI.
type setup struct{}

// systemBinDirs are the absolute install roots looked at after
// ~/.local/bin (Homebrew on Apple silicon and Intel). Tests replace it.
var systemBinDirs = []string{"/opt/homebrew/bin", "/usr/local/bin"}

// Binary is agents.agy.path when it names a file: "" when that file cannot
// be executed or looked at, as the owner's choice is not replaced by another
// binary. Only a folder and a missing path (one below a plain file too) fall
// through to the Env's finder (findBinary by default); "" when it finds none.
// A relative path is joined to the working folder without cleaning: the probe
// runs in another folder, and cleaning would drop a "symlink/.." step. It
// starts no process.
func (setup) Binary(e harness.Env) (string, string) {
	if e.Config != nil {
		if p := e.Config.AgentPath(string(ID)); p != "" {
			info, err := os.Stat(p)
			if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return "", bare
			}
			if err == nil && !info.IsDir() {
				if !runnable(p) {
					return "", bare
				}
				if filepath.IsAbs(p) {
					return p, bare
				}
				if wd, err := os.Getwd(); err == nil {
					return wd + string(filepath.Separator) + p, bare
				}
			}
		}
	}
	if o, ok := e.Overrides[ID]; ok && o.Binary != nil {
		if p, err := o.Binary(); err == nil && p != "" {
			return p, bare
		}
		return "", bare
	}
	return findBinary(), bare
}

// findBinary is the agy binary in ~/.local/bin (the only place its
// installer writes to), the system install roots or the inherited PATH, in
// that order; "" when none has it. It asks no login shell for its PATH: a
// copy somewhere else needs agents.agy.path. Only absolute directories
// count: a relative PATH entry would name another file from the folder the
// sign-in probe runs in.
func findBinary() string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"))
	}
	dirs = append(dirs, systemBinDirs...)
	for _, dir := range append(dirs, strings.Split(os.Getenv("PATH"), ":")...) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if p := filepath.Join(dir, bare); runnable(p) {
			return p
		}
	}
	return ""
}

// runnable reports a file at p that can be executed.
func runnable(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// InstallRecipe is Google's install script, which puts agy in ~/.local/bin;
// there is no cask and no npm package.
func (setup) InstallRecipe() harness.Install {
	return harness.Install{Native: "curl -fsSL https://antigravity.google/cli/install.sh | bash"}
}

// LoginArgv is `agy login` (a Google account in the browser).
func (setup) LoginArgv() []string { return []string{bare, "login"} }

// AuthStatus is not installed without a binary, else the sign-in probe's
// answer (authstatus.go).
func (s setup) AuthStatus(ctx context.Context, e harness.Env) harness.AuthState {
	bin, _ := s.Binary(e)
	if bin == "" {
		return harness.AuthNotInstalled
	}
	return probeAuth(ctx, bin)
}

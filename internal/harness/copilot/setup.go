package copilot

import (
	"context"
	"os"
	"path/filepath"

	"watchtower/internal/harness"
)

// setup finds, installs and signs in to the Copilot CLI.
type setup struct{}

// Binary is agents.copilot.path when it names a file, a relative one joined
// to the working folder without cleaning (the probe runs in another folder,
// and cleaning would drop a "symlink/.." step), else
// the Env's finder (findBinary by default: the login shell's PATH plus the
// npm, install-script and Homebrew roots); "" when none finds it.
func (setup) Binary(e harness.Env) (string, string) {
	if e.Config != nil {
		if p := e.Config.AgentPath(string(ID)); p != "" {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				if filepath.IsAbs(p) {
					return p, bare
				}
				if wd, err := os.Getwd(); err == nil {
					return wd + string(filepath.Separator) + p, bare
				}
			}
		}
	}
	find := func() (string, error) { return findBinary(), nil }
	if e.LoginShell != nil {
		find = func() (string, error) { return findBinaryIn(e.LoginShell), nil }
	}
	if o, ok := e.Overrides[ID]; ok && o.Binary != nil {
		find = o.Binary
	}
	if p, err := find(); err == nil && p != "" {
		return p, bare
	}
	return "", bare
}

// InstallRecipe is Homebrew's copilot-cli cask and GitHub's npm package;
// re-running either updates the CLI.
func (setup) InstallRecipe() harness.Install {
	return harness.Install{BrewCask: "copilot-cli", NPM: "@github/copilot"}
}

// LoginArgv is `copilot login` (browser or device code).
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

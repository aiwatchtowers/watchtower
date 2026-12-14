package copilot

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"

	"watchtower/internal/harness"
)

// setup finds, installs and signs in to the Copilot CLI.
type setup struct{}

// Binary is agents.copilot.path when it names a file, made absolute (the
// probe runs in another folder, where a relative path names nothing), else
// the Env's finder (PATH by default); "" when none finds it.
func (setup) Binary(e harness.Env) (string, string) {
	if e.Config != nil {
		if p := e.Config.AgentPath(string(ID)); p != "" {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				if abs, err := filepath.Abs(p); err == nil {
					return abs, bare
				}
			}
		}
	}
	find := func() (string, error) { return exec.LookPath(bare) }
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

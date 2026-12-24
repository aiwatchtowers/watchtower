package copilot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/aiconsent"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// ErrIsolationUnavailable is why a background call did not run: Copilot could
// not be kept apart from the owner's own Copilot home. The call is never
// repeated with that home.
var ErrIsolationUnavailable = errors.New("isolation_unavailable")

const homeVar = "COPILOT_HOME"

// isolationError types cause as a background call that could not be isolated.
func isolationError(cause string) error {
	return providers.WithFailure(string(ID), providers.Capability, logredact.Errorf(
		"Copilot is not available for background tasks: its private folder cannot be used (%w): %s",
		ErrIsolationUnavailable, logredact.Text(cause)))
}

// backgroundHome is the Copilot home of the background roles,
// <workspace>/harness/copilot-home, created 0700 when it is missing. It holds
// none of the owner's settings, hooks or MCP servers; the sign-in is in the
// keychain and works from any home (C0 capture 0.6).
//
// Writers: only the Copilot processes started with it. Watchtower creates the
// folder and puts nothing inside, so nothing here can race them; two at once
// (parallel background calls, a call after a crash or a restart) are
// Copilot's own to settle, as in the owner's home.
func backgroundHome(e harness.Env) (string, error) {
	if e.Config == nil || e.Config.ActiveWorkspace == "" {
		return "", isolationError("no active workspace")
	}
	home := filepath.Join(e.Config.WorkspaceDir(), "harness", "copilot-home")
	if !filepath.IsAbs(home) {
		return "", isolationError("the workspace folder is not an absolute path")
	}
	if err := fsutil.MakePrivateDir(home); err != nil {
		return "", isolationError(err.Error())
	}
	return home, nil
}

// backgroundEnv is the variables a background role's Copilot gets on top of
// childEnv: the private home.
func backgroundEnv(e harness.Env) ([]string, error) {
	home, err := backgroundHome(e)
	if err != nil {
		return nil, err
	}
	return []string{homeVar + "=" + home}, nil
}

// childEnv is base for a Copilot child: the rich PATH, the origin of ctx, no
// workbench row. Without the last, the owner's user-level hook file would
// write the state of a call made inside a workbench terminal to that
// terminal's session. The token variables stay as they are, unread.
func childEnv(ctx context.Context, base []string) []string {
	env := make([]string, 0, len(base)+3)
	for _, kv := range aiconsent.OwnerEnv(base) {
		if name, _, _ := strings.Cut(kv, "="); name != "PATH" && name != terminalSessionEnv {
			env = append(env, kv)
		}
	}
	env = append(env, aiconsent.ChildEnv(ctx)...)
	return append(env, "PATH="+richPATH())
}

// withEnv is env with the variables of set in place of its own.
func withEnv(env, set []string) []string {
	out := make([]string, 0, len(env)+len(set))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		replaced := false
		for _, s := range set {
			replaced = replaced || strings.HasPrefix(s, name+"=")
		}
		if !replaced {
			out = append(out, kv)
		}
	}
	return append(out, set...)
}

// emptyDir is a fresh 0700 folder for one call, under root ("" = the temp
// folder). Copilot reads the folder it runs in without asking, and its
// AGENTS.md too, so it gets one with nothing in it.
func emptyDir(root string) (dir string, remove func(), err error) {
	dir, err = os.MkdirTemp(root, "copilot-call-")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

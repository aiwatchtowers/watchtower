package agy

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/aiconsent"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// isolationError types cause as a call that could not be isolated.
func isolationError(chat bool, cause error) error {
	text := "Antigravity can't run background tasks on this Mac"
	if chat {
		text = "Antigravity can't run on this Mac"
	}
	return providers.WithFailure(string(ID), providers.Capability, digest.WithCause(logredact.Errorf(
		text+": its private folder cannot be used (%w): %s", ErrIsolationUnavailable, logredact.Text(cause.Error())), digest.ErrAICall))
}

// callEnv is base for an agy child: the origin of ctx and no workbench row.
// With the row, an agy hook could write the state of a call made inside a
// workbench terminal to that terminal's session. HOME stays (private_root.go).
func callEnv(ctx context.Context, base []string) []string {
	env := make([]string, 0, len(base)+2)
	for _, kv := range aiconsent.OwnerEnv(base) {
		if !strings.HasPrefix(kv, aiconsent.TerminalSessionEnv+"=") {
			env = append(env, kv)
		}
	}
	return append(env, aiconsent.ChildEnv(ctx)...)
}

// envValue is the value of name in env, the last one when it is there twice.
func envValue(env []string, name string) string {
	value := ""
	for _, kv := range env {
		if v, found := strings.CutPrefix(kv, name+"="); found {
			value = v
		}
	}
	return value
}

// callFolder is a fresh 0700 folder for one agent, under root ("" = the temp
// folder), with the empty folder work in it for agy to run in: agy reads its
// working folder without asking. A killed process leaves it. In the temp
// folder the stale-temp sweep knows the name and passes over a held one; under
// a media root its own sweep knows the other name and goes by age alone.
func callFolder(root string) (work string, remove func(), err error) {
	pattern := "media-call-"
	if root == "" {
		pattern = fsutil.AgentCallTempPrefix
	}
	dir, err := os.MkdirTemp(root, pattern)
	if err != nil {
		return "", nil, err
	}
	release, err := fsutil.HoldTempHome(dir)
	remove = func() { _ = os.RemoveAll(dir); release() }
	work = filepath.Join(dir, "work")
	if err == nil {
		err = os.Mkdir(work, 0o700)
	}
	if err != nil {
		remove()
		return "", nil, err
	}
	return work, remove, nil
}

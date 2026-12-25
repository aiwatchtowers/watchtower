package opencode

import (
	"bytes"
	"context"
	"encoding/json"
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

// ErrIsolationUnavailable is why a call did not run: OpenCode could not be
// kept apart from the owner's own OpenCode config. The call is never repeated
// with that config.
var ErrIsolationUnavailable = errors.New("isolation_unavailable")

func isolationError(cause error) error {
	return failure(providers.Capability, logredact.Errorf(
		"OpenCode did not run: its private config folder cannot be used (%w): %s",
		ErrIsolationUnavailable, logredact.Text(errClean(cause).Error())))
}

// permissionRule is one entry of OpenCode's `permissions` list.
type permissionRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// callPermissions is what a call may do. OpenCode allows what no rule names
// (P14), and only an `ask` rule makes it send a permission request.
//
// Without a gate nobody could answer, so the tools that change something are
// denied. With one, every tool call is put to it: the "*" action is the
// documented form of OpenCode's own base rule, not proved by a capture
// (L0-9 captured `ask` for the shell tool).
func callPermissions(gated bool) []permissionRule {
	if gated {
		return []permissionRule{{"*", "*", "ask"}}
	}
	return []permissionRule{{"edit", "*", "deny"}, {"write", "*", "deny"}, {"shell", "*", "deny"}}
}

// writeCallConfig makes the OPENCODE_CONFIG_DIR of Watchtower's own AI calls,
// <workspace>/harness/opencode-llm (opencode-llm-gated with a gate), and
// returns it. It is the only place that decides what is in the private
// opencode.json: the permissions, and nothing of the owner's config.
//
// So a provider defined only in the owner's opencode.json does not exist for
// these calls, however signed in AuthStatus says the owner is. A stored
// sign-in does: it is in OpenCode's data folder and resolves under another
// config folder (capture L0-7). That a provider key in the environment and a
// local Ollama work here too follows from OpenCode's docs; no capture proves
// it.
//
// Writers: every process of ours that makes a call, all with the same bytes,
// by temp file and rename, and only when the file differs. So it does not
// matter who wins, and one that died half-way is repaired by the next.
// OpenCode may add files of its own.
func writeCallConfig(e harness.Env, gated bool) (string, error) {
	if e.Config == nil || e.Config.ActiveWorkspace == "" {
		return "", isolationError(errors.New("no active workspace"))
	}
	dir := e.Config.WorkspaceDir()
	if !filepath.IsAbs(dir) {
		return "", isolationError(errors.New("the workspace folder is not an absolute path"))
	}
	if err := fsutil.MakePrivateDir(dir); err != nil {
		return "", isolationError(err)
	}
	name := "opencode-llm"
	if gated {
		name = "opencode-llm-gated"
	}
	for _, d := range []string{"harness", name} {
		dir = filepath.Join(dir, d)
		if err := ensureDir(dir); err != nil {
			return "", isolationError(err)
		}
	}
	doc, err := json.Marshal(map[string][]permissionRule{"permissions": callPermissions(gated)})
	if err != nil {
		return "", isolationError(err)
	}
	path := filepath.Join(dir, configName)
	if isPlainFile(path) {
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, doc) {
			return dir, nil
		}
	}
	if err := writeFile(path, doc, 0o600); err != nil {
		return "", isolationError(err)
	}
	return dir, nil
}

func isPlainFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// droppedEnv are the variables a call must not get: another OpenCode config
// or permission list, and the workbench session this process may run in,
// whose row a hook would write to.
var droppedEnv = map[string]bool{
	"PATH": true, configDirEnv: true, "OPENCODE_CONFIG": true, "OPENCODE_CONFIG_CONTENT": true,
	"OPENCODE_PERMISSION": true, sessionIDEnv: true, aiconsent.TerminalSessionEnv: true,
}

// callEnv is base for an `opencode` at bin that serves ctx, on the private
// config folder. Provider keys stay as they are, unread.
func callEnv(ctx context.Context, base []string, bin, configDir string) []string {
	env := make([]string, 0, len(base)+4)
	for _, kv := range aiconsent.OwnerEnv(base) {
		if name, _, _ := strings.Cut(kv, "="); !droppedEnv[name] {
			env = append(env, kv)
		}
	}
	env = append(env, aiconsent.ChildEnv(ctx)...)
	return append(env, "PATH="+childPATH(bin), configDirEnv+"="+configDir)
}

// emptyDir is a fresh 0700 folder for a call to run in, under root ("" = the
// temp folder): OpenCode reads the project config and AGENTS.md of the folder
// it runs in.
func emptyDir(root string) (dir string, remove func(), err error) {
	dir, err = os.MkdirTemp(root, "opencode-call-")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

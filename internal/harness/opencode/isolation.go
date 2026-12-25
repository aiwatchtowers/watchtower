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

// toolSet is which tools a call may use.
type toolSet int

const (
	noTools    toolSet = iota // text only
	ownTools                  // those of Watchtower's MCP server, and no other
	gatedTools                // all, each put to the owner
)

// serverName is Watchtower's MCP server in OpenCode. OpenCode's permission
// action, and the name the model sees, of an MCP tool is "<server>_<tool>",
// with "_" for whatever is no letter, digit, "_" or "-"
// (opencode.ai/docs/permissions).
const (
	serverName = "watchtower"
	ownPrefix  = serverName + "_"
)

// configDirs are apart, so that the bytes in each never change.
var configDirs = map[toolSet]string{
	noTools: "opencode-llm", ownTools: "opencode-llm-tools", gatedTools: "opencode-llm-gated",
}

// callPermissions is what a call may do. OpenCode allows what its built-in
// rules allow (reading files, fetching pages) unless a rule of ours says
// otherwise, and of all rules the last one that matches wins, so the
// exception stands behind the wildcard (opencode.ai/docs/permissions). A tool
// that is denied for every resource is not offered to the model at all.
//
// Without a gate nobody could answer, so all is denied but our own tools.
// Only the shell tool under `ask` was captured (L0-9); that the wildcard
// covers every tool under acp is OpenCode's word. The second line behind it is
// allowedTools, and with a gate acpkit.Spec.MustAsk: OpenCode is killed when a
// call completed that the owner did not allow. By then it has run once.
func callPermissions(tools toolSet) []permissionRule {
	switch tools {
	case gatedTools:
		return []permissionRule{{"*", "*", "ask"}}
	case ownTools:
		return []permissionRule{{"*", "*", "deny"}, {ownPrefix + "*", "*", "allow"}}
	case noTools:
	}
	return []permissionRule{{"*", "*", "deny"}}
}

// allowedTools is acpkit.Spec.Tools for the same set: OpenCode is killed on
// the first sign of any other tool. That tool can have run by then. With a gate
// no tool is out of bounds (nil): each is to be asked about (Spec.MustAsk).
func allowedTools(tools toolSet) func(name string) bool {
	switch tools {
	case gatedTools:
		return nil
	case ownTools:
		return func(name string) bool { return strings.HasPrefix(name, ownPrefix) }
	case noTools:
	}
	return func(string) bool { return false }
}

// callConfig is the private opencode.json.
type callConfig struct {
	Permissions []permissionRule       `json:"permissions"`
	Agents      map[string]agentConfig `json:"agents"`
}

type agentConfig struct {
	Disabled bool `json:"disabled"`
}

// writeCallConfig makes the OPENCODE_CONFIG_DIR of Watchtower's own AI calls,
// <workspace>/harness/<configDirs>, and returns it. It is the only place that
// decides what is in the private opencode.json: the permissions, no title
// agent, and nothing of the owner's config.
//
// The title agent names a new session: a second model call with the prompt's
// text, on the provider's small model, which the owner did not choose. Without
// it a session just has no name. That "disabled" removes a built-in agent is
// documented (opencode.ai/docs/agents); no capture proves it for this one.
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
func writeCallConfig(e harness.Env, tools toolSet) (string, error) {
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
	for _, d := range []string{"harness", configDirs[tools]} {
		dir = filepath.Join(dir, d)
		if err := ensureDir(dir); err != nil {
			return "", isolationError(err)
		}
	}
	doc, err := json.Marshal(callConfig{Permissions: callPermissions(tools), Agents: map[string]agentConfig{"title": {Disabled: true}}})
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
	return append(probeEnv(ctx, base, bin), configDirEnv+"="+configDir)
}

// baseKey carries the environment a call starts from in its context.
type baseKey struct{}

// withBase makes every CLI call for ctx (run: `--version`, `auth list`,
// `models`) get what the call's own `opencode acp` gets of base, so none has
// more than it, and a sign-in is only one that it has too.
func withBase(ctx context.Context, base []string) context.Context {
	return context.WithValue(ctx, baseKey{}, base)
}

// probeEnv is callEnv but for the config folder: a provider only the owner's
// opencode.json has counts for the sign-in, and modelRefusal tells of it.
func probeEnv(ctx context.Context, base []string, bin string) []string {
	env := make([]string, 0, len(base)+4)
	for _, kv := range aiconsent.OwnerEnv(base) {
		if name, _, _ := strings.Cut(kv, "="); !droppedEnv[name] {
			env = append(env, kv)
		}
	}
	env = append(env, aiconsent.ChildEnv(ctx)...)
	return append(env, "PATH="+childPATH(bin))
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

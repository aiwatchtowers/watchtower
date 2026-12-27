package opencode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	gatedTools                // those of gatedActions, each put to the owner
)

// serverName is Watchtower's MCP server in OpenCode. OpenCode's permission
// action, and the name the model sees, of an MCP tool is "<server>_<tool>",
// with "_" for whatever is no letter, digit, "_" or "-"
// (opencode.ai/docs/permissions).
const (
	serverName = "watchtower"
	ownPrefix  = serverName + "_"
)

// configDirs are apart, so that the bytes in each never change: with providers
// of the owner's, writeCallConfig adds the hash of what is in the folder.
var configDirs = map[toolSet]string{
	noTools: "opencode-llm", ownTools: "opencode-llm-tools", gatedTools: "opencode-llm-gated",
}

// callPermissions is what a call may do. OpenCode allows what its built-in
// rules allow (reading files, fetching pages) unless a rule of ours says
// otherwise, and of all rules the last one that matches wins, so the
// exception stands behind the wildcard (opencode.ai/docs/permissions). A tool
// that is denied for every resource is not offered to the model at all.
//
// Without a gate nobody could answer, so all is denied but our own tools. That
// the wildcard refuses every tool under acp is captured (l1live A1).
//
// With a gate only the tools of gatedActions are there, each asked about. The
// wildcard `ask` is not enough: OpenCode runs its own tools (opencode_*,
// automation_*, execute with plain code) under it without a question (l1live
// A2), so whatever is not named is denied. The second line behind it is
// allowedTools, and with a gate acpkit.Spec.MustAsk: OpenCode is killed when a
// call completed that the owner did not allow. By then it has run once.
func callPermissions(tools toolSet) []permissionRule {
	switch tools {
	case gatedTools:
		rules := []permissionRule{{"*", "*", "deny"}}
		for _, action := range gatedActions {
			rules = append(rules, permissionRule{action, "*", "ask"})
		}
		return rules
	case ownTools:
		return []permissionRule{{"*", "*", "deny"}, {ownPrefix + "*", "*", "allow"}}
	case noTools:
	}
	return []permissionRule{{"*", "*", "deny"}}
}

// gatedActions are the permission actions a gated call may ask about: those
// that OpenCode was seen to ask for (l1live A2). A subagent's own calls are asked
// about too, under the session of its parent. It works on when the parent's
// turn is over; the kit rejects what it asks for while no turn runs. A file is written under edit.
// Left out: question, which ACP has no way to show, and external_directory,
// which opens a second request for a call that already has one; the kit answers
// only one of them, so a file outside the folder is refused instead.
var gatedActions = []string{
	"read", "edit", "glob", "grep", "shell", "webfetch", "websearch", "skill", "subagent", ownPrefix + "*",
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

// callConfig is what the private opencode.json always has.
type callConfig struct {
	Permissions []permissionRule       `json:"permissions"`
	Agents      map[string]agentConfig `json:"agents"`
}

type agentConfig struct {
	Disabled bool `json:"disabled"`
}

// writeCallConfig makes the OPENCODE_CONFIG_DIR of Watchtower's own AI calls,
// <workspace>/harness/<configDirs>, and returns it. It is the only place that
// decides what is in the private config: the permissions, no title agent, and
// of the owner's global config the providers p, without a key (providercopy.go).
// Those of the owner's opencode.jsonc are in a file of that name. Tools, MCP
// servers, plugins, agents and the default model stay out.
//
// The title agent names a new session: a second model call with the prompt's
// text, on the provider's small model, which the owner did not choose. Without
// it a session just has no name, and OpenCode makes no such call (l1live A4).
//
// A stored sign-in works here: it is in OpenCode's data folder and resolves
// under another config folder (capture L0-7). A provider of this file works too,
// with {env:} and {file:} keys and under either section (l1live A7). That a built-in provider's key in
// the environment and a local Ollama do follows from OpenCode's docs; no
// capture proves it.
//
// Writers: every process of ours that makes a call, lists the models or checks
// the sign-in for a call, by temp file and rename, and only when a file
// differs. A folder with providers, and any for a gated call, has the hash of its
// bytes in its name (the gated rules changed between versions of ours, and an
// older one that still runs must not write its own over them), so all writers of one folder write the same: it does not matter who wins, a
// call never starts on the definitions of another, and one that died half-way
// is repaired by the next. A folder of older definitions stays, because a
// running call can have it; it has no key. OpenCode may add files of its own.
// A connection test has the same files in a folder of its own (probeFolder).
func writeCallConfig(e harness.Env, tools toolSet, p ownerProviders) (string, error) {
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
	return writeCallConfigIn(filepath.Join(dir, "harness"), tools, p)
}

// writeCallConfigIn is writeCallConfig in the folder root, made when it is not
// there.
func writeCallConfigIn(root string, tools toolSet, p ownerProviders) (string, error) {
	docs, err := callDocuments(tools, p)
	if err != nil {
		return "", isolationError(err)
	}
	name := configDirs[tools]
	if len(p.docs) > 0 || tools == gatedTools {
		hash := sha256.New()
		for _, d := range docs {
			fmt.Fprintf(hash, "%s %d\n%s", d.name, len(d.raw), d.raw)
		}
		name += "-" + hex.EncodeToString(hash.Sum(nil))[:16]
	}
	dir := filepath.Join(root, name)
	for _, d := range []string{root, dir} {
		if err := ensureDir(d); err != nil {
			return "", isolationError(err)
		}
	}
	for _, d := range docs {
		path := filepath.Join(dir, d.name)
		if isPlainFile(path) {
			if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, d.raw) {
				continue
			}
		}
		if err := writeFile(path, d.raw, 0o600); err != nil {
			return "", isolationError(err)
		}
	}
	return dir, nil
}

// callDocument is one file of the private config folder.
type callDocument struct {
	name string
	raw  json.RawMessage
}

func callDocuments(tools toolSet, p ownerProviders) ([]callDocument, error) {
	base, err := json.Marshal(callConfig{Permissions: callPermissions(tools), Agents: map[string]agentConfig{"title": {Disabled: true}}})
	if err != nil {
		return nil, err
	}
	docs := []callDocument{{configName, base}}
	for _, d := range p.docs {
		if d.name != configName {
			docs = append(docs, callDocument{d.name, d.cfg.raw()})
			continue
		}
		cfg, _ := parseObject(base)
		docs[0].raw = append(cfg, d.cfg...).raw()
	}
	return docs, nil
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

// baseKey carries a callBase in a context.
type baseKey struct{}

// callBase is what every process of one call starts from.
type callBase struct {
	env       []string
	configDir string
}

// withBase makes every CLI call for ctx (run: `--version`, `auth list`,
// `models`) get what the call's own `opencode acp` gets of base, and its
// config folder, so none has more than it, and a sign-in is only one that it
// has too.
func withBase(ctx context.Context, base []string, configDir string) context.Context {
	return context.WithValue(ctx, baseKey{}, callBase{base, configDir})
}

// probeEnv is callEnv but for the config folder.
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

// probeFolder is a fresh 0700 folder in the temp folder for everything of one
// connection test: onboarding tests before there is a workspace, and a test
// leaves nothing in one. The owner's sign-in works from here too: it is in
// OpenCode's data folder, which stays where it is.
//
// A killed process leaves it, without a key in it. The stale-temp sweep, at
// each start of ours and in the daemon, knows the name and passes over a held
// one.
func probeFolder() (dir string, remove func(), err error) {
	// OpenCode runs in another folder and would not find a relative one.
	if !filepath.IsAbs(os.TempDir()) {
		return "", nil, isolationError(errors.New("the temp folder is not an absolute path"))
	}
	dir, err = os.MkdirTemp("", fsutil.AgentCallTempPrefix)
	if err != nil {
		return "", nil, isolationError(err)
	}
	release, err := fsutil.HoldTempHome(dir)
	// A folder that cannot be removed does not change the test's answer: it has
	// no key in it, and the sweep tries again.
	remove = func() { _ = os.RemoveAll(dir); release() }
	if err != nil {
		remove()
		return "", nil, isolationError(err)
	}
	return dir, remove, nil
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

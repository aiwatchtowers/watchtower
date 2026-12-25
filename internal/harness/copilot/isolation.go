package copilot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/aiconsent"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// ErrIsolationUnavailable is why a call did not run: Copilot could not be
// kept apart from the owner's own Copilot home. The call is never repeated
// with that home.
var ErrIsolationUnavailable = errors.New("isolation_unavailable")

const (
	homeVar = "COPILOT_HOME"
	// recordVar holds a session's home in its MCP file (recordedHome). It is
	// not homeVar: what the MCP server starts must not take a session's home
	// for the owner's choice.
	recordVar = "WATCHTOWER_COPILOT_HOME"
	tempVar   = "TMPDIR"
)

// isolationError types cause as a call that could not be isolated.
func isolationError(cause string) error {
	return providers.WithFailure(string(ID), providers.Capability, digest.WithCause(logredact.Errorf(
		"Copilot is not available: its private folder cannot be used (%w): %s",
		ErrIsolationUnavailable, logredact.Text(cause)), digest.ErrAICall))
}

// keptVars are the only COPILOT_ variables a call inherits: the token (never
// read here), the GitHub host of an Enterprise sign-in, the network's proxy
// settings, and a switch that can only make the organization's policy
// stricter. COPILOT_AUTO_UPDATE is not needed: launchArgs turns updates off.
//
// Every other one goes, so that a call does not take from the environment
// what the private home keeps out: COPILOT_ALLOW_ALL (no permission asked),
// COPILOT_PROVIDER* and COPILOT_MODEL (another provider or model),
// COPILOT_CUSTOM_INSTRUCTIONS_DIRS, COPILOT_SKILLS_DIRS, COPILOT_HOOK_* and
// COPILOT_PLUGIN_* (the owner's own prompts and code), COPILOT_OTEL_* (a copy
// of the prompts to a collector). COPILOT_HOME is the call's own, and
// COPILOT_MCP_TOOL_CACHE is always false (childEnv).
var keptVars = map[string]bool{
	"COPILOT_GITHUB_TOKEN": true, "COPILOT_GH_HOST": true,
	"COPILOT_SYSTEM_PROXY": true, "COPILOT_PROXY_KERBEROS": true, "COPILOT_PAC_EVALUATION_TIMEOUT_MS": true,
	"COPILOT_CLI_POLICY_HELPER_FAILURE_MODE": true,
}

// childEnv is base for a Copilot child: the rich PATH, the origin of ctx, no
// workbench row, no COPILOT_ variable outside keptVars. Without the row
// dropped, a hook of the organization's could write the state of a call made
// inside a workbench terminal to that terminal's session.
func childEnv(ctx context.Context, base []string) []string {
	env := make([]string, 0, len(base)+4)
	for _, kv := range aiconsent.OwnerEnv(base) {
		name, _, _ := strings.Cut(kv, "=")
		if name == "PATH" || name == terminalSessionEnv || strings.HasPrefix(name, "COPILOT_") && !keptVars[name] {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, aiconsent.ChildEnv(ctx)...)
	return append(env, noToolCache, "PATH="+richPATH(loginPATH()))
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

// callFolder is a fresh 0700 folder for one call, under root ("" = the temp
// folder). In it are the empty folder work for Copilot to run in, as it reads
// there without asking, its AGENTS.md too, and the folder tmp, its TMPDIR:
// Copilot leaves a copy of a sent image there (acp-resource-*.png, mode 0644),
// which now goes with the call's folder.
//
// A killed process leaves it. In the temp folder the stale-temp sweep knows
// the name and passes over a held one; under a media root its own sweep
// knows the other name and goes by age alone.
func callFolder(root string) (dir, work string, remove func(), err error) {
	pattern := "media-call-"
	if root == "" {
		pattern = fsutil.AgentCallTempPrefix
	}
	if dir, err = os.MkdirTemp(root, pattern); err != nil {
		return "", "", nil, err
	}
	release, err := fsutil.HoldTempHome(dir)
	remove = func() { _ = os.RemoveAll(dir); release() }
	work = filepath.Join(dir, "work")
	if err == nil {
		err = os.Mkdir(work, 0o700)
	}
	if err == nil {
		err = os.Mkdir(filepath.Join(dir, "tmp"), 0o700)
	}
	if err != nil {
		remove()
		return "", "", nil, err
	}
	return dir, work, remove, nil
}

// noToolCache keeps our MCP server's tool definitions (~64-78 KB) out of
// Copilot's own cache in the owner's Library: without it each LLM call and
// each session id leaves one more file there. Copilot's help documents
// "false" as neither read nor kept.
const noToolCache = "COPILOT_MCP_TOOL_CACHE=false"

package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
)

// ID is the Codex harness's id: the agent kind and the provider id.
const ID = harness.ID(agentkind.Codex)

func init() { harness.Register(New()) }

// New is the Codex harness module: the Codex CLI as a workbench session
// agent and as an LLM transport. internal/harness/all registers it.
func New() harness.Harness { return module{} }

// module is the Codex harness. The host packages it serves (sessionfeed,
// sessionagent, …) find its roles through the registry by their own
// interfaces (sessionfeed.Rollouts, sessionagent's adapter, …); harness's
// facets are the cross-package markers.
type module struct{}

func (module) ID() harness.ID { return ID }

func (module) Info() harness.Info {
	return harness.Info{
		Label:       "codex-cli",
		DisplayName: "Codex",
		ProductName: "Codex CLI",
		DocsURL:     "https://github.com/openai/codex",
		Tag:         "Codex",
		Icon:        "terminal",
		Tint:        "teal",
		WireAgent:   adapter{}.WireAgent(),
	}
}

func (module) Caps() harness.Caps {
	llm, _ := caps.For(string(ID))
	return harness.Caps{
		Session:      adapter{}.Caps(),
		LLM:          llm,
		LaunchViaCLI: true,
		Quota:        llm.Quota,
		Unsupported:  maps.Clone(unsupported),
	}
}

func (module) Setup() harness.Setup { return setup{} }

// SessionAdapter is the module's workbench session adapter
// (sessionagent's registry-backed adapter list reads it).
func (module) SessionAdapter() sessionagent.Adapter { return adapter{} }

// SessionAgent facet: the session adapter's answers.

func (module) Normalize(raw []byte) (harness.Event, error) { return adapter{}.Normalize(raw) }
func (module) ComposerNewline() []byte                     { return adapter{}.ComposerNewline() }
func (module) ComposerExactBackspace() bool                { return adapter{}.ComposerExactBackspace() }
func (module) NotFoundReason() string                      { return adapter{}.NotFoundReason() }
func (module) NotFoundMessage() string                     { return adapter{}.NotFoundMessage() }
func (module) StoresTranscriptPath() bool                  { return adapter{}.StoresTranscriptPath() }

// LegacyHookCommands is the per-verb hook lines older installs run
// (adapter.LegacyHookCommands, beside the hook table).
func (module) LegacyHookCommands() []harness.LegacyHook { return adapter{}.LegacyHookCommands() }

// LLM facet.

// ClassifyFailure is the typed failure err carries (the transport wraps
// every failed call in one), else an unknown failure of this provider.
func (module) ClassifyFailure(err error) providers.Failure {
	var f *providers.Failure
	if errors.As(err, &f) {
		return *f
	}
	return providers.Failure{Provider: string(ID), Category: providers.Unknown, Cause: err}
}

// Feed (sessionfeed.Rollouts).

func (module) ParseRollout(r io.Reader, startOffset int64, conv string) (*sessionfeed.Result, error) {
	return ParseRollout(r, startOffset, conv)
}

func (module) LocateRollout(home, sessionID, storedPath string) (string, bool) {
	return LocateRollout(home, sessionID, storedPath)
}

// TranscriptDir is the Codex home the rollouts live under.
func (module) TranscriptDir(e harness.Env) string { return home(e) }

// home is the Codex home: the Env override, else CODEX_HOME when absolute
// (Codex's own rule), else ~/.codex.
func home(e harness.Env) string {
	if o, ok := e.Overrides[ID]; ok && o.Home != nil {
		return o.Home()
	}
	if v := harness.AbsEnv(os.Getenv, "CODEX_HOME"); v != "" {
		return v
	}
	return codexHomeIn("")
}

// setup finds, installs and signs in to the Codex CLI.
type setup struct{}

// Binary is the configured codex_path when it names a file, else the
// Env's finder (FindBinary by default); "" when none finds it.
func (setup) Binary(e harness.Env) (string, string) {
	override := ""
	if e.Config != nil {
		override = e.Config.AgentPath(string(ID))
	}
	if override != "" {
		if info, err := os.Stat(override); err == nil && !info.IsDir() {
			return override, "codex"
		}
	}
	find := func() (string, error) {
		var p string
		if e.LoginShell != nil {
			p = findBinaryIn(e.LoginShell)
		} else {
			p = FindBinary("")
		}
		// The bare "codex" fallback means no install was found.
		if filepath.IsAbs(p) {
			return p, nil
		}
		return "", errors.New("codex not found")
	}
	if o, ok := e.Overrides[ID]; ok && o.Binary != nil {
		find = o.Binary
	}
	if p, err := find(); err == nil {
		return p, "codex"
	}
	return "", "codex"
}

func (setup) InstallRecipe() harness.Install {
	// The cask and the npm package are the ones the Desktop's updater
	// upgrades (CodexSessionAgent's update commands).
	return harness.Install{BrewCask: "codex", NPM: "@openai/codex",
		Native: "curl -fsSL https://chatgpt.com/codex/install.sh | sh"}
}

func (setup) LoginArgv() []string { return []string{"codex", "login"} }

// AuthStatus reads the Codex home's auth.json: no binary is not installed,
// no file signed out, a file naming an auth mode signed in, anything else
// (unreadable, not JSON, no mode) unknown. Only the mode is read, never a
// token.
func (s setup) AuthStatus(_ context.Context, e harness.Env) harness.AuthState {
	if p, _ := s.Binary(e); p == "" {
		return harness.AuthNotInstalled
	}
	b, err := os.ReadFile(filepath.Join(home(e), "auth.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return harness.AuthSignedOut
	}
	if err != nil {
		return harness.AuthUnknown
	}
	var a struct {
		Mode string `json:"auth_mode"`
	}
	if json.Unmarshal(b, &a) != nil || a.Mode == "" {
		return harness.AuthUnknown
	}
	return harness.AuthSignedIn
}

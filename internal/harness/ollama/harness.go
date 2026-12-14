package ollama

import (
	"context"
	"errors"
	"maps"

	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
)

// This file is the module's harness row (spec 2026-12-13-harness-modules
// -design, plan phase 0 Task 4): an OpenAI-compatible model server
// (Ollama, LM Studio, vLLM, llama.cpp) as an LLM transport only. It has no
// workbench session, so no SessionAgent facet; the tool-bearing chat is
// the runtime-B loop (internal/agentloop), which stays generic and is
// built in cmd's transport wiring.

// id is the module's harness id: the provider id the config, the database
// and the ledger already store.
const id harness.ID = "ollama"

func init() { harness.Register(New()) }

// Module is the Ollama harness.
type Module struct{}

// New is the Ollama harness module.
func New() harness.Harness { return Module{} }

// ID implements harness.Harness.
func (Module) ID() harness.ID { return id }

// Info implements harness.Harness: the provider registry's names, so the
// UI and the reports read as before. No agent label or wire value: the
// module has no workbench session.
func (Module) Info() harness.Info {
	p := providers.ByID(string(id))
	return harness.Info{DisplayName: p.DisplayName, ProductName: p.ReportName}
}

// Presentation is Ollama's Swift-side row: no session, no plan usage.
func (Module) Presentation() harness.Presentation { return harness.Presentation{} }

// Caps implements harness.Harness: the transport row only. A local server
// has no subscription, so no quota and no fallback peer.
func (Module) Caps() harness.Caps {
	c, ok := caps.For(string(id))
	if !ok {
		panic("ollama: no capability row in internal/providers/caps")
	}
	return harness.Caps{LLM: c, Unsupported: maps.Clone(unsupported)}
}

// Setup implements harness.Harness.
func (Module) Setup() harness.Setup { return setup{} }

// ClassifyFailure implements harness.LLM. The client and the runtime-B
// loop type their failures where they happen (providers.OllamaFailure from
// the status and body, providers.OllamaRequestFailure for a request that
// got no answer); an error that reaches here untyped is typed as a request
// failure, the way the client's own request path does. nil is the zero
// Failure. Two consequences of that shared path (providers.ProcessFailure):
// a typed failure wrapped by a caller comes back as the inner Failure, so
// the wrapper's text is not in Cause; and an untyped process-shaped error
// (*fs.PathError, *exec.Error, *exec.ExitError — none of which the HTTP
// client raises, but a runtime-B tool might) is typed Transport.
func (Module) ClassifyFailure(err error) providers.Failure {
	var f *providers.Failure
	if errors.As(providers.OllamaRequestFailure(err), &f) {
		return *f
	}
	return providers.Failure{}
}

// setup is the module's Setup: the server is the owner's own (a URL in
// Settings), so there is no CLI to find, install or sign in to.
type setup struct{}

// Binary implements harness.Setup: no executable.
func (setup) Binary(harness.Env) (path, bare string) { return "", "" }

// InstallRecipe implements harness.Setup: the owner installs the server.
func (setup) InstallRecipe() harness.Install { return harness.Install{} }

// LoginArgv implements harness.Setup: no sign-in.
func (setup) LoginArgv() []string { return nil }

// AuthStatus implements harness.Setup: nothing to sign in to, so the state
// is never known as signed in or out.
func (setup) AuthStatus(context.Context, harness.Env) harness.AuthState { return harness.AuthUnknown }

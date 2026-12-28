// Package harnesstest holds fake harness modules for tests in other
// packages. Each one lives for one test: registered through
// harness.RegisterTemporary and removed in t.Cleanup.
package harnesstest

import (
	"context"
	"testing"

	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
)

// UnwiredLLMID is the id of the fake module RegisterUnwiredLLM installs.
const UnwiredLLMID = "unwired-llm"

// unwiredLLM is a registered LLM harness module with a subscription quota
// that no transport builds: the config accepts its id (it may even sit in
// ai.fallback.peers), and every dispatch must refuse it, never run it on
// the default provider.
type unwiredLLM struct{}

func (unwiredLLM) ID() harness.ID { return UnwiredLLMID }
func (unwiredLLM) Info() harness.Info {
	return harness.Info{Label: "Unwired", DisplayName: "Unwired"}
}
func (unwiredLLM) Setup() harness.Setup                    { return nil }
func (unwiredLLM) ClassifyFailure(error) providers.Failure { return providers.Failure{} }
func (unwiredLLM) Caps() harness.Caps {
	return harness.Caps{LLM: caps.Capabilities{Tools: caps.ToolsNone, Quota: true}, Quota: true}
}

// RegisterUnwiredLLM registers the fake unwired LLM module for the test and
// removes it when the test ends; it returns the module's id. Tests using it
// must not run in parallel with tests that read the registry.
func RegisterUnwiredLLM(t testing.TB) string {
	t.Helper()
	t.Cleanup(harness.RegisterTemporary(unwiredLLM{}))
	return UnwiredLLMID
}

// ConnectorCallerID is the id of the fake module RegisterConnectorCaller
// installs.
const ConnectorCallerID = "connector-caller"

// connectorCaller is a registered module that declares its own connector
// call tool and does not reach assistant connectors.
type connectorCaller struct{ tool string }

func (connectorCaller) ID() harness.ID { return ConnectorCallerID }
func (connectorCaller) Info() harness.Info {
	return harness.Info{Label: "Connector caller", DisplayName: "Connector caller"}
}
func (connectorCaller) Setup() harness.Setup { return nil }
func (connectorCaller) Caps() harness.Caps   { return harness.Caps{} }
func (c connectorCaller) Presentation() harness.Presentation {
	return harness.Presentation{ToolClasses: map[string]string{c.tool: harness.ToolClassConnectorCall}}
}

// RegisterConnectorCaller registers a fake module whose tool is of class
// connector_call, for the test, and removes it when the test ends. Tests
// using it must not run in parallel with tests that read the registry.
func RegisterConnectorCaller(t testing.TB, tool string) {
	t.Helper()
	t.Cleanup(harness.RegisterTemporary(connectorCaller{tool: tool}))
}

// LaunchPendingID is the id of the fake module RegisterLaunchPending
// installs.
const LaunchPendingID = "pending-agent"

const pendingWireAgent = "pending_cli"

// launchPending is a registered session agent whose launch is not built
// yet (harness.LaunchPending). It has launch hooks, so a place that goes by
// them alone would take it for another agent.
type launchPending struct{}

var pendingCaps = harness.SessionCaps{LaunchHooks: true, AppSessionID: true}

func (launchPending) ID() harness.ID { return LaunchPendingID }
func (launchPending) Info() harness.Info {
	return harness.Info{Label: LaunchPendingID, DisplayName: "Pending Agent", WireAgent: pendingWireAgent}
}
func (launchPending) Setup() harness.Setup                        { return pendingSetup{} }
func (launchPending) Caps() harness.Caps                          { return harness.Caps{Session: pendingCaps} }
func (launchPending) LaunchPending() string                       { return "its terminal launch is not built yet" }
func (launchPending) Normalize(raw []byte) (harness.Event, error) { return harness.DecodeEvent(raw) }
func (launchPending) ComposerNewline() []byte                     { return nil }
func (launchPending) ComposerExactBackspace() bool                { return false }
func (launchPending) NotFoundReason() string                      { return "pending_not_found" }
func (launchPending) NotFoundMessage() string                     { return "Pending Agent was not found" }
func (launchPending) StoresTranscriptPath() bool                  { return false }
func (launchPending) LegacyHookCommands() []harness.LegacyHook    { return nil }
func (launchPending) SessionAdapter() sessionagent.Adapter        { return pendingAdapter{} }

// pendingSetup finds the binary a test puts in the Env's overrides, else
// none; it has no install recipe, login or sign-in state.
type pendingSetup struct{}

func (pendingSetup) InstallRecipe() harness.Install { return harness.Install{} }
func (pendingSetup) LoginArgv() []string            { return nil }
func (pendingSetup) AuthStatus(context.Context, harness.Env) harness.AuthState {
	return harness.AuthUnknown
}

func (pendingSetup) Binary(e harness.Env) (string, string) {
	if o, ok := e.Overrides[LaunchPendingID]; ok && o.Binary != nil {
		if p, err := o.Binary(); err == nil {
			return p, LaunchPendingID
		}
	}
	return "", LaunchPendingID
}

// pendingAdapter answers what a listing asks. The embedded nil interface
// makes every other call, a launch above all, panic: nothing may get there.
type pendingAdapter struct{ sessionagent.Adapter }

func (pendingAdapter) Kind() sessionagent.Kind            { return LaunchPendingID }
func (pendingAdapter) Caps() sessionagent.Caps            { return pendingCaps }
func (pendingAdapter) WireAgent() string                  { return pendingWireAgent }
func (pendingAdapter) Watch() (sessionagent.Puller, bool) { return nil, false }

// RegisterLaunchPending registers a fake session agent that cannot be
// started yet, for the test, and removes it when the test ends; it returns
// its id. Tests using it must not run in parallel with tests that read the
// registry.
func RegisterLaunchPending(t testing.TB) string {
	t.Helper()
	t.Cleanup(harness.RegisterTemporary(launchPending{}))
	return LaunchPendingID
}

// Package harnesstest holds fake harness modules for tests in other
// packages. Each one lives for one test: registered through
// harness.RegisterTemporary and removed in t.Cleanup.
package harnesstest

import (
	"testing"

	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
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

package transport

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
)

// TestTransport_ModuleWithoutConstructorsReported: a registry provider whose
// module is not registered (or has no Constructors) is reported by
// CheckConstructors, and For panics on it instead of building nothing.
func TestTransport_ModuleWithoutConstructorsReported(t *testing.T) {
	require.NoError(t, CheckConstructors(), "every module is linked in (modules_ext_test.go)")

	registered := lookupModule
	t.Cleanup(func() { lookupModule = registered })
	lookupModule = func(id harness.ID) (harness.Harness, error) {
		if id == "ollama" {
			return nil, errors.New("not registered")
		}
		return registered(id)
	}

	err := CheckConstructors()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ollama")
	assert.PanicsWithValue(t, "transport: no constructors for provider ollama", func() { For("ollama") })
}

// moduleWithoutConstructors is a registered module that builds no clients.
type moduleWithoutConstructors struct{ id harness.ID }

func (m moduleWithoutConstructors) ID() harness.ID     { return m.id }
func (moduleWithoutConstructors) Info() harness.Info   { return harness.Info{} }
func (moduleWithoutConstructors) Caps() harness.Caps   { return harness.Caps{} }
func (moduleWithoutConstructors) Setup() harness.Setup { return nil }

// TestTransport_ModuleLackingConstructorsReported: a registry provider whose
// module is registered but does not implement Constructors is reported by
// CheckConstructors, and For panics on it, naming the provider.
func TestTransport_ModuleLackingConstructorsReported(t *testing.T) {
	require.NoError(t, CheckConstructors(), "every module is linked in (modules_ext_test.go)")

	registered := lookupModule
	t.Cleanup(func() { lookupModule = registered })
	lookupModule = func(id harness.ID) (harness.Harness, error) {
		if id == "ollama" {
			return moduleWithoutConstructors{id: id}, nil
		}
		return registered(id)
	}

	err := CheckConstructors()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ollama")
	assert.PanicsWithValue(t, "transport: no constructors for provider ollama", func() { For("ollama") })
}

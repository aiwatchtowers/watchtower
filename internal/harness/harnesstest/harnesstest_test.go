package harnesstest

import (
	"testing"

	"watchtower/internal/config"
)

// The fake module is known while its test runs and gone after it.
func TestRegisterUnwiredLLMIsRemoved(t *testing.T) {
	t.Run("registered", func(t *testing.T) {
		id := RegisterUnwiredLLM(t)
		if !config.KnownAIProvider(id) {
			t.Fatal("the registered fake is no known provider")
		}
	})
	if config.KnownAIProvider(UnwiredLLMID) {
		t.Fatal("the fake outlived its test")
	}
	t.Run("again", func(t *testing.T) { RegisterUnwiredLLM(t) }) // no duplicate-id panic
}

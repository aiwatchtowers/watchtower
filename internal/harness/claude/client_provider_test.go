package claude

import (
	"testing"

	"watchtower/internal/ai"
)

// Verify at compile time that Client implements Provider.
var _ ai.Provider = (*Client)(nil)

func TestProviderInterface(t *testing.T) {
	// This test verifies that Client satisfies the Provider interface.
	// The actual compliance check is done by the var _ line above.
	t.Log("Client implements ai.Provider")
}

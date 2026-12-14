package digest

import (
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/logredact"
)

// The transport classifier reads the provider's own words through
// logredact.Full: a fingerprinted stderr must still classify.
func TestFILES01_TransportFailureSeesFullText(t *testing.T) {
	err := logredact.Errorf("claude CLI failed (exit 1): %s", logredact.Text("API Error: 529 overloaded_error"))
	require.NotContains(t, err.Error(), "overloaded")
	require.True(t, aiTransportFailure(err))
}

package cmd

import (
	"io"
	"testing"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/config"
	"watchtower/internal/db"
)

// Only the main chat's warm session forwards its helpers' lines.
func TestClaudeSessionOptions_ForwardHelpers(t *testing.T) {
	surface := aiSessionFlagSurface
	t.Cleanup(func() { aiSessionFlagSurface = surface })
	w := sessionWiring{cfg: &config.Config{}, conv: &db.ChatConversation{ID: 1}, warn: io.Discard}
	for s, want := range map[string]bool{"main": true, "target": false, "": false} {
		aiSessionFlagSurface = s
		assert.Equal(t, want, claudeSessionOptions(w, nil).ForwardHelpers, "surface %q", s)
	}
}

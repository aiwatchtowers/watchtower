package claude

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewClaudeGenerator_Initialization(t *testing.T) {
	g := NewGenerator("claude-haiku", "claude-opus", "/opt/claude")
	assert.Equal(t, "claude-haiku", g.modelLight)
	assert.Equal(t, "claude-opus", g.modelStrong)
	assert.Equal(t, "/opt/claude", g.claudePath)
}

package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/aoh/link"
)

// TestAOHSkipTextHubID: a phone with a hub's relay id is told apart and
// the way out named.
func TestAOHSkipTextHubID(t *testing.T) {
	assert.Contains(t, aohSkipText(link.SkipHubID), "belongs to a hub")
}

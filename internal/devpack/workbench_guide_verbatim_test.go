package devpack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/workbenchguide"
)

// asksHeading is the one guide line with no v29 counterpart: topic asks
// holds only the long parts of v29's "Asking the owner" (spec
// 2026-12-15-lean-agent-context-design §1).
const asksHeading = "## Asking the owner — details"

// Spec 2026-12-15 §1: the guide's text moved out of the v29 core word for
// word, so every paragraph of every topic (a heading, a paragraph or a list
// item, one line each in the skill) is a whole line of the shipped v29.
func TestWorkbenchGuide_TopicsAreVerbatimFromV29(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "watchtower-workbench-v29.md"))
	require.NoError(t, err)
	v29 := "\n" + string(b)
	for _, tp := range workbenchguide.Topics() {
		lines := strings.Split(strings.TrimRight(tp.Text, "\n"), "\n")
		require.NotEmpty(t, lines, tp.Name)
		if tp.Name == "asks" {
			require.Equal(t, asksHeading, lines[0])
			lines = lines[1:]
		} else {
			assert.Contains(t, v29, "\n"+lines[0]+"\n", "%s: its heading is v29's", tp.Name)
			assert.True(t, strings.HasPrefix(lines[0], "## "), "%s starts with its section heading", tp.Name)
		}
		for _, line := range lines {
			if line == "" {
				continue
			}
			assert.Contains(t, v29, "\n"+line+"\n", "%s: a paragraph that is not in v29", tp.Name)
		}
	}
}

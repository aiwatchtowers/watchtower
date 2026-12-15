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

// partialTopics are the topics holding only part of a v29 section (spec
// 2026-12-15-lean-agent-context-design §1): the v29 section each comes from,
// and the topic's own heading. Every other topic is a whole v29 section.
var partialTopics = map[string]struct{ section, heading string }{
	"asks":      {"Asking the owner", "## Asking the owner — details"},
	"finishing": {"Finishing a session", "## Finishing a session"},
}

// Spec 2026-12-15 §1: the guide's text moved out of the v29 core word for
// word. A whole-section topic equals its v29 section; a partial topic's
// every line (a paragraph or a list item, one line each in the skill) is a
// whole line of the v29 section it came from.
func TestWorkbenchGuide_TopicsAreVerbatimFromV29(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "watchtower-workbench-v29.md"))
	require.NoError(t, err)
	v29 := string(b)
	for _, tp := range workbenchguide.Topics() {
		text := strings.TrimRight(tp.Text, "\n")
		heading, _, _ := strings.Cut(text, "\n")
		part, partial := partialTopics[tp.Name]
		if !partial {
			name, ok := strings.CutPrefix(heading, "## ")
			require.True(t, ok, "%s starts with its section heading", tp.Name)
			assert.Equal(t, skillSection(t, v29, name), text, "%s is v29's section %q", tp.Name, name)
			continue
		}
		require.Equal(t, part.heading, heading, tp.Name)
		section := "\n" + skillSection(t, v29, part.section) + "\n"
		for _, line := range strings.Split(text, "\n")[1:] {
			if line == "" {
				continue
			}
			assert.Contains(t, section, "\n"+line+"\n", "%s: a line that is not in v29's %q", tp.Name, part.section)
		}
	}
}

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

// partialTopics are the topics holding only part of a shipped section (spec
// 2026-12-15-lean-agent-context-design §1): the section each comes from, the
// topic's own heading, and the shipped core it was cut from. Every
// other topic is a whole v29 section. Topic agents came out of the v30 core
// (the agent bus) when the lean core shipped as v31.
var partialTopics = map[string]struct{ section, heading, from string }{
	"asks":      {"Asking the owner", "## Asking the owner — details", "v29"},
	"finishing": {"Finishing a session", "## Finishing a session", "v29"},
	"agents":    {"Other agents of this workbench", "## Other agents of this workbench — details", "v30"},
}

func shippedCore(t *testing.T, version string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "watchtower-workbench-"+version+".md"))
	require.NoError(t, err)
	return string(b)
}

// Spec 2026-12-15 §1: the guide's text moved out of the shipped core word for
// word. A whole-section topic equals its v29 section; a partial topic's
// every line (a paragraph or a list item, one line each in the skill) is a
// whole line of the shipped section it came from.
func TestWorkbenchGuide_TopicsAreVerbatimFromV29(t *testing.T) {
	v29 := shippedCore(t, "v29")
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
		from := part.from
		section := "\n" + skillSection(t, shippedCore(t, from), part.section) + "\n"
		for _, line := range strings.Split(text, "\n")[1:] {
			if line == "" {
				continue
			}
			assert.Contains(t, section, "\n"+line+"\n", "%s: a line that is not in %s's %q", tp.Name, from, part.section)
		}
	}
}

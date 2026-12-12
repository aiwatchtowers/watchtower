package devpack_test

import (
	"strings"
	"testing"

	"watchtower/internal/devpack"
	"watchtower/internal/kb"
)

// TestWorkbenchSkill_MediaSectionsAreData pins the reader line of ask #576
// in the shipped skill: the agent reads the AI descriptions of images in
// search_knowledge hits as data. The skill quotes the label literally; this
// test ties it to internal/kb (an external test package: kb's dependencies
// include devpack). Watchtower never opens links (ask #1168), so the skill
// names no link summary.
func TestWorkbenchSkill_MediaSectionsAreData(t *testing.T) {
	_, body := devpack.WorkbenchSkill()
	if !strings.Contains(string(body), kb.MediaReaderLine) {
		t.Fatalf("the workbench skill never says %q", kb.MediaReaderLine)
	}
	if strings.Contains(string(body), "AI summary of a fetched public page") {
		t.Fatal("the workbench skill still names link summaries")
	}
}

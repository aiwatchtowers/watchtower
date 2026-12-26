package skills

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

const sectionBody = "# Title\n\nIntro.\n\n## Setup\n\nStep one.\n\n### Detail\n\nMore.\n\n## Images\n\nAttach them.\n"

func TestSection_FromHeadingToNextHeading(t *testing.T) {
	got, ok := Section(sectionBody, "Setup")
	assert.True(t, ok)
	assert.Equal(t, "## Setup\n\nStep one.\n\n### Detail\n\nMore.", got)
}

func TestSection_LastSectionRunsToTheEnd(t *testing.T) {
	got, ok := Section(sectionBody, "  images ")
	assert.True(t, ok)
	assert.Equal(t, "## Images\n\nAttach them.", got)
}

func TestSection_Unknown(t *testing.T) {
	_, ok := Section(sectionBody, "Detail")
	assert.False(t, ok, "a ### heading is not a section")
	assert.Equal(t, []string{"Setup", "Images"}, SectionHeadings(sectionBody))
}

func TestSection_HeadingInsideAFenceIsText(t *testing.T) {
	body := "## Template\n\n```markdown\n## Example\n```\n\nAfter.\n\n## Next\n\nEnd.\n"
	got, ok := Section(body, "Template")
	assert.True(t, ok)
	assert.Equal(t, "## Template\n\n```markdown\n## Example\n```\n\nAfter.", got)
	_, ok = Section(body, "Example")
	assert.False(t, ok)
	assert.Equal(t, []string{"Template", "Next"}, SectionHeadings(body))
}

func TestSection_NestedFenceClosesOnlyOnItsOwnRun(t *testing.T) {
	body := "## Doc\n\n````markdown\n```go\n## Inner\n```\n## Still inner\n````\n\n## Next\n"
	assert.Equal(t, []string{"Doc", "Next"}, SectionHeadings(body))
	body = "## Doc\n\n```\n```go\n## Inner\n```\n\n## Next\n"
	assert.Equal(t, []string{"Doc", "Next"}, SectionHeadings(body), "an info string does not close a fence")
}

func TestSection_FourSpacesInIsNotAFence(t *testing.T) {
	body := "## Doc\n\n```\n    ```\n## Inner\n```\n\n## Next\n"
	assert.Equal(t, []string{"Doc", "Next"}, SectionHeadings(body))
}

func TestSection_TabInIsNotAFence(t *testing.T) {
	body := "## Doc\n\n```\n\t```\n## Inner\n```\n\n## Next\n"
	assert.Equal(t, []string{"Doc", "Next"}, SectionHeadings(body))
}

func TestSection_FenceInAListItem(t *testing.T) {
	body := "## Doc\n\n- ```\n  ## Inner\n  ```\n\n## Next\n"
	assert.Equal(t, []string{"Doc", "Next"}, SectionHeadings(body))
}

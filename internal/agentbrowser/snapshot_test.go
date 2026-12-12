package agentbrowser

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterSnapshotInteractiveOnly(t *testing.T) {
	got, err := filterSnapshot(readFixture(t, "snapshots", "page.yml"), "", 0, true)
	require.NoError(t, err)
	assert.Equal(t, `- link "Acme home" [ref=e3] [cursor=pointer]
- link "Docs" [ref=e5] [cursor=pointer]
- link "Pricing" [ref=e6] [cursor=pointer]
- textbox "Search docs" [ref=e11]
- button "Search" [ref=e12] [cursor=pointer]
- checkbox "Remember me" [ref=e15]
- combobox "Region" [ref=e17]
- link "About" [ref=e19] [cursor=pointer]`, got)
}

func TestFilterSnapshotScope(t *testing.T) {
	snap := readFixture(t, "snapshots", "page.yml")

	got, err := filterSnapshot(snap, "e10", 0, false)
	require.NoError(t, err)
	assert.Equal(t, `- search [ref=e10]:
  - textbox "Search docs" [ref=e11]
  - button "Search" [ref=e12] [cursor=pointer]`, got)

	// depth 1 is the scope element and its children.
	got, err = filterSnapshot(snap, "e13", 1, false)
	require.NoError(t, err)
	assert.Equal(t, `- list [ref=e13]:
  - listitem [ref=e14]:
  - listitem [ref=e16]:`, got)

	got, err = filterSnapshot(snap, "e13", 0, true)
	require.NoError(t, err)
	assert.Equal(t, "- checkbox \"Remember me\" [ref=e15]\n- combobox \"Region\" [ref=e17]", got)

	// A ref that only appears inside a name is not the element.
	_, err = filterSnapshot(`- paragraph [ref=e1]: see [ref=e9]`, "e9", 0, false)
	require.EqualError(t, err, `no element with ref "e9" in the snapshot`)
	_, err = filterSnapshot(snap, "e99", 0, false)
	require.EqualError(t, err, `no element with ref "e99" in the snapshot`)
}

func TestFindInSnapshot(t *testing.T) {
	snap := readFixture(t, "snapshots", "page.yml")

	assert.Equal(t, "- textbox \"Search docs\" [ref=e11]\n- button \"Search\" [ref=e12] [cursor=pointer]",
		findInSnapshot(snap, "SEARCH"))
	assert.Equal(t, `- combobox "Region" [ref=e17]`, findInSnapshot(snap, "combobox"))
	// Headings and paragraphs are not interactive.
	assert.Empty(t, findInSnapshot(snap, "Getting started"))
	assert.Empty(t, findInSnapshot(snap, "nothing like it"))
}

func TestFindInSnapshotIsCapped(t *testing.T) {
	snap := ""
	for range maxFindResults + 5 {
		snap += "- button \"Go\" [ref=e1]\n"
	}
	got := findInSnapshot(snap, "go")
	assert.Contains(t, got, "(5 more matches not shown; narrow the query)")
}

func TestSnapshotChanges(t *testing.T) {
	got := snapshotChanges(readFixture(t, "snapshots", "page.yml"), readFixture(t, "snapshots", "page-after.yml"))
	assert.Equal(t, `- paragraph [ref=e9]: Welcome to the Acme docs.
- checkbox "Remember me" [ref=e15]
+ paragraph [ref=e9]: Welcome back.
+ alert [ref=e20]: Saved`, got)

	assert.Equal(t, "no changes", snapshotChanges("- a\n- b", "- a\n- b"))
	// Duplicates count: a second identical line is an addition.
	assert.Equal(t, `+ button "Go" [ref=e2]`, snapshotChanges(`- button "Go" [ref=e2]`, "- button \"Go\" [ref=e2]\n- button \"Go\" [ref=e2]"))
}

// Playwright YAML-quotes a whole key whose name holds ": " (single quotes,
// ” for a quote; or double quotes with escapes): those controls stay
// findable and listed.
func TestQuotedSnapshotKeys(t *testing.T) {
	snap := readFixture(t, "snapshots", "quoted.yml")
	got, err := filterSnapshot(snap, "", 0, true)
	require.NoError(t, err)
	assert.Equal(t, `- button "Save: draft" [ref=e5] [cursor=pointer]
- link "Rock 'n' roll: live" [ref=e6] [cursor=pointer]
- textbox "Note: \"draft\"" [ref=e7]: Draft`, got)

	assert.Equal(t, `- button "Save: draft" [ref=e5] [cursor=pointer]`, findInSnapshot(snap, "save:"))
	assert.Equal(t, `- link "Rock 'n' roll: live" [ref=e6] [cursor=pointer]`, findInSnapshot(snap, "rock 'n'"))

	sub, err := filterSnapshot(snap, "e6", 0, false)
	require.NoError(t, err)
	assert.Equal(t, "- 'link \"Rock ''n'' roll: live\" [ref=e6] [cursor=pointer]':\n  - /url: https://example.com/live", sub)
}

// depth without scope_ref counts levels from the top of the page, in the
// interactive-only list too.
func TestFilterSnapshotDepthWithoutScope(t *testing.T) {
	snap := readFixture(t, "snapshots", "quoted.yml")
	got, err := filterSnapshot(snap, "", 1, true)
	require.NoError(t, err)
	assert.Contains(t, got, `ref=e5`)
	got, err = filterSnapshot("- main [ref=e1]:\n  - list [ref=e2]:\n    - button \"Deep\" [ref=e3]", "", 1, true)
	require.NoError(t, err)
	assert.Empty(t, got, "e3 is two levels down")
}

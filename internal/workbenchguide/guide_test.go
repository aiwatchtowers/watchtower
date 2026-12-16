package workbenchguide

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every embedded topic file has a table entry, and every entry has a file:
// a topic added on one side only would be unreachable or would panic.
func TestTopics_EveryFileHasAnEntryAndBack(t *testing.T) {
	files, err := fs.Glob(topicFiles, "topics/*.md")
	require.NoError(t, err)
	var fromFiles []string
	for _, f := range files {
		fromFiles = append(fromFiles, strings.TrimSuffix(strings.TrimPrefix(f, "topics/"), ".md"))
	}
	var fromTable []string
	for _, tp := range Topics() {
		fromTable = append(fromTable, tp.Name)
		assert.NotEmpty(t, tp.When, tp.Name)
		assert.NotContains(t, tp.When, "\n", "%s: When is one line", tp.Name)
		assert.True(t, strings.HasPrefix(tp.Text, "## "), "%s starts with its section heading", tp.Name)
	}
	assert.ElementsMatch(t, fromFiles, fromTable)
}

func TestTopics_FixedOrderAndLookup(t *testing.T) {
	var names []string
	for _, tp := range Topics() {
		names = append(names, tp.Name)
		got, ok := Lookup(tp.Name)
		require.True(t, ok, tp.Name)
		assert.Equal(t, tp, got)
	}
	assert.Equal(t, []string{"setup", "asks", "review-rounds", "finishing", "images", "git", "blocked", "board-language", "agents"}, names)
	for _, tp := range Topics() {
		assert.True(t, Known(tp.Name), tp.Name)
	}
	for _, name := range []string{"nope", "", "Setup", "topics/setup"} {
		_, ok := Lookup(name)
		assert.False(t, ok, name)
		assert.False(t, Known(name), name)
	}
}

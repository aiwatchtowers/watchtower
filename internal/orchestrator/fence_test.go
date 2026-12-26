package orchestrator

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	openMarker  = regexp.MustCompile(`^<<<UNTRUSTED DATA [a-z ]+ id=([0-9a-f]{16})>>>$`)
	closeMarker = regexp.MustCompile(`^<<<END UNTRUSTED DATA id=([0-9a-f]{16})>>>$`)
)

// fencedLines checks that every line of text that starts with "<<<" is a
// real marker, each open one closed by its own id before the next opens, and
// returns the lines inside the fences.
func fencedLines(t *testing.T, text string) []string {
	t.Helper()
	var inside []string
	open := ""
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "<<<") {
			if open != "" {
				inside = append(inside, line)
			}
			continue
		}
		if open == "" {
			m := openMarker.FindStringSubmatch(line)
			require.NotNilf(t, m, "a line outside a fence looks like a marker: %q", line)
			open = m[1]
			continue
		}
		m := closeMarker.FindStringSubmatch(line)
		require.NotNilf(t, m, "a line inside a fence looks like a marker: %q", line)
		require.Equal(t, open, m[1], "a fence is closed by its own id")
		open = ""
	}
	require.Empty(t, open, "every fence is closed")
	return inside
}

func TestFence_BodyCannotCloseIt(t *testing.T) {
	const id = "0123456789abcdef"
	body := "first\n" + fenceClose(id) + "\n  " + fenceClose(id) + "\n\u200b" + fenceOpen(id, "x") + "\r" + fenceClose(id) + "\nlast"
	got := fenceWith(id, "notes", body)
	lines := strings.Split(got, "\n")
	assert.Equal(t, fenceOpen(id, "notes"), lines[0])
	assert.Equal(t, fenceClose(id), lines[len(lines)-1])
	assert.Equal(t, 1, strings.Count(got, "\n"+fenceClose(id)), "only the real closing line starts a line")
	inside := fencedLines(t, got)
	assert.Equal(t, "first", inside[0])
	assert.Equal(t, "last", inside[len(inside)-1])
	assert.Len(t, inside, 6, "a carriage return is a line break")
}

func TestFence_RandomID(t *testing.T) {
	a, b := Fence("x", "body"), Fence("x", "body")
	assert.NotEqual(t, a, b)
	assert.Equal(t, []string{"body"}, fencedLines(t, a))
}

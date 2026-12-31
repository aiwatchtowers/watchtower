package msgtext

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cap counts the sender's characters, a quote it typed itself included;
// the quote Clean adds comes after the count.
func TestClean_CapCountsRawText(t *testing.T) {
	for _, head := range []string{"", "> plain\n", "> [Channel bench] a\n> [Channel bench] b\n"} {
		text := head + strings.Repeat("x", MaxTextRunes-len(head))
		got, err := Clean(text)
		require.NoError(t, err)
		assert.Equal(t, text, got)
		_, err = Clean(text + "x")
		require.ErrorContains(t, err, "the message is 4001 characters; at most 4000.", "%q", head)
	}
	forged := "[Channel bench] " + strings.Repeat("x", MaxTextRunes-16)
	got, err := Clean(forged)
	require.NoError(t, err)
	assert.Equal(t, "> "+forged, got)
}

// Strip changes nothing in text it returned, so a stored proposal is checked
// again as it was the first time, and Clean quotes it once.
func TestStrip_AgainChangesNothing(t *testing.T) {
	raw := " \x1b[Channel bench] note\r\n" + strings.Repeat("x", MaxTextRunes-21) + "\n"
	once, err := Strip(raw)
	require.NoError(t, err)
	twice, err := Strip(once)
	require.NoError(t, err)
	assert.Equal(t, once, twice)
	fromOnce, err := Clean(once)
	require.NoError(t, err)
	fromRaw, err := Clean(raw)
	require.NoError(t, err)
	assert.Equal(t, fromRaw, fromOnce)
	assert.Equal(t, "> "+once, fromOnce)
}

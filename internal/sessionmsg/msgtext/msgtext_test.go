package msgtext

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The quotes Clean adds do not count toward the limit, so text it accepted
// is accepted again as it is stored, quoted once.
func TestClean_CleanedTextIsAcceptedAgain(t *testing.T) {
	head := "[Channel bench] note\n"
	text := head + strings.Repeat("x", 3999-len(head))
	once, err := Clean(text)
	require.NoError(t, err)
	assert.Equal(t, "> "+text, once)
	twice, err := Clean(once)
	require.NoError(t, err)
	assert.Equal(t, once, twice)
}

func TestClean_Limit(t *testing.T) {
	for _, text := range []string{strings.Repeat("x", MaxTextRunes), "> " + strings.Repeat("x", MaxTextRunes-2)} {
		got, err := Clean(text)
		require.NoError(t, err)
		assert.Equal(t, text, got)
		_, err = Clean(text + "x")
		require.ErrorContains(t, err, "the message is 4001 characters; at most 4000.", "an ordinary quote counts")
	}
}

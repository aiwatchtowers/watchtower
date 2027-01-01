package sessionfeed

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPromptHash(t *testing.T) {
	const prompt = "You are a helper.\n\nAdd the filters, do not merge"
	hash := PromptHash(prompt)
	require.Len(t, hash, 64)
	for name, tc := range map[string]struct {
		recorded string
		same     bool
	}{
		"as it was":               {prompt, true},
		"trimmed or padded":       {" " + prompt + "\n", true},
		"wrapped anew":            {"You are a helper.\r\nAdd the filters,\n  do not merge", true},
		"with a harness reminder": {prompt + "\n<system-reminder>Today is Friday.</system-reminder>", true},
		"with words added":        {prompt + "\n\nImages: /tmp/acme/a.png", false},
		"cut":                     {"Add the filters, do not merge", false},
		"in other letters":        {"you are a helper.\n\nadd the filters, do not merge", false},
	} {
		t.Run(name, func(t *testing.T) {
			e, ok := ClassifyUserText("u1", tc.recorded)
			require.True(t, ok)
			assert.Equal(t, tc.same, e.HasPromptHash(hash))
			assert.False(t, e.HasPromptHash(""), "nothing recorded")
		})
	}
	for _, none := range []string{"", " \n", WatchmanPrefix + "pick up from the branch's state."} {
		assert.Empty(t, PromptHash(none), "%q", none)
	}
	assert.False(t, Entry{Kind: KindPeer, Text: prompt}.HasPromptHash(hash), "another's entry")
}

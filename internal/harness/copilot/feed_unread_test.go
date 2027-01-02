package copilot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionfeed"
)

// An event the feed cannot read is a line of the owner's when it may be his.
func TestCopilotOwnerWordsOfAnEventNotRead(t *testing.T) {
	const note = sessionfeed.DoubtMark + "[a message here could not be read whole]"
	long := strings.Repeat("x", sessionfeed.MaxLineBytes)
	for name, tc := range map[string]struct {
		line string
		want []string
	}{
		"words, then files":   {`{"type":"user.message","data":{"content":"do not merge yet","attachments":["` + long + `"]}}`, []string{sessionfeed.DoubtMark + "do not merge yet"}},
		"a long text":         {`{"type":"user.message","data":{"content":"do not merge yet` + long + `"}}`, []string{note}},
		"a renamed field":     {`{"type":"user.message","data":{"body":"do not merge yet"}}`, []string{note}},
		"a broken event":      {`{"type":"user.mess`, []string{note}},
		"a large tool result": {`{"type":"tool.execution_complete","data":{"result":"` + long + `"}}`, nil},
		"an unknown event":    {`{"type":"new.event","data":{}}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), eventsFile)
			require.NoError(t, os.WriteFile(path, []byte(tc.line+"\n"), 0o600))
			res, err := sessionfeed.ReadMainFrom(t.Context(), sessionfeed.Conversation{AgentSessionID: "A", Path: path, Harness: ID}, nil)
			require.NoError(t, err)
			var got []string
			for _, e := range res.Entries {
				got = append(got, sessionfeed.OwnerWords(e))
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

package agy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionfeed"
)

// A step the feed cannot read does not end the read of the owner's words: it
// is one line of his when it may be his, and none when it is the agent's.
func TestAgyOwnerWordsOfAStepNotRead(t *testing.T) {
	const note = "[a message here could not be read whole]"
	long := strings.Repeat("x", sessionfeed.MaxLineBytes)
	stepAt := func(n int, typ, content string) string {
		return fmt.Sprintf(`{"step_index":%d,"created_at":"2026-12-31T09:05:00Z","type":%q,"content":%q}`, n, typ, content)
	}
	for name, tc := range map[string]struct {
		line string
		want []string
	}{
		"a long text":              {stepAt(1, stepUser, "do not merge yet"+long), []string{sessionfeed.DoubtMark + note}},
		"words before a long part": {`{"step_index":1,"type":"USER_INPUT","content":"<USER_REQUEST>\ndo not merge yet\n</USER_REQUEST>","media":"` + long + `"}`, []string{sessionfeed.DoubtMark + "do not merge yet"}},
		"no text":                  {stepAt(1, stepUser, ""), []string{sessionfeed.DoubtMark + note}},
		"a broken step":            {`{"step_index":1,"created_at":"2026-12-31T09:05:00Z","ty`, []string{sessionfeed.DoubtMark + note}},
		"a large tool result":      {stepAt(1, stepResult, long), nil},
		"a step of a new type":     {stepAt(1, "NEW_TYPE", "x"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript.jsonl")
			body := stepAt(0, stepUser, "one") + "\n" + tc.line + "\n" + stepAt(2, stepModel, "two") + "\n"
			require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
			res, err := sessionfeed.ReadMainFrom(t.Context(), convAt(path), nil)
			require.NoError(t, err)
			var got []string
			for _, e := range res.Entries {
				if e.Kind == sessionfeed.KindOwner && e.Text != "one" {
					got = append(got, sessionfeed.OwnerWords(e))
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

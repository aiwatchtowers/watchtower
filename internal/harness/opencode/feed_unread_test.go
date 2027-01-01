package opencode

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/sessionfeed"
)

// A log line the feed cannot read is a line of the owner's when it may be his.
func TestOpenCodeOwnerWordsOfALineNotRead(t *testing.T) {
	const note = sessionfeed.DoubtMark + "[a message here could not be read whole]"
	long := strings.Repeat("x", sessionfeed.MaxLineBytes)
	prompt := func(text, files string) string {
		return ev(17, inboxEnqueued, `{"inboxID":"msg_2","item":{"type":"user","payload":{"text":"`+text+`","files":["`+files+`"],"agents":[]}}}`)
	}
	for name, tc := range map[string]struct {
		line string
		want []string
	}{
		"words, then files":    {prompt("do not merge yet", long), []string{sessionfeed.DoubtMark + "do not merge yet"}},
		"a long text":          {prompt("do not merge yet"+long, ""), []string{note}},
		"a newer form":         {evOf(feedConv, 17, 99, inboxEnqueued, `{"inboxID":"msg_2","item":{"type":"user","payload":{"text":"do not merge yet"}}}`), []string{sessionfeed.DoubtMark + "do not merge yet"}},
		"a broken line":        {`{"id":"evt_17","created":1797275017000,"ty` + "\n", []string{note}},
		"another conversation": {evOf("ses_0009", 17, 1, inboxEnqueued, `{"item":{"type":"user","payload":{"text":"`+long+`"}}}`), nil},
		"a large tool result":  {ev(17, "session.tool.success", `{"id":"call_1","content":"`+long+`"}`), nil},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFeedRig(t, opencodetest.Script{exportCall: {Exit: 1}})
			prev := theFeed
			theFeed = g.r
			t.Cleanup(func() { theFeed = prev })
			g.write(t, typed(16, "msg_1", "one"), tc.line)
			res, err := sessionfeed.ReadMainFrom(t.Context(), g.c, nil)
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

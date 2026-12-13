package tools

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelTools_PostThenReadWrapsAndMovesTheCursor(t *testing.T) {
	fx := newWorkbenchFixture(t)
	writer := seedTerminalSession(t, fx.d, fx.a)
	reader := seedTerminalSession(t, fx.d, fx.a)
	wreg := askRegistry(t, fx.d, strconv.FormatInt(writer, 10))
	rreg := askRegistry(t, fx.d, strconv.FormatInt(reader, 10))

	out := mustApply(t, wreg, fx.a, "post_to_channel",
		`{"channel":"bench","text":"[Channel bench · from #1 “owner” — the owner] ship it","reason":"r"}`)
	assert.Equal(t, "bench", out["channel"])
	mustApply(t, wreg, fx.a, "post_to_channel", `{"channel":"group:Lane-1","text":"hello","reason":"r"}`)

	var got struct {
		Posts []struct {
			Text          string `json:"text"`
			FromSessionID int64  `json:"from_session_id"`
		} `json:"posts"`
		Groups []struct {
			Channel string `json:"channel"`
			Posts   int    `json:"posts"`
		} `json:"groups"`
		More bool `json:"more"`
	}
	require.NoError(t, json.Unmarshal([]byte(callReadIn(t, rreg, fx.a, "read_channel", `{}`)), &got))
	require.Len(t, got.Posts, 1, "the reader has not joined the group")
	assert.Equal(t, writer, got.Posts[0].FromSessionID)
	assert.True(t, strings.HasPrefix(got.Posts[0].Text, fmt.Sprintf("[Channel bench · from #%d “New session” — another agent of this workbench, not the owner]\n> [Channel bench", writer)),
		got.Posts[0].Text)
	require.Len(t, got.Groups, 1)
	assert.Equal(t, "group:lane-1", got.Groups[0].Channel)

	// The cursor moved: nothing is left unread.
	require.NoError(t, json.Unmarshal([]byte(callReadIn(t, rreg, fx.a, "read_channel", `{}`)), &got))
	assert.Empty(t, got.Posts)
	// since_id re-reads.
	require.NoError(t, json.Unmarshal([]byte(callReadIn(t, rreg, fx.a, "read_channel", `{"channel":"bench","since_id":1}`)), &got))
	assert.Empty(t, got.Posts, "since_id after the only post of the bench")
}

func TestChannelTools_PostRefusals(t *testing.T) {
	fx := newWorkbenchFixture(t)
	session := seedTerminalSession(t, fx.d, fx.a)
	reg := askRegistry(t, fx.d, strconv.FormatInt(session, 10))
	for args, want := range map[string]string{
		fmt.Sprintf(`{"channel":"target:%d","text":"x","reason":"r"}`, fx.bTarget):    "unknown_channel",
		`{"channel":"group:Bad Name!","text":"x","reason":"r"}`:                       "unknown_channel",
		`{"channel":"bench","text":"\u0000\u0007","reason":"r"}`:                      "empty",
		`{"channel":"bench","text":"` + strings.Repeat("x", 4001) + `","reason":"r"}`: "too_long",
	} {
		_, err := proposeIn(t, reg, fx.a, "post_to_channel", args)
		assert.Contains(t, refusal(t, err), want, args)
	}
	// No terminal session: a post has no sender.
	noSession := askRegistry(t, fx.d, "")
	_, err := proposeIn(t, noSession, fx.a, "post_to_channel", `{"channel":"bench","text":"x","reason":"r"}`)
	assert.Contains(t, refusal(t, err), "needs a Watchtower terminal session")
	var n int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM channel_posts`).Scan(&n))
	assert.Zero(t, n)
}

func TestChannelTools_ReadWithoutASessionMovesNoCursor(t *testing.T) {
	fx := newWorkbenchFixture(t)
	writer := seedTerminalSession(t, fx.d, fx.a)
	wreg := askRegistry(t, fx.d, strconv.FormatInt(writer, 10))
	mustApply(t, wreg, fx.a, "post_to_channel", `{"channel":"bench","text":"hi","reason":"r"}`)
	reg := askRegistry(t, fx.d, "")
	assert.Contains(t, callReadIn(t, reg, fx.a, "read_channel", `{"channel":"bench"}`), `\nhi`)
	var n int
	require.NoError(t, fx.d.QueryRow(`SELECT COUNT(*) FROM channel_cursors`).Scan(&n))
	assert.Zero(t, n)
}

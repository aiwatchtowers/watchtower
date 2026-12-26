package agentbrowser

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/devpack"
)

// Every `allowed` answer names the command the folder's allow rule holds, by
// its absolute path; the other answers name none.
func TestBrowserRequest_AllowedNamesTheCommand(t *testing.T) {
	ctx := context.Background()
	const bin = "/Applications/Acme Tools/watchtower"
	line := "\nrun it as: " + devpack.BrowserCommand(bin) + " <verb>"
	t.Run("session", func(t *testing.T) {
		a := newAsker(t)
		a.rd.Bin = bin
		text, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.NotContains(t, text, bin, "it waits")
		a.answer(t, a.latest(t).AskID, grantAnswer(optNone, ""))
		text, err = a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.com"+line, text)
		text, err = a.ask(ctx, "example.com") // the grant in force
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.com"+line, text)
	})
	t.Run("chat, while it waits", func(t *testing.T) {
		a := newChatAsker(t)
		a.rd.Bin = bin
		a.tick = func(time.Duration) { a.approve(t, `{"answer":`+grantAnswer(optNone, "")+`}`) }
		text, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.com"+line, text)
	})
	t.Run("refused", func(t *testing.T) {
		a := newAsker(t)
		a.rd.Bin = bin
		_, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		a.answer(t, a.latest(t).AskID, `{"answers":[],"dismissed":true}`)
		text, _ := a.ask(ctx, "example.com")
		assert.NotContains(t, text, bin)
	})
	// A path that is not known is not guessed: the skill's plain command stands.
	t.Run("no path", func(t *testing.T) {
		a := newAsker(t)
		a.rd.Bin = "watchtower"
		_, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		a.answer(t, a.latest(t).AskID, grantAnswer(optNone, ""))
		text, err := a.ask(ctx, "example.com")
		require.NoError(t, err)
		assert.Equal(t, "allowed: example.com", text)
	})
}

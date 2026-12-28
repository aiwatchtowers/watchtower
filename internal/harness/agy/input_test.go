package agy_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all"
	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionhost"
)

// agy's composer as captured on 1.6.4 (L0-6): CR submits, Ctrl-J (LF), Esc
// then CR and a bracketed paste keep the line break, 0x7f deletes one
// character, and a line sent while agy works is queued as a turn of its own.
func TestAgyComposerProfile(t *testing.T) {
	h, err := harness.Lookup("agy")
	require.NoError(t, err)
	a, ok := h.(harness.SessionAgent)
	require.True(t, ok)

	assert.Equal(t, []byte{0x0A}, a.ComposerNewline())
	assert.True(t, a.ComposerExactBackspace())
	adapter, ok := sessionagent.Of("agy")
	require.True(t, ok)
	assert.Equal(t, a.ComposerNewline(), adapter.ComposerNewline())
	assert.Equal(t, a.ComposerExactBackspace(), adapter.ComposerExactBackspace())

	p := sessionhost.ProfileFor("agy")
	assert.Equal(t, []byte{0x0D}, p.Submit)
	assert.Equal(t, []byte{0x0A}, p.Newline)
	assert.True(t, p.ExactDraft)
	assert.True(t, sessionhost.IsSubmit([]byte("a\r"), false, p))
	for _, keeps := range []string{"a\n", "a\x1b\r", "\x1b[200~a\nb\x1b[201~"} {
		assert.False(t, sessionhost.IsSubmit([]byte(keeps), false, p), "%q", keeps)
	}

	// The Desktop and the phone type by the presentation row, the Go host by
	// the adapter.
	in := h.(harness.Presenter).Presentation().Session.Input
	assert.Equal(t, string(p.Submit), in.Submit)
	assert.Equal(t, string(p.Newline), in.Newline)
	assert.Equal(t, p.ExactDraft, in.ExactDraft)
	assert.Equal(t, p.PasteSettle, time.Duration(in.PasteSettleMS)*time.Millisecond)
	assert.Equal(t, p.SubmitSettle, time.Duration(in.SettleMS)*time.Millisecond)

	// agy queues a line sent while it works, but as a new turn, and it takes
	// no line of Watchtower's until it is idle.
	assert.False(t, h.Caps().Session.TakesLineWhileWorking())
}

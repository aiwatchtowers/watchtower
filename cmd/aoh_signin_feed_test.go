package cmd

import (
	"encoding/json"
	"io"
	"net/url"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub"
)

// TestAOHSigninFeedURLPrompt: in a terminal, `aoh signin --ics` asks for the
// feed URL by its name, hidden like a secret (the URL carries the feed's
// token), never as "Password:", and sends what was typed.
func TestAOHSigninFeedURLPrompt(t *testing.T) {
	writeActionsConfig(t)
	dir := hubShortDir(t)
	aohSigninSeams(t, func(*url.URL) { t.Error("an ICS sign-in opened a browser") })
	got := make(chan hub.ControlRequest, 1)
	scriptHub(t, dir, func(dec *json.Decoder, enc *json.Encoder) {
		var r hub.ControlRequest
		if dec.Decode(&r) != nil {
			return
		}
		got <- r
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, OK: true})
		_ = enc.Encode(hub.ControlAnswer{Op: r.Op, Event: hub.EventAOHSigninDone, OK: true, Name: "Team"})
		_ = dec.Decode(&r)
	})

	ptm, tty, err := pty.Open()
	require.NoError(t, err)
	t.Cleanup(func() { _ = ptm.Close(); _ = tty.Close() })
	go func() { _, _ = io.Copy(io.Discard, ptm) }() // drain the terminal side
	_, err = ptm.WriteString("https://cal.example.com/feed/secret.ics\n")
	require.NoError(t, err)

	// Bounded: a prompt that stopped seeing a terminal would read the tty to
	// an EOF that never comes.
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := runAOHFrom(t, tty, "signin", "--ics", "--label", "Team")
		done <- result{out, err}
	}()
	var res result
	select {
	case res = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("aoh signin --ics did not return: the feed URL was not read from the terminal")
	}
	require.NoError(t, res.err)
	assert.Contains(t, res.out, "Feed URL: \n")
	assert.NotContains(t, res.out, "Password")
	assert.NotContains(t, res.out, "secret.ics", "the URL is not echoed")
	var r hub.ControlRequest
	select {
	case r = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("the hub got no sign-in request")
	}
	require.NotNil(t, r.OAuthStart.ICS)
	assert.Equal(t, "https://cal.example.com/feed/secret.ics", r.OAuthStart.ICS.URL)
}

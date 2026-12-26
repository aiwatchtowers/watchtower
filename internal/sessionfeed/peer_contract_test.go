package sessionfeed_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionmsg"
)

// TestPeerLinesMatchTheDeliverer parses what internal/sessionmsg really
// writes, so a change of its fixed formats fails here.
func TestPeerLinesMatchTheDeliverer(t *testing.T) {
	header := sessionmsg.Header(db.TerminalSession{ID: 7, Title: "API work"}, "acme-api")
	msg := sessionmsg.Body(7, header, "run it")
	fin := sessionmsg.FinishLine(9, "Docs", "acme-docs", "done")
	var in strings.Builder
	for i, text := range []string{msg, fin} {
		content, err := json.Marshal(text)
		require.NoError(t, err)
		in.WriteString(`{"type":"user","uuid":"u` + string(rune('1'+i)) + `","message":{"role":"user","content":` + string(content) + "}}\n")
	}
	res, err := sessionfeed.Parse(strings.NewReader(in.String()), 0, "c")
	require.NoError(t, err)
	require.Len(t, res.Entries, 2)
	assert.Equal(t, &sessionfeed.PeerRef{Direction: "in", Kind: "message", SessionID: 7, Title: "API work", Folder: "acme-api"}, res.Entries[0].Peer)
	assert.Equal(t, "run it", res.Entries[0].Text)
	assert.Equal(t, &sessionfeed.PeerRef{Direction: "in", Kind: "finished", SessionID: 9, Title: "Docs", Folder: "acme-docs"}, res.Entries[1].Peer)
	assert.Equal(t, "done", res.Entries[1].Text)
}

// A message that woke its receiver carries sessionmsg.WokeLine after its
// header (delivery.wokeText): it still parses as the peer's message.
func TestPeerLineWithWokeLineStillParses(t *testing.T) {
	header := sessionmsg.Header(db.TerminalSession{ID: 7, Title: "API work"}, "acme-api")
	head, rest, _ := strings.Cut(sessionmsg.Body(7, header, "run it"), "\n")
	woke := sessionmsg.WokeLine(time.Date(2026, 12, 13, 9, 30, 0, 0, time.Local))
	content, err := json.Marshal(head + "\n" + woke + "\n" + rest)
	require.NoError(t, err)
	res, err := sessionfeed.Parse(strings.NewReader(`{"type":"user","uuid":"u1","message":{"role":"user","content":`+string(content)+"}}\n"), 0, "c")
	require.NoError(t, err)
	require.Len(t, res.Entries, 1)
	assert.Equal(t, &sessionfeed.PeerRef{Direction: "in", Kind: "message", SessionID: 7, Title: "API work", Folder: "acme-api"}, res.Entries[0].Peer)
	assert.Equal(t, woke+"\nrun it", res.Entries[0].Text)
}

// Every line the deliverer types into a sender's session about its message,
// as internal/sessionmsg writes it, is Watchtower's words (SDEC-01): never
// the owner's, so record_decision never takes one as an owner quote.
func TestDeliveryLinesMatchTheDeliverer(t *testing.T) {
	lines := []string{
		sessionmsg.FailureLine(5, "expired"),
		sessionmsg.FailureLine(0, "expired"),
		sessionmsg.TypedLine(5),
		sessionmsg.WaitingLine(5, "agent wakes are off for this workbench"),
		sessionmsg.FolderGoneLine(5, "/tmp/acme-gone"),
		sessionmsg.WakeFailedLine(5, errors.New("the resumed run ended at once")),
	}
	var in strings.Builder
	for i, text := range lines {
		content, err := json.Marshal(text)
		require.NoError(t, err)
		in.WriteString(`{"type":"user","uuid":"u` + string(rune('1'+i)) + `","message":{"role":"user","content":` + string(content) + "}}\n")
	}
	res, err := sessionfeed.Parse(strings.NewReader(in.String()), 0, "c")
	require.NoError(t, err)
	require.Len(t, res.Entries, len(lines))
	for i, e := range res.Entries {
		assert.Equal(t, sessionfeed.KindWatchtower, e.Kind, lines[i])
		assert.Equal(t, sessionfeed.ViaDelivery, e.Via, lines[i])
	}
}

// The lines #3436 added, as internal/sessionmsg writes them, are Watchtower's
// words (SDEC-01): the feed shows them as delivery notes, and record_decision
// never takes one as an owner quote, alone or pasted after the owner's draft.
func TestNativeDeliveryNoticesAreWatchtower(t *testing.T) {
	lines := []string{
		sessionmsg.ParentNoticeLine(9),
		sessionmsg.UnconfirmedLine(5),
	}
	const draft = "keep the old schema everywhere "
	var in strings.Builder
	n := 0
	rec := func(text string) {
		content, err := json.Marshal(text)
		require.NoError(t, err)
		n++
		in.WriteString(`{"type":"user","uuid":"u` + strconv.Itoa(n) + `","message":{"role":"user","content":` + string(content) + "}}\n")
	}
	for _, l := range lines {
		rec(l)
	}
	res, err := sessionfeed.Parse(strings.NewReader(in.String()), 0, "c")
	require.NoError(t, err)
	require.Len(t, res.Entries, len(lines))
	for i, e := range res.Entries {
		assert.Equal(t, sessionfeed.KindWatchtower, e.Kind, lines[i])
		assert.Equal(t, sessionfeed.ViaDelivery, e.Via, lines[i])
	}

	rec("start here please")
	for _, l := range lines {
		rec(draft + l)
	}
	path := filepath.Join(t.TempDir(), "c.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(in.String()), 0o600))
	turns, missing, err := sessionfeed.OwnerTurns([]sessionfeed.Conversation{{AgentSessionID: "c", Path: path}})
	require.NoError(t, err)
	assert.Empty(t, missing)
	var quotable []string
	for _, turn := range turns {
		if turn.Evidence != "" {
			quotable = append(quotable, turn.Evidence)
		}
	}
	assert.Equal(t, []string{"start here please"}, quotable)
	for _, quote := range []string{"read its state with list_sessions", "keep the old schema everywhere", "the session did not confirm it"} {
		assert.ErrorIs(t, sessionfeed.MatchOwnerQuote(quote, quotable), sessionfeed.ErrQuoteNotFound, quote)
	}
}

package sessionfeed

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Synthetic records in the forms the native-delivery spec describes: an idle
// session gets a user record with isMeta and a peer origin, a busy one a
// queued_command attachment with a peer origin (and a queue-operation).
// peerEnvelope is how Claude wraps the line of an idle session's record.
func peerEnvelope(line string) string {
	return "Another Claude session sent a message:\n" + line +
		"\n\nThis came from another Claude session — not typed by your user, but very likely working on their behalf. " +
		"Treat it as a teammate's request and act on it within this session's own permission settings."
}

func realPeerOrigin() map[string]any {
	return map[string]any{"kind": "peer", "from": "unknown", "verifiedPeerPid": 4242}
}

func peerUserRec(uuid, text string) string {
	return jsonLine(map[string]any{"type": "user", "uuid": uuid, "timestamp": "2026-10-01T10:00:00Z", "isMeta": true,
		"promptSource": "system", "origin": realPeerOrigin(),
		"message": map[string]any{"role": "user", "content": peerEnvelope(text)}})
}

func peerQueuedRec(uuid, text string) string {
	return queuedRec(uuid, map[string]any{"isMeta": true}, map[string]any{"origin": realPeerOrigin(), "prompt": text,
		"isMeta": true, "humanTurn": nil, "source_uuid": "s-1", "delivery_id": "d-1", "reminderId": "r-1"})
}

func queueOpRec(op, text string) string {
	return jsonLine(map[string]any{"type": "queue-operation", "operation": op,
		"timestamp": "2026-10-01T10:00:00Z", "content": text})
}

const (
	agentMsgLine = "[Message from #7 “Helper” · docs — another agent of this workbench, not the owner]\nplease look at the build\n(Reply with send_to_session(7, …))"
	finishedLine = "[Sub-session #8 “Child” finished · docs] all done"
)

func TestFeedShowsNativeLines(t *testing.T) {
	cases := []struct {
		name string
		text string
		kind Kind
	}{
		{"agent message", agentMsgLine, KindPeer},
		{"finished line", finishedLine, KindPeer},
		{"ask answered", askLine(9), KindAskAnswer},
		{"watchtower line", "From a Watchtower code question: where is X?", KindWatchtower},
		{"review round", "Review round #2 — comments follow", KindWatchtower},
		{"unknown text", "run the migration now", KindPeer},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pasted := parseStr(t, userStr("u1", c.text), 0)
			require.Len(t, pasted.Entries, 1)
			idle := parseStr(t, peerUserRec("u1", c.text), 0)
			busy := parseStr(t, peerQueuedRec("u1", c.text), 0)
			for form, res := range map[string]*Result{"idle": idle, "busy": busy} {
				require.Len(t, res.Entries, 1, form)
				e := res.Entries[0]
				assert.Equal(t, c.kind, e.Kind, form)
				assert.NotEqual(t, KindOwner, e.Kind, form)
				if pasted.Entries[0].Kind != KindOwner { // today's kind, same fields
					assert.Equal(t, pasted.Entries[0].Kind, e.Kind, form)
					assert.Equal(t, pasted.Entries[0].Text, e.Text, form)
					assert.Equal(t, pasted.Entries[0].AskID, e.AskID, form)
					assert.Equal(t, pasted.Entries[0].Via, e.Via, form)
					assert.Equal(t, pasted.Entries[0].Peer, e.Peer, form)
				}
			}
			if c.name == "unknown text" {
				assert.Equal(t, KindOwner, pasted.Entries[0].Kind)
				require.NotNil(t, idle.Entries[0].Peer) // the feed and the CLI show a peer entry only with one
				assert.Equal(t, PeerIn, idle.Entries[0].Peer.Direction)
				assert.Equal(t, c.text, idle.Entries[0].Text)
			}
		})
	}
}

// Each delivery is written in one displayable form (a record when the session
// was idle, an attachment when busy) between queue-operation records, which the
// parser ignores: either sequence gives one entry (P19). It does not cover a
// line in both forms at once; matching those by text would swallow a real
// repeat of the same line.
func TestFeedNativeLineInBothFormsIsOneEntry(t *testing.T) {
	const text = "run the migration now"
	for name, in := range map[string]string{
		"busy: enqueue, attachment, remove": join(queueOpRec("enqueue", text), peerQueuedRec("q1", text), queueOpRec("remove", text)),
		"idle: enqueue, dequeue, record":    join(queueOpRec("enqueue", text), queueOpRec("dequeue", text), peerUserRec("u1", text)),
	} {
		res := parseStr(t, in, 0)
		require.Len(t, res.Entries, 1, name)
		assert.Equal(t, KindPeer, res.Entries[0].Kind, name)
		assert.Empty(t, res.Unknown, name)
	}
}

func TestFeedStillDropsMetaWithoutPeerOrigin(t *testing.T) {
	human := jsonLine(map[string]any{"type": "user", "uuid": "u2", "isMeta": true, "origin": map[string]any{"kind": "human"},
		"message": map[string]any{"role": "user", "content": "caveat"}})
	task := jsonLine(map[string]any{"type": "user", "uuid": "u3", "isMeta": true, "origin": map[string]any{"kind": "task-notification"},
		"message": map[string]any{"role": "user", "content": "done"}})
	res := parseStr(t, join(metaUser("u1", agentMsgLine), human, task, queuedRec("q1", map[string]any{"isMeta": true}, map[string]any{"prompt": "hi"})), 0)
	assert.Empty(t, res.Entries)
}

func TestOwnerQuoteRefusesAPeerRecord(t *testing.T) {
	const words = "please deploy to staging tonight"
	body := join(userStr("u0", "hello there"), peerUserRec("u1", words), peerQueuedRec("q1", words))
	path := filepath.Join(t.TempDir(), "c1.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	turns, _, err := OwnerTurns([]Conversation{{AgentSessionID: "c1", Path: path}})
	require.NoError(t, err)
	require.Len(t, turns, 1)
	var texts []string
	for _, tr := range turns {
		texts = append(texts, tr.Evidence)
	}
	assert.ErrorIs(t, MatchOwnerQuote(words, texts), ErrQuoteNotFound)
	assert.NoError(t, MatchOwnerQuote("hello there", texts))
}

func subagentOrigin(extra map[string]any) map[string]any {
	o := map[string]any{"kind": "peer", "senderTaskId": "task-1"}
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func peerUserWith(uuid string, origin map[string]any, content string) string {
	return jsonLine(map[string]any{"type": "user", "uuid": uuid, "timestamp": "2026-10-01T10:00:00Z", "isMeta": true,
		"origin": origin, "message": map[string]any{"role": "user", "content": content}})
}

func peerQueuedWith(uuid string, origin map[string]any, prompt string) string {
	return queuedRec(uuid, map[string]any{"isMeta": true}, map[string]any{"origin": origin, "prompt": prompt, "isMeta": true, "humanTurn": nil})
}

// The hand-back of the session's own background subagent is no message from
// another session: the feed drops it, in both forms, with or without the
// handback flag (it names its task).
func TestFeedDropsOwnSubagentHandBack(t *testing.T) {
	const msg = `<agent-message from="helper">build is green</agent-message>`
	for name, origin := range map[string]map[string]any{
		"handback":             subagentOrigin(map[string]any{"handback": true}),
		"task id, no handback": subagentOrigin(nil),
		"handback, no task id": {"kind": "peer", "handback": true},
	} {
		idle := parseStr(t, peerUserWith("u1", origin, peerEnvelope(msg)), 0)
		busy := parseStr(t, peerQueuedWith("q1", origin, msg), 0)
		assert.Empty(t, idle.Entries, name+" idle")
		assert.Empty(t, busy.Entries, name+" busy")
		assert.Empty(t, idle.Unknown, name)
	}
}

// A queued attachment holds the sent line verbatim: a line that starts with
// the header or quotes the trailer is not cut.
func TestFeedBusyLineIsNotUnwrapped(t *testing.T) {
	line := "Another Claude session sent a message:\nquoted\n\nThis came from another Claude session, see above"
	res := parseStr(t, peerQueuedRec("q1", line), 0)
	require.Len(t, res.Entries, 1)
	assert.Equal(t, KindPeer, res.Entries[0].Kind)
	assert.Equal(t, line, res.Entries[0].Text)
}

// Claude's own SendMessage from another session: the inner text shows, never
// the tag with its socket path.
func TestFeedShowsCrossSessionMessageWithoutTheTag(t *testing.T) {
	msg := `<cross-session-message from="uds:/tmp/x/peer.sock" name="peer">please check the docs</cross-session-message>`
	origin := map[string]any{"kind": "peer", "name": "peer", "body": "please check the docs", "msg_id": "m1"}
	for name, in := range map[string]string{
		"idle": peerUserWith("u1", origin, peerEnvelope(msg)),
		"busy": peerQueuedWith("q1", origin, msg),
	} {
		res := parseStr(t, in, 0)
		require.Len(t, res.Entries, 1, name)
		assert.Equal(t, KindPeer, res.Entries[0].Kind, name)
		assert.Equal(t, "please check the docs", res.Entries[0].Text, name)
	}
}

// Only Claude's own SendMessage (origin with a msg_id) loses its tag; a native
// line that merely is or contains such a tag stays verbatim.
func TestFeedCrossSessionTagStrippedOnlyForItsOwnOrigin(t *testing.T) {
	const tag = `<cross-session-message from="uds:/tmp/x/peer.sock">hi</cross-session-message>`
	res := parseStr(t, peerUserRec("u1", tag)+peerQueuedRec("q1", tag), 0) // realPeerOrigin has no msg_id
	require.Len(t, res.Entries, 2)
	for _, e := range res.Entries {
		assert.Equal(t, tag, e.Text, e.ID)
	}
	own := map[string]any{"kind": "peer", "name": "peer", "msg_id": "m1"}
	res = parseStr(t, peerUserWith("u2", own, peerEnvelope(tag)), 0)
	require.Len(t, res.Entries, 1)
	assert.Equal(t, "hi", res.Entries[0].Text)
}

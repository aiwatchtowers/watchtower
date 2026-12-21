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

// One line written in both forms (the queue-operation of a busy session, then
// the attachment or the record) gives one entry (P19).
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

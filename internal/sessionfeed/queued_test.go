package sessionfeed

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// queueAt is a queue-operation record of a given second.
func queueAt(op, text, second string) string {
	rec := map[string]any{"type": "queue-operation", "operation": op, "timestamp": "2026-10-01T10:00:" + second + "Z"}
	if text != "" {
		rec["content"] = text
	}
	return jsonLine(rec)
}

func takenRec(uuid, text string) string { return queuedRec(uuid, nil, map[string]any{"prompt": text}) }

type ownerRead struct{ id, words, second string }

func ownerReads(entries []Entry) []ownerRead {
	out := []ownerRead{}
	for _, e := range entries {
		if e.Kind == KindOwner && !TypedByOthers(e.Text) {
			out = append(out, ownerRead{e.ID, OwnerWords(e), e.At.Format("05")})
		}
	}
	return out
}

// A line typed in a turn is read while it waits, behind the mark of a line that
// may not be the owner's, and once when the agent took it.
func TestReadMainFrom_LineTypedInATurn(t *testing.T) {
	busy := assistantRec("a1", "m1", textB("working"))
	wait := queueAt("enqueue", "do not merge", "05")
	doubt := DoubtMark + "do not merge"
	peer := func(rec string) string { return wait + queueAt("remove", "do not merge", "06") + rec }
	for name, tc := range map[string]struct {
		records string
		want    []ownerRead
	}{
		"waits":                 {busy + wait, []ownerRead{{"Q0", doubt, "05"}}},
		"put back by the owner": {busy + wait + queueAt("popAll", "do not merge", "06"), []ownerRead{{"Q0", doubt, "05"}}},
		"taken in the turn":     {busy + wait + queueAt("remove", "do not merge", "06") + takenRec("u1", "do not merge"), []ownerRead{{"u1", "do not merge", "05"}}},
		"taken after the turn":  {busy + wait + queueAt("dequeue", "", "06") + userStr("u1", "do not merge"), []ownerRead{{"u1", "do not merge", "05"}}},
		"typed twice, one taken": {busy + wait + queueAt("enqueue", "do not merge", "07") + takenRec("u1", "do not merge"),
			[]ownerRead{{"u1", "do not merge", "05"}, {"Q1", doubt, "07"}}},
		"typed twice, both taken": {busy + wait + queueAt("enqueue", "do not merge", "07") + takenRec("u1", "do not merge") + takenRec("u2", "do not merge"),
			[]ownerRead{{"u1", "do not merge", "05"}, {"u2", "do not merge", "07"}}},
		"taken in an unknown mode": {busy + wait + queuedRec("u1", nil, map[string]any{"prompt": "do not merge", "commandMode": "later"}),
			[]ownerRead{{"Q0", doubt, "05"}}},
		"taken from an unknown origin": {busy + wait + queuedRec("u1", nil, map[string]any{"prompt": "do not merge", "origin": map[string]any{"kind": "later"}}),
			[]ownerRead{{"Q0", doubt, "05"}}},
		"a task's in the turn": {busy + wait + queuedRec("u1", nil, map[string]any{"prompt": "do not merge", "origin": map[string]any{"kind": "task-notification"}}),
			[]ownerRead{}},
		"another session's in the turn":    {busy + peer(peerQueuedRec("p1", "do not merge")), []ownerRead{}},
		"another session's after the turn": {busy + queueAt("enqueue", peerEnvelope("do not merge"), "05") + queueAt("dequeue", "", "06") + peerUserRec("p1", "do not merge"), []ownerRead{}},
		"another session's, waits":         {busy + queueAt("enqueue", peerEnvelope("do not merge"), "05"), []ownerRead{}},
		"Watchtower's message, waits":      {busy + queueAt("enqueue", agentMsgLine, "05"), []ownerRead{}},
		"Watchman's own line, waits":       {busy + queueAt("enqueue", "Watchman: refused “make lint”: no. Do something else.", "05"), []ownerRead{}},
		"a task's notice, waits":           {busy + queueAt("enqueue", "<task-notification>\n<task-id>t1</task-id>\n</task-notification>", "05"), []ownerRead{}},
	} {
		t.Run(name, func(t *testing.T) {
			c := writeConv(t, t.TempDir(), "A", tc.records)
			res, err := ReadMainFrom(context.Background(), c, nil)
			require.NoError(t, err)
			got := ownerReads(res.Entries)
			for i := range got { // the offset is the record's, not the case's
				if IsQueuedID(got[i].id) {
					got[i].id = "Q" + map[string]string{"05": "0", "07": "1"}[got[i].second]
				}
			}
			assert.Equal(t, tc.want, got)
			for _, taken := range res.Taken {
				assert.Empty(t, taken.ID, "an owner's line was queued in this read")
			}

			feed, err := Build([]Conversation{c}, nil, nil)
			require.NoError(t, err)
			for _, e := range feed.Entries {
				assert.False(t, IsQueuedID(e.ID), "the feed on screen shows it once it is taken")
			}
		})
	}
}

// What a read gave as waiting, the next one tells to be taken, and whose it is.
func TestReadMainFrom_TakenSinceTheCursor(t *testing.T) {
	for name, tc := range map[string]struct{ then, id string }{
		"in the turn":       {takenRec("u1", "do not merge"), "u1"},
		"after the turn":    {queueAt("dequeue", "", "06") + userStr("u1", "do not merge"), "u1"},
		"another session's": {peerQueuedRec("p1", "do not merge"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			c := writeConv(t, t.TempDir(), "A", assistantRec("a1", "m1", textB("working"))+queueAt("enqueue", "do not merge", "05"))
			first, err := ReadMainFrom(context.Background(), c, nil)
			require.NoError(t, err)
			f, err := os.OpenFile(c.Path, os.O_APPEND|os.O_WRONLY, 0)
			require.NoError(t, err)
			_, err = f.WriteString(tc.then)
			require.NoError(t, err)
			require.NoError(t, f.Close())
			res, err := ReadMainFrom(context.Background(), c, &Cursor{Conv: "A", Offset: first.Offset, Mark: first.Mark})
			require.NoError(t, err)
			require.Len(t, res.Taken, 1)
			assert.Equal(t, tc.id, res.Taken[0].ID)
			assert.Equal(t, DoubtMark+"do not merge", OwnerWords(res.Taken[0].Queued))
		})
	}
}

// A queued line over the limit is not passed over in silence; what the queue
// did with it is no line.
func TestReadMainFrom_QueuedLineTooLong(t *testing.T) {
	long := repeat("x", MaxLineBytes)
	op := func(name string) string { // the record's own order of fields
		return `{"type":"queue-operation","operation":"` + name + `","timestamp":"2026-10-01T10:00:05Z","content":"` + long + "\"}\n"
	}
	c := writeConv(t, t.TempDir(), "A", op("enqueue")+op("remove"))
	res, err := ReadMainFrom(context.Background(), c, nil)
	require.NoError(t, err)
	assert.Len(t, ownerReads(res.Entries), 1)
}

// An enqueue in an unknown form may be the owner's.
func TestReadMainFrom_QueuedLineInAnUnknownForm(t *testing.T) {
	rec := func(fields string) string {
		return `{"type":"queue-operation",` + fields + `"timestamp":"2026-10-01T10:00:05Z"}` + "\n"
	}
	for name, tc := range map[string]struct {
		fields string
		want   []string
	}{
		"blocks":     {`"operation":"enqueue","content":[{"type":"text","text":"do not merge"}],`, []string{DoubtMark + "do not merge"}},
		"an object":  {`"operation":"enqueue","content":{"said":"do not merge"},`, []string{DoubtMark + unreadNote}},
		"none":       {`"operation":"enqueue",`, []string{DoubtMark + unreadNote}},
		"empty":      {`"operation":"enqueue","content":"",`, nil},
		"no enqueue": {`"operation":"dequeue",`, nil},
		"unknown op": {`"operation":{"kind":"enqueue"},"content":"do not merge",`, []string{DoubtMark + "do not merge"}},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := ReadMainFrom(context.Background(), writeConv(t, t.TempDir(), "A", rec(tc.fields)), nil)
			require.NoError(t, err)
			var got []string
			for _, r := range ownerReads(res.Entries) {
				got = append(got, r.words)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

package ownerlines

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionfeed"
)

func rec(t *testing.T, v map[string]any, at time.Time) string {
	t.Helper()
	v["timestamp"] = at.Format("2006-01-02T15:04:05.000Z")
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw) + "\n"
}

func queueRec(t *testing.T, op, text string, at time.Time) string {
	return rec(t, map[string]any{"type": "queue-operation", "operation": op, "content": text}, at)
}

func tookRec(t *testing.T, id, text, from string, at time.Time) string {
	return rec(t, map[string]any{"type": "attachment", "uuid": id, "attachment": map[string]any{
		"type": "queued_command", "commandMode": "prompt", "prompt": text, "origin": map[string]any{"kind": from}}}, at)
}

// A line typed while the agent works is there at once, in doubt; taken, it is
// the same line with no doubt, also in a read of the whole transcript.
func TestSession_LineTypedInATurn(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, "start")
	f.state("working")
	f.append(convA, queueRec(t, "enqueue", "do not merge", f.tick()))
	require.Equal(t, []string{"start", sessionfeed.DoubtMark + "do not merge"}, f.lines())
	before, err := f.read()
	require.NoError(t, err)
	f.append(convA, queueRec(t, "remove", "do not merge", f.tick())+tookRec(t, "u9", "do not merge", "human", f.tick()))
	after, err := f.read()
	require.NoError(t, err)
	assert.Equal(t, []string{"start", "do not merge"}, texts(after.Lines))
	assert.True(t, Same(before.Lines[1], after.Lines[1]), "no new line for a decision that had it")
	_, saved := f.saved()
	assert.Equal(t, []string{"start", "do not merge"}, saved)

	f.handOver(handedOver.Add(-time.Hour)) // every conversation is read from its start
	assert.Equal(t, []string{"start", "do not merge"}, f.lines())
}

// The line is taken and the whole transcript read anew in one step.
func TestSession_LineTypedInATurnReadAnew(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.state("working")
	f.append(convA, queueRec(t, "enqueue", "do not merge", f.tick()))
	require.Equal(t, marked("do not merge"), f.lines())
	f.append(convA, tookRec(t, "u9", "do not merge", "human", f.tick()))
	f.handOver(handedOver.Add(-time.Hour))
	assert.Equal(t, []string{"do not merge"}, f.lines())
	_, saved := f.saved()
	assert.Equal(t, []string{"do not merge"}, saved)
}

func TestSession_LineTypedInATurnNotTaken(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.state("working")
	f.append(convA, queueRec(t, "enqueue", "do not merge", f.tick()))
	require.Equal(t, marked("do not merge"), f.lines())
	f.append(convA, queueRec(t, "popAll", "do not merge", f.tick()))
	f.state("waiting")
	assert.Equal(t, marked("do not merge"), f.lines(), "it only makes Watchman more careful")
}

func TestSession_QueuedLineOfAnotherSession(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.state("working")
	f.append(convA, queueRec(t, "enqueue", "please look", f.tick()))
	require.Equal(t, marked("please look"), f.lines())
	f.append(convA, tookRec(t, "p1", "please look", "peer", f.tick()))
	assert.Empty(t, f.lines())
	_, saved := f.saved()
	assert.Empty(t, saved)
}

func TestSession_SameTextTypedTwiceInATurn(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.state("working")
	f.append(convA, queueRec(t, "enqueue", "stop", f.tick())+queueRec(t, "enqueue", "stop", f.tick()))
	require.Equal(t, append(marked("stop"), marked("stop")...), f.lines())
	f.append(convA, tookRec(t, "u1", "stop", "human", f.tick())+tookRec(t, "u2", "stop", "human", f.tick()))
	assert.Equal(t, []string{"stop", "stop"}, f.lines())
	assert.Equal(t, []string{"stop", "stop"}, f.lines())
}

// Nothing proves that it was another's: the saved line stays, in doubt.
func TestSession_QueuedLineTakenInAnUnknownForm(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.state("working")
	f.append(convA, queueRec(t, "enqueue", "do not merge", f.tick()))
	require.Equal(t, marked("do not merge"), f.lines())
	f.append(convA, tookRec(t, "u1", "do not merge", "later", f.tick()))
	assert.Equal(t, marked("do not merge"), f.lines())
	_, saved := f.saved()
	assert.Equal(t, marked("do not merge"), saved)
}

// A line he put back and sent later is a second line of that later time: an
// approval between the two did not read it.
func TestUnread_ALinePutBackAndSentLater(t *testing.T) {
	f := newFixture(t, "claude")
	p := Place{SessionID: sessionID, WorkbenchID: 1, FolderRoot: folderRoot, Branch: taskBranch}
	f.open(convA)
	f.state("working")
	f.append(convA, queueRec(t, "enqueue", "hold on", f.tick()))
	require.Equal(t, marked("hold on"), f.lines())
	f.append(convA, queueRec(t, "popAll", "hold on", f.tick()))
	f.state("waiting")
	first := f.unread(p)
	require.Equal(t, marked("hold on"), setTexts(first))
	f.approves(1, p, false, first.ReadTo)
	require.Empty(t, setTexts(f.unread(p)))

	f.turn(convA, "hold on")
	assert.Equal(t, []string{"hold on"}, setTexts(f.unread(p)))
	assert.Equal(t, append(marked("hold on"), "hold on"), f.lines())
}

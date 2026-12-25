package ideas

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// recapGen is a model that is, or is not, on this Mac.
type recapGen struct {
	fakeGen
	local bool // Meetings are ticked
}

func (g *recapGen) StaysLocal(context.Context) bool { return g.local }

const dayAge = 24 * time.Hour

type recapRig struct {
	t   *testing.T
	d   *db.DB
	gen *recapGen
	p   *Pipeline
}

func newRecapRig(t *testing.T, local bool) *recapRig {
	t.Helper()
	d := newTestDB(t)
	seedWorkspace(t, d)
	gen := &recapGen{local: local}
	gen.reply = func(string) (string, error) { return `{"ops":[]}`, nil }
	return &recapRig{t: t, d: d, gen: gen, p: New(d, testCfg(), gen, testLogger())}
}

// recording stores one of that age, its recap waiting when recap is empty.
func (r *recapRig) recording(title, recap string, age time.Duration) int64 {
	r.t.Helper()
	id := seedTranscriptForIdeas(r.t, r.d, title, recap, time.Now().Add(-age))
	if recap == "" {
		waits, err := r.d.MarkTranscriptWaiting("meeting.recap", id, time.Now().Add(-age))
		require.NoError(r.t, err)
		require.True(r.t, waits)
	}
	return id
}

// run is one consolidate run; it returns the transcript mark after it.
func (r *recapRig) run() int64 {
	r.t.Helper()
	_, _, err := r.p.runConsolidate(context.Background())
	require.NoError(r.t, err)
	_, _, mark, err := r.d.GetIdeasFloors()
	require.NoError(r.t, err)
	return mark
}

// Past the 48 hours too the mark stands before a recording while its recap
// waits. Once the recap is there, its ideas and those after it are extracted.
func TestConsolidate_WaitingRecapHoldsTheMark(t *testing.T) {
	r := newRecapRig(t, true)
	before := r.recording("Before", `{"ideas":["first"],"key_decisions":[]}`, 30*dayAge)
	waiting := r.recording("Waiting", "", 29*dayAge)
	after := r.recording("After", `{"ideas":["third"],"key_decisions":[]}`, time.Hour)

	assert.Equal(t, before, r.run())
	assert.Equal(t, before, r.run(), "a run with nothing to show moves no mark either")
	assert.Equal(t, 1, r.gen.calls)

	_, err := r.d.Exec(`UPDATE meeting_transcripts SET summary_json = '{"ideas":["second"],"key_decisions":[]}' WHERE id = ?`, waiting)
	require.NoError(t, err)
	require.NoError(t, r.d.ClearLocalState("meeting.recap", fmt.Sprint(waiting)))
	r.gen.reply = func(user string) (string, error) {
		assert.Contains(t, user, `"second"`)
		assert.Contains(t, user, `"third"`)
		return fmt.Sprintf(`{"ops":[{"op":"new_idea","title":"Second","essence":"e",
			"mentions":[{"source":"meeting","ref":"transcript:%d","quote":"second","author":"","said_at":""}]}]}`, waiting), nil
	}
	assert.Equal(t, after, r.run())
	ideas, err := r.d.ListIdeas(db.IdeaFilter{})
	require.NoError(t, err)
	require.Len(t, ideas, 1)
	assert.Equal(t, "Second", ideas[0].Title)
}

// A recap given up on leaves no waiting row, so the mark goes on.
func TestConsolidate_RecapGivenUpOnHoldsNothing(t *testing.T) {
	r := newRecapRig(t, true)
	id := r.recording("Too long", "", 3*dayAge)
	require.Zero(t, r.run())

	require.NoError(t, r.d.SkipTranscript("meeting.recap", id, db.TranscriptTooLong, time.Now()))
	assert.Equal(t, id, r.run())
}

// A recap that never comes, such as one the local model times out on every day,
// does not hold the later meetings for ever, whether Meetings are ticked or not.
func TestConsolidate_WaitingRecapIsBounded(t *testing.T) {
	for _, ticked := range []bool{true, false} {
		t.Run(fmt.Sprintf("ticked=%v", ticked), func(t *testing.T) {
			r := newRecapRig(t, ticked)
			var logged bytes.Buffer
			r.p.logger = log.New(&logged, "", 0)
			old := r.recording("Never came", "", 31*dayAge)
			require.NoError(t, r.d.TranscriptTried("meeting.recap", old, time.Now()))
			r.recording("May still come", "", 29*dayAge)

			assert.Equal(t, old, r.run())
			assert.Contains(t, logged.String(), fmt.Sprintf("recording %d: its recap still waits", old))
		})
	}
}

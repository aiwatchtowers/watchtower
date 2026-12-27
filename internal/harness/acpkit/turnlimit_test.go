package acpkit

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The order each harness was seen to send, with its own marker.
func TestTurnLimit_Markers(t *testing.T) {
	text := Step{Kind: StepMessage}
	message := func(id string) Step { return Step{Kind: StepMessage, ID: id} }
	announce := func(id string) Step { return Step{Kind: StepAnnounced, ID: id} }
	end := func(id string) Step { return Step{Kind: StepEnded, ID: id} }
	mark := Step{Kind: StepUsage, Usage: json.RawMessage(`{"response":true}`)}
	other := Step{Kind: StepUsage, Usage: json.RawMessage(`{"used":1,"size":2}`)}
	every := func(json.RawMessage) bool { return true }
	some := func(raw json.RawMessage) bool { return string(raw) == string(mark.Usage) }
	for name, tc := range map[string]struct {
		marker func(json.RawMessage) bool
		steps  []Step
		want   int
	}{
		"a marker ahead of each response": {every, []Step{
			mark, message("1"), announce("a"), end("a"), mark, message("2"),
		}, 2},
		"a marker behind the text of its response": {some, []Step{
			other, text, mark, announce("a"), end("a"), text, mark,
		}, 2},
		"a notice ahead of the first marker": {every, []Step{text, mark, message("1")}, 1},
		"tools of one response, one after another": {every, []Step{
			mark, announce("a"), end("a"), announce("b"), end("b"), announce("c"), end("c"), mark, message("2"),
		}, 2},
		"responses that show nothing":           {every, []Step{mark, mark, mark}, 3},
		"no marker: the stream is counted":      {some, []Step{other, message("1"), announce("a"), end("a"), other, message("2")}, 2},
		"markers from the third response on":    {every, []Step{message("1"), message("2"), message("3"), mark, mark}, 4},
		"no marker asked for: usage is no step": {nil, []Step{mark, message("1"), mark, announce("a"), mark, end("a"), mark, message("2"), mark}, 2},
	} {
		none := TurnLimit{Marker: tc.marker}
		at, below := TurnLimit{Max: tc.want, Marker: tc.marker}, TurnLimit{Max: tc.want - 1, Marker: tc.marker}
		stopped := false
		for _, s := range tc.steps {
			assert.False(t, none.Passed(s), "%s: 0 is no limit", name)
			assert.False(t, at.Passed(s), "%s: stopped within the limit", name)
			stopped = below.Passed(s) || stopped
		}
		assert.Equal(t, tc.want, none.Turns(), name)
		assert.Equal(t, tc.want > 1, stopped, "%s: one less", name)
	}
}

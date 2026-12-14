package watchmanact

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
)

// A park text equal to an offered option is stored as that label
// (questionAnswer), not as a free answer: the journal's authorship rule
// (db.WatchmanWroteAskAnswer) still reads it as the twin's answer.
func TestParkTextStoredAsALabelIsTheTwinsAnswer(t *testing.T) {
	e := newTwinEnv(t)
	park := ParkedPrefix + "the owner decides the store"
	payload := `{"questions":[{"id":"a","question":"Which store?","options":[{"label":"SQLite"},{"label":"` + park + `"}]}]}`
	askID, _ := e.fileAsk(asks.KindQuestion, "Which store?", payload, "ask")

	var p asks.Payload
	require.NoError(t, json.Unmarshal([]byte(payload), &p))
	ans, ok := textAnswer(asks.KindQuestion, p, park)
	require.True(t, ok)
	require.Equal(t, []string{park}, ans.Answers[0].Labels, "the real path stores it as a label")
	raw, err := json.Marshal(ans)
	require.NoError(t, err)
	_, err = e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = ? WHERE id = ?`, string(raw), askID)
	require.NoError(t, err)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked' WHERE ref_kind = 'ask' AND ref_id = ?`, askID)
	require.NoError(t, err)

	twin, err := e.db.WatchmanWroteAskAnswer(context.Background(), askID)
	require.NoError(t, err)
	assert.True(t, twin)
}

// textAnswer never writes a review (or a folder suggestion), so a parked
// review the owner answered later is his even when the label or note he
// chose starts with the park prefix.
func TestParkedReviewAnsweredByOwnerIsTheOwners(t *testing.T) {
	e := newTwinEnv(t)
	park := ParkedPrefix + "the owner decides the store"
	askID, _ := e.reviewAsk(planDoc)
	_, ok := textAnswer(asks.KindReview, asks.Payload{}, park)
	require.False(t, ok, "the twin never writes a review's answer")

	owner := `{"answers":[{"id":"a","labels":["` + park + `"]}],"note":"` + park + `","checklist":[],"comments":[]}`
	_, err := e.db.Exec(`UPDATE owner_asks SET status = 'answered', answer = ? WHERE id = ?`, owner, askID)
	require.NoError(t, err)
	_, err = e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked' WHERE ref_kind = 'ask' AND ref_id = ?`, askID)
	require.NoError(t, err)

	twin, err := e.db.WatchmanWroteAskAnswer(context.Background(), askID)
	require.NoError(t, err)
	assert.False(t, twin)
}

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/ideas"
	"watchtower/internal/localonly"
)

// A pressed Find Ideas that was planned for the cloud while the model came back
// says so in one sentence, without the errors around it.
func TestIdeasMine_ModelBackIsTheReasonAlone(t *testing.T) {
	database := setupIdeasTestEnv(t)
	defer database.Close()
	require.NoError(t, database.UpsertWorkspace(db.Workspace{ID: "T1", Name: "Test"}))
	now := time.Now().Unix()
	digestID, err := database.UpsertDigest(db.Digest{
		ChannelID: "C1", Type: "channel", PeriodFrom: float64(now), PeriodTo: float64(now + 60),
		Summary: "s", Topics: "[]", Decisions: "[]", ActionItems: "[]", PeopleSignals: "[]", Situations: "[]",
	})
	require.NoError(t, err)
	const ts = "1785746329.642879"
	require.NoError(t, database.UpsertMessage(db.Message{ChannelID: "C1", TS: ts, UserID: "U1", Text: "real idea"}))
	mined, err := json.Marshal([]digest.IdeaCandidate{{Text: "real idea", By: "Ann", MessageTS: ts}})
	require.NoError(t, err)
	require.NoError(t, database.InsertDigestTopics(digestID, []db.DigestTopic{{
		Title: "general", Summary: "s", Decisions: "[]", ActionItems: "[]", Situations: "[]", KeyMessages: "[]", Ideas: string(mined),
	}}))
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	cfg.Ideas.Enabled = true
	gen := &fakeCmdGen{reply: func(string) (string, error) { return "", &localonly.Waiting{Reason: localonly.ModelBack} }}

	err = runIdeasMineIncremental(context.Background(), cfg, ideas.New(database, cfg, gen, testCmdLogger()), &bytes.Buffer{}, testCmdLogger())
	require.Error(t, err)
	assert.Equal(t, 1, gen.calls)
	assert.Equal(t, "The local model is back. Try again.", ownerError(err))
}

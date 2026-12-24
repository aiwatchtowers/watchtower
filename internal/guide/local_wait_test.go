package guide

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"
)

// splitGenerator answers people.batch and people.reduce apart, as the cloud
// and the local model do.
type splitGenerator struct {
	batchReply       string
	batchErr         error
	reduceErr        error
	batches, reduces int
}

func (g *splitGenerator) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	src, _ := digest.SourceFromContext(ctx)
	switch src {
	case "people.batch":
		g.batches++
		return g.batchReply, nil, "", g.batchErr
	case "people.reduce":
		g.reduces++
		if g.reduceErr != nil {
			return "", nil, "", g.reduceErr
		}
		return `{"summary":"made one by one","communication_style":"driver"}`, nil, "", nil
	}
	return `{"summary":"team","tips":[]}`, nil, "", nil
}

// seedFullDataUsers seeds three people with enough messages for a full card,
// who go through one people.batch call.
func seedFullDataUsers(t *testing.T, database *db.DB) (from, to float64) {
	t.Helper()
	from, to = seedLowDataUsers(t, database)
	seedUser(t, database, "1:U3", "carol")
	for u, id := range []string{"1:U1", "1:U2", "1:U3"} {
		for i := range MinSituationMessages + 2 {
			ts := from + 2*86400 + float64(u*3600+i*60)
			seedPartnerMessage(t, database, "C1", fmt.Sprintf("%.6f", ts), id, fmt.Sprintf("more %d", i))
		}
	}
	return from, to
}

func hasCard(t *testing.T, database *db.DB, userID string) bool {
	t.Helper()
	card, err := database.GetLatestPeopleCard(userID)
	require.NoError(t, err)
	return card != nil
}

func TestPeople_LocalWaitSkipsOnlyThatPerson(t *testing.T) {
	database := testDB(t)
	from, to := seedFullDataUsers(t, database)
	gen := &splitGenerator{batchReply: batchCardJSON("1:U1", "1:U3"),
		reduceErr: &localonly.Waiting{Reason: localonly.ServerDown}}
	var buf bytes.Buffer
	p := New(database, testConfig(), gen, log.New(&buf, "", 0))

	n, err := p.RunForWindow(aiconsent.WithAdmitted(context.Background(), "phase:people"), from, to)

	require.NoError(t, err, "a run that made a card ends done")
	assert.Equal(t, OutcomeGenerated, p.LastOutcome())
	assert.Equal(t, 2, n)
	assert.True(t, hasCard(t, database, "1:U1"))
	assert.False(t, hasCard(t, database, "1:U2"), "not even an insufficient-data card")
	assert.True(t, hasCard(t, database, "1:U3"))
	assert.Equal(t, 1, strings.Count(buf.String(), "1 user(s) wait for the local model; no card"))
	_, waiting, err := database.LocalWaitingSince()
	require.NoError(t, err)
	assert.False(t, waiting, "people keep no waiting row")
}

// No card at all: the run ends with the batch's own error, which is an
// ordinary failure and spends an attempt.
func TestPeople_NoCardAndLocalWaitIsTheBatchError(t *testing.T) {
	wait := &localonly.Waiting{Reason: localonly.ServerDown}
	for name, tc := range map[string]struct {
		gen  splitGenerator
		want string
		wait error // LocalWait: only what the owner can put right
	}{
		"the batch failed":            {splitGenerator{batchErr: errors.New("AI overloaded"), reduceErr: wait}, "AI overloaded", nil},
		"the batch left everyone out": {splitGenerator{batchReply: `[]`, reduceErr: wait}, "people batch omitted a required user", wait},
	} {
		t.Run(name, func(t *testing.T) {
			database := testDB(t)
			from, to := seedFullDataUsers(t, database)
			p := New(database, testConfig(), &tc.gen, testLogger())
			_, err := p.RunForWindow(context.Background(), from, to)
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, tc.wait, p.LocalWait())
			assert.False(t, digest.ProviderDeferred(err))
			assert.Equal(t, 1, strings.Count(err.Error(), tc.want), "one batch, one error")
			assert.Equal(t, 1, tc.gen.batches)
			assert.False(t, hasCard(t, database, "1:U1"))
		})
	}
}

// A run that ended with another error says that error, not who waits.
func TestPeople_LocalWaitDoesNotHideAnotherError(t *testing.T) {
	database := testDB(t)
	from, to := seedFullDataUsers(t, database)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gen := &splitGenerator{batchReply: batchCardJSON("1:U1", "1:U3"), reduceErr: &localonly.Waiting{Reason: localonly.ServerDown}}
	p := New(database, testConfig(), gen, testLogger())
	p.OnProgress = func(_, _ int, status string) {
		if strings.Contains(status, localonly.ServerDown.Text()) {
			cancel()
		}
	}
	_, err := p.RunForWindow(ctx, from, to)
	require.ErrorIs(t, err, context.Canceled)
	assert.NoError(t, p.LocalWait())
}

func TestPeople_DeferredBatchStillStopsTheRun(t *testing.T) {
	for name, wait := range map[string]error{
		"settings unread": &localonly.Waiting{Reason: localonly.SettingsUnread},
		"provider quota":  &providerrouting.Deferred{Provider: "claude"},
	} {
		t.Run(name, func(t *testing.T) {
			database := testDB(t)
			from, to := seedFullDataUsers(t, database)
			gen := &splitGenerator{batchErr: wait}
			p := New(database, testConfig(), gen, testLogger())
			_, err := p.RunForWindow(context.Background(), from, to)
			require.True(t, digest.ProviderDeferred(err), "err = %v", err)
			assert.Equal(t, OutcomeDeferred, p.LastOutcome())
			assert.Zero(t, gen.reduces)

			gen.batchErr, gen.batchReply = nil, batchCardJSON("1:U1", "1:U2", "1:U3")
			_, err = p.RunForWindow(context.Background(), from, to)
			require.NoError(t, err)
			assert.True(t, hasCard(t, database, "1:U1"))
		})
	}
}

// An ordinary failure of the fallback counts as it did.
func TestPeople_OrdinaryReduceErrorIsAFailure(t *testing.T) {
	for name, reduceErr := range map[string]error{
		"cloud":         errors.New("boom"),
		"at the person": &localonly.ItemError{Kind: localonly.BadReply},
	} {
		t.Run(name, func(t *testing.T) {
			database := testDB(t)
			from, to := seedFullDataUsers(t, database)
			gen := &splitGenerator{batchReply: `[]`, reduceErr: reduceErr}
			n, err := New(database, testConfig(), gen, testLogger()).RunForWindow(context.Background(), from, to)
			require.EqualError(t, err, "no people card produced by AI: all 3 user(s) fell back")
			assert.Equal(t, 3, n)
		})
	}
}

// A card made after the caller's deadline is stored: a local call may take
// longer than the caller had.
func TestPeople_LateLocalReplyIsStored(t *testing.T) {
	database := testDB(t)
	from, to := seedFullDataUsers(t, database)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	gen := &lateGenerator{splitGenerator: splitGenerator{batchReply: batchCardJSON("1:U1", "1:U3")}, end: cancel}
	_, err := New(database, testConfig(), gen, testLogger()).RunForWindow(ctx, from, to)
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, hasCard(t, database, "1:U2"))
}

// lateGenerator ends the caller's context while the local model answers.
type lateGenerator struct {
	splitGenerator
	end context.CancelFunc
}

func (g *lateGenerator) Generate(ctx context.Context, sys, user, id string) (string, *digest.Usage, string, error) {
	if src, _ := digest.SourceFromContext(ctx); src == "people.reduce" {
		g.end()
	}
	return g.splitGenerator.Generate(ctx, sys, user, id)
}

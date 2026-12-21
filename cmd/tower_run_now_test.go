package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
	"watchtower/internal/tower/commands"
)

var (
	fromPhone = tower.Origin{Transport: "hub"}
	fromMac   = tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }}
)

var towerRunNowSeq atomic.Int64

// towerRunNow is inbox.act run_now through the daemon's real towerActDeps:
// a press of target's Run Now with input (nil = none) from origin.
func towerRunNow(t *testing.T, cfg *config.Config, d *db.DB, wake func()) func(target string, input json.RawMessage, origin tower.Origin) api.Response {
	t.Helper()
	var r tower.Registry
	commands.RegisterAll(&r, commands.Deps{Act: towerActDeps(cfg, d, wake, nil, nil)})
	tw := tower.New(d, tower.Options{Registry: &r})
	return func(target string, input json.RawMessage, origin tower.Origin) api.Response {
		params, err := json.Marshal(api.ActRequest{
			WriteParams: api.WriteParams{RequestID: fmt.Sprintf("00000000-0000-4000-8000-%012d", 810000+towerRunNowSeq.Add(1))},
			Target:      target, Verb: api.ActRunNow, Params: api.ActParams{Input: input}})
		require.NoError(t, err)
		return tw.Call(context.Background(),
			api.Request{V: api.EnvelopeVersion, ID: "1", Command: "inbox.act", Params: params}, origin)
	}
}

// seedInboxCard gives automation aid an inbox card o<outputID>.
func seedInboxCard(t *testing.T, d *db.DB, aid, outputID int64) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (?, ?, 'manual', 'succeeded')`, 900+outputID, aid)
	require.NoError(t, err)
	_, err = d.Exec(`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, content_hash)
		VALUES (?, ?, ?, 'inbox', 'Card', 'b', 'h1')`, outputID, aid, 900+outputID)
	require.NoError(t, err)
}

// TestInboxRunNowWithoutInputNeedsDefaults (spec §4, D7, D12): the phone's
// Inbox Run Now goes through the daemon's real towerActDeps into queueRun.
// Without values a recipe whose required field has no default is refused —
// from the phone with the refresh-or-update sentence, from the Mac with the
// validator's — and nothing is queued; with values the run holds them
// normalised; values the form refuses answer the validator's message.
func TestInboxRunNowWithoutInputNeedsDefaults(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	seedInboxCard(t, c.d, a.ID, 1)
	cfg, err := loadAutomationsConfig()
	require.NoError(t, err)
	woken := 0
	runNow := towerRunNow(t, cfg, c.d, func() { woken++ })
	refused := func(resp api.Response, sentence string) {
		t.Helper()
		require.Equal(t, api.StatusRefused, resp.Status)
		assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code)
		assert.Equal(t, sentence, resp.Refusal.Sentence)
		assert.Equal(t, 1, c.runCount(t), "nothing queued")
	}

	refused(runNow("o1", nil, fromPhone),
		"Couldn't run it now: this automation now needs its start form — refresh and try again, or update Watchtower on the iPhone.")
	refused(runNow("o1", nil, fromMac), "Couldn't run it now: Acme needs its start form: Project.")
	refused(runNow("o1", json.RawMessage(`{"project":"NOPE"}`), fromPhone), "Couldn't run it now: project must be one of WT, OPS.")
	refused(runNow("o1", json.RawMessage(`{}`), fromPhone), "Couldn't run it now: Acme needs its start form: Project.")

	resp := runNow("o1", json.RawMessage(`{"project":"OPS"}`), fromPhone)
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	var res api.ActResult
	require.NoError(t, json.Unmarshal(resp.Result, &res))
	got := c.runInputOf(t, res.RunID)
	require.NotNil(t, got)
	assert.Equal(t, `{"days":7,"dry":true,"project":"OPS"}`, *got)
	assert.Equal(t, 1, woken)
}

// #2683: a watch recipe's Run Now takes no values — its card carries no
// form, and its defaults-only Run Now from the phone still queues the run.
func TestInboxRunNowOfAWatchRecipeRunsWithItsDefaults(t *testing.T) {
	w := newC3CLI(t)
	_, watch := w.watchedTrack(t, "watch the refund decision")
	form := `[{"key":"days","label":"Days back","type":"number","default":7}]`
	_, err := w.d.Exec(`UPDATE automations SET inputs_json = ? WHERE id = ?`, form, watch.ID)
	require.NoError(t, err)
	seedInboxCard(t, w.d, watch.ID, 1)

	feed, err := inboxfeed.Build(context.Background(), w.d, inboxfeed.Options{})
	require.NoError(t, err)
	var card *api.Card
	for i := range feed.Cards {
		if feed.Cards[i].ID == "o1" {
			card = &feed.Cards[i]
		}
	}
	require.NotNil(t, card)
	require.NotNil(t, card.Automation)
	assert.Nil(t, card.Automation.Inputs, "a watch card opens no form")

	runNow := towerRunNow(t, w.cfg, w.d, func() {})
	before := len(w.runs(t, watch.ID))
	resp := runNow("o1", nil, fromPhone)
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.Len(t, w.runs(t, watch.ID), before+1, "the defaults run is queued")

	resp = runNow("o1", json.RawMessage(`{"days":3}`), fromPhone)
	require.Equal(t, api.StatusRefused, resp.Status)
	assert.Equal(t, "Couldn't run it now: "+automations.MsgWatchTakesNoInput+".", resp.Refusal.Sentence)
}

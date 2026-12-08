package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
	"watchtower/internal/tower/commands"
)

// TestInboxRunNowWithoutInputNeedsDefaults (spec §4, D7, D12): the phone's
// Inbox Run Now goes through the daemon's real towerActDeps into queueRun.
// Without values a recipe whose required field has no default is refused
// with the update message and nothing is queued; with values the run holds
// them normalised; values the form refuses answer the validator's message.
func TestInboxRunNowWithoutInputNeedsDefaults(t *testing.T) {
	c := newAutoCLI(t)
	a := c.confirmedRecipe(t, "acme", formRecipe("[WT, OPS]"))
	_, err := c.d.Exec(`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (900, ?, 'manual', 'succeeded')`, a.ID)
	require.NoError(t, err)
	_, err = c.d.Exec(`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, content_hash)
		VALUES (1, ?, 900, 'inbox', 'Acme', 'b', 'h1')`, a.ID)
	require.NoError(t, err)
	cfg, err := loadAutomationsConfig()
	require.NoError(t, err)
	woken := 0
	var r tower.Registry
	commands.RegisterAll(&r, commands.Deps{Act: towerActDeps(cfg, c.d, func() { woken++ }, nil)})
	tw := tower.New(c.d, tower.Options{Registry: &r})
	seq := 0
	runNow := func(input json.RawMessage) api.Response {
		seq++
		params, err := json.Marshal(api.ActRequest{
			WriteParams: api.WriteParams{RequestID: fmt.Sprintf("00000000-0000-4000-8000-%012d", 810000+seq)},
			Target:      "o1", Verb: api.ActRunNow, Params: api.ActParams{Input: input}})
		require.NoError(t, err)
		return tw.Call(context.Background(),
			api.Request{V: api.EnvelopeVersion, ID: "1", Command: "inbox.act", Params: params}, tower.Origin{Transport: "hub"})
	}
	refused := func(resp api.Response, sentence string) {
		t.Helper()
		require.Equal(t, api.StatusRefused, resp.Status)
		assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code)
		assert.Equal(t, sentence, resp.Refusal.Sentence)
		assert.Equal(t, 1, c.runCount(t), "nothing queued")
	}

	refused(runNow(nil), "Couldn't run it now: update Watchtower on the iPhone to fill this automation's form.")
	refused(runNow(json.RawMessage(`{"project":"NOPE"}`)), "Couldn't run it now: project must be one of WT, OPS.")
	refused(runNow(json.RawMessage(`{}`)), "Couldn't run it now: acme needs its start form: Project.")

	resp := runNow(json.RawMessage(`{"project":"OPS"}`))
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	var res api.ActResult
	require.NoError(t, json.Unmarshal(resp.Result, &res))
	got := c.runInputOf(t, res.RunID)
	require.NotNil(t, got)
	assert.Equal(t, `{"days":7,"dry":true,"project":"OPS"}`, *got)
	assert.Equal(t, 1, woken)
}

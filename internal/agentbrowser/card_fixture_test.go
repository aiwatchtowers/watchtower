package agentbrowser

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/db"
)

// testdata/chat_cards.json is what the app's cards (WatchtowerChat's
// BrowserCardProposal) read and send: a label or a shape changed on one side
// only fails here or there.
func TestChatCards_SharedFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/chat_cards.json")
	require.NoError(t, err)
	var f struct {
		Tools []string `json:"tools"`
		Grant struct {
			Args         json.RawMessage `json:"args"`
			Options      []asks.Option   `json:"options"`
			Answer       json.RawMessage `json:"answer"`
			EditedAnswer json.RawMessage `json:"edited_answer"`
		} `json:"grant"`
		Signin struct {
			Args   json.RawMessage `json:"args"`
			Answer json.RawMessage `json:"answer"`
		} `json:"signin"`
	}
	require.NoError(t, json.Unmarshal(raw, &f))
	assert.Equal(t, []string{db.BrowserGrantCardTool, db.BrowserSigninCardTool}, f.Tools)
	assert.Equal(t, grantAsk([]string{"example.com"}, "x").Questions[0].Options, f.Grant.Options)
	labels := make([]string, len(f.Grant.Options))
	for i, o := range f.Grant.Options {
		labels[i] = o.Label
	}
	assert.Equal(t, grantOptions, labels)

	for _, c := range []struct {
		tool         string
		args, answer json.RawMessage
	}{
		{db.BrowserGrantCardTool, f.Grant.Args, f.Grant.Answer},
		{db.BrowserGrantCardTool, f.Grant.Args, f.Grant.EditedAnswer},
		{db.BrowserSigninCardTool, f.Signin.Args, f.Signin.Answer},
	} {
		stored, err := AnswerCard(c.tool, c.args, byOwner(t, `{"answer":`+string(c.answer)+`}`))
		require.NoError(t, err, string(c.answer))
		assert.NoError(t, CardAnswered(c.tool, stored))
	}
	for _, answer := range []json.RawMessage{f.Grant.Answer, f.Grant.EditedAnswer} {
		patch, err := PhoneGrantAnswer(answer)
		require.NoError(t, err)
		assert.JSONEq(t, `{"answer":`+string(answer)+`}`, string(patch))
	}
	d, err := parseGrantAnswer(string(f.Grant.EditedAnswer), []string{"app.example.com"})
	require.NoError(t, err)
	assert.Equal(t, []string{"example.net", "example.org"}, d.domains)
}

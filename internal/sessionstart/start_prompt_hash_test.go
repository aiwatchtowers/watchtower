package sessionstart

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionfeed"
)

// The row keeps the hash of the first prompt the agent is handed when somebody
// else than the owner wrote its brief, from the moment the row exists.
func TestStart_KeepsTheHashOfAPromptNotHis(t *testing.T) {
	w := newWorld(t)
	tid := w.target("Ship the thing")
	for name, tc := range map[string]struct {
		req  handlers.StartRequest
		want string // the prompt; "" = no hash
	}{
		"the owner's":           {handlers.StartRequest{Brief: "add the filters"}, ""},
		"another's":             {handlers.StartRequest{Brief: " add the filters\n", BriefByOthers: true}, "add the filters"},
		"another's, plan first": {handlers.StartRequest{Brief: "add the filters", PlanFirst: true, BriefByOthers: true}, "add the filters " + PlanFirstSuffix},
		"with no brief":         {handlers.StartRequest{Target: &tid, BriefByOthers: true}, WorkOnPrompt(tid, false, true)},
		"with no prompt at all": {handlers.StartRequest{BriefByOthers: true}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.Workbench, tc.req.Place = w.wb, "folder"
			res, err := Begin(context.Background(), w.deps(), tc.req)
			require.NoError(t, err)
			var hash sql.NullString
			require.NoError(t, w.db.QueryRow(`SELECT start_prompt_sha256 FROM terminal_sessions WHERE id = ?`, res.SessionID).Scan(&hash))
			assert.Equal(t, tc.want != "", hash.Valid)
			assert.Equal(t, sessionfeed.PromptHash(tc.want), hash.String)
		})
	}
}

// What the agent is handed has the hash the row kept.
func TestStart_TheLaunchedPromptHasTheKeptHash(t *testing.T) {
	w := newWorld(t)
	res, err := Start(context.Background(), w.deps(), handlers.StartRequest{Workbench: w.wb, Place: "folder",
		Brief: "- add the filters\n- do not merge\n", BriefByOthers: true})
	require.NoError(t, err)
	w.launched(res.SessionID)
	var hash string
	require.NoError(t, w.db.QueryRow(`SELECT start_prompt_sha256 FROM terminal_sessions WHERE id = ?`, res.SessionID).Scan(&hash))
	argv := w.stubFile("argv", res.SessionID)
	_, prompt, found := strings.Cut(argv, w.row(res.SessionID).claudeID+"\n")
	require.True(t, found, argv)
	assert.Equal(t, hash, sessionfeed.PromptHash(prompt))
}

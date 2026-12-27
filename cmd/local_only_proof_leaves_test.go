package cmd

import (
	"context"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/policy/policytest"
)

// The main chat's twin of TestLocalOnlyProof_EmbeddedModelThatLeavesMidTurn.
func TestLocalOnlyProof_SessionModelThatLeavesMidTurn(t *testing.T) {
	for _, ticked := range []bool{true, false} {
		t.Run(fmt.Sprintf("ticked=%v", ticked), func(t *testing.T) {
			t.Cleanup(setupWatchTestEnv(t))
			resetAISessionFlags(t)
			policytest.Set(t, nil)
			before, err := os.ReadFile(flagConfig)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(flagConfig, []byte(string(before)+"\n"+tickedYAML(ticked, "slack")), 0o600))
			srv := &embeddedServer{moves: true}
			ts := httptest.NewServer(srv)
			t.Cleanup(ts.Close)

			cfg, err := config.Load(flagConfig)
			require.NoError(t, err)
			cfg.AI.Provider, cfg.AI.ConfiguredProvider, cfg.AI.OllamaURL = "ollama", "ollama", ts.URL
			d, dbPath := leavingChat(t)
			_, err = d.Exec(`UPDATE chat_conversations SET active_leaf_message_id=93, routing_mode='pinned', provider='ollama', model='local-model' WHERE id=1`)
			require.NoError(t, err)
			conv, err := d.GetChatConversation(1)
			require.NoError(t, err)
			cmd := &cobra.Command{}
			cmd.SetErr(io.Discard)
			cmd.Flags().String("model", "", "")
			b, err := routedSessionBackend(cmd, cfg, d, dbPath, conv, "", nil, 0, nil, func() {})
			require.NoError(t, err)
			t.Cleanup(func() { _ = b.Close() })
			_, err = b.Start(context.Background())
			require.NoError(t, err)

			var evs strings.Builder
			require.NoError(t, b.Turn(context.Background(), chat.Command{TurnID: "c", Text: "next question"},
				func(e chat.Event) { evs.WriteString(e.Text + e.Message + "\n") }))
			got := srv.sent()
			require.NotEmpty(t, got)
			assert.Contains(t, got[0], "RAW-MARKER")
			if ticked {
				assert.Len(t, got, 1, "a second request would carry the replay to the cloud")
				assert.Contains(t, evs.String(), "no longer confirmed to run on this Mac")
			} else {
				assert.Len(t, got, 2, "nothing is ticked")
			}
		})
	}
}

// A prompt Go composes is decided on before it is built: the model is checked
// again right before the prompt is sent.
func TestLocalOnlyProof_ComposedModelThatLeavesBeforeTheSend(t *testing.T) {
	for _, tc := range []struct {
		name          string
		srv           *embeddedServer
		ticked, whole bool
		chats         int
		says          string
	}{
		{name: "stays on this Mac", srv: &embeddedServer{}, ticked: true, chats: 1, whole: true, says: "ok"},
		{name: "leaves after the first check", srv: &embeddedServer{leaves: true}, ticked: true, says: "no longer confirmed to run on this Mac"},
		{name: "a cloud model all along", srv: &embeddedServer{remote: "https://cloud.example.com"}, ticked: true, chats: 1, says: localTurnsLine},
		{name: "unticked", srv: &embeddedServer{leaves: true}, chats: 1, whole: true, says: "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(tc.srv)
			t.Cleanup(ts.Close)
			e := newComposeEnv(t, false)
			tickComposeEnv(t, e, tc.ticked)
			data, err := os.ReadFile(e.cfg)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(e.cfg, fmt.Appendf(data, "  ollama_url: %q\n", ts.URL), 0o600))
			seedLocalTurn(t, e.d, e.conv)
			var evs strings.Builder
			for _, ev := range runQuery(t, query(t, "next question", ptr("next question"), ""),
				e.args(e.conv, "t1", "--provider", "ollama", "--model", "local-model")...) {
				evs.WriteString(ev.Text + ev.Message + "\n")
			}
			got := tc.srv.sent()
			require.Len(t, got, tc.chats, evs.String())
			assert.Equal(t, tc.whole, strings.Contains(strings.Join(got, ""), "RAW-MARKER"))
			assert.Contains(t, evs.String(), tc.says)
		})
	}
}

// What may go only to a model on this Mac is sent with the mark that keeps its
// requests here; nothing else carries it.
func TestLocalOnly_OnlyTheWholePromptIsMarkedToStay(t *testing.T) {
	for _, compose := range []string{"", "inbox_tuning"} {
		ctx, _, _ := decideFor(context.Background(), t, &embeddedServer{}, compose, true)
		assert.True(t, localserver.HasCallOptions(ctx), "compose %q", compose)
		ctx, _, _ = decideFor(context.Background(), t, &embeddedServer{remote: "https://cloud.example.com"}, compose, true)
		assert.False(t, localserver.HasCallOptions(ctx), "compose %q", compose)
	}
}

// A check that gets no answer in time is no confirmation.
func TestLocalOnlyProof_CheckThatHangsLeavesTheAnswersOut(t *testing.T) {
	for _, persist := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, send, notice := decideFor(ctx, t, &embeddedServer{hangs: true}, "", persist)
		assert.Equal(t, "WITHOUT", send)
		assert.Contains(t, notice, localTurnsLine, "persist=%v", persist)
	}
}

// leavingChat is a database whose conversation 1 has a turn of a local model.
func leavingChat(t *testing.T) (d *db.DB, dbPath string) {
	t.Helper()
	dbPath = filepath.Join(t.TempDir(), "chat.db")
	d, err := db.Open(dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	_, err = d.Exec(`INSERT INTO chat_conversations(id,created_at,updated_at) VALUES(1,1,1)`)
	require.NoError(t, err)
	seedLocalTurn(t, d, 1)
	return d, dbPath
}

// decideFor runs decideQueryPrompt for a turn of leavingChat on srv's model,
// with a source ticked.
func decideFor(ctx context.Context, t *testing.T, srv *embeddedServer, compose string, persist bool) (sendCtx context.Context, send, notice string) {
	t.Helper()
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	_, dbPath := leavingChat(t)
	conv, turn, model, local := aiFlagConversation, aiFlagTurn, aiFlagModel, aiQueryLocalPrompt
	oldCompose, oldPersist := aiFlagCompose, aiFlagPersist
	t.Cleanup(func() {
		aiFlagConversation, aiFlagTurn, aiFlagModel, aiQueryLocalPrompt = conv, turn, model, local
		aiFlagCompose, aiFlagPersist = oldCompose, oldPersist
	})
	aiFlagConversation, aiFlagTurn, aiFlagModel, aiQueryLocalPrompt = 1, "t1", "local-model", "WHOLE"
	aiFlagCompose, aiFlagPersist = compose, persist
	cfg := tickedConfig(config.LocalOnlySlack)
	cfg.AI.Provider, cfg.AI.OllamaURL = "ollama", ts.URL
	if compose != "" {
		decideQueryLocalTurns(ctx, cfg) // as beginCompose does
	}
	sendCtx, send, notice, err := decideQueryPrompt(ctx, cfg, dbPath, "WITHOUT")
	require.NoError(t, err)
	return sendCtx, send, notice
}

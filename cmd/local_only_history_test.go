package cmd

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/policy/policytest"
)

const localTurnsLine = "Earlier answers from the local model were not sent to this model"

// seedLocalTurn gives conversation conv one turn a cloud model answered and one
// the local model answered, quoting raw text.
func seedLocalTurn(t *testing.T, d *db.DB, conv int64) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO chat_messages (id, conversation_id, parent_id, role, text, status, created_at, turn_id, provider)
		VALUES (90, ?, NULL, 'user', 'cloud question', 'complete', 1, 'a', NULL), (91, ?, 90, 'assistant', 'cloud answer', 'complete', 2, 'a', 'claude'),
		(92, ?, 91, 'user', 'local question', 'complete', 3, 'b', NULL), (93, ?, 92, 'assistant', 'RAW-MARKER', 'complete', 4, 'b', 'ollama')`,
		conv, conv, conv, conv)
	require.NoError(t, err)
	t.Cleanup(func() { chat.LeaveOutLocalTurns(conv, false) })
}

func eventsText(evs []chat.Event) string {
	var b strings.Builder
	for _, ev := range evs {
		if ev.Type == chat.EventTextDelta {
			b.WriteString(ev.Text)
		}
	}
	return b.String()
}

// stdinSessionClaude answers every message and keeps what it was sent.
const stdinSessionClaude = `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$LOCAL_ONLY_STDIN"
  case "$line" in *'"type":"user"'*)
    printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s","usage":{"input_tokens":1,"output_tokens":1}}'
  ;; esac
done
`

// stdinSessionCodex is stdinSessionClaude for codex, a process per turn.
const stdinSessionCodex = `#!/bin/sh
if [ "$1" = --version ]; then echo 'codex-cli 0.166.0'; exit; fi
cat >> "$LOCAL_ONLY_STDIN"
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}' '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
`

// The main chat goes from the local model to a cloud one, by the chat's model
// picker (the engine passes --provider) or by a changed default, alone or with
// a reserve. A tick between two turns of the warm session rebuilds it, and that
// replay leaves the turns out too.
func TestLocalOnly_SessionLeavesOutLocalTurns(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		for _, how := range []string{"picker", "default", "default with a reserve"} {
			t.Run(provider+" "+how, func(t *testing.T) {
				cleanup := setupWatchTestEnv(t)
				t.Cleanup(cleanup)
				resetAISessionFlags(t)
				policytest.Set(t, nil)
				t.Setenv("ANTHROPIC_API_KEY", "test-key")
				sent := filepath.Join(t.TempDir(), "stdin")
				t.Setenv("LOCAL_ONLY_STDIN", sent)
				oldProvider := flagProvider
				flagProvider = ""
				t.Cleanup(func() { flagProvider = oldProvider })
				before, err := os.ReadFile(flagConfig)
				require.NoError(t, err)
				tick := func(on bool) {
					body := string(before) + "\n" + tickedYAML(on, "slack")
					require.NoError(t, os.WriteFile(flagConfig, []byte(body), 0o600))
				}
				tick(false)
				cfg, err := config.Load(flagConfig)
				require.NoError(t, err)
				cfg.AI.Provider, cfg.AI.ConfiguredProvider = provider, provider
				bin := t.TempDir()
				cfg.ClaudePath, cfg.CodexPath = filepath.Join(bin, "claude"), filepath.Join(bin, "codex")
				require.NoError(t, os.WriteFile(cfg.ClaudePath, []byte(stdinSessionClaude), 0o755))
				require.NoError(t, os.WriteFile(cfg.CodexPath, []byte(stdinSessionCodex), 0o755))
				switch how {
				case "picker":
					flagProvider = provider
				case "default with a reserve":
					reserve := map[string]string{"claude": "codex", "codex": "claude"}[provider]
					cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: reserve}
				}
				dbPath := filepath.Join(t.TempDir(), "chat.db")
				database, err := db.Open(dbPath)
				require.NoError(t, err)
				t.Cleanup(func() { _ = database.Close() })
				_, err = database.Exec(`INSERT INTO chat_conversations(id,created_at,updated_at,actual_provider) VALUES(1,1,1,'ollama')`)
				require.NoError(t, err)
				seedLocalTurn(t, database, 1)
				_, err = database.Exec(`UPDATE chat_conversations SET active_leaf_message_id=93 WHERE id=1`)
				require.NoError(t, err)
				conv, err := database.GetChatConversation(1)
				require.NoError(t, err)
				cmd := &cobra.Command{}
				cmd.SetErr(io.Discard)
				cmd.Flags().String("model", "", "")
				b, err := routedSessionBackend(cmd, cfg, database, dbPath, conv, "", nil, 0, nil, func() {})
				require.NoError(t, err)
				t.Cleanup(func() { _ = b.Close() })
				_, err = b.Start(context.Background())
				require.NoError(t, err)
				turn := func(id string) (prompt, reply string) {
					_ = os.Remove(sent)
					var evs []chat.Event
					require.NoError(t, b.Turn(context.Background(), chat.Command{TurnID: id, Text: "next question", LocalText: "TEXT-FOR-THIS-MAC"}, func(e chat.Event) { evs = append(evs, e) }))
					got, err := os.ReadFile(sent)
					require.NoError(t, err)
					return string(got), eventsText(evs)
				}

				prompt, reply := turn("c")
				assert.Contains(t, prompt, "cloud answer")
				assert.Contains(t, prompt, "RAW-MARKER", "nothing is ticked")
				assert.Contains(t, prompt, "TEXT-FOR-THIS-MAC", "nothing is ticked")
				assert.NotContains(t, reply, localTurnsLine)

				tick(true)
				prompt, reply = turn("d")
				assert.Contains(t, prompt, "cloud answer")
				assert.NotContains(t, prompt, "RAW-MARKER")
				assert.Contains(t, prompt, "next question")
				assert.NotContains(t, prompt, "TEXT-FOR-THIS-MAC")
				assert.Equal(t, 1, strings.Count(reply, localTurnsLine), reply)
			})
		}
	}
}

// A model on this Mac gets the whole text and its own earlier answers while a
// source is ticked; the same provider with a model elsewhere gets neither.
func TestLocalOnly_ModelOnThisMacGetsTheWholeText(t *testing.T) {
	for _, here := range []bool{true, false} {
		t.Run(fmt.Sprintf("on this Mac=%v", here), func(t *testing.T) {
			t.Cleanup(setupWatchTestEnv(t))
			resetAISessionFlags(t)
			policytest.Set(t, nil)
			before, err := os.ReadFile(flagConfig)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(flagConfig, []byte(string(before)+"\n"+tickedYAML(true, "slack")), 0o600))

			show := `{"details":{"format":"gguf"},"model_info":{"general.architecture":"llama"}}`
			if !here {
				show = `{"remote_host":"https://example.com","remote_model":"big","details":{"format":""}}`
			}
			var sent atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/tags":
					_, _ = io.WriteString(w, `{"models":[{"name":"local-model:latest","model":"local-model:latest","size":4000000000,"details":{"format":"gguf"}}]}`)
				case "/api/show":
					_, _ = io.WriteString(w, show)
				case "/v1/chat/completions":
					body, _ := io.ReadAll(r.Body)
					sent.Store(string(body))
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)

			cfg, err := config.Load(flagConfig)
			require.NoError(t, err)
			cfg.AI.Provider, cfg.AI.ConfiguredProvider, cfg.AI.OllamaURL = "ollama", "ollama", srv.URL
			dbPath := filepath.Join(t.TempDir(), "chat.db")
			database, err := db.Open(dbPath)
			require.NoError(t, err)
			t.Cleanup(func() { _ = database.Close() })
			_, err = database.Exec(`INSERT INTO chat_conversations(id,created_at,updated_at,routing_mode,provider,model) VALUES(1,1,1,'pinned','ollama','local-model')`)
			require.NoError(t, err)
			seedLocalTurn(t, database, 1)
			_, err = database.Exec(`UPDATE chat_conversations SET active_leaf_message_id=93 WHERE id=1`)
			require.NoError(t, err)
			conv, err := database.GetChatConversation(1)
			require.NoError(t, err)
			cmd := &cobra.Command{}
			cmd.SetErr(io.Discard)
			cmd.Flags().String("model", "", "")
			b, err := routedSessionBackend(cmd, cfg, database, dbPath, conv, "", nil, 0, nil, func() {})
			require.NoError(t, err)
			t.Cleanup(func() { _ = b.Close() })
			_, err = b.Start(context.Background())
			require.NoError(t, err)

			var evs []chat.Event
			require.NoError(t, b.Turn(context.Background(), chat.Command{TurnID: "c", Text: "next question", LocalText: "TEXT-FOR-THIS-MAC"}, func(e chat.Event) { evs = append(evs, e) }))
			body, _ := sent.Load().(string)
			assert.Contains(t, body, "cloud answer")
			assert.Equal(t, here, strings.Contains(body, "TEXT-FOR-THIS-MAC"))
			assert.Equal(t, !here, strings.Contains(body, "next question"))
			assert.Equal(t, here, strings.Contains(body, "RAW-MARKER"))
			assert.Equal(t, !here, strings.Contains(eventsText(evs), localTurnsLine))
		})
	}
}

// The chats whose prompts Go composes: the Inbox Tune chat and a goal's.
func TestLocalOnly_ComposedTurnLeavesOutLocalTurns(t *testing.T) {
	for _, kind := range []string{"inbox_tuning", "watchman_goal"} {
		for _, ticked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s ticked=%v", kind, ticked), func(t *testing.T) {
				var e *composeEnv
				if kind == "watchman_goal" {
					e, _ = newGoalComposeEnv(t)
				} else {
					e = newComposeEnv(t, false)
				}
				tickComposeEnv(t, e, ticked)
				seedLocalTurn(t, e.d, e.conv)
				args := e.args(e.conv, "t1")
				if kind == "watchman_goal" {
					args = e.goalArgs("t1")
				}
				evs := runQuery(t, query(t, "next question", ptr("next question"), ""), args...)
				prompt := e.captured(t, "prompt.txt")
				assert.Contains(t, prompt, "cloud answer")
				var saved string
				require.NoError(t, e.d.QueryRow(`SELECT text FROM chat_messages WHERE turn_id = 't1' AND role = 'assistant'`).Scan(&saved))
				if ticked {
					assert.NotContains(t, prompt, "RAW-MARKER")
					assert.Contains(t, eventsText(evs), localTurnsLine)
					assert.Contains(t, saved, localTurnsLine, "the line stays in the chat")
				} else {
					assert.Contains(t, prompt, "RAW-MARKER")
					assert.NotContains(t, eventsText(evs), localTurnsLine)
				}
			})
		}
	}
}

func tickComposeEnv(t *testing.T, e *composeEnv, ticked bool) {
	t.Helper()
	data, err := os.ReadFile(e.cfg)
	require.NoError(t, err)
	section := strings.TrimPrefix(tickedYAML(ticked, "slack"), "ai:\n")
	require.NoError(t, os.WriteFile(e.cfg, append(data, []byte(section)...), 0o600))
}

// The Desktop builds an embedded chat's prompt and leaves the turns out; the
// saved run says so.
func TestLocalOnly_SavedQuerySaysTurnsWereLeftOut(t *testing.T) {
	for _, ticked := range []bool{true, false} {
		t.Run(fmt.Sprintf("ticked=%v", ticked), func(t *testing.T) {
			e := newComposeEnv(t, false)
			conv := e.newChat(t, "idea", "1")
			tickComposeEnv(t, e, ticked)
			seedLocalTurn(t, e.d, conv)
			evs := runQuery(t, query(t, "next question", ptr("next question"), "SYSTEM"), "ai", "query", "--config", e.cfg, "--db-path", e.dbPath,
				"--events", "v2", "--prompt-stdin", "--persist", "--conversation", fmt.Sprint(conv), "--turn", "t1")
			assert.Equal(t, ticked, strings.Contains(eventsText(evs), localTurnsLine), "%+v", evs)
		})
	}
}

// The background readers follow the config file from one read to the next: a
// source ticked while the daemon runs keeps the local model's turns from the
// next prompt.
func TestLocalOnly_BackgroundReadersFollowTheFile(t *testing.T) {
	t.Cleanup(setupWatchTestEnv(t))
	gen := &chatTitleMockGen{reply: "Title"}
	stubChatTitleGenerator(t, gen)
	conv := seedTitleConversation(t, "prefix", [2]string{"user", "local question"}, [2]string{"assistant", "RAW-MARKER"})
	d, err := db.Open(filepath.Join(os.Getenv("HOME"), ".local", "share", "watchtower", "test-ws", "watchtower.db"))
	require.NoError(t, err)
	defer d.Close()
	_, err = d.Exec(`UPDATE chat_messages SET provider = 'ollama' WHERE role = 'assistant'`)
	require.NoError(t, err)
	base, err := os.ReadFile(flagConfig)
	require.NoError(t, err)

	for _, step := range []struct {
		name, ai string
		left     bool
	}{
		{"no setting", "", false},
		{"ticked", tickedYAML(true, "meetings"), true},
		{"file caught while it is written", "ai: [", true},
		{"unticked", tickedYAML(false, "meetings"), false},
	} {
		require.NoError(t, os.WriteFile(flagConfig, append(base[:len(base):len(base)], []byte(step.ai)...), 0o600))
		turns, err := d.ListOwnerChatTurnsSince(time.Unix(0, 0))
		require.NoError(t, err)
		assert.Equal(t, step.left, len(turns) == 0, step.name)
		if step.ai == "ai: [" {
			continue // the command itself needs a readable config
		}
		_, err = runChatTitleCmd(t, conv)
		require.NoError(t, err)
		assert.Contains(t, gen.lastMsg, "local question", step.name)
		assert.Equal(t, step.left, !strings.Contains(gen.lastMsg, "RAW-MARKER"), step.name)
	}
}

// The ollama provider is the local model only when the server shows it so.
func TestDecideLocalTurns_ModelMustBeOnThisMac(t *testing.T) {
	show := `{"details":{"format":"gguf"},"model_info":{"general.architecture":"llama"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = io.WriteString(w, `{"models":[{"name":"local-model:latest","model":"local-model:latest","size":4000000000,"details":{"format":"gguf"}}]}`)
		case "/api/show":
			_, _ = io.WriteString(w, show)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	d := db.OpenTestDB(t)
	_, err := d.Exec(`INSERT INTO chat_conversations(id,created_at,updated_at) VALUES(1,1,1)`)
	require.NoError(t, err)
	seedLocalTurn(t, d, 1)
	replayed := func(cfg *config.Config, provider string) bool {
		decideLocalTurns(context.Background(), cfg, cfg.AI.LocalOnly, 1, provider, "local-model")
		out, err := chat.ReplayFromDB(d, 1, "next", nil)
		require.NoError(t, err)
		return strings.Contains(out, "RAW-MARKER")
	}
	cfg := tickedConfig(config.LocalOnlyMeetings)
	cfg.AI.OllamaURL = srv.URL
	assert.True(t, replayed(cfg, "ollama"), "a model on this Mac reads its own answers")
	for _, cloud := range []string{"claude", "codex", "opencode", "copilot"} {
		assert.False(t, replayed(cfg, cloud), cloud)
	}
	show = `{"remote_host":"https://example.com","remote_model":"big","details":{"format":""}}`
	assert.False(t, replayed(cfg, "ollama"), "a cloud model behind the local server")
	cfg.AI.OllamaURL = "http://192.0.2.1:11434"
	assert.False(t, replayed(cfg, "ollama"), "a server elsewhere")
	assert.True(t, replayed(&config.Config{}, "claude"), "nothing is ticked")
}

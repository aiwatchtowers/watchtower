package cmd

import (
	"context"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/diagnostics"
	"watchtower/internal/ollama"
	"watchtower/internal/providers"
)

// The background readers of chat text (chat titles, the instructions miner, the
// coach, next steps, memory) ask the setting at every read. It is set here for
// the whole program, so no command that starts one of them can forget it.
func init() {
	db.LeaveOutLocalTurns = func() bool { return len(tickedSources(currentLocalOnly())) > 0 }
}

// decideLocalTurns sets, before a turn of conversation id, whether its replay
// leaves out what the local model answered: something is ticked and the turn's
// model is not on this Mac. The ollama provider alone proves nothing: its
// server can be elsewhere, or serve a cloud model.
func decideLocalTurns(ctx context.Context, cfg *config.Config, rule config.LocalOnlyConfig, id int64, provider, model string) {
	leaveOut := len(tickedSources(rule)) > 0
	if leaveOut && provider == "ollama" {
		st, err := ollama.CheckOnThisMac(ctx, cfg.AI.OllamaURL, model)
		leaveOut = err != nil || !st.OnThisMac
	}
	chat.LeaveOutLocalTurns(id, leaveOut)
}

// localTurnsNoticeText is the text turn turnID's reply opens with; "" for none.
// The turns are left out whether or not the owner can be told, so a failed read
// does not stop the turn.
func localTurnsNoticeText(d *db.DB, id int64, turnID string) string {
	notice, err := chat.LocalTurnsNotice(d, id, turnID)
	if err != nil {
		// Ids and the error class only (FILES-01).
		stderrLogf("conversation %d: checking for turns left out of the replay: %s", id, diagnostics.ErrorClass(err.Error()))
		return ""
	}
	if notice == "" {
		return ""
	}
	return notice + "\n\n"
}

// decideQueryLocalTurns is decideLocalTurns for this `ai query` run.
func decideQueryLocalTurns(ctx context.Context, cfg *config.Config) {
	model := aiFlagModel
	if model == "" {
		_, model = providers.ResolveModelsFor(cfg, cfg.AI.Provider)
	}
	decideLocalTurns(ctx, cfg, cfg.AI.LocalOnly, aiFlagConversation, cfg.AI.Provider, model)
}

// queryLocalTurnsNotice is localTurnsNoticeText for a saved `ai query` turn. A
// composed one decided before its prompt was built. The Desktop builds the
// others' prompts and leaves the same turns out itself (EmbeddedChatReplay),
// except for the ollama provider, whose model it cannot check.
func queryLocalTurnsNotice(ctx context.Context, cfg *config.Config, dbPath string) string {
	if len(tickedSources(cfg.AI.LocalOnly)) == 0 || (aiFlagCompose == "" && cfg.AI.Provider == "ollama") {
		return ""
	}
	if aiFlagCompose == "" {
		decideQueryLocalTurns(ctx, cfg)
	}
	database, err := db.Open(dbPath)
	if err != nil {
		stderrLogf("conversation %d: checking for turns left out of the replay: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
		return ""
	}
	defer func() { _ = database.Close() }()
	return localTurnsNoticeText(database, aiFlagConversation, aiFlagTurn)
}

// opensWith is in with text as its first chunk.
func opensWith(ctx context.Context, text string, in <-chan ai.StreamChunk) <-chan ai.StreamChunk {
	if text == "" {
		return in
	}
	out := make(chan ai.StreamChunk, 1)
	out <- ai.StreamChunk{Text: text}
	go func() {
		defer close(out)
		for c := range in {
			select {
			case out <- c:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

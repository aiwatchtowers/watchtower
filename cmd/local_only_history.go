package cmd

import (
	"context"
	"errors"

	"watchtower/internal/ai"
	"watchtower/internal/chat"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/diagnostics"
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
// model is not on this Mac. A local server's name alone proves nothing: it can
// be elsewhere, or serve a cloud model, so its transport checks.
func decideLocalTurns(ctx context.Context, cfg *config.Config, rule config.LocalOnlyConfig, id int64, provider, model string) {
	leaveOut := len(tickedSources(rule)) > 0
	if onThisMac := wiringFor(provider).onThisMac; leaveOut && onThisMac != nil {
		leaveOut = !onThisMac(ctx, cfg, model)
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

var errModelLeftBeforeSend = errors.New("the model is no longer confirmed to run on this Mac, so your message was not sent to it; press Retry")

// decideQueryPrompt is what an `ai query` run sends, decided right before it is
// sent, the context to send it with, and the text the reply opens with.
//
// The Desktop builds an embedded chat's prompt and leaves the local model's
// turns out of it (EmbeddedChatReplay). For a local server, whose model it
// cannot check, it adds local_prompt, the prompt with those turns: only a model
// confirmed to run on this Mac gets that one.
//
// A composed run decided before its prompt was built. When that prompt holds
// the turns, the model is checked again here, and one that is no longer on this
// Mac fails the turn.
func decideQueryPrompt(ctx context.Context, cfg *config.Config, dbPath, prompt string) (sendCtx context.Context, send, notice string, err error) {
	local := aiQueryLocalPrompt
	if len(tickedSources(cfg.AI.LocalOnly)) == 0 {
		if local != "" {
			prompt = local // unticked since the Desktop built the two
		}
		return ctx, prompt, "", nil
	}
	if aiFlagCompose != "" {
		if chat.LeavesOutLocalTurns(aiFlagConversation) {
			return ctx, prompt, queryLocalTurnsNotice(dbPath), nil
		}
		decideQueryLocalTurns(ctx, cfg)
		if chat.LeavesOutLocalTurns(aiFlagConversation) {
			return ctx, "", "", errModelLeftBeforeSend
		}
		return keepOnThisMac(ctx), prompt, "", nil
	}
	if local == "" && (!aiFlagPersist || providers.CapsOf(cfg.AI.Provider).LocalServer) {
		return ctx, prompt, "", nil // nothing was left out, or the Desktop said so itself
	}
	decideQueryLocalTurns(ctx, cfg)
	if local != "" && !chat.LeavesOutLocalTurns(aiFlagConversation) {
		return keepOnThisMac(ctx), local, "", nil
	}
	if !aiFlagPersist {
		return ctx, prompt, chat.LocalTurnsLeftOut + "\n\n", nil // no saved turns to look the notice up in
	}
	return ctx, prompt, queryLocalTurnsNotice(dbPath), nil
}

// queryLocalTurnsNotice is localTurnsNoticeText for a saved `ai query` turn.
func queryLocalTurnsNotice(dbPath string) string {
	database, err := db.Open(dbPath)
	if err != nil {
		stderrLogf("conversation %d: checking for turns left out of the replay: %s", aiFlagConversation, diagnostics.ErrorClass(err.Error()))
		return ""
	}
	defer func() { _ = database.Close() }()
	return localTurnsNoticeText(database, aiFlagConversation, aiFlagTurn)
}

// sendQueryTurn decides what an `ai query` run sends and sends it at once. A
// refusal goes through the stream, so the written turn ends with the reason.
func sendQueryTurn(ctx context.Context, cfg *config.Config, dbPath string, client ai.Provider, systemPrompt, prompt string, files []chat.Attachment) (<-chan ai.StreamChunk, <-chan error, <-chan string, func()) {
	sendCtx, prompt, notice, err := decideQueryPrompt(ctx, cfg, dbPath, prompt)
	if err != nil {
		client = newRefusedProvider(err)
	}
	textCh, errCh, sidCh, release := turnStream(sendCtx, client, systemPrompt, prompt, aiFlagSessionID, files)
	return opensWith(ctx, notice, textCh), errCh, sidCh, release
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

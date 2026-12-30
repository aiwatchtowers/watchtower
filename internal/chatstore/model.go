package chatstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"watchtower/internal/db"
	"watchtower/internal/providers"
)

// PicksModel says whether an embedded chat of contextType carries its own
// model pick (#3014 D-M1): a Watchman goal chat only. Its pick is Auto
// (provider and model NULL) or a provider whose transport runs a child
// (providers.RunsChild), since the chat's turn runs tools.
func PicksModel(contextType string) bool {
	return contextType == db.WatchmanGoalContextType
}

// MaxModelIDBytes bounds a stored model id (#3014): the tune feed carries a
// pick twice and cannot trim it, and every catalog id is far shorter.
const MaxModelIDBytes = 128

// ModelIDTooLong says whether model is past MaxModelIDBytes; every writer of
// a pick (chat.new, chat.set_model, the hub's tune_turn) refuses one.
func ModelIDTooLong(model string) bool { return len(model) > MaxModelIDBytes }

// OffersPick says whether provider may be a Watchman chat's pick: a
// registered provider whose transport is a CLI child and that the
// organization's policy allows. Filtered on the capability, never a name.
//
// A provider the policy forbids is not offered, so a stored pick of it runs
// Auto (POLICY-03: tightening stops the forbidden provider and another may
// run); the stored columns are never rewritten, and the pick applies again
// once the policy allows it. Whether the CLI is installed is not checked:
// no registry-level check exists (the binary lookup lives in each
// transport and may spawn a login shell), so a pinned CLI that is missing
// fails its turn visibly, as a signed-out one does.
func OffersPick(provider string) bool {
	return knownProvider(provider) && providers.RunsChild(provider) && providers.Allowed(provider) == nil
}

// SetEmbeddedModel writes conv's model pick: provider "" is Auto (provider
// and model both NULL); otherwise provider and model ("" model = that
// provider's strong tier, NULL). ErrConversationGone when conv is gone. The
// caller checks the pick (OffersPick) and runs it in its write transaction.
//
// Two writers set these columns: the Mac's chat.set_model (the tower
// command) and the hub's tune_turn `routing` (the phone, stored before the
// turn's spawn, or with the message in TakeTurn, also when that refuses it as
// one too many). Neither reads before it writes; the last write wins, and a
// turn reads the pick once, at its start under the turn lock (ReadModelPick
// in the compose child, which decides the turn's provider and its tools from
// that one read), so a pick written during a turn applies from the next turn.
func SetEmbeddedModel(tx *sql.Tx, conv int64, provider, model string) error {
	if provider == "" {
		model = ""
	}
	return requireConversation(tx.Exec(`UPDATE chat_conversations SET provider = ?, model = ? WHERE id = ?`,
		nullString(provider), nullString(model), conv))
}

// ModelPick is a Watchman chat's stored pick as a turn reads it. Provider
// "" is Auto. Dropped names a stored provider no longer offered (OffersPick
// false), which the turn ignores: it runs Auto.
type ModelPick struct {
	Provider, Model string
	Dropped         string
}

// ReadModelPick reads conv's pick when conv is a chat that picks its model
// (PicksModel); a zero pick for any other chat or a gone one.
func ReadModelPick(ctx context.Context, d *db.DB, conv int64) (ModelPick, error) {
	var contextType, provider, model sql.NullString
	err := d.QueryRowContext(ctx, `SELECT context_type, provider, model FROM chat_conversations WHERE id = ?`, conv).
		Scan(&contextType, &provider, &model)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ModelPick{}, nil
	case err != nil:
		return ModelPick{}, fmt.Errorf("reading the model pick of chat %d: %w", conv, err)
	case !PicksModel(contextType.String) || provider.String == "":
		return ModelPick{}, nil
	case !OffersPick(provider.String):
		return ModelPick{Dropped: provider.String}, nil
	}
	return ModelPick{Provider: provider.String, Model: model.String}, nil
}

// TakenModelPick is the pick a taken message was sent with (t's own copy, not
// the chat's), under ReadModelPick's rule: Auto, or a provider still offered,
// or Dropped.
func TakenModelPick(t db.TakenTurn) ModelPick {
	switch {
	case t.Provider == "":
		return ModelPick{}
	case !OffersPick(t.Provider):
		return ModelPick{Dropped: t.Provider}
	}
	return ModelPick{Provider: t.Provider, Model: t.Model}
}

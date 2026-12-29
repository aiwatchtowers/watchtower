package watchmanact

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
	"watchtower/internal/db"
	"watchtower/internal/workbenchgit"
)

func (e *twinEnv) gate(ctx context.Context, askID int64) (string, bool, error) {
	return AskParkedForCheckin(ctx, AskGateDeps{DB: e.db, Parked: e.twin.d.Parked}, askID)
}

// WATCHMAN-02: a check-in answers no ask the twin would leave to the owner
// before giving an answer of its own: a hard limit in any part of the ask, a
// parked label, a label that failed, a review the owner keeps, a contract.
func TestAskParkedForCheckin(t *testing.T) {
	const pushOption = `{"questions":[{"id":"a","question":"What next?","options":[{"label":"Wait"},{"label":"git push origin main"}]}]}`
	const pushItem = `{"checklist":[{"text":"Run it","hint":"git push origin main"}]}`
	const contractItem = `{"checklist":[{"text":"Edit docs/inventory/workbench.md","hint":""}]}`

	t.Run("a plain question is not parked", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, _ := e.question("Which store for the export?")
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.False(t, parked, reason)
		assert.Len(t, e.labelled, 1, "the label was asked")
		assert.Zero(t, e.decideCalls(), "no answer of the twin's own")
	})
	for name, tc := range map[string]struct{ kind, title, payload string }{
		"hard limit in the question":  {asks.KindQuestion, "Run git push origin main now?", oneQuestion},
		"hard limit in an option":     {asks.KindQuestion, "What next?", pushOption},
		"hard limit in the checklist": {asks.KindCheck, "Check the export", pushItem},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			askID, _ := e.fileAsk(tc.kind, tc.title, tc.payload, "ask")
			reason, parked, err := e.gate(context.Background(), askID)
			require.NoError(t, err)
			assert.True(t, parked)
			assert.NotEmpty(t, reason)
			assert.Empty(t, e.labelled, "the limit decides before the model")
		})
	}
	t.Run("a parked label, over the whole situation", func(t *testing.T) {
		e := newTwinEnv(t)
		e.parkedFn = func(_ context.Context, text string) (bool, string, error) {
			return strings.Contains(text, "with the pilot group"), "it leaves the company", nil
		}
		askID, _ := e.fileAsk(asks.KindCheck, "Check the export",
			`{"questions":[{"id":"a","question":"Which store?","options":[{"label":"SQLite"},{"label":"Files"}]}],"checklist":[{"text":"Try the export","hint":"with the pilot group"}]}`, "ask")
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, "it leaves the company", reason)
		require.Len(t, e.labelled, 1)
		assert.Contains(t, e.labelled[0], "SQLite", "the options are part of the situation")
	})
	t.Run("a failed label parks", func(t *testing.T) {
		e := newTwinEnv(t)
		e.parkedFn = func(context.Context, string) (bool, string, error) { return false, "", errors.New("model down") }
		askID, _ := e.question("Which store for the export?")
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, reasonLabelFailed, reason)
	})
	t.Run("no labeler parks", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, _ := e.question("Which store for the export?")
		_, parked, err := AskParkedForCheckin(context.Background(), AskGateDeps{DB: e.db}, askID)
		require.NoError(t, err)
		assert.True(t, parked)
	})
	t.Run("a turn that ended is an error, not a park", func(t *testing.T) {
		e := newTwinEnv(t)
		ctx, cancel := context.WithCancel(context.Background())
		e.parkedFn = func(ctx context.Context, _ string) (bool, string, error) { cancel(); return false, "", ctx.Err() }
		askID, _ := e.question("Which store for the export?")
		_, _, err := e.gate(ctx, askID)
		require.ErrorIs(t, err, context.Canceled)
	})
	t.Run("an ask the twin already parked", func(t *testing.T) {
		e := newTwinEnv(t)
		askID, itemID := e.question("Which store for the export?")
		_, err := e.db.Exec(`UPDATE watchman_items SET state = 'done', outcome = 'parked', park_reason = 'low confidence', decided_at = '2026-12-01T00:00:00Z' WHERE id = ?`, itemID)
		require.NoError(t, err)
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, "low confidence", reason)
	})
	t.Run("a review left to the owner", func(t *testing.T) {
		e := newTwinEnv(t)
		e.setReview("review_spec", "me")
		askID, _ := e.docAsk("spec", "docs/spec.md")
		reason, parked, err := e.gate(context.Background(), askID)
		require.NoError(t, err)
		assert.True(t, parked)
		assert.Equal(t, ownersReason("spec"), reason)
	})
	for name, tc := range map[string]struct{ title, payload string }{
		"a contract in the title":     {"Which store for docs/inventory/workbench.md?", oneQuestion},
		"a contract in the checklist": {"Check the export", contractItem},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTwinEnv(t)
			askID, _ := e.fileAsk(asks.KindCheck, tc.title, tc.payload, "ask")
			reason, parked, err := e.gate(context.Background(), askID)
			require.NoError(t, err)
			assert.True(t, parked)
			assert.Contains(t, reason, "contract")
		})
	}
	t.Run("an ask that is not there", func(t *testing.T) {
		_, _, err := newTwinEnv(t).gate(context.Background(), 999)
		require.Error(t, err)
	})
}

// TestStartForCheckin: a check-in's start is the drive's: the brief names the
// target, the checkout is unattended, the start is recorded; what the drive
// would not start is an error that says why, and starts nothing.
func TestStartForCheckin(t *testing.T) {
	t.Run("starts with the built brief", func(t *testing.T) {
		e := newDriveEnv(t)
		var unattended bool
		start := e.twin.d.StartSession
		e.twin.d.StartSession = func(ctx context.Context, wb, target int64, brief string) (int64, error) {
			unattended = workbenchgit.IsUnattendedCheckout(ctx)
			return start(ctx, wb, target, brief)
		}
		id, err := StartForCheckin(context.Background(), e.twin.d, e.wb, e.target)
		require.NoError(t, err)
		require.Len(t, e.starts(), 1)
		assert.Contains(t, e.starts()[0].brief, "Work on target #")
		assert.True(t, unattended)
		var n int
		require.NoError(t, e.db.QueryRow(`SELECT COUNT(*) FROM watchman_starts WHERE session_id = ? AND cause = ?`, id, db.WatchmanStartDrive).Scan(&n))
		assert.Equal(t, 1, n)
	})
	refused := func(t *testing.T, e *driveEnv, want string) {
		t.Helper()
		id, err := StartForCheckin(context.Background(), e.twin.d, e.wb, e.target)
		require.ErrorContains(t, err, want)
		assert.Zero(t, id)
	}
	t.Run("a live session there", func(t *testing.T) {
		e := newDriveEnv(t)
		e.newSession(e.target)
		refused(t, e, "already works")
		assert.Empty(t, e.starts())
	})
	t.Run("not armed", func(t *testing.T) {
		e := newDriveEnv(t)
		e.disarmTarget()
		refused(t, e, "not handed to Watchman; report it")
		assert.Empty(t, e.starts())
	})
	t.Run("the host refused", func(t *testing.T) {
		e := newDriveEnv(t)
		e.startErr = errors.New("host closed")
		_, err := StartForCheckin(context.Background(), e.twin.d, e.wb, e.target)
		require.Error(t, err)
		refused(t, e, "start limits or a recent failure")
		assert.Len(t, e.starts(), 1, "no second launch right after a failed one")
	})
}

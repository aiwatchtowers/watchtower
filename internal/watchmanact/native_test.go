package watchmanact

import (
	"context"
	"log"
	"testing"
	"time"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// Native delivery (#3436) in the twin: a round's line goes natively, its
// other lines paste, and a held line's last outcome reaches the journal.

func (e *twinEnv) setAgentState(state string) {
	e.t.Helper()
	_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = ?, agent_state_at = ? WHERE id = ?`,
		state, db.AgentStateStamp(time.Now()), e.session)
	e.must(err)
}

func (e *twinEnv) requests() []askanswer.DeliverRequest {
	e.port.mu.Lock()
	defer e.port.mu.Unlock()
	return append([]askanswer.DeliverRequest(nil), e.port.lines...)
}

// journalled gives the twin an Answerer whose held lines' outcomes reach the
// journal, as cmd/sync.go wires it.
func (e *twinEnv) journalled() {
	e.twin.d.Answerer = askanswer.New(askanswer.Deps{DB: e.db, Sessions: e.port,
		OnHeldDone: func(h askanswer.HeldDone) {
			if err := e.db.NoteWatchmanHeldDelivery(h.AskID, h.RoundID, h.Delivery); err != nil {
				log.Printf("test: %v", err)
			}
		}})
}

// TestTwinRoundLineGoesNative (P17): the line of a round the twin sent
// carries AllowNative, also when it is retried after a hold; a park line
// does not.
func TestTwinRoundLineGoesNative(t *testing.T) {
	t.Run("sent", func(t *testing.T) {
		e := newReviewEnv(t)
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return reviewDecision(ReviewChanges), nil
		}
		e.queueReview()
		e.run()
		if r := e.requests(); len(r) != 1 || !r[0].AllowNative {
			t.Fatalf("requests = %+v, want the round line native", r)
		}
	})
	t.Run("after a hold", func(t *testing.T) {
		e := newReviewEnv(t)
		e.setAgentState("approval")
		itemID := e.queueReview()
		e.run()
		if it := e.item(itemID); it.Outcome != OutcomeApproved || it.Delivery != askanswer.DeliveryHeld {
			t.Fatalf("item = %s %q, want approved with its line held", it.Outcome, it.Delivery)
		}
		e.setAgentState("waiting")
		e.twin.DeliverHeld(context.Background())
		if r := e.requests(); len(r) != 1 || !r[0].AllowNative {
			t.Fatalf("requests = %+v, want the held round line native", r)
		}
	})
	t.Run("park line", func(t *testing.T) {
		e := newReviewEnv(t)
		e.twin.d.PRBase = nil
		itemID := e.queueReview()
		e.run()
		if it := e.item(itemID); it.Outcome != OutcomeParked {
			t.Fatalf("item = %s, want parked", it.Outcome)
		}
		if r := e.requests(); len(r) != 1 || r[0].AllowNative {
			t.Fatalf("requests = %+v, want one park line, pasted", r)
		}
	})
}

// TestHeldThenUnknownReachesTheJournal (P29): an ask item and a round item
// go from held to unknown when their retry ends unknown; a retry that ends
// before the twin notes "held" still leaves unknown; a done item of another
// ask does not change.
func TestHeldThenUnknownReachesTheJournal(t *testing.T) {
	t.Run("ask", func(t *testing.T) {
		e := newTwinEnv(t)
		e.journalled()
		_, otherItem := e.question("Which store?")
		e.run()
		if it := e.item(otherItem); it.Delivery != askanswer.DeliverySubmitted {
			t.Fatalf("other item delivery = %q, want submitted", it.Delivery)
		}
		e.setAgentState("approval")
		_, itemID := e.question("Which cache?")
		e.run()
		if it := e.item(itemID); it.Outcome != OutcomeAnswered || it.Delivery != askanswer.DeliveryHeld {
			t.Fatalf("item = %s %q, want answered and held", it.Outcome, it.Delivery)
		}
		e.setAgentState("waiting")
		e.port.mu.Lock()
		e.port.outcome = askanswer.DeliverUnknown
		e.port.mu.Unlock()
		e.twin.DeliverHeld(context.Background())
		if it := e.item(itemID); it.Delivery != askanswer.DeliveryUnknown {
			t.Fatalf("item delivery = %q, want unknown", it.Delivery)
		}
		if it := e.item(otherItem); it.Delivery != askanswer.DeliverySubmitted {
			t.Fatalf("other item delivery = %q, want submitted kept", it.Delivery)
		}
	})
	t.Run("round", func(t *testing.T) {
		e := newReviewEnv(t)
		e.journalled()
		e.setAgentState("approval")
		itemID := e.queueReview()
		e.run()
		if it := e.item(itemID); it.Delivery != askanswer.DeliveryHeld {
			t.Fatalf("item delivery = %q, want held", it.Delivery)
		}
		e.setAgentState("waiting")
		e.port.mu.Lock()
		e.port.outcome = askanswer.DeliverUnknown
		e.port.mu.Unlock()
		e.twin.RetryHeld(context.Background())
		e.twin.Wait()
		if it := e.item(itemID); it.Delivery != askanswer.DeliveryUnknown {
			t.Fatalf("item delivery = %q, want unknown", it.Delivery)
		}
	})
	t.Run("retry ends before the note", func(t *testing.T) {
		e := newReviewEnv(t)
		e.decideFn = func(context.Context, watchman.Item) (watchman.Decision, error) {
			return reviewDecision(ReviewChanges), nil
		}
		itemID := e.queueReview()
		e.run()
		rounds := e.rounds()
		if len(rounds) != 1 {
			t.Fatalf("rounds = %+v, want one", rounds)
		}
		// The twin's own order raced: the retry's outcome is written first,
		// then the first try's "held".
		_, err := e.db.Exec(`UPDATE watchman_items SET delivery = '' WHERE id = ?`, itemID)
		e.must(err)
		e.must(e.db.NoteWatchmanHeldDelivery(0, rounds[0].ID, askanswer.DeliveryUnknown))
		e.must(e.db.NoteWatchmanItemDelivery(itemID, askanswer.DeliveryHeld))
		if it := e.item(itemID); it.Delivery != askanswer.DeliveryUnknown {
			t.Fatalf("item delivery = %q, want unknown", it.Delivery)
		}
	})
}

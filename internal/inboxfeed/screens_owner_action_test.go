package inboxfeed

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// holderTower is screenTower with the tower's lease probe. deps.Writer (the
// daemon's AutomationsWriter, which may sweep the built-in runs on the
// same one-connection pool) must never be asked inside the screen's
// write transaction: it fails the test.
func holderTower(t *testing.T, d *db.DB, holds bool) *tower.Tower {
	var r tower.Registry
	deps := ActDeps{Wake: func() {}, Writer: func() bool {
		t.Error("deps.Writer asked inside an idea screen's write")
		return true
	}}
	RegisterScreens(&r, deps)
	return tower.New(d, tower.Options{Registry: &r, Now: func() time.Time { return actNow },
		Sentence: FaultSentence, Holder: func() bool { return holds }})
}

// TestScreenIdeaCreateWithoutLeaseQueuesOwnerAction: ideas.create and
// ideas.create_from_chat on a host without the always-on hub's writer lease
// insert no idea (its id is the holder's to pick, AOH spec P4 (a)); they
// queue an owner action and answer its number. With the lease they write
// as before.
func TestScreenIdeaCreateWithoutLeaseQueuesOwnerAction(t *testing.T) {
	cases := []struct {
		command, params, kind string
	}{
		{"ideas.create", `{"request_id":"00000000-0000-4000-8000-0000000000a1","kind":"idea","title":"T","essence":"E"}`, db.OwnerActionIdeaCreate},
		{"ideas.create_from_chat", `{"request_id":"00000000-0000-4000-8000-0000000000a2","kind":"note","body":"B","conversation_id":3,"message_id":4}`, db.OwnerActionChatIdea},
	}
	for _, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			d := seeded(t, nil)
			tw := holderTower(t, d, false)
			resp := callScreen(tw, c.command, json.RawMessage(c.params), socket)
			if resp.Status != api.StatusOK {
				t.Fatalf("%s: %s %+v", c.command, resp.Status, resp.Refusal)
			}
			var res api.CreatedResult
			if err := json.Unmarshal(resp.Result, &res); err != nil {
				t.Fatal(err)
			}
			if res.ID != 0 || res.PendingAction == 0 {
				t.Fatalf("result %+v, want no id and an owner action", res)
			}
			if n := count(t, d, `SELECT COUNT(*) FROM ideas`); n != 0 {
				t.Errorf("%d ideas, want none", n)
			}
			a, err := db.GetOwnerAction(context.Background(), d.DB, res.PendingAction)
			if err != nil || a == nil || a.Kind != c.kind || a.Done {
				t.Fatalf("outbox row %+v (%v), want an open %s", a, err, c.kind)
			}

			held := holderTower(t, seeded(t, nil), true)
			resp = callScreen(held, c.command, json.RawMessage(c.params), socket)
			res = api.CreatedResult{}
			if err := json.Unmarshal(resp.Result, &res); err != nil || res.ID == 0 || res.PendingAction != 0 {
				t.Fatalf("held: result %+v (%v), want the idea's id", res, err)
			}
		})
	}
}

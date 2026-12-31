package inboxfeed

import (
	"context"
	"encoding/json"
	"testing"

	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// A button of a card that left the Inbox says so, over the socket and from
// the phone alike; what did not live in the Inbox keeps its words.
func TestAct_GoneCard(t *testing.T) {
	item := func(v api.RefVerb, until string) api.ActParams {
		return api.ActParams{RefKind: api.RefInboxItem, RefID: 42, RefVerb: v, Until: until}
	}
	const gone, mac = "it's no longer in the Inbox.", "it's no longer on the Mac."
	for _, c := range []struct {
		name, target string
		verb         api.ActVerb
		p            api.ActParams
		want         string
	}{
		{"item read", "messages", api.ActRead, api.ActParams{RefKind: api.RefInboxItem, RefID: 42}, "Couldn't mark it read: " + gone},
		{"item done", "messages", api.ActRef, item(api.RefResolve, ""), "Couldn't resolve it: " + gone},
		{"item dismiss", "messages", api.ActRef, item(api.RefDismiss, ""), "Couldn't dismiss it: " + gone},
		{"item snooze", "messages", api.ActRef, item(api.RefSnooze, "2026-11-17T09:00:00Z"), "Couldn't snooze: " + gone},
		{"item reply", "messages", api.ActReplyPropose, api.ActParams{RefKind: api.RefInboxItem, RefID: 42, Text: "On it"}, "Couldn't send the reply: " + gone},
		{"card read", "o42", api.ActRead, api.ActParams{ContentHash: "h"}, "Couldn't mark it read: " + gone},
		{"card done", "o42", api.ActDone, api.ActParams{ContentHash: "h"}, "Couldn't mark it done: " + gone},
		{"card dismiss", "o42", api.ActDismiss, api.ActParams{ContentHash: "h"}, "Couldn't dismiss it: " + gone},
		{"card press", "o42", api.ActPress, api.ActParams{Index: new(int), ContentHash: "h"}, "Couldn't do that: " + gone},
		{"card run now", "o42", api.ActRunNow, api.ActParams{}, "Couldn't run it now: " + gone},
		{"track", "tracks", api.ActRef, api.ActParams{RefKind: api.RefTrack, RefID: 42, RefVerb: api.RefDone}, "Couldn't mark it done: " + mac},
		{"idea", "ideas", api.ActRef, api.ActParams{RefKind: api.RefIdea, RefID: 42, RefVerb: api.RefApprove}, "Couldn't approve it: " + mac},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := seeded(t, nil)
			deps := fixtureDeps(t, d)
			deps.RunNow = func(context.Context, int64, json.RawMessage) (int64, error) {
				t.Error("a run was queued for a card that is gone")
				return 0, nil
			}
			tw := actTower(d, actNow, deps)
			origins := []tower.Origin{socket}
			if c.verb != api.ActPress && c.verb != api.ActReplyPropose {
				origins = append(origins, hub)
			}
			for _, o := range origins {
				resp := callAct(t, tw, actParams(t, c.target, c.verb, c.p), o)
				if resp.Status != api.StatusRefused || resp.Refusal.Code != api.CodeNotFound || resp.Refusal.Sentence != c.want {
					t.Errorf("%s: %s %+v, want %q", o.Transport, resp.Status, resp.Refusal, c.want)
				}
			}
		})
	}
	// The clients mark a brief read by themselves when it opens: one that is
	// gone answers already, never an error the owner did not cause.
	d := seeded(t, nil)
	tw := actTower(d, actNow, fixtureDeps(t, d))
	for _, target := range []string{"brief-2026-11-16", "brief-2026-11-10"} {
		if r := actResult(t, callAct(t, tw, actParams(t, target, api.ActRead, api.ActParams{}), socket)); !r.Already {
			t.Errorf("%s: %+v, want already", target, r)
		}
	}
}

package inboxfeed

import (
	"context"
	"slices"
	"testing"
	"time"

	"watchtower/internal/tower/api"
)

// TestFeed_CardWaitingSumsToFolderWaiting: on every case, each folder's
// cards' Waiting add up to its Waiting (waitingCounts), so the per-card
// waiting draws exactly what the badge counts.
func TestFeed_CardWaitingSumsToFolderWaiting(t *testing.T) {
	for _, c := range loadCases(t) {
		feed := buildCase(t, c, api.FeedRequest{})
		sum := map[int64]int{}
		for _, card := range feed.Cards {
			sum[card.FolderID] += card.Waiting
		}
		for _, f := range feed.Folders {
			if sum[f.ID] != f.Waiting {
				t.Errorf("%s folder %d: Σ card.waiting %d, folder.waiting %d", c.Name, f.ID, sum[f.ID], f.Waiting)
			}
		}
	}
}

// groupSeed is a tree with Needs approval holding one card of every kind
// the groups tell apart, at testNow (2026-11-16 12:00 UTC).
var groupSeed = []string{
	// Waiting for me with two rows that wait (two unread tracks).
	"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin, builtin_id) VALUES (1, 'waiting-for-me', 'personal', '/recipes/waiting-for-me.md', 'Waiting for me', 1, '', 'builtin', 'waiting-for-me')",
	"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'sync', 'succeeded')",
	"INSERT INTO tracks (id, text, updated_at) VALUES (1, 'Answer colleague A', '2026-11-10T09:00:00Z')",
	"INSERT INTO tracks (id, text, updated_at) VALUES (2, 'Answer colleague B', '2026-11-10T08:00:00Z')",
	`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, output_key, content_hash, written_at, changed_at) VALUES (1, 1, 1, 'inbox', 'Waiting for me', 'Two wait.', 'medium', '2026-11-01T08:00:00Z', '{"v":1,"blocks":[{"type":"list","rows":[{"title":"A","ref":{"kind":"track","id":1}},{"title":"B","ref":{"kind":"track","id":2}}]}]}', 'waiting', 'w', '2026-11-01T08:00:00Z', '2026-11-01T08:00:00Z')`,
	// A plain unread artifact made today.
	"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin, builtin_id) VALUES (2, 'digest', 'personal', '/recipes/digest.md', 'Digest', 1, '', 'owner', NULL)",
	"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (2, 2, 'manual', 'succeeded')",
	"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, content_hash) VALUES (2, 2, 2, 'inbox', 'Plain', 'Plain.', 'medium', '2026-11-16T08:00:00Z', '', 'p')",
	// An open approval and a due reminder.
	`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at, decided_at, applied_at, context_type, context_id) VALUES (1, 'create_target', '{"text":"Fix"}', 'Fix it', 'pending', '2026-11-16T08:00:00Z', '', '', '', '')`,
	"INSERT INTO reminders (id, note, remind_at, created_at) VALUES (1, 'Due', '2026-11-16T11:00:00Z', '2026-11-16T09:00:00Z')",
	// Today's brief, an idea to judge from yesterday, a failed built-in move.
	"INSERT INTO briefings (id, user_id, date, read_at, created_at) VALUES (1, 'U1', '2026-11-16', NULL, '2026-11-16T07:00:00Z')",
	"INSERT INTO ideas (id, kind, title, status, updated_at) VALUES (1, 'idea', 'Judge me', 'proposed', '2026-11-15T09:30:00Z')",
	"INSERT INTO builtin_migrations (builtin_id, status, error, attempts, updated_at) VALUES ('reactions', 'failed', 'could not move', 1, '2026-11-16T07:00:00Z')",
}

type waitGroup struct {
	waiting int
	group   api.CardGroup
}

func waitGroups(feed api.Feed) map[string]waitGroup {
	out := map[string]waitGroup{}
	for _, c := range feed.Cards {
		out[c.ID] = waitGroup{c.Waiting, c.Group}
	}
	return out
}

// TestFeed_GroupIsWaitingTodayEarlier: what waits groups waiting with its
// share; everything else groups by its Stamp's day, whatever it counts.
func TestFeed_GroupIsWaitingTodayEarlier(t *testing.T) {
	feed, err := Build(context.Background(), seeded(t, groupSeed), Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	got := waitGroups(feed)
	for id, want := range map[string]waitGroup{
		"a1":               {1, api.GroupWaiting},
		"r1":               {1, api.GroupWaiting},
		"o1":               {2, api.GroupWaiting},
		"o2":               {0, api.GroupToday},
		"brief-2026-11-16": {0, api.GroupToday},
		IdeasCardID:        {0, api.GroupEarlier},
		TracksCardID:       {0, api.GroupEarlier},
		"n1":               {0, api.GroupToday},
	} {
		g, ok := got[id]
		if !ok {
			t.Errorf("no card %s in %v", id, got)
			continue
		}
		if g != want {
			t.Errorf("%s: waiting %d group %q, want %d %q", id, g.waiting, g.group, want.waiting, want.group)
		}
	}
}

// tzSeed is one plain artifact stamped 2026-11-15 23:30 UTC: 08:30 the
// next day in Tokyo, 15:30 the same day in Los Angeles.
var tzSeed = []string{
	"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin, builtin_id) VALUES (1, 'digest', 'personal', '/recipes/digest.md', 'Digest', 1, '', 'owner', NULL)",
	"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')",
	"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, content_hash) VALUES (1, 1, 1, 'inbox', 'Late', 'Late.', 'medium', '2026-11-15T23:30:00Z', '', 'l')",
}

var tzNow = time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)

func groupOf(t *testing.T, o Options, id string) api.CardGroup {
	t.Helper()
	feed, err := Build(context.Background(), seeded(t, tzSeed), o)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range feed.Cards {
		if c.ID == id {
			return c.Group
		}
	}
	t.Fatalf("no card %s", id)
	return ""
}

// TestFeed_GroupFollowsTZ: today is the client's day, not the tower's.
func TestFeed_GroupFollowsTZ(t *testing.T) {
	if g := groupOf(t, Options{Now: tzNow, TZ: "Asia/Tokyo"}, "o1"); g != api.GroupToday {
		t.Errorf("Tokyo: %q, want today", g)
	}
	if g := groupOf(t, Options{Now: tzNow, TZ: "America/Los_Angeles"}, "o1"); g != api.GroupEarlier {
		t.Errorf("Los Angeles: %q, want earlier", g)
	}
}

// TestFeed_UnknownTZFallsBackToTheTowerZone: a zone the tower does not
// know, like none, reads the day in Now's own zone (the tower's), never
// in UTC.
func TestFeed_UnknownTZFallsBackToTheTowerZone(t *testing.T) {
	tokyo := time.FixedZone("JST", 9*3600)
	for _, tz := range []string{"", "Mars/Base"} {
		if g := groupOf(t, Options{Now: tzNow.In(tokyo), TZ: tz}, "o1"); g != api.GroupToday {
			t.Errorf("TZ %q on a Tokyo tower: %q, want today", tz, g)
		}
	}
	for _, c := range loadCases(t) {
		if g, w := canonical(t, buildCase(t, c, api.FeedRequest{TZ: "Mars/Base"})), canonical(t, buildCase(t, c, api.FeedRequest{})); g != w {
			t.Errorf("%s: TZ Mars/Base differs from no TZ\n got: %s\nwant: %s", c.Name, g, w)
		}
	}
}

// TestFeed_RootOrderGroupThenKindThenStamp: on a tree without Needs
// approval the root lists waiting first (approvals, then reminders, then
// the rest newest first, whatever their stamps), then today, then
// earlier, each newest first.
func TestFeed_RootOrderGroupThenKindThenStamp(t *testing.T) {
	d := seeded(t, []string{
		"DELETE FROM inbox_folders WHERE kind = 'approvals'",
		"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin, builtin_id) VALUES (1, 'waiting-for-me', 'personal', '/recipes/waiting-for-me.md', 'Waiting for me', 1, '', 'builtin', 'waiting-for-me')",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'sync', 'succeeded')",
		"INSERT INTO tracks (id, text, updated_at) VALUES (1, 'Answer colleague A', '2026-11-10T09:00:00Z')",
		`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, output_key, content_hash, written_at, changed_at) VALUES (1, 1, 1, 'inbox', 'Waiting for me', 'One waits.', 'medium', '2026-11-16T11:30:00Z', '{"v":1,"blocks":[{"type":"list","rows":[{"title":"A","ref":{"kind":"track","id":1}}]}]}', 'waiting', 'w', '2026-11-16T11:30:00Z', '2026-11-16T11:30:00Z')`,
		"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin, builtin_id) VALUES (2, 'digest', 'personal', '/recipes/digest.md', 'Digest', 1, '', 'owner', NULL)",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (2, 2, 'manual', 'succeeded')",
		// Stamps and changes disagree on purpose: the root orders by Stamp.
		"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, content_hash, changed_at) VALUES (2, 2, 2, 'inbox', 'Today old', 'x', 'medium', '2026-11-16T08:00:00Z', '', 'a', '2026-11-16T11:50:00Z')",
		"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, content_hash, changed_at) VALUES (3, 2, 2, 'inbox', 'Today new', 'x', 'medium', '2026-11-16T10:00:00Z', '', 'b', '2026-11-16T10:00:00Z')",
		"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, content_hash, changed_at) VALUES (4, 2, 2, 'inbox', 'Earlier', 'x', 'medium', '2026-11-14T08:00:00Z', '', 'c', '2026-11-14T08:00:00Z')",
		// The reminder is newer than the approval and the Waiting for me card newer than both.
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at, decided_at, applied_at, context_type, context_id) VALUES (1, 'create_target', '{"text":"Fix"}', 'Fix it', 'pending', '2026-11-16T06:00:00Z', '', '', '', '')`,
		"INSERT INTO reminders (id, note, remind_at, created_at) VALUES (1, 'Due', '2026-11-16T11:00:00Z', '2026-11-16T09:00:00Z')",
	})
	feed, err := Build(context.Background(), d, Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range feed.Cards {
		got = append(got, c.ID)
	}
	want := []string{"a1", "r1", "o1", "o3", "o2", "o4", TracksCardID}
	if !slices.Equal(got, want) {
		t.Fatalf("root order %v, want %v", got, want)
	}
}

// TestCardGroup_FutureBlankAndUnreadableStamps (Review Focus 1): a stamp
// later today is today, one on a later day is earlier, and an empty or
// unreadable stamp is earlier — never dropped. Feed case
// group_future_and_blank_stamp pins the same through Build.
func TestCardGroup_FutureBlankAndUnreadableStamps(t *testing.T) {
	today, tomorrow := dayBounds(testNow)
	for stamp, want := range map[string]api.CardGroup{
		"2026-11-16T18:00:00Z": api.GroupToday,
		"2026-11-16T00:00:00Z": api.GroupToday,
		"2026-11-17T00:00:00Z": api.GroupEarlier,
		"2026-11-15T23:59:59Z": api.GroupEarlier,
		"":                     api.GroupEarlier,
		"not a time":           api.GroupEarlier,
	} {
		if g := cardGroup(api.Card{Stamp: stamp}, today, tomorrow); g != want {
			t.Errorf("stamp %q: %q, want %q", stamp, g, want)
		}
	}
	if g := cardGroup(api.Card{Stamp: "", Waiting: 1}, today, tomorrow); g != api.GroupWaiting {
		t.Errorf("a waiting card with no stamp: %q, want waiting", g)
	}
}

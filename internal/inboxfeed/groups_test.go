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
		t.Run(c.Name, func(t *testing.T) {
			feed := buildCase(t, seeded(t, c.Seed), c, api.FeedRequest{})
			sum := map[int64]int{}
			for _, card := range feed.Cards {
				sum[card.FolderID] += card.Waiting
			}
			for _, f := range feed.Folders {
				if sum[f.ID] != f.Waiting {
					t.Errorf("folder %d: Σ card.waiting %d, folder.waiting %d", f.ID, sum[f.ID], f.Waiting)
				}
			}
		})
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
		t.Run(c.Name, func(t *testing.T) {
			d := seeded(t, c.Seed) // Build writes nothing: both read one seed
			if g, w := canonical(t, buildCase(t, d, c, api.FeedRequest{TZ: "Mars/Base"})), canonical(t, buildCase(t, d, c, api.FeedRequest{})); g != w {
				t.Errorf("TZ Mars/Base differs from no TZ\n got: %s\nwant: %s", g, w)
			}
		})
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
		// A second due reminder the needs-approval recipe draws (o102, an
		// artifact card with no kind of its own): a reminder, newest of all.
		"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin, builtin_id) VALUES (10, 'needs-approval', 'personal', '/recipes/needs-approval.md', 'Needs approval', 1, '', 'builtin', 'needs-approval')",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (10, 10, 'event', 'succeeded')",
		"INSERT INTO reminders (id, note, remind_at, created_at) VALUES (2, 'Recipe due', '2026-11-16T10:30:00Z', '2026-11-16T09:00:00Z')",
		`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, output_key, content_hash, written_at, changed_at, blocks_json) VALUES (102, 10, 10, 'inbox', 'Approve reminder:2', 'Approve it.', 'medium', '2026-11-16T11:40:00Z', 'reminder:2', 'h102', '2026-11-16T11:40:00Z', '2026-11-16T11:40:00Z', '{"v":1,"blocks":[{"type":"list","rows":[{"title":"Row 0","ref":{"kind":"reminder","id":2}}]}]}')`,
	})
	feed, err := Build(context.Background(), d, Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range feed.Cards {
		got = append(got, c.ID)
	}
	want := []string{"a1", "o102", "r1", "o1", "o3", "o2", "o4", TracksCardID}
	if !slices.Equal(got, want) {
		t.Fatalf("root order %v, want %v", got, want)
	}
}

// TestCardGroup_FutureBlankAndUnreadableStamps (Review Focus 1): a stamp
// later today is today, one on a later day is earlier, and an empty or
// unreadable stamp is earlier — never dropped. Feed case
// group_future_and_blank_stamp pins the same through Build.
func TestCardGroup_FutureBlankAndUnreadableStamps(t *testing.T) {
	for stamp, want := range map[string]api.CardGroup{
		"2026-11-16T18:00:00Z": api.GroupToday,
		"2026-11-16T00:00:00Z": api.GroupToday,
		"2026-11-17T00:00:00Z": api.GroupEarlier,
		"2026-11-15T23:59:59Z": api.GroupEarlier,
		"":                     api.GroupEarlier,
		"not a time":           api.GroupEarlier,
	} {
		if g := cardGroup(api.Card{Stamp: stamp}, testNow); g != want {
			t.Errorf("stamp %q: %q, want %q", stamp, g, want)
		}
	}
	if g := cardGroup(api.Card{Stamp: "", Waiting: 1}, testNow); g != api.GroupWaiting {
		t.Errorf("a waiting card with no stamp: %q, want waiting", g)
	}
}

// TestCardGroup_MidnightDSTJump: in America/Santiago 2026-09-06 begins at
// 01:00 (00:00 is skipped); a card at 00:30 UTC-4 the day before stays
// earlier and every hour of the 6th is today.
func TestCardGroup_MidnightDSTJump(t *testing.T) {
	santiago, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Skipf("no zone data: %v", err)
	}
	day := time.Date(2026, 9, 6, 12, 0, 0, 0, santiago)
	if _, off := time.Date(2026, 9, 6, 1, 0, 0, 0, santiago).Zone(); off != -3*3600 {
		t.Fatalf("zone data has no midnight jump on 2026-09-06 (offset %d)", off)
	}
	for stamp, want := range map[string]api.CardGroup{
		"2026-09-06T04:00:00Z": api.GroupToday,   // 01:00 -03, the day's first instant
		"2026-09-07T02:59:59Z": api.GroupToday,   // 23:59:59 -03
		"2026-09-06T03:59:59Z": api.GroupEarlier, // 23:59:59 -04 on the 5th
		"2026-09-07T03:00:00Z": api.GroupEarlier, // 00:00 -03 on the 7th
	} {
		if g := cardGroup(api.Card{Stamp: stamp}, day); g != want {
			t.Errorf("stamp %s: %q, want %q", stamp, g, want)
		}
	}
}

// TestFeed_ClientZoneOnlyGroups: the client's zone moves the groups only; a
// date-only snooze is still read in the tower's zone. At 20:00 UTC the
// tower (UTC) is on the 16th and a Tokyo client on the 17th: an idea
// snoozed until the 17th still sleeps, so its row does not wait.
func TestFeed_ClientZoneOnlyGroups(t *testing.T) {
	d := seeded(t, []string{
		"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin, builtin_id) VALUES (1, 'digest', 'personal', '/recipes/digest.md', 'Digest', 1, '', 'owner', NULL)",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')",
		"INSERT INTO ideas (id, kind, title, status, snooze_until, updated_at) VALUES (1, 'idea', 'Later', 'proposed', '2026-11-17', '2026-11-15T09:00:00Z')",
		`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, content_hash) VALUES (1, 1, 1, 'inbox', 'Ideas', 'x', 'medium', '2026-11-16T14:00:00Z', '{"v":1,"blocks":[{"type":"list","rows":[{"title":"Later","ref":{"kind":"idea","id":1}}]}]}', 'h')`,
	})
	now := time.Date(2026, 11, 16, 20, 0, 0, 0, time.UTC)
	for _, tz := range []string{"", "Asia/Tokyo"} {
		feed, err := Build(context.Background(), d, Options{Now: now, TZ: tz})
		if err != nil {
			t.Fatal(err)
		}
		got := waitGroups(feed)["o1"]
		want := waitGroup{0, api.GroupToday}
		if tz == "Asia/Tokyo" {
			want.group = api.GroupEarlier // the card is 23:00 on the 16th there, now the 17th
		}
		if got != want {
			t.Errorf("TZ %q: o1 waiting %d group %q, want %d %q", tz, got.waiting, got.group, want.waiting, want.group)
		}
	}
}

// TestFeed_PlaceholderBriefTodayAcrossAMidnightDSTJump: in America/Santiago
// 2026-09-06 has no 00:00 (clocks go to 01:00), so today's placeholder
// Morning brief is stamped at the day's first instant, 01:00 -03, and groups
// today, not at 23:00 -04 the day before.
func TestFeed_PlaceholderBriefTodayAcrossAMidnightDSTJump(t *testing.T) {
	if _, err := time.LoadLocation("America/Santiago"); err != nil {
		t.Skipf("no zone data: %v", err)
	}
	d := seeded(t, []string{"INSERT INTO email_accounts (id, provider, email_address) VALUES (1, 'imap', 'owner@example.com')"})
	now := time.Date(2026, 9, 6, 15, 0, 0, 0, time.UTC) // 12:00 -03 in Santiago
	feed, err := Build(context.Background(), d, Options{Now: now, TZ: "America/Santiago"})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range feed.Cards {
		if c.ID == BriefCardID("2026-09-06") {
			if c.Stamp != "2026-09-06T04:00:00Z" || c.Group != api.GroupToday {
				t.Fatalf("placeholder brief stamp %s group %q, want 2026-09-06T04:00:00Z today", c.Stamp, c.Group)
			}
			return
		}
	}
	t.Fatalf("no placeholder brief for 2026-09-06 in %v", waitGroups(feed))
}

// approvalGroupSeed: two `mcp --targets` connections (conn-a with three
// open proposals, one of them failed, and a settled one; conn-b with one),
// a proposal of another context, and two rows that only claim conn-a's
// context (a main-surface one, one of another tool).
var approvalGroupSeed = []string{
	`INSERT INTO agent_actions (id, tool, args_json, reason, status, surface, context_type, context_id, created_at) VALUES
		(1, 'update_personal_target', '{"target_id":12,"client":"Claude Code"}', 'r', 'pending', 'targets', 'mcp_targets', 'conn-a', '2026-11-16T08:00:00Z'),
		(2, 'update_personal_target', '{"target_id":13,"client":"Claude Code"}', 'r', 'pending', 'targets', 'mcp_targets', 'conn-a', '2026-11-16T08:01:00Z'),
		(3, 'delete_personal_target', '{"target_id":14,"client":"Claude Code"}', 'r', 'failed', 'targets', 'mcp_targets', 'conn-a', '2026-11-16T08:02:00Z'),
		(4, 'update_personal_target', '{"target_id":15,"client":"Claude Code"}', 'r', 'approved', 'targets', 'mcp_targets', 'conn-a', '2026-11-16T08:03:00Z'),
		(5, 'update_personal_target', '{"target_id":16,"client":"Codex"}', 'r', 'pending', 'targets', 'mcp_targets', 'conn-b', '2026-11-16T08:04:00Z'),
		(6, 'update_personal_target', '{"target_id":17}', 'r', 'pending', 'targets', 'mcp_targets', 'conn-c', '2026-11-16T08:05:00Z'),
		(7, 'create_target', '{"text":"Fix"}', 'r', 'pending', '', '', '', '2026-11-16T08:06:00Z'),
		(8, 'update_personal_target', '{"target_id":18,"client":"Claude Code"}', 'r', 'pending', 'main', 'mcp_targets', 'conn-a', '2026-11-16T08:07:00Z'),
		(9, 'create_target', '{"text":"Fix","client":"Claude Code"}', 'r', 'pending', 'targets', 'mcp_targets', 'conn-a', '2026-11-16T08:08:00Z')`,
}

// TestFeed_ApprovalGroupIsOneAgentsOpenProposals (personal target
// hierarchy, Approve all): every open proposal of an `mcp --targets`
// connection carries its group — the connection id as the key, the
// client's name for the header — so two connections are two groups; a
// settled row and a row of any other context carry none.
func TestFeed_ApprovalGroupIsOneAgentsOpenProposals(t *testing.T) {
	feed, err := Build(context.Background(), seeded(t, approvalGroupSeed), Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*api.ApprovalGroup{}
	for _, c := range feed.Cards {
		got[c.ID] = c.ApprovalGroup
	}
	a := &api.ApprovalGroup{Key: "conn-a", Client: "Claude Code"}
	for id, want := range map[string]*api.ApprovalGroup{
		"a1": a, "a2": a, "a3": a,
		"a4": nil,
		"a5": {Key: "conn-b", Client: "Codex"},
		"a6": {Key: "conn-c", Client: ""},
		"a7": nil,
		// AGENT-08: another surface or another tool under conn-a's
		// context is no group's row.
		"a8": nil, "a9": nil,
	} {
		g, ok := got[id]
		if !ok {
			t.Errorf("no card %s", id)
			continue
		}
		switch {
		case want == nil && g != nil:
			t.Errorf("%s: group %+v, want none", id, *g)
		case want != nil && (g == nil || *g != *want):
			t.Errorf("%s: group %+v, want %+v", id, g, *want)
		}
	}
	counts := map[string]int{}
	for _, c := range feed.Cards {
		if c.ApprovalGroup != nil {
			counts[c.ApprovalGroup.Key]++
		}
	}
	if !slices.Equal([]int{counts["conn-a"], counts["conn-b"]}, []int{3, 1}) {
		t.Errorf("group sizes %v, want conn-a 3, conn-b 1", counts)
	}
}

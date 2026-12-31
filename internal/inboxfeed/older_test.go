package inboxfeed

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/freshstart"
	"watchtower/internal/tools"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

// clearedAt is the moment of the fresh start (T) in these tests: today,
// 09:00:00 of testNow's day.
var clearedAt = time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)

// clearedSeed is the setup row as the clearing leaves it.
func clearedSeed() string {
	return fmt.Sprintf(`UPDATE inbox_setup SET fresh_start = 'done', fresh_start_at = %d WHERE id = 1`, clearedAt.Unix())
}

// itemStates is a card's rows as "id", with "+" unread, "s" stopped and
// "o" older.
func itemStates(c api.Card) string {
	var out []string
	for _, it := range c.Legacy.Items {
		s := fmt.Sprint(it.ID)
		if it.Unread {
			s += "+"
		}
		if it.Stopped {
			s += "s"
		}
		if it.Older {
			s += "o"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func rootCount(feed api.Feed) int {
	for _, f := range feed.Folders {
		if f.Kind == api.FolderRoot {
			return f.Count
		}
	}
	return -1
}

// Old is "nothing new since T": a found track by its last update, a custom
// watch by its creation and its newest event, an idea by its last update; the
// second of T is new. Old rows are last, unmarked and in no count.
func TestFeed_OlderTracksAndIdeas(t *testing.T) {
	const before, at, after = "2026-11-16T08:59:59Z", "2026-11-16T09:00:00Z", "2026-11-16T09:30:00Z"
	found := func(id int, updated string) string {
		return fmt.Sprintf(`INSERT INTO tracks (id, text, created_at, updated_at) VALUES (%d, 'T', '2026-11-01T08:00:00Z', '%s')`, id, updated)
	}
	custom := func(id int, created, updated string) string {
		return fmt.Sprintf(`INSERT INTO tracks (id, text, origin, created_at, updated_at) VALUES (%d, 'T', 'custom', '%s', '%s')`, id, created, updated)
	}
	event := func(track int, created string) string {
		return fmt.Sprintf(`INSERT INTO track_events (track_id, summary, created_at) VALUES (%d, 'moved', '%s')`, track, created)
	}
	idea := func(id int, status, updated string) string {
		return fmt.Sprintf(`INSERT INTO ideas (id, kind, title, status, updated_at) VALUES (%d, 'idea', 'I', '%s', '%s')`, id, status, updated)
	}
	seed := []string{
		found(1, before), found(2, at), found(3, after),
		"INSERT INTO tracks (id, text, dismissed_at, updated_at) VALUES (4, 'T', '2026-11-10T09:00:00Z', '2026-11-10T08:00:00Z')",
		custom(5, "2026-11-01T08:00:00Z", "2026-11-16T11:00:00Z"), event(5, before), // scanned after T, no news
		custom(6, "2026-11-01T08:00:00Z", "2026-11-16T11:30:00Z"), event(6, at),
		custom(7, "2026-11-16T10:00:00Z", "2026-11-16T10:00:00Z"),
		idea(1, "proposed", before), idea(2, "proposed", at), idea(3, "active", before), idea(4, "active", after),
		"INSERT INTO ideas (id, kind, title, status, chat_born, updated_at) VALUES (5, 'decision', 'D', 'proposed', 1, '2026-11-10T08:00:00Z')",
	}
	cleared := append(append([]string{}, seed...), clearedSeed())

	feed := buildFeed(t, cleared, Options{})
	tracks, ideas := cardByID(t, feed, TracksCardID), cardByID(t, feed, IdeasCardID)
	if got, want := itemStates(tracks), "7+ 3+ 2+ 6+ 4+s 1o 5o"; got != want {
		t.Errorf("tracks %q, want %q", got, want)
	}
	if tracks.Preview != "4 unread" || !tracks.Unread {
		t.Errorf("tracks count %q unread %v", tracks.Preview, tracks.Unread)
	}
	// An old watch is stamped by its last news, not by the scan that found
	// none, and shows no "N new".
	for _, it := range tracks.Legacy.Items {
		if it.ID == 5 && (it.Stamp != before || it.Preview != "") {
			t.Errorf("old watch %+v", it)
		}
	}
	if got, want := itemStates(ideas), "2+ 4 1o 3o 5o"; got != want {
		t.Errorf("ideas %q, want %q", got, want)
	}
	if ideas.Preview != "1 to judge" || !ideas.Unread {
		t.Errorf("ideas count %q unread %v", ideas.Preview, ideas.Unread)
	}
	if n := rootCount(feed); n != 1 {
		t.Errorf("root count %d, want 1 (the one new idea to judge)", n)
	}

	// The always-on host can have the clearing before its setup row: the
	// marker says when.
	marked := buildFeed(t, append(append([]string{}, seed...), fmt.Sprintf(
		`INSERT INTO inbox_fresh_seen (source, account_id, kind, ref, version) VALUES ('google', 0, 'cleared', 'inbox', '%d')`, clearedAt.Unix())), Options{})
	if got, want := itemStates(cardByID(t, marked, TracksCardID)), itemStates(tracks); got != want {
		t.Errorf("tracks by the marker %q, want %q", got, want)
	}

	never := buildFeed(t, seed, Options{})
	if got := itemStates(cardByID(t, never, TracksCardID)) + itemStates(cardByID(t, never, IdeasCardID)); strings.Contains(got, "o") {
		t.Errorf("older rows without a clearing: %q", got)
	}
	if n := rootCount(never); n != 3 {
		t.Errorf("root count without a clearing %d, want 3", n)
	}

	// Something new brings a row back.
	back := buildFeed(t, append(cleared, event(5, "2026-11-16T11:45:00Z"),
		`UPDATE tracks SET updated_at = '2026-11-16T11:40:00Z' WHERE id = 1`,
		`UPDATE ideas SET status = 'active', updated_at = '2026-11-16T11:40:00Z' WHERE id = 1`), Options{})
	if got, want := itemStates(cardByID(t, back, TracksCardID)), "5+ 1+ 7+ 3+ 2+ 6+ 4+s"; got != want {
		t.Errorf("tracks after news %q, want %q", got, want)
	}
	if got, want := itemStates(cardByID(t, back, IdeasCardID)), "2+ 1 4 3o 5o"; got != want {
		t.Errorf("ideas after a verdict %q, want %q", got, want)
	}
}

// What was found and folded into a watch writes no event: a digest of the
// watch created at T or later is its news. A missing digest or a list that
// does not read adds none, and a found track's digests are not asked.
func TestFeed_FoldedDigestIsNews(t *testing.T) {
	const before, at, after = "2026-11-16T08:59:59Z", "2026-11-16T09:00:00Z", "2026-11-16T09:30:00Z"
	digest := func(id int, created string) string {
		return fmt.Sprintf(`INSERT INTO digests (id, channel_id, period_from, period_to, type, summary, created_at)
			VALUES (%d, 'C1', %d, %d, 'channel', 's', '%s')`, id, id, id+1, created)
	}
	watch := func(id int, origin, digests, updated string) string {
		return fmt.Sprintf(`INSERT INTO tracks (id, text, origin, related_digest_ids, has_updates, read_at, created_at, updated_at)
			VALUES (%d, 'T', '%s', '%s', 1, '2026-11-02T08:00:00Z', '2026-11-01T08:00:00Z', '%s')`, id, origin, digests, updated)
	}
	const scanned = "2026-11-16T11:00:00Z"
	seed := []string{
		digest(1, before), digest(2, at), digest(3, after),
		watch(1, "custom", "[1,3]", scanned),
		watch(2, "custom", "[2]", scanned),
		watch(3, "custom", "[1]", scanned), // folded before T, scanned after it
		watch(4, "custom", "[99]", scanned),
		watch(5, "custom", "not json", scanned),
		watch(6, "auto", "[3]", before),
	}
	c := cardByID(t, buildFeed(t, append(append([]string{}, seed...), clearedSeed()), Options{}), TracksCardID)
	if got, want := itemStates(c), "1+ 2+ 3o 6o 4o 5o"; got != want {
		t.Errorf("tracks %q, want %q", got, want)
	}
	if c.Preview != "2 unread" || !c.Unread || c.Stamp != after {
		t.Errorf("card %q unread %v stamp %s", c.Preview, c.Unread, c.Stamp)
	}
	stamps := map[int64]string{1: after, 2: at, 3: before, 4: "2026-11-01T08:00:00Z"}
	for _, it := range c.Legacy.Items {
		if want, ok := stamps[it.ID]; ok && it.Stamp != want {
			t.Errorf("watch %d at %s, want its last news %s", it.ID, it.Stamp, want)
		}
	}
	for _, it := range cardByID(t, buildFeed(t, seed, Options{}), TracksCardID).Legacy.Items {
		if it.Older || (it.ID <= 5 && it.Stamp != scanned) {
			t.Errorf("without a clearing: %+v", it)
		}
	}
}

// A card with only old rows (and stopped tracks) stays, among the earlier
// ones, with no count, also when its last news came earlier on the day of the
// clearing.
func TestFeed_OnlyOlderRowsIsEarlier(t *testing.T) {
	feed := buildFeed(t, []string{
		"INSERT INTO tracks (id, text, updated_at) VALUES (1, 'T', '2026-11-16T08:00:00Z')",
		"INSERT INTO tracks (id, text, dismissed_at, updated_at) VALUES (2, 'T', '2026-11-16T10:00:00Z', '2026-11-16T10:00:00Z')",
		"INSERT INTO ideas (id, kind, title, status, updated_at) VALUES (1, 'idea', 'I', 'proposed', '2026-11-16T08:00:00Z')",
		clearedSeed(),
	}, Options{})
	for _, id := range []string{TracksCardID, IdeasCardID} {
		if c := cardByID(t, feed, id); c.Group != api.GroupEarlier || c.Preview != "" || c.Unread {
			t.Errorf("%s: group %s preview %q unread %v", id, c.Group, c.Preview, c.Unread)
		}
	}
	if n := rootCount(feed); n != 0 {
		t.Errorf("root count %d, want 0", n)
	}
}

// Day plans have no other screen: the clearing hides none.
func TestFeed_DayPlansStayAfterT(t *testing.T) {
	feed := buildFeed(t, []string{
		"INSERT INTO day_plans (id, user_id, plan_date, generated_at) VALUES (1, 'U1', '2026-11-16', '2026-11-16T07:00:00Z')",
		"INSERT INTO day_plan_items (day_plan_id, kind, source_type, title) VALUES (1, 'backlog', 'manual', 'Write the page')",
		"INSERT INTO day_plans (id, user_id, plan_date, generated_at) VALUES (2, 'U1', '2026-11-14', '2026-11-14T07:00:00Z')",
		clearedSeed(),
	}, Options{})
	c := cardByID(t, feed, BriefCardID("2026-11-16"))
	if len(c.Legacy.Items) != 1 || c.Legacy.Items[0].Older {
		t.Errorf("today's plan %+v", c.Legacy.Items)
	}
	if h := c.Legacy.History; len(h) != 1 || h[0].Date != "2026-11-14" {
		t.Errorf("history %+v", h)
	}
}

// Without a clearing no case of the shared fixture has an older row, so the
// field is never written: the feeds are what they were
// (TestInboxFeedCases compares them).
func TestFeed_NoClearingNothingIsOlder(t *testing.T) {
	for _, c := range loadCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			d := seeded(t, c.Seed)
			var at int64
			if err := d.QueryRow(`SELECT fresh_start_at FROM inbox_setup WHERE id = 1`).Scan(&at); err != nil {
				t.Fatal(err)
			}
			if at != 0 {
				t.Skip("the case was cleared")
			}
			for _, card := range buildCase(t, d, c, c.Opts).Cards {
				if card.Legacy == nil {
					continue
				}
				if b, _ := json.Marshal(card.Legacy.Items); strings.Contains(string(b), `"older"`) {
					t.Errorf("%s has an older row: %s", card.ID, b)
				}
			}
		})
	}
}

// INBOX-11: an approval outlives the clearing, which deletes its card and the
// message it was made from: its native card is drawn and counted, and it can
// be approved, edited and dismissed.
func TestInbox11_ApprovalsStayOnScreen(t *testing.T) {
	rig := func(t *testing.T) (*db.DB, *tower.Tower) {
		t.Helper()
		d := seeded(t, []string{
			`INSERT INTO agent_actions (id, tool, args_json, reason, status, context_type, context_id, created_at)
				VALUES (1, 'send_slack_message', '` + pendingArgs + `', 'r', 'pending', 'inbox_item', '42', '2026-11-16T08:00:00Z')`,
			`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, created_at)
				VALUES (42, 'C1', '1.0', 'U2', 'mention', '2026-11-16T07:59:00Z')`,
			seedApprovalsBuiltin, seedApprovalsRun, approvalCardSeed(100, "action:1", "2026-11-16T08:01:00Z"),
			`UPDATE inbox_setup SET fresh_start = 'pending' WHERE id = 1`,
		})
		left := func() (n int) {
			t.Helper()
			if err := d.QueryRow(`SELECT (SELECT COUNT(*) FROM inbox_items) + (SELECT COUNT(*) FROM automation_outputs)`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		before, err := Build(context.Background(), d, Options{Now: actNow})
		if err != nil {
			t.Fatal(err)
		}
		if got := picks(before); left() != 2 || len(got) != 1 || !got["r"] {
			t.Fatalf("control: before the clearing the recipe's card stands for it, got %v", got)
		}
		done, err := freshstart.Run(context.Background(), d, freshstart.Options{Now: func() time.Time { return clearedAt }})
		if err != nil || !done || left() != 0 {
			t.Fatalf("clearing: done %v err %v, %d rows left", done, err, left())
		}
		reg := tools.New(d)
		if err := reg.Register(fakeTool(t, "send_slack_message", nil, nil)); err != nil {
			t.Fatal(err)
		}
		feed, err := Build(context.Background(), d, Options{Now: actNow})
		if err != nil {
			t.Fatal(err)
		}
		if c := cardByID(t, feed, "a1"); c.CardKind != api.CardApprovalNative || c.Approval == nil {
			t.Fatalf("no native card: %+v", c)
		}
		for _, f := range feed.Folders {
			if f.Kind == api.FolderApprovals && f.Count != 1 {
				t.Errorf("the approvals folder counts %d, want 1", f.Count)
			}
		}
		if got := picks(feed); len(got) != 1 {
			t.Errorf("approvals drawn %v, want the one", got)
		}
		return d, actTower(d, actNow, ActDeps{Registry: reg})
	}
	sha := tools.ArgsSHA256(pendingArgs)
	t.Run("approve", func(t *testing.T) {
		_, tw := rig(t)
		if r := actResult(t, callAct(t, tw, approveParams(t, sha), socket)); r.Status != "applied" {
			t.Errorf("result %+v", r)
		}
	})
	t.Run("edit", func(t *testing.T) {
		d, tw := rig(t)
		r := actResult(t, callAct(t, tw, actParams(t, "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalApprove,
			ArgsSHA256: sha, Patch: json.RawMessage(`{"text":"edited","reason":"r"}`)}), socket))
		row, err := d.GetAgentAction(1)
		if err != nil || r.Status != "applied" || row.ArgsJSON != `{"text":"edited","reason":"r"}` {
			t.Errorf("result %+v row %+v err %v", r, row, err)
		}
	})
	t.Run("dismiss", func(t *testing.T) {
		d, tw := rig(t)
		actResult(t, callAct(t, tw, actParams(t, "a1", api.ActApproval, api.ActParams{ApprovalVerb: api.ApprovalReject}), socket))
		if s := actionStatusOf(t, d, 1); s != "rejected" {
			t.Errorf("row %s, want rejected", s)
		}
	})
}

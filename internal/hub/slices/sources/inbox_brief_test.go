package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"watchtower/internal/automations/blocks"
	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/inboxfeed"
	"watchtower/internal/tower/api"
)

// seedBriefDays writes one briefing for each of the n dates ending at last,
// newest first.
func seedBriefDays(t *testing.T, d *db.DB, last time.Time, n int) {
	t.Helper()
	for i := range n {
		date := last.AddDate(0, 0, -i).Format("2006-01-02")
		exec(t, d, `INSERT INTO briefings (user_id, date, created_at) VALUES ('U1', ?, ?)`, date, date+"T06:00:00Z")
	}
}

// dbFeed builds inbox.feed straight from d.
func dbFeed(d *db.DB) InboxFeed {
	return func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) { return inboxfeed.Build(ctx, d, o) }
}

// briefDayIDs runs one cycle (the three kinds in the publisher's order) and
// returns the inbox_brief_day ids, sorted newest first.
func briefDayIDs(t *testing.T, srcs []hubslices.Source) []string {
	t.Helper()
	checkInboxSources(t, srcs)
	kindItems(t, srcs[0])
	kindItems(t, srcs[1])
	var ids []string
	for id := range kindItems(t, srcs[2]) {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	slices.Reverse(ids)
	return ids
}

func dates(last time.Time, n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = last.AddDate(0, 0, -i).Format("2006-01-02")
	}
	return out
}

// TestInboxSource_BriefDaysLastSevenOnly (C7): today plus nine past days of
// briefings publish exactly the seven newest past dates (today's is the root
// card's, never duplicated); a day later, with its briefing, the oldest date
// leaves and the new past day arrives.
func TestInboxSource_BriefDaysLastSevenOnly(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 10)
	srcs := InboxSource(dbFeed(d), func() time.Time { return now })

	want := dates(now.AddDate(0, 0, -1), PhoneBriefDays)
	if got := briefDayIDs(t, srcs); PhoneBriefDays != 7 || strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("brief days %v, want %v", got, want)
	}
	days := kindItems(t, srcs[2])
	for _, date := range want {
		var c api.Card
		if err := json.Unmarshal(days[date], &c); err != nil {
			t.Fatal(err)
		}
		if c.ID != inboxfeed.BriefCardID(date) || c.Legacy == nil || c.Legacy.Kind != api.LegacyMorningBrief ||
			len(c.Legacy.History) != 0 || c.Blocks == "" || c.Waiting != 0 {
			t.Fatalf("brief day %s: %+v", date, c)
		}
	}

	now = now.AddDate(0, 0, 1)
	seedBriefDays(t, d, now, 1)
	want = dates(now.AddDate(0, 0, -1), PhoneBriefDays)
	if got := briefDayIDs(t, srcs); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("a day later brief days %v, want %v", got, want)
	}
}

// TestInboxSource_BriefCardsCarryWaitingGroupHistory: today's root brief
// card goes out in the today group, waiting on nobody, with at most 30
// History days.
func TestInboxSource_BriefCardsCarryWaitingGroupHistory(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 40)
	_, cards := inboxItems(t, InboxSource(dbFeed(d), func() time.Time { return now }))
	var c api.Card
	if err := json.Unmarshal(cards["brief-2026-11-16"], &c); err != nil {
		t.Fatalf("today's brief card %s: %v", cards["brief-2026-11-16"], err)
	}
	if c.Group != api.GroupToday || c.Waiting != 0 || c.Legacy == nil || len(c.Legacy.History) == 0 ||
		len(c.Legacy.History) > 30 || !c.Legacy.HistoryMore {
		t.Fatalf("today's brief card group %q waiting %d legacy %+v", c.Group, c.Waiting, c.Legacy)
	}
}

// TestInboxSource_BriefDaysFollowTheRootCard: the records follow the root
// brief card the tower lists. With no root brief card (no day left) the
// kind is empty, so the publisher deletes the records out; fewer than seven
// past days publish what there is. The brief's switches off, the tower
// still lists the days it has (the Mac shows them too), and so do the
// records.
func TestInboxSource_BriefDaysFollowTheRootCard(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	srcs := InboxSource(dbFeed(d), func() time.Time { return now })
	if got := briefDayIDs(t, srcs); len(got) != 0 {
		t.Fatalf("no brief: %v", got)
	}
	seedBriefDays(t, d, now, 3)
	if got := briefDayIDs(t, srcs); strings.Join(got, ",") != "2026-11-15,2026-11-14" {
		t.Fatalf("three days: %v", got)
	}
	off := func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
		o.DisabledFeatures = []string{"briefing", "day-plan"}
		return inboxfeed.Build(ctx, d, o)
	}
	if got := briefDayIDs(t, InboxSource(off, func() time.Time { return now })); strings.Join(got, ",") != "2026-11-15,2026-11-14" {
		t.Fatalf("brief off with days kept: %v", got)
	}
	exec(t, d, `DELETE FROM briefings`)
	if got := briefDayIDs(t, srcs); len(got) != 0 {
		t.Fatalf("every day gone: %v", got)
	}
}

// TestInboxSource_ADayBuildFailureKeepsTheBriefDays: one day's build failing
// fails the inbox_brief_day kind whole (the publisher keeps every last record:
// no partial set deletes a day), while the folder and card kinds of that
// cycle publish; the next cycle publishes all seven again.
func TestInboxSource_ADayBuildFailureKeepsTheBriefDays(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 10)
	fail := "2026-11-12"
	build := func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
		if o.Day != "" && o.Day == fail {
			return api.Feed{}, errors.New("database is locked")
		}
		return inboxfeed.Build(ctx, d, o)
	}
	srcs := InboxSource(build, func() time.Time { return now })
	folders, cards := inboxItems(t, srcs)
	if len(folders) == 0 || cards["brief-2026-11-16"] == nil {
		t.Fatalf("the other kinds: %d folders, %d cards", len(folders), len(cards))
	}
	if items, err := srcs[2].Items(context.Background()); err == nil {
		t.Fatalf("a failed day build answered %d items", len(items))
	}
	fail = ""
	if got := briefDayIDs(t, srcs); len(got) != PhoneBriefDays {
		t.Fatalf("after recovery %v", got)
	}
}

// TestInboxSource_BriefDaysAskThroughTheFeed: each day is inbox.feed's Day
// request narrowed to the brief card's folder, clipped, without the Mac-only
// card, at the root build's moment (for a builder that reads Now; the
// tower's own clock otherwise); one root build serves the cycle's three
// kinds, and the next cycle with the same key builds no day.
func TestInboxSource_BriefDaysAskThroughTheFeed(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 10)
	var asked []inboxfeed.Options
	build := func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
		asked = append(asked, o)
		return inboxfeed.Build(ctx, d, o)
	}
	srcs := InboxSource(build, func() time.Time { return now })
	briefDayIDs(t, srcs)
	if len(asked) != 1+PhoneBriefDays {
		t.Fatalf("%d builds, want one root and %d days", len(asked), PhoneBriefDays)
	}
	if asked[0].Day != "" {
		t.Fatalf("root build %+v", asked[0])
	}
	for i, o := range asked[1:] {
		if o.Day != dates(now.AddDate(0, 0, -1), PhoneBriefDays)[i] || o.Folder == nil || *o.Folder != 1 ||
			!o.Clip || !o.OmitMacOnly || o.Limit != 0 || !o.Now.Equal(now) {
			t.Fatalf("day build %d: %+v", i, o)
		}
	}
	asked = nil
	if got := briefDayIDs(t, srcs); len(got) != PhoneBriefDays || len(asked) != 1 || asked[0].Day != "" {
		t.Fatalf("second cycle: %d records, builds %+v", len(got), asked)
	}
}

// dayBuildCounter is a builder over d that counts the Day builds and fails
// those of the date fail names.
type dayBuildCounter struct {
	d    *db.DB
	days int
	fail string
}

func (b *dayBuildCounter) build(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
	if o.Day != "" {
		b.days++
		if o.Day == b.fail {
			return api.Feed{}, errors.New("database is locked")
		}
	}
	return inboxfeed.Build(ctx, b.d, o)
}

// TestInboxSource_BriefDaysRememberedWhileTheKeyHolds: the minute's full
// diff with nothing changed builds no day; a day's read flag flipping, the
// memo passing briefDaysMaxAge, a failed build and the date changing at
// midnight each build the seven again.
func TestInboxSource_BriefDaysRememberedWhileTheKeyHolds(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 10)
	b := &dayBuildCounter{d: d}
	srcs := InboxSource(b.build, func() time.Time { return now })
	cycle := func(wantDays int, why string) {
		t.Helper()
		b.days = 0
		if got := briefDayIDs(t, srcs); len(got) != PhoneBriefDays {
			t.Fatalf("%s: records %v", why, got)
		}
		if b.days != wantDays {
			t.Fatalf("%s: %d day builds, want %d", why, b.days, wantDays)
		}
	}
	cycle(PhoneBriefDays, "first cycle")
	now = now.Add(time.Minute)
	cycle(0, "same key a minute later")

	exec(t, d, `UPDATE briefings SET read_at = '2026-11-16T12:01:00Z' WHERE date = '2026-11-13'`)
	cycle(PhoneBriefDays, "a read flag flipped")
	now = now.Add(briefDaysMaxAge - 2*time.Minute)
	cycle(0, "younger than the max age")
	now = now.Add(2 * time.Minute)
	cycle(PhoneBriefDays, "past the max age")

	// A rebuild (another day read) that fails is not remembered: the next
	// cycle, with the same key, builds again.
	exec(t, d, `UPDATE briefings SET read_at = '2026-11-16T12:12:00Z' WHERE date = '2026-11-11'`)
	b.fail = "2026-11-12"
	if _, err := srcs[2].Items(context.Background()); err == nil {
		t.Fatal("a failed day build answered")
	}
	b.fail = ""
	cycle(PhoneBriefDays, "after a failed build")
	cycle(0, "after the retry")

	// Midnight with no write and no new root: the newest day stays the root
	// card (no owner known, no placeholder), its History unchanged. Warmed
	// at 23:55 and crossed 5.5 minutes later, inside briefDaysMaxAge: the
	// date alone moves the key.
	now = time.Date(2026, 11, 16, 23, 55, 0, 0, time.UTC)
	cycle(PhoneBriefDays, "warming before midnight")
	now = now.Add(2 * time.Minute)
	cycle(0, "still before midnight")
	now = time.Date(2026, 11, 17, 0, 0, 30, 0, time.UTC)
	cycle(PhoneBriefDays, "midnight")
}

// nudgedOf is srcs[i] as the publisher's NudgedSource.
func nudgedOf(t *testing.T, s hubslices.Source) hubslices.NudgedSource {
	t.Helper()
	n, ok := s.(hubslices.NudgedSource)
	if !ok {
		t.Fatalf("%s is not told of its nudges", s.Kind())
	}
	return n
}

// TestInboxSource_ANudgeForgetsTheBriefDays: a write to a past day that
// moves no History row (its attention text: the key holds) is served stale
// by the memo to a full diff, but a hard nudge (an applied inbox_act's), on
// any Inbox kind, makes the next cycle build the seven again and publish the
// new payload.
func TestInboxSource_ANudgeForgetsTheBriefDays(t *testing.T) {
	for i, kind := range []string{"inbox_folder", "inbox_card", "inbox_brief_day"} {
		t.Run(kind, func(t *testing.T) {
			d := db.OpenTestDB(t)
			now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
			seedBriefDays(t, d, now, 10)
			exec(t, d, `UPDATE briefings SET read_at = '2026-11-16T07:00:00Z',
				attention = '[{"text":"Old","reason":"r","priority":"medium"}]' WHERE date = '2026-11-13'`)
			b := &dayBuildCounter{d: d}
			srcs := InboxSource(b.build, func() time.Time { return now })
			briefDayIDs(t, srcs)
			exec(t, d, `UPDATE briefings SET attention = '[{"text":"New","reason":"r","priority":"medium"}]' WHERE date = '2026-11-13'`)
			b.days = 0
			briefDayIDs(t, srcs)
			if day := kindItems(t, srcs[2])["2026-11-13"]; b.days != 0 || !strings.Contains(string(day), "Old") {
				t.Fatalf("without a nudge: %d day builds, %s", b.days, day)
			}
			nudgedOf(t, srcs[i]).Nudged(true)
			b.days = 0
			briefDayIDs(t, srcs)
			if b.days != PhoneBriefDays {
				t.Fatalf("after the nudge %d day builds", b.days)
			}
			if day := kindItems(t, srcs[2])["2026-11-13"]; !strings.Contains(string(day), "New") {
				t.Fatalf("after the nudge the day is %s", day)
			}
		})
	}
}

// TestInboxSource_ANudgeDuringABuildVoidsIt: an action applied while the
// seven are being built (its hard nudge mid-build) is not lost: that build's
// items go out, but are not served again, so the next cycle builds again.
func TestInboxSource_ANudgeDuringABuildVoidsIt(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 10)
	var srcs []hubslices.Source
	days, nudgeOn := 0, "2026-11-12"
	build := func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
		if o.Day != "" {
			days++
			if o.Day == nudgeOn {
				nudgedOf(t, srcs[1]).Nudged(true) // the publisher's hard nudge, from another goroutine in the hub
			}
		}
		return inboxfeed.Build(ctx, d, o)
	}
	srcs = InboxSource(build, func() time.Time { return now })
	if got := briefDayIDs(t, srcs); len(got) != PhoneBriefDays || days != PhoneBriefDays {
		t.Fatalf("first cycle: %v, %d day builds", got, days)
	}
	nudgeOn, days = "", 0
	briefDayIDs(t, srcs)
	if days != PhoneBriefDays {
		t.Fatalf("after a nudge mid-build %d day builds, want %d", days, PhoneBriefDays)
	}
	days = 0
	briefDayIDs(t, srcs)
	if days != 0 {
		t.Fatalf("a clean build was not remembered: %d day builds", days)
	}
}

// TestInboxSource_AnIncompleteBuildIsNotRemembered: a day gone between the
// root read and its Day build is left out of the cycle's items, and that
// short result is not remembered: the next cycle builds the seven again.
func TestInboxSource_AnIncompleteBuildIsNotRemembered(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 10)
	days, drop := 0, "2026-11-12"
	build := func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
		if o.Day != "" {
			days++
		}
		feed, err := inboxfeed.Build(ctx, d, o)
		if o.Day != "" && o.Day == drop {
			feed.Cards = nil // the day's card is gone from this read
		}
		return feed, err
	}
	srcs := InboxSource(build, func() time.Time { return now })
	if got := briefDayIDs(t, srcs); len(got) != PhoneBriefDays-1 || slices.Contains(got, drop) {
		t.Fatalf("short cycle: %v", got)
	}
	drop, days = "", 0
	if got := briefDayIDs(t, srcs); len(got) != PhoneBriefDays || days != PhoneBriefDays {
		t.Fatalf("next cycle: %v, %d day builds", got, days)
	}
}

// TestInboxSource_BriefDaysRebuiltAfterRestart: a new source (the hub
// restarted) rebuilds the same records from the feed: nothing lives in the
// source between runs.
func TestInboxSource_BriefDaysRebuiltAfterRestart(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 10)
	clock := func() time.Time { return now }
	first := InboxSource(dbFeed(d), clock)
	briefDayIDs(t, first)
	before := kindItems(t, first[2])
	restarted := InboxSource(dbFeed(d), clock)
	briefDayIDs(t, restarted)
	after := kindItems(t, restarted[2])
	if len(before) != PhoneBriefDays || len(after) != len(before) {
		t.Fatalf("%d records, then %d", len(before), len(after))
	}
	for id, p := range before {
		if string(after[id]) != string(p) {
			t.Errorf("%s changed across a restart", id)
		}
	}
}

// TestInboxSource_MidnightMovesTheDayWithoutAWrite (C8): the day window and
// a card's group move at local midnight with no write; the sources read the
// clock at each build, and the publisher's FullDiffEvery pass
// (TestFullDiffEvery60sCatchesClockValues) reads them within a minute.
func TestInboxSource_MidnightMovesTheDayWithoutAWrite(t *testing.T) {
	d := db.OpenTestDB(t)
	exec(t, d, `INSERT INTO email_accounts (id, provider, email_address) VALUES (1, 'imap', 'owner@example.com')`)
	exec(t, d, `INSERT INTO automations (id, slug, scope, path, name) VALUES (1, 'a', 'personal', '/recipes/a.md', 'A')`)
	exec(t, d, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')`)
	exec(t, d, `INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, created_at)
		VALUES (1, 1, 1, 'inbox', 'One', 'B', '2026-11-16T10:00:00Z')`)
	now := time.Date(2026, 11, 16, 23, 59, 30, 0, time.UTC)
	seedBriefDays(t, d, now, 10)
	srcs := InboxSource(dbFeed(d), func() time.Time { return now })
	group := func() api.CardGroup {
		var c api.Card
		_, cards := inboxItems(t, srcs)
		if err := json.Unmarshal(cards["o1"], &c); err != nil {
			t.Fatalf("card o1 %s: %v", cards["o1"], err)
		}
		return c.Group
	}
	if g := group(); g != api.GroupToday {
		t.Fatalf("before midnight the card is in %q", g)
	}
	want := dates(time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), PhoneBriefDays)
	if got := briefDayIDs(t, srcs); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("before midnight brief days %v, want %v", got, want)
	}

	now = now.Add(time.Minute) // 2026-11-17 00:00:30, nothing written
	if g := group(); g != api.GroupEarlier {
		t.Fatalf("after midnight the card is in %q", g)
	}
	want = dates(time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), PhoneBriefDays)
	if got := briefDayIDs(t, srcs); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("after midnight brief days %v, want %v", got, want)
	}
}

// TestInboxSource_FolderMoreWaitingSumsItsGroups (C6): a folder's record
// carries the Waiting rows of every More entry it has (the earlier fold's
// and Limit's), summed; a folder with none leaves the key out.
func TestInboxSource_FolderMoreWaitingSumsItsGroups(t *testing.T) {
	build := func(context.Context, inboxfeed.Options) (api.Feed, error) {
		return api.Feed{V: 1, Folders: []api.Folder{{ID: 1, Kind: api.FolderRoot}, {ID: 2}},
			More: []api.FolderMore{
				{FolderID: 1, Count: 4, Waiting: 1, Group: "earlier"},
				{FolderID: 2, Count: 1},
				{FolderID: 1, Count: 3, Waiting: 3},
			}}, nil
	}
	folders, _ := inboxItems(t, InboxSource(build, nil))
	var rec struct {
		More        int  `json:"more"`
		MoreWaiting *int `json:"more_waiting"`
	}
	if err := json.Unmarshal(folders["1"], &rec); err != nil || rec.MoreWaiting == nil || *rec.MoreWaiting != 4 || rec.More != 7 {
		t.Fatalf("folder 1 record %s (%v)", folders["1"], err)
	}
	if strings.Contains(string(folders["2"]), "more_waiting") {
		t.Fatalf("folder 2 record %s carries more_waiting", folders["2"])
	}
}

// TestInboxSource_SoftNudgesWaitForTheSoftAge: the change watch's soft
// nudges (any commit marks every database kind) leave the memo serving
// while it is younger than briefDaysSoftAge, and are never lost: a cycle
// past that age after one soft nudge, with nothing since, builds the seven.
// A hard nudge 10 s after a build rebuilds at once; a soft one during a
// build counts against it after the soft age.
func TestInboxSource_SoftNudgesWaitForTheSoftAge(t *testing.T) {
	d := db.OpenTestDB(t)
	start := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	now := start
	seedBriefDays(t, d, now, 10)
	b := &dayBuildCounter{d: d}
	srcs := InboxSource(b.build, func() time.Time { return now })
	n := nudgedOf(t, srcs[2])
	cycle := func(wantDays int, why string) {
		t.Helper()
		b.days = 0
		briefDayIDs(t, srcs)
		if b.days != wantDays {
			t.Fatalf("%s: %d day builds, want %d", why, b.days, wantDays)
		}
	}
	at := func(d time.Duration) { now = start.Add(d) }

	cycle(PhoneBriefDays, "first build at 0 s")
	at(10 * time.Second)
	n.Nudged(false)
	cycle(0, "a soft nudge 10 s after the build")
	at(61 * time.Second)
	cycle(PhoneBriefDays, "61 s after the build, the soft nudge kept")
	at(70 * time.Second)
	cycle(0, "nothing since the rebuild")
	at(122 * time.Second)
	cycle(0, "past the soft age with no nudge")

	start = now
	n.Nudged(false)
	at(61 * time.Second)
	cycle(PhoneBriefDays, "a soft nudge, a cycle 61 s after the build")

	start = now
	at(10 * time.Second)
	n.Nudged(true)
	cycle(PhoneBriefDays, "a hard nudge 10 s after a build")

	// A soft nudge during a build: its items serve until the soft age.
	start = now
	soft := &dayBuildCounter{d: d}
	var softSrcs []hubslices.Source
	once := true
	softBuild := func(ctx context.Context, o inboxfeed.Options) (api.Feed, error) {
		if o.Day != "" && once {
			once = false
			nudgedOf(t, softSrcs[0]).Nudged(false)
		}
		return soft.build(ctx, o)
	}
	softSrcs = InboxSource(softBuild, func() time.Time { return now })
	srcs, b = softSrcs, soft
	cycle(PhoneBriefDays, "a build with a soft nudge inside")
	at(30 * time.Second)
	cycle(0, "30 s later")
	at(61 * time.Second)
	cycle(PhoneBriefDays, "past the soft age")
}

// updateBriefDayRecord rewrites testdata/inbox_brief_day_record.json, the
// phone's production-shaped past brief day (WatchtowerMobile
// InboxBriefHistoryTests decodes it).
var updateBriefDayRecord = flag.Bool("update-brief-day", false, "rewrite testdata/inbox_brief_day_record.json")

// TestInboxSource_BriefDayRecordCarriesPlanItemFacts (#2427 Task 14): a past
// day's inbox_brief_day record carries its plan items' row facts (shown,
// never waiting, titled), so the phone's rows and row screen open on real
// data; the record is pinned as the phone's fixture.
func TestInboxSource_BriefDayRecordCarriesPlanItemFacts(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 2)
	exec(t, d, `INSERT INTO day_plans (id, user_id, plan_date, generated_at) VALUES (1, 'U1', '2026-11-15', '2026-11-15T07:00:00Z')`)
	exec(t, d, `INSERT INTO day_plan_items (id, day_plan_id, kind, source_type, title, start_time, status, order_index)
		VALUES (401, 1, 'timeblock', 'manual', 'Standup', '2026-11-15T09:30:00Z', 'done', 1)`)
	exec(t, d, `INSERT INTO day_plan_items (id, day_plan_id, kind, source_type, title, status, order_index)
		VALUES (402, 1, 'backlog', 'manual', 'Sign off the checklist', 'pending', 2)`)
	srcs := InboxSource(dbFeed(d), func() time.Time { return now })
	checkInboxSources(t, srcs)
	kindItems(t, srcs[0])
	kindItems(t, srcs[1])
	record := kindItems(t, srcs[2])["2026-11-15"]
	var c api.Card
	if err := json.Unmarshal(record, &c); err != nil {
		t.Fatalf("the day's record %s: %v", record, err)
	}
	var facts []string
	for _, f := range c.RefFacts {
		facts = append(facts, fmt.Sprintf("%s:%d open=%v waits=%v %q", f.Kind, f.ID, f.Open, f.Waits, f.Title))
	}
	want := `[plan_item:401 open=true waits=false "Standup" plan_item:402 open=true waits=false "Sign off the checklist"]`
	if fmt.Sprint(facts) != want {
		t.Fatalf("facts %v, want %s", facts, want)
	}
	if !strings.Contains(c.Blocks, `"plan_item"`) {
		t.Errorf("the record's document names no plan_item row: %s", c.Blocks)
	}
	const golden = "testdata/inbox_brief_day_record.json"
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, record, "", "  "); err != nil {
		t.Fatal(err)
	}
	pretty.WriteByte('\n')
	if *updateBriefDayRecord {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, pretty.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want2, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update-brief-day)", err)
	}
	if !bytes.Equal(want2, pretty.Bytes()) {
		t.Errorf("%s is stale (run with -update-brief-day):\n%s", golden, pretty.Bytes())
	}
}

// TestInboxSource_OversizedPlanStaysABrief (#2427 Task 14): a day whose plan
// runs past the record budget (thousands of items with long titles) is still
// a brief with its History on the phone, never the too-large notice: its
// plan_item facts are bounded to the rows its document draws, their titles
// clipped as the rows' are.
func TestInboxSource_OversizedPlanStaysABrief(t *testing.T) {
	d := db.OpenTestDB(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	seedBriefDays(t, d, now, 2)
	exec(t, d, `INSERT INTO day_plans (id, user_id, plan_date, generated_at) VALUES (1, 'U1', '2026-11-16', '2026-11-16T07:00:00Z')`)
	exec(t, d, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 3000)
		INSERT INTO day_plan_items (id, day_plan_id, kind, source_type, title, status, order_index)
		SELECT i, 1, 'backlog', 'manual', substr(replace(hex(zeroblob(2000)), '0', 'w'), 1, 2000), 'pending', i FROM n`)
	srcs := InboxSource(dbFeed(d), func() time.Time { return now })
	_, cards := inboxItems(t, srcs)
	payload := cards["brief-2026-11-16"]
	if len(payload) == 0 || len(payload) > inboxRecordBudget {
		t.Fatalf("today's brief record: %d bytes (budget %d)", len(payload), inboxRecordBudget)
	}
	var c api.Card
	if err := json.Unmarshal(payload, &c); err != nil {
		t.Fatal(err)
	}
	if c.CardKind != api.CardLegacy || c.Legacy == nil || c.Legacy.Kind != api.LegacyMorningBrief || len(c.Legacy.History) != 1 {
		t.Fatalf("not a brief with its History: kind %s, legacy %+v", c.CardKind, c.Legacy)
	}
	if n := len(c.RefFacts); n == 0 || n > blocks.MaxListRows {
		t.Fatalf("%d plan facts, want 1…%d (the rows the document draws)", n, blocks.MaxListRows)
	}
	for _, f := range c.RefFacts {
		if f.Kind != api.RefPlanItem || utf8.RuneCountInString(f.Title) > blocks.MaxRowTitleChars || !strings.Contains(c.Blocks, fmt.Sprintf(`"id":%d}`, f.ID)) {
			t.Fatalf("fact %d: kind %s, %d title chars, drawn %v", f.ID, f.Kind, utf8.RuneCountInString(f.Title),
				strings.Contains(c.Blocks, fmt.Sprintf(`"id":%d}`, f.ID)))
		}
	}
}

// TestInboxSource_OversizedBriefKeepsItsShort: a day over the record budget
// loses its rows, never its short brief, which the phone draws first; its
// texts are clipped.
func TestInboxSource_OversizedBriefKeepsItsShort(t *testing.T) {
	long := strings.Repeat("w", 600)
	items := make([]api.LegacyItem, 3000)
	for i := range items {
		items[i] = api.LegacyItem{RefKind: api.RefPlanItem, ID: int64(i + 1), Title: long}
	}
	short := &api.ShortBrief{Lines: []api.BriefLine{
		{Title: long, Reason: "Due today", Action: api.BriefOpen, RefKind: api.BriefTarget, RefID: "1", Detail: long, Due: "2026-11-16"},
		{Title: "Prepare", Reason: "You run it", Action: api.BriefPrepare, RefKind: api.BriefEvent, RefID: "e1", Start: "2026-11-16T13:00:00Z"},
	}}
	feed := &api.Feed{Cards: []api.Card{{ID: "brief-2026-11-16", CardKind: api.CardLegacy, Legacy: &api.LegacySection{
		Kind: api.LegacyMorningBrief, Items: items, DayTitle: "2 things for today", Short: short}}}}
	out, err := cardItems(feed)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || len(out[0].Payload) > inboxRecordBudget {
		t.Fatalf("%d records, the first of %d bytes", len(out), len(out[0].Payload))
	}
	var c api.Card
	if err := json.Unmarshal(out[0].Payload, &c); err != nil {
		t.Fatal(err)
	}
	if c.Legacy == nil || c.Legacy.Short == nil || len(c.Legacy.Short.Lines) != 2 || c.Legacy.DayTitle != "2 things for today" {
		t.Fatalf("the short brief is lost: %+v", c.Legacy)
	}
	first := c.Legacy.Short.Lines[0]
	if len(first.Title) > shortBriefClip || !strings.HasSuffix(first.Title, "…") || first.Action != api.BriefOpen || first.Due != "2026-11-16" {
		t.Errorf("first line %+v", first)
	}
	if got := c.Legacy.Short.Lines[1]; got != short.Lines[1] {
		t.Errorf("second line %+v", got)
	}
	if short.Lines[0].Title != long {
		t.Error("the feed's own card was changed")
	}
}

package inboxfeed

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"watchtower/internal/tools"
	"watchtower/internal/tower/api"
)

// #2683, D7: an artifact card's automation carries its start form so Run Now
// can open it. The key is left out for a recipe without a form, for one whose
// Run Now takes no values (a built-in, a watch recipe: sync trigger) and for
// a stored value that is not a JSON array.
func TestCardAutomationCarriesInputs(t *testing.T) {
	const form = `[{"key":"project","label":"Project","type":"select","options":["OPS","WT"],"required":true}]`
	seed := []string{
		`INSERT INTO automations (id, slug, scope, path, name, enabled, origin, inputs_json) VALUES (1, 'deploy', 'personal', '/r/d.md', 'Deploy', 1, 'owner', '` + form + `')`,
		`INSERT INTO automations (id, slug, scope, path, name, enabled, origin) VALUES (2, 'digest', 'personal', '/r/g.md', 'Digest', 1, 'owner')`,
		`INSERT INTO automations (id, slug, scope, path, name, enabled, origin, builtin_id, inputs_json) VALUES (3, 'built', 'personal', '/r/b.md', 'Built', 1, 'builtin', 'acme-builtin', '` + form + `')`,
		`INSERT INTO automations (id, slug, scope, path, name, enabled, origin, trigger_kind, inputs_json) VALUES (4, 'watch', 'personal', '/r/w.md', 'Watch', 1, 'owner', 'sync', '` + form + `')`,
		`INSERT INTO automations (id, slug, scope, path, name, enabled, origin, inputs_json) VALUES (5, 'odd', 'personal', '/r/o.md', 'Odd', 1, 'owner', '{"key":"project"}')`,
		`INSERT INTO automations (id, slug, scope, path, name, enabled, origin, inputs_json) VALUES (6, 'bad', 'personal', '/r/x.md', 'Bad', 1, 'owner', 'not json')`,
	}
	for id := 1; id <= 6; id++ {
		seed = append(seed,
			fmt.Sprintf(`INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (%d, %d, 'manual', 'succeeded')`, id, id),
			fmt.Sprintf(`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, content_hash) VALUES (%d, %d, %d, 'inbox', 'C%d', 'b', 'h%d')`, id, id, id, id, id))
	}
	feed := buildFeed(t, seed, Options{})
	byAutomation := map[int64]*api.CardAutomation{}
	for _, c := range feed.Cards {
		if c.Automation != nil {
			byAutomation[c.Automation.ID] = c.Automation
		}
	}
	if a := byAutomation[1]; a == nil || string(a.Inputs) != form {
		t.Errorf("form recipe: automation = %+v, want inputs %s", a, form)
	}
	for id := int64(2); id <= 6; id++ {
		b := byAutomation[id]
		if b == nil {
			t.Fatalf("no card of automation %d", id)
		}
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"inputs"`) {
			t.Errorf("automation %d: %s carries inputs", id, raw)
		}
	}
}

// TestInboxFeedCases runs every case of the shared fixture: Build equals its
// expect (built_at blank). InboxFeedParityTests runs the Swift builders
// over the same cases. -update rewrites the expects.
func TestInboxFeedCases(t *testing.T) {
	cases := loadCases(t)
	if *update {
		rewriteCases(t, cases)
		return
	}
	names := map[string]bool{}
	for _, c := range cases {
		names[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			got, steps := buildSteps(t, c)
			if g, w := canonical(t, got), canonical(t, c.Expect); g != w {
				t.Fatalf("feed differs from the fixture\n got: %s\nwant: %s", g, w)
			}
			for i, s := range c.Steps {
				if g, w := canonical(t, steps[i]), canonical(t, s.Expect); g != w {
					t.Fatalf("step %s: feed differs from the fixture\n got: %s\nwant: %s", s.Name, g, w)
				}
			}
			if len(c.Steps) > 0 && !c.Desktop {
				t.Errorf("a case with steps is a Desktop scenario: mark it desktop")
			}
		})
	}
	for _, want := range []string{
		"empty_install", "owner_folders_order_and_counts", "unread_artifact_counts_one", "artifact_automation_start_form",
		"artifact_rows_waiting_count_per_ref", "markdown_card_has_empty_blocks", "living_card_stamp_updated",
		"save_automation_proposal_summary", "builtin_upgrade_notice_card",
		"limit_keeps_approvals_and_waiting_first", "folder_option_narrows",
	} {
		if !names[want] {
			t.Errorf("the fixture has no case %q", want)
		}
	}
}

var testNow = time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)

// TestBuild_IsOneReadOnlySnapshot: a write that commits between two of
// Build's reads is not seen — the folder counts and the cards agree.
func TestBuild_IsOneReadOnlySnapshot(t *testing.T) {
	d, path := seededAt(t, []string{
		"INSERT INTO automations (id, slug, scope, path, name) VALUES (1, 'a', 'personal', '/recipes/a.md', 'A')",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')",
		"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, created_at) " +
			"VALUES (1, 1, 1, 'inbox', 'One', 'Body', '2026-11-16T08:00:00Z')",
	})
	writer := otherHandle(t, path)
	ctx := context.Background()
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	// The snapshot starts at the transaction's first read.
	if _, err := readTree(ctx, tx); err != nil {
		t.Fatal(err)
	}
	// Another connection commits a second unread card mid-read.
	if _, err := writer.Exec("INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, created_at) " +
		"VALUES (2, 1, 1, 'inbox', 'Two', 'Body', '2026-11-16T09:00:00Z')"); err != nil {
		t.Fatal(err)
	}
	s, err := read(ctx, tx, testNow, testNow, nil, briefRead{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback()
	feed := compose(s, Options{Now: testNow})
	if len(feed.Cards) != 1 || feed.Folders[0].Count != 1 {
		t.Fatalf("the read saw the write made after it began: %d cards, root count %d", len(feed.Cards), feed.Folders[0].Count)
	}
	// A new Build sees it, and its count agrees with its cards.
	after, err := Build(ctx, d, Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Cards) != 2 || after.Folders[0].Count != 2 {
		t.Fatalf("a later Build: %d cards, root count %d; want 2 and 2", len(after.Cards), after.Folders[0].Count)
	}
}

// TestBuild_WritesNothing: a Build over every fixture case leaves
// data_version (read on a second handle, so any commit moves it) and the
// building connection's total_changes as they were.
func TestBuild_WritesNothing(t *testing.T) {
	ctx := context.Background()
	for _, c := range loadCases(t) {
		d, path := seededAt(t, c.Seed)
		watcher, err := otherHandle(t, path).Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		state := func() (version, changes int64) {
			if err := watcher.QueryRowContext(ctx, "PRAGMA data_version").Scan(&version); err != nil {
				t.Fatal(err)
			}
			if err := d.QueryRowContext(ctx, "SELECT total_changes()").Scan(&changes); err != nil {
				t.Fatal(err)
			}
			return version, changes
		}
		v0, c0 := state()
		if _, err := Build(ctx, d, Options{Limit: 2, Clip: true, Now: testNow}); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		v1, c1 := state()
		_ = watcher.Close()
		if v0 != v1 || c0 != c1 {
			t.Fatalf("%s: Build wrote: data_version %d→%d, total_changes %d→%d", c.Name, v0, v1, c0, c1)
		}
	}
}

// TestBuild_StampsAreUTCAndSourceLineHasNoTime (Review Focus 1): every
// stamp is RFC 3339 UTC ending in Z, and a source line carries the source
// only — the screen models add the time in the client's zone.
func TestBuild_StampsAreUTCAndSourceLineHasNoTime(t *testing.T) {
	tokyo := time.FixedZone("JST", 9*3600)
	for _, c := range loadCases(t) {
		d := seeded(t, c.Seed)
		feed, err := Build(context.Background(), d, Options{Now: testNow.In(tokyo)})
		if err != nil {
			t.Fatal(err)
		}
		stamps := []string{feed.BuiltAt}
		for _, card := range feed.Cards {
			stamps = append(stamps, card.Stamp)
			if card.Automation != nil && card.SourceLine != card.Automation.Name {
				t.Errorf("%s: %s source line %q is not its automation's name", c.Name, card.ID, card.SourceLine)
			}
			for _, timeish := range []string{":", "ago", "Updated", "just now"} {
				if strings.Contains(card.SourceLine, timeish) {
					t.Errorf("%s: %s source line %q carries a time", c.Name, card.ID, card.SourceLine)
				}
			}
		}
		for _, s := range stamps {
			p, err := time.Parse(time.RFC3339, s)
			if err != nil || !strings.HasSuffix(s, "Z") || p.Location() != time.UTC {
				t.Errorf("%s: stamp %q is not RFC 3339 UTC", c.Name, s)
			}
		}
	}
}

// TestClip_CutsOnARuneBoundary (Review Focus 2): a body one byte short of
// the cap followed by a two-byte rune is cut before the rune, never inside.
func TestClip_CutsOnARuneBoundary(t *testing.T) {
	body := strings.Repeat("a", ClipBytes-1) + "ё" + "tail"
	got, clipped := Clip(body, ClipBytes)
	if !clipped || !utf8.ValidString(got) || len(got) != ClipBytes-1 {
		t.Fatalf("Clip: %d bytes, clipped %v, valid %v", len(got), clipped, utf8.ValidString(got))
	}
	if same, clipped := Clip("short ё", ClipBytes); clipped || same != "short ё" {
		t.Fatalf("a body under the cap changed: %q %v", same, clipped)
	}
	// Through Build: the clipped card says so.
	d := seeded(t, []string{
		"INSERT INTO automations (id, slug, scope, path) VALUES (1, 'a', 'personal', '/recipes/a.md')",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')",
		"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, created_at) " +
			"VALUES (1, 1, 1, 'inbox', 'Big', '" + body + "', '2026-11-16T08:00:00Z')",
	})
	feed, err := Build(context.Background(), d, Options{Clip: true, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	c := feed.Cards[0]
	if !c.BodyClipped || !utf8.ValidString(c.Body) || len(c.Body) > ClipBytes {
		t.Fatalf("clipped card: %d bytes, body_clipped %v", len(c.Body), c.BodyClipped)
	}
	unclipped, err := Build(context.Background(), d, Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if unclipped.Cards[0].BodyClipped || unclipped.Cards[0].Body != body {
		t.Fatal("without Clip the body must be whole")
	}
}

// TestBuild_OversizeBlocksBecomeANotice (Review Focus 2): a card whose
// block document is past MaxBlocksBytes is a notice card with no blocks,
// never a broken record.
func TestBuild_OversizeBlocksBecomeANotice(t *testing.T) {
	big := `{"v":1,"blocks":[{"type":"text","text":"` + strings.Repeat("x", MaxBlocksBytes) + `"}]}`
	d := seeded(t, []string{
		"INSERT INTO automations (id, slug, scope, path, name) VALUES (1, 'a', 'personal', '/recipes/a.md', 'A')",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')",
		"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, blocks_json, content_hash, created_at) " +
			"VALUES (1, 1, 1, 'inbox', 'Huge', 'xxx', '" + big + "', 'h', '2026-11-16T08:00:00Z')",
		"INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, blocks_json, created_at) " +
			`VALUES (2, 1, 1, 'inbox', 'Small', 'ok', '{"v":1,"blocks":[]}', '2026-11-16T07:00:00Z')`,
	})
	feed, err := Build(context.Background(), d, Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]api.Card{}
	for _, c := range feed.Cards {
		byID[c.ID] = c
	}
	huge := byID["o1"]
	if huge.CardKind != api.CardNotice || huge.Blocks != "" || huge.Body != TooLargeSentence || huge.Title != "Huge" {
		t.Fatalf("the oversize card: %+v", huge)
	}
	if huge.ContentHash != "h" {
		t.Fatal("the notice keeps the content hash its read mark is guarded by")
	}
	if small := byID["o2"]; small.CardKind != api.CardArtifact || small.Blocks == "" {
		t.Fatalf("a card within the cap changed: %+v", small)
	}
}

// TestCardIDs_RoundTripAndNeverCollide: every id kind parses back to what
// made it, ids of different kinds never collide, and malformed ids fail.
func TestCardIDs_RoundTripAndNeverCollide(t *testing.T) {
	type parsed struct {
		kind string
		num  int64
		date string
	}
	cases := map[string]parsed{
		OutputCardID(7):             {KindOutput, 7, ""},
		ActionCardID(7):             {KindAction, 7, ""},
		ReminderCardID(7):           {KindReminder, 7, ""},
		NoticeCardID(7):             {KindNotice, 7, ""},
		BriefCardID("2026-11-16"):   {KindBrief, 0, "2026-11-16"},
		TracksCardID:                {KindTracks, 0, ""},
		IdeasCardID:                 {KindIdeas, 0, ""},
		ThreadBriefCardID(7):        {KindThreadBrief, 7, ""},
		MessagesCardID:              {KindMessages, 0, ""},
		WatchmanCardID:              {KindWatchman, 0, ""},
		OutputCardID(1234567890123): {KindOutput, 1234567890123, ""},
	}
	if len(cases) != 11 {
		t.Fatalf("two kinds made the same id: %d distinct of 11", len(cases))
	}
	for id, want := range cases {
		kind, num, date, err := ParseCardID(id)
		if err != nil || (parsed{kind, num, date}) != want {
			t.Errorf("ParseCardID(%q) = %q %d %q %v, want %+v", id, kind, num, date, err, want)
		}
	}
	for _, bad := range []string{"", "o", "o0", "o-1", "o01", "x7", "brief-", "brief-2026-13-01", "o7a", "tracks2"} {
		if _, _, _, err := ParseCardID(bad); err == nil {
			t.Errorf("ParseCardID(%q) accepted a malformed id", bad)
		}
	}
}

// TestBuild_ArgsDisplayOnlyOnTheClippedFeed (mobile Inbox spec §12.1): an
// approval's display args go to the hub's clipped feed only, cut at
// ArgsDisplayClipBytes with ArgsComplete cleared; the Mac's feed carries
// none. The digest stays over the stored bytes.
func TestBuild_ArgsDisplayOnlyOnTheClippedFeed(t *testing.T) {
	wide := strings.Repeat("日本", 1900) // 3800 characters, 11 400 bytes
	d := seeded(t, []string{
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
			VALUES (1, 'create_jira_issue', '{"summary":"` + wide + `"}', 'r', 'pending', '2026-11-16T09:00:00Z')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
			VALUES (2, 'create_jira_issue', '{"summary":"x"}', 'r', 'pending', '2026-11-16T09:01:00Z')`,
	})
	approvalOf := func(f api.Feed, id string) *api.Approval {
		for _, c := range f.Cards {
			if c.ID == id {
				return c.Approval
			}
		}
		t.Fatalf("no card %s", id)
		return nil
	}
	clipped, err := Build(context.Background(), d, Options{Clip: true, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	big, small := approvalOf(clipped, "a1"), approvalOf(clipped, "a2")
	if len(big.ArgsDisplay) > ArgsDisplayClipBytes || big.ArgsComplete || !utf8.ValidString(big.ArgsDisplay) || big.ArgsDisplay == "" {
		t.Fatalf("wide args: %d bytes, complete %v", len(big.ArgsDisplay), big.ArgsComplete)
	}
	if !small.ArgsComplete || !strings.Contains(small.ArgsDisplay, `"summary": "x"`) {
		t.Fatalf("small args: %q complete %v", small.ArgsDisplay, small.ArgsComplete)
	}
	if big.ArgsSHA256 != tools.ArgsSHA256(`{"summary":"`+wide+`"}`) {
		t.Fatal("the digest is not over the stored bytes")
	}
	mac, err := Build(context.Background(), d, Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if a := approvalOf(mac, "a1"); a.ArgsDisplay != "" || a.ArgsComplete {
		t.Fatalf("the Mac's feed carries display args: %d bytes", len(a.ArgsDisplay))
	}
}

// TestBuild_ClippedSlackDraftStillNeedsItsWorkspace: a Slack draft with no
// workspace chosen whose multibyte text runs past ArgsDisplayClipBytes keeps
// needs_workspace, decided from the whole stored args, so the phone offers
// no Approve the hub would refuse; a draft with its target pinned does not.
func TestBuild_ClippedSlackDraftStillNeedsItsWorkspace(t *testing.T) {
	text := strings.Repeat("日本語", 1300) // 3900 characters, 11 700 bytes
	d := seeded(t, []string{
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
			VALUES (1, 'send_slack_message', '{"text":"` + text + `","candidates":[{"account_id":1,"workspace":"acme","label":"#eng"},` +
			`{"account_id":2,"workspace":"example","label":"#eng"}]}', 'r', 'pending', '2026-11-16T09:00:00Z')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
			VALUES (2, 'send_slack_message', '{"text":"hi","target":{"account_id":1,"workspace":"acme","label":"#eng"}}',
			'r', 'pending', '2026-11-16T09:01:00Z')`,
	})
	feed, err := Build(context.Background(), d, Options{Clip: true, Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]*api.Approval{}
	for _, c := range feed.Cards {
		byID[c.ID] = c.Approval
	}
	draft, pinned := byID["a1"], byID["a2"]
	if draft == nil || pinned == nil {
		t.Fatal("missing cards")
	}
	if draft.ArgsComplete || len(draft.ArgsDisplay) > ArgsDisplayClipBytes {
		t.Fatalf("the draft's display args were not clipped: %d bytes", len(draft.ArgsDisplay))
	}
	if !draft.NeedsWorkspace {
		t.Fatal("a clipped draft with no workspace lost needs_workspace")
	}
	if pinned.NeedsWorkspace {
		t.Fatal("a pinned send needs no workspace")
	}
}

// TestBuild_ClipsTheSummaryForThePhone: an artifact edit's summary is every
// passage whole. The phone draws the edit from args_display, so its feed
// carries no more of the summary than of a body; the Mac's has all of it.
func TestBuild_ClipsTheSummaryForThePhone(t *testing.T) {
	text := strings.Repeat("я", ClipBytes)
	d := seeded(t, []string{`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
		VALUES (1, 'artifact_edit', '{"key":"q4","base_version":3,"edits":[{"old_text":"a","new_text":"` + text + `"}]}', 'r', 'pending', '2026-11-16T09:00:00Z')`})
	for _, clip := range []bool{true, false} {
		feed, err := Build(context.Background(), d, Options{Clip: clip, Now: testNow})
		if err != nil {
			t.Fatal(err)
		}
		ap := cardsByID(feed)["a1"].Approval
		if ap == nil {
			t.Fatal("no card")
		}
		if clip && (len(ap.Summary) > ClipBytes || !utf8.ValidString(ap.Summary) || ap.Summary == "" || ap.ArgsComplete) {
			t.Errorf("phone: summary of %d bytes, complete %v", len(ap.Summary), ap.ArgsComplete)
		}
		if !clip && !strings.HasSuffix(ap.Summary, text) {
			t.Errorf("Mac: the summary was cut to %d bytes", len(ap.Summary))
		}
	}
}

// olderEdge are two stamps a second either side of testNow − 7 × 24 h: the
// first is New, the second Older.
var olderEdge = [2]string{
	testNow.Add(-olderAge + time.Second).Format(stampLayout),
	testNow.Add(-olderAge - time.Second).Format(stampLayout),
}

func cardsByID(feed api.Feed) map[string]api.Card {
	out := map[string]api.Card{}
	for _, c := range feed.Cards {
		out[c.ID] = c
	}
	return out
}

// TestFeed_WaitingOlderSplitsAtSevenDays: an approval, a reminder and an
// artifact's waiting thread rows are Older exactly when their stamp is
// more than 7 × 24 h before the read; the folders sum their cards' part.
func TestFeed_WaitingOlderSplitsAtSevenDays(t *testing.T) {
	rows := `{"v":1,"blocks":[{"type":"list","title":"Threads","rows":[` +
		`{"title":"New thread","ref":{"kind":"inbox_item","id":1}},{"title":"Old thread","ref":{"kind":"inbox_item","id":2}}]}]}`
	d := seeded(t, []string{
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
			VALUES (1, 'create_target', '{"text":"New"}', 'New', 'pending', '` + olderEdge[0] + `')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
			VALUES (2, 'create_target', '{"text":"Old"}', 'Old', 'pending', '` + olderEdge[1] + `')`,
		`INSERT INTO reminders (id, note, remind_at) VALUES (1, 'New', '` + olderEdge[0] + `')`,
		`INSERT INTO reminders (id, note, remind_at) VALUES (2, 'Old', '` + olderEdge[1] + `')`,
		"INSERT INTO automations (id, slug, scope, path, name) VALUES (1, 'threads', 'personal', '/recipes/threads.md', 'Threads')",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')",
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, created_at)
			VALUES (1, 'C1', '1.0', 'U1', 'mention', '` + olderEdge[0] + `')`,
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, created_at)
			VALUES (2, 'C1', '2.0', 'U1', 'mention', '` + olderEdge[1] + `')`,
		`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, blocks_json, created_at)
			VALUES (1, 1, 1, 'inbox', 'Threads', 'Two threads.', '` + rows + `', '2026-11-16T08:00:00Z')`,
	})
	feed, err := Build(context.Background(), d, Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	cards := cardsByID(feed)
	for _, pair := range [][2]string{{"a1", "a2"}, {"r1", "r2"}} {
		fresh, old := cards[pair[0]], cards[pair[1]]
		if fresh.Waiting != 1 || fresh.WaitingOlder != 0 {
			t.Errorf("%s: waiting %d, older %d; want 1 and 0", fresh.ID, fresh.Waiting, fresh.WaitingOlder)
		}
		if old.Waiting != 1 || old.WaitingOlder != 1 {
			t.Errorf("%s: waiting %d, older %d; want 1 and 1", old.ID, old.Waiting, old.WaitingOlder)
		}
	}
	if r := cards["r2"].RefFacts; len(r) != 1 || !r[0].Older || r[0].Stamp != olderEdge[1] {
		t.Errorf("r2's ref facts %+v, want older, stamped its remind_at", r)
	}
	if r := cards["r1"].RefFacts; len(r) != 1 || r[0].Older || r[0].Stamp != olderEdge[0] {
		t.Errorf("r1's ref facts %+v, want new, stamped its remind_at", r)
	}
	art := cards["o1"]
	if art.Waiting != 2 || art.WaitingOlder != 1 {
		t.Errorf("o1: waiting %d, older %d; want 2 and 1", art.Waiting, art.WaitingOlder)
	}
	if f := art.RefFacts; len(f) != 2 || f[0].Older || !f[1].Older {
		t.Errorf("o1's ref facts %+v, want new then older", f)
	}
	sum := map[int64]int{}
	for _, c := range feed.Cards {
		sum[c.FolderID] += c.WaitingOlder
	}
	for _, f := range feed.Folders {
		if f.WaitingOlder != sum[f.ID] {
			t.Errorf("folder %d: waiting_older %d, its cards sum %d", f.ID, f.WaitingOlder, sum[f.ID])
		}
	}
}

// TestFeed_FolderWaitingOlderSumsCards: over every shared case, each
// folder's WaitingOlder is its cards' sum and never more than its Waiting.
func TestFeed_FolderWaitingOlderSumsCards(t *testing.T) {
	for _, c := range loadCases(t) {
		d := seeded(t, c.Seed)
		feed := buildCase(t, d, c, api.FeedRequest{TZ: c.Opts.TZ, Day: c.Opts.Day})
		sum := map[int64]int{}
		for _, card := range feed.Cards {
			if card.WaitingOlder > card.Waiting {
				t.Errorf("%s: %s waiting_older %d > waiting %d", c.Name, card.ID, card.WaitingOlder, card.Waiting)
			}
			sum[card.FolderID] += card.WaitingOlder
		}
		for _, f := range feed.Folders {
			if f.WaitingOlder != sum[f.ID] || f.WaitingOlder > f.Waiting {
				t.Errorf("%s: folder %d waiting_older %d, cards sum %d, waiting %d", c.Name, f.ID, f.WaitingOlder, sum[f.ID], f.Waiting)
			}
		}
	}
}

// TestFeed_RefFactsStampIsTheRecordsTime: an inbox item ref is stamped
// with its message time (its last news), an action ref with its
// created_at, both RFC 3339 UTC.
func TestFeed_RefFactsStampIsTheRecordsTime(t *testing.T) {
	rows := `{"v":1,"blocks":[{"type":"list","rows":[` +
		`{"title":"Thread","ref":{"kind":"inbox_item","id":1}},{"title":"Proposal","ref":{"kind":"action","id":1}}]}]}`
	d := seeded(t, []string{
		"INSERT INTO automations (id, slug, scope, path, name) VALUES (1, 'a', 'personal', '/recipes/a.md', 'A')",
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'manual', 'succeeded')",
		`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, created_at, mentioned_at)
			VALUES (1, 'C1', '1.0', 'U1', 'mention', '2026-11-14T08:00:00Z', '2026-11-15T09:30:00+02:00')`,
		`INSERT INTO agent_actions (id, tool, args_json, reason, status, created_at)
			VALUES (1, 'create_target', '{"text":"x"}', 'x', 'pending', '2026-11-13T07:00:00Z')`,
		`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, blocks_json, created_at)
			VALUES (1, 1, 1, 'inbox', 'Rows', 'Rows.', '` + rows + `', '2026-11-16T08:00:00Z')`,
	})
	feed, err := Build(context.Background(), d, Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	f := cardsByID(feed)["o1"].RefFacts
	if len(f) != 2 {
		t.Fatalf("ref facts %+v", f)
	}
	if f[0].Stamp != "2026-11-15T07:30:00Z" {
		t.Errorf("inbox item stamp %q, want its mentioned_at in UTC", f[0].Stamp)
	}
	if f[1].Stamp != "2026-11-13T07:00:00Z" || f[1].Older {
		t.Errorf("action ref %+v, want stamped 2026-11-13T07:00:00Z, not older", f[1])
	}
}

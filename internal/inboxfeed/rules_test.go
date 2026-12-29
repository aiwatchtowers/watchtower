package inboxfeed

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"watchtower/internal/automations/blocks"
	"watchtower/internal/tower/api"
)

// waitingAutomation is Waiting for me after one good run; edited = it runs
// the owner's copy.
func waitingAutomation(edited int) []string {
	return []string{
		fmt.Sprintf("INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin, builtin_id, overridden) VALUES (1, 'waiting-for-me', 'personal', '/recipes/waiting-for-me.md', 'Waiting for me', 1, '', 'builtin', 'waiting-for-me', %d)", edited),
		"INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (1, 1, 'sync', 'succeeded')",
		"INSERT INTO users (id, name, display_name) VALUES ('U1', 'colleague-a', 'Colleague A')",
		"INSERT INTO channels (id, name, type) VALUES ('C1', 'general', 'public')",
		"INSERT INTO inbox_rules (rule_key, action, label, origin) VALUES ('k1', 'fold', 'Standup bot', 'words')",
	}
}

// ruledItem is an open unread mention made hours before testNow.
func ruledItem(id, hours int, action string) string {
	key := ""
	if action == "fold" {
		key = "k1"
	}
	return fmt.Sprintf(`INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, snippet, created_at, rule_action, rule_key)
		VALUES (%d, 'C1', '%d.1', 'U1', 'mention', 'Text %d', '%s', '%s', '%s')`,
		id, id, id, testNow.Add(-time.Duration(hours)*time.Hour).Format(time.RFC3339), action, key)
}

// storedCard is a card of automation (its own id is the automation's) with
// the given document and closed columns ("" = open).
func storedCard(automation int, key, doc, closed string) string {
	done := "NULL"
	if closed != "" {
		done = "'2026-11-16T10:00:00Z'"
	}
	col := "done_at"
	if closed == "dismissed" {
		col = "dismissed_at"
	}
	return fmt.Sprintf(`INSERT INTO automation_outputs (id, automation_id, run_id, kind, title, body, priority, created_at, blocks_json, output_key, content_hash, written_at, changed_at, read_at, %s)
		VALUES (%d, %d, 1, 'inbox', 'Waiting for me', 'Stored body with Text 1', 'medium', '2026-11-16T08:00:00Z', '%s', '%s', 'h', '2026-11-16T08:00:00Z', '2026-11-16T08:00:00Z', '2026-11-16T08:30:00Z', %s)`,
		col, automation, automation, doc, key, done)
}

// rowsDoc is a stored list of one row per item id; extra is put into each.
func rowsDoc(extra string, ids ...int) string {
	rows := make([]string, 0, len(ids))
	for _, id := range ids {
		rows = append(rows, fmt.Sprintf(`{"title":"Row %d","subtitle":"Text %d"%s,"ref":{"kind":"inbox_item","id":%d}}`, id, id, extra, id))
	}
	return `{"v":1,"blocks":[{"type":"list","rows":[` + strings.Join(rows, ",") + `],"empty":"Nobody is waiting on you"}]}`
}

// rowIDs are the item ids of card c's rows, in order.
func rowIDs(t *testing.T, c api.Card) []int64 {
	t.Helper()
	doc, err := blocks.Decode(c.Blocks)
	if err != nil {
		t.Fatalf("blocks %s: %v", c.Blocks, err)
	}
	out := []int64{}
	for _, b := range doc.Blocks {
		if b.List != nil {
			for _, r := range b.List.Rows {
				out = append(out, r.Ref.ID)
			}
		}
	}
	return out
}

func itemIDs(c api.Card) []int64 {
	var out []int64
	if c.Legacy != nil {
		for _, it := range c.Legacy.Items {
			out = append(out, it.ID)
		}
	}
	return out
}

// Folded items are one card, last in the root, newest first with each rule's
// label: it waits for nothing, is not unread, and moves no count.
func TestFeed_FoldedCard(t *testing.T) {
	seed := append(waitingAutomation(0), storedCard(1, "waiting", rowsDoc("", 1), ""),
		ruledItem(1, 2, ""), ruledItem(2, 5, "fold"), ruledItem(3, 1, "fold"))
	feed := buildFeed(t, seed, Options{})
	last := feed.Cards[len(feed.Cards)-1]
	if last.ID != FoldedCardID || last.Group != api.GroupFolded || last.Waiting != 0 || last.Unread || last.Title != "Folded by your rules" {
		t.Fatalf("last card = %+v", last)
	}
	if ids := itemIDs(last); !slices.Equal(ids, []int64{3, 2}) {
		t.Errorf("folded rows = %v, want [3 2]", ids)
	}
	if it := last.Legacy.Items[0]; it.Rule != "Standup bot" || it.Title == "" || it.Unread {
		t.Errorf("row = %+v", it)
	}
	if feed.Folded != 2 || feed.Setup == nil || feed.Setup.Waiting != 1 {
		t.Errorf("folded = %d, setup = %+v; want 2 and 1 waiting", feed.Folded, feed.Setup)
	}
	bare := buildFeed(t, append(waitingAutomation(0), storedCard(1, "waiting", rowsDoc("", 1), ""), ruledItem(1, 2, "")), Options{})
	if hasCard(bare, FoldedCardID) || bare.Folded != 0 {
		t.Errorf("a feed with nothing folded has the folded card")
	}
	if feed.Folders[0].Waiting != bare.Folders[0].Waiting || feed.Folders[0].Count != bare.Folders[0].Count {
		t.Errorf("root = %+v, want the counts of %+v", feed.Folders[0], bare.Folders[0])
	}
}

// The folded card stops at the request's limit (200 by default); the count
// is the whole number.
func TestFeed_FoldedLimit(t *testing.T) {
	seed := waitingAutomation(0)
	for i := 1; i <= 450; i++ {
		seed = append(seed, ruledItem(i, i, "fold"))
	}
	for limit, want := range map[int]int{0: 200, 400: 400, 600: 450} {
		feed := buildFeed(t, seed, Options{FoldedLimit: limit})
		if n := len(itemIDs(cardByID(t, feed, FoldedCardID))); n != want || feed.Folded != 450 {
			t.Errorf("limit %d: %d rows of %d, want %d of 450", limit, n, feed.Folded, want)
		}
	}
}

// A card written before the rule loses the folded row, its text in the body
// and preview too; the other rows are the stored bytes.
func TestFeed_OldCardHidesFoldedRows(t *testing.T) {
	for _, edited := range []int{0, 1} {
		seed := append(waitingAutomation(edited), storedCard(1, "waiting", rowsDoc("", 1, 2, 3), ""),
			ruledItem(1, 1, "fold"), ruledItem(2, 2, ""), ruledItem(3, 3, ""))
		c := cardByID(t, buildFeed(t, seed, Options{}), "o1")
		if want := rowsDoc("", 2, 3); c.Blocks != want {
			t.Errorf("edited %d: blocks %s, want %s", edited, c.Blocks, want)
		}
		if strings.Contains(c.Body, "Text 1") || strings.Contains(c.Preview, "Text 1") || !strings.Contains(c.Body, "Text 2") {
			t.Errorf("edited %d: body %q preview %q keep the folded text", edited, c.Body, c.Preview)
		}
		if c.Waiting != 2 || c.Unwritten {
			t.Errorf("edited %d: card = waiting %d, unwritten %v", edited, c.Waiting, c.Unwritten)
		}
	}
}

// Without a rule touching it the stored card is sent byte for byte.
func TestFeed_CardNoRuleTouchesIsTheStoredOne(t *testing.T) {
	stored := rowsDoc("", 2, 1)
	c := cardByID(t, buildFeed(t, append(waitingAutomation(0), storedCard(1, "waiting", stored, ""),
		ruledItem(1, 1, ""), ruledItem(2, 2, "")), Options{}), "o1")
	if c.Blocks != stored || c.Body != "Stored body with Text 1" {
		t.Errorf("card = %s %q, want the stored one", c.Blocks, c.Body)
	}
}

// An edited copy whose rows have buttons keeps its document: a press names
// a button by its index in the stored one. The folded row is not open.
func TestFeed_RowButtonsKeepTheirIndexes(t *testing.T) {
	stored := rowsDoc(`,"actions":[{"label":"Open","open_url":"https://example.com"}]`, 1, 2)
	c := cardByID(t, buildFeed(t, append(waitingAutomation(1), storedCard(1, "waiting", stored, ""),
		ruledItem(1, 1, "fold"), ruledItem(2, 2, "")), Options{}), "o1")
	if c.Blocks != stored {
		t.Fatalf("blocks = %s, want the stored ones", c.Blocks)
	}
	if strings.Contains(c.Body, "Text 1") {
		t.Errorf("body %q keeps the folded text", c.Body)
	}
	for _, f := range c.RefFacts {
		if f.Open != (f.ID == 2) {
			t.Errorf("row %d open = %v", f.ID, f.Open)
		}
	}
}

// P5: no rule result hides or moves an approval.
func TestFeed_RulesNeverHideAnApproval(t *testing.T) {
	pending := actionSeed(7, "pending", testNow.Add(-time.Hour).Format(time.RFC3339), "", "")
	base := append(waitingAutomation(0), pending, storedCard(1, "waiting", rowsDoc("", 1), ""), ruledItem(1, 1, ""))
	ruled := append(slices.Clone(base), ruledItem(2, 1, "top"), ruledItem(3, 1, "fold"),
		"INSERT INTO inbox_rules (rule_key, action, label, origin) VALUES ('k2', 'top', 'Lead', 'words'), ('k3', 'fold', 'Everything', 'guess')")
	approvals := func(feed api.Feed) string {
		var out []api.Card
		for _, c := range feed.Cards {
			if c.CardKind == api.CardApprovalNative {
				out = append(out, c)
			}
		}
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	want, feed := approvals(buildFeed(t, base, Options{})), buildFeed(t, ruled, Options{})
	if got := approvals(feed); got != want || want == "null" {
		t.Errorf("approvals = %s, want %s", got, want)
	}
	// In the root (a tree without Needs approval): approvals, then the card
	// with a raised message, then the rest.
	root := buildFeed(t, append(slices.Clone(ruled), "DELETE FROM inbox_folders WHERE kind = 'approvals'",
		"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin) VALUES (2, 'mine', 'personal', '/recipes/mine.md', 'Mine', 1, '', 'owner')",
		storedCard(2, "other", rowsDoc("", 1), ""), "UPDATE automation_outputs SET changed_at = '2026-11-16T11:00:00Z', written_at = '2026-11-16T11:00:00Z' WHERE id = 2"), Options{})
	if ids := cardIDs(root.Cards); !slices.Equal(ids, []string{"a7", "o1", "o2", FoldedCardID}) {
		t.Errorf("root order = %v", ids)
	}
}

// Feed.Setup is inbox_setup as stored, and every waiting item counted.
func TestFeed_SetupFields(t *testing.T) {
	for _, want := range []api.FeedSetup{
		{State: "new", FreshStart: "none"},
		{State: "rules", FreshStart: "pending", FreshStartError: "disk full"},
		{State: "skipped", FreshStart: "done", FreshStartAt: 1800000000},
	} {
		seed := append(waitingAutomation(0), fmt.Sprintf(`UPDATE inbox_setup SET state = '%s', fresh_start = '%s', fresh_start_at = %d, fresh_start_error = '%s'`,
			want.State, want.FreshStart, want.FreshStartAt, want.FreshStartError))
		for i := 1; i <= 230; i++ {
			seed = append(seed, ruledItem(i, i, ""))
		}
		want.Waiting = 230
		if got := buildFeed(t, seed, Options{}).Setup; got == nil || *got != want {
			t.Errorf("setup = %+v, want %+v", got, want)
		}
	}
}

// C19: an item a rule let go is in the card before the next run, which is
// shown as that run will write it.
func TestFeed_UnfoldedItemIsListedBeforeTheNextRun(t *testing.T) {
	seed := append(waitingAutomation(0), storedCard(1, "waiting", rowsDoc("", 1), ""),
		ruledItem(1, 1, ""), ruledItem(2, 2, ""), ruledItem(3, 3, "fold"))
	c := cardByID(t, buildFeed(t, seed, Options{}), "o1")
	if ids := rowIDs(t, c); !slices.Equal(ids, []int64{1, 2}) {
		t.Fatalf("rows = %v, want [1 2]", ids)
	}
	if !c.Unwritten || c.Waiting != 2 || !strings.Contains(c.Body, "Colleague A in #general") || c.ContentHash != "h" {
		t.Errorf("card = %+v", c)
	}
	// The owner's edited copy is never rebuilt.
	c = cardByID(t, buildFeed(t, append(waitingAutomation(1), seed[5:]...), Options{}), "o1")
	if ids := rowIDs(t, c); !slices.Equal(ids, []int64{1}) || c.Unwritten {
		t.Errorf("edited copy = %v unwritten %v, want its own rows", ids, c.Unwritten)
	}
}

// A closed card comes back when it lacks an item, and only then.
func TestFeed_ClosedWaitingCard(t *testing.T) {
	for _, closed := range []string{"done", "dismissed"} {
		lacking := append(waitingAutomation(0), storedCard(1, "waiting", rowsDoc("", 1), closed), ruledItem(1, 1, ""), ruledItem(2, 2, ""))
		if c := cardByID(t, buildFeed(t, lacking, Options{}), "o1"); !c.Unwritten || len(rowIDs(t, c)) != 2 {
			t.Errorf("%s: card = %+v", closed, c)
		}
		if hasCard(buildFeed(t, lacking[:len(lacking)-1], Options{}), "o1") {
			t.Errorf("%s: a card that lacks nothing came back", closed)
		}
		if hasCard(buildFeed(t, append(waitingAutomation(1), lacking[5:]...), Options{}), "o1") {
			t.Errorf("%s: the edited copy came back", closed)
		}
	}
}

// A raised item leads an old card and the Messages entry.
func TestFeed_TopRowsFirstInAnOldCard(t *testing.T) {
	items := []string{ruledItem(1, 1, ""), ruledItem(2, 2, ""), ruledItem(3, 90, "top")}
	feed := buildFeed(t, slices.Concat(waitingAutomation(0), []string{storedCard(1, "waiting", rowsDoc("", 1, 2, 3), "")}, items), Options{})
	c := cardByID(t, feed, "o1")
	if ids := rowIDs(t, c); !slices.Equal(ids, []int64{3, 1, 2}) || c.Unwritten {
		t.Errorf("card rows = %v, want [3 1 2]", ids)
	}
	if !slices.ContainsFunc(c.RefFacts, func(f api.RefFacts) bool { return f.ID == 3 && f.Top }) {
		t.Errorf("facts = %+v, want 3 top", c.RefFacts)
	}
	// No automation yet: the Messages entry stands in.
	entry := cardByID(t, buildFeed(t, items, Options{}), MessagesCardID)
	if ids := itemIDs(entry); !slices.Equal(ids, []int64{3, 1, 2}) {
		t.Errorf("Messages = %v, want [3 1 2]", ids)
	}
}

// C20, C21: in another automation's card the folded row stays, drawn and
// not waiting.
func TestFeed_FoldedRowsAreOpenAndDoNotWait(t *testing.T) {
	stored := rowsDoc("", 1, 2)
	seed := append(waitingAutomation(0),
		"INSERT INTO automations (id, slug, scope, path, name, enabled, disabled_reason, origin) VALUES (2, 'mine', 'personal', '/recipes/mine.md', 'Mine', 1, '', 'owner')",
		storedCard(2, "waiting", stored, ""), ruledItem(1, 1, "fold"), ruledItem(2, 2, ""))
	c := cardByID(t, buildFeed(t, seed, Options{}), "o2")
	if c.Blocks != stored || c.Waiting != 1 {
		t.Fatalf("card = %s waiting %d, want its own rows and 1", c.Blocks, c.Waiting)
	}
	for _, f := range c.RefFacts {
		if !f.Open || f.Waits != (f.ID == 2) {
			t.Errorf("facts of %d = %+v", f.ID, f)
		}
	}
}

// C22: with Waiting for me (or its feature) off there are no messages, so
// no folded card and no counts of them.
func TestFeed_NoFoldedCardWhenWaitingForMeIsOff(t *testing.T) {
	seed := append(waitingAutomation(0), ruledItem(1, 1, "fold"), ruledItem(2, 1, ""))
	for name, o := range map[string]struct {
		seed []string
		opts Options
	}{
		"automation": {append(slices.Clone(seed), "UPDATE automations SET enabled = 0"), Options{}},
		"feature":    {seed, Options{DisabledFeatures: []string{"secretary-inbox"}}},
	} {
		feed := buildFeed(t, o.seed, o.opts)
		if hasCard(feed, FoldedCardID) || feed.Folded != 0 || feed.Setup == nil || feed.Setup.Waiting != 0 {
			t.Errorf("%s off: folded %d, setup %+v, cards %v", name, feed.Folded, feed.Setup, cardIDs(feed.Cards))
		}
	}
}

// The root's limit never cuts the folded card.
func TestLimit_KeepsTheFoldedCard(t *testing.T) {
	var cards []api.Card
	for i := range 301 {
		cards = append(cards, api.Card{ID: fmt.Sprintf("o%d", i), Waiting: 1, Group: api.GroupWaiting, Stamp: "2026-11-16T08:00:00Z"})
	}
	cards = append(cards, api.Card{ID: FoldedCardID, Group: api.GroupFolded})
	kept, _ := Limit(cards, 300)
	if len(kept) != 301 || kept[300].ID != FoldedCardID {
		t.Errorf("%d cards, last %s; want 300 and the folded one", len(kept), kept[len(kept)-1].ID)
	}
}

// A rebuilt card names the senders of a folded channel item through the
// feed's own transaction (the database has one connection).
func TestFeed_RebuiltCardWithMentions(t *testing.T) {
	seed := append(waitingAutomation(0), storedCard(1, "waiting", rowsDoc(""), ""), ruledItem(1, 1, ""),
		`UPDATE inbox_items SET mentions = '[{"ts":"1.1","sender":"U1","trigger":"mention","text":"a"},{"ts":"1.2","sender":"U1","trigger":"mention","text":"b"}]' WHERE id = 1`)
	d := seeded(t, seed)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	var feed api.Feed
	go func() {
		var err error
		feed, err = Build(ctx, d, Options{Now: testNow})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("Build waits for a second connection")
	}
	if c := cardByID(t, feed, "o1"); !c.Unwritten || !strings.Contains(c.Body, "Colleague A in #general") {
		t.Errorf("card = %+v", c)
	}
}

// A shipped card that cannot be read, or has no list, is built anew, with
// nothing waiting too; an edited copy is sent as stored.
func TestFeed_UnreadableWaitingCardIsBuiltAnew(t *testing.T) {
	for _, doc := range []string{"{broken", `{"v":1,"blocks":[{"type":"text","text":"Hello"}]}`} {
		card := storedCard(1, "waiting", doc, "")
		for _, items := range [][]string{nil, {ruledItem(1, 1, "")}} {
			c := cardByID(t, buildFeed(t, slices.Concat(waitingAutomation(0), []string{card}, items), Options{}), "o1")
			if !c.Unwritten || len(rowIDs(t, c)) != len(items) {
				t.Errorf("%s with %d items: %+v", doc, len(items), c)
			}
		}
		c := cardByID(t, buildFeed(t, append(waitingAutomation(1), card, ruledItem(1, 1, "")), Options{}), "o1")
		if c.Unwritten || c.Body != "Stored body with Text 1" {
			t.Errorf("edited copy %s = %+v, want it as stored", doc, c)
		}
	}
}

// The Messages entry's unread count is of the 200 items it lists: a raised
// old one is among them, the one it pushes out is not.
func TestFeed_UnreadCountFollowsTheListedMessages(t *testing.T) {
	var seed []string
	for i := 1; i <= 200; i++ {
		seed = append(seed, ruledItem(i, i, ""))
	}
	seed = append(seed, "UPDATE inbox_items SET read_at = '2026-11-16T08:00:00Z' WHERE id != 200", ruledItem(201, 900, "top"))
	feed := buildFeed(t, seed, Options{})
	if ids := itemIDs(cardByID(t, feed, MessagesCardID)); len(ids) != 200 || ids[0] != 201 || slices.Contains(ids, 200) {
		t.Fatalf("%d messages, first %d", len(ids), ids[0])
	}
	if feed.Folders[0].Count != 1 {
		t.Errorf("root count = %d, want 1", feed.Folders[0].Count)
	}
}

// Rules stay out of a database without a setup row.
func TestFeed_NoSetupRow(t *testing.T) {
	if feed := buildFeed(t, []string{"DELETE FROM inbox_setup"}, Options{}); feed.Setup != nil {
		t.Errorf("setup = %+v, want none", feed.Setup)
	}
}

// Two lists and an empty one: each keeps its own rows, the rest of the
// document its bytes (its spacing too).
func TestPickRows(t *testing.T) {
	stored := `{"v":1, "blocks":[{"type":"text","text":"[{\"a\":1}]"},{"type":"list","rows":[]},{"type":"list","rows":[{"a":1}, {"b":2}]},{"type":"list","rows":[{"a":1}, {"b":2}],"empty":"x"}]}`
	got, err := pickRows(stored, [][]int{{}, {1}, {1, 0}})
	want := `{"v":1, "blocks":[{"type":"text","text":"[{\"a\":1}]"},{"type":"list","rows":[]},{"type":"list","rows":[{"b":2}]},{"type":"list","rows":[{"b":2},{"a":1}],"empty":"x"}]}`
	if err != nil || got != want {
		t.Errorf("got  %s (%v)\nwant %s", got, err, want)
	}
}

// Close, dismiss and snooze act on a folded item as on any other, from the
// folded card; each takes it out of the folded ones.
func TestAnswerCloseSnoozeOnAFoldedItem(t *testing.T) {
	for verb, want := range map[api.RefVerb]string{api.RefResolve: "resolved", api.RefDismiss: "dismissed", api.RefSnooze: "snoozed"} {
		d := seeded(t, append(waitingAutomation(0), ruledItem(1, 1, "fold"), ruledItem(2, 2, "fold")))
		p := api.ActParams{RefKind: api.RefInboxItem, RefID: 1, RefVerb: verb}
		if verb == api.RefSnooze {
			p.Until = testNow.Add(24 * time.Hour).Format(time.RFC3339)
		}
		if resp := callAct(t, actTower(d, actNow, ActDeps{}), actParams(t, FoldedCardID, api.ActRef, p), socket); resp.Status != api.StatusOK {
			t.Fatalf("%s: %s %+v", verb, resp.Status, resp.Refusal)
		}
		var status, action string
		if err := d.QueryRow(`SELECT status, rule_action FROM inbox_items WHERE id = 1`).Scan(&status, &action); err != nil {
			t.Fatal(err)
		}
		feed, err := Build(context.Background(), d, Options{Now: testNow})
		if err != nil {
			t.Fatal(err)
		}
		if status != want || action != "fold" || feed.Folded != 1 {
			t.Errorf("%s: status %s, rule %q, %d folded; want %s, fold, 1", verb, status, action, feed.Folded, want)
		}
	}
}

// Done and Dismiss close what the owner saw: an item a rule had folded out of
// the card comes back when the rule goes, before any run; a repeat of the
// press changes nothing.
func TestFeed_UnfoldedItemReturnsAfterTheCardWasClosed(t *testing.T) {
	for _, verb := range []api.ActVerb{api.ActDone, api.ActDismiss} {
		d := seeded(t, append(waitingAutomation(0), storedCard(1, "waiting", rowsDoc("", 1, 2), ""), ruledItem(1, 1, ""), ruledItem(2, 2, "fold")))
		read := func() api.Feed {
			t.Helper()
			feed, err := Build(context.Background(), d, Options{Now: testNow})
			if err != nil {
				t.Fatal(err)
			}
			return feed
		}
		tw := actTower(d, actNow, ActDeps{})
		for range 2 {
			if resp := callAct(t, tw, actParams(t, "o1", verb, api.ActParams{ContentHash: "h"}), socket); resp.Status != api.StatusOK {
				t.Fatalf("%s: %s %+v", verb, resp.Status, resp.Refusal)
			}
		}
		if hasCard(read(), "o1") {
			t.Fatalf("%s: the closed card stayed", verb)
		}
		if _, err := d.Exec(`UPDATE inbox_items SET rule_action = '', rule_key = '' WHERE id = 2`); err != nil {
			t.Fatal(err)
		}
		if c := cardByID(t, read(), "o1"); !c.Unwritten || !slices.Equal(rowIDs(t, c), []int64{1, 2}) {
			t.Errorf("%s: card = %+v, want it back with 1 and 2", verb, c)
		}
	}
}

// A card the rules emptied is not unread and in no count.
func TestFeed_CardEmptiedByTheRulesIsInNoCount(t *testing.T) {
	seed := append(waitingAutomation(0), storedCard(1, "waiting", rowsDoc("", 1), ""), ruledItem(1, 1, "fold"),
		"UPDATE automation_outputs SET read_at = NULL")
	feed := buildFeed(t, seed, Options{})
	if c := cardByID(t, feed, "o1"); c.Unread || c.Waiting != 0 {
		t.Errorf("card unread %v, waiting %d; want neither", c.Unread, c.Waiting)
	}
	for _, f := range feed.Folders {
		if f.Count != 0 {
			t.Errorf("folder %s counts %d, want 0", f.Slug, f.Count)
		}
	}
}

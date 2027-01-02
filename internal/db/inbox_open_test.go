package db

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// openItemsFixture is the open-items fixture the Desktop's InboxRefState
// tests read too.
const openItemsFixture = "../inbox/testdata/open_items.json"

func openIDs(items []OpenInboxItem) []int64 {
	ids := make([]int64, 0, len(items))
	for _, it := range items {
		ids = append(ids, int64(it.ID))
	}
	return ids
}

// The Go twin of HomeFeedQueries.openMessageClause agrees with the shared
// fixture: pending actionable feed-trigger rows, a snooze already past, a
// live Jira issue; not snoozed ahead, resolved, dismissed, ambient,
// archived, a deleted or unknown Jira issue, a non-feed trigger. Newest
// first by MAX(created_at, mentioned_at), then id.
func TestOpenInboxItems_SharedFixture(t *testing.T) {
	d := openTestDB(t)
	fx := SeedTestOpenItemsFixture(t, d, openItemsFixture)
	got, err := d.OpenInboxItems(context.Background(), fx.Now, 200)
	if err != nil {
		t.Fatal(err)
	}
	if ids := openIDs(got); !slices.Equal(ids, fx.OpenIDs) {
		t.Fatalf("open ids = %v, want %v", ids, fx.OpenIDs)
	}
	byID := map[int]OpenInboxItem{}
	for _, it := range got {
		byID[it.ID] = it
	}
	if it := byID[1]; it.SenderName != "Colleague A" || it.ChannelName != "general" || it.At != "2026-11-01T10:00:00Z" {
		t.Errorf("item 1 = sender %q channel %q at %q", it.SenderName, it.ChannelName, it.At)
	}
	if it := byID[17]; it.At != "2026-11-01T11:30:00Z" || it.Mentions == "[]" {
		t.Errorf("folded item 17 = at %q mentions %q; want its mentioned_at and its list", it.At, it.Mentions)
	}
	if it := byID[10]; it.SenderName != "" || it.ChannelName != "" {
		t.Errorf("Jira item 10 = sender %q channel %q; want none", it.SenderName, it.ChannelName)
	}
}

// A snooze ends at its instant: the item is open from snooze_until on.
func TestOpenInboxItems_SnoozeEndsAtItsInstant(t *testing.T) {
	d := openTestDB(t)
	fx := SeedTestOpenItemsFixture(t, d, openItemsFixture)
	got, err := d.OpenInboxItems(context.Background(), time.Date(2026, 11, 1, 18, 0, 0, 0, time.UTC), 200)
	if err != nil {
		t.Fatal(err)
	}
	if ids := openIDs(got); !slices.Contains(ids, 4) || len(ids) != len(fx.OpenIDs)+1 {
		t.Errorf("open ids at the snooze's end = %v; want the fixture's plus 4", ids)
	}
}

// The limit caps the rows, keeping the newest.
func TestOpenInboxItems_Limit(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, n := range []int{0, 200, 201} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			if _, err := d.Exec(`DELETE FROM inbox_items`); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= n; i++ {
				at := now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
				if _, err := d.Exec(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, created_at)
					VALUES ('C001', ?, 'U001', 'mention', ?)`, fmt.Sprintf("1000.%04d", i), at); err != nil {
					t.Fatal(err)
				}
			}
			got, err := d.OpenInboxItems(context.Background(), now, 200)
			if err != nil {
				t.Fatal(err)
			}
			if want := min(n, 200); len(got) != want {
				t.Fatalf("%d items read, want %d", len(got), want)
			}
			if n > 0 && got[0].MessageTS != "1000.0001" {
				t.Errorf("first = %s, want the newest", got[0].MessageTS)
			}
		})
	}
}

// A failed read is an error, never an empty list.
func TestOpenInboxItems_ReadErrorIsAnError(t *testing.T) {
	d := openTestDB(t)
	if _, err := d.Exec(`ALTER TABLE inbox_items RENAME TO inbox_items_gone`); err != nil {
		t.Fatal(err)
	}
	if got, err := d.OpenInboxItems(context.Background(), time.Now(), 200); err == nil {
		t.Fatalf("OpenInboxItems = %v, nil; want an error", got)
	}
}

// insertRuled stores a pending mention created at, with rule_action.
func insertRuled(t *testing.T, d *DB, n int, at time.Time, action, key string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO inbox_items (channel_id, message_ts, sender_user_id, trigger_type, created_at, rule_action, rule_key)
		VALUES ('C001', ?, 'U001', 'mention', ?, ?, ?)`, fmt.Sprintf("2000.%04d", n), at.UTC().Format(time.RFC3339), action, key); err != nil {
		t.Fatal(err)
	}
}

// Folded items leave the read in SQL, before its limit: 200 newer ones do
// not push an older open item out.
func TestOpenInboxItems_LeavesFoldedOutBeforeTheLimit(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for i := range 200 {
		insertRuled(t, d, i, now.Add(-time.Duration(i+1)*time.Minute), "fold", "")
	}
	insertRuled(t, d, 900, now.Add(-48*time.Hour), "", "")
	got, err := d.OpenInboxItems(context.Background(), now, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MessageTS != "2000.0900" {
		t.Fatalf("open = %v, want the one item no rule folds", openIDs(got))
	}
}

// Items a rule raises come first, newest first among themselves, and take
// the limit before the others.
func TestOpenInboxItems_TopFirst(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	insertRuled(t, d, 1, now.Add(-time.Hour), "", "")
	insertRuled(t, d, 2, now.Add(-50*time.Hour), "top", "")
	insertRuled(t, d, 3, now.Add(-2*time.Hour), "", "")
	insertRuled(t, d, 4, now.Add(-40*time.Hour), "top", "")
	got, err := d.OpenInboxItems(context.Background(), now, 3)
	if err != nil {
		t.Fatal(err)
	}
	if ids := openIDs(got); !slices.Equal(ids, []int64{4, 2, 1}) {
		t.Fatalf("open = %v, want [4 2 1]", ids)
	}
	if got[0].RuleAction != "top" || got[2].RuleAction != "" {
		t.Errorf("rule actions = %q, %q", got[0].RuleAction, got[2].RuleAction)
	}
}

// The folded read is the open items a rule folds, newest first, each with
// its rule's label ("" when the rule is gone), and how many there are in all.
func TestFoldedInboxItems(t *testing.T) {
	d := openTestDB(t)
	fx := SeedTestOpenItemsFixture(t, d, openItemsFixture)
	if _, err := d.Exec(`INSERT INTO inbox_rules (rule_key, action, label, origin) VALUES ('k1', 'fold', 'Standup bot', 'words')`); err != nil {
		t.Fatal(err)
	}
	insertRuled(t, d, 1, fx.Now.Add(-3*time.Hour), "fold", "k1")
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	ctx := context.Background()
	got, err := FoldedInboxItemsTx(ctx, tx, fx.Now, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(fx.FoldedIDs)+1 || int64(got[0].ID) != fx.FoldedIDs[0] || got[0].RuleLabel != "" || got[1].RuleLabel != "Standup bot" {
		t.Fatalf("folded = %+v", got)
	}
	waiting, folded, err := CountOpenInboxItemsTx(ctx, tx, fx.Now)
	if err != nil {
		t.Fatal(err)
	}
	if waiting != len(fx.OpenIDs) || folded != 2 {
		t.Errorf("counts = %d waiting, %d folded; want %d and 2", waiting, folded, len(fx.OpenIDs))
	}
	if got, err = FoldedInboxItemsTx(ctx, tx, fx.Now, 1); err != nil || len(got) != 1 {
		t.Errorf("limit 1 = %d items, %v", len(got), err)
	}
}

// The rules decide what waits on the owner, not what happened: meeting
// preparation (GetInboxItems), Catch-Up, the track scan and the channel
// statistics see a folded item as they did.
func TestUnchangedReaders_SeeFoldedItems(t *testing.T) {
	d := openTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := d.Exec(`INSERT INTO channels (id, name, type) VALUES ('C001', 'general', 'public')`); err != nil {
		t.Fatal(err)
	}
	insertRuled(t, d, 1, now.Add(-time.Hour), "fold", "")

	items, err := d.GetInboxItems(InboxFilter{})
	if err != nil || len(items) != 1 {
		t.Errorf("GetInboxItems = %d items, %v", len(items), err)
	}
	from, to := now.Add(-2*time.Hour), now
	recap, err := d.ListCatchupInbox(float64(from.Unix()), float64(to.Unix()), 10)
	if err != nil || len(recap) != 1 {
		t.Errorf("ListCatchupInbox = %d items, %v", len(recap), err)
	}
	act, err := d.GetScanActivity(from.Format(time.RFC3339), to.Format(time.RFC3339), 10)
	if err != nil || len(act.Inbox) != 1 {
		t.Errorf("GetScanActivity = %d items, %v", len(act.Inbox), err)
	}
	signals, err := d.GetChannelValueSignals()
	if err != nil || signals["C001"].PendingInboxCount != 1 {
		t.Errorf("GetChannelValueSignals = %+v, %v", signals, err)
	}
}

package db

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// mediaFixtures inserts one parent of every kind: Slack message 1:C1/1.0,
// ext document (5, "p1"), Gmail message (1, "g1"), IMAP message (1, 7, 42),
// chat attachment 1 (an image in conversation 1) and target image 1.
func mediaFixtures(t *testing.T, d *DB) {
	t.Helper()
	mustExecAll(t, d,
		`INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1.0', '1:U1', 'hello')`,
		`INSERT INTO jira_accounts (id, cloud_id) VALUES (1, 'c1')`,
		`INSERT INTO ext_sources (id, provider, jira_account_id, container_key) VALUES (5, 'confluence', 1, 'ENG')`,
		`INSERT INTO ext_documents (source_id, ext_id, kind) VALUES (5, 'p1', 'page')`,
		`INSERT INTO google_accounts (id, email) VALUES (1, 'a@example.com')`,
		`INSERT INTO gmail_messages (account_id, id) VALUES (1, 'g1')`,
		`INSERT INTO email_accounts (id, provider, email_address, host) VALUES (1, 'imap', 'login', 'imap.example.com')`,
		`INSERT INTO imap_messages (account_id, uidvalidity, uid) VALUES (1, 7, 42)`,
		`INSERT INTO chat_conversations (id, created_at, updated_at) VALUES (1, 0, 0)`,
		`INSERT INTO chat_attachments (id, conversation_id, name, mime, size, path, sha256, created_at)
			VALUES (1, 1, 'shot.png', 'image/png', 10, '/tmp/a/shot.png', 'ab', 0)`,
		`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`,
		`INSERT INTO targets (id, text, period_start, period_end, project_id) VALUES (1, 't', '2026-01-01', '2026-12-31', 1)`,
		`INSERT INTO project_target_images (id, project_id, target_id, file_name, mime, size, sha256, path)
			VALUES (1, 1, 1, 'board.png', 'image/png', 10, 'cd', '/tmp/acme/board.png')`,
	)
}

// insertMediaRow inserts one link item on the given parent columns.
func insertMediaRow(t *testing.T, d *DB, parentKind, key, cols, vals string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO media_items (kind, parent_kind, parent_key, locator, scope, content_at, `+cols+`)
		VALUES ('link', ?, ?, 'https://example.com/x', 's', '2099-01-01T00:00:00Z', `+vals+`)`, parentKind, key)
	if err != nil {
		t.Fatalf("insert %s item: %v", parentKind, err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestMigration00156_MediaItems(t *testing.T) {
	d := openTestDB(t)
	start, err := d.MediaStartAt()
	if err != nil {
		t.Fatalf("MediaStartAt: %v", err)
	}
	if start.IsZero() || time.Since(start) > time.Hour {
		t.Fatalf("start_at %v is not the migration time", start)
	}
	mediaFixtures(t, d)

	// the owner-upload triggers recorded one pending item each
	if n := count(t, d, `SELECT COUNT(*) FROM media_items WHERE parent_kind = 'chat' AND chat_attachment_id = 1
			AND status = 'pending' AND kind = 'image' AND scope = 'owner' AND from_owner = 1
			AND locator = '/tmp/a/shot.png' AND parent_key = 'chat:1'`); n != 1 {
		t.Fatalf("chat image items = %d, want 1", n)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM media_items WHERE parent_kind = 'target' AND target_image_id = 1
			AND status = 'pending' AND scope = 'owner' AND from_owner = 1 AND parent_key = 'target:1'
			AND locator = '/tmp/acme/board.png'`); n != 1 {
		t.Fatalf("target image items = %d, want 1", n)
	}
	mustExecAll(t, d,
		`INSERT INTO chat_attachments (id, conversation_id, name, mime, size, path, sha256, created_at)
			VALUES (2, 1, 'notes.txt', 'text/plain', 10, '/tmp/a/notes.txt', 'ef', 0)`,
		`INSERT INTO chat_projects (id, name, created_at, updated_at) VALUES (1, 'p', 0, 0)`,
		`INSERT INTO chat_attachments (id, project_id, name, mime, size, path, sha256, created_at)
			VALUES (3, 1, 'p.png', 'image/png', 10, '/tmp/a/p.png', 'gh', 0)`,
	)
	if n := count(t, d, `SELECT COUNT(*) FROM media_items WHERE chat_attachment_id IN (2, 3)`); n != 0 {
		t.Fatalf("text or project-level attachments created %d items", n)
	}

	// two parents set fails the CHECK
	if _, err := d.Exec(`INSERT INTO media_items (kind, parent_kind, parent_key, locator, scope, content_at,
			slack_channel_id, slack_ts, gmail_account_id, gmail_message_id)
		VALUES ('link', 'slack', 'slack:1:C1:1.0', 'u', 's', 'x', '1:C1', '1.0', 1, 'g1')`); err == nil {
		t.Fatal("an item with two parents was accepted")
	}
	// a parent kind without its columns fails too
	if _, err := d.Exec(`INSERT INTO media_items (kind, parent_kind, parent_key, locator, scope, content_at)
		VALUES ('link', 'slack', 'slack:x', 'u', 's', 'x')`); err == nil {
		t.Fatal("a slack item without its message columns was accepted")
	}

	slackID := insertMediaRow(t, d, "slack", "slack:1:C1:1.0", "slack_channel_id, slack_ts", "'1:C1', '1.0'")
	// an upsert of the message keeps its item
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.UpsertMessageBatch(tx, []Message{{ChannelID: "1:C1", TS: "1.0", UserID: "1:U1", Text: "edited"}}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM media_items WHERE id = ?`, slackID); n != 1 {
		t.Fatal("upserting the message removed its item")
	}

	extID := insertMediaRow(t, d, "confluence", "ext:5:p1", "ext_source_id, ext_id", "5, 'p1'")
	gmailID := insertMediaRow(t, d, "gmail", "gmail:1:g1", "gmail_account_id, gmail_message_id", "1, 'g1'")
	imapID := insertMediaRow(t, d, "imap", "imap:1:7:42", "imap_account_id, imap_uidvalidity, imap_uid", "1, 7, 42")

	cases := []struct {
		name, del, gone string
		id              int64
	}{
		{"messages", `DELETE FROM messages WHERE channel_id = '1:C1' AND ts = '1.0'`, "", slackID},
		{"ext_documents", `DELETE FROM ext_documents WHERE source_id = 5 AND ext_id = 'p1'`, "", extID},
		{"gmail_messages", `DELETE FROM gmail_messages WHERE account_id = 1 AND id = 'g1'`, "", gmailID},
		{"imap_messages", `DELETE FROM imap_messages WHERE account_id = 1 AND uid = 42`, "", imapID},
		{"chat_attachments", `DELETE FROM chat_attachments WHERE id = 1`, "chat_attachment_id = 1", 0},
		{"project_target_images", `DELETE FROM project_target_images WHERE id = 1`, "target_image_id = 1", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q, arg := `SELECT COUNT(*) FROM media_items WHERE id = ?`, any(c.id)
			if c.gone != "" {
				q, arg = `SELECT COUNT(*) FROM media_items WHERE `+c.gone+` OR ? = 0`, any(1)
			}
			if n := count(t, d, q, arg); n != 1 {
				t.Fatalf("before delete: %d items, want 1", n)
			}
			mustExecAll(t, d, c.del)
			if n := count(t, d, q, arg); n != 0 {
				t.Fatalf("deleting the %s parent left %d items", c.name, n)
			}
		})
	}
}

func TestMediaKBDirtyTriggers(t *testing.T) {
	d := openTestDB(t)
	mediaFixtures(t, d)
	key := "slack|slack:thread:1:C1:1.0"
	id := insertMediaRow(t, d, "slack", "slack:1:C1:1.0", "slack_channel_id, slack_ts, kb_source, kb_ref",
		"'1:C1', '1.0', 'slack', 'slack:thread:1:C1:1.0'")
	if got := kbDirtyKeys(t, d); len(got) != 0 {
		t.Fatalf("a pending insert marked kb_dirty: %v", got)
	}
	mustExecAll(t, d, `UPDATE media_items SET status = 'ok', body = 'b1' WHERE id = `+itoa(id))
	if g, ok := kbDirtyKeys(t, d)[key]; !ok || g != 0 {
		t.Fatalf("ok update: kb_dirty = %v", kbDirtyKeys(t, d))
	}
	mustExecAll(t, d, `UPDATE media_items SET body = 'b2' WHERE id = `+itoa(id))
	if g := kbDirtyKeys(t, d)[key]; g != 1 {
		t.Fatalf("second update: gen = %d, want 1", g)
	}
	mustExecAll(t, d, `DELETE FROM media_items WHERE id = `+itoa(id))
	if g := kbDirtyKeys(t, d)[key]; g != 2 {
		t.Fatalf("deleting an ok item: gen = %d, want 2", g)
	}

	mustExecAll(t, d, `DELETE FROM kb_dirty`)
	pending := insertMediaRow(t, d, "slack", "slack:1:C1:1.0", "slack_channel_id, slack_ts, kb_source, kb_ref",
		"'1:C1', '1.0', 'slack', 'slack:thread:1:C1:1.0'")
	mustExecAll(t, d, `DELETE FROM media_items WHERE id = `+itoa(pending))
	noRef := insertMediaRow(t, d, "slack", "slack:1:C1:1.0", "slack_channel_id, slack_ts", "'1:C1', '1.0'")
	mustExecAll(t, d,
		`UPDATE media_items SET status = 'ok', body = 'x' WHERE id = `+itoa(noRef),
		`DELETE FROM media_items WHERE id = `+itoa(noRef))
	if got := kbDirtyKeys(t, d); len(got) != 0 {
		t.Fatalf("a pending delete or an item without kb_ref marked: %v", got)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func slackParent(at time.Time) MediaParent {
	return MediaParent{Kind: "slack", SlackChannelID: "1:C1", SlackTS: "1.0", ContentAt: at}
}

func TestRecordMedia(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	start, err := d.MediaStartAt()
	if err != nil {
		t.Fatal(err)
	}

	old := slackParent(start.Add(-time.Minute))
	n, err := RecordMedia(ctx, d, old, []MediaFound{{Kind: "image", Locator: "F0"}})
	if err != nil || n != 0 {
		t.Fatalf("old content: n=%d err=%v, want 0, nil", n, err)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items WHERE parent_kind = 'slack'`); c != 0 {
		t.Fatalf("old content recorded %d rows", c)
	}

	p := slackParent(start.Add(time.Minute))
	p.FromOwner = true
	found := []MediaFound{
		{Kind: "image", Locator: "F3", ContentKey: "sha256:a"},
		{Kind: "image", Locator: "F4"},
		{Kind: "image", Locator: "F1", Name: "x.png", MediaType: "image/png", Size: 4096},
		{Kind: "image", Locator: "F2", Status: "skipped_type"},
	}
	if n, err := RecordMedia(ctx, d, p, found); err != nil || n != 4 {
		t.Fatalf("first record: n=%d err=%v", n, err)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items WHERE parent_key = 'slack:1:C1:1.0'
			AND scope = 'slack:1' AND from_owner = 1 AND slack_channel_id = '1:C1' AND slack_ts = '1.0'`); c != 4 {
		t.Fatalf("scope/from_owner/parent columns: %d rows match, want 4", c)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items WHERE locator = 'F2' AND status = 'skipped_type'`); c != 1 {
		t.Fatal("skipped_type row not terminal")
	}
	if _, err := RecordMedia(ctx, d, p, []MediaFound{{Kind: "image", Locator: "u", Status: "ok"}}); err == nil {
		t.Fatal("a found status other than skipped_type was accepted")
	}

	mustExecAll(t, d, `UPDATE media_items SET status = 'ok', body = 'kept' WHERE locator = 'F3'`)
	// re-record without replaceKinds: nothing deleted, the ok row kept
	if n, err := RecordMedia(ctx, d, p, found[:1]); err != nil || n != 0 {
		t.Fatalf("re-record: n=%d err=%v", n, err)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items WHERE parent_kind = 'slack'`); c != 4 {
		t.Fatalf("re-record without replaceKinds left %d rows, want 4", c)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items WHERE locator = 'F3'
			AND status = 'ok' AND body = 'kept'`); c != 1 {
		t.Fatal("re-record changed an ok row")
	}
	// replaceKinds "image": the images no longer found go, the found one stays
	if _, err := RecordMedia(ctx, d, p, found[:1], "image"); err != nil {
		t.Fatal(err)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items WHERE locator IN ('F1', 'F2', 'F4')`); c != 0 {
		t.Fatal("replaceKinds kept an image no longer found")
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items WHERE locator = 'F3' AND body = 'kept'`); c != 1 {
		t.Fatal("replaceKinds removed an image still found")
	}
	// replacing with nothing found removes every row of the kind
	if _, err := RecordMedia(ctx, d, p, nil, "image"); err != nil {
		t.Fatal(err)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items WHERE kind = 'image' AND parent_kind = 'slack'`); c != 0 {
		t.Fatalf("replaceKinds image with none found left %d", c)
	}

	// pending listing never shows the skipped_type row
	items, err := d.ListPendingMedia(ctx, true, time.Now(), MediaCursor{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Status == "skipped_type" {
			t.Fatal("skipped_type row listed")
		}
	}

	// other parent kinds: key and scope
	for _, c := range []struct {
		p          MediaParent
		key, scope string
	}{
		{MediaParent{Kind: "confluence", ExtSourceID: 5, ExtID: "p1"}, "ext:5:p1", "ext:5"},
		{MediaParent{Kind: "gmail", GmailAccountID: 1, GmailMessageID: "g1"}, "gmail:1:g1", "gmail:1"},
		{MediaParent{Kind: "imap", IMAPAccountID: 1, IMAPUIDValidity: 7, IMAPUID: 42}, "imap:1:7:42", "imap:1"},
	} {
		c.p.ContentAt = start.Add(time.Minute)
		if c.p.Key() != c.key || c.p.Scope() != c.scope {
			t.Fatalf("%s: key %q scope %q", c.p.Kind, c.p.Key(), c.p.Scope())
		}
		if n, err := RecordMedia(ctx, d, c.p, []MediaFound{{Kind: "image", Locator: "att"}}); err != nil || n != 1 {
			t.Fatalf("%s: n=%d err=%v", c.p.Kind, n, err)
		}
	}
}

func TestListPendingMedia(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d) // chat 1 and target 1: owner rows, ids 1 and 2
	start, err := d.MediaStartAt()
	if err != nil {
		t.Fatal(err)
	}
	p := slackParent(start.Add(time.Minute))
	if _, err := RecordMedia(ctx, d, p, []MediaFound{
		{Kind: "image", Locator: "F0"},
		{Kind: "image", Locator: "F1"},
	}); err != nil {
		t.Fatal(err)
	}
	mustExecAll(t, d, `UPDATE media_items SET status = 'unavailable' WHERE locator = 'F1'`)
	mustExecAll(t, d, `INSERT INTO messages (channel_id, ts, user_id) VALUES ('1:C1', '2.0', '1:U1')`)
	own := MediaParent{Kind: "slack", SlackChannelID: "1:C1", SlackTS: "2.0", ContentAt: start.Add(time.Minute), FromOwner: true}
	if _, err := RecordMedia(ctx, d, own, []MediaFound{{Kind: "image", Locator: "F9"}}); err != nil {
		t.Fatal(err)
	}

	locs := func(visionOK bool) []string {
		t.Helper()
		var out []string
		cur := MediaCursor{}
		for {
			items, err := d.ListPendingMedia(ctx, visionOK, time.Now(), cur, 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) == 0 {
				return out
			}
			for _, it := range items {
				out = append(out, it.Locator)
			}
			last := items[len(items)-1]
			cur = MediaCursor{FromOwner: last.FromOwner, ID: last.ID}
		}
	}
	got := locs(false)
	want := []string{"/tmp/a/shot.png", "/tmp/acme/board.png", "F9", "F0"}
	if !equalStrings(got, want) {
		t.Fatalf("visionOK=false: %v, want %v", got, want)
	}
	got = locs(true)
	want = []string{"/tmp/a/shot.png", "/tmp/acme/board.png", "F9", "F0", "F1"}
	if !equalStrings(got, want) {
		t.Fatalf("visionOK=true: %v, want %v", got, want)
	}

	// moving start_at past the rows hides them
	if err := d.SetMediaStartAt(start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if moved, _ := d.MediaStartAt(); !moved.Equal(start.Add(time.Hour).Truncate(time.Second)) {
		t.Fatalf("start_at %v after SetMediaStartAt", moved)
	}
	if got := locs(true); len(got) != 0 {
		t.Fatalf("rows below start_at listed: %v", got)
	}
	if _, err := d.ListPendingMedia(ctx, true, time.Now(), MediaCursor{}, 0); err == nil {
		t.Fatal("a zero limit was accepted")
	}
}

// heldMediaFixtures records one new image per parent kind but target (whose
// row, like the chat one, comes from the upload trigger).
func heldMediaFixtures(t *testing.T, d *DB) {
	t.Helper()
	mediaFixtures(t, d)
	start, err := d.MediaStartAt()
	if err != nil {
		t.Fatal(err)
	}
	at := start.Add(time.Minute)
	for _, p := range []MediaParent{
		slackParent(at),
		{Kind: "confluence", ExtSourceID: 5, ExtID: "p1", ContentAt: at},
		{Kind: "gmail", GmailAccountID: 1, GmailMessageID: "g1", ContentAt: at},
		{Kind: "imap", IMAPAccountID: 1, IMAPUIDValidity: 7, IMAPUID: 42, ContentAt: at},
	} {
		if _, err := RecordMedia(context.Background(), d, p, []MediaFound{{Kind: "image", Locator: "att"}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestListPendingMedia_LeavesHiddenKindsOut(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	heldMediaFixtures(t, d)

	for _, c := range []struct {
		hidden, want []string
	}{
		{nil, []string{"chat", "target", "slack", "confluence", "gmail", "imap"}},
		{[]string{"slack"}, []string{"chat", "target", "confluence", "gmail", "imap"}},
		{[]string{"gmail", "imap"}, []string{"chat", "target", "slack", "confluence"}},
	} {
		items, err := d.ListPendingMedia(ctx, true, time.Now(), MediaCursor{}, 100, c.hidden...)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, it := range items {
			got = append(got, it.ParentKind)
		}
		if !equalStrings(got, c.want) {
			t.Errorf("hidden %v: %v, want %v", c.hidden, got, c.want)
		}
	}

	// The limit counts listed rows, and the cursor still works.
	items, err := d.ListPendingMedia(ctx, true, time.Now(), MediaCursor{}, 3, "slack")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || items[2].ParentKind != "confluence" {
		t.Fatalf("first page: %+v", items)
	}
	last := items[2]
	items, err = d.ListPendingMedia(ctx, true, time.Now(), MediaCursor{FromOwner: last.FromOwner, ID: last.ID}, 3, "slack")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].ParentKind != "gmail" {
		t.Fatalf("second page: %+v", items)
	}
}

func TestCountHeldMedia(t *testing.T) {
	d := openTestDB(t)
	heldMediaFixtures(t, d)
	held := func(kinds ...string) int {
		t.Helper()
		n, err := d.CountHeldMedia(kinds)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	if n := held("slack"); n != 1 {
		t.Fatalf("slack: %d, want 1", n)
	}
	if n := held("gmail", "imap"); n != 2 {
		t.Fatalf("mail: %d, want 2", n)
	}
	if n := held(); n != 0 {
		t.Fatalf("no kinds: %d, want 0", n)
	}

	// Waiting for vision or deferred is still waiting work.
	mustExecAll(t, d, `UPDATE media_items SET status = 'unavailable', next_try_at = '2099-01-01T00:00:00Z' WHERE parent_kind = 'slack'`)
	if n := held("slack"); n != 1 {
		t.Fatalf("unavailable and deferred: %d, want 1", n)
	}
	for _, status := range []string{"ok", "failed", "skipped_junk"} {
		mustExecAll(t, d, `UPDATE media_items SET status = '`+status+`' WHERE parent_kind = 'gmail'`)
		if n := held("gmail", "imap"); n != 1 {
			t.Fatalf("a %s row counted: %d, want 1", status, n)
		}
	}

	// A row older than the start mark is never described, so it does not wait.
	start, err := d.MediaStartAt()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetMediaStartAt(start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := held("slack", "imap"); n != 0 {
		t.Fatalf("rows below start_at counted: %d", n)
	}
}

func equalStrings(a, b []string) bool {
	return slices.Equal(a, b)
}

func TestFindDescribedMedia_ScopedByAccount(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	start, _ := d.MediaStartAt()
	if _, err := RecordMedia(ctx, d, slackParent(start.Add(time.Minute)),
		[]MediaFound{{Kind: "image", Locator: "F1", ContentKey: "sha256:aa"}}); err != nil {
		t.Fatal(err)
	}
	if got, err := d.FindDescribedMedia(ctx, "sha256:aa", "slack:1"); err != nil || got != nil {
		t.Fatalf("a pending row was found: %v %v", got, err)
	}
	mustExecAll(t, d, `UPDATE media_items SET status = 'ok', title = 'T', body = 'B', keys_json = '["K1"]' WHERE locator = 'F1'`)
	got, err := d.FindDescribedMedia(ctx, "sha256:aa", "slack:1")
	if err != nil || got == nil {
		t.Fatalf("ok row in scope not found: %v %v", got, err)
	}
	if got.Title != "T" || got.Body != "B" || len(got.Keys) != 1 || got.Keys[0] != "K1" || got.Scope != "slack:1" {
		t.Fatalf("found row: %+v", got)
	}
	if other, err := d.FindDescribedMedia(ctx, "sha256:aa", "slack:2"); err != nil || other != nil {
		t.Fatalf("found across accounts: %v %v", other, err)
	}
}

func mediaRow(t *testing.T, d *DB, id int64) MediaItem {
	t.Helper()
	it, err := d.getMediaItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return *it
}

func TestFailMedia_FinalOnThirdAttempt(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	for i := 1; i <= 3; i++ {
		final, err := d.FailMedia(ctx, 1, "timeout", 3)
		if err != nil {
			t.Fatal(err)
		}
		if final != (i == 3) {
			t.Fatalf("attempt %d: final = %v", i, final)
		}
		it := mediaRow(t, d, 1)
		if it.Attempts != i {
			t.Fatalf("attempt %d: attempts = %d", i, it.Attempts)
		}
		wantStatus := "pending"
		if i == 3 {
			wantStatus = "failed"
		}
		if it.Status != wantStatus {
			t.Fatalf("attempt %d: status %q, want %q", i, it.Status, wantStatus)
		}
	}
	if _, err := d.FailMedia(ctx, 999, "timeout", 3); err == nil {
		t.Fatal("failing a missing row succeeded")
	}
}

func TestFailMedia_StoresOnlyClass(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	if _, err := d.FailMedia(ctx, 1, "timeout", 3); err != nil {
		t.Fatal(err)
	}
	if it := mediaRow(t, d, 1); it.Error != "timeout" {
		t.Fatalf("error = %q", it.Error)
	}
	before := mediaRow(t, d, 1)
	for _, bad := range []string{"https://x.example/?token=a", "dial tcp: refused", "", "TIMEOUT"} {
		if _, err := d.FailMedia(ctx, 1, bad, 3); err == nil {
			t.Fatalf("class %q accepted", bad)
		}
		if bad != "" { // an empty class is a success result for FinishMedia
			if err := d.FinishMedia(ctx, 1, MediaResult{Status: "unreachable", ErrorClass: bad}); err == nil {
				t.Fatalf("FinishMedia class %q accepted", bad)
			}
		}
		if after := mediaRow(t, d, 1); after.Error != before.Error || after.Attempts != before.Attempts || after.Status != before.Status {
			t.Fatalf("class %q changed the row: %+v", bad, after)
		}
	}
}

func TestFinishMedia(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	err := d.FinishMedia(ctx, 1, MediaResult{
		Status: "ok", ContentKey: "sha256:bb", Title: "T", Body: "B", ImageText: "X K1",
		Keys: []string{"K1"}, KBSource: "slack", KBRef: "slack:thread:1:C1:1.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	it := mediaRow(t, d, 1)
	if it.Status != "ok" || it.ContentKey != "sha256:bb" || it.Kind != "image" || it.Title != "T" ||
		it.Body != "B" || it.ImageText != "X K1" || len(it.Keys) != 1 || it.KBRef != "slack:thread:1:C1:1.0" ||
		it.KBSource != "slack" || it.DescribedAt == "" || it.Error != "" {
		t.Fatalf("finished row: %+v", it)
	}
	if g, ok := kbDirtyKeys(t, d)["slack|slack:thread:1:C1:1.0"]; !ok || g != 0 {
		t.Fatalf("FinishMedia did not mark kb_dirty: %v", kbDirtyKeys(t, d))
	}
	// an empty ContentKey keeps the stored one
	if err := d.FinishMedia(ctx, 1, MediaResult{Status: "too_large", ErrorClass: "too_large"}); err != nil {
		t.Fatal(err)
	}
	if it := mediaRow(t, d, 1); it.ContentKey != "sha256:bb" || it.Status != "too_large" || it.Error != "too_large" {
		t.Fatalf("second finish: %+v", it)
	}
	if it := mediaRow(t, d, 1); it.KBSource != "slack" || it.KBRef != "slack:thread:1:C1:1.0" {
		t.Fatalf("an empty KBRef dropped the stored document: %+v", it)
	}
	if err := d.FinishMedia(ctx, 999, MediaResult{Status: "ok"}); err == nil {
		t.Fatal("finishing a missing row succeeded")
	}
}

func TestMediaKBDirty_MovedRefMarksOldDocument(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	if err := d.FinishMedia(ctx, 1, MediaResult{Status: "ok", Body: "B", KBSource: "slack", KBRef: "slack:day:1:C1:2026-10-25"}); err != nil {
		t.Fatal(err)
	}
	mustExecAll(t, d, `DELETE FROM kb_dirty`)
	if err := d.FinishMedia(ctx, 1, MediaResult{Status: "ok", Body: "B", KBSource: "slack", KBRef: "slack:thread:1:C1:1.0"}); err != nil {
		t.Fatal(err)
	}
	got := kbDirtyKeys(t, d)
	for _, k := range []string{"slack|slack:day:1:C1:2026-10-25", "slack|slack:thread:1:C1:1.0"} {
		if _, ok := got[k]; !ok {
			t.Fatalf("moving the ref did not mark %s: %v", k, got)
		}
	}
	// a plain kb_ref change on an ok row marks both too
	mustExecAll(t, d, `DELETE FROM kb_dirty`, `UPDATE media_items SET kb_ref = 'slack:thread:1:C1:9.0' WHERE id = 1`)
	got = kbDirtyKeys(t, d)
	for _, k := range []string{"slack|slack:thread:1:C1:1.0", "slack|slack:thread:1:C1:9.0"} {
		if _, ok := got[k]; !ok {
			t.Fatalf("a kb_ref update did not mark %s: %v", k, got)
		}
	}
	// a pending row's ref change marks nothing
	mustExecAll(t, d, `DELETE FROM kb_dirty`, `UPDATE media_items SET kb_ref = 'slack:thread:1:C1:3.0' WHERE id = 2`)
	if got := kbDirtyKeys(t, d); len(got) != 0 {
		t.Fatalf("a pending row's ref change marked: %v", got)
	}
}

func TestRecordMedia_RefusesZeroContentAt(t *testing.T) {
	d := openTestDB(t)
	mediaFixtures(t, d)
	p := MediaParent{Kind: "slack", SlackChannelID: "1:C1", SlackTS: "1.0"}
	if _, err := RecordMedia(context.Background(), d, p, []MediaFound{{Kind: "image", Locator: "F1"}}); err == nil {
		t.Fatal("a zero ContentAt was accepted")
	}
}

func TestDeferMedia_HidesRowUntilItsTime(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	mustExecAll(t, d, `DELETE FROM media_items`) // only the row under test
	start, err := d.MediaStartAt()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordMedia(ctx, d, slackParent(start.Add(time.Minute)), []MediaFound{{Kind: "image", Locator: "F1"}}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := d.QueryRow(`SELECT id FROM media_items WHERE locator = 'F1'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := d.DeferMedia(ctx, id, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		at   time.Time
		want int
	}{{now, 0}, {now.Add(59 * time.Minute), 0}, {now.Add(time.Hour), 1}} {
		items, err := d.ListPendingMedia(ctx, true, c.at, MediaCursor{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != c.want {
			t.Fatalf("at %v: %d rows listed, want %d", c.at, len(items), c.want)
		}
		if c.want == 1 && !MediaListable(items[0], true, c.at) {
			t.Fatal("a listed row is not MediaListable")
		}
	}
	it, err := d.getMediaItem(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if MediaListable(*it, true, now) {
		t.Fatal("a deferred row is MediaListable before its time")
	}
}

// insertLinkMediaRows inserts, by direct SQL as a stale binary would, the
// rows Watchtower never keeps — a pending link, an 'ok' link rendered into
// a Slack thread document and a pending external "url:" image — next to a
// pending Slack-file image F1 and a Confluence attachment image.
func insertLinkMediaRows(t *testing.T, d *DB) {
	t.Helper()
	mustExecAll(t, d, `DELETE FROM media_items`)
	const slack = `slack_channel_id, slack_ts, parent_kind, parent_key, scope, content_at,
		kind, locator, status, kb_source, kb_ref) VALUES ('1:C1', '1.0', 'slack', 'slack:1:C1:1.0', 'slack:1', '2099-01-01T00:00:00Z', `
	const ext = `ext_source_id, ext_id, parent_kind, parent_key, scope, content_at,
		kind, locator, status, kb_source, kb_ref) VALUES (5, 'p1', 'confluence', 'ext:5:p1', 'ext:5', '2099-01-01T00:00:00Z', `
	mustExecAll(t, d,
		`INSERT INTO media_items (`+slack+`'link', 'url:example.com/a', 'pending', '', '')`,
		`INSERT INTO media_items (`+slack+`'link', 'url:example.com/b', 'ok', 'slack', 'slack:thread:1:C1:1.0')`,
		`INSERT INTO media_items (`+ext+`'image', 'url:example.com/pic.png', 'pending', '', '')`,
		// each arm of the predicate alone: a link with no "url:" prefix, and
		// a mixed-case "URL:" image (LIKE is ASCII case-insensitive)
		`INSERT INTO media_items (`+slack+`'link', 'https://example.com/x', 'pending', '', '')`,
		`INSERT INTO media_items (`+ext+`'image', 'URL:example.com/Pic.png', 'pending', '', '')`,
		`INSERT INTO media_items (`+slack+`'image', 'F1', 'pending', '', '')`,
		`INSERT INTO media_items (`+ext+`'image', 'att:diagram.png', 'pending', '', '')`,
	)
	mustExecAll(t, d, `DELETE FROM kb_dirty`)
}

func mediaLocators(t *testing.T, d *DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT locator FROM media_items ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// A dropped link or "url:" image leaves a warning with the parent and the
// count (never the URL), so a discovery that still finds links shows in the
// daemon log, whose default level hides debug lines.
func TestRecordMedia_LogsDroppedLinksAtWarn(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	start, err := d.MediaStartAt()
	if err != nil {
		t.Fatal(err)
	}
	p := slackParent(start.Add(time.Minute))
	if _, err := RecordMedia(ctx, d, p, []MediaFound{{Kind: "image", Locator: "F9", MediaType: "image/png"}}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("a batch with no link logged: %s", buf.String())
	}
	if _, err := RecordMedia(ctx, d, p, []MediaFound{
		{Kind: "link", Locator: "url:example.com/a"},
		{Kind: "image", Locator: "url:example.com/pic.png"},
	}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "dropped=2") ||
		!strings.Contains(out, p.Key()) || strings.Contains(out, "example.com") {
		t.Fatalf("log line = %q, want a warning with the parent and dropped=2, no URL", out)
	}
}

// KB-04: Watchtower never opens a link from synced content, so no link row
// and no external "url:" image row is ever written.
func TestRecordMedia_RefusesLinksAndURLImages(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	mustExecAll(t, d, `DELETE FROM media_items`)
	start, err := d.MediaStartAt()
	if err != nil {
		t.Fatal(err)
	}
	p := slackParent(start.Add(time.Minute))
	n, err := RecordMedia(ctx, d, p, []MediaFound{
		{Kind: "link", Locator: "url:example.com/a", ContentKey: "url:example.com/a"},
		{Kind: "image", Locator: "url:example.com/pic.png", FetchURL: "https://example.com/pic.png"},
		{Kind: "image", Locator: "F1", Name: "x.png", MediaType: "image/png"},
		{Kind: "link", Locator: "url:example.com/b", Status: "skipped_type"},
		// each arm alone: a link with no "url:" prefix, a mixed-case "URL:" image
		{Kind: "link", Locator: "https://example.com/x"},
		{Kind: "image", Locator: "URL:example.com/Pic.png", MediaType: "image/png"},
	})
	if err != nil || n != 1 {
		t.Fatalf("mixed batch: n=%d err=%v, want 1, nil", n, err)
	}
	if got := mediaLocators(t, d); !equalStrings(got, []string{"F1"}) {
		t.Fatalf("rows written: %v, want only the file image", got)
	}
	// a batch of links only writes nothing and is not an error
	if n, err := RecordMedia(ctx, d, p, []MediaFound{{Kind: "link", Locator: "url:example.com/c"}}); err != nil || n != 0 {
		t.Fatalf("links only: n=%d err=%v, want 0, nil", n, err)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items`); c != 1 {
		t.Fatalf("links-only batch left %d rows, want 1", c)
	}
	// replaceKinds "link" still clears a parent's legacy link rows
	mustExecAll(t, d, `INSERT INTO media_items (slack_channel_id, slack_ts, kind, locator, parent_kind, parent_key, scope, content_at)
		VALUES ('1:C1', '1.0', 'link', 'url:example.com/old', 'slack', 'slack:1:C1:1.0', 'slack:1', '2099-01-01T00:00:00Z')`)
	if _, err := RecordMedia(ctx, d, p, []MediaFound{{Kind: "link", Locator: "url:example.com/old"}}, "link"); err != nil {
		t.Fatal(err)
	}
	if got := mediaLocators(t, d); !equalStrings(got, []string{"F1"}) {
		t.Fatalf("after replaceKinds link: %v, want only F1", got)
	}
}

func TestSweepLinkMedia(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	insertLinkMediaRows(t, d)
	n, err := d.SweepLinkMedia(ctx)
	if err != nil || n != 5 {
		t.Fatalf("sweep: n=%d err=%v, want 5, nil", n, err)
	}
	if got := mediaLocators(t, d); !equalStrings(got, []string{"F1", "att:diagram.png"}) {
		t.Fatalf("left after sweep: %v", got)
	}
	// the deleted ok link's document is re-rendered without its section
	if got := kbDirtyKeys(t, d); len(got) != 1 || got["slack|slack:thread:1:C1:1.0"] != 0 {
		t.Fatalf("kb_dirty after sweep: %v", got)
	}
	if n, err := d.SweepLinkMedia(ctx); err != nil || n != 0 {
		t.Fatalf("second sweep: n=%d err=%v, want 0, nil", n, err)
	}
}

func TestListPendingMedia_NeverListsLinkRows(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	insertLinkMediaRows(t, d)
	items, err := d.ListPendingMedia(ctx, true, time.Now(), MediaCursor{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Locator)
	}
	if !equalStrings(got, []string{"F1", "att:diagram.png"}) {
		t.Fatalf("listed %v, want only the file images", got)
	}
}

func TestFinishMedia_RefusesLinkKind(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d)
	if err := d.FinishMedia(ctx, 1, MediaResult{Status: "ok", Kind: "link", Body: "B"}); err == nil {
		t.Fatal("a result turning the row into a link was accepted")
	}
	if it := mediaRow(t, d, 1); it.Kind != "image" || it.Status != "pending" {
		t.Fatalf("refused result changed the row: %+v", it)
	}
}

// The daemon sweeps on every media cycle, so a table with nothing to sweep
// must not take the write lock: on a query_only handle any write statement
// is refused, even a DELETE that would match no row.
func TestSweepLinkMedia_CleanTableDoesNotWrite(t *testing.T) {
	ctx := context.Background()
	d := openTestDB(t)
	mediaFixtures(t, d) // only file images: the chat and target uploads
	if err := d.SetReadOnly(); err != nil {
		t.Fatal(err)
	}
	if n, err := d.SweepLinkMedia(ctx); err != nil || n != 0 {
		t.Fatalf("clean sweep on a read-only handle: n=%d err=%v, want 0, nil", n, err)
	}
	if c := count(t, d, `SELECT COUNT(*) FROM media_items`); c != 2 {
		t.Fatalf("clean sweep left %d rows, want 2", c)
	}
}

// TestMigration00233_WatchmanChatImagesAreNotMedia: a Watchman goal chat's
// image is that turn's input, not knowledge — no media_items row; a main
// chat's image (and any other chat's) still becomes one.
func TestMigration00233_WatchmanChatImagesAreNotMedia(t *testing.T) {
	d := openTestDB(t)
	mustExecAll(t, d,
		`INSERT INTO chat_conversations (id, created_at, updated_at) VALUES (1, 0, 0)`,
		`INSERT INTO chat_conversations (id, context_type, context_id, created_at, updated_at) VALUES (2, '`+WatchmanGoalContextType+`', '7', 0, 0)`,
		`INSERT INTO chat_conversations (id, context_type, context_id, created_at, updated_at) VALUES (3, 'inbox_tuning', '3', 0, 0)`,
		`INSERT INTO chat_attachments (id, conversation_id, name, mime, size, path, sha256, created_at)
			VALUES (1, 1, 'main.png', 'image/png', 10, '/tmp/a/main.png', 'ab', 0)`,
		`INSERT INTO chat_attachments (id, conversation_id, name, mime, size, path, sha256, created_at)
			VALUES (2, 2, 'goal.png', 'image/png', 10, '/tmp/a/goal.png', 'cd', 0)`,
		`INSERT INTO chat_attachments (id, conversation_id, name, mime, size, path, sha256, created_at)
			VALUES (3, 3, 'tune.jpg', 'image/jpeg', 10, '/tmp/a/tune.jpg', 'ef', 0)`,
	)
	if n := count(t, d, `SELECT COUNT(*) FROM media_items WHERE chat_attachment_id = 2`); n != 0 {
		t.Fatalf("a Watchman chat image made %d media items, want 0", n)
	}
	if n := count(t, d, `SELECT COUNT(*) FROM media_items WHERE chat_attachment_id IN (1, 3)`); n != 2 {
		t.Fatalf("main and other chat images made %d media items, want 2", n)
	}
}

// TestMigration00240_ConsoleImagesNotMedia: after 00240 a project console
// chat's image is that turn's input like a goal chat's — no media_items row;
// a main chat's image still becomes one. Down restores 00233's trigger: the
// console image is media again, the goal image still is not.
func TestMigration00240_ConsoleImagesNotMedia(t *testing.T) {
	d := openTestDB(t)
	mustExecAll(t, d,
		`INSERT INTO chat_conversations (id, created_at, updated_at) VALUES (1, 0, 0)`,
		`INSERT INTO chat_conversations (id, context_type, context_id, created_at, updated_at) VALUES (2, '`+WatchmanGoalContextType+`', '7', 0, 0)`,
		`INSERT INTO chat_conversations (id, context_type, context_id, created_at, updated_at) VALUES (3, '`+OrchestratorContextType+`', '4', 0, 0)`,
	)
	insert := func(id, conv int) {
		t.Helper()
		mustExecAll(t, d, fmt.Sprintf(`INSERT INTO chat_attachments (id, conversation_id, name, mime, size, path, sha256, created_at)
			VALUES (%d, %d, 'a.png', 'image/png', 10, '/tmp/a/%d.png', 'ab%d', 0)`, id, conv, id, id))
	}
	media := func(id int) int {
		t.Helper()
		return count(t, d, fmt.Sprintf(`SELECT COUNT(*) FROM media_items WHERE chat_attachment_id = %d`, id))
	}
	insert(1, 1)
	insert(2, 2)
	insert(3, 3)
	if media(1) != 1 || media(2) != 0 || media(3) != 0 {
		t.Fatalf("up: main %d, goal %d, console %d media items; want 1, 0, 0", media(1), media(2), media(3))
	}

	if err := gooseDownTo(d.DB, "migrations", 239); err != nil {
		t.Fatal(err)
	}
	insert(4, 2)
	insert(5, 3)
	if media(4) != 0 || media(5) != 1 {
		t.Fatalf("down: goal %d, console %d media items; want 0, 1", media(4), media(5))
	}
	if err := gooseUp(d.DB, "migrations"); err != nil {
		t.Fatal(err)
	}
}

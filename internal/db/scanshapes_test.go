package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"watchtower/internal/dbfile"
)

// smallBenchParams is a run small enough for a unit test that still has
// every feature the scans depend on.
func smallBenchParams(seed int64) BenchParams {
	p := DefaultBenchParams()
	p.Seed, p.Accounts, p.Channels, p.Users, p.Messages = seed, 2, 12, 40, 3000
	p.MentionRate, p.LinkRate = 0.05, 0.02
	return p
}

func generateSmall(t *testing.T, seed int64) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bench.db")
	owner, err := GenerateBenchDB(context.Background(), path, smallBenchParams(seed))
	if err != nil {
		t.Fatalf("GenerateBenchDB: %v", err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d, owner
}

func TestScanShapesForBench_AreProductionSQL(t *testing.T) {
	if PendingMentionsStoredSQLForBench != pendingMentionsStoredSQL {
		t.Error("PendingMentionsStoredSQLForBench is not FindPendingMentions's query")
	}
	if !reflect.DeepEqual(PendingMentionsArgsForBench(1, "1:U0OWNER", 5), pendingMentionsArgs(1, "1:U0OWNER", 5)) {
		t.Error("PendingMentionsArgsForBench binds differently from FindPendingMentions")
	}
	for _, prefilter := range []bool{true, false} {
		if ChannelStatsSQLForBench(prefilter) != channelStatsSQL(prefilter) {
			t.Errorf("ChannelStatsSQLForBench(%v) is not GetChannelStats's query", prefilter)
		}
		if !reflect.DeepEqual(ChannelStatsArgsForBench("1:U0OWNER", prefilter), channelStatsArgs("1:U0OWNER", prefilter)) {
			t.Errorf("ChannelStatsArgsForBench(%v) binds differently from GetChannelStats", prefilter)
		}
	}
	if DesktopChannelStatsSQLForBench(true) == "" {
		t.Fatal("channel_stats_desktop.sql is not embedded")
	}

	// Run through the exports, they return what production returns.
	d, raw := generateSmall(t, 1)
	owner := "1:" + raw
	since := float64(benchNow().Add(-30 * 24 * time.Hour).Unix())
	want, err := d.FindPendingMentions(1, owner, since)
	if err != nil {
		t.Fatal(err)
	}
	if len(want) == 0 {
		t.Fatal("no pending mentions in the window: the comparison proves nothing")
	}
	got := func() []string {
		var out []string
		rows, err := d.Query(PendingMentionsStoredSQLForBench, PendingMentionsArgsForBench(1, owner, since)...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var ch, ts, thread, user, text, link string
			var tsUnix, syncedAt float64
			if err := rows.Scan(&ch, &ts, &thread, &user, &text, &link, &tsUnix, &syncedAt); err != nil {
				t.Fatal(err)
			}
			out = append(out, ch+"/"+ts)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}()
	var wantKeys []string
	for _, c := range want {
		wantKeys = append(wantKeys, c.ChannelID+"/"+c.MessageTS)
	}
	if !slices.Equal(got, wantKeys) {
		t.Errorf("bench mentions = %d rows, FindPendingMentions = %d", len(got), len(wantKeys))
	}

	stats, err := d.GetChannelStats(owner)
	if err != nil {
		t.Fatal(err)
	}
	var wantStats []string
	for _, s := range stats {
		wantStats = append(wantStats, fmt.Sprintf("%s %d %d %d %d", s.ChannelID, s.TotalMsgs, s.UserMsgs, s.BotMsgs, s.Mentions))
	}
	for _, prefilter := range []bool{true, false} {
		goStats := statsKeys(t, d, ChannelStatsSQLForBench(prefilter), ChannelStatsArgsForBench(owner, prefilter))
		if !slices.Equal(goStats, wantStats) {
			t.Errorf("bench Go stats (prefilter %v) differ from GetChannelStats:\n got %v\nwant %v", prefilter, goStats, wantStats)
		}
	}
	// The Desktop twin returns the same channels and counts.
	for _, prefilter := range []bool{true, false} {
		q := DesktopChannelStatsSQLForBench(prefilter)
		if q == "" {
			t.Fatalf("Desktop stats SQL (prefilter %v) is missing from testdata", prefilter)
		}
		if got := statsKeys(t, d, q, DesktopChannelStatsArgsForBench(owner, prefilter)); !slices.Equal(got, wantStats) {
			t.Errorf("Desktop stats (prefilter %v) differ from GetChannelStats:\n got %v\nwant %v", prefilter, got, wantStats)
		}
	}
}

// statsKeys runs a channel-stats query and reads "id total user bot
// mentions" per row; both the Go and the Desktop shapes start with the
// channel's six columns, then those four counts (the Desktop's bot ratio
// between bot and mentions).
func statsKeys(t *testing.T, d *DB, q string, args []any) []string {
	t.Helper()
	rows, err := d.Query(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	mentionCol := 9
	if len(cols) > 9 && cols[9] == "bot_ratio" {
		mentionCol = 10
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%v %v %v %v %v", vals[0], vals[6], vals[7], vals[8], vals[mentionCol]))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// pinBenchNow fixes the generator's clock for the test.
func pinBenchNow(t *testing.T) {
	t.Helper()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	prev := benchNow
	benchNow = func() time.Time { return at }
	t.Cleanup(func() { benchNow = prev })
}

// benchFingerprint is the row counts of the generated tables and a checksum
// of every messages row.
func benchFingerprint(t *testing.T, d *DB) string {
	t.Helper()
	h := sha256.New()
	for _, table := range []string{"slack_accounts", "users", "channels", "messages", "messages_fts", "digests", "kb_dirty"} {
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(h, "%s=%d\n", table, n)
	}
	rows, err := d.Query(`SELECT rowid, channel_id, ts, user_id, text, COALESCE(thread_ts, ''), is_deleted, permalink, synced_at
		FROM messages ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, deleted int64
		var ch, ts, user, text, thread, link string
		var synced float64
		if err := rows.Scan(&id, &ch, &ts, &user, &text, &thread, &deleted, &link, &synced); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(h, "%d|%s|%s|%s|%s|%s|%d|%s|%v\n", id, ch, ts, user, text, thread, deleted, link, synced)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestGenerateBenchDB_Deterministic(t *testing.T) {
	pinBenchNow(t)
	a, _ := generateSmall(t, 7)
	b, _ := generateSmall(t, 7)
	c, _ := generateSmall(t, 8)
	fa, fb, fc := benchFingerprint(t, a), benchFingerprint(t, b), benchFingerprint(t, c)
	if fa != fb {
		t.Error("two runs with one seed differ")
	}
	if fa == fc {
		t.Error("a different seed gave the same database")
	}
}

func TestGenerateBenchDB_Shape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bench.db")
	raw, err := GenerateBenchDB(context.Background(), path, smallBenchParams(3))
	if err != nil {
		t.Fatalf("GenerateBenchDB: %v", err)
	}
	if raw != benchOwnerRawID {
		t.Errorf("owner = %q, want %q", raw, benchOwnerRawID)
	}
	if _, err := GenerateBenchDB(context.Background(), path, smallBenchParams(3)); err == nil {
		t.Error("GenerateBenchDB over an existing file succeeded; it must refuse")
	}
	if st, err := dbfile.Classify(path); err != nil || st != dbfile.Plaintext {
		t.Fatalf("file state = %v, %v; want plaintext", st, err)
	}
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := d.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	live := `FROM messages WHERE is_deleted = 0 AND text LIKE ?`
	for name, n := range map[string]int{
		"owner strict mention":     count(`SELECT count(*) `+live, "%<@"+raw+">%"),
		"owner resolved mention":   count(`SELECT count(*) `+live, "%<@"+raw+"|%"),
		"colliding-id mention":     count(`SELECT count(*) `+live, "%<@"+benchCollidingRawID+"%"),
		"Confluence link":          count(`SELECT count(*) `+live, "%acme.atlassian.net/wiki/spaces/%"),
		"tombstone":                count(`SELECT count(*) FROM messages WHERE is_deleted = 1 AND text = ''`),
		"thread reply":             count(`SELECT count(*) FROM messages WHERE thread_ts IS NOT NULL AND thread_ts != ts`),
		"bot forced to not-bot":    count(`SELECT count(*) FROM users WHERE is_bot = 1 AND is_bot_override = 0`),
		"person forced to bot":     count(`SELECT count(*) FROM users WHERE is_bot = 0 AND is_bot_override = 1`),
		"plain bot":                count(`SELECT count(*) FROM users WHERE is_bot = 1 AND is_bot_override IS NULL`),
		"owner message":            count(`SELECT count(*) FROM messages WHERE user_id = '1:' || ?`, raw),
		"system message":           count(`SELECT count(*) FROM messages WHERE user_id = ''`),
		"multi-KB message":         count(`SELECT count(*) FROM messages WHERE length(text) > 3000`),
		"unstamped message":        count(`SELECT count(*) FROM messages WHERE synced_at = 0`),
		"channel digest":           count(`SELECT count(*) FROM digests WHERE type = 'channel'`),
		"enabled Confluence space": count(`SELECT count(*) FROM ext_sources WHERE provider = 'confluence' AND enabled = 1`),
		"site host":                count(`SELECT count(*) FROM jira_accounts WHERE cloud_id != '' AND site_url != ''`),
		"kb_dirty mark":            count(`SELECT count(*) FROM kb_dirty`),
		"owner on account 2":       count(`SELECT count(*) FROM slack_accounts WHERE id = 2 AND current_user_id = '2:' || ?`, raw),
	} {
		if n == 0 {
			t.Errorf("no %s", name)
		}
	}
	if ftsRows, liveRows := count(`SELECT count(*) FROM messages_fts`),
		count(`SELECT count(*) FROM messages WHERE is_deleted = 0 AND text != ''`); ftsRows != liveRows {
		t.Errorf("messages_fts has %d rows, live non-empty messages %d", ftsRows, liveRows)
	}
	// synced_at rises with insertion once stamped.
	if n := count(`SELECT count(*) FROM messages a JOIN messages b ON b.rowid = a.rowid + 1
		WHERE a.synced_at > 0 AND b.synced_at <= a.synced_at`); n != 0 {
		t.Errorf("%d stamped rows store before their predecessor", n)
	}
	if pending, _, err := messagesSearchPending(d); err != nil || pending {
		t.Errorf("search index pending = %v, %v; want ready", pending, err)
	}
	var check string
	if err := d.QueryRow(`PRAGMA quick_check`).Scan(&check); err != nil || check != "ok" {
		t.Errorf("quick_check = %q, %v", check, err)
	}
	// One connection: the pool holds one, so this comes last.
	conn, err := d.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if user, account, err := BenchOwnerFor(context.Background(), conn, raw); err != nil || user != "1:"+raw || account != 1 {
		t.Errorf("BenchOwnerFor = %q, %d, %v; want 1:%s on account 1", user, account, err, raw)
	}
	if _, _, err := BenchOwnerFor(context.Background(), conn, benchCollidingRawID); err == nil {
		t.Error("BenchOwnerFor found an owner for an id no account has")
	}
}

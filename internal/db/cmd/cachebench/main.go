//go:build ignore

// cachebench measures the encrypted-database cache budgets (spec §5.5): the
// production scan shapes (the steady-state inbox mentions cycle, linkscan's
// Slack batches, the Desktop's and Go's channel stats) and the Stage 1
// reference query set, on a plaintext database and on an encrypted export
// of it, at each CacheBudget. It prints Markdown tables and the verdict:
// encrypted ÷ plaintext at the command budget, at most 1.2.
//
//	go run ./internal/db/cmd/cachebench/main.go -db <database> [-user <raw id>] [-work <dir>]
//	go run ./internal/db/cmd/cachebench/main.go -synth [-messages N -seed N …] [-work <dir>]
//
// -synth generates a synthetic database (db.GenerateBenchDB) in the work
// directory instead of copying one; its owner is the user the scans run
// for. With -db, -user names the owner's raw Slack id (given on the command
// line only); without it the owner-dependent rows are not run.
//
// The -db file is opened read-only (mode=ro: a missing file is an error, and
// the connection never checkpoints its WAL) and is only read once, by the
// SQLite backup API, into a plaintext copy in a new directory under -work.
// The export and every measurement use that copy and the encrypted copy made
// from it, keyed with a random throwaway key that never leaves the process
// and checked with db.VerifyCopy. The directory is removed at the end, on
// failure too, unless -keep is set.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/doclinks"
	"watchtower/internal/doclinks/linkscan"
	"watchtower/internal/inbox"
	"watchtower/internal/sqlcipher"
)

// Warm medians in ms of the scans on modernc.org/sqlite, the engine before
// SQLCipher, on a 546 MB plaintext copy: the bar is 1.2× these.
var modernc = map[string]float64{
	"mentions": 106,
	"linkscan": 98,
	"stats":    147,
}

const barFactor = 1.2

// query is one measured shape. run executes it once on c; a nil run (and no
// parts) is not measured, for the reason in skip. A query with parts runs
// each part in turn and is timed as the sum of the parts that ran: a part
// whose table the database lacks is left out and named in the result.
type query struct {
	id, label string
	run       func(ctx context.Context, c *sql.Conn) error
	parts     []part
	skip      string
}

// part is one named scan of a multi-scan query.
type part struct {
	id  string
	run func(ctx context.Context, c *sql.Conn) error
}

// Placeholder ids for the Stage 1 reference shapes: they walk the whole
// table whether or not they match.
const (
	benchUser    = "bench-user"
	benchAccount = "bench-account"
)

var (
	ftsTerm = flag.String("fts", "meeting", "messages_fts MATCH term")
	kbTerm  = flag.String("kb", "release", "kb_fts MATCH term")
)

func scalar(ctx context.Context, c *sql.Conn, q string, args ...any) error {
	var v sql.NullFloat64
	return c.QueryRowContext(ctx, q, args...).Scan(&v)
}

func drain(ctx context.Context, c *sql.Conn, q string, args ...any) error {
	rows, err := c.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

func mentions(ctx context.Context, c *sql.Conn) error {
	return scalar(ctx, c, `SELECT count(*) FROM messages m
		WHERE (m.text LIKE ? OR m.text LIKE ?) AND m.channel_id LIKE ? || ':%'
		AND m.user_id != ? AND m.user_id != '' AND m.is_deleted = 0`,
		"%<@"+benchUser+">%", "%<@"+benchUser+"|%", benchAccount, benchUser)
}

func linkscanLike(ctx context.Context, c *sql.Conn) error {
	return scalar(ctx, c, `SELECT sum(length(CASE WHEN is_deleted = 0 AND text LIKE ? THEN text ELSE '' END))
		FROM messages`, "%"+doclinks.URLPrefilter+"%")
}

func channelStats(ctx context.Context, c *sql.Conn) error {
	strict, pipe := "%<@"+benchUser+">%", "%<@"+benchUser+"|%"
	return drain(ctx, c, `SELECT m.channel_id, COUNT(*),
			SUM(CASE WHEN m.user_id = ? THEN 1 ELSE 0 END),
			SUM(CASE WHEN m.user_id = '' OR COALESCE(u.is_bot_override, u.is_bot) = 1 THEN 1 ELSE 0 END),
			SUM(CASE WHEN m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?) THEN 1 ELSE 0 END),
			MAX(m.ts_unix),
			MAX(CASE WHEN m.user_id = ? THEN m.ts_unix END),
			MAX(CASE WHEN m.channel_id LIKE ? || '%' AND (m.text LIKE ? OR m.text LIKE ?) THEN m.ts_unix END)
		FROM messages m LEFT JOIN users u ON u.id = m.user_id
		WHERE m.is_deleted = 0 GROUP BY m.channel_id`,
		benchUser, benchAccount, strict, pipe, benchUser, benchAccount, strict, pipe)
}

func messagesFTS(ctx context.Context, c *sql.Conn) error {
	return drain(ctx, c, `SELECT rowid FROM messages_fts WHERE messages_fts MATCH ? ORDER BY rank LIMIT 50`, *ftsTerm)
}

func kbSearch(ctx context.Context, c *sql.Conn) error {
	return drain(ctx, c, `SELECT c.id, snippet(kb_fts, 1, '', '', '…', 40), d.source, d.title
		FROM kb_fts JOIN kb_chunks c ON c.id = kb_fts.rowid JOIN kb_documents d ON d.id = c.doc_id
		WHERE kb_fts MATCH ? ORDER BY bm25(kb_fts, 4.0, 1.0, 2.0), c.id LIMIT 50`, *kbTerm)
}

func kbBodyLike(ctx context.Context, c *sql.Conn) error {
	return scalar(ctx, c, `SELECT count(*) FROM kb_chunks WHERE body LIKE ?`, "%"+doclinks.URLPrefilter+"%")
}

func kbAggregate(ctx context.Context, c *sql.Conn) error {
	return drain(ctx, c, `SELECT d.source, count(*), sum(length(c.body)) FROM kb_chunks c
		JOIN kb_documents d ON d.id = c.doc_id GROUP BY d.source`)
}

// pointLookups reads 1000 messages by rowid, spread evenly over the range.
func pointLookups(ctx context.Context, c *sql.Conn) error {
	var lo, hi sql.NullInt64
	if err := c.QueryRowContext(ctx, `SELECT min(rowid), max(rowid) FROM messages`).Scan(&lo, &hi); err != nil {
		return err
	}
	if !lo.Valid {
		return nil
	}
	stmt, err := c.PrepareContext(ctx, `SELECT length(text) FROM messages WHERE rowid = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	span := hi.Int64 - lo.Int64 + 1
	for i := range int64(1000) {
		var n sql.NullInt64
		err := stmt.QueryRowContext(ctx, lo.Int64+i*span/1000).Scan(&n)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

// daemonCycle is one daemon-cycle-shaped pass: every scan the cycle runs,
// back to back on one connection.
var daemonCycle = []part{
	{"mentions", mentions}, {"linkscan", linkscanLike}, {"stats", channelStats},
	{"fts", messagesFTS}, {"kb", kbSearch}, {"points", pointLookups},
}

func isNoTable(err error) bool { return err != nil && strings.Contains(err.Error(), "no such table") }

// noTableReason names the missing table in err ("no such table: kb_fts").
func noTableReason(err error) string {
	msg := err.Error()
	if i := strings.Index(msg, "no such table"); i >= 0 {
		return msg[i:]
	}
	return msg
}

const stage1 = " — reference (Stage 1 shape, not run in production)"

var referenceQueries = []query{
	{id: "mentions", label: "Inbox mentions `LIKE` scan" + stage1, run: mentions},
	{id: "linkscan", label: "linkscan `LIKE` scan" + stage1, run: linkscanLike},
	{id: "stats", label: "Channel stats `GROUP BY`" + stage1, run: channelStats},
	{id: "fts", label: "`messages_fts` MATCH top 50", run: messagesFTS},
	{id: "kb", label: "KB search shape (`kb_fts` + 2 joins, bm25, snippet)", run: kbSearch},
	{id: "kblike", label: "KB body `LIKE` scan", run: kbBodyLike},
	{id: "kbagg", label: "KB aggregate by source", run: kbAggregate},
	{id: "points", label: "1000 rowid point lookups", run: pointLookups},
	{id: "cycle", label: "Daemon-cycle-shaped pass (the three Stage 1 scans, both FTS searches, point lookups)" + stage1, parts: daemonCycle},
}

// verdictIDs are the rows the encrypted ÷ plaintext bar judges (Decision D2).
var verdictIDs = []string{"mentions-cycle", "linkscan-cycle", "stats-desktop", "stats-go"}

// scanSetup is what the production shapes are bound with, read once from the
// plaintext copy (the encrypted export holds the same rows).
type scanSetup struct {
	owner      string  // namespaced current user, "" = none given
	account    int64   // the owner's Slack account
	cycleSince float64 // stored time of the n-th newest message
	firstSince float64 // now − the inbox's first-cycle lookback
	cursor     int64   // MAX(rowid) − n
	// desktopPrefilter is the channel-stats form the Desktop would run on
	// this copy (ChannelStatsQueries.mentionPrefilterOK); desktopForm says
	// which, and why the fallback.
	desktopPrefilter bool
	desktopForm      string
}

// connRower gives a *sql.Conn the QueryRow the readiness check reads with.
type connRower struct {
	ctx context.Context
	c   *sql.Conn
}

func (r connRower) QueryRow(q string, args ...any) *sql.Row {
	return r.c.QueryRowContext(r.ctx, q, args...)
}

// desktopStatsForm is the form the Desktop's fetchAll picks on c for rawUser:
// Go's readiness check, and messages_fts must exist.
func desktopStatsForm(ctx context.Context, c *sql.Conn, rawUser string) (bool, string, error) {
	var hasFTS bool
	if err := c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE name = 'messages_fts')`).Scan(&hasFTS); err != nil {
		return false, "", fmt.Errorf("looking up messages_fts: %w", err)
	}
	if !hasFTS {
		return false, "fallback form: no messages_fts", nil
	}
	ok, err := db.MentionPrefilterOKForBench(connRower{ctx, c}, rawUser)
	if err != nil {
		return false, "", fmt.Errorf("checking the search index: %w", err)
	}
	if !ok {
		return false, "fallback form: search index pending or the owner id is not one token", nil
	}
	return true, "prefilter form", nil
}

func readSetup(ctx context.Context, path, rawUser string, n int) (scanSetup, error) {
	d, c, err := openConn(ctx, path, "", nil)
	if err != nil {
		return scanSetup{}, fmt.Errorf("opening the plaintext copy: %w", err)
	}
	defer d.Close()
	defer c.Close()
	st := scanSetup{firstSince: float64(time.Now().AddDate(0, 0, -inbox.DefaultLookbackDays).Unix())}
	if rawUser != "" {
		if st.owner, st.account, err = db.BenchOwnerFor(ctx, c, rawUser); err != nil {
			return scanSetup{}, fmt.Errorf("-user: %w", err)
		}
		if st.desktopPrefilter, st.desktopForm, err = desktopStatsForm(ctx, c, rawUser); err != nil {
			return scanSetup{}, err
		}
	}
	// idx_messages_synced_at's expression, newest first: the inbox
	// watermark a cycle that sees n new rows starts from.
	err = c.QueryRowContext(ctx, `SELECT CASE WHEN synced_at = 0 THEN ts_unix ELSE synced_at END AS stored
		FROM messages ORDER BY stored DESC LIMIT 1 OFFSET ?`, max(n-1, 0)).Scan(&st.cycleSince)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return scanSetup{}, fmt.Errorf("reading the mentions watermark: %w", err)
	}
	var maxID int64
	if err := c.QueryRowContext(ctx, `SELECT COALESCE(MAX(rowid), 0) FROM messages`).Scan(&maxID); err != nil {
		return scanSetup{}, fmt.Errorf("reading the linkscan cursor: %w", err)
	}
	st.cursor = max(maxID-int64(n), 0)
	return st, nil
}

// productionQueries are the shapes production runs, bound with st.
func productionQueries(st scanSetup) []query {
	mentionsSince := func(since float64) func(context.Context, *sql.Conn) error {
		return func(ctx context.Context, c *sql.Conn) error {
			return drain(ctx, c, db.PendingMentionsStoredSQLForBench, db.PendingMentionsArgsForBench(st.account, st.owner, since)...)
		}
	}
	sqlRun := func(q string, args []any) (func(context.Context, *sql.Conn) error, string) {
		if q == "" {
			return nil, "not built yet"
		}
		return func(ctx context.Context, c *sql.Conn) error { return drain(ctx, c, q, args...) }, ""
	}
	qs := []query{
		{id: "mentions-cycle", label: "Inbox mentions, steady-state cycle (`pendingMentionsStoredSQL` past the n-th newest stored row)",
			run: mentionsSince(st.cycleSince)},
		{id: "mentions-first", label: "Inbox mentions, first cycle (now − `DefaultLookbackDays`)", run: mentionsSince(st.firstSince)},
		{id: "linkscan-cycle", label: "linkscan Slack batches (`slackScanQuery`) from MAX(rowid) − n",
			run: func(ctx context.Context, c *sql.Conn) error { return linkscanBatches(ctx, c, st.cursor) }},
	}
	desktopForm := st.desktopForm
	if desktopForm == "" {
		desktopForm = "form read with -user"
	}
	stats := []struct {
		id, label string
		q         string
		args      []any
	}{
		{"stats-desktop", "Channel stats, Desktop `fetchAll` as the app runs it (" + desktopForm + ")",
			db.DesktopChannelStatsSQLForBench(st.desktopPrefilter), db.DesktopChannelStatsArgsForBench(st.owner, st.desktopPrefilter)},
		{"stats-desktop-fallback", "Channel stats, Desktop `fetchAll` fallback form (informational)",
			db.DesktopChannelStatsSQLForBench(false), db.DesktopChannelStatsArgsForBench(st.owner, false)},
		{"stats-go", "Channel stats, Go `GetChannelStats` (prefilter form)",
			db.ChannelStatsSQLForBench(true), db.ChannelStatsArgsForBench(st.owner, true)},
	}
	for _, s := range stats {
		run, skip := sqlRun(s.q, s.args)
		qs = append(qs, query{id: s.id, label: s.label, run: run, skip: skip})
	}
	if st.owner == "" {
		for i := range qs {
			if qs[i].id != "linkscan-cycle" {
				qs[i].run, qs[i].skip = nil, "needs -user"
			}
		}
	}
	return qs
}

// linkscanBatches walks slackScanQuery from cursor in linkscan's batches
// until a short one, reading every column as readSlack does.
func linkscanBatches(ctx context.Context, c *sql.Conn, cursor int64) error {
	const batch = 1000 // linkscan's scanBatchSize
	for {
		rows, err := c.QueryContext(ctx, linkscan.SlackScanQueryForBench, cursor, batch)
		if err != nil {
			return err
		}
		n := 0
		for rows.Next() {
			var ch, thread, text string
			var ts float64
			if err := rows.Scan(&cursor, &ch, &thread, &ts, &text); err != nil {
				rows.Close()
				return err
			}
			n++
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if n < batch {
			return nil
		}
	}
}

// budget is one cache setting; kib 0 runs no PRAGMA (CacheDefault).
type budget struct {
	name string
	kib  int64
}

// budgets mirrors cacheSizePragma in internal/db/cache.go for a file of size
// bytes: default (no PRAGMA), command 64 MiB, daemon the size clamped to
// 64–512 MiB. The app gives plaintext handles no budget, so the plaintext
// command and daemon cells are hypothetical: a comparison, not today's cost.
func budgets(size int64) []budget {
	const mib = 1 << 20
	daemon := min(max(size, 64*mib), 512*mib)
	return []budget{
		{db.CacheDefault.String(), 0},
		{db.CacheCommand.String(), -64 * mib / 1024},
		{db.CacheDaemon.String(), -daemon / 1024},
	}
}

type result struct {
	first, median time.Duration
	err           error
	skipped       bool
	reason        string // why a skipped row did not run
	note          string // a multi-scan row's scans left out of its time, and why
}

func (r result) String() string {
	switch {
	case r.skipped && r.reason != "":
		return "n/a (" + r.reason + ")"
	case r.skipped:
		return "n/a"
	case r.err != nil:
		return "error"
	case r.note != "":
		return fmt.Sprintf("%s / %s *", ms(r.first), ms(r.median))
	}
	return fmt.Sprintf("%s / %s", ms(r.first), ms(r.median))
}

func ms(d time.Duration) string {
	v := float64(d) / float64(time.Millisecond)
	if v < 10 {
		return fmt.Sprintf("%.2f", v)
	}
	return fmt.Sprintf("%.0f", v)
}

func openConn(ctx context.Context, path, params string, key []byte) (*sql.DB, *sql.Conn, error) {
	conn := &sqlcipher.Connector{Path: path, Params: params}
	if key != nil {
		conn.Key = func() ([]byte, error) { return slices.Clone(key), nil }
	}
	d := sql.OpenDB(conn)
	d.SetMaxOpenConns(1)
	c, err := d.Conn(ctx)
	if err != nil {
		d.Close()
		return nil, nil, err
	}
	return d, c, nil
}

// measure runs q runs times on a fresh connection with budget b: the first
// run, then the median of the rest (the mean of the middle two for an even
// count).
func measure(ctx context.Context, path string, key []byte, b budget, q query, runs int) result {
	if q.run == nil && q.parts == nil {
		return result{skipped: true, reason: q.skip}
	}
	d, c, err := openConn(ctx, path, "", key)
	if err != nil {
		return result{err: err}
	}
	defer d.Close()
	defer c.Close()
	if b.kib != 0 {
		if _, err := c.ExecContext(ctx, fmt.Sprintf("PRAGMA cache_size=%d", b.kib)); err != nil {
			return result{err: err}
		}
	}
	if q.parts != nil {
		return measureParts(ctx, c, q.parts, runs)
	}
	var times []time.Duration
	for range runs {
		start := time.Now()
		if err := q.run(ctx, c); err != nil {
			if isNoTable(err) {
				return result{skipped: true, reason: noTableReason(err)}
			}
			return result{err: err}
		}
		times = append(times, time.Since(start))
	}
	return result{first: times[0], median: median(times[1:])}
}

// measureParts times each run as the sum of the parts that ran. A part
// whose table the database lacks is dropped from every later run and named,
// with its reason, in the result's note; with none left the row is skipped.
func measureParts(ctx context.Context, c *sql.Conn, parts []part, runs int) result {
	var skipped []string
	live := slices.Clone(parts)
	var times []time.Duration
	for range runs {
		var total time.Duration
		for i := 0; i < len(live); {
			start := time.Now()
			err := live[i].run(ctx, c)
			elapsed := time.Since(start)
			if isNoTable(err) {
				skipped = append(skipped, live[i].id+" ("+noTableReason(err)+")")
				live = slices.Delete(live, i, i+1)
				continue
			}
			if err != nil {
				return result{err: fmt.Errorf("%s: %w", live[i].id, err)}
			}
			total += elapsed
			i++
		}
		if len(live) == 0 {
			return result{skipped: true, reason: "every scan skipped: " + strings.Join(skipped, ", ")}
		}
		times = append(times, total)
	}
	r := result{first: times[0], median: median(times[1:])}
	if len(skipped) > 0 {
		r.note = "excludes " + strings.Join(skipped, ", ")
	}
	return r
}

func median(ds []time.Duration) time.Duration {
	s := slices.Clone(ds)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// copyPlain copies src, opened read-only, into the new file dst with the
// SQLite backup API (what the sqlite3 shell's .backup does): a consistent
// snapshot that includes the source's WAL, without writing to the source.
func copyPlain(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	// The driver drops the query of a plain path, so mode=ro only holds on
	// a file: URI.
	sd, sc, err := openConn(ctx, "file:"+(&url.URL{Path: src}).EscapedPath(), "mode=ro", nil)
	if err != nil {
		return fmt.Errorf("opening the source read-only: %w", err)
	}
	defer sd.Close()
	defer sc.Close()
	dd, dc, err := openConn(ctx, dst, "", nil)
	if err != nil {
		return err
	}
	defer dd.Close()
	defer dc.Close()
	return dc.Raw(func(dRaw any) error {
		return sc.Raw(func(sRaw any) error {
			b, err := dRaw.(*sqlcipher.SQLiteConn).Backup("main", sRaw.(*sqlcipher.SQLiteConn), "main")
			if err != nil {
				return err
			}
			if _, err := b.Step(-1); err != nil {
				b.Close()
				return err
			}
			return b.Finish()
		})
	})
}

func export(ctx context.Context, src, dst string, key []byte) error {
	sd, sc, err := openConn(ctx, src, "", nil)
	if err != nil {
		return err
	}
	defer sd.Close()
	defer sc.Close()
	if err := db.ExportEncrypted(ctx, sc, dst, key); err != nil {
		return err
	}
	dd, dc, err := openConn(ctx, dst, "", key)
	if err != nil {
		return err
	}
	defer dd.Close()
	defer dc.Close()
	return db.VerifyCopy(ctx, sc, dc)
}

type mode struct {
	name, path string
	key        []byte
}

// printNotes lists, once per row, the scans a starred cell left out of its
// time: the time covers only the scans that ran.
func printNotes(selected []query, modes []mode, bs []budget, res map[string]result, cell func(m, b, q string) string) {
	for _, q := range selected {
		seen := map[string]bool{}
		for _, m := range modes {
			for _, b := range bs {
				if n := res[cell(m.name, b.name, q.id)].note; n != "" && !seen[n] {
					seen[n] = true
					fmt.Printf("\n\\* %s, %s: the time %s.\n", q.label, m.name, n)
				}
			}
		}
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() (err error) {
	src := flag.String("db", "", "database to measure, opened read-only (this or -synth)")
	synth := flag.Bool("synth", false, "generate a synthetic database in the work directory instead of -db")
	user := flag.String("user", "", "the owner's raw Slack id: with -db, given on the command line only; with -synth, the generator's owner")
	newRows := flag.Int("new", 2000, "rows a steady-state cycle sees (the mentions watermark and the linkscan cursor)")
	work := flag.String("work", os.TempDir(), "directory for the plaintext and encrypted copies")
	runs := flag.Int("runs", 7, "runs per cell: the first, then the median of the rest")
	keep := flag.Bool("keep", false, "keep the copies")
	only := flag.String("only", "", "comma-separated query ids to run (default all)")
	gp := db.DefaultBenchParams()
	flag.Int64Var(&gp.Seed, "seed", gp.Seed, "-synth: random seed")
	flag.IntVar(&gp.Accounts, "accounts", gp.Accounts, "-synth: Slack accounts")
	flag.IntVar(&gp.Channels, "channels", gp.Channels, "-synth: channels over all accounts")
	flag.IntVar(&gp.Users, "users", gp.Users, "-synth: users over all accounts")
	flag.IntVar(&gp.Messages, "messages", gp.Messages, "-synth: messages")
	flag.Float64Var(&gp.BotShare, "bot-share", gp.BotShare, "-synth: share of users that are bots")
	flag.Float64Var(&gp.MentionRate, "mention-rate", gp.MentionRate, "-synth: share of messages with a mention")
	flag.Float64Var(&gp.LinkRate, "link-rate", gp.LinkRate, "-synth: share of messages with a Confluence link")
	flag.Float64Var(&gp.TombstoneShare, "tombstone-share", gp.TombstoneShare, "-synth: share of messages deleted")
	flag.Float64Var(&gp.ThreadShare, "thread-share", gp.ThreadShare, "-synth: share of messages that are thread replies")
	flag.Float64Var(&gp.LongTextShare, "long-text-share", gp.LongTextShare, "-synth: share of multi-KB messages")
	flag.Parse()
	if (*src == "") == !*synth || *runs < 2 || *newRows < 1 {
		flag.Usage()
		os.Exit(2)
	}
	ctx := context.Background()

	dir, err := os.MkdirTemp(*work, "cachebench-")
	if err != nil {
		return err
	}
	if *keep {
		log.Printf("copies kept in %s", dir)
	} else {
		defer func() {
			if rerr := os.RemoveAll(dir); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}()
	}
	plain, enc := filepath.Join(dir, "plain.db"), filepath.Join(dir, "enc.db")

	start := time.Now()
	if *synth {
		raw, err := db.GenerateBenchDB(ctx, plain, gp)
		if err != nil {
			return fmt.Errorf("generating the synthetic database: %w", err)
		}
		if *user == "" {
			*user = raw
		}
		log.Printf("generated in %s", time.Since(start).Round(time.Millisecond))
	} else {
		if err := copyPlain(ctx, *src, plain); err != nil {
			return fmt.Errorf("copying the source: %w", err)
		}
		log.Printf("copied in %s", time.Since(start).Round(time.Millisecond))
	}
	setup, err := readSetup(ctx, plain, *user, *newRows)
	if err != nil {
		return err
	}

	key := make([]byte, sqlcipher.KeyLen)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	start = time.Now()
	if err := export(ctx, plain, enc, key); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	log.Printf("exported and verified in %s", time.Since(start).Round(time.Millisecond))

	fi, err := os.Stat(enc)
	if err != nil {
		return err
	}
	var messages sql.NullInt64
	if d, c, err := openConn(ctx, plain, "", nil); err == nil {
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM messages`).Scan(&messages); err != nil && !isNoTable(err) {
			log.Printf("counting messages: %v", err)
		}
		c.Close()
		d.Close()
	}
	bs := budgets(fi.Size())
	selected := append(productionQueries(setup), referenceQueries...)
	if *only != "" {
		ids := strings.Split(*only, ",")
		selected = slices.DeleteFunc(selected, func(q query) bool { return !slices.Contains(ids, q.id) })
	}

	modes := []mode{{"plain", plain, nil}, {"enc", enc, key}}
	res := map[string]result{}
	cell := func(m, b, q string) string { return m + "/" + b + "/" + q }
	for _, m := range modes {
		for _, b := range bs {
			for _, q := range selected {
				r := measure(ctx, m.path, m.key, b, q, *runs)
				if r.err != nil {
					log.Printf("%s %s %s: %v", m.name, b.name, q.id, r.err)
				}
				res[cell(m.name, b.name, q.id)] = r
				log.Printf("%s %s %s: %s", m.name, b.name, q.id, r)
			}
		}
	}

	fmt.Printf("Copy: %d bytes encrypted, %d messages. Times in ms, first / median of %d; daemon budget %d KiB. "+
		"Plaintext command/daemon cells are hypothetical (the app gives plaintext no budget).\n\n",
		fi.Size(), messages.Int64, *runs-1, -bs[2].kib)
	fmt.Print("| Query |")
	for _, m := range modes {
		for _, b := range bs {
			fmt.Printf(" %s %s |", m.name, b.name)
		}
	}
	fmt.Print("\n|---|")
	fmt.Print(strings.Repeat("---|", len(modes)*len(bs)))
	fmt.Println()
	for _, q := range selected {
		fmt.Printf("| %s |", q.label)
		for _, m := range modes {
			for _, b := range bs {
				fmt.Printf(" %s |", res[cell(m.name, b.name, q.id)])
			}
		}
		fmt.Println()
	}
	printNotes(selected, modes, bs, res, cell)

	cmd := bs[1].name
	fmt.Printf("\nVerdict: encrypted ÷ plaintext median at the %s budget, at most %.1f passes (n = %d).\n\n", cmd, barFactor, *newRows)
	fmt.Printf("| Scan | plain %s median | enc %s median | enc ÷ plain | verdict |\n", cmd, cmd)
	fmt.Println("|---|---|---|---|---|")
	for _, q := range selected {
		if !slices.Contains(verdictIDs, q.id) {
			continue
		}
		p, e := res[cell("plain", cmd, q.id)], res[cell("enc", cmd, q.id)]
		if p.err != nil || p.skipped || e.err != nil || e.skipped || p.median <= 0 {
			fmt.Printf("| %s | %s | %s | n/a | n/a |\n", q.label, p, e)
			continue
		}
		ratio := float64(e.median) / float64(p.median)
		verdict := "fail"
		if ratio <= barFactor {
			verdict = "pass"
		}
		fmt.Printf("| %s | %s | %s | %.2f× | %s |\n", q.label, ms(p.median), ms(e.median), ratio, verdict)
	}

	fmt.Println("\nInformational: the modernc bar is Stage 1's L copy (546 MB, 145k messages); the ratio column compares on this copy.")
	fmt.Println("\n| Hot scan | enc daemon median | modernc ×1.2 | bar | enc daemon / plain default |")
	fmt.Println("|---|---|---|---|---|")
	for _, q := range selected {
		bar, ok := modernc[q.id]
		if !ok {
			continue
		}
		e := res[cell("enc", bs[2].name, q.id)]
		p := res[cell("plain", bs[0].name, q.id)]
		if e.err != nil || e.skipped || p.err != nil || p.skipped {
			fmt.Printf("| %s | %s | %.0f | n/a | n/a |\n", q.label, e, bar*barFactor)
			continue
		}
		met := "missed"
		if float64(e.median)/float64(time.Millisecond) <= bar*barFactor {
			met = "met"
		}
		fmt.Printf("| %s | %s | %.0f | %s | %.2f× |\n", q.label, ms(e.median), bar*barFactor, met,
			float64(e.median)/float64(p.median))
	}
	return nil
}

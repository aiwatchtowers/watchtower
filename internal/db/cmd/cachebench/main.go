//go:build ignore

// cachebench measures the encrypted-database cache budgets (spec §5.5) on a
// scratch copy of a database: the Stage 1 query set on the plaintext copy
// and on an encrypted export of it, at each CacheBudget. It prints a
// Markdown table. Never point it at a live database: it exports next to the
// copy and reads it for minutes.
//
//	go run ./internal/db/cmd/cachebench/main.go -db <scratch copy>
//
// The encrypted copy is written to -enc (default <db>.enc), keyed with a
// random throwaway key that never leaves the process, checked with
// db.VerifyCopy, and removed at the end unless -keep is set.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/doclinks"
	"watchtower/internal/sqlcipher"
)

// Stage 1's modernc column (docs/features/db-encryption.md "Stage 1
// timings"), warm medians in ms: the bar is 1.2× these.
var modernc = map[string]float64{
	"mentions": 106,
	"linkscan": 98,
	"stats":    147,
}

const barFactor = 1.2

// query is one measured shape. run executes it once on c; a nil error with
// skipped=true means the database lacks its tables.
type query struct {
	id, label string
	run       func(ctx context.Context, c *sql.Conn) error
}

// Placeholder ids: the scans walk the whole table whether or not they match.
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

func linkscan(ctx context.Context, c *sql.Conn) error {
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
func daemonCycle(ctx context.Context, c *sql.Conn) error {
	for _, f := range []func(context.Context, *sql.Conn) error{mentions, linkscan, channelStats, messagesFTS, kbSearch, pointLookups} {
		if err := f(ctx, c); err != nil && !isNoTable(err) {
			return err
		}
	}
	return nil
}

func isNoTable(err error) bool { return err != nil && strings.Contains(err.Error(), "no such table") }

var queries = []query{
	{"mentions", "Inbox mentions `LIKE` scan", mentions},
	{"linkscan", "linkscan `LIKE` scan", linkscan},
	{"stats", "Channel stats `GROUP BY`", channelStats},
	{"fts", "`messages_fts` MATCH top 50", messagesFTS},
	{"kb", "KB search shape (`kb_fts` + 2 joins, bm25, snippet)", kbSearch},
	{"kblike", "KB body `LIKE` scan", kbBodyLike},
	{"kbagg", "KB aggregate by source", kbAggregate},
	{"points", "1000 rowid point lookups", pointLookups},
	{"cycle", "Daemon-cycle-shaped pass (the three scans, both FTS searches, point lookups)", daemonCycle},
}

// budget is one cache setting; kib 0 runs no PRAGMA (CacheDefault).
type budget struct {
	name string
	kib  int64
}

// budgets mirrors cacheSizePragma in internal/db/cache.go for a file of size
// bytes: default (no PRAGMA), command 64 MiB, daemon the size clamped to
// 64–512 MiB.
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
}

func (r result) String() string {
	switch {
	case r.skipped:
		return "n/a"
	case r.err != nil:
		return "error"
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

func openConn(ctx context.Context, path string, key []byte) (*sql.DB, *sql.Conn, error) {
	conn := &sqlcipher.Connector{Path: path}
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
// run, then the median of the rest.
func measure(ctx context.Context, path string, key []byte, b budget, q query, runs int) result {
	d, c, err := openConn(ctx, path, key)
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
	var times []time.Duration
	for range runs {
		start := time.Now()
		if err := q.run(ctx, c); err != nil {
			if isNoTable(err) {
				return result{skipped: true}
			}
			return result{err: err}
		}
		times = append(times, time.Since(start))
	}
	rest := slices.Clone(times[1:])
	slices.Sort(rest)
	return result{first: times[0], median: rest[len(rest)/2]}
}

func export(ctx context.Context, src, dst string, key []byte) error {
	sd := sql.OpenDB(&sqlcipher.Connector{Path: src})
	defer sd.Close()
	sc, err := sd.Conn(ctx)
	if err != nil {
		return err
	}
	defer sc.Close()
	if err := db.ExportEncrypted(ctx, sc, dst, key); err != nil {
		return err
	}
	dd, dc, err := openConn(ctx, dst, key)
	if err != nil {
		return err
	}
	defer dd.Close()
	defer dc.Close()
	return db.VerifyCopy(ctx, sc, dc)
}

func main() {
	src := flag.String("db", "", "plaintext scratch copy (required)")
	enc := flag.String("enc", "", "encrypted copy to create (default <db>.enc)")
	runs := flag.Int("runs", 7, "runs per cell: the first, then the median of the rest")
	keep := flag.Bool("keep", false, "keep the encrypted copy")
	only := flag.String("only", "", "comma-separated query ids to run (default all)")
	flag.Parse()
	if *src == "" || *runs < 2 {
		flag.Usage()
		os.Exit(2)
	}
	if *enc == "" {
		*enc = *src + ".enc"
	}
	ctx := context.Background()

	key := make([]byte, sqlcipher.KeyLen)
	if _, err := rand.Read(key); err != nil {
		log.Fatal(err)
	}
	start := time.Now()
	if err := export(ctx, *src, *enc, key); err != nil {
		log.Fatalf("export: %v", err)
	}
	log.Printf("exported and verified in %s", time.Since(start).Round(time.Millisecond))
	if !*keep {
		defer func() {
			for _, s := range []string{"", "-wal", "-shm", "-journal"} {
				os.Remove(*enc + s)
			}
		}()
	}

	fi, err := os.Stat(*enc)
	if err != nil {
		log.Fatal(err)
	}
	bs := budgets(fi.Size())
	selected := queries
	if *only != "" {
		ids := strings.Split(*only, ",")
		selected = slices.DeleteFunc(slices.Clone(queries), func(q query) bool { return !slices.Contains(ids, q.id) })
	}

	type mode struct {
		name, path string
		key        []byte
	}
	modes := []mode{{"plain", *src, nil}, {"enc", *enc, key}}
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

	fmt.Printf("Times in ms, first / median of %d; daemon budget %d KiB\n\n", *runs-1, -bs[2].kib)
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
}

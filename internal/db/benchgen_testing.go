package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"time"
)

// BenchParams sizes the synthetic database GenerateBenchDB writes. Shares and
// rates are fractions of the messages (BotShare of the users).
type BenchParams struct {
	Seed                                int64
	Accounts, Channels, Users, Messages int
	BotShare, MentionRate, LinkRate     float64
	TombstoneShare, ThreadShare         float64
	LongTextShare                       float64
}

// DefaultBenchParams makes the messages table several times the 64 MiB
// command cache budget (CacheCommand), the size class the encrypted-database
// bar is judged on.
func DefaultBenchParams() BenchParams {
	return BenchParams{
		Seed: 1, Accounts: 2, Channels: 400, Users: 1500, Messages: 400_000,
		BotShare: 0.10, MentionRate: 0.03, LinkRate: 0.01,
		TombstoneShare: 0.02, ThreadShare: 0.30, LongTextShare: 0.04,
	}
}

// The synthetic owner (every account's current user) and an id sharing its
// prefix, which no owner mention pattern may match.
const (
	benchOwnerRawID     = "U0OWNER"
	benchCollidingRawID = "U0OWNER2"
	benchSpan           = 180 * 24 * time.Hour // the timeline the messages cover, ending now
	benchBatch          = 5000                 // rows per insert transaction
)

// benchNow is the generator's clock: the timeline ends at it. A variable so
// the determinism test can pin it.
var benchNow = time.Now

// GenerateBenchDB writes a synthetic database at path, which must not exist:
// a plaintext file on the current schema (Open with no key source installed),
// filled through the normal tables so the search-index and kb_dirty triggers
// fire as in a sync. It returns the owner's raw Slack id; the owner is
// "<account>:" + that id on every account. TEST-ONLY: for the cache bench
// and its tests; every row is made up from p.Seed.
func GenerateBenchDB(ctx context.Context, path string, p BenchParams) (ownerRawID string, err error) {
	if err := p.validate(); err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err == nil {
		return "", fmt.Errorf("bench database %s already exists", path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("checking the bench database path: %w", err)
	}
	d, err := Open(path)
	if err != nil {
		return "", fmt.Errorf("creating the bench database: %w", err)
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	g := &benchGen{p: p, r: rand.New(rand.NewPCG(uint64(p.Seed), 0x6265_6e63_68)), end: benchNow().UTC().Truncate(time.Second)}
	for _, step := range []func(context.Context, *DB) error{g.insertAccounts, g.insertUsers, g.insertChannels, g.insertMessages, g.insertTombstones, g.insertDigests} {
		if err := step(ctx, d); err != nil {
			return "", err
		}
	}
	return benchOwnerRawID, nil
}

func (p BenchParams) validate() error {
	switch {
	case p.Accounts < 1, p.Channels < p.Accounts, p.Users < p.Accounts, p.Messages < 1:
		return fmt.Errorf("bench params: need accounts >= 1, channels and users >= accounts, messages >= 1")
	}
	for _, f := range []float64{p.BotShare, p.MentionRate, p.LinkRate, p.TombstoneShare, p.ThreadShare, p.LongTextShare} {
		if f < 0 || f > 1 {
			return fmt.Errorf("bench params: shares and rates are fractions in [0, 1]")
		}
	}
	return nil
}

type benchGen struct {
	p   BenchParams
	r   *rand.Rand
	end time.Time

	users    [][]string // per account: namespaced user ids, owner first
	channels [][]string // per account: namespaced channel ids
	mentions int        // mention counter: cycles through the mention forms
}

// benchInTx writes n rows of what with query, bound by fill, in batches of
// benchBatch, one transaction each.
func benchInTx(ctx context.Context, d *DB, what string, n int, query string, fill func(i int) []any) error {
	for lo := 0; lo < n; lo += benchBatch {
		tx, err := d.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("bench %s: begin: %w", what, err)
		}
		if err := benchExec(ctx, tx, query, lo, min(lo+benchBatch, n), fill); err != nil {
			_ = tx.Rollback() // the error being returned is the one that matters
			return fmt.Errorf("bench %s: %w", what, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("bench %s: commit: %w", what, err)
		}
	}
	return nil
}

// benchExec runs query for rows [lo, hi) bound by fill, in tx.
func benchExec(ctx context.Context, tx *sql.Tx, query string, lo, hi int, fill func(i int) []any) (err error) {
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	defer func() { err = errors.Join(err, stmt.Close()) }()
	for i := lo; i < hi; i++ {
		if _, err := stmt.ExecContext(ctx, fill(i)...); err != nil {
			return fmt.Errorf("row %d: %w", i, err)
		}
	}
	return nil
}

func (g *benchGen) insertAccounts(ctx context.Context, d *DB) error {
	for a := 1; a <= g.p.Accounts; a++ {
		if _, err := d.ExecContext(ctx, `INSERT INTO slack_accounts (id, team_id, team_name, team_domain, current_user_id)
			VALUES (?, ?, 'Acme', 'acme', ?)`, a, fmt.Sprintf("T%07d", a), fmt.Sprintf("%d:%s", a, benchOwnerRawID)); err != nil {
			return fmt.Errorf("bench accounts: %w", err)
		}
	}
	// One enabled Confluence space and a site host, so linkscan runs.
	for _, q := range []string{
		`INSERT INTO jira_accounts (id, cloud_id, site_url, site_name) VALUES (1, 'cloud-1', 'https://acme.atlassian.net/', 'acme')`,
		`INSERT INTO ext_sources (provider, jira_account_id, container_key, container_name) VALUES ('confluence', 1, 'ENG', 'Engineering')`,
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("bench confluence source: %w", err)
		}
	}
	return nil
}

// insertUsers: per account the owner, the prefix-colliding id, then the rest. A
// BotShare of them are bots; every 20th starting at 7 is a bot forced to
// not-bot, every 20th starting at 13 a person forced to bot, so both
// overrides exist.
func (g *benchGen) insertUsers(ctx context.Context, d *DB) error {
	type row struct {
		id, name string
		bot      int
		override any
	}
	var rows []row
	g.users = make([][]string, g.p.Accounts)
	for a := range g.p.Accounts {
		n := share(g.p.Users, g.p.Accounts, a)
		for i := range n {
			raw := fmt.Sprintf("U%07d", i)
			switch i {
			case 0:
				raw = benchOwnerRawID
			case 1:
				raw = benchCollidingRawID
			}
			r := row{id: fmt.Sprintf("%d:%s", a+1, raw), name: fmt.Sprintf("user-%d-%d", a+1, i)}
			if i > 1 && g.r.Float64() < g.p.BotShare {
				r.bot = 1
			}
			switch i % 20 {
			case 7:
				r.bot, r.override = 1, 0
			case 13:
				r.bot, r.override = 0, 1
			}
			rows = append(rows, r)
			g.users[a] = append(g.users[a], r.id)
		}
	}
	return benchInTx(ctx, d, "users", len(rows), `INSERT INTO users (id, name, display_name, is_bot, is_bot_override) VALUES (?, ?, ?, ?, ?)`,
		func(i int) []any { r := rows[i]; return []any{r.id, r.name, r.name, r.bot, r.override} })
}

var benchChannelTypes = []string{"public", "public", "public", "private", "dm", "group_dm"}

func (g *benchGen) insertChannels(ctx context.Context, d *DB) error {
	type row struct {
		id, name, typ string
		member        int
		dmUser        any
	}
	var rows []row
	g.channels = make([][]string, g.p.Accounts)
	for a := range g.p.Accounts {
		for i := range share(g.p.Channels, g.p.Accounts, a) {
			r := row{id: fmt.Sprintf("%d:C%07d", a+1, i), name: fmt.Sprintf("chan-%d-%d", a+1, i),
				typ: benchChannelTypes[g.r.IntN(len(benchChannelTypes))]}
			if g.r.Float64() < 0.8 {
				r.member = 1
			}
			if r.typ == "dm" {
				r.dmUser = g.users[a][g.r.IntN(len(g.users[a]))]
			}
			rows = append(rows, r)
			g.channels[a] = append(g.channels[a], r.id)
		}
	}
	return benchInTx(ctx, d, "channels", len(rows), `INSERT INTO channels (id, name, type, is_member, dm_user_id, num_members) VALUES (?, ?, ?, ?, ?, ?)`,
		func(i int) []any {
			r := rows[i]
			return []any{r.id, r.name, r.typ, r.member, r.dmUser, 2 + i%50}
		})
}

// insertMessages: spread over the accounts and, skewed, over their channels and
// users, posted along benchSpan up to the end. The oldest tenth is unstamped
// (synced_at 0, stored before stamping); the rest are stamped at a rising
// store time a little after posting, as a sync does.
func (g *benchGen) insertMessages(ctx context.Context, d *DB) error {
	start := g.end.Add(-benchSpan)
	step := benchSpan.Seconds() / float64(g.p.Messages)
	roots := map[string]string{} // channel -> a recent thread root's ts
	var stored float64
	return benchInTx(ctx, d, "messages", g.p.Messages, `INSERT INTO messages (channel_id, ts, user_id, text, thread_ts, permalink, synced_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, func(i int) []any {
		a := i % g.p.Accounts
		chans, users := g.channels[a], g.users[a]
		ch := chans[skewed(g.r, len(chans))]
		user := users[skewed(g.r, len(users))]
		switch u := g.r.Float64(); {
		case u < 0.05:
			user = users[0] // the owner
		case u < 0.06:
			user = "" // a system message
		}
		posted := float64(start.Unix()) + float64(i)*step
		ts := fmt.Sprintf("%d.%06d", int64(posted), i%1_000_000)
		var thread any
		if root, ok := roots[ch]; ok && g.r.Float64() < g.p.ThreadShare {
			thread = root
		} else if g.r.Float64() < 0.2 {
			roots[ch] = ts
		}
		var synced float64
		if i >= g.p.Messages/10 {
			stored = max(stored+0.001, posted+g.r.Float64()*600)
			synced = stored
		}
		_, rawCh, _ := strings.Cut(ch, ":")
		permalink := "https://acme.slack.com/archives/" + rawCh + "/p" + strings.ReplaceAll(ts, ".", "")
		return []any{ch, ts, user, g.text(), thread, permalink, synced}
	})
}

// insertTombstones blank a TombstoneShare of the messages the way the Slack
// deletion sweep does, through an UPDATE so the triggers drop them from the
// search index and mark their knowledge documents dirty.
func (g *benchGen) insertTombstones(ctx context.Context, d *DB) error {
	var ids []int64
	for id := int64(1); id <= int64(g.p.Messages); id++ {
		if g.r.Float64() < g.p.TombstoneShare {
			ids = append(ids, id)
		}
	}
	return benchInTx(ctx, d, "tombstones", len(ids), `UPDATE messages SET is_deleted = 1, text = '', raw_json = '{}' WHERE rowid = ?`,
		func(i int) []any { return []any{ids[i]} })
}

// insertDigests: one or two channel digests for two channels in three, the newest
// ending some days before the end so the Desktop's pending count has rows.
func (g *benchGen) insertDigests(ctx context.Context, d *DB) error {
	type row struct {
		ch       string
		from, to float64
		created  string
	}
	var rows []row
	start := float64(g.end.Add(-benchSpan).Unix())
	for _, chans := range g.channels {
		for i, ch := range chans {
			if i%3 == 0 {
				continue
			}
			to := float64(g.end.Unix()) - float64(1+g.r.IntN(30))*86400
			for k := range 1 + g.r.IntN(2) {
				end := to - float64(k)*7*86400
				rows = append(rows, row{ch, start, end, time.Unix(int64(end), 0).UTC().Format(time.RFC3339)})
			}
		}
	}
	return benchInTx(ctx, d, "digests", len(rows), `INSERT INTO digests (channel_id, period_from, period_to, type, summary, created_at)
		VALUES (?, ?, ?, 'channel', 'synthetic digest', ?)`,
		func(i int) []any { r := rows[i]; return []any{r.ch, r.from, r.to, r.created} })
}

// benchWords is the vocabulary: common words first, then a long tail of
// made-up terms; skewed picks favour the head. Built on first use, so a
// process that links this package but never generates pays nothing at init.
var benchWords = sync.OnceValue(func() []string {
	w := strings.Fields(`the a to and of in is for on that it with we this be are can will
		release deploy build review meeting update plan team issue fix test ticket service
		please thanks today tomorrow check sync status draft merge branch schedule notes`)
	for i := range 5000 {
		w = append(w, fmt.Sprintf("term%04d", i))
	}
	return w
})

// text is one message body: 5–40 words, or for a LongTextShare of them
// 3–12 KB (spilling the row to overflow pages); a MentionRate carry a
// mention, cycling the owner's strict and resolved forms and the colliding
// id's two forms; a LinkRate carry a Confluence page link.
func (g *benchGen) text() string {
	var b strings.Builder
	vocab := benchWords()
	words := 5 + g.r.IntN(36)
	if g.r.Float64() < g.p.LongTextShare {
		words = (3000 + g.r.IntN(9000)) / 7
	}
	for i := range words {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(vocab[skewed(g.r, len(vocab))])
	}
	if g.r.Float64() < g.p.MentionRate {
		forms := []string{"<@" + benchOwnerRawID + ">", "<@" + benchOwnerRawID + "|owner>",
			"<@" + benchCollidingRawID + ">", "<@" + benchCollidingRawID + "|other>"}
		b.WriteString(" " + forms[g.mentions%len(forms)] + " can you look")
		g.mentions++
	}
	if g.r.Float64() < g.p.LinkRate {
		n := 1000 + g.r.IntN(9000)
		fmt.Fprintf(&b, " see https://acme.atlassian.net/wiki/spaces/ENG/pages/%d/Page-%d", n, n)
	}
	return b.String()
}

// skewed picks an index in [0, n) favouring the low end (a long tail).
func skewed(r *rand.Rand, n int) int {
	u := r.Float64()
	return min(int(u*u*u*float64(n)), n-1)
}

// share is account a's part of total spread over accounts (the first
// accounts take the remainder).
func share(total, accounts, a int) int {
	n := total / accounts
	if a < total%accounts {
		n++
	}
	return n
}

// errNoBenchOwner is returned by BenchOwnerFor for a raw id no account has.
var errNoBenchOwner = errors.New("no Slack account has that current user")

// BenchOwnerFor returns the namespaced current user and account id of the
// first Slack account whose current user has the raw id rawID. TEST-ONLY.
func BenchOwnerFor(ctx context.Context, c *sql.Conn, rawID string) (string, int64, error) {
	var user string
	var account int64
	err := c.QueryRowContext(ctx, `SELECT current_user_id, id FROM slack_accounts
		WHERE current_user_id = id || ':' || ? ORDER BY id LIMIT 1`, rawID).Scan(&user, &account)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, errNoBenchOwner
	}
	if err != nil {
		return "", 0, fmt.Errorf("looking up the bench owner: %w", err)
	}
	return user, account, nil
}

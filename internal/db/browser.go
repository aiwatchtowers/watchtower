package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

// browserTimeLayout is fixed width, so stored stamps compare as text (the
// newest browser_logins.updated_at wins an upsert).
const browserTimeLayout = "2006-01-02T15:04:05.000000000Z"

func browserStamp(t time.Time) string { return t.UTC().Format(browserTimeLayout) }

func parseBrowserStamp(s string) (time.Time, error) {
	t, err := time.Parse(browserTimeLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("browser stamp %q: %w", s, err)
	}
	return t, nil
}

// browserIDNA is UTS #46 lookup the way browsers apply it: idna.Lookup
// without the hyphen check (Chrome accepts "r3---video.example.com") and
// without STD3 rules (it accepts "_dmarc.example.com" too).
var browserIDNA = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.CheckJoiners(true),
	idna.CheckHyphens(false), idna.StrictDomainName(false))

// browserDots are the full stops UTS #46 maps to "." (ideographic,
// fullwidth, halfwidth ideographic).
var browserDots = strings.NewReplacer("\u3002", ".", "\uff0e", ".", "\uff61", ".")

// browserDomain is a domain as stored and matched, keyed the way a browser
// keys it: the full stops mapped and one trailing dot trimmed (decided
// before IDNA, so no label IDNA empties can pass for the root), then IDNA
// (browserIDNA, so "\u0130.example" is "xn--i-9bb.example"), then lower
// case. An invalid domain is an error: a disallowed rune, bad punycode, an
// empty label before or after IDNA, an "xn--" label that is not ASCII
// (it would alias the Unicode label it encodes), or any byte of the key
// outside [a-z0-9_.-] such as a space, "%", "/", ":" or "@".
func browserDomain(d string) (string, error) {
	m := strings.TrimSuffix(browserDots.Replace(d), ".")
	labels := strings.Split(m, ".")
	for _, l := range labels {
		if l == "" {
			return "", fmt.Errorf("invalid domain %q: empty label", d)
		}
		if len(l) >= 4 && strings.EqualFold(l[:4], "xn--") && strings.IndexFunc(l, isNonASCII) >= 0 {
			return "", fmt.Errorf("invalid domain %q: non-ASCII punycode label", d)
		}
	}
	a, err := browserIDNA.ToASCII(m)
	if err != nil {
		return "", fmt.Errorf("invalid domain %q: %w", d, err)
	}
	a = strings.ToLower(a)
	out := strings.Split(a, ".")
	if len(out) != len(labels) || slices.Contains(out, "") {
		return "", fmt.Errorf("invalid domain %q: empty label", d)
	}
	if i := strings.IndexFunc(a, notHostRune); i >= 0 {
		return "", fmt.Errorf("invalid domain %q: character %q", d, a[i])
	}
	return a, nil
}

func isNonASCII(r rune) bool { return r >= 0x80 }

// notHostRune is a rune a stored domain key never has: keys are [a-z0-9_.-]
// (an underscore stays, browsers accept it).
func notHostRune(r rune) bool {
	return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' && r != '.' && r != '-'
}

// validBrowserDomains is ds as browserDomain, without the invalid ones
// (which match nothing).
func validBrowserDomains(ds []string) []string {
	var out []string
	for _, d := range ds {
		if a, err := browserDomain(d); err == nil {
			out = append(out, a)
		}
	}
	return out
}

// BrowserLogin is a saved login of one registrable domain (migration 00230):
// that domain's storage state (cookies and localStorage) as JSON.
type BrowserLogin struct {
	Domain       string
	StorageState string
	Source       string // signin | session | chrome | firefox
	UpdatedAt    time.Time
}

// UpsertBrowserLogin writes the domain's saved login in one statement. The
// newer UpdatedAt wins: a write older than the stored row changes nothing
// (no merge of the two states). The domain is stored as browserDomain.
func (db *DB) UpsertBrowserLogin(ctx context.Context, l BrowserLogin) error {
	return db.UpsertBrowserLogins(ctx, []BrowserLogin{l})
}

// UpsertBrowserLogins writes several saved logins, each as
// UpsertBrowserLogin does, in one transaction: all of them or none. Every
// domain is checked before the transaction opens.
func (db *DB) UpsertBrowserLogins(ctx context.Context, ls []BrowserLogin) error {
	domains := make([]string, len(ls))
	for i, l := range ls {
		d, err := browserDomain(l.Domain)
		if err != nil {
			return fmt.Errorf("saving browser login: %w", err)
		}
		domains[i] = d
	}
	if len(ls) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("saving browser logins: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for i, l := range ls {
		if _, err := tx.ExecContext(ctx, `INSERT INTO browser_logins (domain, storage_state, source, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(domain) DO UPDATE SET storage_state = excluded.storage_state, source = excluded.source,
				updated_at = excluded.updated_at
			WHERE excluded.updated_at >= browser_logins.updated_at`,
			domains[i], l.StorageState, l.Source, browserStamp(l.UpdatedAt)); err != nil {
			return fmt.Errorf("saving browser login: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("saving browser logins: %w", err)
	}
	return nil
}

// BrowserLoginsFor returns the saved logins of the given domains and of
// their subdomains (app.example.com for example.com; never badexample.com),
// matched as browserDomain; an invalid domain matches nothing.
func (db *DB) BrowserLoginsFor(ctx context.Context, domains []string) ([]BrowserLogin, error) {
	domains = validBrowserDomains(domains)
	if len(domains) == 0 {
		return nil, nil
	}
	set, err := json.Marshal(domains)
	if err != nil {
		return nil, fmt.Errorf("encoding login domains: %w", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT domain, storage_state, source, updated_at FROM browser_logins l
		WHERE EXISTS (SELECT 1 FROM json_each(?) g WHERE l.domain = g.value
			OR (length(l.domain) > length(g.value) AND substr(l.domain, -length(g.value) - 1) = '.' || g.value))
		ORDER BY domain`, string(set))
	if err != nil {
		return nil, fmt.Errorf("reading browser logins: %w", err)
	}
	return scanBrowserLogins(rows)
}

func scanBrowserLogins(rows *sql.Rows) ([]BrowserLogin, error) {
	defer rows.Close()
	var out []BrowserLogin
	for rows.Next() {
		var l BrowserLogin
		var at string
		if err := rows.Scan(&l.Domain, &l.StorageState, &l.Source, &at); err != nil {
			return nil, fmt.Errorf("scanning browser login: %w", err)
		}
		t, err := parseBrowserStamp(at)
		if err != nil {
			return nil, err
		}
		l.UpdatedAt = t
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading browser logins: %w", err)
	}
	return out, nil
}

// DeleteBrowserLogin removes the domain's saved login (matched as
// browserDomain); an invalid domain has none, so nothing is deleted.
func (db *DB) DeleteBrowserLogin(ctx context.Context, domain string) error {
	key, err := browserDomain(domain)
	if err != nil {
		return nil //nolint:nilerr // an invalid domain was never stored
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM browser_logins WHERE domain = ?`, key); err != nil {
		return fmt.Errorf("deleting browser login: %w", err)
	}
	return nil
}

// BrowserStamp is t as browser rows store it (browserTimeLayout): fixed
// width UTC, so stamps compare as text. Callers that fill a BrowserGrant's
// CreatedAt use it.
func BrowserStamp(t time.Time) string { return browserStamp(t) }

// BrowserGrant is a browser grant (migration 00246): an owner ask of a
// workbench session (AskID) or an agent_actions card of a chat (ActionID),
// exactly one of them (0 = NULL), filed for one Desktop browser instance
// (InstanceKey "session:N" / "chat:N", InstanceID its UUID), which alone
// honours it. GrantedDomains, CookieSource and GrantedAt are the owner's
// decision, set once by its first reader (SetBrowserGrantDecision);
// SigninDomains are the hosts the owner allowed from the panel. Stamps are
// BrowserStamp text; GrantedAt is "" until decided. EndedAt is NULL while
// the grant lives. A connect run's grant (InstanceKey "connect:N", migration
// 00277) has neither ask nor card and is inserted granted
// (InsertConnectBrowserGrant).
type BrowserGrant struct {
	ID, AskID, ActionID                    int64
	InstanceKey, InstanceID                string
	Domains, GrantedDomains, SigninDomains []string
	CookieSource                           string
	CreatedAt, GrantedAt                   string
	EndedAt                                sql.NullString
}

// BrowserCookieSources are the values of browser_grants.cookie_source a
// decision may set ("" is the undecided row's).
var BrowserCookieSources = []string{"logins", "chrome", "firefox", "none"}

// browserDomainList is ds keyed as browserDomain, as stored JSON; what
// names the list in an error.
func browserDomainList(what string, ds []string) (string, error) {
	keys := make([]string, len(ds))
	for i, d := range ds {
		k, err := browserDomain(d)
		if err != nil {
			return "", fmt.Errorf("%s: %w", what, err)
		}
		keys[i] = k
	}
	b, err := json.Marshal(keys)
	if err != nil {
		return "", fmt.Errorf("encoding %s: %w", what, err)
	}
	return string(b), nil
}

// InsertBrowserGrantTx records g inside tx, the transaction that inserts its
// ask or card, so neither is ever visible without its grant row (the
// Watchman refusals key off that row), and returns the grant's id. Its
// domains are stored as browserDomain; an invalid one refuses the grant. The
// row is undecided. The table's CHECK refuses a session's or a chat's grant
// with both or neither of AskID and ActionID, and every connect run's: that
// one has no ask or card and is never undecided (InsertConnectBrowserGrant).
func (db *DB) InsertBrowserGrantTx(tx *sql.Tx, g BrowserGrant) (int64, error) {
	domains, err := browserDomainList("grant domains", g.Domains)
	if err != nil {
		return 0, fmt.Errorf("inserting browser grant for %s: %w", g.InstanceKey, err)
	}
	ask := sql.NullInt64{Int64: g.AskID, Valid: g.AskID != 0}
	action := sql.NullInt64{Int64: g.ActionID, Valid: g.ActionID != 0}
	res, err := tx.Exec(`INSERT INTO browser_grants (ask_id, action_id, instance_key, instance_id, domains, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, ask, action, g.InstanceKey, g.InstanceID, domains, g.CreatedAt)
	if err != nil {
		return 0, fmt.Errorf("inserting browser grant for %s: %w", g.InstanceKey, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("inserting browser grant for %s: %w", g.InstanceKey, err)
	}
	return id, nil
}

// maxConnectRun is the largest run number a connect key may carry: 2^53-1,
// the largest integer a JSON number holds exactly.
const maxConnectRun = 1<<53 - 1

// checkConnectKey refuses a key that is not "connect:N", N a decimal number
// from 1 to maxConnectRun with no sign and no leading zero. The table's GLOB
// checks the first digit only.
func checkConnectKey(key string) error {
	num, ok := strings.CutPrefix(key, "connect:")
	if !ok {
		return errors.New("not a connect run's key")
	}
	n, err := strconv.ParseInt(num, 10, 64)
	if err != nil {
		return fmt.Errorf("connect run number: %w", err)
	}
	if n < 1 || n > maxConnectRun || strconv.FormatInt(n, 10) != num {
		return fmt.Errorf("connect run number %q is not a plain number from 1 to %d", num, int64(maxConnectRun))
	}
	return nil
}

// InsertConnectBrowserGrant records a connect run's grant inside tx and
// returns its id: key is "connect:N", instanceID the run's browser. The
// owner's Start is the answer, so the row has no ask and no card and is
// granted from the start: domains (the playbook's, at least one, stored as
// browserDomain) are both asked for and allowed, cookieSource is one of
// BrowserCookieSources, now is when. Any other key is refused before the
// insert (checkConnectKey). The caller looks for the instance's open row
// first, in the same tx (OpenBrowserGrantOfInstance): one browser has one
// open grant.
func (db *DB) InsertConnectBrowserGrant(ctx context.Context, tx *sql.Tx, key string, instanceID string, domains []string, cookieSource string, now time.Time) (int64, error) {
	if err := checkConnectKey(key); err != nil {
		return 0, fmt.Errorf("inserting browser grant for %q: %w", key, err)
	}
	if !slices.Contains(BrowserCookieSources, cookieSource) {
		return 0, fmt.Errorf("inserting browser grant for %s: cookie source %q", key, cookieSource)
	}
	if len(domains) == 0 {
		return 0, fmt.Errorf("inserting browser grant for %s: no domains", key)
	}
	list, err := browserDomainList("grant domains", domains)
	if err != nil {
		return 0, fmt.Errorf("inserting browser grant for %s: %w", key, err)
	}
	at := browserStamp(now)
	res, err := tx.ExecContext(ctx, `INSERT INTO browser_grants
		(instance_key, instance_id, domains, granted_domains, cookie_source, created_at, granted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, key, instanceID, list, list, cookieSource, at, at)
	if err != nil {
		return 0, fmt.Errorf("inserting browser grant for %s: %w", key, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("inserting browser grant for %s: %w", key, err)
	}
	return id, nil
}

// OpenBrowserGrantOfInstance is the newest grant of browser instanceID that
// has not ended, read inside tx; ok is false when there is none.
func (db *DB) OpenBrowserGrantOfInstance(ctx context.Context, tx *sql.Tx, instanceID string) (g BrowserGrant, ok bool, err error) {
	g, err = scanBrowserGrant(tx.QueryRowContext(ctx, `SELECT `+browserGrantColumns+` FROM browser_grants
		WHERE instance_id = ? AND ended_at IS NULL ORDER BY id DESC LIMIT 1`, instanceID))
	if errors.Is(err, sql.ErrNoRows) {
		return BrowserGrant{}, false, nil
	}
	if err != nil {
		return BrowserGrant{}, false, fmt.Errorf("reading the open browser grant: %w", err)
	}
	return g, true, nil
}

const browserGrantColumns = `id, ask_id, action_id, instance_key, instance_id, domains, granted_domains,
	signin_domains, cookie_source, created_at, granted_at, ended_at`

func scanBrowserGrant(row interface{ Scan(dest ...any) error }) (BrowserGrant, error) {
	var g BrowserGrant
	var ask, action sql.NullInt64
	var domains, granted, signin string
	if err := row.Scan(&g.ID, &ask, &action, &g.InstanceKey, &g.InstanceID, &domains, &granted, &signin,
		&g.CookieSource, &g.CreatedAt, &g.GrantedAt, &g.EndedAt); err != nil {
		return BrowserGrant{}, err
	}
	g.AskID, g.ActionID = ask.Int64, action.Int64
	for _, f := range []struct {
		name string
		raw  string
		dst  *[]string
	}{{"domains", domains, &g.Domains}, {"granted_domains", granted, &g.GrantedDomains}, {"signin_domains", signin, &g.SigninDomains}} {
		if f.raw == "" {
			continue
		}
		if err := json.Unmarshal([]byte(f.raw), f.dst); err != nil {
			return BrowserGrant{}, fmt.Errorf("browser grant #%d: %s: %w", g.ID, f.name, err)
		}
	}
	return g, nil
}

// PendingBrowserGrant is the newest grant of the instance (instanceKey and
// instanceID) that has not ended; ok is false when there is none.
func (db *DB) PendingBrowserGrant(ctx context.Context, instanceKey, instanceID string) (g BrowserGrant, ok bool, err error) {
	g, err = scanBrowserGrant(db.QueryRowContext(ctx, `SELECT `+browserGrantColumns+` FROM browser_grants
		WHERE instance_key = ? AND instance_id = ? AND ended_at IS NULL ORDER BY id DESC LIMIT 1`, instanceKey, instanceID))
	if errors.Is(err, sql.ErrNoRows) {
		return BrowserGrant{}, false, nil
	}
	if err != nil {
		return BrowserGrant{}, false, fmt.Errorf("reading pending browser grant: %w", err)
	}
	return g, true, nil
}

// LatestBrowserGrant is the newest grant filed for instanceKey, whatever
// browser instance it was filed for and whether or not it ended; ok is false
// when the key never had one. It only explains why a call has no grant:
// nothing may run on it (PendingBrowserGrant is the one to honour).
func (db *DB) LatestBrowserGrant(ctx context.Context, instanceKey string) (g BrowserGrant, ok bool, err error) {
	g, err = scanBrowserGrant(db.QueryRowContext(ctx, `SELECT `+browserGrantColumns+` FROM browser_grants
		WHERE instance_key = ? ORDER BY id DESC LIMIT 1`, instanceKey))
	if errors.Is(err, sql.ErrNoRows) {
		return BrowserGrant{}, false, nil
	}
	if err != nil {
		return BrowserGrant{}, false, fmt.Errorf("reading the latest browser grant: %w", err)
	}
	return g, true, nil
}

// LiveBrowserGrants are the grants that have not ended, oldest first, the
// ones still waiting for the owner included (an empty GrantedAt).
func (db *DB) LiveBrowserGrants(ctx context.Context) ([]BrowserGrant, error) {
	return db.browserGrants(ctx, `WHERE ended_at IS NULL ORDER BY id`)
}

// InstanceBrowserGrants are the grants of one browser instance
// (instanceKey and instanceID) that have not ended, newest first, the ones
// still waiting for the owner included.
func (db *DB) InstanceBrowserGrants(ctx context.Context, instanceKey, instanceID string) ([]BrowserGrant, error) {
	return db.browserGrants(ctx, `WHERE instance_key = ? AND instance_id = ? AND ended_at IS NULL ORDER BY id DESC`,
		instanceKey, instanceID)
}

func (db *DB) browserGrants(ctx context.Context, where string, args ...any) ([]BrowserGrant, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+browserGrantColumns+` FROM browser_grants `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("reading live browser grants: %w", err)
	}
	defer rows.Close()
	var out []BrowserGrant
	for rows.Next() {
		g, err := scanBrowserGrant(rows)
		if err != nil {
			return nil, fmt.Errorf("reading live browser grants: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading live browser grants: %w", err)
	}
	return out, nil
}

// UngrantedBrowserGrantTx is the newest grant of the instance that still
// waits for its decision, read inside the transaction that files the next
// one: two requests at once file one ask. ok is false when there is none.
func (db *DB) UngrantedBrowserGrantTx(tx *sql.Tx, instanceKey, instanceID string) (g BrowserGrant, ok bool, err error) {
	g, err = scanBrowserGrant(tx.QueryRow(`SELECT `+browserGrantColumns+` FROM browser_grants
		WHERE instance_key = ? AND instance_id = ? AND granted_at = '' AND ended_at IS NULL
		ORDER BY id DESC LIMIT 1`, instanceKey, instanceID))
	if errors.Is(err, sql.ErrNoRows) {
		return BrowserGrant{}, false, nil
	}
	if err != nil {
		return BrowserGrant{}, false, fmt.Errorf("reading the waiting browser grant: %w", err)
	}
	return g, true, nil
}

// SetBrowserGrantDecision writes the owner's decision on grant id: the
// domains allowed (stored as browserDomain; an invalid one refuses the
// write), the cookie source (one of BrowserCookieSources) and when. Only the
// first reader writes it: the update needs an empty granted_at and a NULL
// ended_at, so false means another reader decided first or the grant ended (an
// ended grant never becomes granted; spec §15), and the caller re-reads.
func (db *DB) SetBrowserGrantDecision(ctx context.Context, id int64, granted []string, cookieSource string, at time.Time) (bool, error) {
	if !slices.Contains(BrowserCookieSources, cookieSource) {
		return false, fmt.Errorf("deciding browser grant #%d: cookie source %q", id, cookieSource)
	}
	domains, err := browserDomainList("granted domains", granted)
	if err != nil {
		return false, fmt.Errorf("deciding browser grant #%d: %w", id, err)
	}
	res, err := db.ExecContext(ctx, `UPDATE browser_grants SET granted_domains = ?, cookie_source = ?, granted_at = ?
		WHERE id = ? AND granted_at = '' AND ended_at IS NULL`, domains, cookieSource, browserStamp(at), id)
	if err != nil {
		return false, fmt.Errorf("deciding browser grant #%d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("deciding browser grant #%d: %w", id, err)
	}
	return n == 1, nil
}

// EndBrowserGrant marks grant id ended at at; an ended grant keeps its first
// end.
func (db *DB) EndBrowserGrant(ctx context.Context, id int64, at time.Time) error {
	if _, err := db.ExecContext(ctx, `UPDATE browser_grants SET ended_at = ? WHERE id = ? AND ended_at IS NULL`,
		browserStamp(at), id); err != nil {
		return fmt.Errorf("ending browser grant #%d: %w", id, err)
	}
	return nil
}

// EndUngrantedBrowserGrant ends grant id, as of at, when it was never
// granted and has not ended: the CLI's end of a grant whose answer is dead
// (refused, withdrawn, not the owner's; BROWSER-04). It leaves a granted row
// to the Desktop and keeps a first end, so it races with neither.
func (db *DB) EndUngrantedBrowserGrant(ctx context.Context, id int64, at time.Time) error {
	if _, err := db.ExecContext(ctx, `UPDATE browser_grants SET ended_at = ?
		WHERE id = ? AND granted_at = '' AND ended_at IS NULL`, browserStamp(at), id); err != nil {
		return fmt.Errorf("ending ungranted browser grant #%d: %w", id, err)
	}
	return nil
}

// EndBrowserGrantWithdrawingAsk ends askID's grant and, in the same
// transaction, withdraws the ask (WithdrawnByAgent) while it is still open
// in workbench workbenchID: an ended grant never leaves an ask waiting for
// nothing, and a failure leaves both as they were. An answered (or
// otherwise closed) ask keeps its status and answer.
func (db *DB) EndBrowserGrantWithdrawingAsk(workbenchID, askID int64, at time.Time) error {
	return db.WithTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE browser_grants SET ended_at = ? WHERE ask_id = ? AND ended_at IS NULL`,
			browserStamp(at), askID); err != nil {
			return fmt.Errorf("ending browser grant of ask #%d: %w", askID, err)
		}
		if _, err := tx.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = ?, withdrawn_at = `+askNowSQL+`
			WHERE id = ? AND project_id = ? AND status = 'open'`, WithdrawnByAgent, askID, workbenchID); err != nil {
			return fmt.Errorf("withdrawing ask #%d: %w", askID, err)
		}
		return nil
	})
}

// BrowserGrantCardWithdrawn is the error a chat's grant card carries once
// its grant ended before the owner answered it.
const BrowserGrantCardWithdrawn = "withdrawn: the browser grant ended before it was answered"

// The tools of the agent browser's chat cards (agent_actions.tool).
const (
	BrowserGrantCardTool  = "browser_grant"
	BrowserSigninCardTool = "browser_signin"
)

// CloseBrowserGrantCard closes a chat's grant card nobody answered (it
// expired, or the chat stopped) with reason, and ends its grant in the same
// transaction. Only the call that owns the card may (asked: its row's created_at
// as this call filed it, or TakeBrowserGrantCard's). False: the owner answered or closed
// the card first, or another call owns it, and nothing was written.
func (db *DB) CloseBrowserGrantCard(actionID int64, asked, reason string, at time.Time) (bool, error) {
	var closed []int64
	notify := func() {}
	err := db.WithTx(func(tx *sql.Tx) (err error) {
		var owns bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM browser_grants WHERE action_id = ? AND created_at = ?)`,
			actionID, asked).Scan(&owns); err != nil {
			return fmt.Errorf("reading browser grant card #%d: %w", actionID, err)
		}
		if !owns {
			return nil
		}
		closed, notify, err = db.SettleAgentActionsTx(tx, []int64{actionID}, []string{"pending"}, reason)
		if err != nil || len(closed) == 0 {
			return err
		}
		if _, err := tx.Exec(`UPDATE browser_grants SET ended_at = ?
			WHERE action_id = ? AND granted_at = '' AND ended_at IS NULL`, browserStamp(at), actionID); err != nil {
			return fmt.Errorf("ending browser grant of card #%d: %w", actionID, err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	notify()
	return len(closed) > 0, nil
}

// TakeBrowserGrantCard makes the caller the owner of a grant card that still
// waits, by stamping its row as asked anew: the returned created_at is later
// than any before it, so CloseBrowserGrantCard refuses the call that had the
// card. False: the card no longer waits.
func (db *DB) TakeBrowserGrantCard(actionID int64, at time.Time) (asked string, took bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		var last string
		err := tx.QueryRow(`SELECT g.created_at FROM browser_grants g JOIN agent_actions a ON a.id = g.action_id
			WHERE a.id = ? AND a.tool = ? AND a.status = 'pending'`, actionID, BrowserGrantCardTool).Scan(&last)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		before, err := parseBrowserStamp(last)
		if err != nil {
			return err
		}
		if !at.After(before) {
			at = before.Add(time.Nanosecond)
		}
		asked, took = browserStamp(at), true
		_, err = tx.Exec(`UPDATE browser_grants SET created_at = ? WHERE action_id = ?`, asked, actionID)
		return err
	})
	if err != nil {
		return "", false, fmt.Errorf("taking over browser grant card #%d: %w", actionID, err)
	}
	return asked, took, nil
}

// CloseBrowserGrantAsk withdraws ask askID of workbench workbenchID while it
// is still open and ends its never-granted row in the same transaction.
// False: the ask was answered or closed first, and nothing was written.
func (db *DB) CloseBrowserGrantAsk(workbenchID, askID int64, at time.Time) (closed bool, err error) {
	err = db.WithTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE owner_asks SET status = 'withdrawn', withdrawn_reason = ?, withdrawn_at = `+askNowSQL+`
			WHERE id = ? AND project_id = ? AND status = 'open'`, WithdrawnByAgent, askID, workbenchID)
		if err != nil {
			return fmt.Errorf("withdrawing ask #%d: %w", askID, err)
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		if _, err := tx.Exec(`UPDATE browser_grants SET ended_at = ?
			WHERE ask_id = ? AND granted_at = '' AND ended_at IS NULL`, browserStamp(at), askID); err != nil {
			return fmt.Errorf("ending browser grant of ask #%d: %w", askID, err)
		}
		closed = true
		return nil
	})
	return closed && err == nil, err
}

// FileBrowserGrantCard files a chat's grant card with its grant row g in one
// transaction and returns the row. An instance whose earlier grant still
// waits for the owner gets that one back (filed false), and nothing is
// written.
func (db *DB) FileBrowserGrantCard(card AgentAction, g BrowserGrant) (_ BrowserGrant, filed bool, err error) {
	card.Tool = BrowserGrantCardTool
	var waiting BrowserGrant
	_, err = db.InsertAgentAction(card, func(tx *sql.Tx, id int64) error {
		w, ok, err := db.UngrantedBrowserGrantTx(tx, g.InstanceKey, g.InstanceID)
		if err != nil {
			return err
		}
		if ok {
			waiting = w
			return errBrowserCardWaits
		}
		g.ActionID = id
		g.ID, err = db.InsertBrowserGrantTx(tx, g)
		return err
	})
	if errors.Is(err, errBrowserCardWaits) {
		return waiting, false, nil
	}
	if err != nil {
		return BrowserGrant{}, false, fmt.Errorf("filing a browser grant card: %w", err)
	}
	return g, true, nil
}

// errBrowserCardWaits rolls back a card whose question already waits.
var errBrowserCardWaits = errors.New("the owner already has this card")

// FileBrowserSigninCard files chat card.ConversationID's sign-in card, or
// returns the one with the same args that still waits (filed false).
func (db *DB) FileBrowserSigninCard(card AgentAction) (id int64, filed bool, err error) {
	card.Tool = BrowserSigninCardTool
	var waiting int64
	id, err = db.InsertAgentAction(card, func(tx *sql.Tx, id int64) error {
		err := tx.QueryRow(`SELECT id FROM agent_actions WHERE conversation_id = ? AND tool = ? AND args_json = ?
			AND status = 'pending' AND id <> ? ORDER BY id LIMIT 1`,
			card.ConversationID, BrowserSigninCardTool, card.ArgsJSON, id).Scan(&waiting)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return errBrowserCardWaits
	})
	if errors.Is(err, errBrowserCardWaits) {
		return waiting, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("filing a sign-in card: %w", err)
	}
	return id, true, nil
}

// CloseOtherBrowserSigninCards closes every unanswered sign-in card of chat
// conversationID but keep, with reason.
func (db *DB) CloseOtherBrowserSigninCards(conversationID, keep int64, reason string) error {
	return db.closeBrowserSigninCards(`conversation_id = ? AND id <> ?`, reason, conversationID, keep)
}

// CloseBrowserSigninCard closes a sign-in card while it is unanswered, with
// reason; an answered one stays as it is.
func (db *DB) CloseBrowserSigninCard(actionID int64, reason string) error {
	return db.closeBrowserSigninCards(`id = ?`, reason, actionID)
}

func (db *DB) closeBrowserSigninCards(where, reason string, args ...any) error {
	notify := func() {}
	err := db.WithTx(func(tx *sql.Tx) error {
		//nolint:gosec // G202: where is one of the two constants above; every value is a bound arg.
		rows, err := tx.Query(`SELECT id FROM agent_actions WHERE tool = ? AND status = 'pending' AND `+where,
			append([]any{BrowserSigninCardTool}, args...)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_, notify, err = db.SettleAgentActionsTx(tx, ids, []string{"pending"}, reason)
		return err
	})
	if err != nil {
		return fmt.Errorf("closing sign-in cards: %w", err)
	}
	notify()
	return nil
}

// EndBrowserGrantWithdrawingAction is EndBrowserGrantWithdrawingAsk for a
// chat's grant card: it ends actionID's grant and, in the same transaction,
// settles the card while it is still pending (SettleAgentActionsTx, with
// BrowserGrantCardWithdrawn), so it never waits on the owner for nothing; a
// failure leaves both as they were. A card the owner already answered keeps
// its status. The approval hook runs once the transaction committed.
func (db *DB) EndBrowserGrantWithdrawingAction(actionID int64, at time.Time) error {
	notify := func() {}
	err := db.WithTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE browser_grants SET ended_at = ? WHERE action_id = ? AND ended_at IS NULL`,
			browserStamp(at), actionID); err != nil {
			return fmt.Errorf("ending browser grant of card #%d: %w", actionID, err)
		}
		_, n, err := db.SettleAgentActionsTx(tx, []int64{actionID}, []string{"pending"}, BrowserGrantCardWithdrawn)
		if err != nil {
			return fmt.Errorf("withdrawing card #%d: %w", actionID, err)
		}
		notify = n
		return nil
	})
	if err != nil {
		return err
	}
	notify()
	return nil
}

// AgentBrowserEnabled reports workbench workbenchID's agent browser switch
// (projects.agent_browser, on by default). A workbench that does not exist
// is ErrWorkbenchNotFound: callers treat any error as off.
func (db *DB) AgentBrowserEnabled(ctx context.Context, workbenchID int64) (bool, error) {
	var on bool
	err := db.QueryRowContext(ctx, `SELECT agent_browser FROM projects WHERE id = ?`, workbenchID).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("reading the agent browser switch of workbench #%d: %w", workbenchID, ErrWorkbenchNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("reading the agent browser switch of workbench #%d: %w", workbenchID, err)
	}
	return on, nil
}

// SetAgentBrowser turns workbench workbenchID's agent browser on or off. A
// workbench that does not exist is ErrWorkbenchNotFound.
func (db *DB) SetAgentBrowser(ctx context.Context, workbenchID int64, on bool) error {
	res, err := db.ExecContext(ctx, `UPDATE projects SET agent_browser = ? WHERE id = ?`, on, workbenchID)
	if err != nil {
		return fmt.Errorf("setting the agent browser switch of workbench #%d: %w", workbenchID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("setting the agent browser switch of workbench #%d: %w", workbenchID, err)
	}
	if n == 0 {
		return fmt.Errorf("setting the agent browser switch of workbench #%d: %w", workbenchID, ErrWorkbenchNotFound)
	}
	return nil
}

// AgentBrowserInChats reports the workspace's "Agent browser in chats"
// switch (agent_browser_settings.chats) for chats bound to no workbench; no
// row is on.
func (db *DB) AgentBrowserInChats(ctx context.Context) (bool, error) {
	var on bool
	err := db.QueryRowContext(ctx, `SELECT chats FROM agent_browser_settings WHERE id = 1`).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the agent browser in chats switch: %w", err)
	}
	return on, nil
}

// SetAgentBrowserInChats writes the "Agent browser in chats" switch (one row,
// upserted). Last write wins.
func (db *DB) SetAgentBrowserInChats(ctx context.Context, on bool) error {
	if _, err := db.ExecContext(ctx, `INSERT INTO agent_browser_settings (id, chats) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET chats = excluded.chats`, on); err != nil {
		return fmt.Errorf("setting the agent browser in chats switch: %w", err)
	}
	return nil
}

// InsertBrowserSigninTx records askID, a browser_login sign-in ask, inside
// tx, the transaction that inserts it: the ask is never visible without its
// row, so it is owner-only from the start (IsBrowserGrantAsk).
func (db *DB) InsertBrowserSigninTx(tx *sql.Tx, askID int64, at time.Time) error {
	if _, err := tx.Exec(`INSERT INTO browser_sign_ins (ask_id, created_at) VALUES (?, ?)`, askID, browserStamp(at)); err != nil {
		return fmt.Errorf("inserting browser sign-in for ask #%d: %w", askID, err)
	}
	return nil
}

// BrowserSignin is one open sign-in ask.
type BrowserSignin struct {
	AskID int64
	Title string
}

// OpenBrowserSignins are the sign-in asks of terminal session sessionID that
// still wait for the owner, oldest first.
func (db *DB) OpenBrowserSignins(ctx context.Context, sessionID int64) ([]BrowserSignin, error) {
	rows, err := db.QueryContext(ctx, `SELECT a.id, a.title FROM browser_sign_ins s JOIN owner_asks a ON a.id = s.ask_id
		WHERE a.session_id = ? AND a.status = 'open' ORDER BY a.id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading open browser sign-ins: %w", err)
	}
	defer rows.Close()
	var out []BrowserSignin
	for rows.Next() {
		var b BrowserSignin
		if err := rows.Scan(&b.AskID, &b.Title); err != nil {
			return nil, fmt.Errorf("reading open browser sign-ins: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading open browser sign-ins: %w", err)
	}
	return out, nil
}

// IsBrowserGrantAsk reports whether askID is an agent browser ask only the
// owner answers: a grant (a browser_grants row) or a sign-in window's ask
// (a browser_sign_ins row). Callers that refuse such an ask treat an error
// as a refusal, never as "not a grant".
func (db *DB) IsBrowserGrantAsk(ctx context.Context, askID int64) (bool, error) {
	var yes bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM browser_grants WHERE ask_id = ?)
		OR EXISTS (SELECT 1 FROM browser_sign_ins WHERE ask_id = ?)`, askID, askID).Scan(&yes)
	if err != nil {
		return false, fmt.Errorf("checking ask #%d for a browser grant: %w", askID, err)
	}
	return yes, nil
}

// BrowserDomain is d keyed the way browser_logins and browser_grants store
// it (browserDomain): the agent browser matches hosts against a grant in
// the same form.
func BrowserDomain(d string) (string, error) { return browserDomain(d) }

// AskAnsweredByWatchman reports whether Watchman, not the owner, wrote ask
// askID's answer: the project's Watchman chat answered it
// (orchestrator_answers), or the twin did (its journal's authorship rule,
// wmTwinAnswered, or a done item that answered it). The agent browser
// honours a grant only from the owner's own answer (BROWSER-04), so a
// caller treats an error as "Watchman's" too.
func (db *DB) AskAnsweredByWatchman(ctx context.Context, askID int64) (bool, error) {
	var yes bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM owner_asks q WHERE q.id = ? AND (`+
		wmOrchestratorAnswered("q")+` OR `+wmTwinAnswered("q")+` OR EXISTS (SELECT 1 FROM watchman_items w
			WHERE w.ref_kind = 'ask' AND w.ref_id = q.id AND w.kind != 'handover' AND w.state = 'done' AND w.outcome = 'answered')))`,
		askID).Scan(&yes)
	if err != nil {
		return false, fmt.Errorf("reading who answered ask #%d: %w", askID, err)
	}
	return yes, nil
}

// BrowserAuditRow is one agent browser call: ids and sizes only, never page
// text or a URL's query string. AskID is 0 for a call outside a grant;
// ConversationID is set for a chat's call and ConnectRun (the N of
// "connect:N") for a connect run's, both with SessionID 0; 0 = NULL. OK is
// nil while the call runs: a CLI killed mid-call leaves it nil
// ("unfinished").
type BrowserAuditRow struct {
	ID             int64
	SessionID      int64
	ConversationID int64
	ConnectRun     int64
	AskID          int64
	Tool           string
	Host           string
	BytesOut       int64
	OK             *bool
	CreatedAt      time.Time
}

// InsertBrowserAudit appends r in one statement.
func (db *DB) InsertBrowserAudit(ctx context.Context, r BrowserAuditRow) error {
	_, err := db.StartBrowserAudit(ctx, r)
	return err
}

// StartBrowserAudit appends r in one statement and returns its id: the row
// of a call about to run has a nil OK, which FinishBrowserAudit fills in. A
// call that never finishes (its process was killed) leaves it NULL.
func (db *DB) StartBrowserAudit(ctx context.Context, r BrowserAuditRow) (int64, error) {
	ask := sql.NullInt64{Int64: r.AskID, Valid: r.AskID != 0}
	conv := sql.NullInt64{Int64: r.ConversationID, Valid: r.ConversationID != 0}
	run := sql.NullInt64{Int64: r.ConnectRun, Valid: r.ConnectRun != 0}
	var ok sql.NullBool
	if r.OK != nil {
		ok = sql.NullBool{Bool: *r.OK, Valid: true}
	}
	of := fmt.Sprintf("session %d", r.SessionID)
	if r.ConversationID != 0 {
		of = fmt.Sprintf("chat %d", r.ConversationID)
	}
	if r.ConnectRun != 0 {
		of = fmt.Sprintf("connect run %d", r.ConnectRun)
	}
	res, err := db.ExecContext(ctx, `INSERT INTO browser_audit (session_id, conversation_id, connect_run, ask_id, tool, host, bytes_out, ok, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.SessionID, conv, run, ask, r.Tool, r.Host, r.BytesOut, ok, browserStamp(r.CreatedAt))
	if err != nil {
		return 0, fmt.Errorf("writing browser audit for %s: %w", of, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("writing browser audit for %s: %w", of, err)
	}
	return id, nil
}

// FinishBrowserAudit writes the outcome of the call whose row is id: ok and
// the size of what it returned, nothing else. Only an unfinished row is
// finished; a row already finished keeps its outcome and is an error, as a
// missing one is.
func (db *DB) FinishBrowserAudit(ctx context.Context, id int64, ok bool, bytesOut int64) error {
	res, err := db.ExecContext(ctx, `UPDATE browser_audit SET ok = ?, bytes_out = ? WHERE id = ? AND ok IS NULL`, ok, bytesOut, id)
	if err != nil {
		return fmt.Errorf("finishing browser audit row %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("finishing browser audit row %d: %w", id, err)
	}
	if n != 1 {
		return fmt.Errorf("finishing browser audit row %d: no unfinished row", id)
	}
	return nil
}

// BrowserAudit returns the audit rows of session sessionID, oldest first.
// Session 0 is no session: it reads every chat's rows (BrowserChatAudit reads
// one chat's), never a connect run's (ListBrowserAuditForConnect).
func (db *DB) BrowserAudit(ctx context.Context, sessionID int64) ([]BrowserAuditRow, error) {
	return db.browserAuditRows(ctx, `session_id = ? AND connect_run IS NULL ORDER BY id`, sessionID)
}

// BrowserChatAudit returns the audit rows of chat conversationID, oldest
// first.
func (db *DB) BrowserChatAudit(ctx context.Context, conversationID int64) ([]BrowserAuditRow, error) {
	return db.browserAuditRows(ctx, `conversation_id = ? ORDER BY id`, conversationID)
}

// ListBrowserAuditForConnect returns the audit rows of connect runs, every
// run's, newest first, at most limit; a limit of 0 or less returns nothing
// and reads nothing.
func (db *DB) ListBrowserAuditForConnect(ctx context.Context, limit int) ([]BrowserAuditRow, error) {
	if limit <= 0 {
		return nil, nil
	}
	return db.browserAuditRows(ctx, connectAuditRows, limit)
}

// connectAuditRows picks the connect runs' rows. The + keeps SQLite from
// walking the whole log by id for the order: it reads the few connect rows
// through idx_browser_audit_connect and sorts those.
const connectAuditRows = `connect_run IS NOT NULL ORDER BY +id DESC LIMIT ?`

// browserAuditRows are the audit rows of where: a condition and an order,
// with args for its placeholders.
func (db *DB) browserAuditRows(ctx context.Context, where string, args ...any) ([]BrowserAuditRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, session_id, conversation_id, connect_run, ask_id, tool, host, bytes_out, ok, created_at
		FROM browser_audit WHERE `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("reading browser audit: %w", err)
	}
	defer rows.Close()
	var out []BrowserAuditRow
	for rows.Next() {
		var r BrowserAuditRow
		var ask, conv, run sql.NullInt64
		var ok sql.NullBool
		var at string
		if err := rows.Scan(&r.ID, &r.SessionID, &conv, &run, &ask, &r.Tool, &r.Host, &r.BytesOut, &ok, &at); err != nil {
			return nil, fmt.Errorf("scanning browser audit: %w", err)
		}
		r.AskID, r.ConversationID, r.ConnectRun = ask.Int64, conv.Int64, run.Int64
		if ok.Valid {
			r.OK = new(ok.Bool)
		}
		if r.CreatedAt, err = parseBrowserStamp(at); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading browser audit: %w", err)
	}
	return out, nil
}

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

// BrowserGrant is a session's browser grant: the owner ask that asks for it,
// filed by one browser server process (ServerInstance), which alone honours
// it. EndedAt is zero while the grant lives.
type BrowserGrant struct {
	AskID          int64
	SessionID      int64
	ServerInstance string
	Domains        []string
	CreatedAt      time.Time
	EndedAt        time.Time
}

// InsertBrowserGrantTx records g inside tx, the transaction that inserts its
// ask, so the ask is never visible without its grant row (the Watchman
// refusals key off that row). Its domains are stored as browserDomain; an
// invalid one refuses the grant.
func (db *DB) InsertBrowserGrantTx(tx *sql.Tx, g BrowserGrant) error {
	keys := make([]string, len(g.Domains))
	for i, d := range g.Domains {
		k, err := browserDomain(d)
		if err != nil {
			return fmt.Errorf("inserting browser grant for ask #%d: %w", g.AskID, err)
		}
		keys[i] = k
	}
	domains, err := json.Marshal(keys)
	if err != nil {
		return fmt.Errorf("encoding grant domains: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO browser_grants (ask_id, session_id, server_instance, domains, created_at)
		VALUES (?, ?, ?, ?, ?)`, g.AskID, g.SessionID, g.ServerInstance, string(domains), browserStamp(g.CreatedAt)); err != nil {
		return fmt.Errorf("inserting browser grant for ask #%d: %w", g.AskID, err)
	}
	return nil
}

// PendingBrowserGrant is the newest grant of serverInstance that has not
// ended; ok is false when there is none.
func (db *DB) PendingBrowserGrant(ctx context.Context, serverInstance string) (g BrowserGrant, ok bool, err error) {
	var domains, created string
	err = db.QueryRowContext(ctx, `SELECT ask_id, session_id, server_instance, domains, created_at FROM browser_grants
		WHERE server_instance = ? AND ended_at IS NULL ORDER BY ask_id DESC LIMIT 1`, serverInstance).
		Scan(&g.AskID, &g.SessionID, &g.ServerInstance, &domains, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return BrowserGrant{}, false, nil
	}
	if err != nil {
		return BrowserGrant{}, false, fmt.Errorf("reading pending browser grant: %w", err)
	}
	if err := json.Unmarshal([]byte(domains), &g.Domains); err != nil {
		return BrowserGrant{}, false, fmt.Errorf("browser grant of ask #%d: domains: %w", g.AskID, err)
	}
	if g.CreatedAt, err = parseBrowserStamp(created); err != nil {
		return BrowserGrant{}, false, err
	}
	return g, true, nil
}

// EndBrowserGrant marks the grant of askID ended at at; an ended grant keeps
// its first end.
func (db *DB) EndBrowserGrant(ctx context.Context, askID int64, at time.Time) error {
	if _, err := db.ExecContext(ctx, `UPDATE browser_grants SET ended_at = ? WHERE ask_id = ? AND ended_at IS NULL`,
		browserStamp(at), askID); err != nil {
		return fmt.Errorf("ending browser grant of ask #%d: %w", askID, err)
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

// InsertBrowserSigninTx records askID, a browser_login sign-in ask, inside
// tx, the transaction that inserts it: the ask is never visible without its
// row, so it is owner-only from the start (IsBrowserGrantAsk).
func (db *DB) InsertBrowserSigninTx(tx *sql.Tx, askID int64, at time.Time) error {
	if _, err := tx.Exec(`INSERT INTO browser_sign_ins (ask_id, created_at) VALUES (?, ?)`, askID, browserStamp(at)); err != nil {
		return fmt.Errorf("inserting browser sign-in for ask #%d: %w", askID, err)
	}
	return nil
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

// BrowserAuditRow is one agent browser tool call: ids and sizes only, never
// page text or a URL's query string. AskID is 0 for a call outside a grant.
type BrowserAuditRow struct {
	ID        int64
	SessionID int64
	AskID     int64
	Tool      string
	Host      string
	BytesOut  int64
	OK        bool
	CreatedAt time.Time
}

// InsertBrowserAudit appends r in one statement.
func (db *DB) InsertBrowserAudit(ctx context.Context, r BrowserAuditRow) error {
	ask := sql.NullInt64{Int64: r.AskID, Valid: r.AskID != 0}
	if _, err := db.ExecContext(ctx, `INSERT INTO browser_audit (session_id, ask_id, tool, host, bytes_out, ok, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, r.SessionID, ask, r.Tool, r.Host, r.BytesOut, r.OK, browserStamp(r.CreatedAt)); err != nil {
		return fmt.Errorf("writing browser audit for session %d: %w", r.SessionID, err)
	}
	return nil
}

// BrowserAudit returns the session's audit rows, oldest first.
func (db *DB) BrowserAudit(ctx context.Context, sessionID int64) ([]BrowserAuditRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, session_id, ask_id, tool, host, bytes_out, ok, created_at
		FROM browser_audit WHERE session_id = ? ORDER BY id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading browser audit: %w", err)
	}
	defer rows.Close()
	var out []BrowserAuditRow
	for rows.Next() {
		var r BrowserAuditRow
		var ask sql.NullInt64
		var at string
		if err := rows.Scan(&r.ID, &r.SessionID, &ask, &r.Tool, &r.Host, &r.BytesOut, &r.OK, &at); err != nil {
			return nil, fmt.Errorf("scanning browser audit: %w", err)
		}
		r.AskID = ask.Int64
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

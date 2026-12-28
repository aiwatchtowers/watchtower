package config

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/automations"
	wtconfig "watchtower/internal/config"
	"watchtower/internal/hub/transport"
)

// Keys gives the current workspace key and opens older epochs
// (peer.KeyStore).
type Keys interface {
	peer.KeyRing
	Current() (peer.WorkspaceKey, bool)
}

// Env is where a host keeps the settings.
type Env struct {
	DB           *sql.DB
	ConfigPath   string // config.yaml
	WorkspaceDir string // recipes under <WorkspaceDir>/automations
}

// Publisher is the primary's side: a host.Ticker that saves the `config`
// record when the settings or the key epoch changed. Only the primary runs
// one; the AOH runs an Applier, which never saves the record.
type Publisher struct {
	Env
	Zone        string // transport.PeerZone(<workspace link>)
	Keys        Keys
	AccountKeys journal.AccountKeys
	Logf        func(format string, args ...any)

	mu        sync.Mutex
	t         transport.Transport
	sum       string // what the zone holds, once saved through t
	epoch     uint32
	tooLarge  bool // the last build did not fit; logged once
	published bool
	buildErr  string // why the last build failed; logged once
	unread    bool   // On This Mac Only could not be read; logged once
}

// Tick builds the record and saves it when it is not the one this
// publisher saved last through this transport under the current epoch. A
// new transport (a reconnect, a restart) saves once again: the AOH
// compares hashes, so a repeat is a no-op there.
func (p *Publisher) Tick(ctx context.Context, t transport.Transport) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if t != p.t {
		p.t, p.published = t, false
	}
	k, ok := p.Keys.Current()
	if !ok {
		return errors.New("aoh config: no workspace key")
	}
	rec, err := Build(ctx, p.Env, p.AccountKeys)
	if err != nil {
		if ctx.Err() == nil && err.Error() != p.buildErr {
			p.buildErr = err.Error()
			p.logf("%v; the zone keeps the last record (logged once until this changes)", err)
		}
		return ctx.Err()
	}
	p.buildErr = ""
	unread := rec.LocalOnly != nil && rec.LocalOnly.State == wtconfig.LocalOnlyUnread
	if unread && !p.unread {
		p.logf("aoh config: the On This Mac Only setting can't be read; until it is repaired the always-on host sends nothing it is not sure of")
	}
	p.unread = unread
	plain, sum, err := encode(rec)
	if errors.Is(err, ErrRecordTooLarge) {
		if !p.tooLarge {
			p.tooLarge = true
			p.logf("aoh config: %v; the zone keeps the last record", err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	p.tooLarge = false
	if p.published && sum == p.sum && k.Epoch == p.epoch {
		return nil
	}
	sealed, err := peer.SealRecord(k, p.Zone, peer.ConfigName, plain)
	if err != nil {
		return fmt.Errorf("aoh config: sealing the record: %w", err)
	}
	outs, err := t.Save(ctx, []transport.SaveItem{{Record: sealed, Expect: transport.Expect{Mode: transport.ExpectNone}}})
	if err != nil {
		return fmt.Errorf("aoh config: saving the record: %w", err)
	}
	if len(outs) != 1 || outs[0].Refused != nil || !outs[0].Saved {
		var why error
		if len(outs) == 1 {
			why = outs[0].Refused
		}
		return fmt.Errorf("aoh config: the record was not saved: %v", why)
	}
	p.sum, p.epoch, p.published = sum, k.Epoch, true
	p.logf("aoh config: published the config record (%d bytes, epoch %d)", len(plain), k.Epoch)
	return nil
}

func (p *Publisher) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}

// Build reads the primary's settings into a record.
func Build(ctx context.Context, env Env, keys journal.AccountKeys) (Record, error) {
	rec := Record{Format: Format, LocalOnly: wtconfig.ReadLocalOnlyCopy(env.ConfigPath), Tables: map[string][]map[string]any{}}
	var err error
	if rec.Keys, err = wtconfig.ReadKeys(env.ConfigPath, RecordKeyPaths); err != nil {
		return Record{}, fmt.Errorf("aoh config: %w", err)
	}
	if rec.Recipes, err = readRecipes(env.WorkspaceDir); err != nil {
		return Record{}, err
	}
	tx, err := env.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Record{}, fmt.Errorf("aoh config: reading the settings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	refs := map[journal.BatchAccount]bool{}
	for _, table := range configTables() {
		rows, err := readTable(ctx, tx, table)
		if err != nil {
			return Record{}, err
		}
		for _, r := range rows {
			if _, err := journal.MapConfigAccounts(table, r, func(source string, id int64) (int64, error) {
				refs[journal.BatchAccount{Source: source, ID: id}] = true
				return id, nil
			}); err != nil {
				return Record{}, fmt.Errorf("aoh config: listing the accounts of %s: %w", table, err)
			}
		}
		rec.Tables[table] = rows
	}
	for ref := range refs {
		key, _, ok, err := keys.Key(ctx, tx, ref.Source, ref.ID)
		switch {
		case errors.Is(err, journal.ErrAccountKeyGone):
			ref.Gone = true
		case err != nil:
			return Record{}, fmt.Errorf("aoh config: the key of a %s account: %w", ref.Source, err)
		case ok:
			ref.Key = key
		}
		rec.Accounts = append(rec.Accounts, ref)
	}
	slices.SortFunc(rec.Accounts, func(a, b journal.BatchAccount) int {
		if c := strings.Compare(a.Source, b.Source); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	if rec.Removed, err = ownerRemoved(ctx, tx); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// readTable reads a Config-class table's shipped columns in natural-key
// order: prompts only where customised, inbox_folder_routes only for
// personal recipes, by the recipe's built-in id or slug.
func readTable(ctx context.Context, q *sql.Tx, table string) ([]map[string]any, error) {
	spec := journal.Tables[table]
	cols := spec.Columns
	var query string
	switch table {
	case "inbox_folder_routes":
		cols = []string{RouteBuiltinColumn, RouteSlugColumn, "folder_id"}
		query = `SELECT a.builtin_id, a.slug, r.folder_id FROM inbox_folder_routes r
			JOIN automations a ON a.id = r.automation_id
			WHERE a.scope = 'personal' ORDER BY a.builtin_id, a.slug`
	case "prompts":
		query = `SELECT ` + strings.Join(cols, ", ") + ` FROM prompts WHERE customized = 1 ORDER BY id`
	default:
		query = `SELECT ` + strings.Join(cols, ", ") + ` FROM ` + table + ` ORDER BY ` + strings.Join(spec.NaturalKey, ", ")
	}
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("aoh config: reading %s: %w", table, err)
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("aoh config: reading %s: %w", table, err)
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				vals[i] = string(b)
			}
			row[c] = vals[i]
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aoh config: reading %s: %w", table, err)
	}
	return out, nil
}

// ownerRemoved lists the verified accounts the owner removed here: a
// Slack, Jira or Linear row marked removed, a Google, mail or calendar row
// deleted. A purge (revoked access, a lease) deletes the map row, so a
// purged account is never listed: purges stay per host.
func ownerRemoved(ctx context.Context, q *sql.Tx) ([]RemovedAccount, error) {
	all, err := accountMap(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []RemovedAccount{}
	for _, e := range all {
		gone, err := removedByOwner(ctx, q, e.source, e.id)
		if err != nil {
			return nil, err
		}
		if gone {
			out = append(out, RemovedAccount{Source: e.source, Key: e.key})
		}
	}
	return out, nil
}

type mapEntry struct {
	source, key string
	id          int64
}

// accountMap reads handback_account_map whole.
func accountMap(ctx context.Context, q *sql.Tx) ([]mapEntry, error) {
	rows, err := q.QueryContext(ctx, `SELECT account_source, account_key, account_id FROM handback_account_map ORDER BY account_source, account_key`)
	if err != nil {
		return nil, fmt.Errorf("aoh config: reading the account map: %w", err)
	}
	defer rows.Close()
	var all []mapEntry
	for rows.Next() {
		var e mapEntry
		if err := rows.Scan(&e.source, &e.key, &e.id); err != nil {
			return nil, fmt.Errorf("aoh config: reading the account map: %w", err)
		}
		all = append(all, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("aoh config: reading the account map: %w", err)
	}
	return all, nil
}

// removedByOwner says whether account id of source was removed by the
// owner: its row marked removed, or deleted (a Google, mail or calendar
// removal deletes the row). A purged row is per host and never listed.
func removedByOwner(ctx context.Context, q *sql.Tx, source string, id int64) (bool, error) {
	table, ok := journal.ProjectionTable(source)
	switch {
	case source == "calendar":
		table = "calendar_accounts"
	case !ok || table == "workspace":
		return false, nil
	}
	var status string
	err := q.QueryRowContext(ctx, `SELECT status FROM `+table+` WHERE id = ?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("aoh config: reading a %s account: %w", source, err)
	}
	return status == "removed", nil
}

// readRecipes reads the personal recipe files: <dir>/*.md and the owner's
// copies of built-ins, <dir>/.builtin/*.md. Only regular files: a symlink
// is never followed. A missing folder is no recipes.
func readRecipes(workspaceDir string) (map[string]string, error) {
	out := map[string]string{}
	dir := automations.PersonalDir(workspaceDir)
	if err := readRecipeDir(dir, "", out); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(filepath.Join(dir, builtinDir)); err == nil && fi.IsDir() {
		if err := readRecipeDir(filepath.Join(dir, builtinDir), builtinDir+"/", out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// builtinDir holds the owner's copies of built-in recipes.
const builtinDir = ".builtin"

func readRecipeDir(dir, prefix string, out map[string]string) error {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("aoh config: listing the recipes: %w", err)
	}
	for _, e := range ents {
		if !e.Type().IsRegular() || !validRecipeName(e.Name()) {
			continue
		}
		// No-follow, non-blocking read: a symlink or FIFO swapped in after
		// the listing is refused, never read from outside the folder.
		b, _, err := automations.ReadRecipeFile(filepath.Join(dir, e.Name()))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return fmt.Errorf("aoh config: reading a recipe: %w", err)
		}
		// A file over the indexer's cap ships as oversizeRecipe: still over
		// it, so the AOH's indexer refuses it as the primary's does, at a few
		// hundred bytes of the record. Left out, it would read as a removal
		// there, and a built-in's owner copy would give way to the shipped
		// recipe the owner stopped.
		if len(b) > automations.MaxRecipeBytes {
			out[prefix+e.Name()] = oversizeRecipe
			continue
		}
		out[prefix+e.Name()] = string(b)
	}
	return nil
}

// oversizeRecipe stands in for a recipe file over the indexer's cap: one
// byte over it, and compressible to almost nothing.
var oversizeRecipe = "<!-- over the recipe size cap on the primary -->\n" +
	strings.Repeat(" ", automations.MaxRecipeBytes+1-len("<!-- over the recipe size cap on the primary -->\n"))

// validRecipeName is a plain "<name>.md" file name.
func validRecipeName(name string) bool {
	return strings.HasSuffix(name, ".md") && len(name) > len(".md") &&
		!strings.HasPrefix(name, ".") && !strings.ContainsAny(name, `/\`) && name == filepath.Base(name)
}

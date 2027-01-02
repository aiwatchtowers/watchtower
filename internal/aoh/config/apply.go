package config

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/automations"
	wtconfig "watchtower/internal/config"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/transport"
	"watchtower/internal/prompts"
)

// StateFile is, in the hub folder, the hash of the record the AOH applied
// last and whether that apply left parts waiting. It is written after
// every step of the apply, so a crash before it re-applies the record.
const StateFile = "aoh-config-applied.json"

// historyReason marks the prompt_history rows the apply writes.
const historyReason = "aoh config record"

// Applier is the AOH's side: a host.Ticker that reads the `config` record
// and applies it when it differs from the one applied last, or when that
// apply left parts waiting (an account not mapped here yet, a recipe not
// indexed yet). It never saves the record: the primary is its only writer.
type Applier struct {
	Env
	HubDir string // StateFile lives here
	Zone   string // transport.PeerZone(<workspace link>)
	Keys   peer.KeyRing
	Mapper journal.AccountMapper
	// RemoveAccount removes this host's account of source with id the way
	// the owner's remove command does (token, client, row); it must be
	// idempotent.
	RemoveAccount func(ctx context.Context, source string, id int64) error
	// Restart is called after an apply that changed what the daemon reads
	// only at its start (config.yaml, a built-in's owner copy) or removed
	// an account whose syncer runs on in memory; nil: not restarted.
	Restart func(reason string)
	// PartialRetry is how long a partial apply waits before the next try
	// of the same record (DefaultPartialRetry when 0); a new record is
	// applied at once.
	PartialRetry time.Duration
	Logf         func(format string, args ...any)
	Now          func() time.Time // tests; time.Now when nil

	mu        sync.Mutex
	t         transport.Transport
	since     uint64
	env       []byte    // the config record's envelope as last read; nil: none
	partialAt time.Time // when this process last applied a record partially or failed
	// restartDue: an apply changed a setting the daemon reads only at start
	// and Restart has not been called for it yet. In memory: a process that
	// dies before the call starts again and reads the settings anyway.
	restartDue bool
	localErr   string // why On This Mac Only could not be written; logged once
}

// DefaultPartialRetry is how often a partially applied record is tried
// again: an account may stay unmapped for long (no sign-in on the AOH
// yet), and each try takes the config and database write locks.
const DefaultPartialRetry = 5 * time.Minute

// Result says what one apply did, in counts only.
type Result struct {
	// Partial: some rows, routes or removals wait on an account not mapped
	// here or a recipe not indexed yet; the next tick applies again.
	Partial       bool
	ConfigChanged bool
	// BuiltinsChanged: an owner copy under .builtin was written or removed.
	BuiltinsChanged bool
	RecipesWritten  int
	RecipesRemoved  int
	AccountsRemoved int
	// keysDone: the recipe files and config.yaml are both written, so a
	// restart reads them together (never a built-in's owner copy gone
	// while the switch that stops its shipped recipe is still the old one).
	keysDone bool
}

type appliedState struct {
	Sum     string `json:"sum"`
	Partial bool   `json:"partial,omitempty"`
	// Once: an apply of some record ran to its end without an error
	// (partial or not), on this host, ever. The seed's gate reads it
	// (Applied); it stays set across later records.
	Once bool `json:"once,omitempty"`
	// Applies is the fingerprint of what the build that wrote the state
	// applies from a record (appliesFingerprint); "" from a build that
	// kept none.
	Applies string `json:"applies,omitempty"`
}

// ranOnce says whether the state records an apply that ran to its end: Once,
// or the state of a build that kept no Once and marked the record applied.
func (st appliedState) ranOnce() bool {
	return st.Once || (st.Sum != "" && !st.Partial)
}

// appliesFingerprint names what this build applies from a record: every
// Config table with its natural key, its columns and how their values are
// mapped to this host (the account declaration, Remap and RemapIf), in
// sorted table order. A record's hash says nothing about the build that
// applied it: a build that did not know a table or a column skipped it, and
// one that did not know a mapping wrote the primary's ids as they came,
// and each stored the hash all the same; after its update the hash would
// hide that part until a setting changed on the primary. So the state
// keeps this beside the hash.
func appliesFingerprint() string {
	specs := map[string]journal.TableSpec{}
	for _, table := range configTables() {
		specs[table] = journal.Tables[table]
	}
	return fingerprintOf(specs)
}

// fingerprintOf is the fingerprint of specs: the same specs always give the
// same one (tables and every map in sorted key order, lists in their own
// order), and a table, column, key, account declaration or remap that
// differs gives another.
func fingerprintOf(specs map[string]journal.TableSpec) string {
	type remapIf struct {
		Column, When, Is string
	}
	type shape struct {
		Table      string
		NaturalKey []string
		Columns    []string
		Account    *journal.AccountRef
		Remap      map[string]string
		RemapIf    []remapIf
	}
	shapes := make([]shape, 0, len(specs))
	for _, table := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[table]
		s := shape{Table: table, NaturalKey: spec.NaturalKey, Columns: spec.Columns, Account: spec.Account, Remap: spec.Remap}
		for _, c := range slices.Sorted(maps.Keys(spec.RemapIf)) {
			s.RemapIf = append(s.RemapIf, remapIf{Column: c, When: spec.RemapIf[c][0], Is: spec.RemapIf[c][1]})
		}
		shapes = append(shapes, s)
	}
	// encoding/json writes a map's keys sorted and a struct's fields in
	// their order, so the text depends on the specs alone. These types
	// always encode.
	raw, _ := json.Marshal(shapes)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Applied says whether the AOH has applied a config record to its end at
// least once (all of it, or all but the parts that wait on an account or
// a recipe not here yet): the first of the seed's three parts (Task 17).
// A crash part-way through the first apply leaves it false until a later
// tick finishes one. The Applier is its only writer.
func Applied(hubDir string) (bool, error) {
	st, err := readState(hubDir)
	return st.ranOnce(), err
}

// Unlinked tells the applier, after its last tick, that no primary decides for
// this host any more.
func (a *Applier) Unlinked() { wtconfig.ReleaseLocalOnly(a.ConfigPath) }

// Tick pulls the zone's changes and applies the config record when it
// is new here or the last apply was partial.
func (a *Applier) Tick(ctx context.Context, t transport.Transport) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if t != a.t {
		a.t, a.since, a.env = t, 0, nil
	}
	if err := a.pull(ctx); err != nil {
		return err
	}
	if a.env == nil {
		wtconfig.ReleaseLocalOnly(a.ConfigPath)
		return nil
	}
	plain, err := peer.Open(a.Keys, peer.ConfigName, a.env)
	if err != nil {
		return fmt.Errorf("aoh config: opening the record: %w", err)
	}
	rec, sum, err := decode(plain)
	if err != nil {
		return err
	}
	// First, so nothing below makes this host work without the protection, and
	// on every tick, before the hashes: the primary owns this setting, and a
	// build that did not know the field has stored the hash of a record whose
	// setting it skipped.
	localChanged, localErr := wtconfig.WriteLocalOnlyCopy(a.ConfigPath, rec.LocalOnly)
	// The guard reads the file before each call; the restart is for what the
	// daemon reads only at its start.
	a.restartDue = a.restartDue || localChanged
	a.logLocalOnly(localErr)
	st, err := readState(a.HubDir)
	if err != nil {
		return err
	}
	// The same record is current only for the build that applied it: one
	// that knew fewer tables stored the same hash (appliesFingerprint), and
	// so did one that kept no fingerprint at all.
	applies := appliesFingerprint()
	current := st.Sum == sum && st.Applies == applies
	if current && !st.Partial {
		a.restart()
		return nil
	}
	now := a.now()
	retry := a.PartialRetry
	if retry <= 0 {
		retry = DefaultPartialRetry
	}
	if current && !a.partialAt.IsZero() && now.Sub(a.partialAt) < retry {
		return nil
	}
	if !current {
		// In progress, before the first write: a crash or an error part-way
		// leaves this record unfinished, so a later record (even the one
		// applied before it) is applied in full, never skipped as current.
		// An apply that ran to its end before stays recorded (Applied).
		if err := writeState(a.HubDir, appliedState{Sum: sum, Partial: true, Once: st.ranOnce(), Applies: applies}); err != nil {
			return err
		}
	}
	a.partialAt = time.Time{}
	res, err := a.Apply(ctx, rec)
	// The steps done before an error stay done, and the retry sees them
	// unchanged: their restart is owed now, not lost with the error.
	a.restartDue = a.restartDue || res.ConfigChanged || res.BuiltinsChanged || res.AccountsRemoved > 0
	if res.keysDone {
		defer a.restart()
	}
	if err = errors.Join(localErr, err); err == nil {
		err = writeState(a.HubDir, appliedState{Sum: sum, Partial: res.Partial, Once: true, Applies: applies})
	}
	if err != nil {
		a.partialAt = now // an error backs off like a partial apply
		return err
	}
	if res.Partial {
		a.partialAt = now
	}
	if !current || !res.Partial {
		a.logf("aoh config: applied the config record (config changed %t, built-ins changed %t, recipes %d written %d removed, accounts removed %d, partial %t)",
			res.ConfigChanged || localChanged, res.BuiltinsChanged, res.RecipesWritten, res.RecipesRemoved, res.AccountsRemoved, res.Partial)
	}
	return nil
}

// logLocalOnly logs a failed write of On This Mac Only once until it changes:
// it is tried on every tick.
func (a *Applier) logLocalOnly(err error) {
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text != "" && text != a.localErr {
		a.logf("aoh config: %s (logged once until this changes)", text)
	}
	a.localErr = text
}

// restart asks for the restart an apply made due, once.
func (a *Applier) restart() {
	if a.restartDue && a.Restart != nil {
		a.restartDue = false
		a.Restart("the config record changed settings the daemon reads at start")
	}
}

func (a *Applier) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// pull pages the zone's changes after the cursor and keeps the config
// record's envelope.
func (a *Applier) pull(ctx context.Context) error {
	for {
		b, err := a.t.Changes(ctx, a.Zone, a.since)
		if errors.Is(err, transport.ErrTokenExpired) && a.since != 0 {
			a.since, a.env = 0, nil
			continue
		}
		if err != nil {
			return fmt.Errorf("aoh config: reading the peer zone: %w", err)
		}
		if b.Reset {
			a.env = nil
		}
		for _, c := range b.Changed {
			if c.Name == peer.ConfigName {
				a.env = c.Envelope
			}
		}
		if slices.Contains(b.Deleted, peer.ConfigName) {
			a.env = nil // the settings applied stay; nothing new to apply
		}
		a.since = b.NewSeq
		if !b.More {
			return nil
		}
	}
}

func (a *Applier) logf(format string, args ...any) {
	if a.Logf != nil {
		a.Logf(format, args...)
	}
}

// Apply applies rec here, all but On This Mac Only, which Tick has written.
// Each step is atomic on its own: the recipe files (each by rename),
// config.yaml (under its write lock, by rename), the owner's account removals
// (each its own idempotent removal), then every table (one transaction). An
// error stops it, except that the removals never wait for the files. The
// caller has not recorded the record as applied then, so the next tick applies
// it again from the start and the steps already done are no-ops. With an error
// it still returns what the steps before it did.
func (a *Applier) Apply(ctx context.Context, rec Record) (Result, error) {
	var res Result
	filesErr := a.applyFiles(rec, &res)
	// Removals before the tables: an account removed here resolves gone, so
	// its rows are left out in this same apply rather than mapped onto it
	// and dropped only by a later one. A removal that fails does not hold
	// the settings back; its error is returned after them, so the record is
	// not marked applied and the next tick tries the removal again.
	var removeErr error
	res.AccountsRemoved, removeErr = a.removeAccounts(ctx, rec.Removed)
	if filesErr != nil {
		return res, errors.Join(filesErr, removeErr)
	}
	partial, err := a.applyTables(ctx, rec)
	if err != nil {
		return res, errors.Join(err, removeErr)
	}
	res.Partial = partial
	return res, removeErr
}

// applyFiles writes the recipe files, then config.yaml.
func (a *Applier) applyFiles(rec Record, res *Result) (err error) {
	if res.RecipesWritten, res.RecipesRemoved, res.BuiltinsChanged, err = writeRecipes(a.WorkspaceDir, rec.Recipes); err != nil {
		return err
	}
	if res.ConfigChanged, err = wtconfig.WriteKeys(a.ConfigPath, RecordKeyPaths, rec.Keys); err != nil {
		return fmt.Errorf("aoh config: %w", err)
	}
	res.keysDone = true
	return nil
}

// removeAccounts removes this host's accounts the owner removed on the
// primary. An account never mapped here has nothing to remove; one gone
// here already is done.
func (a *Applier) removeAccounts(ctx context.Context, removed []RemovedAccount) (n int, err error) {
	for _, r := range removed {
		id, state, err := a.Mapper.Resolve(ctx, a.DB, r.Source, r.Key)
		if err != nil {
			return n, fmt.Errorf("aoh config: resolving a removed %s account: %w", r.Source, err)
		}
		if state != journal.AccountMapped {
			continue
		}
		if a.RemoveAccount == nil {
			return n, fmt.Errorf("aoh config: a removed %s account is here and no remover is set", r.Source)
		}
		if err := a.RemoveAccount(ctx, r.Source, id); err != nil {
			return n, fmt.Errorf("aoh config: removing %s account %d: %w", r.Source, id, err)
		}
		n++
	}
	return n, nil
}

// errUnresolved: a row names an account this host has not mapped (yet).
var errUnresolved = errors.New("aoh config: an account the record names is not mapped here")

// applyTables mirrors every Config-class table in one write transaction.
func (a *Applier) applyTables(ctx context.Context, rec Record) (partial bool, err error) {
	dir := map[[2]any]journal.BatchAccount{}
	for _, acc := range rec.Accounts {
		dir[[2]any{acc.Source, acc.ID}] = acc
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("aoh config: opening the settings transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	resolve := func(source string, id int64) (int64, error) {
		acc, ok := dir[[2]any{source, id}]
		switch {
		case !ok:
			return 0, errUnresolved
		case acc.Gone:
			return 0, journal.ErrAccountRefGone
		case acc.Key == "":
			return 0, errUnresolved
		}
		local, state, err := a.Mapper.Resolve(ctx, tx, source, acc.Key)
		switch {
		case err != nil:
			return 0, err
		case state == journal.AccountGone:
			return 0, journal.ErrAccountRefGone
		case state != journal.AccountMapped:
			return 0, errUnresolved
		}
		return local, nil
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON`); err != nil {
		return false, fmt.Errorf("aoh config: %w", err)
	}
	// No echo: a folder delete moves journalled rows (automation_outputs);
	// the primary does its own move, so the journal triggers stay quiet
	// while the marker is held (as journal.Apply holds it).
	if _, err := tx.ExecContext(ctx, `INSERT INTO handback_applying (id) VALUES (1)`); err != nil {
		return false, fmt.Errorf("aoh config: setting the no-echo marker: %w", err)
	}
	for _, table := range configTables() {
		var p bool
		// A table the record has no rows array for is one its writer did
		// not know (an older primary): nothing is known about it, so it is
		// left as it is. Build writes an array for every table it knows,
		// an empty one for "no rows", which still deletes.
		rows := rec.Tables[table]
		switch {
		case rows == nil:
		case table == "prompts":
			err = applyPrompts(ctx, tx, rows)
		case table == "inbox_folders":
			p, err = applyFolders(ctx, tx, rec)
		case table == "inbox_folder_state", table == "inbox_folder_routes":
			// applyFolders writes them with the folders.
		default:
			p, err = applyRows(ctx, tx, table, rows, resolve)
		}
		if err != nil {
			return false, err
		}
		partial = partial || p
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM handback_applying`); err != nil {
		return false, fmt.Errorf("aoh config: clearing the no-echo marker: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("aoh config: committing the settings: %w", err)
	}
	return partial, nil
}

// sqlValue turns a record value into what the driver takes.
func sqlValue(v any) any {
	n, ok := v.(json.Number)
	if !ok {
		return v
	}
	if i, err := n.Int64(); err == nil {
		return i
	}
	f, _ := n.Float64()
	return f
}

// valueKey compares a record value with a local one.
func valueKey(vs ...any) string {
	norm := make([]any, len(vs))
	for i, v := range vs {
		norm[i] = sqlValue(v)
		if b, ok := norm[i].([]byte); ok {
			norm[i] = string(b)
		}
	}
	b, _ := json.Marshal(norm)
	return string(b)
}

func rowKey(r map[string]any, cols []string) string {
	vs := make([]any, len(cols))
	for i, c := range cols {
		vs[i] = r[c]
	}
	return valueKey(vs...)
}

// readRows reads cols of table (where: an optional filter).
func readRows(ctx context.Context, tx *sql.Tx, table string, cols []string, where string) ([]map[string]any, error) {
	q := `SELECT ` + strings.Join(cols, ", ") + ` FROM ` + table //nolint:gosec // G202: table and column names from journal.Tables only
	if where != "" {
		q += ` WHERE ` + where
	}
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("aoh config: reading %s: %w", table, err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("aoh config: reading %s: %w", table, err)
		}
		r := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				vals[i] = string(b)
			}
			r[c] = vals[i]
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func whereKey(cols []string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = c + ` = ?`
	}
	return strings.Join(parts, ` AND `)
}

func argsOf(r map[string]any, cols []string) []any {
	out := make([]any, len(cols))
	for i, c := range cols {
		out[i] = sqlValue(r[c])
	}
	return out
}

// applyRows mirrors a plain Config-class table by natural key: rows the
// record does not hold are deleted, the others updated or inserted. A row
// naming an account gone here is left out; one naming an account not
// mapped yet makes the table partial and waits: the row this host has
// under its key stays as it is. While partial, a table whose key names an
// account (journal.KeyNamesAccount) deletes no local row, since the key
// the waiting row has here is not known yet. A table whose key names none
// (inbox_rules) still deletes: a key the record does not hold is gone
// there, so a rule the owner deleted never keeps working here because
// another rule waits.
func applyRows(ctx context.Context, tx *sql.Tx, table string, rows []map[string]any, resolve func(string, int64) (int64, error)) (partial bool, err error) {
	spec := journal.Tables[table]
	cols, nk := spec.Columns, spec.NaturalKey
	want := map[string]map[string]any{}
	waiting := map[string]bool{} // keys of the record's rows that wait for an account
	order := []string{}
	for _, r := range rows {
		if spec.Account != nil {
			m, err := journal.MapConfigAccounts(table, r, resolve)
			switch {
			case errors.Is(err, errUnresolved):
				partial = true
				waiting[rowKey(r, nk)] = true
				continue
			case errors.Is(err, journal.ErrAccountRefGone):
				continue
			case err != nil:
				return false, fmt.Errorf("aoh config: mapping the accounts of %s: %w", table, err)
			}
			r = m
		}
		k := rowKey(r, nk)
		if _, dup := want[k]; !dup {
			order = append(order, k)
		}
		want[k] = r
	}
	local, err := readRows(ctx, tx, table, cols, "")
	if err != nil {
		return false, err
	}
	have := make(map[string]map[string]any, len(local))
	for _, l := range local {
		have[rowKey(l, nk)] = l
	}
	if !partial || !journal.KeyNamesAccount(table) {
		for _, l := range local {
			k := rowKey(l, nk)
			if _, ok := want[k]; ok || waiting[k] {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+whereKey(nk), argsOf(l, nk)...); err != nil { //nolint:gosec // G202: table and column names from journal.Tables only
				return false, fmt.Errorf("aoh config: deleting from %s: %w", table, err)
			}
		}
	}
	set := make([]string, len(cols))
	for i, c := range cols {
		set[i] = c + ` = ?`
	}
	update := `UPDATE ` + table + ` SET ` + strings.Join(set, ", ") + ` WHERE ` + whereKey(nk)                                                           //nolint:gosec // G202: table and column names from journal.Tables only
	insert := `INSERT INTO ` + table + ` (` + strings.Join(cols, ", ") + `) VALUES (` + strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ") + `)` //nolint:gosec // G202: table and column names from journal.Tables only
	for _, k := range order {
		r := want[k]
		if l, ok := have[k]; ok && rowKey(l, cols) == rowKey(r, cols) {
			continue // unchanged: a re-apply writes nothing
		}
		res, err := tx.ExecContext(ctx, update, append(argsOf(r, cols), argsOf(r, nk)...)...)
		if err != nil {
			return false, fmt.Errorf("aoh config: updating %s: %w", table, err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, insert, argsOf(r, cols)...); err != nil {
			return false, fmt.Errorf("aoh config: inserting into %s: %w", table, err)
		}
	}
	return partial, nil
}

// applyPrompts makes the customised prompts here the record's: a prompt
// the record customises takes its template, language and a version above
// both hosts'; a prompt customised here that the record does not hold goes
// back to its shipped default. Every change writes a prompt_history row,
// as the prompt writers do. A prompt row is never deleted (its history
// cascades).
func applyPrompts(ctx context.Context, tx *sql.Tx, rows []map[string]any) error {
	local, err := readRows(ctx, tx, "prompts", []string{"id", "template", "version", "language", "customized"}, "")
	if err != nil {
		return err
	}
	have := map[string]map[string]any{}
	for _, l := range local {
		have[asString(l["id"])] = l
	}
	history := func(id string, version int64, template, reason string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO prompt_history (prompt_id, version, template, reason) VALUES (?, ?, ?, ?)`, id, version, template, reason)
		if err != nil {
			return fmt.Errorf("aoh config: writing prompt history: %w", err)
		}
		return nil
	}
	inRecord := map[string]bool{}
	for _, r := range rows {
		id, tmpl, lang := asString(r["id"]), asString(r["template"]), asString(r["language"])
		if id == "" {
			continue
		}
		inRecord[id] = true
		recVersion := asInt(r["version"])
		l, ok := have[id]
		if !ok {
			v := max(recVersion, 1)
			if _, err := tx.ExecContext(ctx, `INSERT INTO prompts (id, template, version, language, updated_at, customized) VALUES (?, ?, ?, ?, ?, 1)`,
				id, tmpl, v, lang, sqlValue(r["updated_at"])); err != nil {
				return fmt.Errorf("aoh config: inserting a prompt: %w", err)
			}
			if err := history(id, v, tmpl, historyReason); err != nil {
				return err
			}
			continue
		}
		if asString(l["template"]) == tmpl && asString(l["language"]) == lang && asInt(l["customized"]) == 1 {
			continue
		}
		v := max(asInt(l["version"])+1, recVersion)
		if _, err := tx.ExecContext(ctx, `UPDATE prompts SET template = ?, version = ?, language = ?, updated_at = ?, customized = 1 WHERE id = ?`,
			tmpl, v, lang, sqlValue(r["updated_at"]), id); err != nil {
			return fmt.Errorf("aoh config: updating a prompt: %w", err)
		}
		if err := history(id, v, tmpl, historyReason); err != nil {
			return err
		}
	}
	for _, l := range local {
		id := asString(l["id"])
		if inRecord[id] || asInt(l["customized"]) != 1 {
			continue
		}
		def := prompts.DefaultFor(id)
		if def == "" {
			continue // no shipped default to go back to: kept
		}
		v := asInt(l["version"]) + 1
		if _, err := tx.ExecContext(ctx, `UPDATE prompts SET template = ?, version = ?, customized = 0,
			updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?`, def, v, id); err != nil {
			return fmt.Errorf("aoh config: resetting a prompt: %w", err)
		}
		if err := history(id, v, def, historyReason+": reset to default"); err != nil {
			return err
		}
	}
	return nil
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func asInt(v any) int64 {
	switch x := sqlValue(v).(type) {
	case int64:
		return x
	case float64:
		return int64(x)
	}
	return 0
}

var folderCols = []string{"id", "kind", "parent_id", "slug", "title", "icon", "position", "hidden", "created_at", "updated_at"}

// applyFolders mirrors the Inbox folder tree and the personal recipes'
// routes, and moves the revision past both hosts' when either changed. A
// folder is matched by id: changed folders are updated in place (deleting
// one would detach the artifacts placed in it), a folder the record drops
// is deleted the way the folder store deletes one (its routes and
// artifacts move to the nearest folder that stays). A route whose recipe
// is not indexed here yet makes it partial.
func applyFolders(ctx context.Context, tx *sql.Tx, rec Record) (partial bool, err error) {
	folders := rec.Tables["inbox_folders"]
	if len(folders) == 0 {
		return false, nil // a record without folders carries no tree
	}
	local, err := readRows(ctx, tx, "inbox_folders", folderCols, "")
	if err != nil {
		return false, err
	}
	have := map[int64]map[string]any{}
	for _, l := range local {
		have[asInt(l["id"])] = l
	}
	want := map[int64]map[string]any{}
	var root int64
	for _, f := range folders {
		id := asInt(f["id"])
		want[id] = f
		if asString(f["kind"]) == "root" {
			root = id
		}
	}
	if root == 0 {
		return false, errors.New("aoh config: the record's folder tree has no root")
	}
	// Both hosts' migrations seed the root and Needs approval; a tree whose
	// fixed folders carry other ids here cannot be matched by id.
	for _, l := range local {
		kind := asString(l["kind"])
		if kind != "root" && kind != "approvals" {
			continue
		}
		if f, ok := want[asInt(l["id"])]; !ok || asString(f["kind"]) != kind {
			return false, fmt.Errorf("aoh config: the %s folder has another id here than on the primary", kind)
		}
	}
	changed := false
	for _, l := range local {
		id := asInt(l["id"])
		if _, ok := want[id]; ok {
			continue
		}
		target := root
		for p := l["parent_id"]; p != nil; {
			pid := asInt(p)
			if _, ok := want[pid]; ok {
				target = pid
				break
			}
			parent, ok := have[pid]
			if !ok {
				break
			}
			p = parent["parent_id"]
		}
		for _, q := range []string{
			`UPDATE inbox_folder_routes SET folder_id = ? WHERE folder_id = ?`,
			`UPDATE automation_outputs SET folder_id = ? WHERE folder_id = ?`,
			`UPDATE inbox_folders SET parent_id = ? WHERE parent_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, target, id); err != nil {
				return false, fmt.Errorf("aoh config: moving off inbox folder %d: %w", id, err)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM inbox_folders WHERE id = ?`, id); err != nil {
			return false, fmt.Errorf("aoh config: deleting inbox folder %d: %w", id, err)
		}
		changed = true
	}
	// A slug moving between folders would clash with UNIQUE(slug) midway:
	// every folder whose slug changes takes a placeholder first.
	for id, f := range want {
		if l, ok := have[id]; ok && asString(l["slug"]) != asString(f["slug"]) {
			if _, err := tx.ExecContext(ctx, `UPDATE inbox_folders SET slug = slug || '#aoh-' || id WHERE id = ?`, id); err != nil {
				return false, fmt.Errorf("aoh config: renaming inbox folder %d: %w", id, err)
			}
		}
	}
	set := make([]string, 0, len(folderCols)-1)
	for _, c := range folderCols[1:] {
		set = append(set, c+` = ?`)
	}
	for _, f := range folders {
		id := asInt(f["id"])
		if l, ok := have[id]; ok {
			if rowKey(l, folderCols) == rowKey(f, folderCols) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `UPDATE inbox_folders SET `+strings.Join(set, ", ")+` WHERE id = ?`, //nolint:gosec // G202: column names from folderCols only
				append(argsOf(f, folderCols[1:]), id)...); err != nil {
				return false, fmt.Errorf("aoh config: updating inbox folder %d: %w", id, err)
			}
		} else if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_folders (`+strings.Join(folderCols, ", ")+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, //nolint:gosec // G202: column names from folderCols only
			argsOf(f, folderCols)...); err != nil {
			return false, fmt.Errorf("aoh config: inserting inbox folder %d: %w", id, err)
		}
		changed = true
	}
	// A record that names no routes table says nothing about the routes.
	var routesChanged bool
	if routes := rec.Tables["inbox_folder_routes"]; routes != nil {
		if routesChanged, partial, err = applyRoutes(ctx, tx, routes); err != nil {
			return false, err
		}
	}
	if !changed && !routesChanged {
		return partial, nil
	}
	var recRevision int64
	for _, s := range rec.Tables["inbox_folder_state"] {
		recRevision = asInt(s["revision"])
	}
	var localRevision int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM inbox_folder_state WHERE id = 1`).Scan(&localRevision); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("aoh config: reading the folder revision: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_folder_state (id, revision) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET revision = excluded.revision`, max(localRevision+1, recRevision)); err != nil {
		return false, fmt.Errorf("aoh config: moving the folder revision: %w", err)
	}
	return partial, nil
}

// applyRoutes mirrors the routes of the personal recipes, matched by
// built-in id or owner slug. Routes of other automations are left alone.
func applyRoutes(ctx context.Context, tx *sql.Tx, rows []map[string]any) (changed, partial bool, err error) {
	want := map[int64]int64{}
	for _, r := range rows {
		var id int64
		var qerr error
		if b := asString(r[RouteBuiltinColumn]); b != "" {
			qerr = tx.QueryRowContext(ctx, `SELECT id FROM automations WHERE builtin_id = ?`, b).Scan(&id)
		} else {
			qerr = tx.QueryRowContext(ctx, `SELECT id FROM automations WHERE scope = 'personal' AND builtin_id IS NULL AND slug = ?`,
				asString(r[RouteSlugColumn])).Scan(&id)
		}
		if errors.Is(qerr, sql.ErrNoRows) {
			partial = true
			continue
		}
		if qerr != nil {
			return false, false, fmt.Errorf("aoh config: finding a routed recipe: %w", qerr)
		}
		want[id] = asInt(r["folder_id"])
	}
	local, err := readRows(ctx, tx, "inbox_folder_routes", []string{"automation_id", "folder_id"},
		`automation_id IN (SELECT id FROM automations WHERE scope = 'personal')`)
	if err != nil {
		return false, false, err
	}
	have := map[int64]int64{}
	for _, l := range local {
		id := asInt(l["automation_id"])
		have[id] = asInt(l["folder_id"])
		if _, ok := want[id]; ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM inbox_folder_routes WHERE automation_id = ?`, id); err != nil {
			return false, false, fmt.Errorf("aoh config: deleting a route: %w", err)
		}
		changed = true
	}
	for id, folder := range want {
		if f, ok := have[id]; ok && f == folder {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_folder_routes (automation_id, folder_id) VALUES (?, ?)
			ON CONFLICT(automation_id) DO UPDATE SET folder_id = excluded.folder_id`, id, folder); err != nil {
			return false, false, fmt.Errorf("aoh config: writing a route: %w", err)
		}
		changed = true
	}
	return changed, partial, nil
}

// writeRecipes makes <workspace>/automations hold exactly the record's
// recipe files: each new or changed file replaced by rename (0644; the
// owner's built-in copies 0600 in a 0700 .builtin), each *.md the record
// does not hold removed. A symlinked folder is refused; a symlinked file is
// replaced, never followed.
func writeRecipes(workspaceDir string, recipes map[string]string) (written, removed int, builtins bool, err error) {
	dir := automations.PersonalDir(workspaceDir)
	bdir := filepath.Join(dir, builtinDir)
	needBuiltin := false
	for name := range recipes {
		sub, base, nested := strings.Cut(name, "/")
		if nested && sub != builtinDir || !nested && !validRecipeName(name) || nested && (!validRecipeName(base) || strings.Contains(base, "/")) {
			return 0, 0, false, fmt.Errorf("aoh config: the record names a recipe file outside the recipe folder")
		}
		needBuiltin = needBuiltin || nested
	}
	if err := ensureDir(dir, 0o700); err != nil {
		return 0, 0, false, err
	}
	if needBuiltin {
		if err := ensureDir(bdir, 0o700); err != nil {
			return 0, 0, false, err
		}
	}
	for _, name := range slices.Sorted(mapsKeys(recipes)) {
		path := filepath.Join(dir, filepath.FromSlash(name))
		perm := os.FileMode(0o644)
		if strings.HasPrefix(name, builtinDir+"/") {
			perm = 0o600
		}
		if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm() == perm {
			if cur, err := os.ReadFile(path); err == nil && string(cur) == recipes[name] {
				continue
			}
		}
		if err := fsutil.WriteFileAtomic(path, []byte(recipes[name]), perm); err != nil {
			return written, removed, builtins, fmt.Errorf("aoh config: writing a recipe: %w", err)
		}
		written++
		builtins = builtins || strings.HasPrefix(name, builtinDir+"/")
	}
	for _, d := range []struct{ path, prefix string }{{dir, ""}, {bdir, builtinDir + "/"}} {
		if fi, err := os.Lstat(d.path); err != nil || !fi.IsDir() {
			continue
		}
		ents, err := os.ReadDir(d.path)
		if err != nil {
			return written, removed, builtins, fmt.Errorf("aoh config: listing the recipes: %w", err)
		}
		for _, e := range ents {
			// Only a name the primary could have sent: a file it never
			// publishes (a dotfile, an invalid name) is not its to remove.
			if e.IsDir() || !validRecipeName(e.Name()) {
				continue
			}
			if _, ok := recipes[d.prefix+e.Name()]; ok {
				continue
			}
			err := os.Remove(filepath.Join(d.path, e.Name()))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				continue
			case err != nil:
				return written, removed, builtins, fmt.Errorf("aoh config: removing a recipe: %w", err)
			}
			removed++
			builtins = builtins || d.prefix != ""
		}
	}
	return written, removed, builtins, nil
}

func mapsKeys(m map[string]string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// ensureDir makes dir a real directory, refusing a symlink or a file.
func ensureDir(dir string, perm os.FileMode) error {
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(dir, perm); err != nil {
			return fmt.Errorf("aoh config: creating the recipe folder: %w", err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("aoh config: checking the recipe folder: %w", err)
	case !fi.IsDir():
		return fmt.Errorf("aoh config: the recipe folder %s is not a plain folder", filepath.Base(dir))
	}
	return nil
}

func readState(hubDir string) (appliedState, error) {
	b, err := os.ReadFile(filepath.Join(hubDir, StateFile))
	if errors.Is(err, fs.ErrNotExist) {
		return appliedState{}, nil
	}
	if err != nil {
		return appliedState{}, fmt.Errorf("aoh config: reading the applied state: %w", err)
	}
	var st appliedState
	if err := json.Unmarshal(b, &st); err != nil {
		return appliedState{}, nil //nolint:nilerr // unreadable state is no state: the record is applied again
	}
	return st, nil
}

func writeState(hubDir string, st appliedState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("aoh config: %w", err)
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(hubDir, StateFile), b, 0o600); err != nil {
		return fmt.Errorf("aoh config: recording the applied record: %w", err)
	}
	return nil
}

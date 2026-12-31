package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/freshstart"
)

// tally is the number of rows and a hash of them that does not depend on
// their order.
type tally struct {
	Rows int64  `json:"rows"`
	Hash string `json:"hash"`
}

func (t tally) String() string { return fmt.Sprintf("%d rows, hash %.16s", t.Rows, t.Hash) }

// tallies is what count saves: every table, and the facts the plan's table of
// checks names, by their line.
type tallies struct {
	Version int64             `json:"schema_version"`
	Tables  map[string]tally  `json:"tables"`
	Facts   map[string]string `json:"facts"`
}

// savedName is what --save and --diff take. The file is count-<name>.json, so
// no name reaches another file of the folder.
var savedName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func (r *rehearsal) savedPath(name string) string {
	return filepath.Join(r.folder, "count-"+name+".json")
}

// count reads every table. With --save the result is kept in the folder, with
// --diff it is compared with a kept one: a difference is printed, not a
// failure.
func (r *rehearsal) count(ctx context.Context) error {
	save, diff, err := countArgs(r.args)
	if err != nil {
		return err
	}
	var old tallies
	if diff != "" {
		if old, err = r.load(diff); err != nil {
			return err
		}
	}
	var now tallies
	if err := r.readMigrated(ctx, func(d *db.DB) (err error) {
		now, err = r.tallyAll(ctx, d)
		return err
	}); err != nil {
		return err
	}
	r.printf("schema version: %d", now.Version)
	for _, name := range slices.Sorted(maps.Keys(now.Tables)) {
		r.printf("table %s: %s", name, now.Tables[name])
	}
	for _, name := range slices.Sorted(maps.Keys(now.Facts)) {
		r.printf("%s: %s", name, now.Facts[name])
	}
	if diff != "" {
		r.printDiff(diff, old, now)
	}
	if save == "" {
		return nil
	}
	data, err := json.MarshalIndent(now, "", "  ")
	if err != nil {
		return at("encoding the counts", err)
	}
	if err := os.WriteFile(r.savedPath(save), data, 0o600); err != nil {
		return at("saving the counts", err)
	}
	r.printf("saved as %s", save)
	return nil
}

func countArgs(args []string) (save, diff string, err error) {
	usage := said("count takes --save <name> and --diff <name>; a name is letters, digits, - and _")
	if len(args)%2 != 0 {
		return "", "", usage
	}
	for i := 0; i < len(args); i += 2 {
		name := args[i+1]
		if !savedName.MatchString(name) {
			return "", "", usage
		}
		switch {
		case args[i] == "--save" && save == "":
			save = name
		case args[i] == "--diff" && diff == "":
			diff = name
		default:
			return "", "", usage
		}
	}
	return save, diff, nil
}

func (r *rehearsal) load(name string) (tallies, error) {
	var t tallies
	data, err := os.ReadFile(r.savedPath(name))
	if errors.Is(err, fs.ErrNotExist) {
		return t, said("nothing is saved under the name to compare with")
	}
	if err != nil {
		return t, at("reading the saved counts", err)
	}
	if err := json.Unmarshal(data, &t); err != nil {
		return t, at("reading the saved counts", err)
	}
	if len(t.Tables) == 0 {
		return t, said("the saved counts hold no table")
	}
	return t, nil
}

func (r *rehearsal) printDiff(name string, old, now tallies) {
	if old.Version != now.Version {
		r.printf("changed since %s: schema version, %d to %d", name, old.Version, now.Version)
	}
	changed := 0
	for _, table := range unionKeys(old.Tables, now.Tables) {
		before, had := old.Tables[table]
		after, has := now.Tables[table]
		if had == has && before == after {
			continue
		}
		changed++
		switch {
		case !had:
			r.printf("changed since %s: table %s is new, %s", name, table, after)
		case !has:
			r.printf("changed since %s: table %s is gone", name, table)
		default:
			r.printf("changed since %s: table %s, %d to %d rows", name, table, before.Rows, after.Rows)
		}
	}
	r.printf("tables changed since %s: %d", name, changed)
	facts := 0
	for _, fact := range unionKeys(old.Facts, now.Facts) {
		if old.Facts[fact] != now.Facts[fact] {
			facts++
			r.printf("changed since %s: %s, [%s] to [%s]", name, fact, old.Facts[fact], now.Facts[fact])
		}
	}
	r.printf("facts changed since %s: %d", name, facts)
}

func unionKeys[V any](a, b map[string]V) []string {
	all := maps.Clone(a)
	if all == nil {
		all = map[string]V{}
	}
	maps.Copy(all, b)
	return slices.Sorted(maps.Keys(all))
}

// tallyAll reads the whole copy in one read transaction.
func (r *rehearsal) tallyAll(ctx context.Context, d *db.DB) (tallies, error) {
	t := tallies{Tables: map[string]tally{}, Facts: map[string]string{}}
	var err error
	if t.Version, err = schemaVersion(ctx, d); err != nil {
		return t, err
	}
	tx, err := d.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return t, at("beginning to read", err)
	}
	defer func() { _ = tx.Rollback() }()
	counted, virtual, err := tableNames(ctx, tx)
	if err != nil {
		return t, err
	}
	for _, name := range counted {
		if t.Tables[name], err = tallyTable(ctx, tx, name, "1"); err != nil {
			return t, err
		}
	}
	for _, name := range virtual {
		r.printf("table %s: virtual, counted by the tables that hold its data", name)
	}
	return t, readFacts(ctx, tx, t.Facts)
}

// tableNames lists the tables the copy has, not the ones this code knows. A
// virtual table keeps its rows in tables of its own (shadow), which are
// counted. SQLite's own (sqlite_sequence and the like) are left out.
func tableNames(ctx context.Context, tx *sql.Tx) (counted, virtual []string, err error) {
	err = eachRow(ctx, tx, `SELECT name, type FROM pragma_table_list
		WHERE schema = 'main' AND type IN ('table', 'shadow', 'virtual') AND name NOT LIKE 'sqlite\_%' ESCAPE '\'
		ORDER BY name`, func(rows *sql.Rows) error {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return err
		}
		if kind == "virtual" {
			virtual = append(virtual, name)
		} else {
			counted = append(counted, name)
		}
		return nil
	})
	if err == nil && len(counted) == 0 {
		err = said("the copy has no tables")
	}
	return counted, virtual, at("listing the tables", err)
}

// tallyTable counts and hashes the rows of table that match where, without
// the columns of skip. The hash is the sum of the rows' SHA-256: equal rows
// count twice, and their order does not matter.
func tallyTable(ctx context.Context, tx *sql.Tx, table, where string, skip ...string) (tally, error) {
	var cols []string
	doing := "counting " + table
	// Not hidden (1); generated columns (2, 3) are values like others.
	if err := eachRow(ctx, tx, `SELECT name FROM pragma_table_xinfo(?) WHERE hidden != 1 ORDER BY cid`, func(rows *sql.Rows) error {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if !slices.Contains(skip, name) {
			// The + takes the declared type away, by which the driver would
			// turn a text into a time and lose how it was written.
			cols = append(cols, "+"+quoted(name))
		}
		return nil
	}, table); err != nil {
		return tally{}, at(doing, err)
	}
	if len(cols) == 0 {
		return tally{}, at(doing, said("it has no columns"))
	}
	vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	var t tally
	var sum [4]uint64
	var row []byte
	err := eachRow(ctx, tx, `SELECT `+strings.Join(cols, ", ")+` FROM `+quoted(table)+` WHERE `+where, func(rows *sql.Rows) error {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		row = row[:0]
		for _, v := range vals {
			var err error
			if row, err = appendValue(row, v); err != nil {
				return err
			}
		}
		h := sha256.Sum256(row)
		for i := range sum {
			sum[i] += binary.BigEndian.Uint64(h[i*8:])
		}
		t.Rows++
		return nil
	})
	if err != nil {
		return tally{}, at(doing, err)
	}
	var out []byte
	for _, part := range sum {
		out = binary.BigEndian.AppendUint64(out, part)
	}
	t.Hash = hex.EncodeToString(out)
	return t, nil
}

// appendValue writes v with its kind and length, so no two rows read the same.
func appendValue(b []byte, v any) ([]byte, error) {
	withLength := func(kind byte, s string) []byte {
		b = binary.BigEndian.AppendUint64(append(b, kind), uint64(len(s)))
		return append(b, s...)
	}
	switch v := v.(type) {
	case nil:
		return append(b, 'n'), nil
	case int64:
		return binary.BigEndian.AppendUint64(append(b, 'i'), uint64(v)), nil
	case float64:
		return binary.BigEndian.AppendUint64(append(b, 'f'), math.Float64bits(v)), nil
	case string:
		return withLength('t', v), nil
	case []byte:
		return withLength('b', string(v)), nil
	}
	return b, said("a column has a value of a kind that is not counted")
}

func quoted(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func eachRow(ctx context.Context, tx *sql.Tx, query string, f func(*sql.Rows) error, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// readFacts reads what the plan's table of checks names beside whole tables.
func readFacts(ctx context.Context, tx *sql.Tx, facts map[string]string) error {
	for _, part := range []struct {
		line, table, where string
		skip               []string
	}{
		{"cards of kind inbox", "automation_outputs", "kind = 'inbox'", nil},
		// A report in a deleted folder only leaves it.
		{"cards of other kinds, without folder_id", "automation_outputs", "kind != 'inbox'", []string{"folder_id"}},
		{"folders of the owner", "inbox_folders", "kind = 'owner'", nil},
		{"the draft of the setup", "chat_queued_drafts", "surface_key = 'inbox_setup.draft'", nil},
		{"day_plans without briefing_id", "day_plans", "1", []string{"briefing_id"}},
		{"tracks without source_permalink", "tracks", "1", []string{"source_permalink"}},
		{"track_events without source_permalink", "track_events", "1", []string{"source_permalink"}},
	} {
		t, err := tallyTable(ctx, tx, part.table, part.where, part.skip...)
		if err != nil {
			return err
		}
		facts[part.line] = t.String()
	}
	needs, err := db.ReadNeedsApprovalTx(ctx, tx, time.Now())
	if err != nil {
		return at("counting the open approvals", err)
	}
	facts["open approvals"] = fmt.Sprint(len(needs.Open))
	state, err := readClearing(ctx, tx)
	if err != nil {
		return err
	}
	facts["the clearing"] = state.String()
	return readRemembered(ctx, tx, facts)
}

// clearing is where the one-time clearing stands.
type clearing struct {
	state     string
	at        int64
	hasReason bool // why the last try failed is stored; its text is not shown
}

func (c clearing) String() string {
	return fmt.Sprintf("%s, T = %d, a failure is stored: %t", c.state, c.at, c.hasReason)
}

func readClearing(ctx context.Context, q freshstart.Queryer) (clearing, error) {
	var c clearing
	err := q.QueryRowContext(ctx, `SELECT fresh_start, fresh_start_at, fresh_start_error != '' FROM inbox_setup WHERE id = 1`).
		Scan(&c.state, &c.at, &c.hasReason)
	if err != nil {
		return c, at("reading the state of the clearing", err)
	}
	if !slices.Contains([]string{"none", "pending", "done"}, c.state) {
		return c, said("the clearing is in a state this tool does not know")
	}
	return c, nil
}

// readRemembered counts inbox_fresh_seen by source and kind, under the names
// the code has for them: any other is "other", never what the row says.
func readRemembered(ctx context.Context, tx *sql.Tx, facts map[string]string) error {
	sources := []string{freshstart.SourceGoogle, freshstart.SourceImap, freshstart.SourceCalendar, freshstart.SourceJira, freshstart.SourceLinear}
	kinds := []string{string(freshstart.KindMail), string(freshstart.KindEvent), string(freshstart.KindIssue),
		string(freshstart.KindComment), string(freshstart.KindBrief), "cleared"} // the last is the marker (db.MarkFreshStartTx)
	known := func(name string, names []string) string {
		if slices.Contains(names, name) {
			return name
		}
		return "other"
	}
	counts := map[string]int64{}
	err := eachRow(ctx, tx, `SELECT source, kind, count(*) FROM inbox_fresh_seen GROUP BY source, kind`, func(rows *sql.Rows) error {
		var source, kind string
		var n int64
		if err := rows.Scan(&source, &kind, &n); err != nil {
			return err
		}
		counts["remembered, "+known(source, sources)+" "+known(kind, kinds)] += n
		return nil
	})
	if err != nil {
		return at("counting what is remembered", err)
	}
	for line, n := range counts {
		facts[line] = fmt.Sprint(n)
	}
	return nil
}

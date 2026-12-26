package journal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// The receiver's side of spec §6.3 "Row ids": a shipped natural key and a
// shipped reference name rows by keys both hosts share; remap.go turns them
// into this host's form. A (host, origin_id) key ([host, id] as it ships)
// whose host is this host names this host's own row, kept with an empty host
// and its id (the row coming back after the peer edited it); any other host
// names a peer row, kept as (host, origin_id) with a local id of its own. A
// reference to another table ships as that table's shipped natural key (see
// refExpr) and resolves to the local id of the row the key names.

// dbtx is the write transaction Apply runs in (a stmtCache over it) or,
// for recordOrder from Ship, the transaction itself.
type dbtx interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

// stmtCache is a transaction that prepares each distinct statement once:
// a batch repeats the same few statements per row, and preparing each anew
// would cost most of the write lock's time.
type stmtCache struct {
	tx    *sql.Tx
	stmts map[string]*sql.Stmt
}

func (c *stmtCache) stmt(ctx context.Context, q string) (*sql.Stmt, error) {
	if s, ok := c.stmts[q]; ok {
		return s, nil
	}
	s, err := c.tx.PrepareContext(ctx, q)
	if err != nil {
		return nil, err
	}
	if c.stmts == nil {
		c.stmts = map[string]*sql.Stmt{}
	}
	c.stmts[q] = s
	return s, nil
}

func (c *stmtCache) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	s, err := c.stmt(ctx, q) //nolint:sqlclosecheck // cached; stmtCache.close and the tx's end close it
	if err != nil {
		return nil, err
	}
	return s.ExecContext(ctx, args...)
}

func (c *stmtCache) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	s, err := c.stmt(ctx, q) //nolint:sqlclosecheck // cached; stmtCache.close and the tx's end close it
	if err != nil {
		return nil, err
	}
	return s.QueryContext(ctx, args...)
}

// close closes the prepared statements; the transaction's end closes them
// too, this only frees them before Apply returns.
func (c *stmtCache) close() {
	for _, s := range c.stmts {
		_ = s.Close()
	}
}

// QueryRowContext prepares like the others; a prepare error surfaces at
// Scan, as the transaction's own QueryRowContext reports it.
func (c *stmtCache) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	s, err := c.stmt(ctx, q) //nolint:sqlclosecheck // cached; stmtCache.close and the tx's end close it
	if err != nil {
		return c.tx.QueryRowContext(ctx, q, args...)
	}
	return s.QueryRowContext(ctx, args...)
}

// errParentMissing: a reference names a row this host does not hold.
var errParentMissing = errors.New("referenced row not held")

// localKey is a shipped natural key in the form this host's triggers log it
// (handback_log.nkey, handback_row_order.nkey) and keyMatch reads: a (host,
// origin_id) key naming this host's own row becomes [id]; a remapped key
// column becomes the referenced row's local id. ok false: a remapped key
// column names a row this host does not hold.
func localKey(ctx context.Context, tx dbtx, self string, spec TableSpec, nkey json.RawMessage) (string, bool, error) {
	var elems []json.RawMessage
	if err := json.Unmarshal(nkey, &elems); err != nil {
		return "", false, fmt.Errorf("malformed key: %w", err)
	}
	switch {
	case hostOrigin(spec):
		if len(elems) != 2 {
			return "", false, fmt.Errorf("malformed (host, origin_id) key")
		}
		var host string
		if err := json.Unmarshal(elems[0], &host); err != nil || host == "" {
			return "", false, fmt.Errorf("malformed (host, origin_id) key")
		}
		if host == self {
			return "[" + string(elems[1]) + "]", true, nil
		}
		return compactJSON(nkey)
	case automationKey(spec):
		return compactJSON(nkey)
	}
	if len(elems) != len(spec.NaturalKey) {
		return "", false, fmt.Errorf("key has %d elements, want %d", len(elems), len(spec.NaturalKey))
	}
	for i, c := range spec.NaturalKey {
		p, ok := remapParent(spec, c)
		if !ok {
			continue
		}
		id, err := resolveRef(ctx, tx, self, p, elems[i])
		switch {
		case errors.Is(err, errParentMissing):
			return "", false, nil
		case err != nil:
			return "", false, fmt.Errorf("key column %s: %w", c, err)
		}
		elems[i] = idJSON(id)
	}
	b, err := json.Marshal(elems)
	if err != nil {
		return "", false, err
	}
	return compactJSON(b)
}

// compactJSON is raw without insignificant spaces, as SQLite's json_array
// writes a logged key, so the same key compares equal as text.
func compactJSON(raw []byte) (string, bool, error) {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return "", false, fmt.Errorf("malformed key: %w", err)
	}
	return b.String(), true, nil
}

func idJSON(id sql.NullInt64) json.RawMessage {
	if !id.Valid {
		return json.RawMessage("null")
	}
	return json.RawMessage(fmt.Sprint(id.Int64))
}

// resolveRef is the local id of parent's row named by key, a shipped
// natural key of parent (JSON null: no reference). errParentMissing when
// this host holds no such row: never received, held back by the sender's
// Where, or deleted here.
func resolveRef(ctx context.Context, tx dbtx, self, parent string, key json.RawMessage) (sql.NullInt64, error) {
	if len(key) == 0 || string(key) == "null" {
		return sql.NullInt64{}, nil
	}
	pspec := Tables[parent]
	local, ok, err := localKey(ctx, tx, self, pspec, key)
	if err != nil {
		return sql.NullInt64{}, err
	}
	if !ok {
		return sql.NullInt64{}, errParentMissing
	}
	var id int64
	q := fmt.Sprintf("SELECT id FROM %s WHERE %s LIMIT 1", quoteIdent(parent), keyMatch(pspec))
	switch err := tx.QueryRowContext(ctx, q, local).Scan(&id); {
	case errors.Is(err, sql.ErrNoRows):
		return sql.NullInt64{}, errParentMissing
	case err != nil:
		return sql.NullInt64{}, fmt.Errorf("resolving a %s reference: %w", parent, err)
	}
	return sql.NullInt64{Int64: id, Valid: true}, nil
}

// deletedHere reports whether this host logged a delete of parent's row
// named by key (its shipped form): the owner deleted the parent here, so a
// child the peer wrote before it learnt of the delete goes as the parent's
// ON DELETE would take it. The log keeps a delete until the peer applied it
// (Prune), which is also as long as the peer may still ship such a child.
// A child that comes after Prune dropped the delete (a peer that shipped
// late) is not seen here: Apply's orphan bound (orphanSkipDue) skips it
// after a resend and OrphanAfter, so it waits for a while but never wedges.
func deletedHere(ctx context.Context, tx dbtx, self, parent string, key json.RawMessage) (bool, error) {
	if len(key) == 0 || string(key) == "null" {
		return false, nil
	}
	local, ok, err := localKey(ctx, tx, self, Tables[parent], key)
	if err != nil || !ok {
		return false, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM handback_log WHERE tbl = ? AND nkey = ? AND op = 'delete'`, parent, local).Scan(&n); err != nil {
		return false, fmt.Errorf("reading the log of %s: %w", parent, err)
	}
	return n > 0, nil
}

// sqlArg is a decoded JSON column value as an SQL argument: numbers as
// int64 when integral (ids, unix times) else float64, a JSON array or
// object (never a shipped column's value; a reference is resolved before)
// as its JSON text.
func sqlArg(v any) (any, error) {
	switch t := v.(type) {
	case nil, string, bool, int64, float64:
		return t, nil
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i, nil
		}
		f, err := t.Float64()
		if err != nil {
			return nil, fmt.Errorf("malformed number %q", t.String())
		}
		return f, nil
	case json.RawMessage:
		return string(t), nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// refJSON is a decoded reference value back as its JSON key.
func refJSON(v any) (json.RawMessage, error) {
	if v == nil {
		return json.RawMessage("null"), nil
	}
	if r, ok := v.(json.RawMessage); ok {
		return r, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// isKeptLocal reports whether ref is keptLocalRef (any spacing).
func isKeptLocal(ref json.RawMessage) bool {
	if len(ref) == 0 || ref[0] != '{' {
		return false
	}
	c, _, err := compactJSON(ref)
	return err == nil && c == keptLocalRef
}

// notNullCols caches each table's NOT NULL columns for one apply.
type notNullCols map[string]map[string]bool

func (n notNullCols) of(ctx context.Context, tx dbtx, table string) (map[string]bool, error) {
	if m, ok := n[table]; ok {
		return m, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) WHERE "notnull" = 1 AND pk = 0`, table)
	if err != nil {
		return nil, fmt.Errorf("reading %s columns: %w", table, err)
	}
	defer rows.Close()
	m := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("reading %s columns: %w", table, err)
		}
		m[c] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading %s columns: %w", table, err)
	}
	n[table] = m
	return m, nil
}

// placeholders is "?, ?, …" for n values.
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

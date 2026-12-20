package journal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// References to a row by id that live inside a text column, so the
// generic Remap (a column holding the id alone) does not cover them:
//
//   - agent_actions.context_id ("@agent_action_context") holds an
//     automation_runs id for context_type 'automation_run' and
//     "<automation_outputs id>:<index>:<hash>" for 'automation_output'.
//     Both parents are keyed by (host, origin_id), so each host numbers
//     them its own way; the id ships as the parent's shipped key
//     (`["<host>",<id>]`, the rest of an output context after it) and the
//     receiver writes its own id back. Other context types ship as they are
//     (a reaction's "<channel>@<ts>" goes through the account map).
//   - targets.source_id ("@action_source") is "action:<agent_actions id>"
//     for the task an approved create_target made (source_type 'chat').
//     It ships as "action:" + the action's shipped key, or
//     "action:"+keptLocalRef when the sender's action never ships (a chat
//     proposal) or is gone; the receiver writes "action:<its id>", keeps
//     its own value on an update of a kept-back one, and writes "action:0"
//     (outside idx_targets_action_source, no action) on such an insert.
//     Keyed by id, a peer's "action:7" would name the receiver's own
//     action 7 and collide with its own task of that action in the unique
//     index, failing the batch. A duplicate task migration 00181 renamed
//     ("action:7:dup12", 12 the task's own id on the host that ran the
//     migration) ships its ":dup<n>" after the key and gets it back after
//     the receiver's id, so the original and the duplicate stay two values
//     of the unique index there too. n is kept as shipped: it is a tag,
//     never read as an id, and every duplicate of one action was renamed
//     by that one host (nothing writes a new one since 00181), whose row
//     ids differ, so no two tasks of one action share it on any host.
//     create_personal_targets' items are "action:<id>:<i>" (i the item's
//     index in its call, db.PersonalItemSourceID); the ":<i>" ships and
//     comes back the same way, so one action's items stay distinct values
//     of the index on every host.

// actionContextRule and actionSourceRule are the Remap rules above.
const (
	actionContextRule = "@agent_action_context"
	actionSourceRule  = "@action_source"
)

// actionSourcePrefix starts targets.source_id of an action's task.
const actionSourcePrefix = "action:"

// contextParent is the table an agent action's context_id names a row of,
// by its context_type; false for a type that names none by id.
func contextParent(ctype string) (string, bool) {
	switch ctype {
	case "automation_run":
		return "automation_runs", true
	case "automation_output":
		return "automation_outputs", true
	}
	return "", false
}

// contextIDExpr is the SQL id of the parent row the context_id of row ref
// names under context type ctype (contextParent).
func contextIDExpr(ref, ctype string) string {
	if ctype == "automation_run" {
		return fmt.Sprintf("CAST(%s.context_id AS INTEGER)", ref)
	}
	return fmt.Sprintf("CAST(substr(%[1]s.context_id, 1, instr(%[1]s.context_id, ':') - 1) AS INTEGER)", ref)
}

// contextShipExpr is the SQL value agent_actions.context_id ships as. The
// parent always resolves: the table's Where admits a run or output
// context only when its parent is a personal recipe's row, which is
// inside the parent's own Where.
func contextShipExpr(outer, host string) string {
	t := quoteIdent(outer)
	return fmt.Sprintf("(CASE %[1]s.context_type WHEN 'automation_run' THEN (%[2]s) WHEN 'automation_output' THEN (%[3]s) || substr(%[1]s.context_id, instr(%[1]s.context_id, ':')) ELSE %[1]s.context_id END)",
		t, refSelect("automation_runs", host, contextIDExpr(t, "automation_run")),
		refSelect("automation_outputs", host, contextIDExpr(t, "automation_output")))
}

// actionSourceShipExpr is the SQL value targets.source_id ships as: the
// action's shipped key, then the rest after the id (a 00181 duplicate's
// ":dup<n>" or a create_personal_targets item's ":<i>"; kept with a
// kept-local action too, whose receiver writes "action:0" either way).
func actionSourceShipExpr(outer, host string) string {
	t := quoteIdent(outer)
	tail := fmt.Sprintf("substr(%s.source_id, %d)", t, len(actionSourcePrefix)+1)
	id := fmt.Sprintf("CAST(%s AS INTEGER)", tail)
	rest := fmt.Sprintf("(CASE WHEN instr(%[1]s, ':') > 0 THEN substr(%[1]s, instr(%[1]s, ':')) ELSE '' END)", tail)
	return fmt.Sprintf("(CASE WHEN %[1]s.source_type = 'chat' AND %[1]s.source_id LIKE 'action:%%' THEN %[2]s || COALESCE((%[3]s), %[4]s) || %[5]s ELSE %[1]s.source_id END)",
		t, sqlString(actionSourcePrefix), refSelect("agent_actions", host, id), sqlString(keptLocalRef), rest)
}

// actionSourceTail reports whether rest, the text after an action source's
// id, is one an action source may carry: a 00181 duplicate's ":dup<n>" or a
// create_personal_targets item's ":<i>".
func actionSourceTail(rest string) bool {
	n, ok := strings.CutPrefix(rest, ":")
	if !ok {
		return false
	}
	_, err := strconv.ParseUint(strings.TrimPrefix(n, "dup"), 10, 63)
	return err == nil
}

// shipExpr is the SQL value a text column carrying an embedded
// reference ships as; false for any other column.
func shipExpr(spec TableSpec, table, col, host string) (string, bool) {
	switch spec.Remap[col] {
	case actionContextRule:
		return contextShipExpr(table, host), true
	case actionSourceRule:
		return actionSourceShipExpr(table, host), true
	}
	return "", false
}

// embeddedRef is a reference shipped inside a text column: the parent
// table, the parent's shipped key, and the text around it.
type embeddedRef struct {
	parent       string
	key          json.RawMessage
	prefix, rest string
}

// embeddedRefOf reads column c's embedded reference from a shipped row;
// false when the column carries none in this row.
func embeddedRefOf(spec TableSpec, r Row, c string) (embeddedRef, bool, error) {
	v, ok := r.Cols[c].(string)
	if !ok {
		return embeddedRef{}, false, nil
	}
	switch spec.Remap[c] {
	case actionContextRule:
		parent, ok := contextParent(asText(r.Cols["context_type"]))
		if !ok {
			return embeddedRef{}, false, nil
		}
		key, rest, err := leadingJSON(v)
		if err != nil {
			return embeddedRef{}, false, fmt.Errorf("column %s: %w", c, err)
		}
		return embeddedRef{parent: parent, key: key, rest: rest}, true, nil
	case actionSourceRule:
		tail, ok := strings.CutPrefix(v, actionSourcePrefix)
		if !ok || asText(r.Cols["source_type"]) != "chat" {
			return embeddedRef{}, false, nil
		}
		key, rest, err := leadingJSON(tail)
		if err != nil || (rest != "" && !actionSourceTail(rest)) {
			return embeddedRef{}, false, fmt.Errorf("column %s: malformed action source", c)
		}
		return embeddedRef{parent: "agent_actions", key: key, prefix: actionSourcePrefix, rest: rest}, true, nil
	}
	return embeddedRef{}, false, nil
}

// leadingJSON splits s into the JSON value it starts with and the rest.
func leadingJSON(s string) (json.RawMessage, string, error) {
	d := json.NewDecoder(strings.NewReader(s))
	var key json.RawMessage
	if err := d.Decode(&key); err != nil {
		return nil, "", fmt.Errorf("malformed embedded reference")
	}
	off := d.InputOffset()
	return key, s[off:], nil
}

// embeddedValue resolves column c's embedded reference to this host's
// text. keep: the UPDATE assignment ("-" leaves the column as it is).
// missing: the parent is not held (it may come later in the batch, or the
// row waits; an action source then stands without its action, as a
// nullable reference does in the last round).
func (a *applier) embeddedValue(ctx context.Context, e embeddedRef, final bool) (val any, keep string, missing bool, err error) {
	if isKeptLocal(e.key) {
		// Only an action source ships one: the sender's action never
		// ships. Keep this host's link; an insert has none.
		return actionSourcePrefix + "0", "-", false, nil
	}
	id, err := resolveRef(ctx, a.tx, a.h.Self, e.parent, e.key)
	if err != nil && !errors.Is(err, errParentMissing) {
		return nil, "", false, fmt.Errorf("resolving a %s reference: %w", e.parent, err)
	}
	switch {
	case id.Valid:
		return e.prefix + strconv.FormatInt(id.Int64, 10) + e.rest, "", false, nil
	case e.prefix == "" || !final:
		return nil, "", true, nil
	}
	return actionSourcePrefix + "0", "-", false, nil
}

// embeddedParentRefs are table's parents named inside a text column, for
// Pack's ordering: an action ships with or after its run or output (a NOT
// NULL reference: the receiver waits for it), a task with or after its
// action (soft: the receiver stands it without one).
func embeddedParentRefs(spec TableSpec, table string) []parentRef {
	t := quoteIdent(table)
	var refs []parentRef
	for _, c := range spec.Columns {
		switch spec.Remap[c] {
		case actionContextRule:
			for _, ctype := range []string{"automation_run", "automation_output"} {
				parent, _ := contextParent(ctype)
				refs = append(refs, parentRef{col: c, parent: parent, to: "id",
					idExpr: fmt.Sprintf("(CASE WHEN %s.context_type = %s THEN %s END)", t, sqlString(ctype), contextIDExpr(t, ctype))})
			}
		case actionSourceRule:
			refs = append(refs, parentRef{col: c, parent: "agent_actions", to: "id", soft: true,
				idExpr: fmt.Sprintf("(CASE WHEN %[1]s.source_type = 'chat' AND %[1]s.source_id LIKE 'action:%%' THEN CAST(substr(%[1]s.source_id, %[2]d) AS INTEGER) END)", t, len(actionSourcePrefix)+1)})
		}
	}
	return refs
}

// embeddedColumn is upsert's value of column c of r when c holds a
// reference inside its text (embeddedRefOf), setting keep[c] for a value
// an update must leave alone; v unchanged for any other column. done: the
// row ends here with out and err (an error, or a parent not held here yet:
// parentMissing's outcome).
func (a *applier) embeddedColumn(ctx context.Context, spec TableSpec, r Row, c string, v any, keep map[string]string, final bool) (_ any, out rowOutcome, done bool, err error) {
	e, ok, err := embeddedRefOf(spec, r, c)
	if err != nil || !ok {
		return v, 0, err != nil, err
	}
	v, k, missing, err := a.embeddedValue(ctx, e, final)
	switch {
	case err != nil:
		return nil, 0, true, err
	case missing:
		out, err = a.parentMissing(ctx, spec, r, final)
		return nil, out, true, err
	case k != "":
		keep[c] = k // "-": an insert writes v, an update keeps the column
	}
	return v, 0, false, nil
}

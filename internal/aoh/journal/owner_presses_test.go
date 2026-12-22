package journal

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pressCols is every owner_presses column but the host-local ones (id, host,
// origin_id): what a peer's copy must carry unchanged.
const pressCols = `press_id, command, target, verb, state, result_json, request_id, at`

func insertOwnPress(t *testing.T, d *sql.DB, id int64, state string) {
	t.Helper()
	mustExec(t, d, `INSERT INTO owner_presses (id, press_id, command, target, verb, state, result_json, request_id, at)
		VALUES (?, 'p1', 'inbox.act', '42', 'resolve', ?, ?, ?, '2026-12-22T10:00:00Z')`,
		id, state, `{"state":"`+state+`"}`, "req-"+state)
}

func pressRow(t *testing.T, d *sql.DB, where string, args ...any) []string {
	t.Helper()
	var press, command, target, verb, state, result, request, at string
	require.NoError(t, d.QueryRow(`SELECT `+pressCols+` FROM owner_presses WHERE `+where, args...).
		Scan(&press, &command, &target, &verb, &state, &result, &request, &at), where)
	return []string{press, command, target, verb, state, result, request, at}
}

// A press record written under the lease still reaches the peer after the
// lease is gone (spec §3.1, AOH-04: host-scoped rows ship without the lease
// and are never voided), and lands there as the peer's row, every column
// as written.
func TestAOHOwnerPressesShipWithoutLease(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	insertOwnPress(t, a, 5, "done")

	w := aohWriter(a)
	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, a, `UPDATE handback_log SET created_at = ? WHERE tbl = 'owner_presses'`, afterCut)
	s := &fakeSaver{}
	bs := send(t, w, s)
	require.NotEmpty(t, bs, "the press record ships without the lease")
	assert.Contains(t, savedText(s), "req-done")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_skipped WHERE tbl = 'owner_presses'`), "no void pass takes it")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM owner_presses WHERE id = 5 AND host = ''`))

	applyAll(t, p, atPrimary, bs)
	assert.Equal(t, pressRow(t, a, `id = 5`), pressRow(t, p, `host = ? AND origin_id = 5`, aohHost),
		"the peer's row lands as written")
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM owner_presses`))
}

// Both hosts record the same press, each under its own row (spec §3.1:
// keyed by (host, origin_id), UNIQUE (host, press_id)): a peer's row never
// lands on the receiver's own, and applying it logs nothing.
func TestAOHOwnerPressesNeverCollide(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	insertOwnPress(t, p, 1, "done")
	insertOwnPress(t, a, 1, "begun")
	s := &fakeSaver{}
	toAOH := send(t, testWriter(p), s)
	toPrimary := send(t, aohWriter(a), s)

	for _, c := range []struct {
		d               *sql.DB
		h               ApplyHost
		in              []Batch
		own, other, src string
		peer            *sql.DB
	}{
		{a, atAOH, toAOH, "begun", "done", testHost, p},
		{p, atPrimary, toPrimary, "done", "begun", aohHost, a},
	} {
		logged := count(t, c.d, `SELECT COUNT(*) FROM handback_log`)
		applyAll(t, c.d, c.h, c.in)
		assert.Equal(t, logged, count(t, c.d, `SELECT COUNT(*) FROM handback_log`), "an applied peer row logs nothing")

		assert.Equal(t, 2, count(t, c.d, `SELECT COUNT(*) FROM owner_presses WHERE press_id = 'p1'`))
		assert.Equal(t, c.own, str(t, c.d, `SELECT state FROM owner_presses WHERE id = 1 AND host = '' AND origin_id IS NULL`), "the own row keeps its id and state")
		assert.Equal(t, c.other, str(t, c.d, `SELECT state FROM owner_presses WHERE host = ? AND origin_id = 1`, c.src))
		assert.Equal(t, pressRow(t, c.peer, `id = 1`), pressRow(t, c.d, `host = ? AND origin_id = 1`, c.src))
	}

	// A peer's copy is never shipped back.
	assert.Empty(t, send(t, testWriter(p), s))
	assert.Empty(t, send(t, aohWriter(a), s))
}

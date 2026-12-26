package journal

import (
	"bytes"
	"database/sql"
	"log"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

func twoTargetsLinked(t *testing.T, d *sql.DB, text string) {
	t.Helper()
	mustExec(t, d, `INSERT INTO targets (id, text, period_start, period_end) VALUES (1, ?, '2026-12-01', '2026-12-31')`, text+" one")
	mustExec(t, d, `INSERT INTO targets (id, text, period_start, period_end) VALUES (2, ?, '2026-12-01', '2026-12-31')`, text+" two")
	mustExec(t, d, `INSERT INTO target_links (id, source_target_id, target_target_id, relation) VALUES (1, 1, 2, 'blocks')`)
}

// links lists each target link by its targets' texts.
func links(t *testing.T, d *sql.DB) string {
	t.Helper()
	return str(t, d, `SELECT COALESCE(group_concat(x, ','), '') FROM (SELECT s.text || '>' || g.text AS x FROM target_links l
		JOIN targets s ON s.id = l.source_target_id JOIN targets g ON g.id = l.target_target_id ORDER BY x)`)
}

// target_links is keyed by its UNIQUE (source, target, external_ref,
// relation), the targets by their shipped keys: both hosts' link id 1 are
// two links, and each lands between the right targets.
func TestAOHTargetLinksNeverCollide(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	twoTargetsLinked(t, p, "mac")
	twoTargetsLinked(t, a, "aoh")
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	want := "aoh one>aoh two,mac one>mac two"
	assert.Equal(t, want, links(t, a))
	assert.Equal(t, want, links(t, p))

	// A delete of the primary's link takes the same link on the AOH.
	mustExec(t, p, `DELETE FROM target_links WHERE source_target_id = 1`)
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, "aoh one>aoh two", links(t, a))
}

// A peer's edit or delete of a row this host no longer journals (its target
// moved into a workbench since) is skipped: the row left the shared set.
func TestAOHApplySkipsRowThatLeftTheWhere(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO targets (id, text, period_start, period_end) VALUES (1, 'mac card', '2026-12-01', '2026-12-31')`)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	mustExec(t, p, `UPDATE targets SET project_id = 1 WHERE id = 1`)

	mustExec(t, a, `UPDATE targets SET text = 'aoh edit'`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "mac card", str(t, p, `SELECT text FROM targets WHERE id = 1`))

	mustExec(t, a, `DELETE FROM targets`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM targets WHERE id = 1`))
}

// day_plan_items.source_id is a target id when source_type is 'task': it
// ships as the target's key and lands as the receiver's own target id both
// ways; any other source_id (a Jira key) passes as it is.
func TestAOHDayPlanTaskSourceRemapped(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	for i := 1; i <= 4; i++ {
		mustExec(t, a, `INSERT INTO targets (text, period_start, period_end) VALUES ('aoh card', '2026-12-01', '2026-12-31')`)
	}
	mustExec(t, p, `INSERT INTO targets (id, text, period_start, period_end) VALUES (2, 'mac card', '2026-12-01', '2026-12-31')`)
	mustExec(t, p, `INSERT INTO day_plans (id, user_id, plan_date, generated_at) VALUES (1, '3:U1', '2026-12-02', '2026-12-02T08:00:00Z')`)
	mustExec(t, p, `INSERT INTO day_plan_items (id, day_plan_id, kind, source_type, source_id, title) VALUES (1, 1, 'backlog', 'task', '2', 'do it')`)
	mustExec(t, p, `INSERT INTO day_plan_items (id, day_plan_id, kind, source_type, source_id, title) VALUES (2, 1, 'backlog', 'jira', 'ACME-2', 'jira it')`)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	assert.Equal(t, "mac card", str(t, a, `SELECT t.text FROM day_plan_items i JOIN targets t ON t.id = CAST(i.source_id AS INTEGER) WHERE i.id = 1`))
	assert.Equal(t, "ACME-2", str(t, a, `SELECT source_id FROM day_plan_items WHERE id = 2`))

	mustExec(t, a, `UPDATE day_plan_items SET status = 'done'`)
	applyAll(t, p, atPrimary, send(t, aohWriter(a), s))
	assert.Equal(t, "2|done", str(t, p, `SELECT source_id || '|' || status FROM day_plan_items WHERE id = 1`))
	assert.Equal(t, "ACME-2|done", str(t, p, `SELECT source_id || '|' || status FROM day_plan_items WHERE id = 2`))
}

// A peer write skipped because the row left the Where here is counted in
// Skipped and logged with the table only, never the row's content.
func TestAOHApplyLeftTheWhereLoggedAndCounted(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	mustExec(t, p, `INSERT INTO targets (id, text, period_start, period_end) VALUES (1, 'mac card', '2026-12-01', '2026-12-31')`)
	s := &fakeSaver{}
	applyAll(t, a, atAOH, send(t, testWriter(p), s))
	mustExec(t, p, `UPDATE targets SET project_id = 1 WHERE id = 1`)
	mustExec(t, a, `UPDATE targets SET text = 'secret aoh edit'`)

	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	skipped := 0
	for _, b := range send(t, aohWriter(a), s) {
		res := apply(t, p, atPrimary, b)
		assert.True(t, res.Applied)
		skipped += res.Skipped
	}
	assert.Equal(t, 1, skipped)
	assert.Contains(t, buf.String(), "a targets upsert skipped: the row left this table's shared set here")
	assert.NotContains(t, buf.String(), "secret")
	assert.Equal(t, "mac card", str(t, p, `SELECT text FROM targets WHERE id = 1`))
}

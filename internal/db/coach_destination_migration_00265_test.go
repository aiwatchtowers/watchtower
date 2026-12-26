package db

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// coachNeutralPrev is the goose version before 00265_coach_destination_neutral.
const coachNeutralPrev = 264

// coachLegacyNames is every destination value the old CHECK allowed.
var coachLegacyNames = []string{"session", "procedure", "chat", "prompt_addition", "pack_overlay", "repo_workflow",
	"claude_settings_allow", "claude_md_user", "claude_skill_user", "codex_skill_user", "codex_agents_md_user",
	"codex_rules_allow", "repo_claude_md", "repo_agents_md", "repo_claude_skill", "repo_codex_skill"}

// seedCoachV264 writes one proposal per old destination value (ids 1..16,
// proposal 2 reverting proposal 1) and a prompt addition pointing at the last.
func seedCoachV264(t *testing.T, raw *sql.DB) {
	t.Helper()
	for i, d := range coachLegacyNames {
		var reverts any
		if i == 1 {
			reverts = 1
		}
		tcExec(t, raw, `INSERT INTO coach_proposals (id, fingerprint, kind, destination, title, why, metric, sources,
			created_at, reverts_id, skill, signal) VALUES (?, ?, 'add', ?, 't', 'w', 'corrections', 3, '2026-12-01T00:00:00Z', ?, 'sk', 'denied')`,
			i+1, "fp-"+d, d, reverts)
	}
	tcExec(t, raw, `INSERT INTO prompt_additions (prompt_id, text, proposal_id, created_at) VALUES ('p', 'x', ?, 'now')`, len(coachLegacyNames))
}

const coachDumpOld = `SELECT id, fingerprint, destination, COALESCE(reverts_id, 0), skill, signal FROM coach_proposals ORDER BY id`

// coachDumpNew spells each pair the way the old column did (the testmain
// codec's table), so one dump compares both shapes.
func coachDumpNew(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	rows, err := raw.Query(`SELECT id, fingerprint, destination, harness, COALESCE(reverts_id, 0), skill, signal FROM coach_proposals ORDER BY id`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, reverts int64
		var fp, dest, skill, signal string
		var h sql.NullString
		require.NoError(t, rows.Scan(&id, &fp, &dest, &h, &reverts, &skill, &signal))
		out = append(out, fmt.Sprint(id, "|", fp, "|", CoachDestinationName(dest, h), "|", reverts, "|", skill, "|", signal))
	}
	require.NoError(t, rows.Err())
	return out
}

func coachDumpOldRows(t *testing.T, raw *sql.DB) []string {
	t.Helper()
	rows, err := raw.Query(coachDumpOld)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, reverts int64
		var fp, dest, skill, signal string
		require.NoError(t, rows.Scan(&id, &fp, &dest, &reverts, &skill, &signal))
		out = append(out, fmt.Sprint(id, "|", fp, "|", dest, "|", reverts, "|", skill, "|", signal))
	}
	require.NoError(t, rows.Err())
	return out
}

func TestMigration00265_CoachDestinationNeutral(t *testing.T) {
	t.Parallel()
	raw := openRawDBAtVersion(t, coachNeutralPrev)
	seedCoachV264(t, raw)
	before := coachDumpOldRows(t, raw)

	applyNextMigration(t, raw)
	assert.Equal(t, before, coachDumpNew(t, raw), "every row keeps its id, links and destination")
	pairs := dumpSQLRows(t, raw, `SELECT destination || '/' || COALESCE(harness, '-') FROM coach_proposals ORDER BY id`)
	assert.Equal(t, []string{"session/-", "procedure/-", "chat/-", "prompt_addition/-", "pack_overlay/-", "repo_workflow/-",
		"settings_allow/claude", "instructions_user/claude", "skill_user/claude", "skill_user/codex", "instructions_user/codex",
		"rules_allow/codex", "instructions_repo/claude", "instructions_repo/codex", "skill_repo/claude", "skill_repo/codex"}, pairs)
	assert.False(t, tcObjectExists(t, raw, "table", "coach_proposals_new"))
	assert.True(t, tcObjectExists(t, raw, "index", "coach_proposals_conversation"))

	ins := `INSERT INTO coach_proposals (fingerprint, kind, destination, harness, title, why, metric, sources, created_at)
		VALUES (?, 'add', ?, ?, 't', 'w', 'corrections', 1, 'now')`
	tcExec(t, raw, ins, "g", "instructions_user", "gemini")
	_, err := raw.Exec(ins, "a", "claude_md_user", "claude")
	assert.Error(t, err, "an old name is refused")
	_, err = raw.Exec(ins, "b", "instructions_user", nil)
	assert.Error(t, err, "a harness destination needs its harness")
	_, err = raw.Exec(ins, "c", "session", "claude")
	assert.Error(t, err, "a neutral destination has no harness")
	_, err = raw.Exec(ins, "d", "skill_user", "")
	assert.Error(t, err, "an empty harness is refused")
	gemini := dumpSQLRows(t, raw, `SELECT id FROM coach_proposals WHERE harness = 'gemini'`)
	tcExec(t, raw, `UPDATE prompt_additions SET proposal_id = ?`, gemini[0])

	require.NoError(t, gooseDownTo(raw, "migrations", coachNeutralPrev))
	assert.Equal(t, before, coachDumpOldRows(t, raw), "Down drops only the pair the old names cannot spell")
	assert.Equal(t, []string{"NULL"}, dumpSQLRows(t, raw, `SELECT COALESCE(proposal_id, 'NULL') FROM prompt_additions`),
		"what pointed at the dropped row is unlinked")
	applyNextMigration(t, raw)
	assert.Equal(t, before, coachDumpNew(t, raw))
}

// The rename fails after the copy and the drop (a planted view names the
// old table): Open returns the error, coach_proposals and every row are as
// before, and once the plant is gone the restart runs 00265 to the end and
// the Go readers see the old names.
func TestMigration00265_FailsWhole(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "w.db")
	raw, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	require.NoError(t, gooseUpTo(raw, "migrations", coachNeutralPrev))
	seedCoachV264(t, raw)
	before := coachDumpOldRows(t, raw)
	tcExec(t, raw, `CREATE VIEW planted AS SELECT destination FROM coach_proposals`)
	require.NoError(t, raw.Close())

	d, err := Open(path)
	require.Error(t, err)
	require.Nil(t, d)

	raw, err = sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() { raw.Close() })
	raw.SetMaxOpenConns(1)
	assert.Equal(t, before, coachDumpOldRows(t, raw), "every row kept")
	assert.False(t, tcObjectExists(t, raw, "table", "coach_proposals_new"))

	tcExec(t, raw, `DROP VIEW planted`)
	require.NoError(t, raw.Close())
	d, err = Open(path)
	require.NoError(t, err)
	defer d.Close()
	ps, err := d.ListCoachProposals()
	require.NoError(t, err)
	var names []string
	for i := len(ps) - 1; i >= 0; i-- {
		names = append(names, ps[i].Destination)
	}
	assert.Equal(t, coachLegacyNames, names)
}

// The Go writers store the pair and read the name back; the busy check and
// the repository-commit list key on the pair; a name no harness knows is
// refused before it reaches the table.
func TestCoachProposalStoresNeutralPair(t *testing.T) {
	d := openTestDB(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	p := CoachProposal{Fingerprint: "a", Kind: "add", Destination: "codex_agents_md_user", Title: "t", Why: "w", Metric: "corrections", Sources: 3}
	id, err := d.InsertChatCoachProposal(p, nil, now)
	require.NoError(t, err)
	got, err := d.GetCoachProposal(id)
	require.NoError(t, err)
	assert.Equal(t, "codex_agents_md_user", got.Destination)
	assert.Equal(t, []string{"instructions_user/codex"}, dumpSQLRows(t, d.DB, `SELECT destination || '/' || harness FROM coach_proposals`))

	q := p
	q.Fingerprint = "b"
	_, err = d.InsertChatCoachProposal(q, nil, now)
	assert.ErrorIs(t, err, ErrCoachTextBusy, "the same pair is busy")
	q.Destination = "claude_md_user"
	_, err = d.InsertChatCoachProposal(q, nil, now)
	assert.NoError(t, err, "the other harness's file is another text")

	q.Fingerprint, q.Destination = "c", "gemini_md_user"
	_, err = d.InsertCoachProposal(q, now)
	assert.ErrorContains(t, err, "unknown coach destination")
}

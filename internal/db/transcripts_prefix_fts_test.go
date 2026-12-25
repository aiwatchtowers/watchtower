package db

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// prefixHits returns the recordings with a word that starts with prefix, as
// the Desktop's search asks for them.
func prefixHits(t *testing.T, d *DB, prefix string) []int64 {
	t.Helper()
	rows, err := d.Query(`SELECT rowid FROM transcripts_prefix_fts WHERE transcripts_prefix_fts MATCH ? ORDER BY rowid`,
		`"`+prefix+`"*`)
	require.NoError(t, err, prefix)
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		ids = append(ids, id)
	}
	require.NoError(t, rows.Err())
	return ids
}

func prefixRows(t *testing.T, d *DB) int {
	t.Helper()
	return queryInt(t, d, `SELECT COUNT(*) FROM transcripts_prefix_fts`)
}

func insertTranscriptText(t *testing.T, q interface {
	Exec(string, ...any) (sql.Result, error)
}, text string) int64 {
	t.Helper()
	res, err := q.Exec(`INSERT INTO meeting_transcripts (title, transcript_text) VALUES ('Sync', ?)`, text)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func setTranscriptText(t *testing.T, d *DB, id int64, text string) {
	t.Helper()
	_, err := d.Exec(`UPDATE meeting_transcripts SET transcript_text = ? WHERE id = ?`, text, id)
	require.NoError(t, err)
}

func TestTranscriptsPrefixFTS_FindsHalfTypedWords(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	insertTranscriptText(t, d, "unrelated words")
	id := insertTranscriptText(t, d, "[Anna Smith] meeting launching pricing дизайн ёлка Ёжик café")

	for _, prefix := range []string{"meetin", "launchi", "pricin", "дизай", "елк", "ежи", "cafe", "smit"} {
		assert.Equal(t, []int64{id}, prefixHits(t, d, prefix), prefix)
	}
	// "й" is a letter of its own, not "и" with a mark.
	assert.Empty(t, prefixHits(t, d, "дизаи"))
}

// A combining mark is part of its word. Split at the marks, one typed word
// would be a phrase, which a detail=none index refuses with an error.
func TestTranscriptsPrefixFTS_KeepsCombiningMarksInWords(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	hindi := insertTranscriptText(t, d, "यह किताब नई")
	hebrew := insertTranscriptText(t, d, "[Anna Smith] שָׁלוֹם")
	other := insertTranscriptText(t, d, "дизайн café")

	assert.Equal(t, []int64{hindi}, prefixHits(t, d, "किताब"))
	assert.Equal(t, []int64{hindi}, prefixHits(t, d, "किता"), "half-typed")
	assert.Equal(t, []int64{hebrew}, prefixHits(t, d, "שָׁלוֹם"))
	assert.Equal(t, []int64{other}, prefixHits(t, d, "дизай"))
	assert.Empty(t, prefixHits(t, d, "дизаи"))
	assert.Equal(t, []int64{other}, prefixHits(t, d, "cafe"))
}

func TestTranscriptsPrefixFTS_TriggersFollowTheRow(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	other := insertTranscriptText(t, d, "неделя roadmap")
	id := insertTranscriptText(t, d, "payments плёнка")
	check := func(step string, rows int, found, gone string) {
		t.Helper()
		assert.Equal(t, rows, prefixRows(t, d), step)
		if found != "" {
			assert.Equal(t, []int64{id}, prefixHits(t, d, found), step)
		}
		if gone != "" {
			assert.Empty(t, prefixHits(t, d, gone), step)
		}
		assert.Equal(t, []int64{other}, prefixHits(t, d, "roadma"), "%s: the other recording", step)
	}
	check("insert", 2, "paymen", "")
	check("insert folds ё", 2, "пленк", "")

	setTranscriptText(t, d, id, "invoicing берёза")
	check("edit", 2, "invoici", "paymen")
	check("edit folds ё", 2, "берез", "пленк")

	_, err := d.Exec(`UPDATE meeting_transcripts SET title = 'Renamed' WHERE id = ?`, id)
	require.NoError(t, err)
	check("title alone", 2, "invoici", "rename")

	setTranscriptText(t, d, id, "")
	check("cleared", 1, "", "invoici")

	setTranscriptText(t, d, id, "invoicing again")
	check("set back", 2, "invoici", "")

	_, err = d.Exec(`DELETE FROM meeting_transcripts WHERE id = ?`, id)
	require.NoError(t, err)
	check("delete", 1, "", "invoici")

	empty := insertTranscriptText(t, d, "")
	check("insert without text", 1, "", "")
	_, err = d.Exec(`DELETE FROM meeting_transcripts WHERE id = ?`, empty)
	require.NoError(t, err, "a recording with no index row must still delete")
	check("delete without text", 1, "", "")
}

func TestTranscriptsPrefixFTS_RolledBackWriteLeavesNoRow(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	kept := insertTranscriptText(t, d, "payments")

	tx, err := d.Begin()
	require.NoError(t, err)
	insertTranscriptText(t, tx, "launching")
	_, err = tx.Exec(`UPDATE meeting_transcripts SET transcript_text = 'invoicing' WHERE id = ?`, kept)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())

	assert.Equal(t, 1, prefixRows(t, d))
	assert.Empty(t, prefixHits(t, d, "launchi"))
	assert.Empty(t, prefixHits(t, d, "invoici"))
	assert.Equal(t, []int64{kept}, prefixHits(t, d, "paymen"))
}

func TestMigrationTranscriptsPrefix_Backfills(t *testing.T) {
	t.Parallel()
	d := rawFileDBAt(t, 254)
	first := insertTranscriptText(t, d, "meeting ёлка")
	insertTranscriptText(t, d, "")
	third := insertTranscriptText(t, d, "meeting pricing")

	require.NoError(t, d.migrate())
	check := func(step string) {
		t.Helper()
		assert.Equal(t, 2, prefixRows(t, d), step)
		assert.Equal(t, []int64{first, third}, prefixHits(t, d, "meetin"), step)
		assert.Equal(t, []int64{first}, prefixHits(t, d, "елк"), step)
		assert.Equal(t, []int64{third}, prefixHits(t, d, "pricin"), step)
	}
	check("up")

	require.NoError(t, gooseDownTo(d.DB, "migrations", 254))
	assert.Zero(t, prefixSchemaObjects(t, d), "Down removes the table and the triggers")
	setTranscriptText(t, d, first, "meeting ёлка again")
	require.NoError(t, d.migrate())
	check("up again")
}

// prefixSchemaObjects counts the table, its shadow tables and its triggers.
func prefixSchemaObjects(t *testing.T, d *DB) int {
	t.Helper()
	return queryInt(t, d, `SELECT COUNT(*) FROM sqlite_master
		WHERE name LIKE 'transcripts\_prefix\_fts%' ESCAPE '\' OR name LIKE 'meeting\_transcripts\_prefix\_%' ESCAPE '\'`)
}

func TestMigrationTranscriptsPrefix_FailureLeavesNothing(t *testing.T) {
	t.Parallel()
	d := rawFileDBAt(t, 254)
	id := insertTranscriptText(t, d, "meeting")
	// The migration makes this trigger last, so it fails with the rest done.
	_, err := d.Exec(`CREATE TRIGGER meeting_transcripts_prefix_au AFTER UPDATE ON meeting_transcripts BEGIN SELECT 1; END`)
	require.NoError(t, err)

	require.ErrorContains(t, d.migrate(), "meeting_transcripts_prefix_au")
	assert.Equal(t, 1, prefixSchemaObjects(t, d), "only the blocker is left")

	_, err = d.Exec(`DROP TRIGGER meeting_transcripts_prefix_au`)
	require.NoError(t, err)
	require.NoError(t, d.migrate())
	assert.Equal(t, []int64{id}, prefixHits(t, d, "meetin"))
}

func TestTranscriptsPrefixFTS_SurvivesCompact(t *testing.T) {
	path := compactFixture(t)
	d, err := Open(path)
	require.NoError(t, err)
	edited := insertTranscriptText(t, d, "meeting launching")
	deleted := insertTranscriptText(t, d, "meeting pricing")
	gap := insertTranscriptText(t, d, "gone before")
	kept := insertTranscriptText(t, d, "meeting ёлка")
	_, err = d.Exec(`DELETE FROM meeting_transcripts WHERE id = ?`, gap)
	require.NoError(t, err)
	require.NoError(t, d.Close())

	res, err := Compact(context.Background(), path, CompactOptions{Force: true, Version: "1.0.0"})
	require.NoError(t, err)
	require.True(t, res.Compacted)

	d, err = Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	assert.Equal(t, []int64{edited, deleted, kept}, prefixHits(t, d, "meetin"))
	assert.Equal(t, []int64{kept}, prefixHits(t, d, "елк"))

	setTranscriptText(t, d, edited, "invoicing")
	assert.Equal(t, []int64{edited}, prefixHits(t, d, "invoici"))
	assert.Empty(t, prefixHits(t, d, "launchi"))

	_, err = d.Exec(`DELETE FROM meeting_transcripts WHERE id = ?`, deleted)
	require.NoError(t, err)
	assert.Equal(t, []int64{kept}, prefixHits(t, d, "meetin"))
	assert.Equal(t, 2, prefixRows(t, d))
}

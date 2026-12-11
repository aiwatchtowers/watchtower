package sessionfeed

import (
	"bytes"
	"log"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

const readTwoQuestions = `{"focus":[],"questions":[` +
	`{"id":"q1","question":"Which cache should the importer use?","options":[{"label":"sqlite","recommended":true},{"label":"redis"}]},` +
	`{"id":"q2","question":"Ship it today?","options":[{"label":"yes","recommended":true},{"label":"no"}]}],"checklist":[]}`

const readVerdictlessAnswer = `{"answers":[{"id":"q1","labels":["sqlite"],"other":""},{"id":"q2","labels":["no"],"other":""}],` +
	`"checklist":[],"comments":[],"note":"","verdict":""}`

// readCanaryAnswer picks a label the ask does not offer: ValidateAnswer's
// error may quote it, the log line must not.
const readCanaryAnswer = `{"answers":[{"id":"q1","labels":["canary-label-7f3"],"other":""},{"id":"q2","labels":["no"],"other":""}],` +
	`"checklist":[],"comments":[],"note":"","verdict":""}`

func seedReadAsk(t *testing.T, d *db.DB, docType, answer string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO owner_asks (project_id, kind, title, payload, doc_path, doc_type, status, answer, answered_at)
		VALUES (1, 'review', 'Review the importer notes', ?, 'docs/importer.md', ?, 'answered', ?, '2026-11-01T09:00:00Z')`,
		readTwoQuestions, docType, answer)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// A verdict-less review the hub accepts (verdict-optional: questions, a
// doc_type other than spec/plan) renders its answer in the feed; one the
// rules refuse (a spec review with no verdict) falls back to the title and
// logs the refusal.
func TestAskLookupForVerdictlessReview(t *testing.T) {
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	_, err = d.Exec(`INSERT INTO projects (id, name, folder_path) VALUES (1, 'acme', '/tmp/acme')`)
	require.NoError(t, err)
	other := seedReadAsk(t, d, "other", readVerdictlessAnswer)
	spec := seedReadAsk(t, d, "spec", readVerdictlessAnswer)
	canary := seedReadAsk(t, d, "other", readCanaryAnswer)

	var buf bytes.Buffer
	prev, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(prev); log.SetFlags(flags) })

	look := AskLookupFor(d, 1)
	title, text, ok := look(other)
	require.True(t, ok)
	require.Equal(t, "Review the importer notes", title)
	require.Contains(t, text, "sqlite")
	require.NotContains(t, buf.String(), "ask "+strconv.FormatInt(other, 10)+":")

	title, text, ok = look(spec)
	require.True(t, ok)
	require.Equal(t, "Review the importer notes", title)
	require.Empty(t, text)
	require.Contains(t, buf.String(), "sessionfeed: ask "+strconv.FormatInt(spec, 10)+": answer not rendered: answer refused")

	// The refusal is logged by id, class and size: no label or question id.
	_, text, ok = look(canary)
	require.True(t, ok)
	require.Empty(t, text)
	require.Contains(t, buf.String(), "sessionfeed: ask "+strconv.FormatInt(canary, 10)+": answer not rendered: answer refused")
	for _, leak := range []string{"canary-label-7f3", "q1", "q2", "sqlite", "Which cache"} {
		require.NotContains(t, buf.String(), leak)
	}
}

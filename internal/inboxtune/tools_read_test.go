package inboxtune

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// testNow is the fixed clock of every test here; no test reads wall time.
var testNow = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

type fixture struct {
	d   *db.DB
	reg *tools.Registry
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	d := db.OpenTestDB(t)
	d.SetMaxOpenConns(1)
	f := &fixture{d: d, reg: tools.New(d)}
	for _, tl := range ReadTools(Deps{Now: func() time.Time { return testNow }}) {
		require.NoError(t, f.reg.Register(tl))
	}
	return f
}

func (f *fixture) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	_, err := f.d.Exec(q, args...)
	require.NoError(t, err)
}

func (f *fixture) automation(t *testing.T, id int64, slug, name string) {
	t.Helper()
	f.exec(t, `INSERT INTO automations (id, slug, scope, path, name, enabled) VALUES (?, ?, 'personal', ?, ?, 1)`,
		id, slug, "/recipes/"+slug+".md", name)
	f.exec(t, `INSERT INTO automation_runs (id, automation_id, trigger, status) VALUES (?, ?, 'manual', 'succeeded')`, id, id)
}

// press is which of the owner's stamps an output carries.
type press struct{ read, done, dismissed bool }

// output writes one output of automation a, written ago before testNow, with
// the presses p stamped at the same time.
func (f *fixture) output(t *testing.T, a int64, kind string, ago time.Duration, p press) {
	t.Helper()
	at := testNow.Add(-ago).UTC().Format(time.RFC3339)
	stamp := func(on bool) any {
		if on {
			return at
		}
		return nil
	}
	f.exec(t, `INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, created_at, written_at, changed_at,
		read_at, done_at, dismissed_at) VALUES (?, ?, ?, ?, 'body', ?, ?, ?, ?, ?, ?)`,
		a, a, kind, "Card of "+strconv.FormatInt(a, 10), at, at, at, stamp(p.read), stamp(p.done), stamp(p.dismissed))
}

func (f *fixture) binding(folder string) tools.Binding {
	return tools.Binding{Surface: tools.SurfaceInboxTuning, ConversationID: 1, ContextType: ContextType, ContextID: folder}
}

func (f *fixture) call(t *testing.T, name, args string) (map[string]any, error) {
	t.Helper()
	res, err := f.reg.CallRead(context.Background(), name, json.RawMessage(args), f.binding(""))
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(raw, &out))
	return out, nil
}

const day = 24 * time.Hour

// seedPresses is two automations' outputs around the 14-day window, a report
// output (not a card) and an automation that wrote nothing.
func (f *fixture) seedPresses(t *testing.T) {
	t.Helper()
	f.automation(t, 1, "standup", "Standup digest")
	f.automation(t, 2, "pr-watch", "PR watch")
	f.automation(t, 3, "quiet", "Quiet one")
	f.output(t, 1, "inbox", 1*day, press{read: true, done: true})
	f.output(t, 1, "inbox", 2*day, press{read: true, dismissed: true})
	f.output(t, 1, "inbox", 3*day, press{})
	f.output(t, 1, "inbox", 20*day, press{read: true}) // before the window
	f.output(t, 1, "report", 1*day, press{})           // not an Inbox card
	f.output(t, 2, "inbox", 13*day, press{dismissed: true})
	f.output(t, 2, "inbox", 15*day, press{}) // before the window
}

func pressRows(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	list, ok := out["automations"].([]any)
	require.True(t, ok, "automations is a list: %v", out)
	rows := make([]map[string]any, 0, len(list))
	for _, r := range list {
		rows = append(rows, r.(map[string]any))
	}
	return rows
}

// inbox_presses counts, per automation, the Inbox cards written in the last
// 14 days (the default) and the owner's presses on them, against a fixed
// clock: outputs before the window and non-card outputs are not counted, an
// automation that wrote nothing is not listed, and the noisiest comes first.
func TestInboxPresses_FourteenDays(t *testing.T) {
	f := newFixture(t)
	f.seedPresses(t)

	out, err := f.call(t, "inbox_presses", `{}`)
	require.NoError(t, err)
	assert.EqualValues(t, 14, out["days"])
	assert.Equal(t, "2026-11-06T12:00:00Z", out["since"])
	rows := pressRows(t, out)
	require.Len(t, rows, 2)
	assert.Equal(t, map[string]any{"automation_id": 1.0, "name": "Standup digest", "slug": "standup", "builtin_id": "",
		"enabled": true, "removed": false, "written": 3.0, "opened": 2.0, "done": 1.0, "dismissed": 1.0,
		"never_opened": 1.0}, rows[0])
	assert.Equal(t, map[string]any{"automation_id": 2.0, "name": "PR watch", "slug": "pr-watch", "builtin_id": "",
		"enabled": true, "removed": false, "written": 1.0, "opened": 0.0, "done": 0.0, "dismissed": 1.0,
		"never_opened": 1.0}, rows[1])
	assert.Equal(t, map[string]any{"written": 4.0, "opened": 2.0, "done": 1.0, "dismissed": 2.0, "never_opened": 2.0},
		out["totals"])

	// A shorter window drops PR watch's card from 13 days ago.
	out, err = f.call(t, "inbox_presses", `{"days":7}`)
	require.NoError(t, err)
	rows = pressRows(t, out)
	require.Len(t, rows, 1)
	assert.EqualValues(t, 1, rows[0]["automation_id"])
}

func TestInboxPresses_Days(t *testing.T) {
	f := newFixture(t)
	_, err := f.call(t, "inbox_presses", `{"days":-1}`)
	var ve *tools.ValidationError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, err.Error(), "days must not be negative")

	out, err := f.call(t, "inbox_presses", `{"days":400}`)
	require.NoError(t, err)
	assert.EqualValues(t, maxPressDays, out["days"], "clamped to the longest window")
}

// An Inbox with no cards answers an empty list and zero totals, never null.
func TestInboxPresses_Empty(t *testing.T) {
	f := newFixture(t)
	out, err := f.call(t, "inbox_presses", `{}`)
	require.NoError(t, err)
	assert.Equal(t, []any{}, out["automations"])
	assert.Equal(t, map[string]any{"written": 0.0, "opened": 0.0, "done": 0.0, "dismissed": 0.0, "never_opened": 0.0},
		out["totals"])
}

// A deleted automation takes its outputs with it (ON DELETE CASCADE), so it
// leaves the list without failing the read; a removed one (its recipe file
// is gone, the row stays) is listed and says so.
func TestInboxPresses_DeletedAndRemovedAutomation(t *testing.T) {
	f := newFixture(t)
	f.seedPresses(t)
	f.exec(t, `DELETE FROM automations WHERE id = 2`)
	f.exec(t, `UPDATE automations SET removed_at = ? WHERE id = 1`, testNow.Format(time.RFC3339))

	out, err := f.call(t, "inbox_presses", `{}`)
	require.NoError(t, err)
	rows := pressRows(t, out)
	require.Len(t, rows, 1)
	assert.EqualValues(t, 1, rows[0]["automation_id"])
	assert.Equal(t, true, rows[0]["removed"])
	assert.EqualValues(t, 3, rows[0]["written"])
}

// inbox_overview lists the feed's cards as titles, kinds, groups and the
// automation behind each, with the folders and the folder the panel was
// opened on; no card body.
func TestInboxOverview_ListsCards(t *testing.T) {
	f := newFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	f.output(t, 1, "inbox", 1*time.Hour, press{})
	f.output(t, 1, "inbox", 3*day, press{read: true})
	var root int64
	require.NoError(t, f.d.QueryRow(`SELECT id FROM inbox_folders WHERE kind = 'root'`).Scan(&root))

	res, err := f.reg.CallRead(context.Background(), "inbox_overview", json.RawMessage(`{}`),
		f.binding(strconv.FormatInt(root, 10)))
	require.NoError(t, err)
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	var out struct {
		OpenFolderID *int64 `json:"open_folder_id"`
		Folders      []struct {
			ID    int64  `json:"id"`
			Kind  string `json:"kind"`
			Title string `json:"title"`
		} `json:"folders"`
		Cards []map[string]any `json:"cards"`
		More  int              `json:"more"`
	}
	require.NoError(t, json.Unmarshal(raw, &out))
	require.NotNil(t, out.OpenFolderID)
	assert.Equal(t, root, *out.OpenFolderID)
	require.NotEmpty(t, out.Folders)
	var ours []map[string]any
	for _, c := range out.Cards {
		assert.NotContains(t, c, "body", "titles only")
		if c["automation_id"] == 1.0 {
			ours = append(ours, c)
		}
	}
	require.Len(t, ours, 2)
	assert.Equal(t, "Card of 1", ours[0]["title"])
	assert.Equal(t, "artifact", ours[0]["kind"])
	assert.Equal(t, "Standup digest", ours[0]["automation"])
	assert.EqualValues(t, root, ours[0]["folder_id"])
	groups := []any{ours[0]["group"], ours[1]["group"]}
	assert.ElementsMatch(t, []any{"today", "earlier"}, groups)
	assert.Zero(t, out.More)
}

// A context id that is not a folder id is not reported as one; the read
// still answers.
func TestInboxOverview_ContextIDNotAFolder(t *testing.T) {
	f := newFixture(t)
	out, err := f.call(t, "inbox_overview", `{}`)
	require.NoError(t, err)
	assert.NotContains(t, out, "open_folder_id")
	assert.Equal(t, []any{}, out["cards"])
}

func TestReadTools_SurfaceAndMarks(t *testing.T) {
	ts := ReadTools(Deps{})
	var names []string
	for _, tl := range ts {
		names = append(names, tl.Name)
		assert.Equal(t, []string{tools.SurfaceInboxTuning}, tl.Surfaces, tl.Name)
		assert.Equal(t, tools.AccessRead, tl.Access, tl.Name)
	}
	assert.Equal(t, []string{"inbox_overview", "inbox_presses"}, names)
	assert.True(t, ts[0].CompanyData, "card titles come from synced source text (READ-01)")
	assert.Nil(t, tools.UndecidedReadTools(ts))
}

// outputAt writes one Inbox card of automation a created createdAgo before
// testNow and last written writtenAgo before it; stamps sets press columns
// (read_at, done_at, dismissed_at) to their own times ago.
func (f *fixture) outputAt(t *testing.T, a int64, title string, createdAgo, writtenAgo time.Duration, stamps map[string]time.Duration) {
	t.Helper()
	at := func(ago time.Duration) string { return testNow.Add(-ago).UTC().Format(time.RFC3339) }
	res, err := f.d.Exec(`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, created_at, written_at, changed_at)
		VALUES (?, ?, 'inbox', ?, 'body', ?, ?, ?)`, a, a, title, at(createdAgo), at(writtenAgo), at(writtenAgo))
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	for column, ago := range stamps {
		f.exec(t, `UPDATE automation_outputs SET `+column+` = ? WHERE id = ?`, at(ago), id)
	}
}

// Each count reads its own time: a card written 20 days ago and dismissed
// today counts its dismissal, not its write; a card opened 20 days ago and
// rewritten today counts its write, not its opening (and is not "never
// opened", since it was read).
func TestInboxPresses_EachPressByItsOwnTime(t *testing.T) {
	f := newFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	f.outputAt(t, 1, "old, dismissed today", 20*day, 20*day, map[string]time.Duration{"dismissed_at": time.Hour})
	f.outputAt(t, 1, "opened long ago, rewritten today", 20*day, time.Hour, map[string]time.Duration{"read_at": 20 * day})
	f.outputAt(t, 1, "old and untouched", 20*day, 20*day, map[string]time.Duration{"done_at": 19 * day})

	out, err := f.call(t, "inbox_presses", `{}`)
	require.NoError(t, err)
	rows := pressRows(t, out)
	require.Len(t, rows, 1)
	assert.Equal(t, map[string]any{"automation_id": 1.0, "name": "Standup digest", "slug": "standup", "builtin_id": "",
		"enabled": true, "removed": false, "written": 1.0, "opened": 0.0, "done": 0.0, "dismissed": 1.0,
		"never_opened": 0.0}, rows[0])
}

// A recipe-written title is cut on a rune boundary before it reaches the
// chat.
func TestInboxOverview_ClipsLongTitles(t *testing.T) {
	f := newFixture(t)
	f.automation(t, 1, "standup", "Standup digest")
	// One ASCII byte first: byte 512 falls inside an "é", so a raw byte cut
	// would leave half a rune.
	long := "a" + strings.Repeat("é", 400) // 801 bytes
	f.outputAt(t, 1, long, time.Hour, time.Hour, nil)

	out, err := f.call(t, "inbox_overview", `{}`)
	require.NoError(t, err)
	cards, ok := out["cards"].([]any)
	require.True(t, ok)
	var title string
	for _, c := range cards {
		if m := c.(map[string]any); m["automation_id"] == 1.0 {
			title = m["title"].(string)
		}
	}
	assert.Equal(t, "a"+strings.Repeat("é", 255), title, "cut back to the last whole rune: 511 bytes")
	assert.True(t, utf8.ValidString(title))
}

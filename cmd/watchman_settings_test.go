package cmd

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// settingsCLI runs a `watchman` verb with its flags reset before and after
// (cobra keeps a flag's value and Changed between runs of one process).
func settingsCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	reset := func() {
		for _, path := range [][]string{{"watchman", "settings", "get"}, {"watchman", "settings", "set"}, {"watchman", "merged"}} {
			c, _, err := rootCmd.Find(path)
			require.NoError(t, err)
			c.Flags().VisitAll(func(f *pflag.Flag) {
				if list, ok := f.Value.(pflag.SliceValue); ok {
					require.NoError(t, list.Replace(nil))
				} else {
					require.NoError(t, f.Value.Set(f.DefValue))
				}
				f.Changed = false
			})
		}
	}
	reset()
	t.Cleanup(reset)
	return runWatchman(t, args...)
}

// storedSetup is workbench wb's stored auto_merge ("" = no row) and goal.
func storedSetup(t *testing.T, d *db.DB, wb int64) (autoMerge, goal string) {
	t.Helper()
	require.NoError(t, d.QueryRow(`SELECT COALESCE((SELECT value FROM watchman_project_settings
		WHERE workbench_id = ? AND key = 'auto_merge'), '')`, wb).Scan(&autoMerge))
	goal, err := d.WatchmanInstruction("workbench", wb)
	require.NoError(t, err)
	return autoMerge, goal
}

func TestWatchmanSettings_JSONKeysPinned(t *testing.T) {
	wb := strconv.FormatInt(agentsFixture(t), 10)
	out, err := settingsCLI(t, "settings", "get", "--workbench", wb, "--json")
	require.NoError(t, err, out)
	assert.Equal(t, []string{"armed", "auto_merge", "checkin_every", "last_saved", "learning_line", "parallel_sessions", "pre_fill", "review_pre_fill", "reviews", "sources", "workbench_id"}, jsonKeys(t, out))
	assert.JSONEq(t, `{"workbench_id":`+wb+`,"auto_merge":"all","checkin_every":"30m","parallel_sessions":"3",
		"sources":{"auto_merge":"default","review_design":"default","review_spec":"default","review_plan":"default","checkin_every":"default","parallel_sessions":"default"},
		"last_saved":{"auto_merge":"","review_design":"","review_spec":"","review_plan":""},
		"armed":false,"learning_line":"Not learning on this project yet","pre_fill":{"auto_merge":"umbrella",
		"hint":"Skip it and the first hand-over asks. Anything else — tell it in the chat below."},
		"reviews":{"design":"watchman","spec":"watchman","plan":"watchman"},
		"review_pre_fill":{"design":"me","spec":"me","plan":"me","hint":"All three are yours until you change them."}}`, out)

	_, err = settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "auto_merge", "--value", "off", "--set", "review_plan=me")
	require.NoError(t, err)
	out, err = settingsCLI(t, "settings", "get", "--workbench", wb, "--json")
	require.NoError(t, err, out)
	var got struct {
		AutoMerge     string            `json:"auto_merge"`
		CheckinEvery  string            `json:"checkin_every"`
		Sources       map[string]string `json:"sources"`
		LastSaved     map[string]string `json:"last_saved"`
		Reviews       map[string]string `json:"reviews"`
		ReviewPreFill map[string]string `json:"review_pre_fill"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "off", got.AutoMerge)
	assert.Equal(t, "30m", got.CheckinEvery)
	assert.Equal(t, map[string]string{"auto_merge": "project", "review_design": "default", "review_spec": "default", "review_plan": "project", "checkin_every": "default", "parallel_sessions": "default"}, got.Sources)
	assert.Equal(t, map[string]string{"auto_merge": "off", "review_design": "", "review_spec": "", "review_plan": "me"}, got.LastSaved)
	assert.Equal(t, map[string]string{"design": "watchman", "spec": "watchman", "plan": "me"}, got.Reviews)
	assert.Equal(t, map[string]string{"design": "me", "spec": "me", "plan": "me", "hint": "All three are yours until you change them."}, got.ReviewPreFill)

	_, err = settingsCLI(t, "settings", "get", "--workbench", "999", "--json")
	assert.EqualError(t, err, "there is no workbench 999")
}

func TestWatchmanSettingsSet_SavesAndPrintsPrevious(t *testing.T) {
	id := agentsFixture(t)
	wb := strconv.FormatInt(id, 10)
	var path string
	d := openAgentsTestMain(t, &path)

	out, err := settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "auto_merge", "--value", "umbrella", "--goal", "Ship billing")
	require.NoError(t, err)
	assert.Equal(t, "Watchman settings of workbench "+wb+" saved.\nauto_merge was not set\ngoal was not set\n", out)
	merge, goal := storedSetup(t, d, id)
	assert.Equal(t, "umbrella", merge)
	assert.Equal(t, "Ship billing", goal)

	// No --goal leaves the goal; --inherit deletes the row.
	out, err = settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "auto_merge", "--inherit")
	require.NoError(t, err)
	assert.Equal(t, "Watchman settings of workbench "+wb+" saved.\nauto_merge was \"umbrella\"\n", out)
	merge, goal = storedSetup(t, d, id)
	assert.Empty(t, merge)
	assert.Equal(t, "Ship billing", goal)

	// An empty --goal clears it and touches no setting.
	out, err = settingsCLI(t, "settings", "set", "--workbench", wb, "--goal", "")
	require.NoError(t, err)
	assert.Equal(t, "Watchman settings of workbench "+wb+" saved.\ngoal was \"Ship billing\"\n", out)
	_, goal = storedSetup(t, d, id)
	assert.Empty(t, goal)
}

func TestWatchmanSettingsSet_CheckinEvery(t *testing.T) {
	id := agentsFixture(t)
	wb := strconv.FormatInt(id, 10)
	_, err := settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "checkin_every", "--value", "1h")
	require.NoError(t, err)
	out, err := settingsCLI(t, "settings", "get", "--workbench", wb, "--json")
	require.NoError(t, err, out)
	var got struct {
		CheckinEvery string            `json:"checkin_every"`
		Sources      map[string]string `json:"sources"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, "1h", got.CheckinEvery)
	assert.Equal(t, "project", got.Sources["checkin_every"])
	_, err = settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "checkin_every", "--value", "5h")
	require.Error(t, err)
}

// How many sessions run at once per goal: 1 to 6, 3 until the project saves
// its own; anything else is refused and stores nothing.
func TestWatchmanSettings_ParallelSessions(t *testing.T) {
	id := agentsFixture(t)
	wb := strconv.FormatInt(id, 10)
	get := func() (value, source string) {
		t.Helper()
		out, err := settingsCLI(t, "settings", "get", "--workbench", wb, "--json")
		require.NoError(t, err, out)
		var got struct {
			ParallelSessions string            `json:"parallel_sessions"`
			Sources          map[string]string `json:"sources"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &got))
		return got.ParallelSessions, got.Sources["parallel_sessions"]
	}
	value, source := get()
	assert.Equal(t, []string{"3", "default"}, []string{value, source})
	for _, v := range []string{"1", "2", "3", "4", "5", "6"} {
		_, err := settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "parallel_sessions", "--value", v)
		require.NoError(t, err, v)
		value, source = get()
		assert.Equal(t, []string{v, "project"}, []string{value, source})
	}
	for _, v := range []string{"0", "7", "x"} {
		_, err := settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "parallel_sessions", "--value", v)
		require.Error(t, err, v)
		value, _ = get()
		assert.Equal(t, "6", value, "%q is not stored", v)
	}
	out, err := settingsCLI(t, "settings", "get", "--workbench", wb)
	require.NoError(t, err)
	assert.Contains(t, out, "parallel_sessions: 6 (project)\n")
	set, _, err := watchmanCmd.Find([]string{"settings", "set"})
	require.NoError(t, err)
	assert.Contains(t, set.Flags().Lookup("value").Usage, "parallel_sessions: 1 to 6")
}

func TestWatchmanSettingsSet_RefusesBadInput(t *testing.T) {
	id := agentsFixture(t)
	wb := strconv.FormatInt(id, 10)
	for _, args := range [][]string{
		{"--workbench", wb},
		{"--workbench", wb, "--key", "auto_merge"},
		{"--workbench", wb, "--key", "auto_merge", "--value", ""},
		{"--workbench", wb, "--key", "auto_merge", "--value", "off", "--inherit"},
		{"--workbench", wb, "--value", "off", "--goal", "Ship billing"},
		{"--workbench", wb, "--value", "", "--goal", "Ship billing"},
		{"--workbench", wb, "--inherit", "--goal", "Ship billing"},
		{"--workbench", wb, "--key", "auto_merge", "--value", "sometimes", "--goal", "Ship billing"},
		{"--workbench", wb, "--key", "nope", "--inherit", "--goal", "Ship billing"},
		{"--workbench", wb, "--if-unset"},
		{"--workbench", wb, "--if-unset", "--goal", "Ship billing"},
		{"--workbench", wb, "--if-unset", "--key", "auto_merge", "--inherit"},
		{"--workbench", wb, "--if-unset", "--key", "auto_merge", "--value", "off", "--goal", "Ship billing"},
		{"--workbench", wb, "--if-unset", "--key", "auto_merge", "--value", "sometimes"},
		{"--workbench", wb, "--if-unset", "--key", "nope", "--value", "off"},
	} {
		_, err := settingsCLI(t, append([]string{"settings", "set"}, args...)...)
		require.Error(t, err, args)
	}
	for _, args := range [][]string{{"--key", "auto_merge", "--value", "off"}, {"--key", "auto_merge", "--value", "off", "--if-unset"}, {"--key", "auto_merge", "--inherit"}, {"--goal", "x"}} {
		_, err := settingsCLI(t, append([]string{"settings", "set", "--workbench", "999"}, args...)...)
		assert.EqualError(t, err, "there is no workbench 999", args)
	}
	var path string
	merge, goal := storedSetup(t, openAgentsTestMain(t, &path), id)
	assert.Empty(t, merge)
	assert.Empty(t, goal)
}

// An empty --value (an unset shell variable) is a given flag, not an absent
// one: with --inherit it must not reset the project to the loosest value.
func TestWatchmanSettingsSet_EmptyValueNeverInherits(t *testing.T) {
	id := agentsFixture(t)
	wb := strconv.FormatInt(id, 10)
	_, err := settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "auto_merge", "--value", "off")
	require.NoError(t, err)
	_, err = settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "auto_merge", "--value", "", "--inherit")
	require.ErrorContains(t, err, "exactly one of --value V or --inherit")
	_, err = settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "auto_merge", "--value", "")
	require.ErrorContains(t, err, "--value is empty; use --inherit")
	var path string
	merge, _ := storedSetup(t, openAgentsTestMain(t, &path), id)
	assert.Equal(t, "off", merge)
}

// The hand-over sheet's first choice of who merges: one made meanwhile wins.
func TestWatchmanSettingsSet_IfUnset(t *testing.T) {
	id := agentsFixture(t)
	wb := strconv.FormatInt(id, 10)
	var path string
	d := openAgentsTestMain(t, &path)
	ifUnset := []string{"settings", "set", "--workbench", wb, "--key", "auto_merge", "--if-unset", "--value"}

	out, err := settingsCLI(t, append(ifUnset, "off")...)
	require.NoError(t, err)
	assert.Equal(t, "Watchman settings of workbench "+wb+" saved.\nauto_merge was not set\n", out)
	merge, _ := storedSetup(t, d, id)
	assert.Equal(t, "off", merge)

	out, err = settingsCLI(t, append(ifUnset, "all")...)
	require.NoError(t, err)
	assert.Equal(t, "Nothing saved: auto_merge of workbench "+wb+" is already set and stays \"off\".\n", out)
	merge, _ = storedSetup(t, d, id)
	assert.Equal(t, "off", merge)

	// Back to the default: unset again.
	_, err = settingsCLI(t, "settings", "set", "--workbench", wb, "--key", "auto_merge", "--inherit")
	require.NoError(t, err)
	_, err = settingsCLI(t, append(ifUnset, "umbrella")...)
	require.NoError(t, err)
	merge, _ = storedSetup(t, d, id)
	assert.Equal(t, "umbrella", merge)

	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			_, err := d.Exec(`DELETE FROM watchman_project_settings`)
			require.NoError(t, err)
			t.Setenv(marker, "1")
			_, err = settingsCLI(t, append(ifUnset, "all")...)
			require.ErrorContains(t, err, marker)
			merge, _ := storedSetup(t, d, id)
			assert.Empty(t, merge)
		})
	}
}

// storedReviews is workbench wb's stored review choices by key.
func storedReviews(t *testing.T, d *db.DB, wb int64) map[string]string {
	t.Helper()
	rows, err := d.Query(`SELECT key, value FROM watchman_project_settings WHERE workbench_id = ? AND key LIKE 'review_%'`, wb)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		require.NoError(t, rows.Scan(&key, &value))
		out[key] = value
	}
	require.NoError(t, rows.Err())
	return out
}

// A target's sheet stores what is missing and is told what it did not write.
func TestWatchmanSettingsSet_IfUnsetPerKey(t *testing.T) {
	id := agentsFixture(t)
	wb := strconv.FormatInt(id, 10)
	var path string
	d := openAgentsTestMain(t, &path)
	set := func(args ...string) (string, error) {
		t.Helper()
		return settingsCLI(t, append([]string{"settings", "set", "--workbench", wb}, args...)...)
	}
	_, err := set("--set", "review_spec=watchman")
	require.NoError(t, err)

	out, err := set("--set", "review_design=me", "--set", "review_spec=me", "--if-unset")
	require.NoError(t, err)
	assert.Equal(t, "Watchman settings of workbench "+wb+" saved.\nreview_design was not set\n"+
		"Not saved: review_spec of workbench "+wb+" is already set and stays \"watchman\".\n", out)
	assert.Equal(t, map[string]string{"review_design": "me", "review_spec": "watchman"}, storedReviews(t, d, id))

	out, err = set("--set", "review_spec=me", "--set", "review_plan=me", "--key", "auto_merge", "--value", "umbrella", "--if-unset", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"stored":["auto_merge","review_plan"],"kept":{"review_spec":"watchman"}}`, out)
	out, err = set("--set", "review_spec=watchman", "--if-unset", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"stored":[],"kept":{"review_spec":"watchman"}}`, out, "kept even when it is the same value")
	out, err = set("--set", "review_spec=me", "--goal", "Ship billing", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"stored":["review_spec","goal"]}`, out)

	want := map[string]string{"review_design": "me", "review_spec": "me", "review_plan": "me"}
	require.Equal(t, want, storedReviews(t, d, id))
	for _, args := range [][]string{
		{"--set", "review_spec"},
		{"--set", "=me"},
		{"--set", "review_spec="},
		{"--set", "review_spec=watchman", "--set", "review_spec=watchman"},
		{"--set", "review_spec=watchman", "--key", "review_spec", "--value", "watchman"},
		{"--set", "review_spec=watchman", "--key", "review_spec", "--inherit"},
		{"--set", "review_spec=sometimes"},
		{"--set", "nope=me"},
		{"--set", "nope=me", "--if-unset"},
		{"--set", "review_design=watchman", "--if-unset", "--goal", "Ship reports"},
		{"--set", "review_design=watchman", "--if-unset", "--key", "auto_merge", "--inherit"},
	} {
		_, err := set(append([]string{"--set", "review_plan=watchman"}, args...)...)
		require.Error(t, err, args)
		assert.Equal(t, want, storedReviews(t, d, id), args)
	}
	merge, goal := storedSetup(t, d, id)
	assert.Equal(t, "umbrella", merge)
	assert.Equal(t, "Ship billing", goal)
}

func TestWatchmanSettingsSet_RefusedUnderAgent(t *testing.T) {
	id := agentsFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			_, err := settingsCLI(t, "settings", "set", "--workbench", strconv.FormatInt(id, 10),
				"--key", "auto_merge", "--value", "off", "--set", "review_spec=watchman", "--goal", "Ship billing")
			require.ErrorContains(t, err, marker)
			merge, goal := storedSetup(t, d, id)
			assert.Empty(t, merge)
			assert.Empty(t, goal)
			assert.Empty(t, storedReviews(t, d, id))
		})
	}
}

func TestWatchmanSettingsSet_MergeAndGoalOneTx(t *testing.T) {
	id := agentsFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	_, err := d.Exec(`CREATE TRIGGER goal_fails BEFORE INSERT ON watchman_instructions BEGIN SELECT RAISE(ABORT, 'goal write failed'); END`)
	require.NoError(t, err)
	_, err = settingsCLI(t, "settings", "set", "--workbench", strconv.FormatInt(id, 10),
		"--key", "auto_merge", "--value", "off", "--goal", "Ship billing")
	require.ErrorContains(t, err, "goal write failed")
	merge, goal := storedSetup(t, d, id)
	assert.Empty(t, merge, "the merge choice is rolled back with the goal")
	assert.Empty(t, goal)
}

// ownerMergeItem queues a merge item of wb, its session handed to Watchman; a
// card (JSON) marks it as waiting for the owner.
func ownerMergeItem(t *testing.T, d *db.DB, wb int64, card string) (id int64) {
	t.Helper()
	require.NoError(t, d.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: 5, ArmedAt: time.Now(), ArmedBy: "cli"}))
	require.NoError(t, d.WithTx(func(tx *sql.Tx) (err error) {
		id, _, err = db.QueueWatchmanMergeTx(tx, db.WatchmanItem{WorkbenchID: wb, SessionID: 5, RefKind: "round", RefID: 7,
			Question: "feature/billing", CreatedAt: time.Now()})
		return err
	}))
	if card != "" {
		_, err := d.Exec(`UPDATE watchman_items SET owner_merge_since = '2026-12-01T10:00:00Z', owner_merge_card = ? WHERE id = ?`, card, id)
		require.NoError(t, err)
	}
	return id
}

const (
	taskMergeCard = `{"pr":0,"base":"feature/billing","branch":"wt/7-invoices","title":"Invoices"}`
	// failedTaskMergeCard: the check after "I merged it" found nothing.
	failedTaskMergeCard = `{"pr":0,"base":"feature/billing","branch":"wt/7-invoices","title":"Invoices","not_landed_at":"2026-12-01T11:00:00Z"}`
)

func ownerMergeAsk(t *testing.T, d *db.DB, item int64) string {
	t.Helper()
	var ask string
	require.NoError(t, d.QueryRow(`SELECT COALESCE(owner_merge_ask, '') FROM watchman_items WHERE id = ?`, item).Scan(&ask))
	return ask
}

func TestWatchmanMerged_RefusedUnderAgent(t *testing.T) {
	wb := agentsFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	item := ownerMergeItem(t, d, wb, failedTaskMergeCard)
	for _, marker := range agentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			for _, args := range [][]string{{}, {"--anyway"}} {
				_, err := settingsCLI(t, append([]string{"merged", "--item", strconv.FormatInt(item, 10)}, args...)...)
				require.ErrorContains(t, err, marker)
			}
			assert.Empty(t, ownerMergeAsk(t, d, item))
		})
	}
}

func TestWatchmanMerged_RefusedWithoutMarker(t *testing.T) {
	wb := agentsFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	item := ownerMergeItem(t, d, wb, "")
	_, err := settingsCLI(t, "merged", "--item", strconv.FormatInt(item, 10))
	require.ErrorContains(t, err, "isn't waiting for you")
	assert.Empty(t, ownerMergeAsk(t, d, item))
}

func TestWatchmanMerged_RefusedOnWorkTakenBack(t *testing.T) {
	wb := agentsFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	item := ownerMergeItem(t, d, wb, failedTaskMergeCard)
	_, err := d.Exec(`DELETE FROM watchman_arming`)
	require.NoError(t, err)
	for _, args := range [][]string{{}, {"--anyway"}} {
		_, err := settingsCLI(t, append([]string{"merged", "--item", strconv.FormatInt(item, 10)}, args...)...)
		require.ErrorContains(t, err, "this work is no longer handed to Watchman")
	}
	assert.Empty(t, ownerMergeAsk(t, d, item))
}

func TestWatchmanMerged_WritesCheck(t *testing.T) {
	wb := agentsFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	item := ownerMergeItem(t, d, wb, taskMergeCard)
	_, err := settingsCLI(t, "merged", "--item", strconv.FormatInt(item, 10))
	require.NoError(t, err)
	assert.Equal(t, "check", ownerMergeAsk(t, d, item))
}

func TestWatchmanMerged_AnywayWritesSettle(t *testing.T) {
	wb := agentsFixture(t)
	var path string
	d := openAgentsTestMain(t, &path)
	item := ownerMergeItem(t, d, wb, taskMergeCard)
	_, err := settingsCLI(t, "merged", "--item", strconv.FormatInt(item, 10), "--anyway")
	require.Error(t, err, "no check has failed yet")
	assert.Empty(t, ownerMergeAsk(t, d, item))

	_, err = d.Exec(`UPDATE watchman_items SET owner_merge_card = ? WHERE id = ?`, failedTaskMergeCard, item)
	require.NoError(t, err)
	_, err = settingsCLI(t, "merged", "--item", strconv.FormatInt(item, 10), "--anyway")
	require.NoError(t, err)
	assert.Equal(t, "settle", ownerMergeAsk(t, d, item))
}

// The --value help names every key's values, checkin_every's too (#3048 T7).
func TestWatchmanSettingsSet_ValueHelpNamesCheckinEvery(t *testing.T) {
	set, _, err := watchmanCmd.Find([]string{"settings", "set"})
	require.NoError(t, err)
	usage := set.Flags().Lookup("value").Usage
	assert.Contains(t, usage, "checkin_every: off, 6h, 4h, 3h, 2h, 1h, 30m or 15m")
}

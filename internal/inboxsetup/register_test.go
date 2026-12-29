package inboxsetup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/tower"
	"watchtower/internal/tower/api"
)

var (
	theApp = tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return nil }}
	// notTheApp are the callers the save refuses, with the code they get.
	notTheApp = map[string]struct {
		origin tower.Origin
		code   api.RefusalCode
	}{
		"the iPhone":         {tower.Origin{Transport: "hub", Device: "phone", Grants: []string{"permissions", "typing", "chat"}}, api.CodeUnsupported},
		"an agent's process": {tower.Origin{Transport: "socket", Desktop: func(context.Context) error { return errors.New("not the Desktop") }}, api.CodeNotPermitted},
		"no signature check": {tower.Origin{Transport: "socket"}, api.CodeNotPermitted},
		"an unknown caller":  {tower.Origin{}, api.CodeNotPermitted},
	}
)

func (w *world) tower() *tower.Tower {
	r := &tower.Registry{}
	Register(r)
	return tower.New(w.d, tower.Options{Registry: r, Now: func() time.Time { return now }})
}

func (w *world) call(o tower.Origin, command string, params any) api.Response {
	w.t.Helper()
	return w.tower().Call(context.Background(), api.Request{V: api.EnvelopeVersion, ID: "1", Command: command, Params: mustJSON(w.t, params)}, o)
}

func (w *world) get() api.InboxSetupGetResponse {
	w.t.Helper()
	resp := w.call(theApp, "inbox.setup.get", api.InboxSetupGetRequest{})
	require.Equal(w.t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	var out api.InboxSetupGetResponse
	require.NoError(w.t, json.Unmarshal(resp.Result, &out))
	return out
}

func saveRequest(id, state string, revision int64, rules ...api.InboxRule) api.InboxSetupSaveRequest {
	return api.InboxSetupSaveRequest{WriteParams: api.WriteParams{RequestID: id}, State: state, Words: "words of " + id, Revision: revision, Rules: rules}
}

func (w *world) saved(req api.InboxSetupSaveRequest) int64 {
	w.t.Helper()
	resp := w.call(theApp, "inbox.setup.save", req)
	require.Equal(w.t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	var out api.InboxSetupSaveResponse
	require.NoError(w.t, json.Unmarshal(resp.Result, &out))
	return out.Revision
}

func (w *world) refused(o tower.Origin, req api.InboxSetupSaveRequest, code api.RefusalCode, sentence string) {
	w.t.Helper()
	before := w.dump()
	resp := w.call(o, "inbox.setup.save", req)
	require.NotNil(w.t, resp.Refusal)
	assert.Equal(w.t, code, resp.Refusal.Code)
	assert.Equal(w.t, sentence, resp.Refusal.Sentence)
	assert.Equal(w.t, before, w.dump(), "nothing is written")
}

// dump is every row a save may write.
func (w *world) dump() string {
	w.t.Helper()
	var out string
	require.NoError(w.t, w.d.QueryRow(`SELECT
		(SELECT group_concat(quote(state) || quote(words) || revision || updated_at) FROM inbox_setup) || '|' ||
		COALESCE((SELECT group_concat(rule_key || action || senders || channels || projects || kinds || label || origin || position || created_at) FROM inbox_rules), '') || '|' ||
		COALESCE((SELECT group_concat(id || rule_action || rule_key || updated_at) FROM inbox_items), '') || '|' ||
		(SELECT COUNT(*) FROM tower_requests)`).Scan(&out))
	return out
}

func fold(key string, senders ...string) api.InboxRule {
	return api.InboxRule{Key: key, Action: "fold", Origin: "words", Label: "Fold " + key, Senders: senders}
}

// item stores an open mention by user and returns its id.
func (w *world) item(user string) int64 {
	w.t.Helper()
	w.n++
	id, err := w.d.CreateInboxItem(db.InboxItem{ChannelID: release, MessageTS: fmt.Sprintf("%d.0", w.n), SenderUserID: user, TriggerType: "mention", ItemClass: "actionable", Status: "pending", Priority: "medium"})
	require.NoError(w.t, err)
	return id
}

func (w *world) action(id int64) string {
	w.t.Helper()
	var a string
	require.NoError(w.t, w.d.QueryRow(`SELECT rule_action FROM inbox_items WHERE id = ?`, id).Scan(&a))
	return a
}

func TestSetupGet_NoData(t *testing.T) {
	w := newWorld(t)
	got := w.get()
	assert.False(t, got.HasData)
	assert.Equal(t, "new", got.State)
	assert.Equal(t, []api.InboxGuess{}, got.Guesses)
	assert.Equal(t, []api.InboxRule{}, got.Rules)
}

func TestSetupGet_ShowsTheSetup(t *testing.T) {
	w := newWorld(t)
	times(5, func(i int) { w.exchange(dmA, alice, day(i+1)) })
	w.item(alice)
	w.item(bob)
	got := w.get()
	assert.True(t, got.HasData)
	assert.Equal(t, 2, got.Waiting)
	require.Len(t, got.Guesses, 1)

	rev := w.saved(saveRequest("r1", "rules", got.Revision, fold("", bob), got.Guesses[0].Rule))
	got = w.get()
	assert.Equal(t, rev, got.Revision)
	assert.Equal(t, "rules", got.State)
	assert.Equal(t, "words of r1", got.Words)
	assert.Equal(t, 1, got.Waiting, "a folded item does not wait")
	assert.Empty(t, got.Guesses, "a rule names the person now")
	require.Len(t, got.Rules, 2)
	assert.NotEmpty(t, got.Rules[0].Key)
	assert.Equal(t, []string{alice}, got.Rules[1].Senders)
	assert.Equal(t, "guess", got.Rules[1].Origin)
}

func TestSetupGet_RefusesHub(t *testing.T) {
	w := newWorld(t)
	resp := w.call(notTheApp["the iPhone"].origin, "inbox.setup.get", api.InboxSetupGetRequest{})
	require.NotNil(t, resp.Refusal)
	assert.Equal(t, api.CodeUnsupported, resp.Refusal.Code)
	assert.Equal(t, api.StatusOK, w.call(tower.Origin{Transport: "socket"}, "inbox.setup.get", api.InboxSetupGetRequest{}).Status, "reading is open on the Mac")
}

// TestSetupSave_OnlyTheMacApp (P3d).
func TestSetupSave_OnlyTheMacApp(t *testing.T) {
	for name, c := range notTheApp {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.item(alice)
			sentence := sentenceNotDesktop
			if c.code == api.CodeUnsupported {
				sentence = sentenceOnMac
			}
			w.refused(c.origin, saveRequest("r1", "rules", 0, fold("a", alice)), c.code, sentence)
			w.refused(c.origin, saveRequest("r2", "skipped", 0), c.code, sentence)
		})
	}
	w := newWorld(t)
	id := w.item(alice)
	assert.Equal(t, int64(1), w.saved(saveRequest("r1", "rules", 0, fold("a", alice))))
	assert.Equal(t, "fold", w.action(id))
}

// TestSetupSave_RetryIsOneSave: the answer was lost and the app sends the
// same request again. It gets the first save's revision, not a refusal.
func TestSetupSave_RetryIsOneSave(t *testing.T) {
	w := newWorld(t)
	req := saveRequest("r1", "rules", 0, fold("", alice))
	require.Equal(t, int64(1), w.saved(req))
	before := w.dump()
	assert.Equal(t, int64(1), w.saved(req))
	assert.Equal(t, before, w.dump())
}

// Two deliveries of one save overlap: the second is past the ledger's first
// look when the first commits. It answers the first one's revision, not
// "changed".
func TestSetupSave_OverlappingRetryIsOneSave(t *testing.T) {
	w := newWorld(t)
	req := saveRequest("r1", "rules", 0, fold("", alice))
	overlapped := theApp
	overlapped.Desktop = func(context.Context) error { // runs between the two looks
		require.Equal(t, int64(1), w.saved(req))
		return nil
	}
	resp := w.call(overlapped, "inbox.setup.save", req)
	require.Equal(t, api.StatusOK, resp.Status, "%+v", resp.Refusal)
	assert.JSONEq(t, `{"revision":1}`, string(resp.Result))
	assert.Equal(t, int64(1), w.get().Revision)
}

// TestSetupSave_Refuses21 (P30).
func TestSetupSave_Refuses21(t *testing.T) {
	w := newWorld(t)
	rules := make([]api.InboxRule, 22)
	for i := range rules {
		rules[i] = fold(fmt.Sprintf("r%d", i), alice)
	}
	w.refused(theApp, saveRequest("a", "rules", 0, rules[:21]...), api.CodeUnsupported, "Up to 20 rules. Remove 1 to go on")
	w.refused(theApp, saveRequest("b", "rules", 0, rules...), api.CodeUnsupported, "Up to 20 rules. Remove 2 to go on")
	assert.Equal(t, int64(1), w.saved(saveRequest("c", "rules", 0, rules[:20]...)))
}

// TestSetupSave_StaleRevision (P3).
func TestSetupSave_StaleRevision(t *testing.T) {
	w := newWorld(t)
	w.saved(saveRequest("first", "rules", 0, fold("a", alice)))
	w.refused(theApp, saveRequest("second", "rules", 0, fold("b", bob)), api.CodeChanged, "The rules changed meanwhile. Look again.")
	w.refused(theApp, saveRequest("third", "skipped", 0), api.CodeChanged, "The rules changed meanwhile. Look again.")
	assert.Equal(t, "words of first", w.get().Words)
}

func TestSetupSave_RefusesWhatIsNotASetup(t *testing.T) {
	w := newWorld(t)
	w.refused(theApp, saveRequest("a", "new", 0), api.CodeUnsupported, sentenceState)
	w.refused(theApp, saveRequest("b", "rules", 0, fold("empty")), api.CodeUnsupported, sentenceEmptyRule)
	bad := func(change func(*api.InboxRule)) api.InboxRule {
		r := fold("x", alice)
		change(&r)
		return r
	}
	for name, rules := range map[string][]api.InboxRule{
		"kind":   {bad(func(r *api.InboxRule) { r.Kinds = []string{"phone"} })},
		"value":  {bad(func(r *api.InboxRule) { r.Senders = []string{""} })},
		"action": {bad(func(r *api.InboxRule) { r.Action = "hide" })},
		"origin": {bad(func(r *api.InboxRule) { r.Origin = "model" })},
		"twice":  {fold("x", alice), fold("x", bob)},
	} {
		w.refused(theApp, saveRequest(name, "rules", 0, rules...), api.CodeUnsupported, sentenceBadRule)
	}
}

// TestSetupSave_NoRulesUnfoldsAndStaysSetUp: the last rule is removed.
func TestSetupSave_NoRulesUnfoldsAndStaysSetUp(t *testing.T) {
	w := newWorld(t)
	id := w.item(alice)
	w.saved(saveRequest("r1", "rules", 0, fold("a", alice)))
	require.Equal(t, "fold", w.action(id))
	w.saved(saveRequest("r2", "rules", 1))
	assert.Equal(t, "", w.action(id))
	got := w.get()
	assert.Equal(t, "rules", got.State)
	assert.Empty(t, got.Rules)
}

func TestSetupSave_SkippedTouchesNoRules(t *testing.T) {
	w := newWorld(t)
	id := w.item(alice)
	w.saved(saveRequest("r1", "rules", 0, fold("a", alice)))
	w.saved(saveRequest("r2", "skipped", 1, fold("b", bob)))
	got := w.get()
	assert.Equal(t, "skipped", got.State)
	assert.Equal(t, int64(2), got.Revision)
	require.Len(t, got.Rules, 1)
	assert.Equal(t, "a", got.Rules[0].Key)
	assert.Equal(t, "fold", w.action(id))
}

// TestSetup_UnreadableRule (P3c): a rule that cannot be read is marked, is
// kept as it is stored by a save that still holds it, and can be removed,
// also when there are two.
func TestSetup_UnreadableRule(t *testing.T) {
	w := newWorld(t)
	w.exec(`INSERT INTO inbox_rules (rule_key, action, senders, kinds, label, origin, position, created_at) VALUES
		('bad1', 'fold', '["1:UA"', '["mention"]', 'Broken one', 'words', 0, '2026-01-01T00:00:00Z'),
		('bad2', 'top', 'null', '[]', 'Broken two', 'guess', 1, '2026-01-01T00:00:00Z')`)
	stored := func(key string) (row string) {
		require.NoError(t, w.d.QueryRow(`SELECT action || senders || channels || projects || kinds || label || origin || created_at FROM inbox_rules WHERE rule_key = ?`, key).Scan(&row))
		return row
	}
	bad1, bad2 := stored("bad1"), stored("bad2")

	got := w.get()
	require.Len(t, got.Rules, 2)
	assert.True(t, got.Rules[0].Unreadable)
	assert.Equal(t, "Broken one", got.Rules[0].Label)

	// The screen sends back what it was shown, with a new rule first.
	tampered := got.Rules[1]
	tampered.Label, tampered.Action = "Changed", "fold"
	rev := w.saved(saveRequest("r1", "rules", 0, fold("new", bob), got.Rules[0], tampered))
	assert.Equal(t, bad1, stored("bad1"))
	assert.Equal(t, bad2, stored("bad2"))
	got = w.get()
	require.Len(t, got.Rules, 3)
	assert.Equal(t, []string{"new", "bad1", "bad2"}, []string{got.Rules[0].Key, got.Rules[1].Key, got.Rules[2].Key})
	assert.False(t, got.Rules[0].Unreadable)

	// Skipping works with them there; then each is removed by itself.
	rev = w.saved(saveRequest("r2", "skipped", rev))
	rev = w.saved(saveRequest("r3", "rules", rev, got.Rules[0], got.Rules[2]))
	assert.Equal(t, bad2, stored("bad2"))
	w.refused(theApp, saveRequest("r4", "rules", rev, got.Rules[0], got.Rules[1]), api.CodeUnsupported, sentenceEmptyRule) // bad1 is gone
	w.saved(saveRequest("r5", "rules", rev, got.Rules[0]))
	assert.Len(t, w.get().Rules, 1)
}

package inboxsetup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/inboxrules"
	"watchtower/internal/tower/api"
)

// now is the tests' clock: a Tuesday noon in a zone that is not UTC, so a
// day is a day on the Mac.
var now = time.Date(2026, 3, 10, 12, 0, 0, 0, time.FixedZone("test", 2*3600))

const (
	me      = "1:UME"
	alice   = "1:UA"
	bob     = "1:UB"
	dmA     = "1:DA"
	dmB     = "1:DB"
	release = "1:C1"
)

// world is a database with one Slack account, its owner, Colleague A and
// Colleague B, their direct messages and #release.
type world struct {
	t *testing.T
	d *db.DB
	n int // makes every message's ts its own
}

// migrated is an empty database with every migration applied, made once: the
// migrations take most of a second, and each case has a database of its own.
var migrated = sync.OnceValue(func() []byte {
	dir, err := os.MkdirTemp("", "inboxsetup")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "w.db")
	d, err := db.Open(path)
	if err != nil {
		panic(err)
	}
	if err := d.Close(); err != nil { // folds the WAL into the file
		panic(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return raw
})

func newWorld(t *testing.T) *world {
	t.Helper()
	path := filepath.Join(t.TempDir(), "w.db")
	require.NoError(t, os.WriteFile(path, migrated(), 0o600))
	d, err := db.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	d.SetMaxOpenConns(1)
	w := &world{t: t, d: d}
	w.exec(`INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (1, 'T1', ?)`, me)
	w.user(me, "Owner")
	w.user(alice, "Colleague A")
	w.user(bob, "Colleague B")
	w.channel(dmA, "dm")
	w.channel(dmB, "dm")
	w.channel(release, "public")
	return w
}

func (w *world) exec(q string, args ...any) {
	w.t.Helper()
	_, err := w.d.Exec(q, args...)
	require.NoError(w.t, err)
}

func (w *world) user(id, name string) {
	w.t.Helper()
	w.exec(`INSERT INTO users (id, name, display_name) VALUES (?, ?, ?)`, id, id, name)
}

func (w *world) channel(id, kind string) {
	w.t.Helper()
	name := map[string]string{release: "release"}[id]
	if name == "" {
		name = strings.ToLower(strings.ReplaceAll(id, ":", "-"))
	}
	w.exec(`INSERT INTO channels (id, name, type, is_member) VALUES (?, ?, ?, 1)`, id, name, kind)
}

// say stores a message and returns its ts.
func (w *world) say(channel, user string, at time.Time, text, thread string) string {
	w.t.Helper()
	w.n++
	ts := fmt.Sprintf("%d.%06d", at.Unix(), w.n)
	var root any
	if thread != "" {
		root = thread
	}
	w.exec(`INSERT INTO messages (channel_id, ts, user_id, text, thread_ts) VALUES (?, ?, ?, ?, ?)`, channel, ts, user, text, root)
	return ts
}

// exchange is one question of user in channel and the owner's answer.
func (w *world) exchange(channel, user string, at time.Time) {
	w.t.Helper()
	w.say(channel, user, at, "question", "")
	w.say(channel, me, at.Add(time.Minute), "answer", "")
}

func (w *world) mention(channel string, at time.Time) {
	w.t.Helper()
	w.say(channel, bob, at, "hey <@UME>", "")
}

func (w *world) jira(key, assignee, category string, updated time.Time) {
	w.t.Helper()
	w.exec(`INSERT OR IGNORE INTO jira_accounts (id, owner_account_id) VALUES (1, 'me-jira')`)
	project, _, _ := strings.Cut(key, "-")
	at := updated.UTC().Format(time.RFC3339)
	w.exec(`INSERT INTO jira_issues (account_id, key, project_key, summary, status, status_category, assignee_account_id, created_at, updated_at, synced_at)
		VALUES (1, ?, ?, 'ticket', 'Open', ?, ?, ?, ?, ?)`, key, project, category, assignee, at, at, at)
}

func (w *world) linear(key, assignee, category string, updated time.Time) {
	w.t.Helper()
	w.exec(`INSERT OR IGNORE INTO linear_accounts (id, owner_user_id) VALUES (1, 'me-linear')`)
	w.exec(`INSERT INTO linear_issues (account_id, id, key, status_category, assignee_id, updated_at) VALUES (1, ?, ?, ?, ?, ?)`,
		key, key, category, assignee, updated.UTC().Format(time.RFC3339))
}

func (w *world) mail(from, name string, at time.Time) {
	w.t.Helper()
	w.exec(`INSERT OR IGNORE INTO google_accounts (id, email, gmail_enabled) VALUES (1, 'owner@example.com', 1)`)
	w.n++
	w.exec(`INSERT INTO gmail_messages (account_id, id, from_email, from_name, to_json, internal_date) VALUES (1, ?, ?, ?, '["Owner@example.com"]', ?)`,
		fmt.Sprintf("m%d", w.n), from, name, at.UTC().Format(time.RFC3339))
}

func (w *world) guesses() []api.InboxGuess {
	w.t.Helper()
	got, err := Guesses(context.Background(), w.d, now)
	require.NoError(w.t, err)
	return got
}

// shown is the guesses as "kind id count".
func (w *world) shown() []string {
	w.t.Helper()
	out := []string{}
	for _, g := range w.guesses() {
		out = append(out, fmt.Sprintf("%s %s %d", g.Kind, g.ID, g.Count))
	}
	return out
}

func day(n int) time.Time { return now.AddDate(0, 0, -n) }

// TestGuesses_Thresholds (P3b): one below each threshold shows nothing, the
// threshold itself does, and nothing older than 14 days counts.
func TestGuesses_Thresholds(t *testing.T) {
	cases := map[string]struct {
		seed func(*world)
		want []string
	}{
		"4 answers":            {func(w *world) { times(4, func(i int) { w.exchange(dmA, alice, day(i+1)) }) }, []string{}},
		"5 answers":            {func(w *world) { times(5, func(i int) { w.exchange(dmA, alice, day(i%2+1).Add(hours(i))) }) }, []string{"person 1:UA 5"}},
		"5 answers in one day": {func(w *world) { times(5, func(i int) { w.exchange(dmA, alice, day(1).Add(-hours(i))) }) }, []string{}},
		"2 mentions":           {func(w *world) { times(2, func(i int) { w.mention(release, day(i+1)) }) }, []string{}},
		"3 mentions": {func(w *world) {
			w.mention(release, day(1))
			w.mention(release, day(1))
			w.mention(release, day(2))
		}, []string{"channel 1:C1 3"}},
		"1 ticket":  {func(w *world) { w.jira("DEMO-1", "me-jira", "todo", day(1)) }, []string{}},
		"2 tickets": {func(w *world) { times(2, func(i int) { w.jira(fmt.Sprintf("DEMO-%d", i), "me-jira", "todo", day(1)) }) }, []string{"project jira:DEMO 2"}},
		"2 in Linear": {func(w *world) {
			times(2, func(i int) { w.linear(fmt.Sprintf("ENG-%d", i), "me-linear", "in_progress", day(1)) })
		}, []string{"project linear:ENG 2"}},
		"one ticket is done": {func(w *world) {
			w.jira("DEMO-1", "me-jira", "todo", day(1))
			w.jira("DEMO-2", "me-jira", "done", day(1))
		}, []string{}},
		"somebody else's tickets": {func(w *world) {
			w.jira("DEMO-1", "me-jira", "todo", day(1))
			w.jira("DEMO-2", "other", "todo", day(1))
			w.jira("DEMO-3", "", "todo", day(1))
		}, []string{}},
		"15 days old": {func(w *world) {
			times(6, func(i int) {
				w.exchange(dmA, alice, day(15+i))
				w.mention(release, day(15+i))
				w.jira(fmt.Sprintf("DEMO-%d", i), "me-jira", "todo", day(15))
			})
		}, []string{}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c.seed(w)
			assert.Equal(t, c.want, w.shown())
		})
	}
}

func times(n int, f func(i int)) {
	for i := range n {
		f(i)
	}
}

func hours(n int) time.Duration { return time.Duration(n) * time.Minute * 10 }

// TestGuesses_WeakDataGivesNone (P3b): loud but thin data is not a guess.
func TestGuesses_WeakDataGivesNone(t *testing.T) {
	cases := map[string]func(*world){
		"a burst and one answer": func(w *world) {
			times(12, func(i int) { w.say(dmA, alice, day(3).Add(time.Duration(i)*time.Second), "line", "") })
			w.say(dmA, me, day(3).Add(time.Minute), "ok", "")
		},
		"one thread of five people": func(w *world) {
			root := w.say(release, bob, day(3), "start", "")
			times(30, func(i int) {
				id := fmt.Sprintf("1:UP%d", i%5)
				if i < 5 {
					w.user(id, id)
				}
				w.say(release, id, day(3).Add(time.Duration(i+1)*time.Second), "reply", root)
			})
			w.say(release, me, day(3).Add(time.Hour), "thanks", root)
		},
		"a chat of one hour": func(w *world) {
			times(6, func(i int) { w.exchange(dmA, alice, day(3).Add(time.Duration(i)*5*time.Minute)) })
		},
		"an incident of one hour": func(w *world) {
			times(9, func(i int) { w.mention(release, day(3).Add(time.Duration(i)*5*time.Minute)) })
		},
		"one question and many own lines": func(w *world) {
			w.say(dmA, alice, day(9), "question", "")
			times(8, func(i int) { w.say(dmA, me, day(8-i), "more", "") })
		},
		"three questions answered twice each": func(w *world) {
			times(3, func(i int) {
				root := w.say(dmA, alice, day(i+1), "question", "")
				w.say(dmA, me, day(i+1).Add(time.Minute), "in the thread", root)
				w.say(dmA, me, day(i+1).Add(2*time.Minute), "and here", "")
			})
		},
		"nobody was answered": func(w *world) { times(9, func(i int) { w.say(dmA, alice, day(i+1), "hello?", "") }) },
		"nothing at all":      func(*world) {},
	}
	for name, seed := range cases {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			seed(w)
			assert.Empty(t, w.shown())
		})
	}
}

// TestGuesses_SteadyBeatsLoud: six answers on six days win over two bursts
// of many lines.
func TestGuesses_SteadyBeatsLoud(t *testing.T) {
	w := newWorld(t)
	times(6, func(i int) { w.exchange(dmB, bob, day(i+1)) })
	for _, d := range []int{2, 4} {
		times(20, func(i int) { w.say(dmA, alice, day(d).Add(time.Duration(i)*time.Second), "line", "") })
		w.say(dmA, me, day(d).Add(time.Minute), "ok", "")
	}
	assert.Equal(t, []string{"person 1:UB 6"}, w.shown())
}

// Answers in threads count like those in direct messages, a thread's first
// message included, and each person who wrote since the last answer gets one.
func TestGuesses_AnswersInThreads(t *testing.T) {
	w := newWorld(t)
	times(5, func(i int) {
		root := w.say(release, alice, day(i+1), "who knows?", "")
		w.say(release, me, day(i+1).Add(time.Minute), "I do", root)
	})
	assert.Equal(t, []string{"person 1:UA 5"}, w.shown())

	// The same in a direct message: its thread is a conversation of its own.
	w = newWorld(t)
	times(5, func(i int) {
		root := w.say(dmA, alice, day(i+1), "who knows?", "")
		w.say(dmA, me, day(i+1).Add(time.Minute), "I do", root)
	})
	assert.Equal(t, []string{"person 1:UA 5"}, w.shown())
}

// An answer is dated when the owner first answered, not by a later word in
// the question's thread.
func TestGuesses_ALaterWordInTheThreadMovesNothing(t *testing.T) {
	w := newWorld(t)
	times(5, func(i int) {
		root := w.say(dmA, alice, day(i+2), "question", "")
		w.say(dmA, me, day(i+2).Add(time.Minute), "answer", "")
		w.say(dmA, me, day(1).Add(time.Duration(i)*time.Minute), "one more thing", root)
	})
	assert.Equal(t, []string{"person 1:UA 5"}, w.shown())
}

// The owner's answer in the main line stays one when its own thread goes on.
func TestGuesses_AThreadUnderTheOwnersAnswer(t *testing.T) {
	w := newWorld(t)
	times(5, func(i int) {
		w.say(dmA, alice, day(i+1), "question", "")
		answer := w.say(dmA, me, day(i+1).Add(time.Minute), "answer", "")
		w.say(dmA, me, day(i+1).Add(2*time.Minute), "one more thing", answer)
	})
	assert.Equal(t, []string{"person 1:UA 5"}, w.shown())
}

// The window is of the answers: a recent answer to a question from before it
// counts, and an old answer does not.
func TestGuesses_AnswerInTheWindowToAnOlderQuestion(t *testing.T) {
	for name, channel := range map[string]string{"direct": dmA, "thread": release} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			times(4, func(i int) { w.exchange(dmA, alice, day(i+2)) })
			w.exchange(dmA, alice, day(17))
			root := w.say(channel, alice, day(15), "old question", "")
			w.say(channel, me, day(13), "sorry, only now", root)
			assert.Equal(t, []string{"person 1:UA 5"}, w.shown())
			assert.Equal(t, 4, candidates(t, w)[KindPerson][0].Count, "old messages are not counted")
		})
	}
}

func TestGuesses_TieGoesToTheMostRecent(t *testing.T) {
	w := newWorld(t)
	times(5, func(i int) {
		w.exchange(dmA, alice, day(i+2))
		w.exchange(dmB, bob, day(i+1))
	})
	w.channel("1:C2", "private")
	for _, d := range []int{1, 2, 3} {
		w.mention("1:C2", day(d))
		w.mention(release, day(d+1))
	}
	times(2, func(i int) {
		w.jira(fmt.Sprintf("OLD-%d", i), "me-jira", "todo", day(4))
		w.jira(fmt.Sprintf("NEW-%d", i), "me-jira", "todo", day(3))
	})
	assert.Equal(t, []string{"person 1:UB 5", "channel 1:C2 3", "project jira:NEW 2"}, w.shown())
}

// TestGuesses_NoBotNoOwner: a bot, a person whose account is closed, Slackbot
// and the owner, also under the id of a second account, are never a guess.
func TestGuesses_NoBotNoOwner(t *testing.T) {
	for name, c := range map[string]struct{ id, set string }{
		"a bot":                              {alice, `UPDATE users SET is_bot = 1 WHERE id = '1:UA'`},
		"marked as a bot":                    {alice, `UPDATE users SET is_bot_override = 1 WHERE id = '1:UA'`},
		"a closed account":                   {alice, `UPDATE users SET is_deleted = 1 WHERE id = '1:UA'`},
		"no user row":                        {alice, `DELETE FROM users WHERE id = '1:UA'`},
		"Slackbot":                           {"1:USLACKBOT", `INSERT INTO users (id, name) VALUES ('1:USLACKBOT', 'slackbot')`},
		"the owner elsewhere":                {"1:UME2", `INSERT INTO users (id, name) VALUES ('1:UME2', 'owner')`},
		"the owner in an account turned off": {"1:UME3", `INSERT INTO users (id, name) VALUES ('1:UME3', 'owner')`},
		"a profile not synced yet":           {alice, `UPDATE users SET is_stub = 1, name = 'UA', display_name = '' WHERE id = '1:UA'`},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.exec(`INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (2, 'T2', '2:UME2')`)
			w.exec(`INSERT INTO slack_accounts (id, team_id, current_user_id, enabled) VALUES (3, 'T3', '3:UME3', 0)`)
			w.exec(c.set)
			times(6, func(i int) { w.exchange(dmA, c.id, day(i+1)) })
			assert.Empty(t, w.shown())
			names, err := Candidates(context.Background(), w.d, now)
			require.NoError(t, err)
			for _, n := range names {
				assert.NotEqual(t, KindPerson, n.Kind, "nor a name for the model")
			}
		})
	}
}

// Deleted messages, accounts that are off or removed, and archived channels
// give nothing.
func TestGuesses_OnlyLiveSources(t *testing.T) {
	for name, set := range map[string]string{
		"an account turned off": `UPDATE slack_accounts SET enabled = 0`,
		"a removed account":     `UPDATE slack_accounts SET status = 'removed'`,
		"deleted messages":      `UPDATE messages SET is_deleted = 1`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			times(6, func(i int) {
				w.exchange(dmA, alice, day(i+1))
				w.mention(release, day(i+1))
			})
			require.Len(t, w.shown(), 2)
			w.exec(set)
			assert.Empty(t, w.shown())
		})
	}
	w := newWorld(t)
	times(3, func(i int) {
		w.mention(release, day(i+1))
		w.jira(fmt.Sprintf("DEMO-%d", i), "me-jira", "todo", day(1))
	})
	require.Len(t, w.shown(), 2)
	w.exec(`UPDATE channels SET is_archived = 1`)
	w.exec(`UPDATE jira_accounts SET enabled = 0`)
	assert.Empty(t, w.shown())
}

// TestGuesses_CoveredByARule (P3e): what a saved rule names, top or fold, is
// not asked about again.
func TestGuesses_CoveredByARule(t *testing.T) {
	for _, action := range []string{inboxrules.ActionTop, inboxrules.ActionFold} {
		t.Run(action, func(t *testing.T) {
			w := newWorld(t)
			times(5, func(i int) {
				w.exchange(dmA, alice, day(i+1))
				w.mention(release, day(i+1))
				w.jira(fmt.Sprintf("DEMO-%d", i), "me-jira", "todo", day(1))
			})
			require.Len(t, w.shown(), 3)
			_, err := w.d.SaveInboxSetup(context.Background(), "rules", "", 0, []inboxrules.Rule{
				{Action: action, Origin: "words", Senders: []string{alice}},
				{Action: action, Origin: "words", Channels: []string{release}, Kinds: []string{"reaction"}},
				{Action: action, Origin: "words", Projects: []string{"jira:DEMO"}},
			})
			require.NoError(t, err)
			assert.Empty(t, w.shown())
		})
	}
}

// Important on a guess saves exactly this rule, and it lifts what the guess
// was about.
func TestGuesses_RuleOfAGuess(t *testing.T) {
	w := newWorld(t)
	times(5, func(i int) {
		w.exchange(dmA, alice, day(i+1))
		w.mention(release, day(i+1))
		w.jira(fmt.Sprintf("DEMO-%d", i), "me-jira", "todo", day(1))
	})
	got := w.guesses()
	require.Len(t, got, 3)
	rule := func(label string) api.InboxRule {
		return api.InboxRule{Action: "top", Origin: "guess", Label: label, Senders: []string{}, Channels: []string{}, Projects: []string{}, Kinds: []string{}}
	}
	person, channel, project := rule("Messages to you from Colleague A"), rule("Messages to you in #release"), rule("Tickets assigned to you in DEMO")
	person.Senders, channel.Channels = []string{alice}, []string{release}
	project.Projects, project.Kinds = []string{"jira:DEMO"}, []string{"assigned"}
	assert.Equal(t, []api.InboxGuess{
		{Kind: "person", ID: alice, Name: "Colleague A", Count: 5, Rule: person},
		{Kind: "channel", ID: release, Name: "release", Count: 5, Rule: channel},
		{Kind: "project", ID: "jira:DEMO", Name: "DEMO", Count: 5, Rule: project},
	}, got)
	for _, g := range got {
		assert.NoError(t, inboxrules.Validate([]inboxrules.Rule{{Senders: g.Rule.Senders, Channels: g.Rule.Channels, Projects: g.Rule.Projects, Kinds: g.Rule.Kinds}}))
	}
}

// A day is a day on the Mac: midnight splits it there, not in UTC.
func TestGuesses_DaysAreLocal(t *testing.T) {
	late := time.Date(2026, 3, 5, 23, 30, 0, 0, now.Location()) // 21:30 UTC
	for name, c := range map[string]struct {
		next time.Time
		want []string
	}{
		"two days here, one in UTC": {late.Add(time.Hour), []string{"channel 1:C1 3"}},
		"one day here, two in UTC":  {late.Add(-22 * time.Hour), []string{}}, // 01:30, 23:30 UTC of the day before
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.mention(release, late)
			w.mention(release, late)
			w.mention(release, c.next)
			assert.Equal(t, c.want, w.shown())
		})
	}
}

// Activity of every live account counts, each person under the id there.
func TestGuesses_SecondAccount(t *testing.T) {
	w := newWorld(t)
	w.exec(`INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (2, 'T2', '2:UME2')`)
	w.user("2:UA", "Colleague A")
	w.channel("2:DA", "dm")
	times(6, func(i int) {
		w.say("2:DA", "2:UA", day(i+1), "question", "")
		w.say("2:DA", "2:UME2", day(i+1).Add(time.Minute), "answer", "")
	})
	times(5, func(i int) { w.exchange(dmA, alice, day(i+1)) })
	assert.Equal(t, []string{"person 2:UA 6"}, w.shown())
	assert.Len(t, candidates(t, w)[KindPerson], 2)
}

// Both forms of a mention count.
func TestGuesses_NamedMention(t *testing.T) {
	w := newWorld(t)
	times(3, func(i int) { w.say(release, bob, day(i+1), "hey <@UME|owner>", "") })
	times(3, func(i int) { w.say("1:C9", bob, day(i+1), "hey <@UMEOW>", "") })
	assert.Equal(t, []string{"channel 1:C1 3"}, w.shown())
}

// TestGuesses_OwnTickets: whose ticket it is follows the Inbox detectors.
func TestGuesses_OwnTickets(t *testing.T) {
	for name, c := range map[string]struct {
		seed func(*world)
		want []string
	}{
		"Jira by the Slack id": {func(w *world) {
			times(2, func(i int) { w.jira(fmt.Sprintf("DEMO-%d", i), me, "todo", day(1)) })
			w.exec(`UPDATE jira_accounts SET owner_account_id = ''`)
		}, []string{"project jira:DEMO 2"}},
		"Linear by the Slack id": {func(w *world) {
			times(2, func(i int) { w.linear(fmt.Sprintf("ENG-%d", i), "someone", "todo", day(1)) })
			w.exec(`UPDATE linear_accounts SET owner_user_id = ''`)
			w.exec(`UPDATE linear_issues SET assignee_slack_id = ?`, me)
		}, []string{"project linear:ENG 2"}},
		"Linear by a mapped id": {func(w *world) {
			times(2, func(i int) { w.linear(fmt.Sprintf("ENG-%d", i), "mapped", "todo", day(1)) })
			w.exec(`INSERT INTO linear_user_map (linear_user_id, slack_user_id) VALUES ('mapped', ?)`, me)
		}, []string{"project linear:ENG 2"}},
		"Linear in a second workspace": {func(w *world) {
			times(2, func(i int) { w.linear(fmt.Sprintf("ENG-%d", i), "me-second", "todo", day(1)) })
			w.exec(`INSERT INTO linear_accounts (id, owner_user_id) VALUES (2, 'me-second')`)
		}, []string{"project linear:ENG 2"}},
		"dated in the future": {func(w *world) {
			times(2, func(i int) { w.jira(fmt.Sprintf("DEMO-%d", i), "me-jira", "todo", day(-1)) })
		}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c.seed(w)
			assert.Equal(t, c.want, w.shown())
		})
	}
}

func candidates(t *testing.T, w *world) map[string][]Candidate {
	t.Helper()
	all, err := Candidates(context.Background(), w.d, now)
	require.NoError(t, err)
	out := map[string][]Candidate{}
	for _, c := range all {
		kind := c.Kind
		if strings.Contains(c.ID, "@") {
			kind = "address"
		}
		out[kind] = append(out[kind], c)
	}
	return out
}

func TestCandidates_LimitsAndOrder(t *testing.T) {
	w := newWorld(t)
	for i := range 60 {
		user, dm, ch := fmt.Sprintf("1:UX%02d", i), fmt.Sprintf("1:DX%02d", i), fmt.Sprintf("1:CX%02d", i)
		w.user(user, user)
		w.channel(dm, "dm")
		w.channel(ch, "public")
		// The higher the number, the more messages.
		times(i+1, func(int) {
			w.say(dm, user, day(1), "hi", "")
			w.say(ch, bob, day(1), "news", "")
		})
	}
	for p := range 40 {
		times(p+1, func(i int) { w.jira(fmt.Sprintf("P%02d-%d", p, i), "other", "todo", day(1)) })
	}
	// Two days beat many messages of one day, a mention beats a loud channel,
	// and an own ticket beats a busy project.
	w.say(dmA, alice, day(1), "hi", "")
	w.say(dmA, alice, day(2), "hi", "")
	w.mention(release, day(1))
	w.jira("P00-9", "me-jira", "todo", day(1))

	got := candidates(t, w)
	require.Len(t, got[KindPerson], 50)
	require.Len(t, got[KindChannel], 50)
	require.Len(t, got[KindProject], 30)
	ids := func(kind string) (out []string) {
		for _, c := range got[kind][:3] {
			out = append(out, c.ID)
		}
		return out
	}
	assert.Equal(t, []string{alice, "1:UX59", "1:UX58"}, ids(KindPerson))
	assert.Equal(t, []string{release, "1:CX59", "1:CX58"}, ids(KindChannel))
	assert.Equal(t, []string{"jira:P00", "jira:P39", "jira:P38"}, ids(KindProject))
}

// TestCandidates_NamesPeopleNotAnswered (P3f): everyone who wrote to the
// owner can be named, and mail never takes a place from a person in Slack.
func TestCandidates_NamesPeopleNotAnswered(t *testing.T) {
	seedMail := func(w *world) {
		for i := range 100 {
			w.mail(fmt.Sprintf("news%02d@example.com", i), "", day(1))
			w.mail(fmt.Sprintf("news%02d@example.com", i), "", day(2))
		}
		for _, a := range []string{"no-reply@example.com", "noreply+7@example.com", "Notifications@example.com", "mailer-daemon@example.com", "owner@example.com"} {
			times(9, func(i int) { w.mail(a, "Machine", day(i+1)) })
		}
		times(3, func(i int) { w.mail("Lead@example.com", "Colleague C", day(i+1)) })
	}
	w := newWorld(t)
	for i := range 50 {
		user, dm := fmt.Sprintf("1:UX%02d", i), fmt.Sprintf("1:DX%02d", i)
		w.user(user, user)
		w.channel(dm, "dm")
		w.say(dm, user, day(1), "never answered", "")
	}
	seedMail(w)
	got := candidates(t, w)
	assert.Len(t, got[KindPerson], 50, "every one of them")
	require.Len(t, got["address"], 15)
	assert.Equal(t, Candidate{Kind: KindPerson, ID: "lead@example.com", Name: "Colleague C", Count: 3, LastAt: day(1)}, got["address"][0])
	for _, a := range got["address"][1:] {
		assert.Contains(t, a.ID, "news", "no machine and not the owner")
	}

	w = newWorld(t)
	seedMail(w)
	got = candidates(t, w)
	assert.Empty(t, got[KindPerson])
	assert.Len(t, got["address"], 15, "also with mail alone")
}

// TestCandidates_EveryWayToWrite (P3f): a direct message, a mention, a
// thread the owner wrote in, also when that was long ago, and a mail in either
// kind of mailbox. A thread the owner never wrote in is not one.
func TestCandidates_EveryWayToWrite(t *testing.T) {
	w := newWorld(t)
	for _, id := range []string{"1:UT", "1:UOLD", "1:UX", "1:UM"} {
		w.user(id, id)
	}
	w.say(dmA, alice, day(1), "hi", "")
	// One message that is both a mention and a thread reply counts once.
	root := w.say(release, me, day(2), "mine", "")
	w.say(release, "1:UT", day(1), "yes <@UME>", root)
	old := w.say(release, me, day(20), "an old thread", "")
	w.say(release, me, day(19), "a word more", old)
	w.say(release, "1:UOLD", day(1), "still here", old)
	w.say(release, "1:UM", day(1), "hey <@UME>", "")
	other := w.say(release, bob, day(2), "not yours", "")
	w.say(release, "1:UX", day(1), "not to the owner", other)
	w.mail("google@example.com", "", day(1))
	w.exec(`INSERT INTO email_accounts (id, provider, email_address) VALUES (1, 'imap', 'me@example.com')`)
	for uid, at := range map[int]time.Time{1: day(1), 2: day(15), 3: day(-1)} {
		w.exec(`INSERT INTO imap_messages (account_id, uid, from_email, to_json, internal_date) VALUES (1, ?, ?, '["me@example.com"]', ?)`,
			uid, fmt.Sprintf("imap%d@example.com", uid), at.UTC().Format(time.RFC3339))
	}
	// The same mail stored before the mailbox was numbered anew.
	w.exec(`UPDATE email_accounts SET uidvalidity = 7`)
	w.exec(`UPDATE imap_messages SET uidvalidity = 7`)
	w.exec(`INSERT INTO imap_messages (account_id, uid, uidvalidity, from_email, to_json, internal_date)
		VALUES (1, 1, 6, 'imap1@example.com', '["me@example.com"]', ?)`, day(1).UTC().Format(time.RFC3339))
	got := candidates(t, w)
	counts := func(kind string) map[string]int {
		out := map[string]int{}
		for _, c := range got[kind] {
			out[c.ID] = c.Count
		}
		return out
	}
	assert.Equal(t, map[string]int{alice: 1, "1:UT": 1, "1:UOLD": 1, "1:UM": 1}, counts(KindPerson))
	assert.Equal(t, map[string]int{"google@example.com": 1, "imap1@example.com": 1}, counts("address"), "15 days old and tomorrow's do not count")

	w.exec(`UPDATE google_accounts SET gmail_enabled = 0`)
	got = candidates(t, w)
	assert.Equal(t, map[string]int{"imap1@example.com": 1}, counts("address"), "mail turned off")
}

// A channel the owner is not in is a name only when it mentions them, and
// one of an account turned off never is.
func TestCandidates_Channels(t *testing.T) {
	w := newWorld(t)
	w.channel("1:C2", "public")
	w.channel("1:C3", "public")
	w.channel("2:C1", "public")
	w.exec(`INSERT INTO slack_accounts (id, team_id, current_user_id, enabled) VALUES (2, 'T2', '2:UME2', 0)`)
	for _, c := range []string{release, "1:C2", "2:C1"} {
		w.say(c, bob, day(1), "news", "")
	}
	w.mention("1:C3", day(1))
	w.exec(`UPDATE channels SET is_member = 0 WHERE id IN ('1:C2', '1:C3')`)
	var ids []string
	for _, c := range candidates(t, w)[KindChannel] {
		ids = append(ids, c.ID)
	}
	assert.Equal(t, []string{"1:C3", release}, ids)
}

// A message dated after now (a clock that was off) counts nowhere.
func TestGuesses_NothingFromTheFuture(t *testing.T) {
	w := newWorld(t)
	times(6, func(i int) {
		w.exchange(dmA, alice, day(-i-1))
		w.mention(release, day(-i-1))
	})
	assert.Empty(t, w.shown())
}

// A mail the owner only got a copy of is not "wrote to the owner".
func TestCandidates_CopiesAreLeftOut(t *testing.T) {
	w := newWorld(t)
	w.mail("lead@example.com", "", day(1))
	w.exec(`UPDATE gmail_messages SET to_json = '["team@example.com"]', cc_json = '["owner@example.com"]'`)
	assert.Empty(t, candidates(t, w)["address"])
}

func TestIsMachineAddress(t *testing.T) {
	for addr, want := range map[string]bool{
		"no-reply@example.com": true, "noreply-jobs@example.com": true, "do-not-reply@example.com": true, "newsletter@example.com": true,
		"postmaster@example.com": true, "lead@example.com": false, "noreplyson@example.com": false, "ann.newsletter@example.com": false,
	} {
		assert.Equal(t, want, isMachineAddress(addr), addr)
	}
}

// TestActivity_ReadsARangeNotTheTable: no read of the counting scans the
// messages table.
func TestActivity_ReadsARangeNotTheTable(t *testing.T) {
	w := newWorld(t)
	for name, q := range map[string]struct {
		sql  string
		args []any
	}{
		"direct":   {directSQL, []any{"1:%", 0, 1}},
		"threads":  {threadsSQL, []any{0, 1, "1:%", me}},
		"mentions": {mentionsSQL, []any{0, 1, "1:%", me, "a", "b"}},
	} {
		plan := queryPlan(t, w.d, q.sql, q.args...)
		require.NotEmpty(t, plan, name)
		for _, step := range plan {
			assert.NotRegexp(t, `^SCAN (m|r|messages)\b`, step, name)
		}
	}
}

func queryPlan(t *testing.T, d *db.DB, query string, args ...any) (steps []string) {
	t.Helper()
	rows, err := d.Query(`EXPLAIN QUERY PLAN `+query, args...)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		steps = append(steps, detail)
	}
	require.NoError(t, rows.Err())
	return steps
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return raw
}

// BenchmarkSetupGet reads the setup over 14 days of a busy workspace:
// 200,000 messages in 200 channels, half of them in threads.
func BenchmarkSetupGet(b *testing.B) {
	path := filepath.Join(b.TempDir(), "w.db")
	require.NoError(b, os.WriteFile(path, migrated(), 0o600))
	d, err := db.Open(path)
	require.NoError(b, err)
	b.Cleanup(func() { _ = d.Close() })
	_, err = d.Exec(`INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (1, 'T1', '1:UME')`)
	require.NoError(b, err)
	_, err = d.Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 199)
		INSERT INTO channels (id, name, type, is_member) SELECT '1:C' || i, 'c' || i, CASE WHEN i % 4 = 0 THEN 'dm' ELSE 'public' END, 1 FROM n`)
	require.NoError(b, err)
	_, err = d.Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 299)
		INSERT INTO users (id, name) SELECT '1:U' || i, 'u' || i FROM n`)
	require.NoError(b, err)
	_, err = d.Exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 199999)
		INSERT INTO messages (channel_id, ts, user_id, text, thread_ts)
		SELECT '1:C' || (i % 200), (?1 - i * 6) || '.' || printf('%06d', i), CASE WHEN i % 23 = 0 THEN '1:UME' ELSE '1:U' || (i % 300) END,
			CASE WHEN i % 97 = 0 THEN 'hey <@UME> look' ELSE 'a message of an ordinary length, with nothing about the owner in it' END,
			CASE WHEN i % 2 = 0 THEN (?1 - (i - i % 2000 + i % 200) * 6) || '.' || printf('%06d', i - i % 2000 + i % 200) END FROM n`, now.Unix())
	require.NoError(b, err)
	b.ResetTimer()
	for b.Loop() {
		if _, err := Candidates(context.Background(), d, now); err != nil {
			b.Fatal(err)
		}
		if _, err := Guesses(context.Background(), d, now); err != nil {
			b.Fatal(err)
		}
	}
}

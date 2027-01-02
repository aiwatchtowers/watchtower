package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	aohconfig "watchtower/internal/aoh/config"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
	"watchtower/internal/inbox"
)

// freshPair is a Mac and its always-on host over one relay, the Mac holding
// the lease with an old Inbox that both have and that waits to be cleared at
// T. The relay's clock is the world's; what is stored is dated around T, an
// hour ago.
type freshPair struct {
	t       *testing.T
	w       *simtest.World
	mac, pi *freshHost
	T       time.Time
	between func() // the Mac's tick runs it once, after the settings are published and before the journal is shipped
}

type tickFunc func()

func (f tickFunc) Tick(context.Context, transport.Transport) error { f(); return nil }

// freshHost is one of them: its runner, and a daemon with the step
// cmd/sync.go wires, the runner being its lease.
type freshHost struct {
	*simtest.Node
	t       *testing.T
	d       *Daemon
	cfg     *config.Config
	account int64 // the local id of its Google and Jira accounts
}

const oldRecords, newRecords = 4, 4 // one of each source, each makes one item

func newFreshPair(t *testing.T) *freshPair {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	p := &freshPair{t: t, w: simtest.New(t, "mac", "pi"), T: time.Now().Add(-time.Hour).Truncate(time.Second)}
	keys, logf := accounts.Keys{WorkspaceKey: p.w.Key}, func(string, ...any) {}
	settings := func(d *sql.DB) aohconfig.Env {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("inbox:\n  enabled: true\n"), 0o600))
		return aohconfig.Env{DB: d, ConfigPath: path, WorkspaceDir: dir}
	}
	mac := p.w.Node(simtest.NodeConfig{ID: "mac", Peer: "pi", Primary: "mac", Role: journal.RolePrimary, Edit: func(c *host.Config) {
		c.Tickers = append(c.Tickers, &aohconfig.Publisher{Env: settings(c.DB), Zone: simtest.Zone, Keys: simtest.Ring{K: p.w.Key}, AccountKeys: keys, Logf: logf},
			tickFunc(func() {
				if f := p.between; f != nil {
					p.between = nil
					f()
				}
			}))
	}})
	pi := p.w.Node(simtest.NodeConfig{ID: "pi", Peer: "mac", Primary: "mac", Role: journal.RoleAOH, Edit: func(c *host.Config) {
		c.RecipeDir = t.TempDir()
		c.Now = time.Now // the clock the journal's rows are stamped with: it decides which rows of a lost lease are void
		c.Tickers = append(c.Tickers, &aohconfig.Applier{Env: settings(c.DB), HubDir: c.HubDir, Zone: simtest.Zone, Keys: simtest.Ring{K: p.w.Key},
			Mapper: accounts.Mapper{}, Logf: logf, Now: p.w.Now, RemoveAccount: func(context.Context, string, int64) error { return nil }})
	}})
	p.mac, p.pi = p.host(mac, link.RolePrimary, 1), p.host(pi, link.RoleAOH, 7)
	p.mac.Tick()
	p.pi.Tick()
	require.True(t, p.mac.holds())

	p.mac.write(func() {
		p.mac.exec(`INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
		p.mac.exec(`INSERT INTO users (id, name) VALUES ('1:UA', 'owner'), ('1:UB', 'bob')`)
		p.mac.exec(`INSERT INTO channels (id, name, type) VALUES ('1:C1', 'release', 'public'), ('1:C2', 'design', 'public')`)
		require.NoError(t, p.mac.Store.UpsertCalendar(1, db.CalendarCalendar{ID: "team", Name: "Team", IsSelected: true}))
		p.mac.records("1:C1", "old", p.T.Add(-30*time.Minute), p.T.Add(-20*time.Minute))
		p.mac.exec(`INSERT INTO inbox_folders (id, kind, parent_id, slug, title) SELECT 11, 'owner', id, 'work', 'Work' FROM inbox_folders WHERE kind = 'root'`)
		p.mac.exec(`INSERT INTO automations (id, slug, scope, path, name) VALUES (1, 'note', 'personal', 'note.md', 'Note')`)
		p.mac.card(1, "old card")
		_, err := p.mac.Store.UpsertBriefing(db.Briefing{WorkspaceID: "T1", UserID: "1:UA", Date: p.T.Format(time.DateOnly)})
		require.NoError(t, err)
	})
	p.mac.watermark(p.T.Add(-2 * time.Hour))
	require.Equal(t, oldRecords+1, p.mac.pass(), "and the brief's own: "+p.mac.items())
	p.mac.watermark(p.T.Add(-2 * time.Hour)) // the old records stay inside the next pass's window
	makePending(t, p.mac.Store)
	p.mac.Tick()
	p.pi.Tick()
	require.Equal(t, "5 items, 1 cards, 1 briefs", p.pi.inbox())
	return p
}

func (p *freshPair) host(n *simtest.Node, role string, account int64) *freshHost {
	p.t.Helper()
	h := &freshHost{Node: n, t: p.t, account: account, cfg: &config.Config{ActiveWorkspace: role + "-ws"}}
	h.cfg.Inbox.Enabled, h.cfg.Briefing.Hour = true, 9
	require.NoError(p.t, os.MkdirAll(h.cfg.WorkspaceDir(), 0o755))
	h.exec(`INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (1, 'T1', '1:UA')`)
	h.exec(`INSERT INTO google_accounts (id, email, gmail_enabled) VALUES (?, 'me@example.com', 1)`, account)
	h.exec(`INSERT INTO jira_accounts (id, cloud_id, site_url, owner_account_id) VALUES (?, 'c', 'https://acme.example.com', 'atl-me')`, account)
	mapped, err := accounts.VerifyOwn(p.t.Context(), n.DB)
	require.NoError(p.t, err)
	require.Equal(p.t, 3, mapped)
	dir := writeLinkFile(p.t, "", true)
	setRole(p.t, dir, role)
	h.d = &Daemon{logger: log.New(io.Discard, "", 0), config: h.cfg}
	h.d.SetDB(n.Store)
	h.d.UseWorkspaceLink(dir)
	h.d.SetWriterLease(n.Host)
	h.d.SetOnLeaseHeld(h.d.FreshStart)
	h.d.held.freshNow = func() time.Time { return p.T }
	return h
}

func (h *freshHost) exec(q string, args ...any) {
	h.t.Helper()
	_, err := h.DB.Exec(q, args...)
	require.NoError(h.t, err, q)
}

func (h *freshHost) holds() bool {
	_, ok := h.Host.HeldNow()
	return ok
}

// write runs f as a gated phase of the holder.
func (h *freshHost) write(f func()) {
	h.t.Helper()
	require.True(h.t, h.Phase(func(*sql.DB) { f() }), "it holds the lease")
}

func (h *freshHost) watermark(at time.Time) {
	h.t.Helper()
	require.NoError(h.t, h.Store.SetInboxLastProcessedTS(float64(at.Unix())))
}

// message stores a Slack mention of the owner.
func (h *freshHost) message(channel, name string, dated, stored time.Time) {
	h.t.Helper()
	require.NoError(h.t, h.Store.UpsertMessage(db.Message{ChannelID: channel, TS: fmt.Sprintf("%d.000100", dated.Unix()),
		UserID: "1:UB", Text: "<@UA> " + name, SyncedAt: float64(stored.Unix())}))
}

func (h *freshHost) mail(name string, dated, stored time.Time) {
	h.t.Helper()
	require.NoError(h.t, h.Store.UpsertGmailMessage(h.account, db.GmailMessage{ID: name, ThreadID: name, FromEmail: "bob@example.com", Subject: name,
		ToJSON: `["me@example.com"]`, CcJSON: `[]`, InternalDate: dated.UTC().Format(time.RFC3339), SyncedAt: stored.UTC().Format(time.RFC3339)}))
}

// records stores one record of each source that makes an item.
func (h *freshHost) records(channel, name string, dated, stored time.Time) {
	h.t.Helper()
	h.message(channel, name, dated, stored)
	h.mail(name, dated, stored)
	start := stored.Add(24 * time.Hour).UTC()
	require.NoError(h.t, h.Store.UpsertCalendarEvent(db.CalendarEvent{ID: name, CalendarID: "team", Title: name,
		StartTime: start.Format(time.RFC3339), EndTime: start.Add(time.Hour).Format(time.RFC3339), EventStatus: "confirmed", RawJSON: "{}",
		Attendees: `[{"email":"me@example.com","response_status":"needsAction"}]`, UpdatedAt: dated.UTC().Format(time.RFC3339)}, stored.UTC().Format(time.RFC3339)))
	at := db.FormatJiraTime(dated.UTC())
	h.exec(`INSERT INTO jira_issues (account_id, key, id, project_key, summary, status, status_category, assignee_account_id, created_at, updated_at, synced_at)
		VALUES (?, ?, ?, 'DEMO', ?, 'Open', 'todo', 'atl-me', ?, ?, ?)`, h.account, "DEMO-"+name, name, name, at, at, at)
}

// card is an automation's card in the folder "work".
func (h *freshHost) card(run int, title string) {
	h.t.Helper()
	h.exec(`INSERT INTO automation_runs (id, automation_id, trigger, status) SELECT ?, id, 'manual', 'succeeded' FROM automations`, run)
	h.exec(`INSERT INTO automation_outputs (automation_id, run_id, kind, title, body, folder_id) SELECT automation_id, id, 'inbox', ?, '',
		(SELECT id FROM inbox_folders WHERE slug = 'work') FROM automation_runs WHERE id = ?`, title, run)
}

// pass runs the detectors as the holder's inbox phase and counts the new items.
func (h *freshHost) pass() (created int) {
	h.t.Helper()
	h.write(func() {
		var err error
		created, _, err = inbox.New(h.Store, h.cfg, nil, log.New(io.Discard, "", 0)).Run(h.t.Context())
		require.NoError(h.t, err)
	})
	return created
}

func (h *freshHost) count(q string) int {
	h.t.Helper()
	return countRows(h.t, h.Store, q)
}

// items names every Inbox item, for a failure's message.
func (h *freshHost) items() (list string) {
	h.t.Helper()
	require.NoError(h.t, h.DB.QueryRow(`SELECT COALESCE(group_concat(trigger_type || ' ' || channel_id || ' ' || snippet, '; '), '') FROM inbox_items`).Scan(&list))
	return list
}

func (h *freshHost) inbox() string {
	h.t.Helper()
	return fmt.Sprintf("%d items, %d cards, %d briefs", h.count(`SELECT COUNT(*) FROM inbox_items`),
		h.count(`SELECT COUNT(*) FROM automation_outputs WHERE kind = 'inbox'`), h.count(`SELECT COUNT(*) FROM briefings`))
}

// clear is the step of the hold on the Mac.
func (p *freshPair) clear() {
	p.t.Helper()
	p.mac.d.RunLeaseHeldStep(p.t.Context())
	require.Equal(p.t, "0 items, 0 cards, 0 briefs", p.mac.inbox())
}

// expire lets the lease of a silent holder run out; to takes it.
func (p *freshPair) expire(to *freshHost) {
	p.t.Helper()
	p.w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	to.Tick()
	to.Tick()
	require.True(p.t, to.holds())
	to.d.RunLeaseHeldStep(p.t.Context())
}

// handBack brings the lease back to the Mac.
func (p *freshPair) handBack() {
	p.t.Helper()
	for i := 0; i < 8 && !p.mac.holds(); i++ {
		p.w.Advance(time.Minute)
		p.mac.Tick()
		p.pi.Tick()
	}
	require.True(p.t, p.mac.holds())
	p.mac.d.RunLeaseHeldStep(p.t.Context())
}

// at is an hour of the day of T.
func (p *freshPair) at(hour, minute int) time.Time {
	return time.Date(p.T.Year(), p.T.Month(), p.T.Day(), hour, minute, 0, 0, time.Local)
}

// TestAOH_HandoverAfterFreshStart: the Mac clears its Inbox and goes away; the
// host that takes over knows what was old, and what it adds comes back with
// the lease.
func TestAOH_HandoverAfterFreshStart(t *testing.T) {
	t.Run("the clearing reached the host", func(t *testing.T) {
		p := newFreshPair(t)
		p.clear()
		p.mac.Tick()
		p.pi.Tick()
		require.Equal(t, "0 items, 0 cards, 0 briefs", p.pi.inbox())
		require.Zero(t, p.pi.count(`SELECT COUNT(*) FROM inbox_folders WHERE kind = 'owner'`))
		require.Equal(t, int(p.T.Unix()), p.pi.count(`SELECT fresh_start_at FROM inbox_setup`))

		p.expire(p.pi)
		assert.Zero(t, p.pi.pass(), "what was old on the Mac is old here")
		assert.False(t, p.pi.d.shouldRunBriefingAt(p.at(10, 0)), "the brief of that day was made")
		assert.False(t, p.pi.d.shouldRunBriefingAt(p.at(8, 59).AddDate(0, 0, 1)))
		assert.True(t, p.pi.d.shouldRunBriefingAt(p.at(9, 0).AddDate(0, 0, 1)))
		p.pi.write(func() {
			p.pi.records("1:C2", "new", p.T.Add(10*time.Minute), p.T.Add(11*time.Minute))
			p.pi.card(2, "host card")
		})
		p.pi.watermark(p.T.Add(-2 * time.Hour))
		assert.Equal(t, newRecords, p.pi.pass())
		p.pi.Tick()

		p.handBack()
		assert.Equal(t, "4 items, 1 cards, 0 briefs", p.mac.inbox())
		p.mac.watermark(p.T.Add(-2 * time.Hour))
		assert.Zero(t, p.mac.pass(), "each once")
	})

	// The same without T: the four old records are what the host would show.
	t.Run("control", func(t *testing.T) {
		p := newFreshPair(t)
		p.clear()
		p.mac.Tick()
		p.pi.Tick()
		p.expire(p.pi)
		p.pi.exec(`UPDATE inbox_setup SET fresh_start_at = 0`)
		p.pi.exec(`DELETE FROM inbox_fresh_seen WHERE kind = 'cleared'`)
		assert.Equal(t, oldRecords, p.pi.pass())
	})

	// The Mac cleared and went away before anything was shipped: the host
	// goes on with the old Inbox, folder and all, until the Mac is back.
	t.Run("the clearing did not reach the host", func(t *testing.T) {
		p := newFreshPair(t)
		p.clear()
		p.expire(p.pi)
		require.Equal(t, "5 items, 1 cards, 1 briefs", p.pi.inbox())
		p.pi.write(func() {
			p.pi.records("1:C2", "new", p.T.Add(10*time.Minute), p.T.Add(11*time.Minute))
			p.pi.card(2, "host card")
			p.pi.exec(`UPDATE inbox_items SET priority = 'high'`)
		})
		assert.Equal(t, newRecords, p.pi.pass())
		p.pi.Tick()

		p.handBack()
		assert.Equal(t, "4 items, 1 cards, 0 briefs", p.mac.inbox(), "only what the host added")
		assert.Equal(t, 1, p.mac.count(`SELECT COUNT(*) FROM automation_outputs WHERE title = 'host card' AND folder_id IS NULL`), "its folder is gone: the main Inbox")
		p.mac.watermark(p.T.Add(-2 * time.Hour))
		assert.Zero(t, p.mac.pass())
		p.mac.Tick()
		p.pi.Tick()
		assert.Equal(t, "4 items, 1 cards, 0 briefs", p.pi.inbox(), "both hosts have the same")
	})
}

// TestAOH_ClearedBetweenSettingsAndJournal: the Mac clears after the tick has
// published the settings and before it ships the journal, then goes away. The
// host has the deletions and what is remembered, but not the setup row that
// says when: the marker in the journal tells it.
func TestAOH_ClearedBetweenSettingsAndJournal(t *testing.T) {
	p := newFreshPair(t)
	p.between = p.clear
	p.mac.Tick()
	require.Nil(t, p.between, "the clearing ran inside the tick")
	p.pi.Tick()
	require.Equal(t, "0 items, 0 cards, 0 briefs", p.pi.inbox())
	require.Zero(t, p.pi.count(`SELECT fresh_start_at FROM inbox_setup`), "the settings came without the moment")

	p.expire(p.pi)
	assert.Zero(t, p.pi.pass(), "what was old on the Mac is old here: "+p.pi.items())
	assert.False(t, p.pi.d.shouldRunBriefingAt(p.at(10, 0)), "the brief of that day was made")
	assert.False(t, p.pi.d.shouldRunBriefingAt(p.at(3, 0).AddDate(0, 0, 1)), "no new install: the next one waits for its hour")
	assert.True(t, p.pi.d.shouldRunBriefingAt(p.at(9, 0).AddDate(0, 0, 1)))
	p.pi.Tick()

	p.handBack()
	assert.Equal(t, "0 items, 0 cards, 0 briefs", p.mac.inbox())
	p.mac.watermark(p.T.Add(-2 * time.Hour))
	assert.Zero(t, p.mac.pass(), p.mac.items())
}

// A message that joins a card of the old Inbox while the host does not know
// of the clearing goes with that card: the Mac deleted it, and the host's
// change of a deleted card does not land. The Mac finds the message itself
// only if it was stored after the watermark the host left (known limit).
func TestAOH_MessageInAnOldCardAfterFreshStart(t *testing.T) {
	for name, c := range map[string]struct {
		stored time.Duration // after T, an hour ago; the host's pass leaves its watermark half an hour ago
		want   int
	}{
		"stored before the watermark": {10 * time.Minute, 0},
		"stored after it":             {45 * time.Minute, 1},
	} {
		t.Run(name, func(t *testing.T) {
			p := newFreshPair(t)
			p.clear()
			p.expire(p.pi)
			p.pi.write(func() { p.pi.message("1:C1", "new", p.T.Add(c.stored-time.Minute), p.T.Add(c.stored)) })
			require.Zero(t, p.pi.pass(), "it joins the old card")
			p.pi.Tick()
			p.handBack()
			require.Equal(t, "0 items, 0 cards, 0 briefs", p.mac.inbox())
			assert.Equal(t, c.want, p.mac.pass())
		})
	}
}

// TestAOH_LateTailAfterFreshStart: the host stores a message and a mail before
// T and its lease runs out; the Mac takes it and clears before it gets them.
// Applied rows keep the moment the host stored them, so the message is taken
// for old (known limit), unless the host had made its item or the Mac's own
// sync and Inbox pass met it first. The mail is not among what is remembered,
// so it is new.
func TestAOH_LateTailAfterFreshStart(t *testing.T) {
	const message, both, mail = "message 1, mail 0", "message 1, mail 1", "message 0, mail 1"
	late := func(h *freshHost) string {
		return fmt.Sprintf("message %d, mail %d", h.count(`SELECT COUNT(*) FROM inbox_items WHERE channel_id = '1:C2'`),
			h.count(`SELECT COUNT(*) FROM inbox_items WHERE trigger_type = 'email_received' AND message_ts = 'late'`))
	}
	store := func(t *testing.T, made bool) *freshPair {
		p := newFreshPair(t)
		p.expire(p.pi)
		p.pi.write(func() {
			p.pi.message("1:C2", "late", p.T.Add(-11*time.Minute), p.T.Add(-10*time.Minute))
			p.pi.mail("late", p.T.Add(-11*time.Minute), p.T.Add(-10*time.Minute))
		})
		if made {
			require.Equal(t, 2, p.pi.pass())
		}
		return p
	}
	macSync := func(p *freshPair) {
		p.mac.write(func() { p.mac.message("1:C2", "late", p.T.Add(-11*time.Minute), p.T.Add(5*time.Minute)) })
	}
	pass := func(p *freshPair) { p.mac.pass() }

	// The relay had the host's rows, but showed them to the Mac late.
	for name, c := range map[string]struct {
		made, uncleared bool
		before, after   []func(*freshPair) // what the Mac does before and after the rows land
		want            string
	}{
		"nobody saw them yet":             {after: []func(*freshPair){pass}, want: mail},
		"control: not cleared":            {uncleared: true, after: []func(*freshPair){pass}, want: both},
		"the host had made their items":   {made: true, want: both},
		"the Mac synced and looked first": {before: []func(*freshPair){macSync, pass}, want: message},
		"they land before the Mac looks":  {before: []func(*freshPair){macSync}, after: []func(*freshPair){pass}, want: mail},
		"they land before the Mac syncs":  {after: []func(*freshPair){macSync, pass}, want: mail},
	} {
		t.Run(name, func(t *testing.T) {
			p := store(t, c.made)
			if c.uncleared {
				p.mac.exec(`UPDATE inbox_setup SET fresh_start = 'none'`)
			}
			p.mac.View.SetHide(func(name string) bool { return simtest.JournalOf(name, "pi", 1, 2, 3, 4, 5) })
			p.pi.Tick()
			p.expire(p.mac)
			for _, f := range c.before {
				f(p)
			}
			require.Zero(t, p.mac.count(`SELECT COUNT(*) FROM gmail_messages WHERE id = 'late'`), "still to come")
			p.mac.View.SetHide(nil)
			p.mac.Tick()
			require.Equal(t, 1, p.mac.count(`SELECT COUNT(*) FROM gmail_messages WHERE id = 'late'`))
			for _, f := range c.after {
				f(p)
			}
			assert.Equal(t, c.want, late(p.mac))
		})
	}

	// The host lost the relay before it shipped them: they wait there until
	// it holds the lease again, and it knows T by then.
	for name, c := range map[string]struct {
		made bool
		want string
	}{"kept on the host": {false, mail}, "kept on the host, their items made": {true, both}} {
		t.Run(name, func(t *testing.T) {
			p := store(t, c.made)
			// The lease is renewed, then the relay is gone: rows written
			// before the renewal are not void.
			p.w.Advance(lease.Renew)
			p.pi.View.SetBeforeSave(func() { p.pi.View.SetSaveFail(errors.New("the relay is gone")) })
			p.pi.Tick()
			p.pi.View.SetBeforeSave(nil)
			p.expire(p.mac)
			p.mac.Tick()
			p.pi.View.SetSaveFail(nil)
			p.pi.Tick()
			p.mac.Tick()
			require.Zero(t, p.mac.count(`SELECT COUNT(*) FROM gmail_messages WHERE id = 'late'`), "withheld without the lease")

			p.expire(p.pi)
			p.pi.pass()
			assert.Equal(t, c.want, late(p.pi))
			p.pi.Tick()
			p.handBack()
			p.mac.pass()
			assert.Equal(t, c.want, late(p.mac))
		})
	}
}

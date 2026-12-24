package simtest_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	aohconfig "watchtower/internal/aoh/config"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/automations"
	"watchtower/internal/briefing"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/inbox"
	"watchtower/internal/llmusage"
)

// The Phase 1 gate (spec §11, plan Task 33): a Pi keeps the briefing and
// the Inbox going overnight while the Mac sleeps; the Mac wakes, applies
// the journal and takes the lease; its morning state equals a Mac that
// stayed awake through the same fake sources and fake LLM, and llm_calls
// counts each call once.
//
// Time: the relay clock (World.Advance) drives the lease, the ticks and
// every stamp this test writes. The pipelines read the wall clock for
// their windows, so the fake Slack source posts its messages in a "source
// time" that maps the relay hour onto the 24 hours before the test
// started: every message is in the past, in hour order, and the inbox
// watermark (sync start minus 30 minutes) never passes a later hour's
// message. Nothing waits on the wall clock.

const (
	mac = "mac"
	pi  = "pi"

	// gateHours is the simulated span: hour h's cycle runs at relay
	// 10:00+h, from 10:00 on day 1 to 09:00 on day 2.
	gateHours = 24
	// sleepFrom..wakeAt is the Mac's night: no tick, no phase.
	sleepFrom = 13 // 23:00
	wakeAt    = 23 // 09:00
	// The daily briefing runs on day 1 at 10:00 and on day 2 at 08:00,
	// then again in the Mac's catch-up at 09:00, which must find it made
	// and call no model.
	day1Briefing = 0
	day2Briefing = 22
	// readHour: the owner reads the day-1 briefing (on the Mac).
	readHour = 1
	// dismissHour: at 04:00 the owner dismisses the DM's Inbox item from
	// the phone, which writes on the holder (the Pi at night).
	dismissHour = 18
	tickStep    = 5 * time.Minute // under the lease TTL: a ticking holder keeps it
)

var (
	day1 = simtest.T0.Format("2006-01-02")
	day2 = simtest.T0.Add(24 * time.Hour).Format("2006-01-02")
)

// macYAML is the owner's settings on the Mac; piYAML a fresh headless
// install, whose briefing and Inbox are off until the `config` record
// turns them on.
const (
	macYAML = "digest:\n  enabled: true\n  language: English\nbriefing:\n  enabled: true\n  hour: 5\ninbox:\n  enabled: true\n  initial_lookback_days: 7\n"
	piYAML  = "briefing:\n  enabled: false\ninbox:\n  enabled: false\n"
)

// gate is one world of the gate: the relay, the two hosts and the fake
// LLM's calls per host.
type gate struct {
	t      *testing.T
	w      *simtest.World
	mac    *simtest.Node
	pi     *simtest.Node
	cfg    map[string]string // host id → config.yaml path
	calls  map[string]int    // host id → fake LLM calls
	asked  map[string]string // briefing date → the prompt the model got
	srcAt  time.Time         // source time of relay T0
	logger *log.Logger
}

func newGate(t *testing.T, srcAt time.Time) *gate {
	g := &gate{t: t, w: simtest.New(t, mac, pi), cfg: map[string]string{}, calls: map[string]int{}, asked: map[string]string{}, srcAt: srcAt,
		logger: log.New(io.Discard, "", 0)}
	logf := func(string, ...any) {}
	macDir, piDir := t.TempDir(), t.TempDir()
	g.cfg[mac], g.cfg[pi] = filepath.Join(macDir, "config.yaml"), filepath.Join(piDir, "config.yaml")
	require.NoError(t, os.WriteFile(g.cfg[mac], []byte(macYAML), 0o600))
	require.NoError(t, os.WriteFile(g.cfg[pi], []byte(piYAML), 0o600))
	key := accounts.Keys{WorkspaceKey: g.w.Key}
	g.mac = g.w.Node(simtest.NodeConfig{ID: mac, Peer: pi, Primary: mac, Role: journal.RolePrimary, Edit: func(c *host.Config) {
		c.Tickers = append(c.Tickers, &aohconfig.Publisher{Env: aohconfig.Env{DB: c.DB, ConfigPath: g.cfg[mac], WorkspaceDir: macDir},
			Zone: simtest.Zone, Keys: simtest.Ring{K: g.w.Key}, AccountKeys: key, Logf: logf})
	}})
	g.pi = g.w.Node(simtest.NodeConfig{ID: pi, Peer: mac, Primary: mac, Role: journal.RoleAOH, Edit: func(c *host.Config) {
		c.RecipeDir = automations.PersonalDir(piDir)
		c.Tickers = append(c.Tickers, &aohconfig.Applier{Env: aohconfig.Env{DB: c.DB, ConfigPath: g.cfg[pi], WorkspaceDir: piDir},
			HubDir: c.HubDir, Zone: simtest.Zone, Keys: simtest.Ring{K: g.w.Key}, Mapper: accounts.Mapper{}, Logf: logf, Now: g.w.Now,
			RemoveAccount: func(context.Context, string, int64) error { return nil }})
	}})
	// Each host signs in to the same Slack account with its own grant
	// (per-host OAuth, spec §5.1) and knows its owner from it.
	// No host gets a workspace row by hand: the Mac's Inbox creates its
	// own on its first run, and the Pi's comes from the first workspace
	// projection it applies (board #3120).
	for _, n := range []*simtest.Node{g.mac, g.pi} {
		exec(t, n.DB, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (1, 'T1', '1:UA')`)
		require.NoError(t, accounts.Verify(t.Context(), n.DB, "slack", 1, "T1:UA"))
	}
	return g
}

func exec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := d.ExecContext(t.Context(), q, args...)
	require.NoError(t, err, q)
}

// src is the source time of relay time at.
func (g *gate) src(at time.Time) time.Time { return g.srcAt.Add(at.Sub(simtest.T0)) }

// pass lets one hour go by in tickStep steps, each awake host ticking.
func (g *gate) pass(awake ...*simtest.Node) {
	for range time.Hour / tickStep {
		g.w.Advance(tickStep)
		for _, n := range awake {
			n.Tick()
		}
	}
}

// fakeLLM is the model every world shares: a fixed answer, the prompt it
// was given kept per briefing date (so the test compares what each host
// asked from its replicated data), and the llm_calls row the daemon's
// ledger sink writes for the call, its id fixed by the date (so both
// worlds name a call alike).
type fakeLLM struct {
	g    *gate
	host string
	d    *db.DB
	date string
}

func (f fakeLLM) Generate(_ context.Context, system, user, _ string) (string, *digest.Usage, string, error) {
	f.g.calls[f.host]++
	f.g.asked[f.date] = system + "\n---\n" + user
	tokens := llmusage.Tokens{Input: 100, Output: 50}
	err := f.d.InsertLLMCalls([]llmusage.Call{{
		CallID: "fake-briefing-" + f.date, At: f.g.w.Now().UTC().Format(time.RFC3339),
		Surface: "watchtower", Purpose: "briefing.daily", Process: "daemon",
		Provider: "fake", Model: "fake-model", Tokens: tokens, DurationMS: 1, OK: true,
	}})
	require.NoError(f.g.t, err)
	return briefingAnswer, &digest.Usage{Tokens: tokens}, "fake-session", nil
}

const briefingAnswer = `{
	"attention": [{"text": "Answer the release question", "source_type": "people", "source_id": "1:UB", "priority": "high", "reason": "asked twice"}],
	"your_day": [{"text": "Review the deploy checklist", "track_id": 0, "priority": "medium", "status": "active", "ownership": "mine"}],
	"what_happened": [],
	"team_pulse": [{"text": "Bob drives the release", "user_id": "1:UB", "signal_type": "highlight", "detail": "busy channel"}],
	"coaching": [{"text": "Follow up with Bob", "related_user_id": "1:UB", "category": "process"}]
}`

// syncSource is the fake Slack source's hour h, as a sync writes it: the
// directory (an upsert that changes nothing after the first time) and two
// messages, a mention of the owner in a channel and a DM.
func (g *gate) syncSource(d *sql.DB, h int) {
	t := g.t
	// synced_at is unix seconds on the sync's clock, the source's.
	now := float64(g.src(g.w.Now()).Unix())
	exec(t, d, `INSERT OR IGNORE INTO users (id, name) VALUES ('1:UA', 'owner'), ('1:UB', 'bob')`)
	exec(t, d, `INSERT OR IGNORE INTO channels (id, name, type) VALUES ('1:C1', 'release', 'public')`)
	exec(t, d, `INSERT OR IGNORE INTO channels (id, name, type, dm_user_id) VALUES ('1:D1', 'bob', 'dm', '1:UB')`)
	at := g.src(g.w.Now()).Add(-10 * time.Minute)
	ts := fmt.Sprintf("%d.%06d", at.Unix(), h)
	// One source an hour, a mention on even hours and a DM on odd ones: the
	// Inbox surfaces each run's (channel, thread) groups in Go map order
	// (createItemsFromCandidates), so two groups in one run would number
	// their items differently in the awake and the night run.
	if h%2 == 0 {
		exec(t, d, `INSERT INTO messages (channel_id, ts, user_id, text, permalink, synced_at) VALUES (?, ?, '1:UB', ?, ?, ?)`,
			"1:C1", ts, fmt.Sprintf("<@UA> hour %d: is the release on?", h), fmt.Sprintf("https://example.com/p/c1/%d", h), now)
		return
	}
	exec(t, d, `INSERT INTO messages (channel_id, ts, user_id, text, permalink, synced_at) VALUES (?, ?, '1:UB', ?, ?, ?)`,
		"1:D1", ts, fmt.Sprintf("hour %d: got a minute?", h), fmt.Sprintf("https://example.com/p/d1/%d", h), now)
}

// phase is the daemon's hourly cycle on n: sync, Inbox, and the briefing
// at its hour, each with the settings n's config.yaml holds now.
func (g *gate) phase(n *simtest.Node, id string, h int) {
	t := g.t
	cfg, err := config.Load(g.cfg[id])
	require.NoError(t, err)
	require.True(t, cfg.Inbox.Enabled && cfg.Briefing.Enabled, "%s at hour %d runs with the briefing and Inbox on", id, h)
	ran := n.Phase(func(*sql.DB) {
		g.syncSource(n.DB, h)
		p := inbox.New(n.Store, cfg, nil, g.logger)
		p.SetSyncResult(g.src(g.w.Now()), nil)
		_, _, err := p.Run(t.Context())
		require.NoError(t, err)
		date := ""
		switch {
		case h == day1Briefing:
			date = day1
		case h >= day2Briefing:
			date = day2
		}
		if date != "" {
			_, err := briefing.New(n.Store, cfg, fakeLLM{g: g, host: id, d: n.Store, date: date}, g.logger).RunForDate(t.Context(), date)
			require.NoError(t, err)
		}
	})
	require.True(t, ran, "%s holds the lease at hour %d", id, h)
	n.Tick() // ship what the phase wrote
}

// owner applies the owner's own edits of hour h on n (outside a phase:
// owner state of JournalOwner rows is edited on either host).
func (g *gate) owner(n *simtest.Node, h int) {
	now := g.w.Now().UTC().Format("2006-01-02 15:04:05")
	switch h {
	case readHour:
		exec(g.t, n.DB, `UPDATE briefings SET read_at = ? WHERE date = ?`, now, day1)
	case dismissHour:
		exec(g.t, n.DB, `UPDATE inbox_items SET status = 'dismissed', updated_at = ? WHERE channel_id = '1:D1' AND status = 'pending'`, now)
	}
}

// runAwake is the Mac that never slept: it holds through all hours. The
// Pi is linked but never ticks, so the lease stays the Mac's.
func runAwake(t *testing.T, srcAt time.Time) *gate {
	g := newGate(t, srcAt)
	g.mac.Tick()
	for h := range gateHours {
		g.pass(g.mac)
		g.owner(g.mac, h)
		g.phase(g.mac, mac, h)
	}
	return g
}

// runNight is the same day with the Mac asleep from sleepFrom to wakeAt.
func runNight(t *testing.T, srcAt time.Time) *gate {
	g := newGate(t, srcAt)
	g.mac.Tick()
	g.pi.Tick()
	for h := range gateHours {
		switch {
		case h < sleepFrom:
			g.pass(g.mac, g.pi)
			g.owner(g.mac, h)
			g.phase(g.mac, mac, h)
		case h < wakeAt:
			g.pass(g.pi)
			if h == sleepFrom {
				_, held := g.pi.Host.HeldNow()
				require.True(t, held, "the Pi took the lease while the Mac sleeps")
				assert.Equal(t, inboxCursor(t, g.mac.DB), inboxCursor(t, g.pi.DB), "the Pi took over the Mac's Inbox watermark")
			}
			g.owner(g.pi, h)
			g.phase(g.pi, pi, h)
		default:
			// The Mac wakes: it pulls and applies the night's journal,
			// asks for the lease back and takes it when the Pi releases.
			g.pass(g.pi, g.mac)
			for range 6 {
				if _, ok := g.mac.Host.HeldNow(); ok {
					break
				}
				g.mac.Tick()
				g.pi.Tick()
			}
			_, held := g.mac.Host.HeldNow()
			require.True(t, held, "the Mac took the lease back at its wake")
			_, piHeld := g.pi.Host.HeldNow()
			require.False(t, piHeld, "the Pi let the lease go")
			assert.Equal(t, inboxCursor(t, g.pi.DB), inboxCursor(t, g.mac.DB), "the Mac took over the Pi's Inbox watermark")
			g.owner(g.mac, h)
			calls := g.calls[mac]
			g.phase(g.mac, mac, h)
			assert.Equal(t, calls, g.calls[mac], "no second briefing pass after the return")
		}
	}
	g.pi.Tick() // the Pi takes in the Mac's morning rows too
	return g
}

// TestAOHPhase1Gate_NightRunEqualsAwakeMac is the Phase 1 gate.
func TestAOHPhase1Gate_NightRunEqualsAwakeMac(t *testing.T) {
	srcAt := time.Now().Add(-25 * time.Hour).Truncate(time.Hour)
	// The masks below tell the database's wall stamps from the simulated
	// day's by date: the whole simulated day lies before the test started.
	require.True(t, simtest.T0.Add(gateHours*time.Hour).Before(wallFrom), "relay time must precede the wall clock")
	awake := runAwake(t, srcAt)
	night := runNight(t, srcAt)

	// The night ran where it should: the Pi made day 2's briefing and the
	// Inbox items of the night hours; the Mac called the model for day 1.
	assert.Equal(t, map[string]int{mac: 2}, awake.calls)
	assert.Equal(t, map[string]int{mac: 1, pi: 1}, night.calls)
	piCfg, err := config.Load(night.cfg[pi])
	require.NoError(t, err)
	assert.True(t, piCfg.Briefing.Enabled && piCfg.Inbox.Enabled, "the config record turned the Pi's briefing and Inbox on")
	assert.Equal(t, 5, piCfg.Briefing.Hour, "the owner's briefing hour reached the Pi")
	// The Pi built day 2's briefing from what the journal brought it: the
	// same prompt an awake Mac gave the model.
	require.Contains(t, awake.asked[day2], "hour 21")
	assert.Equal(t, awake.asked[day2], night.asked[day2], "the Pi asked what an awake Mac asks")

	// llm_calls counts each call once, on the Mac and on the Pi alike.
	for _, n := range []*simtest.Node{night.mac, night.pi, awake.mac} {
		assert.Equal(t, []string{"fake-briefing-" + day1, "fake-briefing-" + day2}, callIDs(t, n.DB))
	}
	// host is each ledger's own view: '' for its own calls, the writer's id
	// for a peer's.
	hostOf := func(d *sql.DB, date string) string {
		return one(t, d, `SELECT host FROM llm_calls WHERE call_id = ?`, "fake-briefing-"+date)
	}
	assert.Equal(t, []string{"", pi}, []string{hostOf(night.mac.DB, day1), hostOf(night.mac.DB, day2)}, "the Mac's ledger")
	assert.Equal(t, []string{mac, ""}, []string{hostOf(night.pi.DB, day1), hostOf(night.pi.DB, day2)}, "the Pi's ledger")

	morning := state(t, night.mac.DB)
	require.NotEmpty(t, morning["inbox_items"])
	require.NotEmpty(t, morning["briefings"])
	// The journal carries every shipped column as it was written: the Mac
	// and the Pi hold the same rows, wall-clock stamps included.
	assert.Equal(t, state(t, night.pi.DB, stateVerbatim), state(t, night.mac.DB, stateVerbatim), "Mac and Pi agree in the morning")
	// The morning equals a Mac that stayed awake.
	assert.Equal(t, state(t, awake.mac.DB), morning, "the night run equals an awake Mac")
}

// callIDs lists d's llm_calls call ids with one entry per row.
func callIDs(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.QueryContext(t.Context(), `SELECT call_id FROM llm_calls ORDER BY call_id`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// inboxCursor is d's Inbox watermark, which travels as a projection.
func inboxCursor(t *testing.T, d *sql.DB) string {
	t.Helper()
	return one(t, d, `SELECT COALESCE(CAST(inbox_last_processed_ts AS TEXT), '') FROM workspace`)
}

func one(t *testing.T, d *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	require.NoError(t, d.QueryRowContext(t.Context(), q, args...).Scan(&s))
	return s
}

// stateMode says which values state masks.
type stateMode int

const (
	// stateCompare masks the values that legitimately differ between two
	// separate runs of the same day: stamps the database takes from the
	// wall clock (DEFAULT CURRENT_TIMESTAMP and the like), which no fake
	// clock reaches.
	stateCompare stateMode = iota
	// stateVerbatim masks no stamp: two hosts of one run hold the very
	// values the journal shipped, wall stamps included (hostColumns and
	// JSON key order aside).
	stateVerbatim
)

// hostColumns are shipped columns whose value is each host's own view, not
// the day's: a HostScoped row's local id, and its host (” for a row this
// host wrote, the writer's id for a peer's; checked separately).
var hostColumns = map[string][]string{
	"llm_calls": {"id", "host"},
}

// wallFrom is when the test started on the wall clock: a stamp at or after
// it was taken by the database, not by the simulated day.
var wallFrom = time.Now().Add(-time.Minute)

// state is d's replicated tables through the journal allow-list: for each
// table that travels between the hosts, its shippable rows (the spec's
// Where) and only its allow-listed columns, sorted; empty tables left out.
// JSON text is compared as JSON: the journal's scrub of a JSON column
// re-encodes it (keys sorted), which keeps its meaning.
func state(t *testing.T, d *sql.DB, mode ...stateMode) map[string][]string {
	t.Helper()
	m := stateCompare
	if len(mode) > 0 {
		m = mode[0]
	}
	out := map[string][]string{}
	for _, table := range slices.Sorted(maps.Keys(journal.Tables)) {
		spec, _ := journal.Spec(table)
		if spec.Class != journal.Journal && spec.Class != journal.JournalOwner && spec.Class != journal.HostScoped {
			continue
		}
		var cols []string
		for _, c := range spec.Columns {
			if !slices.Contains(hostColumns[table], c) {
				cols = append(cols, `"`+c+`"`)
			}
		}
		where := spec.Where
		if where == "" {
			where = "1"
		}
		// Identifiers come from journal.Tables, a fixed allow-list.
		got := stateRows(t, d, `SELECT `+strings.Join(cols, ", ")+` FROM "`+table+`" WHERE `+where, cols, m)
		if len(got) > 0 {
			slices.Sort(got)
			out[table] = got
		}
	}
	// The account and workspace watermarks travel as projections of
	// host-local rows: their projected columns must agree as well.
	for _, p := range journal.Projections {
		var cols []string
		if p.KeyColumns != "" {
			for _, c := range strings.Split(p.KeyColumns, ",") {
				cols = append(cols, `"`+c+`"`)
			}
		}
		for _, c := range p.Columns {
			cols = append(cols, `"`+c+`"`)
		}
		if got := stateRows(t, d, `SELECT `+strings.Join(cols, ", ")+` FROM "`+p.Table+`"`, cols, m); len(got) > 0 {
			slices.Sort(got)
			out["projection:"+p.Table] = got
		}
	}
	return out
}

// stateRows renders each row of q as "col=value | …".
func stateRows(t *testing.T, d *sql.DB, q string, cols []string, m stateMode) []string {
	t.Helper()
	rows, err := d.QueryContext(t.Context(), q)
	require.NoError(t, err, q)
	defer rows.Close()
	var got []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		require.NoError(t, rows.Scan(ptrs...))
		parts := make([]string, len(cols))
		for i, v := range vals {
			parts[i] = cols[i] + "=" + normValue(v, m)
		}
		got = append(got, strings.Join(parts, " | "))
	}
	require.NoError(t, rows.Err())
	return got
}

// normValue renders one column value for state.
func normValue(v any, m stateMode) string {
	switch x := v.(type) {
	case nil:
		return "NULL"
	case []byte:
		v = string(x)
	}
	s, ok := v.(string)
	if !ok {
		return fmt.Sprint(v)
	}
	if m == stateCompare {
		for _, layout := range []string{time.RFC3339Nano, time.DateTime} {
			if at, err := time.Parse(layout, s); err == nil && !at.Before(wallFrom) {
				return "<wall>"
			}
		}
	}
	if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
		var j any
		if json.Unmarshal([]byte(s), &j) == nil {
			b, err := json.Marshal(j)
			if err == nil {
				return string(b)
			}
		}
	}
	return fmt.Sprintf("%q", s)
}

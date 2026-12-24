package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/dpop"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub"
	"watchtower/internal/hub/transport"
)

// writeJSONFile writes v into dir/name, the daemon's side in these tests.
func writeJSONFile(t *testing.T, dir, name string, v any) {
	t.Helper()
	buf, err := json.Marshal(v)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), buf, 0o600))
}

// unlinkedTicker is a settings ticker that notes the end of the link.
type unlinkedTicker struct{ told bool }

func (*unlinkedTicker) Tick(context.Context, transport.Transport) error { return nil }
func (u *unlinkedTicker) Unlinked()                                     { u.told = true }

func setUnlinkStep(t *testing.T, dir, step string) {
	t.Helper()
	st, ok, err := link.Load(dir)
	require.NoError(t, err)
	require.True(t, ok)
	st.Unlinking.Step = step
	writeJSONFile(t, dir, link.StateFileName, st)
}

func writeRemoved(t *testing.T, dir string, es ...link.RemovedEntry) {
	t.Helper()
	writeJSONFile(t, dir, link.RemovedFileName, map[string]any{"version": 1, "removed": es})
}

// unlinkDaemonWriter hands each printed line to on, the fake daemon, which moves
// the removal on in the same goroutine (no race with the poll).
type unlinkDaemonWriter struct {
	buf bytes.Buffer
	on  func(line string)
}

func (w *unlinkDaemonWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	for _, l := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		w.on(l)
	}
	return len(p), nil
}

// TestAOHUnlinkStreamFollowsTheDaemon: `aoh unlink --json --stream` records
// the request and prints the daemon's progress as T29's contract says, one
// line per change — the hand-back step and its lease expiry, the removal
// step waiting for the relay, a failed step (not the end), the drop — then
// done with the removed entry of this link (not another's). Without
// --stream only done is printed; the text form names the host.
func TestAOHUnlinkStreamFollowsTheDaemon(t *testing.T) {
	orig := aohUnlinkPoll
	aohUnlinkPoll = time.Millisecond
	t.Cleanup(func() { aohUnlinkPoll = orig })
	until := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	removedAt := until.Add(time.Minute)

	run := func(t *testing.T, asJSON, stream bool) string {
		dir := aohHubDir(t, "")
		w := &unlinkDaemonWriter{}
		w.on = func(l string) {
			switch {
			case strings.Contains(l, `"handback"`), strings.HasPrefix(l, "Bringing back"):
				writeJSONFile(t, dir, link.ProgressFileName, link.Progress{Step: link.StepHandback, WaitUntil: until})
			case strings.Contains(l, `"waiting"`), strings.HasPrefix(l, "Waiting for the always-on host"):
				setUnlinkStep(t, dir, link.StepRemoved)
				writeJSONFile(t, dir, link.ProgressFileName, link.Progress{Step: link.StepRemoved, WaitingRelay: true})
			case strings.Contains(l, `"waiting_relay"`), strings.HasPrefix(l, "Waiting for the relay"):
				writeJSONFile(t, dir, link.ProgressFileName, link.Progress{Step: link.StepRemoved, Err: "the relay refused the removal record"})
			case strings.Contains(l, `"error"`) && !strings.Contains(l, `"done"`), strings.HasPrefix(l, "Couldn't remove"):
				setUnlinkStep(t, dir, link.StepDrop)
			case strings.Contains(l, `"dropping"`), strings.HasPrefix(l, "Dropping"):
				require.NoError(t, os.Remove(filepath.Join(dir, link.StateFileName)))
				writeRemoved(t, dir, link.RemovedEntry{WorkspaceLinkID: "link-0", Role: link.RolePrimary, Name: "old", RemovedAt: removedAt},
					link.RemovedEntry{WorkspaceLinkID: "link-1", Role: link.RolePrimary, AOH: "hub-aoh", Name: "Pi in the hall",
						RemovedAt: removedAt, ZonePending: true})
			}
		}
		require.NoError(t, aohUnlink(t.Context(), dir, false, "", time.Now, &aohUnlinkOut{w: w, json: asJSON, stream: stream}))
		assert.NoFileExists(t, filepath.Join(dir, link.StateFileName))
		return w.buf.String()
	}

	t.Run("stream", func(t *testing.T) {
		got := run(t, true, true)
		assert.Equal(t, strings.Join([]string{
			`{"event":"step","step":"handback"}`,
			`{"event":"waiting","until":"2026-12-15T10:00:00Z"}`,
			`{"event":"step","step":"removing"}`,
			`{"event":"waiting_relay"}`,
			`{"event":"error","reason":"the relay refused the removal record"}`,
			`{"event":"step","step":"dropping"}`,
			`{"event":"done","ok":true,"removed":{"name":"Pi in the hall","removed_at":"2026-12-15T10:01:00Z"}}`,
		}, "\n")+"\n", got)
	})
	t.Run("json without stream prints done only", func(t *testing.T) {
		var b bytes.Buffer
		o := &aohUnlinkOut{w: &b, json: true}
		o.event(map[string]any{"event": "step", "step": "handback"}, "x")
		o.event(map[string]any{"event": "waiting_relay"}, "y")
		o.event(map[string]any{"event": "done", "ok": true}, "z")
		assert.Equal(t, `{"event":"done","ok":true}`+"\n", b.String())
	})
	t.Run("text", func(t *testing.T) {
		got := run(t, false, false)
		assert.True(t, strings.HasPrefix(got, "Removal recorded;"), got)
		assert.Contains(t, got, "Couldn't remove the host: the relay refused the removal record (the daemon retries)")
		assert.Contains(t, got, `Removed "Pi in the hall".`)
		assert.Contains(t, got, "--gone-for-good")
	})
}

// TestAOHUnlinkStreamSaysTheDaemonIsDown: with no daemon running the
// stream says so once (a stale progress file of the last daemon is not
// shown), then shows the step's progress again once a daemon runs.
func TestAOHUnlinkStreamSaysTheDaemonIsDown(t *testing.T) {
	orig := aohUnlinkPoll
	aohUnlinkPoll = time.Millisecond
	t.Cleanup(func() { aohUnlinkPoll = orig })
	dir := aohHubDir(t, "")
	writeJSONFile(t, dir, link.ProgressFileName, link.Progress{Step: link.StepHandback, Err: "stale"})
	down := true
	polls := 0
	w := &unlinkDaemonWriter{}
	w.on = func(l string) {
		switch {
		case strings.Contains(l, `"daemon_down"`):
			down = false
			writeJSONFile(t, dir, link.ProgressFileName, link.Progress{Step: link.StepHandback, WaitingRelay: true})
		case strings.Contains(l, `"waiting_relay"`):
			require.NoError(t, os.Remove(filepath.Join(dir, link.StateFileName)))
			writeRemoved(t, dir, link.RemovedEntry{WorkspaceLinkID: "link-1", Role: link.RolePrimary, Name: "Pi", RemovedAt: time.Now()})
		}
	}
	o := &aohUnlinkOut{w: w, json: true, stream: true, daemonDown: func() bool { polls++; return down }}
	require.NoError(t, aohUnlink(t.Context(), dir, false, "", time.Now, o))
	lines := strings.Split(strings.TrimSpace(w.buf.String()), "\n")
	require.Len(t, lines, 4, w.buf.String())
	assert.Equal(t, []string{`{"event":"step","step":"handback"}`, `{"event":"daemon_down"}`, `{"event":"waiting_relay"}`}, lines[:3])
	assert.NotContains(t, w.buf.String(), "stale")
	assert.Positive(t, polls)
}

// TestAOHUnlinkRefusals: each refusal is a done line with its class and a
// non-zero exit under --json; nothing is recorded.
func TestAOHUnlinkRefusals(t *testing.T) {
	done := func(t *testing.T, out string, class string) {
		t.Helper()
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(out)), &m), out)
		assert.Equal(t, "done", m["event"])
		assert.Equal(t, false, m["ok"])
		assert.Equal(t, class, m["error"])
		assert.NotEmpty(t, m["reason"])
	}
	exit1 := func(t *testing.T, err error) {
		t.Helper()
		var ec *exitCodeError
		require.True(t, errors.As(err, &ec), "%v", err)
		assert.Equal(t, 1, ec.code)
	}
	cases := []struct {
		name  string
		dir   func(t *testing.T) string
		gone  bool
		class string
	}{
		{"not linked", func(t *testing.T) string { return t.TempDir() }, false, "not_linked"},
		{"linking", func(t *testing.T) string { return aohHubDir(t, "pairing") }, false, "linking"},
		{"gone for good with nothing removed", func(t *testing.T) string { return t.TempDir() }, true, "not_removed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := tc.dir(t)
			var b bytes.Buffer
			err := aohUnlink(t.Context(), dir, tc.gone, "", time.Now, &aohUnlinkOut{w: &b, json: true, stream: true})
			exit1(t, err)
			done(t, b.String(), tc.class)
			if st, ok, _ := link.Load(dir); ok {
				assert.Nil(t, st.Unlinking, "a refusal records nothing")
			}
		})
	}

	t.Run("under an agent", func(t *testing.T) {
		hubShortDir(t)
		t.Setenv("CLAUDECODE", "1")
		out, err := runAOH(t, "", "unlink", "--json", "--stream")
		exit1(t, err)
		done(t, out, "refused")
	})
}

// TestAOHUnlinkGoneForGoodAfterRemoval: run after the removal (no link
// left), --gone-for-good marks the pending zone for deletion now; status
// shows the zone going at the removal time.
func TestAOHUnlinkGoneForGoodAfterRemoval(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	writeRemoved(t, dir, link.RemovedEntry{WorkspaceLinkID: "link-1", Role: link.RolePrimary, Name: "Pi in the hall", RemovedAt: at, ZonePending: true})

	v, err := readAOHStatusView(dir)
	require.NoError(t, err)
	require.Len(t, v.Removed, 1)
	assert.Equal(t, "2027-01-14T10:00:00Z", v.Removed[0].ZoneDeleteAt, "30 days after the removal")

	var b bytes.Buffer
	require.NoError(t, aohUnlink(t.Context(), dir, true, "", time.Now, &aohUnlinkOut{w: &b, json: true}))
	assert.Equal(t, `{"event":"done","gone_for_good":true,"ok":true}`+"\n", b.String())
	es, err := link.LoadRemoved(dir)
	require.NoError(t, err)
	require.Len(t, es, 1)
	assert.True(t, es[0].GoneForGood)

	v, err = readAOHStatusView(dir)
	require.NoError(t, err)
	assert.False(t, v.Linked)
	assert.Equal(t, []aohRemovedView{{WorkspaceLinkID: "link-1", Role: link.RolePrimary, Name: "Pi in the hall", RemovedAt: "2026-12-15T10:00:00Z",
		ZoneDeleteAt: "2026-12-15T10:00:00Z", GoneForGood: true}}, v.Removed)

	// A second run has nothing left to mark.
	b.Reset()
	exitErr := aohUnlink(t.Context(), dir, true, "", time.Now, &aohUnlinkOut{w: &b, json: true})
	require.Error(t, exitErr)
	assert.Contains(t, b.String(), `"error":"not_removed"`)
}

// TestAOHUnlinkGoneForGoodPicksOneHost: with two removed hosts, --link
// marks only the named one, so the other's zone keeps its 30 days; an
// unknown id marks nothing.
func TestAOHUnlinkGoneForGoodPicksOneHost(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	writeRemoved(t, dir,
		link.RemovedEntry{WorkspaceLinkID: "link-1", Role: link.RolePrimary, Name: "Pi in the hall", RemovedAt: at, ZonePending: true},
		link.RemovedEntry{WorkspaceLinkID: "link-2", Role: link.RolePrimary, Name: "Cloud", RemovedAt: at, ZonePending: true})

	var b bytes.Buffer
	require.Error(t, aohUnlink(t.Context(), dir, true, "link-9", time.Now, &aohUnlinkOut{w: &b, json: true}))
	assert.Contains(t, b.String(), `"error":"not_removed"`)

	b.Reset()
	require.NoError(t, aohUnlink(t.Context(), dir, true, "link-2", time.Now, &aohUnlinkOut{w: &b, json: true}))
	es, err := link.LoadRemoved(dir)
	require.NoError(t, err)
	gone := map[string]bool{}
	for _, e := range es {
		gone[e.WorkspaceLinkID] = e.GoneForGood
	}
	assert.Equal(t, map[string]bool{"link-1": false, "link-2": true}, gone)
}

// TestAOHUnlinkGoneForGoodLinkLeavesTheLiveLink: with a host linked again,
// --link marks only the named removed host; the live link is never asked
// to unlink, not even when --link names it.
func TestAOHUnlinkGoneForGoodLinkLeavesTheLiveLink(t *testing.T) {
	dir := aohHubDir(t, "") // live: link-1
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	writeRemoved(t, dir, link.RemovedEntry{WorkspaceLinkID: "link-0", Role: link.RolePrimary, Name: "Old Pi", RemovedAt: at, ZonePending: true})

	var b bytes.Buffer
	require.NoError(t, aohUnlink(t.Context(), dir, true, "link-0", time.Now, &aohUnlinkOut{w: &b, json: true}))
	assert.Equal(t, `{"event":"done","gone_for_good":true,"ok":true}`+"\n", b.String())
	es, err := link.LoadRemoved(dir)
	require.NoError(t, err)
	require.Len(t, es, 1)
	assert.True(t, es[0].GoneForGood)

	b.Reset()
	require.Error(t, aohUnlink(t.Context(), dir, true, "link-1", time.Now, &aohUnlinkOut{w: &b, json: true}))
	assert.Contains(t, b.String(), `"error":"not_removed"`)
	st, ok, err := link.Load(dir)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Nil(t, st.Unlinking, "the live link was asked to unlink")
}

// TestAOHUnlinkGoneForGoodSweptBeforeThePoll: a removal marked gone for
// good makes the zone due at the drop; the daemon's sweep may delete it and
// its entry before the CLI's poll reads the drop. That is a success, not
// "the link changed", also when the mark was set on the row meanwhile
// (--link from another terminal) and not with this request; a link made
// again in the meantime still fails.
func TestAOHUnlinkGoneForGoodSweptBeforeThePoll(t *testing.T) {
	req := link.State{WorkspaceLinkID: "link-1", Role: link.RolePrimary, Unlinking: &link.Unlinking{Step: link.StepDrop, GoneForGood: true}}
	var b bytes.Buffer
	require.NoError(t, aohUnlinkDone(t.TempDir(), req, &aohUnlinkOut{w: &b, json: true}))
	assert.Equal(t, `{"event":"done","gone_for_good":true,"ok":true}`+"\n", b.String())

	req.Unlinking.GoneForGood = false
	b.Reset()
	require.NoError(t, aohUnlinkDone(t.TempDir(), req, &aohUnlinkOut{w: &b, json: true}))
	assert.Equal(t, `{"event":"done","gone_for_good":true,"ok":true}`+"\n", b.String())

	b.Reset()
	require.Error(t, aohUnlinkDone(aohHubDir(t, ""), req, &aohUnlinkOut{w: &b, json: true}))
	assert.Contains(t, b.String(), `"error":"failed"`)
}

// TestAOHUnlinkStatusShowsTheRemoval: `aoh status --json` carries the
// recorded step while the removal runs and the removed entries after it;
// `hub status` on a removed AOH says so (aoh_removed), and a suspicion is
// named but not a removal.
func TestAOHUnlinkStatusShowsTheRemoval(t *testing.T) {
	dir := aohHubDir(t, "")
	_, err := link.RequestUnlink(t.Context(), dir, false, time.Now())
	require.NoError(t, err)
	v, err := readAOHStatusView(dir)
	require.NoError(t, err)
	require.NotNil(t, v.Unlinking)
	assert.Equal(t, link.StepHandback, v.Unlinking.Step)
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"unlinking":{"step":"handback"`)

	// A host removed as an AOH once and linked again: the old removal is
	// not shown next to the new link; a primary's pending zone still is.
	writeRemoved(t, dir, link.RemovedEntry{WorkspaceLinkID: "old-link", Role: link.RoleAOH, RemovedAt: time.Now()},
		link.RemovedEntry{WorkspaceLinkID: "older-link", Role: link.RolePrimary, RemovedAt: time.Now(), ZonePending: true})
	v, err = readAOHStatusView(dir)
	require.NoError(t, err)
	require.Len(t, v.Removed, 1)
	assert.Equal(t, link.RolePrimary, v.Removed[0].Role)

	aoh := t.TempDir()
	removed, line := aohHubStatusNote(aoh, nil)
	assert.False(t, removed)
	assert.Empty(t, line)
	writeRemoved(t, aoh, link.RemovedEntry{WorkspaceLinkID: "link-1", Role: link.RoleAOH, RemovedAt: time.Now()})
	removed, line = aohHubStatusNote(aoh, nil)
	assert.True(t, removed)
	assert.Contains(t, line, "This host was removed from the workspace.")

	removed, line = aohHubStatusNote(t.TempDir(), &hub.AOHStatus{Reasons: []string{hub.AOHReasonRemovedSuspected}})
	assert.False(t, removed, "a suspicion is no removal")
	assert.Contains(t, line, "removed_suspected")
}

// TestAOHUnlinkDropFiles: the drop removes the status block on either role
// and the DPoP key and the sign-in flows on the AOH only; a missing file is
// no error.
func TestAOHUnlinkDropFiles(t *testing.T) {
	for _, role := range []string{link.RolePrimary, link.RoleAOH} {
		dir := t.TempDir()
		for _, n := range []string{hub.AOHStatusFileName, dpop.KeyFileName} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o600))
		}
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "oauth"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "oauth", "flow.json"), []byte("{}"), 0o600))
		require.NoError(t, aohDropFiles(dir, role))
		assert.NoFileExists(t, filepath.Join(dir, hub.AOHStatusFileName))
		if role == link.RoleAOH {
			assert.NoFileExists(t, filepath.Join(dir, dpop.KeyFileName))
			assert.NoDirExists(t, filepath.Join(dir, "oauth"), "no sign-in flow's verifier is kept")
		} else {
			assert.FileExists(t, filepath.Join(dir, dpop.KeyFileName), "the Mac's own DPoP key stays")
		}
		require.NoError(t, aohDropFiles(dir, role), "again: nothing to remove")
	}
}

// TestAOHRunnerStopsAfterUnlink: a removal recorded at its last step is
// carried out by the runner's first tick; the runner then stops on its
// own (the daemon's ctx still live): the lease is unset (the gate runs the
// phases as unlinked again), the runner flock is free for a later link's
// runner, and the link's files are gone with the removed entry left.
func TestAOHRunnerStopsAfterUnlink(t *testing.T) {
	f := newRunnerFixture(t)
	_, err := link.RequestUnlink(t.Context(), f.dir, false, time.Now())
	require.NoError(t, err)
	setUnlinkStep(t, f.dir, link.StepDrop)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel() // done stays open after an unlink: nothing to wait for
	s := f.starter(ctx)
	s.oauth = func(oauth.Zone) *oauth.Host { return &oauth.Host{} }
	s.workspaceDir = t.TempDir()
	settings := &unlinkedTicker{}
	s.settings = func(string, string, oauth.Keys) host.Ticker { return settings }
	require.NoError(t, s.start())

	require.Eventually(t, func() bool { return !s.started.Load() }, 30*time.Second, 10*time.Millisecond, "the runner did not stop")
	assert.True(t, settings.told, "the settings of a primary hold nothing any more")
	assert.NoFileExists(t, filepath.Join(f.dir, link.StateFileName))
	assert.NoFileExists(t, filepath.Join(f.dir, peer.KeyRingFileName))
	es, err := link.LoadRemoved(f.dir)
	require.NoError(t, err)
	require.Len(t, es, 1)
	assert.Equal(t, "link-1", es[0].WorkspaceLinkID)
	assert.True(t, f.d.AutomationsWriter()(), "unlinked: the phases run")
	require.Eventually(t, func() bool {
		unlock, ok, err := fsutil.TryLockFile(filepath.Join(f.dir, aohRunnerLockName))
		if err != nil || !ok {
			return false
		}
		unlock()
		return true
	}, 10*time.Second, 10*time.Millisecond, "the runner flock is let go")
	select {
	case <-s.done:
		t.Fatal("done closes only when the daemon stops")
	default:
	}
}

// TestAOHUnlinkDaemonOfTheBoundWorkspace: the daemon probe of `aoh unlink`
// is the one of the workspace the link's runner is bound to; --workspace
// (as sync's) only when none is bound.
func TestAOHUnlinkDaemonOfTheBoundWorkspace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("active_workspace: first\n"), 0o600))
	origC, origW := flagConfig, flagWorkspace
	t.Cleanup(func() { flagConfig, flagWorkspace = origC, origW })
	flagConfig, flagWorkspace = path, "second"
	dir := t.TempDir()
	cfg, err := aohUnlinkDaemonConfig(dir)
	require.NoError(t, err)
	assert.Equal(t, "second", cfg.ActiveWorkspace)
	require.NoError(t, os.WriteFile(filepath.Join(dir, host.BindFileName), []byte(`{"zone":"z","workspace":"work"}`), 0o600))
	cfg, err = aohUnlinkDaemonConfig(dir)
	require.NoError(t, err)
	assert.Equal(t, "work", cfg.ActiveWorkspace)
	// Bound, a --workspace the CLI could not use does not hide the probe.
	flagWorkspace = "../bad"
	cfg, err = aohUnlinkDaemonConfig(dir)
	require.NoError(t, err)
	assert.Equal(t, "work", cfg.ActiveWorkspace)
	// Bound, a config file that no longer parses does not hide it either:
	// the daemon's pid file needs only the workspace.
	require.NoError(t, os.WriteFile(path, []byte("active_workspace: [\n"), 0o600))
	cfg, err = aohUnlinkDaemonConfig(dir)
	require.NoError(t, err)
	assert.Equal(t, "work", cfg.ActiveWorkspace)
}

// TestAOHUnlinkGrantsRemoveTheRemoteConnections: the wipe's grants step
// removes every remote (http) MCP connection with its secret and keeps a
// local (stdio) one, which holds no sign-in of the host.
func TestAOHUnlinkGrantsRemoveTheRemoteConnections(t *testing.T) {
	d := writeActionsConfig(t)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	_, err = d.InsertExternalConnection(db.ExternalConnection{Name: "remote", Kind: "http", URL: "https://mcp.example.com/mcp"})
	require.NoError(t, err)
	_, err = d.InsertExternalConnection(db.ExternalConnection{Name: "local", Kind: "stdio", Command: "true"})
	require.NoError(t, err)
	// A stray --url on a local one (connections add takes it) keeps it local.
	_, err = d.InsertExternalConnection(db.ExternalConnection{Name: "local-url", Kind: "stdio", Command: "true", URL: "https://x.example.com"})
	require.NoError(t, err)
	var w bytes.Buffer
	require.NoError(t, aohRevokeGrants(t.Context(), cfg, d, &w))
	left, err := d.ListExternalConnections()
	require.NoError(t, err)
	names := []string{}
	for _, c := range left {
		names = append(names, c.Name)
	}
	assert.ElementsMatch(t, []string{"local", "local-url"}, names)
}

// TestAOHUnlinkGrantsNoRemovalOnASpentTick: with less than aohGrantTimeout
// of the tick left no further grant starts (its token would go unrevoked);
// the first always does, and the next tick removes the rest.
func TestAOHUnlinkGrantsNoRemovalOnASpentTick(t *testing.T) {
	d := writeActionsConfig(t)
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	for _, name := range []string{"one", "two"} {
		_, err = d.InsertExternalConnection(db.ExternalConnection{Name: name, Kind: "http", URL: "https://mcp.example.com/" + name})
		require.NoError(t, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), aohGrantTimeout/2)
	defer cancel()
	var w bytes.Buffer
	require.ErrorContains(t, aohRevokeGrants(ctx, cfg, d, &w), "1 grant(s) left for the next tick")
	left, err := d.ListExternalConnections()
	require.NoError(t, err)
	require.Len(t, left, 1)
	require.NoError(t, aohRevokeGrants(t.Context(), cfg, d, &w))
	left, err = d.ListExternalConnections()
	require.NoError(t, err)
	assert.Empty(t, left)
}

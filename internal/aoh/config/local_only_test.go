package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	wtconfig "watchtower/internal/config"
	"watchtower/internal/hub/transport"
)

const (
	acme       = "active_workspace: acme\n"
	keepsSlack = acme + "ai:\n  local_only:\n    enabled: true\n    model: qwen\n    on_battery: true\n    sources: [slack, email]\n"
	keepsNone  = acme + "ai:\n  local_only:\n    enabled: false\n    model: qwen\n    sources: [slack, email]\n"
	markerFile = ".local-only"
)

// aohKeeps is On This Mac Only as the AOH's guard reads it, in a process that
// has not read it before.
func aohKeeps(t *testing.T, w *world) wtconfig.LocalOnlyConfig {
	t.Helper()
	path := w.aoh.env.ConfigPath
	ai, _, err := wtconfig.ReadLocalOnly(path, wtconfig.LocalOnlyMarked(path))
	require.NoError(t, err)
	return ai.LocalOnly
}

// aohHeld says that the AOH's guard cannot tell what may leave the host, so it
// lets nothing out.
func aohHeld(w *world) bool {
	path := w.aoh.env.ConfigPath
	_, _, err := wtconfig.ReadLocalOnly(path, wtconfig.LocalOnlyMarked(path))
	return err != nil
}

func TestAOHConfigCarriesLocalOnly(t *testing.T) {
	w := newWorld(t)
	restarts := 0
	w.app.Restart = func(string) { restarts++ }
	writeFile(t, w.mac.env.ConfigPath, keepsSlack+"  ollama_url: http://localhost:1\n")
	writeFile(t, w.aoh.env.ConfigPath, acme+"ai:\n  ollama_url: http://localhost:2\n")
	w.sync(t)
	assert.Equal(t, wtconfig.LocalOnlyConfig{Enabled: true, Sources: []string{"slack", "email"}, Model: "qwen"}, aohKeeps(t, w),
		"the power of the Mac says nothing about the AOH's")
	assert.FileExists(t, w.aoh.env.ConfigPath+markerFile)
	assert.Equal(t, 1, restarts)
	cfg, err := wtconfig.Load(w.aoh.env.ConfigPath)
	require.NoError(t, err)
	assert.Equal(t, "http://localhost:2", cfg.AI.OllamaURL, "each host has its own server")

	// Off arrives, and nothing holds the AOH afterwards, not even a file
	// that loses the section.
	writeFile(t, w.mac.env.ConfigPath, keepsNone)
	w.sync(t)
	assert.False(t, aohKeeps(t, w).Enabled)
	assert.NoFileExists(t, w.aoh.env.ConfigPath+markerFile)
	writeFile(t, w.aoh.env.ConfigPath, acme)
	assert.False(t, aohKeeps(t, w).Enabled)
}

func TestAOHConfigKeepsItsOwnBatteryChoice(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, keepsNone)
	writeFile(t, w.aoh.env.ConfigPath, keepsSlack)
	w.sync(t)
	got := aohKeeps(t, w)
	assert.True(t, got.OnBattery)
	assert.False(t, got.Enabled)
}

// Nothing ticked and nothing chosen are values of their own.
func TestAOHConfigCarriesLocalOnlyWithNothingTicked(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, acme+"ai:\n  local_only: {enabled: true, model: qwen, sources: []}\n")
	w.sync(t)
	got := aohKeeps(t, w)
	assert.True(t, got.Enabled)
	assert.Empty(t, got.Sources)
}

// A primary that never used the switch, or whose build does not know it,
// says nothing about it: the AOH keeps what it has.
func TestAOHConfigSilenceDoesNotLowerTheProtection(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, acme+"ai:\n  provider: codex\n")
	writeFile(t, w.aoh.env.ConfigPath, keepsSlack)
	rec, err := Build(t.Context(), w.mac.env, w.pub.AccountKeys)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"ai.provider": "codex"}, rec.Keys, "an older AOH refuses a key it does not know")
	w.sync(t)
	assert.True(t, aohKeeps(t, w).Covers("slack"))
}

// While the primary cannot read its setting, all else still arrives, a removed
// account above all. The AOH keeps an "on" it has and otherwise holds
// everything, an "off" of its own included, until the setting is repaired.
func TestAOHConfigDamagedLocalOnlyHoldsTheHostAndNothingElse(t *testing.T) {
	for name, damaged := range map[string]string{
		"section lost":  acme,
		"no switch":     acme + "ai:\n  local_only: {model: qwen, sources: [slack]}\n",
		"no sources":    acme + "ai:\n  local_only: {enabled: true, model: qwen}\n",
		"not a boolean": acme + "ai:\n  local_only: {enabled: perhaps, model: qwen, sources: [slack]}\n",
		"written twice": keepsSlack + "ai.local_only.enabled: false\n",
	} {
		for before, file := range map[string]string{"on": keepsSlack, "off": keepsNone, "nothing": acme} {
			t.Run(name+" over "+before, func(t *testing.T) {
				w := newWorld(t)
				slackSignIn(t, w.mac.d, 1)
				slackSignIn(t, w.aoh.d, 4)
				writeFile(t, w.aoh.env.ConfigPath, file)
				writeFile(t, w.mac.env.ConfigPath, damaged+"digest:\n  min_messages: 7\n")
				writeFile(t, w.mac.env.ConfigPath+markerFile, "")
				exec(t, w.mac.d, `UPDATE slack_accounts SET status = 'removed' WHERE id = 1`)
				w.sync(t)

				assert.Equal(t, []string{"slack:4"}, w.removed)
				cfg, err := wtconfig.Load(w.aoh.env.ConfigPath)
				require.NoError(t, err, "the daemon can start")
				assert.Equal(t, 7, cfg.Digest.MinMessages)
				if before == "on" {
					assert.True(t, aohKeeps(t, w).Covers("slack"))
				} else {
					assert.True(t, aohHeld(w))
				}

				writeFile(t, w.mac.env.ConfigPath, keepsSlack)
				w.sync(t)
				assert.True(t, aohKeeps(t, w).Covers("slack"), "the repaired setting arrives")
				writeFile(t, w.mac.env.ConfigPath, keepsNone)
				w.sync(t)
				assert.False(t, aohKeeps(t, w).Enabled)
				assert.NoFileExists(t, w.aoh.env.ConfigPath+markerFile)
			})
		}
	}
}

// The primary says once that its setting is damaged, and once that its
// config.yaml cannot be read at all, which no record can stand in for.
func TestAOHConfigLocalOnlyTroubleIsLoggedOnce(t *testing.T) {
	w := newWorld(t)
	count := func(text string) (n int) {
		for _, l := range w.logs {
			if strings.Contains(l, text) {
				n++
			}
		}
		return n
	}
	writeFile(t, w.mac.env.ConfigPath, acme)
	writeFile(t, w.mac.env.ConfigPath+markerFile, "")
	for range 3 {
		w.sync(t)
	}
	assert.Equal(t, 1, count("On This Mac Only"))

	saves := w.saves(t)
	writeFile(t, w.mac.env.ConfigPath, "inbox: [\n")
	for range 3 {
		w.sync(t)
	}
	assert.Equal(t, 1, count("parsing config"))
	assert.Equal(t, saves, w.saves(t))
}

// The primary owns the setting: what the AOH's own file says is put right on
// the next tick, though the record did not change.
func TestAOHConfigLocalOnlyIsComparedOnEveryTick(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, keepsSlack)
	w.sync(t)
	writeFile(t, w.aoh.env.ConfigPath, keepsNone)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	assert.True(t, aohKeeps(t, w).Covers("slack"))
}

// A marker left beside a file that says off would hold everything once the
// section is lost.
func TestAOHConfigLocalOnlyOffTakesALeftMarkerAway(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, keepsNone)
	w.sync(t)
	writeFile(t, w.aoh.env.ConfigPath+markerFile, "")
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	assert.NoFileExists(t, w.aoh.env.ConfigPath+markerFile)
}

// An "on" that cannot be written over an "off" holds everything in this
// process, and holds no removal up.
func TestAOHConfigLocalOnlyThatCannotBeWritten(t *testing.T) {
	w := newWorld(t)
	slackSignIn(t, w.mac.d, 1)
	slackSignIn(t, w.aoh.d, 4)
	writeFile(t, w.mac.env.ConfigPath, keepsNone)
	w.sync(t)
	require.False(t, aohKeeps(t, w).Enabled)

	writeFile(t, w.mac.env.ConfigPath, keepsSlack)
	exec(t, w.mac.d, `UPDATE slack_accounts SET status = 'removed' WHERE id = 1`)
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	dir := filepath.Dir(w.aoh.env.ConfigPath)
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	require.Error(t, w.app.Tick(t.Context(), w.f))
	assert.Equal(t, []string{"slack:4"}, w.removed)
	assert.True(t, aohHeld(w))
	st, err := readState(w.aoh.hub)
	require.NoError(t, err)
	assert.True(t, st.Partial, "not taken for applied")

	require.NoError(t, os.Chmod(dir, 0o700))
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	assert.True(t, aohKeeps(t, w).Covers("slack"), "it does not wait for the retry")
}

// Once no primary decides for this host any more, a write that failed for one
// holds nothing: the host's own file does.
func TestAOHConfigLocalOnlyHoldEndsWithTheRecord(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, w *world){
		"record deleted": func(t *testing.T, w *world) {
			_, err := w.f.Delete(t.Context(), w.zone, []transport.DeleteItem{{Name: peer.ConfigName}})
			require.NoError(t, err)
			require.NoError(t, w.app.Tick(t.Context(), w.f))
		},
		"unlinked": func(_ *testing.T, w *world) { w.app.Unlinked() },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			writeFile(t, w.mac.env.ConfigPath, keepsSlack)
			writeFile(t, w.aoh.env.ConfigPath, keepsNone)
			require.NoError(t, w.pub.Tick(t.Context(), w.saved))
			dir := filepath.Dir(w.aoh.env.ConfigPath)
			require.NoError(t, os.Chmod(dir, 0o500))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			require.Error(t, w.app.Tick(t.Context(), w.f))
			require.True(t, aohHeld(w))
			end(t, w)
			assert.False(t, aohKeeps(t, w).Enabled)
		})
	}
}

// Equal ticks leave the file and the marker alone and restart nothing, also in
// a daemon that started in between.
func TestAOHConfigLocalOnlyEqualTicksDoNothing(t *testing.T) {
	for name, setting := range map[string]string{"on": keepsSlack, "off": keepsNone, "unread": acme} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			restarts := 0
			w.app.Restart = func(string) { restarts++ }
			path := w.aoh.env.ConfigPath
			writeFile(t, w.mac.env.ConfigPath, setting)
			if name == "unread" {
				writeFile(t, w.mac.env.ConfigPath+markerFile, "")
			}
			writeFile(t, path, acme+"ai:\n  local_only: {enabled: "+map[bool]string{true: "false", false: "true"}[name != "off"]+
				", model: other, sources: [email]}\n")
			w.sync(t)
			require.Equal(t, 1, restarts)
			require.Equal(t, name == "unread", aohHeld(w))
			before, err := os.Stat(path)
			require.NoError(t, err)

			again := &Applier{Env: w.app.Env, HubDir: w.app.HubDir, Zone: w.app.Zone, Keys: w.app.Keys, Mapper: w.app.Mapper,
				Logf: w.app.Logf, Now: w.app.Now, Restart: w.app.Restart, RemoveAccount: w.app.RemoveAccount}
			for _, a := range []*Applier{w.app, w.app, again, again} {
				require.NoError(t, a.Tick(t.Context(), w.f))
			}
			after, err := os.Stat(path)
			require.NoError(t, err)
			assert.True(t, os.SameFile(before, after), "a write would replace the file")
			assert.Equal(t, 1, restarts)
			assert.Equal(t, name == "unread", aohHeld(w))
			_, err = os.Stat(path + markerFile)
			assert.Equal(t, name != "off", err == nil)
		})
	}
}

// What a newer primary may say and this build cannot write would leave a
// config.yaml the daemon does not start with.
func TestAOHConfigLocalOnlyFromANewerPrimaryHolds(t *testing.T) {
	for name, c := range map[string]wtconfig.LocalOnlyCopy{
		"a state":  {State: "sometimes", Model: "qwen"},
		"a source": {State: wtconfig.LocalOnlyOn, Model: "qwen", Sources: []string{"slack", "calls"}},
		"no model": {State: wtconfig.LocalOnlyOn, Sources: []string{"slack"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			writeFile(t, w.aoh.env.ConfigPath, keepsNone)
			_, err := wtconfig.WriteLocalOnlyCopy(w.aoh.env.ConfigPath, &c)
			require.NoError(t, err)
			_, err = wtconfig.Load(w.aoh.env.ConfigPath)
			require.NoError(t, err)
			assert.True(t, aohHeld(w))
		})
	}
}

// The protection does not wait for the other steps of the apply.
func TestAOHConfigLocalOnlyIsAppliedFirst(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, keepsSlack)
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(w.aoh.env.WorkspaceDir, "automations")))
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Error(t, w.app.Tick(t.Context(), w.f), "a linked recipe folder is refused")
	assert.True(t, aohKeeps(t, w).Covers("slack"))
}

// A config.yaml that cannot take the switch holds everything, until it can.
func TestAOHConfigLocalOnlyOverABrokenFile(t *testing.T) {
	w := newWorld(t)
	path := w.aoh.env.ConfigPath
	writeFile(t, w.mac.env.ConfigPath, keepsSlack)
	writeFile(t, path, "inbox: [\n")
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Error(t, w.app.Tick(t.Context(), w.f))
	require.True(t, aohHeld(w))

	writeFile(t, path, acme)
	w.clock = w.clock.Add(DefaultPartialRetry)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	assert.True(t, aohKeeps(t, w).Covers("slack"))
	writeFile(t, w.mac.env.ConfigPath, keepsNone)
	w.sync(t)
	assert.False(t, aohKeeps(t, w).Enabled)
	assert.NoFileExists(t, path+markerFile)
}

// An AOH of a build from before the switch still takes the record: the setting
// is a field it does not know, not a key it refuses.
func TestAOHConfigLocalOnlyDoesNotStopAnOlderBuild(t *testing.T) {
	for name, setting := range map[string]string{"on": keepsSlack, "off": keepsNone, "unread": acme} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			writeFile(t, w.mac.env.ConfigPath, setting+"digest:\n  min_messages: 7\n")
			if name == "unread" {
				writeFile(t, w.mac.env.ConfigPath+markerFile, "")
			}
			rec, err := Build(t.Context(), w.mac.env, w.pub.AccountKeys)
			require.NoError(t, err)
			plain, _, err := encode(rec)
			require.NoError(t, err)
			got, _, err := decode(plain)
			require.NoError(t, err)
			assert.Equal(t, map[string]string{"digest": "min_messages: 7"}, got.Keys)
			_, err = wtconfig.WriteKeys(w.aoh.env.ConfigPath, RecordKeyPaths, got.Keys) // the older Apply
			require.NoError(t, err)
		})
	}
}

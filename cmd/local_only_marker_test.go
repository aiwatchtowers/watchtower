package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
)

const markerSuffix = ".local-only"

// markerCases is the table the Desktop's LocalOnlyMarkerTests reads too.
func markerCases(t *testing.T) []markerCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "internal", "config", "testdata", "local_only_marker.json"))
	require.NoError(t, err)
	var fixture struct {
		Config, Marker string
		Cases          []markerCase
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.Equal(t, fixture.Config+markerSuffix, fixture.Marker)
	require.NotEmpty(t, fixture.Cases)
	return fixture.Cases
}

type markerCase struct {
	Name             string
	Config           *string
	Marked, Unmarked []string
	On               bool
	Folder           bool
}

// newFile is newConfigFile for the case.
func (tc markerCase) newFile(t *testing.T) {
	t.Helper()
	newConfigFile(t, tc.Config)
	if tc.Folder {
		require.NoError(t, os.Mkdir(flagConfig, 0o700))
	}
}

// newConfigFile points this process at a config file it has never read; nil =
// there is none.
func newConfigFile(t *testing.T, body *string) {
	t.Helper()
	old := flagConfig
	t.Cleanup(func() { flagConfig = old })
	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	if body != nil {
		require.NoError(t, os.WriteFile(flagConfig, []byte(*body), 0o600))
	}
}

func markOn(t *testing.T) {
	t.Helper()
	require.NoError(t, os.WriteFile(flagConfig+markerSuffix, nil, 0o600))
}

// forgetLocalOnly makes the next command run as a new process would, which has
// read no config file yet.
func forgetLocalOnly() {
	localOnlySeenOn.Delete(flagConfig)
}

func TestLocalOnlyMarker_WhatANewProcessKeepsHere(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range markerCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			tc.newFile(t)
			assert.ElementsMatch(t, tc.Unmarked, keptRawSources(), "no marker: as before")
			if tc.On {
				assert.FileExists(t, flagConfig+markerSuffix)
			} else {
				assert.NoFileExists(t, flagConfig+markerSuffix)
			}

			tc.newFile(t)
			markOn(t)
			assert.ElementsMatch(t, tc.Marked, keptRawSources(), "marker")
			assert.ElementsMatch(t, tc.Marked, tickedSources(currentLocalOnly()))
			assert.FileExists(t, flagConfig+markerSuffix, "no reader removes it")
		})
	}
}

func TestLocalOnlyMarker_SurvivesARestart(t *testing.T) {
	cfg, write := localOnlyConfig(t, slackTicked)
	emptyOllama(t)
	requireHeld(t, routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0))

	write("")
	forgetLocalOnly()
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	gen := routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0)
	requireHeld(t, gen)
	write(switchOff) // the owner's word, by hand
	requireCloud(t, gen)
	write("")
	requireHeld(t, gen)
}

// The commands that judge the config they loaded themselves take the marker
// into account too.
func TestLocalOnlyMarker_CommandsThatLoadTheConfigOnce(t *testing.T) {
	lost := "active_workspace: acme\n"
	newConfigFile(t, &lost)
	markOn(t)
	const kept = "are kept on this Mac"
	require.ErrorContains(t, runAsk(askCmd, []string{"what is new"}), kept)
	require.ErrorContains(t, runREPL(rootCmd, nil), kept)
}

// Reading "on" does not fail over the marker, and says so once.
func TestLocalOnlyMarker_AFailedWriteIsLoggedOnce(t *testing.T) {
	localOnlyConfig(t, slackTicked)
	require.NoError(t, os.Mkdir(flagConfig+".lock", 0o700)) // it cannot be opened as a file
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for range 3 {
		ai, err := localOnlySettings()
		require.NoError(t, err)
		assert.True(t, ai.LocalOnly.Covers("slack"))
	}
	assert.Equal(t, 1, strings.Count(out.String(), "marker"), out.String())
	assert.NoFileExists(t, flagConfig+markerSuffix)
}

func TestLocalOnlyMarker_NothingAppearsWhileNothingWasOn(t *testing.T) {
	aiLocalFixture(t, "")
	localOllama(t, "OK")
	aiLocalStatus(t)
	require.True(t, aiLocalSet(t, "--model", "qwen").Saved)
	require.True(t, aiLocalSet(t, "--enabled=false").Saved)
	assert.NoFileExists(t, flagConfig+markerSuffix)
}

func TestAILocalSet_OnlyAWrittenOffRemovesTheMarker(t *testing.T) {
	d, _ := aiLocalFixture(t, "")
	localOllama(t, "OK")
	require.True(t, aiLocalSet(t, "--enabled=true", "--model", "qwen", "--add-source", "slack").Saved)
	assert.FileExists(t, flagConfig+markerSuffix)
	require.True(t, aiLocalSet(t, "--on-battery=true").Saved)
	assert.FileExists(t, flagConfig+markerSuffix)

	require.NoError(t, d.MarkLocalWaiting("digest.channel", "", time.Now()))
	require.True(t, aiLocalSet(t, "--enabled=false").NeedsConfirmation)
	assert.FileExists(t, flagConfig+markerSuffix, "nothing was turned off yet")
	require.True(t, aiLocalSet(t, "--enabled=false", "--confirm-waiting", "1").Saved)
	assert.NoFileExists(t, flagConfig+markerSuffix)
}

// "enabled: false" by hand is off; the marker goes with the next write.
func TestAILocalSet_OffByHandLosesTheMarkerAtTheNextWrite(t *testing.T) {
	aiLocalFixture(t, section(false, "slack"))
	localOllama(t, "OK")
	markOn(t)
	assert.Equal(t, "off", aiLocalStatus(t).State)
	assert.FileExists(t, flagConfig+markerSuffix)
	require.True(t, aiLocalSet(t, "--add-source", "email").Saved)
	assert.NoFileExists(t, flagConfig+markerSuffix)
}

func TestAILocalSet_OnIsRefusedWithoutTheMarker(t *testing.T) {
	aiLocalFixture(t, section(false, "slack"))
	localOllama(t, "OK")
	before := configText(t)
	dir := filepath.Dir(flagConfig)
	require.NoError(t, os.WriteFile(flagConfig+".lock", nil, 0o600))
	require.NoError(t, os.Chmod(dir, 0o500)) // a folder nothing can be written to
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := runAILocal(t, "set", "--enabled=true")
	require.EqualError(t, err, "Couldn't turn this on: Watchtower can't write to its settings folder.")
	assert.Equal(t, before, configText(t))
}

func TestAILocal_AMissingFileIsRepairedFromTheScreen(t *testing.T) {
	aiLocalFixture(t, "")
	localOllama(t, "OK")
	markOn(t)
	require.NoError(t, os.Remove(flagConfig))
	st := aiLocalStatus(t)
	assert.Equal(t, "settings_unread", st.State)
	assert.True(t, st.Enabled)
	assert.Equal(t, []string{"slack", "email", "meetings"}, st.Sources)
	require.True(t, aiLocalSet(t, "--enabled=true", "--model", "qwen").Saved)
	assert.Equal(t, "ready", aiLocalStatus(t).State)
}

func TestLocalOnlyMarker_SlackLiveProbe(t *testing.T) {
	setupSlackLiveCLI(t, "ok")
	markOn(t)
	stdout, _, err := runRootCmd(t, []*cobra.Command{slackLiveProbeCmd}, "slack", "live", "probe", "--provider", "claude", "--json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"error_class":"local_only"`)
}

func TestLocalOnlyMarker_AIQuery(t *testing.T) {
	e := newComposeEnv(t, false)
	conv := e.newChat(t, "idea", "1")
	seedLocalTurn(t, e.d, conv)
	require.NoError(t, os.WriteFile(e.cfg+markerSuffix, nil, 0o600))
	evs := runQuery(t, query(t, "next question", ptr("next question"), "SYSTEM"), "ai", "query", "--config", e.cfg, "--db-path", e.dbPath,
		"--events", "v2", "--prompt-stdin", "--persist", "--conversation", fmt.Sprint(conv), "--turn", "t1")
	assert.Contains(t, eventsText(evs), localTurnsLine)
}

// A file that says on and has no list of sources is damaged: all of them are
// held, shown as ticked, and kept by the repair.
func TestAILocal_OnWithoutTheListIsDamaged(t *testing.T) {
	for name, list := range map[string]string{"no key": "", "no value": "    sources:\n"} {
		t.Run(name, func(t *testing.T) {
			d, _ := aiLocalFixture(t, "  local_only:\n    enabled: true\n    model: qwen\n"+list)
			localOllama(t, "OK")
			require.NoError(t, d.MarkLocalWaiting("meeting.recap", "1", time.Now()))
			st := aiLocalStatus(t)
			assert.Equal(t, "settings_unread", st.State)
			assert.Equal(t, []string{"slack", "email", "meetings"}, st.Sources)
			assert.True(t, aiLocalSet(t, "--enabled=false").NeedsConfirmation)
			assert.True(t, aiLocalSet(t, "--remove-source", "meetings").NeedsConfirmation)

			require.True(t, aiLocalSet(t, "--on-battery=true").Saved)
			assert.Equal(t, []string{"slack", "email", "meetings"}, savedLocalOnly(t).Sources)
			assert.Equal(t, "ready", aiLocalStatus(t).State)
		})
	}
}

// The first switch on writes the empty list, so it is not taken for damage.
func TestAILocalSet_TheFirstOnHasNothingTicked(t *testing.T) {
	for name, calls := range map[string][][]string{
		"screen: the model, then the switch": {{"--model", "qwen"}, {"--enabled=true"}},
		"one call":                           {{"--enabled=true", "--model", "qwen"}},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "")
			localOllama(t, "OK")
			for _, args := range calls {
				require.True(t, aiLocalSet(t, args...).Saved)
				assert.Contains(t, configText(t), "sources: []")
			}
			assert.Equal(t, "no_source", aiLocalStatus(t).State)
			assert.Empty(t, keptRawSources())
		})
	}
}

const offBrokenElsewhere = "ai:\n  workers: abc\n  local_only:\n    enabled: false\n    model: local-model\n    sources: [slack]\n"

// The switch was turned off in Settings, which removes the marker: a process
// that saw it on judges a later file as a new one would.
func TestLocalOnlySeenOn_ACleanOffForgetsIt(t *testing.T) {
	path := localOnlyConfigFile(t, tickedYAML(true, "slack"))
	require.Len(t, tickedSources(currentLocalOnly()), 1)
	require.NoError(t, os.WriteFile(path, []byte(tickedYAML(false, "slack")), 0o600))
	require.NoError(t, os.Remove(path+markerSuffix))
	require.Empty(t, tickedSources(currentLocalOnly()))
	require.NoError(t, os.WriteFile(path, []byte(offBrokenElsewhere), 0o600))
	assert.Empty(t, tickedSources(currentLocalOnly()))
}

// Any other file leaves it remembered, also one that says off in a file that
// does not load.
func TestLocalOnlySeenOn_NoOtherFileForgetsIt(t *testing.T) {
	files := map[string]string{"off, broken elsewhere": offBrokenElsewhere}
	for name, body := range notAnAnswer {
		files[name] = body
	}
	for name, body := range files {
		t.Run(name, func(t *testing.T) {
			path := localOnlyConfigFile(t, tickedYAML(true, "slack"))
			require.Len(t, tickedSources(currentLocalOnly()), 1)
			require.NoError(t, os.Remove(path+markerSuffix))
			require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
			require.Len(t, tickedSources(currentLocalOnly()), 3)
			require.NoError(t, os.WriteFile(path, nil, 0o600))
			assert.Len(t, tickedSources(currentLocalOnly()), 3)
		})
	}
	t.Run("missing", func(t *testing.T) {
		path := localOnlyConfigFile(t, tickedYAML(true, "slack"))
		require.Len(t, tickedSources(currentLocalOnly()), 1)
		require.NoError(t, os.Remove(path+markerSuffix))
		require.NoError(t, os.Remove(path))
		for range 2 {
			assert.Len(t, tickedSources(currentLocalOnly()), 3)
		}
	})
}

// Off, and another section keeps the file from loading: nothing is held, and
// the line names the file to correct, not the model or the server.
func TestAILocalStatus_OffAndBrokenElsewhere(t *testing.T) {
	seen := 0
	for _, tc := range markerCases(t) {
		if tc.Config == nil || len(tc.Unmarked) > 0 {
			continue
		}
		if _, err := config.LoadBytes([]byte(*tc.Config)); err == nil {
			continue
		}
		seen++
		t.Run(tc.Name, func(t *testing.T) {
			aiLocalFixture(t, "")
			localOllama(t, "OK")
			require.NoError(t, os.WriteFile(flagConfig, []byte(*tc.Config), 0o600))
			st := aiLocalStatus(t)
			assert.Equal(t, "off", st.State)
			assert.False(t, st.Enabled)
			assert.Equal(t, "Watchtower's settings can't be read. Open config.yaml and correct it.", st.Text)
			assert.True(t, st.FileBroken)
		})
	}
	assert.GreaterOrEqual(t, seen, 5)
}

// The flag is for that line alone.
func TestAILocalStatus_FileBrokenIsOnlyThatLine(t *testing.T) {
	for name, tc := range map[string]struct{ config, state string }{
		"off":                   {"ai:\n" + section(false, "slack"), "off"},
		"off, no model":         {"active_workspace: acme\n", "off"},
		"ready":                 {"ai:\n" + section(true, "slack"), "ready"},
		"on, broken elsewhere":  {"ai:\n" + section(true, "slack") + "sync: [broken\n", "settings_unread"},
		"on, a damaged section": {"ai:\n" + section(true, "jira"), "settings_unread"},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "")
			localOllama(t, "OK")
			require.NoError(t, os.WriteFile(flagConfig, []byte(tc.config), 0o600))
			st := aiLocalStatus(t)
			assert.Equal(t, tc.state, st.State)
			assert.False(t, st.FileBroken)
		})
	}
	out, err := runAILocal(t, "status", "--json")
	require.NoError(t, err)
	assert.Contains(t, out, `"file_broken":`)
}

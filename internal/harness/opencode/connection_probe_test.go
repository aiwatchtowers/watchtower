package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/providers"
)

// prober is the generator of a connection test on f, with a temp folder of
// its own.
func (f *fakeLLM) prober(t *testing.T) (g *Generator, temp string) {
	t.Helper()
	temp = t.TempDir()
	t.Setenv("TMPDIR", temp)
	g = module{}.NewGenerator(llmclient.Options{Config: f.env.Config, ConnectionTest: true}).(*Generator)
	g.env = f.env
	return g, temp
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	left, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, left)
}

// configDirOf is the private config folder the last `opencode acp` had.
func configDirOf(t *testing.T, f *fakeLLM) (dir string) {
	t.Helper()
	for _, kv := range opencodetest.EnvironOf(t, f.bin, "acp") {
		if v, ok := strings.CutPrefix(kv, configDirEnv+"="); ok {
			dir = v
		}
	}
	return dir
}

// A connection test keeps nothing, however it ends, with a workspace as
// without one.
func TestOpenCodeConnectionTestLeavesNothing(t *testing.T) {
	quickGrace(t)
	for name, tc := range map[string]struct {
		install func(*testing.T) *fakeLLM
		want    providers.ErrorCategory // "" = answered
		started bool
	}{
		"answered": {install: func(t *testing.T) *fakeLLM {
			return scripted(t, map[string]string{"session/prompt": saysHello + "\n" + stops("end_turn")})
		}, started: true},
		"signed out": {install: func(t *testing.T) *fakeLLM {
			return installLLM(t, nil, opencodetest.Script{authCall: {Stdout: "[]"}, modelsCall: {Stdout: "opencode/free-one\n"}})
		}, want: providers.Auth},
		"unknown sign-in goes on": {install: func(t *testing.T) *fakeLLM {
			return installLLM(t, nil, opencodetest.Script{authCall: {Exit: 1}, "acp": {Exit: 1}})
		}, want: providers.Transport, started: true},
		"failed": {install: func(t *testing.T) *fakeLLM {
			return installLLM(t, nil, opencodetest.Script{"acp": {Exit: 1}})
		}, want: providers.Transport, started: true},
		"cancelled": {install: func(t *testing.T) *fakeLLM {
			return installLLM(t, nil, opencodetest.Script{"acp": {Hang: true}})
		}, want: providers.Cancelled, started: true},
		"timed out": {install: func(t *testing.T) *fakeLLM {
			return installLLM(t, nil, opencodetest.Script{authCall: {Hang: true}})
		}, want: providers.Timeout},
	} {
		for _, workspace := range []string{"", "acme"} {
			t.Run(name+"/workspace="+workspace, func(t *testing.T) {
				f := tc.install(t)
				f.env.Config = &config.Config{ActiveWorkspace: workspace}
				g, temp := f.prober(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.want == providers.Timeout {
					ctx, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
					defer cancel()
				}
				ended := make(chan error, 1)
				go func() {
					_, _, _, err := g.Generate(ctx, "", "hi", "")
					ended <- err
				}()
				if tc.want == providers.Cancelled {
					hang := opencodetest.WaitHang(t, f.bin)
					cancel()
					hang.WaitGone()
				}
				err := <-ended
				if tc.want == "" {
					require.NoError(t, err)
				} else {
					assert.Equal(t, tc.want, failureOf(t, err).Category)
				}
				if tc.started {
					assert.True(t, strings.HasPrefix(configDirOf(t, f), temp+string(filepath.Separator)), "a throw-away config folder")
				}
				assertEmptyDir(t, temp)
				if workspace != "" {
					assert.NoDirExists(t, filepath.Join(f.env.Config.WorkspaceDir(), "harness"))
				}
			})
		}
	}
}

// The test runs on what a normal call runs on, in a private folder that no
// other test shares.
func TestOpenCodeConnectionTestConfig(t *testing.T) {
	quickGrace(t)
	f := scripted(t, nil)
	t.Setenv(keyVar, "placeholder")
	ownerFile(t, configName, native(`"api":"https://one.example.com","settings":{"apiKey":"{env:`+keyVar+`}"}`))
	call, err := open(t.Context(), f.generator("", "").request(t.Context(), "", "hi"))
	require.NoError(t, err)
	want := configFiles(t, f.bin, "acp")
	call.end(t.Context())
	require.Contains(t, want[configName], "one.example.com")

	f.env.Config = &config.Config{}
	g, temp := f.prober(t)
	var dirs []string
	for range 2 {
		a, err := open(t.Context(), g.request(t.Context(), "", "hi"))
		require.NoError(t, err)
		defer a.end(t.Context())
		assert.Equal(t, want, configFiles(t, f.bin, "acp"))
		dirs = append(dirs, configDirOf(t, f))
	}
	assert.NotEqual(t, dirs[0], dirs[1], "two tests at once")
	entries, err := os.ReadDir(temp)
	require.NoError(t, err)
	require.Len(t, entries, 2, "everything of a test is in its one folder")
	for _, e := range entries {
		info, err := e.Info()
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}
}

func TestOpenCodeConnectionTestCannotWriteItsConfig(t *testing.T) {
	f := scripted(t, nil)
	f.env.Config = &config.Config{}
	was := writeFile
	writeFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	t.Cleanup(func() { writeFile = was })
	g, temp := f.prober(t)
	_, _, _, err := g.Generate(t.Context(), "", "hi", "")
	assert.Equal(t, providers.Capability, failureOf(t, err).Category)
	require.ErrorIs(t, err, ErrIsolationUnavailable)
	assert.Zero(t, f.launches(t))
	assertEmptyDir(t, temp)
}

// OpenCode runs in another folder, so it would miss a config named by a
// relative path and start without the deny rules.
func TestOpenCodeConnectionTestRefusesARelativeTempFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir("tmp", 0o700))
	t.Setenv("TMPDIR", "tmp")
	_, _, err := probeFolder()
	require.ErrorIs(t, err, ErrIsolationUnavailable)
	assertEmptyDir(t, "tmp")
}

// A killed process leaves the folder of its test: the stale-temp sweep takes
// it, and never that of a running test.
func TestOpenCodeConnectionTestFolderIsKnownToTheSweep(t *testing.T) {
	quickGrace(t)
	f := scripted(t, nil)
	g, temp := f.prober(t)
	a, err := open(t.Context(), g.request(t.Context(), "", "hi"))
	require.NoError(t, err)
	defer a.end(t.Context())
	later := time.Now().Add(time.Hour)
	n, err := fsutil.SweepStaleTemp(time.Minute, later)
	require.NoError(t, err)
	assert.Zero(t, n, "a running test")

	entries, err := os.ReadDir(temp)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	a.end(t.Context())
	assertEmptyDir(t, temp)
	require.NoError(t, os.MkdirAll(filepath.Join(temp, entries[0].Name(), "config"), 0o700))
	n, err = fsutil.SweepStaleTemp(time.Minute, later)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "a dead one's")
	assertEmptyDir(t, temp)
}

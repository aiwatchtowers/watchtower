package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/localsetup"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// testBigMachineEnv gives the test binary run as the CLI a Mac every model
// fits (TestMain).
const testBigMachineEnv = "WATCHTOWER_TEST_BIG_MACHINE"

const (
	museTag  = "muse-glimmer-1.5:30b"
	pullDone = `{"status":"pulling a","digest":"a","total":19000000000,"completed":19000000000}
{"status":"success"}
`
)

// noSuchModel is Ollama's answer to /api/show about a model it does not have.
func noSuchModel(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"error":"model 'qwen' not found"}`)
}

// pullOllama answers /api/pull with body and /api/tags with the installed
// models, and counts the connections.
func pullOllama(t *testing.T, body, installed string) (url string, connections *atomic.Int64) {
	t.Helper()
	connections = &atomic.Int64{}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/pull":
			_, _ = io.WriteString(w, body)
		case "/api/tags":
			_, _ = io.WriteString(w, `{"models":[`+installed+`]}`)
		case "/api/show":
			noSuchModel(w)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			connections.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	return srv.URL, connections
}

// pullStates reads the JSON lines.
func pullStates(t *testing.T, out string) []localsetup.PullState {
	t.Helper()
	var states []localsetup.PullState
	for line := range strings.Lines(out) {
		var st localsetup.PullState
		require.NoError(t, json.Unmarshal([]byte(line), &st), line)
		states = append(states, st)
	}
	return states
}

func noPullFiles(t *testing.T) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(filepath.Dir(flagConfig), "ai-local-pull*"))
	require.NoError(t, err)
	assert.Empty(t, files)
}

func TestAILocalPull_JSON(t *testing.T) {
	for _, name := range []string{"Muse Glimmer 1.5", museTag} {
		aiLocalFixture(t, "")
		onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413 * diskGB}, nil)
		pullOllama(t, pullDone, "")
		out, err := runAILocal(t, "pull", name, "--json")
		require.NoError(t, err)
		states := pullStates(t, out)
		require.GreaterOrEqual(t, len(states), 2)
		id := states[0].ID
		assert.Equal(t, localsetup.PullState{ID: id, Model: museTag, State: "running"}, states[0])
		last := out[strings.LastIndex(strings.TrimSpace(out), "\n")+1:]
		assert.JSONEq(t, `{"id":"`+id+`","model":"muse-glimmer-1.5:30b","state":"done","done":19000000000,"total":19000000000,
			"error":"","error_kind":""}`, last)
		assert.FileExists(t, filepath.Join(filepath.Dir(flagConfig), "ai-local-pull.json"), "beside config.yaml")
	}
}

func TestAILocalPull_AFailureIsItsLastLine(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413 * diskGB}, nil)
	pullOllama(t, `{"error":"write error: no space left on device"}`, "")
	out, err := runAILocal(t, "pull", museTag, "--json")
	require.ErrorIs(t, err, errQuietExit)
	states := pullStates(t, out)
	last := states[len(states)-1]
	assert.Equal(t, "failed", last.State)
	assert.Equal(t, "other", last.ErrorKind)
	assert.Equal(t, "write error: no space left on device", last.Error)

	out, err = runAILocal(t, "pull", "--cancel", "--json")
	require.NoError(t, err)
	assert.Equal(t, "cancelled", pullStates(t, out)[0].State)
	_, err = runAILocal(t, "pull", "--cancel", museTag)
	require.Error(t, err, "it cancels whatever runs, so it takes no model")
}

// The screen puts "Ollama's message:" before the text of the kind "other", so
// our own texts have another kind.
func TestAILocalPull_OurOwnTextsAreNotOllamas(t *testing.T) {
	for text, server := range map[string]func(*testing.T){
		"Local server isn't running":         func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") },
		"Local server gives no valid answer": func(t *testing.T) { pullOllama(t, "<html>", "") },
	} {
		aiLocalFixture(t, "")
		onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413 * diskGB}, nil)
		server(t)
		out, err := runAILocal(t, "pull", museTag, "--json")
		require.ErrorIs(t, err, errQuietExit)
		states := pullStates(t, out)
		last := states[len(states)-1]
		assert.Equal(t, "failed", last.State)
		assert.Equal(t, "server", last.ErrorKind)
		assert.Equal(t, text, last.Error)
	}
}

func TestAILocalPull_Terminal(t *testing.T) {
	for body, want := range map[string]string{
		pullDone: "Muse Glimmer 1.5 is downloaded",
		`{"error":"dial tcp: lookup registry.example.com: no such host"}`: "Download stopped. There is no internet connection.",
		`{"error":"write error: no space left on device"}`:                "Download failed: write error: no space left on device",
	} {
		aiLocalFixture(t, "")
		onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413 * diskGB}, nil)
		pullOllama(t, body, "")
		out, _ := runAILocal(t, "pull", museTag)
		lines := strings.Split(strings.TrimSpace(out), "\r")
		assert.Equal(t, "Downloading Muse Glimmer 1.5", strings.TrimSpace(lines[0]))
		assert.Equal(t, want, strings.TrimSpace(lines[len(lines)-1]))
	}
	assert.Equal(t, "Downloading Muse Glimmer 1.5 · 43% · 8.2 of 19 GB",
		pullText(localsetup.PullState{Model: museTag, State: "running", Done: 8_200_000_000, Total: 19_000_000_000}))
}

func TestAILocalPull_Refusals(t *testing.T) {
	const fits = 413 * diskGB
	for name, tc := range map[string]struct {
		model   string
		machine localsetup.Machine
		server  string // "": the stub
		policy  map[string]any
		want    string
	}{
		"32 GB":            {museTag, localsetup.Machine{MemoryGB: 32, FreeBytes: fits}, "", nil, "No tested model fits this Mac"},
		"not a tested one": {"acme:1b", localsetup.Machine{MemoryGB: 64, FreeBytes: fits}, "", nil, "is not a tested model"},
		"another computer": {museTag, localsetup.Machine{MemoryGB: 64, FreeBytes: fits}, "http://192.0.2.10:11434", nil, "Server or model isn't on this Mac"},
		"the organization": {museTag, localsetup.Machine{MemoryGB: 64, FreeBytes: fits}, "",
			map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}}, "Local AI is turned off by your organization"},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "")
			onMachine(t, tc.machine, nil)
			_, connections := pullOllama(t, pullDone, "")
			if tc.server != "" {
				t.Setenv("WATCHTOWER_AI_OLLAMA_URL", tc.server)
			}
			policytest.Set(t, tc.policy)
			out, err := runAILocal(t, "pull", tc.model, "--json")
			require.ErrorContains(t, err, tc.want)
			assert.Empty(t, out)
			assert.Zero(t, connections.Load())
			noPullFiles(t)
		})
	}
}

// 0.0.0.0 reaches this Mac but is no loopback address, so the server would see
// a connection that is made.
func TestAILocalPull_ElsewhereGetsNoRequest(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413 * diskGB}, nil)
	url, connections := pullOllama(t, pullDone, "")
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", strings.Replace(url, "127.0.0.1", "0.0.0.0", 1))
	_, err := runAILocal(t, "pull", museTag)
	require.ErrorContains(t, err, "Server or model isn't on this Mac")
	assert.Zero(t, connections.Load())
}

func TestAILocalPull_AnInstalledModelNeedsNoDisk(t *testing.T) {
	for installed, want := range map[string]string{
		`{"name":"muse-glimmer-1.5:30b"}`: "",
		"":                                "Muse Glimmer 1.5 needs 29 GB of free space, and this Mac has 12 GB.",
	} {
		aiLocalFixture(t, "")
		onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 12 * diskGB}, nil)
		pullOllama(t, pullDone, installed)
		_, err := runAILocal(t, "pull", museTag, "--json")
		if want == "" {
			require.NoError(t, err)
			continue
		}
		require.EqualError(t, err, want)
		noPullFiles(t)
	}
}

func TestAILocalPull_RefusedUnderAnAgent(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413 * diskGB}, nil)
	_, connections := pullOllama(t, pullDone, "")
	for _, marker := range aiconsent.AgentEnvMarkers {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "1")
			for _, args := range [][]string{{museTag}, {"--cancel"}} {
				_, err := runAILocal(t, append([]string{"pull"}, args...)...)
				require.ErrorContains(t, err, marker)
			}
		})
	}
	assert.Zero(t, connections.Load())
	noPullFiles(t)
}

func TestAILocalPull_ForbiddenInTheMiddle(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413 * diskGB}, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body) // else the server does not notice that the client is gone
		_, _ = io.WriteString(w, `{"status":"pulling a","digest":"a","total":100,"completed":7}`+"\n")
		w.(http.Flusher).Flush()
		policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}})
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second): // the policy is not asked: the assertions say so
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	out, err := runAILocal(t, "pull", museTag, "--json")
	require.ErrorIs(t, err, errQuietExit)
	states := pullStates(t, out)
	last := states[len(states)-1]
	assert.Equal(t, "failed", last.State)
	assert.Equal(t, "policy", last.ErrorKind)
	assert.Equal(t, "Local AI is turned off by your organization", last.Error)
}

// The model is in Ollama, so the last line and the exit both say done.
func TestAILocalPull_DoneThatCannotBeWrittenDown(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413 * diskGB}, nil)
	dir := filepath.Dir(flagConfig)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		assert.NoError(t, os.Chmod(dir, 0o500))
		_, _ = io.WriteString(w, pullDone)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	out, errOut, err := runRootCmd(t, aiLocalCmds, "ai", "local", "pull", museTag, "--json")
	require.NoError(t, err)
	states := pullStates(t, out)
	assert.Equal(t, "done", states[len(states)-1].State)
	assert.Contains(t, errOut, "ai-local-pull.json")
}

// `ai local models` and `ai local pull` judge the disk by one rule.
func TestAILocalPull_TheListAgreesAboutAStoppedDownload(t *testing.T) {
	for free, fits := range map[int64]bool{20: true, 19: false} {
		aiLocalFixture(t, "")
		onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: free * diskGB}, nil)
		pullOllama(t, pullDone, "")
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(flagConfig), "ai-local-pull.json"),
			[]byte(`{"id":"0123456789abcdef","model":"muse-glimmer-1.5:30b","state":"running","done":9000000000,"total":19000000000}`), 0o600))
		m := aiLocalModels(t).Models[0]
		assert.Equal(t, 20, m.NeedsFreeGB)
		assert.Equal(t, fits, m.FitsDisk)
		_, err := runAILocal(t, "pull", museTag, "--json")
		if fits {
			require.NoError(t, err)
		} else {
			require.EqualError(t, err, "Muse Glimmer 1.5 needs 20 GB of free space, and this Mac has 19 GB.")
		}
	}
}

// The app is gone, so nobody reads the lines any more: the process ends at the
// next one, also while Ollama says nothing, and leaves a stopped download.
func TestAILocalPull_ProcessEndsWhenTheParentDies(t *testing.T) {
	for name, silent := range map[string]bool{"while bytes come in": false, "with a silent server": true} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "")
			reached, gone := make(chan struct{}, 1), make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body) // else the server does not notice that the client is gone
				reached <- struct{}{}
				defer func() { gone <- struct{}{} }()
				for i := 1; ; i++ {
					if !silent {
						fmt.Fprintf(w, `{"status":"pulling a","digest":"a","total":1000000,"completed":%d}`+"\n", i)
						w.(http.Flusher).Flush()
					}
					select {
					case <-r.Context().Done():
						return
					case <-time.After(10 * time.Millisecond):
					}
				}
			}))
			t.Cleanup(srv.Close)
			t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
			t.Setenv(testBigMachineEnv, "1")

			p := startRawCLI(t, nil, "--config", flagConfig, "ai", "local", "pull", museTag, "--json")
			select {
			case <-reached:
			case <-p.exited:
				t.Fatalf("ended before the download: %v %s", p.waitErr, p.stderr.String())
			case <-time.After(30 * time.Second):
				t.Fatal("the download never began")
			}
			require.NoError(t, p.stdout.Close())
			select {
			case <-p.exited:
			case <-time.After(3 * time.Second):
				t.Fatal("still running after its reader was gone")
			}
			select {
			case <-gone:
			case <-time.After(3 * time.Second):
				t.Fatal("Ollama's request is still open")
			}
			st, live, ok := localsetup.ReadPull(filepath.Dir(flagConfig))
			require.True(t, ok)
			assert.False(t, live)
			assert.Equal(t, "running", st.State, "stopped, not failed")
			_, err := os.Stat(flagConfig)
			require.NoError(t, err)
		})
	}
}

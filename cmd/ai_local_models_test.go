package cmd

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/localsetup"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

const diskGB = 1_000_000_000

// onMachine makes the command judge the models for m.
func onMachine(t *testing.T, m localsetup.Machine, err error) {
	t.Helper()
	old := aiLocalMachine
	t.Cleanup(func() { aiLocalMachine = old })
	aiLocalMachine = func(string) (localsetup.Machine, error) { return m, err }
}

// setupOllama answers /api/tags with tags and /api/version with version, or
// with an error when that is "".
func setupOllama(t *testing.T, tags, version string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/tags":
			_, _ = io.WriteString(w, tags)
		case r.URL.Path == "/api/show":
			noSuchModel(w)
		case r.URL.Path == "/api/version" && version != "":
			_, _ = io.WriteString(w, `{"version":"`+version+`"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
}

func aiLocalModels(t *testing.T) aiLocalModelsJSON {
	t.Helper()
	out, err := runAILocal(t, "models", "--json")
	require.NoError(t, err)
	var got aiLocalModelsJSON
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	return got
}

func TestAILocalModels_JSON(t *testing.T) {
	for name, tc := range map[string]struct {
		server func(*testing.T)
		text   string
	}{
		"ready":   {func(t *testing.T) { setupOllama(t, `{"models":[]}`, "0.40.25") }, ""},
		"refused": {func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") }, "Local server isn't running"},
		"slow":    {hangingServer, "Local server is slow to answer"},
		"invalid": {func(t *testing.T) { emptyOllama(t) }, "Local server gives no valid answer"},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "")
			onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 413*diskGB - 1}, nil)
			aiLocalLookLimit = 500 * time.Millisecond
			tc.server(t)
			got := aiLocalModels(t)
			assert.Equal(t, name, got.Answer)
			assert.Equal(t, tc.text, got.AnswerText)
			assert.Equal(t, os.Getenv("WATCHTOWER_AI_OLLAMA_URL"), got.Server)
			assert.Equal(t, 64, got.MemoryGB)
			assert.Equal(t, 412, got.FreeGB)
			assert.True(t, got.Allowed)
			require.Len(t, got.Models, 2, "the list does not need the server")
			assert.True(t, got.Models[0].Recommended)
		})
	}
}

// "invalid" stays the word; other_program says that the answer came from a
// program that is not Ollama, not from an Ollama in trouble.
func TestAILocalModels_AnotherProgramAtTheAddress(t *testing.T) {
	cut := func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		other   bool
	}{
		"404":  {http.NotFound, true},
		"HTML": {func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") }, true},
		"Ollama, broken list": {func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/version" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, `{"version":"0.40.25"}`)
		}, false},
		"connection cut": {cut, false},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "")
			onMachine(t, localsetup.Machine{MemoryGB: 64}, nil)
			srv := httptest.NewServer(tc.handler)
			t.Cleanup(srv.Close)
			t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
			got := aiLocalModels(t)
			assert.Equal(t, "invalid", got.Answer)
			assert.Equal(t, "Local server gives no valid answer", got.AnswerText)
			assert.Equal(t, tc.other, got.OtherProgram)
		})
	}
}

// The window stops at the policy and at the memory before it needs the server.
func TestAILocalModels_NoLookThatNobodyNeeds(t *testing.T) {
	for name, tc := range map[string]struct {
		memory int
		policy map[string]any
	}{
		"forbidden":         {64, map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}}},
		"too little memory": {32, nil},
		"just under":        {63, nil},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "")
			onMachine(t, localsetup.Machine{MemoryGB: tc.memory}, nil)
			policytest.Set(t, tc.policy)
			requests := emptyOllama(t)
			got := aiLocalModels(t)
			assert.Zero(t, requests.Load())
			assert.Empty(t, got.Answer)
			assert.Empty(t, got.AnswerText)
			assert.Equal(t, os.Getenv("WATCHTOWER_AI_OLLAMA_URL"), got.Server)
			assert.Len(t, got.Models, 2)
		})
	}
}

// 0.0.0.0 reaches this Mac but is no loopback address, so the server would see
// a connection that is made.
func TestAILocalModels_JSONElsewhereGetsNoRequest(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64}, nil)
	var connections atomic.Int64
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			connections.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", strings.Replace(srv.URL, "127.0.0.1", "0.0.0.0", 1))
	got := aiLocalModels(t)
	assert.Equal(t, "elsewhere", got.Answer)
	assert.Equal(t, "Server or model isn't on this Mac", got.AnswerText)
	assert.Empty(t, got.Version)
	assert.Zero(t, connections.Load())
}

func TestAILocalModels_Wire(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64, FreeBytes: 12 * diskGB}, nil)
	setupOllama(t, `{"models":[{"name":"muse-glimmer-1.5:30b"}]}`, "0.40.10")
	out, err := runAILocal(t, "models", "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"models":[
		{"name":"Muse Glimmer 1.5","tag":"muse-glimmer-1.5:30b","line":"The most accurate in our tests. Slower.",
		 "download_gb":19,"needs_free_gb":29,"min_memory_gb":64,"min_server":"0.40.25",
		 "installed":true,"fits_memory":true,"fits_disk":true,"needs_newer_server":true,"recommended":true},
		{"name":"Qwen 4 35B","tag":"qwen4:35b-a3b-nvfp4","line":"The fastest in our tests. Sometimes puts Chinese characters into answers.",
		 "download_gb":36,"needs_free_gb":46,"min_memory_gb":64,"min_server":"0.40.21",
		 "installed":false,"fits_memory":true,"fits_disk":false,"needs_newer_server":true,"recommended":false}],
		"server_state":"ready","server_text":"","other_program":false,"version":"0.40.10","server":"`+os.Getenv("WATCHTOWER_AI_OLLAMA_URL")+`",
		"memory_gb":64,"free_gb":12,"allowed":true}`, out)
}

// A private build may not say its version: no reason to stop.
func TestAILocalModels_AVersionThatCannotBeRead(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64}, nil)
	setupOllama(t, `{"models":[]}`, "")
	out, errOut, err := runRootCmd(t, aiLocalCmds, "ai", "local", "models", "--json")
	require.NoError(t, err)
	var got aiLocalModelsJSON
	require.NoError(t, json.Unmarshal([]byte(out), &got), out)
	assert.Equal(t, "ready", got.Answer)
	assert.Empty(t, got.Version)
	assert.False(t, got.Models[0].NeedsNewerServer)
	assert.Contains(t, errOut, "/api/version")
}

func TestAILocalModels_AVersionThatNeverComes(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64}, nil)
	aiLocalLookLimit = 500 * time.Millisecond
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/version" {
			<-release
			return
		}
		_, _ = io.WriteString(w, `{"models":[{"name":"muse-glimmer-1.5:30b"}]}`)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)
	started := time.Now()
	got := aiLocalModels(t)
	assert.Less(t, time.Since(started), 5*time.Second, "the look's limit, not the 10 s of one question")
	assert.Equal(t, "ready", got.Answer)
	assert.Empty(t, got.Version)
	assert.True(t, got.Models[0].Installed)
}

func TestAILocalModels_ForbiddenByTheOrganization(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{MemoryGB: 64}, nil)
	setupOllama(t, `{"models":[]}`, "0.40.25")
	policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}})
	got := aiLocalModels(t)
	assert.False(t, got.Allowed)
	assert.Len(t, got.Models, 2)
}

// Setup is a way to repair damaged settings, so only a file whose server
// address is not known stops the list.
func TestAILocalModels_DamagedSettings(t *testing.T) {
	aiLocalFixture(t, "  local_only:\n    enabled: true\n    sources: [jira]\n")
	onMachine(t, localsetup.Machine{MemoryGB: 64}, nil)
	setupOllama(t, `{"models":[]}`, "0.40.25")
	assert.Equal(t, "ready", aiLocalModels(t).Answer)

	require.NoError(t, os.WriteFile(flagConfig, []byte("ai: [broken\n"), 0o600))
	_, err := runAILocal(t, "models", "--json")
	require.ErrorContains(t, err, "Watchtower's settings can't be read. Open config.yaml and correct it")
}

func TestAILocalModels_TheMachineCannotBeRead(t *testing.T) {
	aiLocalFixture(t, "")
	onMachine(t, localsetup.Machine{}, errors.New("no memory size"))
	_, err := runAILocal(t, "models", "--json")
	require.ErrorContains(t, err, "no memory size")
}

func TestAILocalModels_Terminal(t *testing.T) {
	forbid := map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}}
	for name, tc := range map[string]struct {
		machine localsetup.Machine
		server  func(*testing.T)
		policy  map[string]any
		want    string
	}{
		"64 GB, one installed": {
			localsetup.Machine{MemoryGB: 64, FreeBytes: 412 * diskGB},
			func(t *testing.T) { setupOllama(t, `{"models":[{"name":"muse-glimmer-1.5:30b"}]}`, "0.41.0") }, nil,
			`Muse Glimmer 1.5 (muse-glimmer-1.5:30b) · Recommended · Installed
  The most accurate in our tests. Slower.
  19 GB download · 64 GB memory or more
Qwen 4 35B (qwen4:35b-a3b-nvfp4)
  The fastest in our tests. Sometimes puts Chinese characters into answers.
  36 GB download · 64 GB memory or more
This Mac: 64 GB memory, 412 GB free.
`},
		"64 GB, full disk, old Ollama": {
			localsetup.Machine{MemoryGB: 64, FreeBytes: 12 * diskGB},
			func(t *testing.T) { setupOllama(t, `{"models":[]}`, "0.40.10") }, nil,
			`Muse Glimmer 1.5 (muse-glimmer-1.5:30b) · Recommended
  The most accurate in our tests. Slower.
  19 GB download · 64 GB memory or more
  Muse Glimmer 1.5 needs 29 GB of free space, and this Mac has 12 GB.
  Muse Glimmer 1.5 needs Ollama 0.40.25 or newer. This Mac has 0.40.10.
Qwen 4 35B (qwen4:35b-a3b-nvfp4)
  The fastest in our tests. Sometimes puts Chinese characters into answers.
  36 GB download · 64 GB memory or more
  Qwen 4 35B needs 46 GB of free space, and this Mac has 12 GB.
  Qwen 4 35B needs Ollama 0.40.21 or newer. This Mac has 0.40.10.
This Mac: 64 GB memory, 12 GB free.
`},
		"64 GB, stopped": {
			localsetup.Machine{MemoryGB: 64, FreeBytes: 412 * diskGB},
			func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") }, nil,
			`Muse Glimmer 1.5 (muse-glimmer-1.5:30b) · Recommended
  The most accurate in our tests. Slower.
  19 GB download · 64 GB memory or more
Qwen 4 35B (qwen4:35b-a3b-nvfp4)
  The fastest in our tests. Sometimes puts Chinese characters into answers.
  36 GB download · 64 GB memory or more
This Mac: 64 GB memory, 412 GB free.
Local server isn't running
`},
		"32 GB, stopped, forbidden": {
			localsetup.Machine{MemoryGB: 32, FreeBytes: 412 * diskGB},
			func(t *testing.T) { t.Setenv("WATCHTOWER_AI_OLLAMA_URL", "http://127.0.0.1:1") }, forbid,
			`Muse Glimmer 1.5 (muse-glimmer-1.5:30b)
  Needs more memory than this Mac has.
  19 GB download · 64 GB memory or more
Qwen 4 35B (qwen4:35b-a3b-nvfp4)
  Needs more memory than this Mac has.
  36 GB download · 64 GB memory or more
This Mac: 32 GB memory, 412 GB free.
No tested model fits this Mac
Local AI is turned off by your organization
`},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, "")
			onMachine(t, tc.machine, nil)
			tc.server(t)
			policytest.Set(t, tc.policy)
			out, err := runAILocal(t, "models")
			require.NoError(t, err)
			assert.Equal(t, tc.want, out)
		})
	}
}

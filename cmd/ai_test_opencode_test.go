package cmd

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/policy/policytest"
)

// Onboarding tests OpenCode before there is a workspace: the answer is about
// OpenCode, never about the missing workspace, and nothing stays on the disk.
func TestAITestOpenCodeBeforeAWorkspace(t *testing.T) {
	version := opencodetest.Step{Stdout: "opencode v2.5.1\n"}
	const auth, models = "auth list --format json --standalone", "models --standalone"
	signedIn := opencodetest.Step{Stdout: `[{"id":"acme"}]`}
	script := func(s opencodetest.Script) func(*testing.T) string {
		return func(t *testing.T) string {
			t.Setenv("HOME", t.TempDir())
			s["--version"] = version
			return opencodetest.FakeBinary(t, s)
		}
	}
	for name, tc := range map[string]struct {
		install func(*testing.T) string
		code    string // "" = the test passes
		started bool   // OpenCode itself ran, so it had a config folder
	}{
		"signed in": {install: func(t *testing.T) string {
			stub, _ := newOpenCodeStub(t, openCodeDone)
			return stub.bin
		}, started: true},
		"signed out": {install: script(opencodetest.Script{auth: {Stdout: "[]"}, models: {Stdout: "opencode/free-one\n"}}), code: "auth"},
		"failed":     {install: script(opencodetest.Script{auth: signedIn, "acp": {Exit: 1}}), code: "transport", started: true},
		"stopped":    {install: script(opencodetest.Script{auth: signedIn, "acp": {Hang: true}}), code: "cancelled", started: true},
	} {
		t.Run(name, func(t *testing.T) {
			policytest.Set(t, nil)
			bin := tc.install(t)
			home, temp := os.Getenv("HOME"), t.TempDir()
			t.Setenv("OPENCODE_CONFIG_DIR", "")
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("TMPDIR", temp)
			// The configured one is looked up before any CLI installed on the
			// machine, so a broken override never starts a real one.
			saved := opencodetest.FakeBinary(t, opencodetest.Script{"--version": version})
			cfg := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(cfg, []byte("agents: {opencode: {path: "+saved+"}}\n"), 0o600))

			p := startCLI(t, "--config", cfg, "--provider", "opencode", "ai", "test", "--json", "--cli-path", bin)
			if tc.code == "cancelled" {
				hang := opencodetest.WaitHang(t, bin)
				require.NoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
				hang.WaitGone()
			}
			var lines []string
			for line := range p.lines {
				lines = append(lines, line)
			}
			require.NoError(t, p.wait())
			var result struct {
				OK    bool   `json:"ok"`
				Code  string `json:"error_code"`
				Error string `json:"error"`
			}
			require.NoError(t, json.Unmarshal([]byte(strings.Join(lines, "\n")), &result))
			assert.Equal(t, tc.code == "", result.OK, "%+v", result)
			assert.Equal(t, tc.code, result.Code, "%+v", result)
			assert.Empty(t, opencodetest.Calls(t, saved), "only the CLI of --cli-path runs")

			if tc.started {
				used := ""
				for _, kv := range opencodetest.EnvironOf(t, bin, "acp") {
					if dir, ok := strings.CutPrefix(kv, "OPENCODE_CONFIG_DIR="); ok {
						used = dir
					}
				}
				assert.True(t, strings.HasPrefix(used, temp+string(filepath.Separator)), "a private config folder of the test's own")
			} else {
				assert.NotContains(t, opencodetest.Calls(t, bin), "acp")
			}
			left, err := os.ReadDir(temp)
			require.NoError(t, err)
			assert.Empty(t, left, "nothing of the test stays")
			require.NoError(t, filepath.WalkDir(home, func(path string, d fs.DirEntry, err error) error {
				if err == nil && (d.Name() == "harness" || strings.HasPrefix(d.Name(), "opencode")) {
					t.Errorf("the test left %s in the home folder", d.Name())
				}
				return err
			}))
		})
	}
}

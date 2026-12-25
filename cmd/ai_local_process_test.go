package cmd

import (
	"io"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Closing the settings sends SIGTERM to `ai local test` (the Desktop's
// ProcessCLIRunner). The process ends also while the server never answers.
func TestAILocalTest_ProcessEndsWhenTheSettingsClose(t *testing.T) {
	for name, silent := range map[string]string{
		"while the model loads":  "/api/generate",
		"while the model writes": "/v1/chat/completions",
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, section(true, "slack")+"    on_battery: true\n")
			reached, release := make(chan struct{}, 8), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == silent {
					reached <- struct{}{}
					<-release
					return
				}
				switch r.URL.Path {
				case "/api/tags":
					_, _ = io.WriteString(w, `{"models":[{"name":"qwen:latest","model":"qwen:latest"}]}`)
				case "/api/show":
					_, _ = io.WriteString(w, `{"details":{"format":"gguf"},"model_info":{"qwen.context_length":131072}}`)
				case "/api/generate":
					_, _ = io.WriteString(w, `{"done":true,"done_reason":"load"}`)
				case "/api/ps":
					_, _ = io.WriteString(w, `{"models":[{"name":"qwen:latest","model":"qwen:latest","context_length":131072}]}`)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) })
			t.Setenv("WATCHTOWER_AI_OLLAMA_URL", srv.URL)

			p := startRawCLI(t, nil, "--config", flagConfig, "ai", "local", "test", "--json")
			select {
			case <-reached:
			case <-p.exited:
				out, _ := io.ReadAll(p.stdout)
				t.Fatalf("ended before the call: %v %s %s", p.waitErr, out, p.stderr.String())
			case <-time.After(30 * time.Second):
				t.Fatal("the call never reached the server")
			}
			require.NoError(t, p.cmd.Process.Signal(syscall.SIGTERM))
			select {
			case <-p.exited:
			case <-time.After(10 * time.Second):
				t.Fatal("still running after SIGTERM")
			}
			assert.ErrorIs(t, syscall.Kill(-p.cmd.Process.Pid, 0), syscall.ESRCH, "nothing of its process group is left")
		})
	}
}

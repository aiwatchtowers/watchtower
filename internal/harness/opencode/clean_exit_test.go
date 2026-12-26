package opencode

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/digest"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// An agent that exits with status 0 never finished its answer once it had the
// prompt: broken output, not a crash. Before the prompt it did not start, and
// a caller may not count that against what it asked (digest.ErrAICall). What
// OpenCode said on stderr comes first.
func TestOpenCodeLLMCleanExit(t *testing.T) {
	started := []string{helloAnswer, newSession(paidModel)}
	for name, tc := range map[string]struct {
		answers []string // before the exit, which the next request brings
		stderr  string
		want    providers.ErrorCategory
	}{
		"before the initialize answer": {want: providers.Transport},
		"at session/new":               {answers: started[:1], want: providers.Transport},
		"after the prompt":             {answers: started, want: providers.InvalidOutput},
		"after a part of the text":     {answers: append(started[:2:2], saysHello), want: providers.InvalidOutput},
		"in the middle of a line":      {answers: append(started[:2:2], cutLine), want: providers.InvalidOutput},
		"signed out":                   {answers: started, stderr: "Not logged in", want: providers.Auth},
		"signed out before the prompt": {stderr: "Not logged in", want: providers.Auth},
		"429":                          {answers: started, stderr: "Error: HTTP 429 from the provider", want: providers.RateLimit},
		"any other words":              {answers: started, stderr: "listening on port 42900", want: providers.InvalidOutput},
	} {
		t.Run(name, func(t *testing.T) {
			f := installLLM(t, []string{"/bin/sh", "-c", cleanExitAgent(tc.answers, tc.stderr)}, nil)
			calls := ledger(t)
			_, _, _, err := digest.WithCallTimeout(f.generator("", ""), time.Minute).Generate(t.Context(), "", "hi", "")
			assert.Equal(t, tc.want, failureOf(t, err).Category)
			assert.Equal(t, tc.want != providers.InvalidOutput, errors.Is(err, digest.ErrAICall))
			assert.Equal(t, tc.want == providers.Transport, errors.Is(err, ErrTransportCrashed))
			assert.Contains(t, logredact.Full(err), tc.stderr)
			var failed []bool
			for _, c := range calls() {
				failed = append(failed, !c.OK)
			}
			if len(tc.answers) < len(started) { // no prompt, no row
				assert.Empty(t, failed)
			} else {
				assert.Equal(t, []bool{true}, failed)
			}
		})
	}
}

func TestOpenCodeOtherExitsStayCrashes(t *testing.T) {
	for _, status := range []string{"exit status 3", "signal: killed"} {
		for _, typed := range []error{typeFailure(exited(status)), typePromptFailure(exited(status))} {
			assert.Equal(t, providers.Transport, failureOf(t, typed).Category, status)
			require.ErrorIs(t, typed, ErrTransportCrashed, status)
		}
	}
}

// exited is how acpkit tells of an agent that ended with status.
type exited string

func (e exited) Error() string      { return "acp agent exited (" + string(e) + ")" }
func (exited) Is(target error) bool { return target == acpkit.ErrCrashed }

// Only an error OpenCode ended with types a clean exit: its log tells of other
// servers' 401 and of limits that are not reached.
func TestOpenCodeStderrCategory(t *testing.T) {
	for said, want := range map[string]providers.ErrorCategory{
		"Not logged in":                                         providers.Auth,
		"INFO ready\nError: Unauthorized\n":                     providers.Auth,
		"Error: provider.registry: provider.auth: key rejected": providers.Auth,
		"HTTP 429 Too Many Requests":                            providers.RateLimit,
		"Error: rate limit exceeded":                            providers.RateLimit,
		"Free usage limit reached":                              providers.Quota,
		"Error: HTTP 429\nINFO retried, going on":               providers.Unknown,
		"INFO service=provider.auth loaded":                     providers.Unknown,
		"INFO mcp server docs: 401 Unauthorized":                providers.Unknown,
		"WARN mcp docs status=401":                              providers.Unknown,
		"INFO rate limit remaining 99":                          providers.Unknown,
		"rate limit: 4999 of 5000 remaining":                    providers.Unknown,
		"telemetry upload failed: status 429":                   providers.Unknown,
		"INFO free usage limit reached banner cached":           providers.Unknown,
		"listening on port 42900":                               providers.Unknown,
		"":                                                      providers.Unknown,
	} {
		assert.Equal(t, want, stderrCategory(errors.New("acp agent exited (exit status 0); stderr: "+said)), said)
	}
}

// cutLine is the start of a message that the exit cuts short.
const cutLine = `{"jsonrpc":"2.0","method":"session/upd`

// cleanExitAgent answers each request with the next of answers, says stderr
// and exits with status 0: on the request behind the last answer, or right
// after a text, which belongs to the prompt that is on.
func cleanExitAgent(answers []string, stderr string) string {
	script, last := "", ""
	for id, answer := range answers {
		if answer == cutLine {
			script += "read -r _; printf '" + cutLine + "'\n"
			last = saysHello
			continue
		}
		script += "read -r _; echo '" + strings.ReplaceAll(answer, "%ID%", strconv.Itoa(id+1)) + "'\n"
		last = answer
	}
	if last != saysHello {
		script += "read -r _\n"
	}
	if stderr != "" {
		script += "echo '" + stderr + "' >&2\n"
	}
	return script + "exit 0"
}

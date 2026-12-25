package copilot

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"watchtower/internal/digest"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

// quitter answers the first requests with answers, one each, and exits with
// status 0 at the next one, after last (no line end) and stderr. With deaf it
// closes its stdin before its last answer and exits after it: nothing more can
// reach it.
func quitter(t *testing.T, answers []string, last, stderr string, deaf bool) *fakeCopilot {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"last": last, "stderr": stderr} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i, text := range answers {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	final := -1
	if deaf {
		final = len(answers) - 1
	}
	return installFake(t, []string{"/bin/sh", "-c", `n=0
while IFS= read -r line; do
id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
[ -n "$id" ] || continue
if [ ! -f '` + dir + `'/$n ]; then cat '` + dir + `/last'; cat '` + dir + `/stderr' >&2; exit 0; fi
if [ $n -eq ` + fmt.Sprint(final) + ` ]; then exec 0<&-; fi
sed "s/%ID%/$id/" '` + dir + `'/$n
if [ $n -eq ` + fmt.Sprint(final) + ` ]; then exit 0; fi
n=$((n+1))
done`})
}

// A Copilot that exits with status 0 never finished its answer once it had
// the prompt: broken output, not a crash. Before the prompt it did not start,
// and a caller may not count that against what it asked (digest.ErrAICall).
// What Copilot said on stderr comes first.
func TestCopilotCleanExit(t *testing.T) {
	started := []string{helloAnswer, newAnswer}
	part, _, _ := strings.Cut(turnAnswer, "\n")
	for name, tc := range map[string]struct {
		answers      []string
		last, stderr string
		deaf         bool
		want         providers.ErrorCategory
	}{
		"before the initialize answer":       {want: providers.Transport},
		"at session/new":                     {answers: started[:1], want: providers.Transport},
		"between session/new and the prompt": {answers: started, deaf: true, want: providers.Transport},
		"after the prompt":                   {answers: started, want: providers.InvalidOutput},
		"after a part of the text":           {answers: started, last: part + "\n", want: providers.InvalidOutput},
		"in the middle of a line":            {answers: started, last: part[:len(part)/2], want: providers.InvalidOutput},
		"offline":                            {answers: started, stderr: "connect ECONNREFUSED 127.0.0.1:9", want: providers.Transport},
		"429 before the prompt":              {stderr: "request failed: 429 Too Many Requests", want: providers.RateLimit},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			f := quitter(t, tc.answers, tc.last, tc.stderr, tc.deaf)
			_, _, _, err := digest.WithCallTimeout(NewGenerator("light", "strong", f.cfg), time.Minute).Generate(ctxFor(t), "system", "user", "")
			if got := failureOf(t, err); got.Category != tc.want {
				t.Fatalf("category %q, want %q: %v", got.Category, tc.want, logredact.Full(err))
			}
			if got := errors.Is(err, digest.ErrAICall); got != (tc.want != providers.InvalidOutput) {
				t.Errorf("ErrAICall = %v", got)
			}
			if got := errors.Is(err, ErrTransportCrashed); got != (tc.want == providers.Transport && tc.stderr == "") {
				t.Errorf("transport_crashed = %v", got)
			}
			if got := errors.Is(err, errNoAnswer); got != (tc.want == providers.InvalidOutput) {
				t.Errorf("errNoAnswer = %v", got)
			}
			if got := calls(); len(got) != 1 || got[0].OK || tc.deaf && got[0].Input > 0 {
				t.Errorf("ledger %+v, want one failed row, with no tokens for a prompt that never left", got)
			}
		})
	}
}

// Another end than a clean exit stays a crash, the prompt sent or not.
func TestCopilotOtherExitsStayCrashes(t *testing.T) {
	err := fmt.Errorf("asking: %w (exit status 3)", acpkit.ErrCrashed)
	for _, typed := range []error{typeFailure(err, ""), typePromptFailure(err, "")} {
		if got := failureOf(t, typed); got.Category != providers.Transport || !errors.Is(typed, ErrTransportCrashed) {
			t.Errorf("%q %v, want transport_crashed", got.Category, typed)
		}
	}
}

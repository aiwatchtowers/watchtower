package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
	"watchtower/internal/harness/copilot/copilottest"
	"watchtower/internal/planusage"
)

const capturedUsage = "testdata/l0/usage_json_signed_in.golden.json"

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

// usageCode is the reason code of err, which is a *PlanUsageError with a fixed
// text.
func usageCode(t *testing.T, err error) string {
	t.Helper()
	var e *PlanUsageError
	require.ErrorAs(t, err, &e)
	require.Equal(t, "agy usage: "+e.Code, err.Error())
	return e.UsageCode()
}

// oneBucket is an answer with one bucket whose fields are fields.
func oneBucket(fields string) string {
	return `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[{` + fields + `}]}]}}}`
}

func TestAgyPlanUsageParse(t *testing.T) {
	t.Run("captured", func(t *testing.T) {
		got, err := parsePlanUsage(readFile(t, capturedUsage))
		require.NoError(t, err)
		assert.Equal(t, []harness.UsageBucket{{ID: "agy:weekly", Label: "Weekly", Used: 0, Limit: 100,
			ResetsAt: time.Date(2026, 12, 21, 19, 49, 36, 0, time.UTC)}}, got)
	})
	// One bucket per window: the least left, on a tie the later reset, in
	// whatever order the groups come.
	t.Run("groups that share a window", func(t *testing.T) {
		raw := readFile(t, "testdata/usage/two_groups_synthetic.json")
		want := []harness.UsageBucket{
			{ID: "agy:5h", Label: "5 hours", Used: 50, Limit: 100, ResetsAt: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)},
			{ID: "agy:weekly", Label: "Weekly", Used: 75, Limit: 100, ResetsAt: time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)},
		}
		got, err := parsePlanUsage(raw)
		require.NoError(t, err)
		assert.Equal(t, want, got)

		var answer map[string]any
		require.NoError(t, json.Unmarshal(raw, &answer))
		slices.Reverse(answer["command"].(map[string]any)["data"].(map[string]any)["groups"].([]any))
		reversed, err := json.Marshal(answer)
		require.NoError(t, err)
		got, err = parsePlanUsage(reversed)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})
	t.Run("used up, no reset time, a window without a label", func(t *testing.T) {
		got, err := parsePlanUsage([]byte(oneBucket(`"window":"monthly","remaining_fraction":0`)))
		require.NoError(t, err)
		assert.Equal(t, []harness.UsageBucket{{ID: "agy:monthly", Label: "monthly", Used: 100, Limit: 100}}, got)
	})
	for name, raw := range map[string]string{
		"empty":              ``,
		"not JSON":           `Signed out`,
		"null":               `null`,
		"other JSON":         `{"secret":"user@example.com"}`,
		"failed status":      strings.Replace(oneBucket(`"window":"weekly","remaining_fraction":1`), "SUCCESS", "ERROR", 1),
		"other command":      strings.Replace(oneBucket(`"window":"weekly","remaining_fraction":1`), `"usage"`, `"model"`, 1),
		"no bucket":          `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`,
		"no remaining":       oneBucket(`"window":"weekly"`),
		"remaining null":     oneBucket(`"window":"weekly","remaining_fraction":null`),
		"remaining over 1":   oneBucket(`"window":"weekly","remaining_fraction":1.01`),
		"remaining negative": oneBucket(`"window":"weekly","remaining_fraction":-0.01`),
		"remaining a string": oneBucket(`"window":"weekly","remaining_fraction":"1"`),
		"no window":          oneBucket(`"remaining_fraction":1`),
		"window free text":   oneBucket(`"window":"user@example.com","remaining_fraction":1`),
		"reset not a time":   oneBucket(`"window":"weekly","remaining_fraction":1,"reset_time":"tomorrow"`),
		"reset empty":        oneBucket(`"window":"weekly","remaining_fraction":1,"reset_time":""`),
		"one bad among good": oneBucket(`"window":"5h","remaining_fraction":0.5},{"window":"weekly"`),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parsePlanUsage([]byte(raw))
			assert.Nil(t, got)
			assert.Equal(t, codeFormat, usageCode(t, err))
		})
	}
}

func TestAgyPlanUsage_Reads(t *testing.T) {
	recorded, err := filepath.Abs(capturedUsage)
	require.NoError(t, err)
	args := filepath.Join(t.TempDir(), "args")
	bin := writeAgy(t, t.TempDir(), `echo "$@" > '`+args+`'; echo noise >&2; /bin/cat '`+recorded+`'`)
	got, err := module{}.ReadPlanUsage(context.Background(), envWith(bin))
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "agy:weekly", got[0].ID)
	assert.Equal(t, "usage --json\n", string(readFile(t, args)))
}

// Every failed read is a fixed code: nothing agy printed reaches the error
// or a log.
func TestAgyPlanUsage_ReasonCodesOnly(t *testing.T) {
	const secret = "user@example.com"
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	signedOut, err := filepath.Abs("testdata/l0/usage_signed_out.txt")
	require.NoError(t, err)
	answer := oneBucket(`"window":"weekly","remaining_fraction":1`)
	for _, c := range []struct{ name, body, want string }{
		{"exit 3", `echo "token ` + secret + `" >&2; exit 3`, codeFailed},
		{"signed out", `/bin/cat '` + signedOut + `'; exit 1`, codeFailed},
		{"a good answer, then an error", `echo '` + answer + `'; exit 1`, codeFailed},
		{"crash part-way", `printf '%s' '{"status":"SUCCESS","comm'; kill -9 $$`, codeFailed},
		{"cut short", `printf '%s' '{"status":"SUCCESS","comm'`, codeFormat},
		{"unknown JSON", `echo '{"account":"` + secret + `"}'`, codeFormat},
		{"no end", `exec /usr/bin/yes ` + secret, codeFormat},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := module{}.ReadPlanUsage(context.Background(), envWith(writeAgy(t, t.TempDir(), c.body)))
			assert.Nil(t, got)
			assert.Equal(t, c.want, usageCode(t, err))
		})
	}
	t.Run("not installed", func(t *testing.T) {
		_, err := module{}.ReadPlanUsage(context.Background(), envWith(""))
		assert.Equal(t, planusage.CodeCLIMissing, usageCode(t, err))
	})
	t.Run("does not start", func(t *testing.T) {
		_, err := module{}.ReadPlanUsage(context.Background(), envWith(filepath.Join(t.TempDir(), "agy")))
		assert.Equal(t, codeFailed, usageCode(t, err))
	})
	if strings.Contains(logs.String(), secret) {
		t.Error("the output reached the log")
	}
}

func TestAgyPlanUsage_TimeoutBound(t *testing.T) {
	assert.Equal(t, 10*time.Second, planUsageTimeout)
	ctx, cancel := withPlanUsageTimeout(context.Background())
	defer cancel()
	deadline, ok := ctx.Deadline()
	require.True(t, ok)
	assert.LessOrEqual(t, time.Until(deadline), planUsageTimeout)
}

// A hung agy is `timeout`, and its whole process group is gone. The deadline
// passes only once the fake has started.
func TestAgyPlanUsage_Timeout(t *testing.T) {
	bin := copilottest.Write(t, copilottest.Fake{Hang: true}, true)
	releaseStalled(t, bin)
	started := make(chan error, 1)
	bounded := false
	prev := withPlanUsageTimeout
	t.Cleanup(func() { withPlanUsageTimeout = prev })
	withPlanUsageTimeout = func(ctx context.Context) (context.Context, context.CancelFunc) {
		bounded = true
		e := expired{Context: ctx, done: make(chan struct{})}
		go func() {
			_, err := bin.Started()
			started <- err
			close(e.done)
		}()
		return e, func() {}
	}
	_, err := module{}.ReadPlanUsage(context.Background(), envWith(bin.Path))
	bin.Release()
	require.True(t, bounded, "the read asked for no timeout")
	require.NoError(t, <-started)
	assert.Equal(t, planusage.CodeTimeout, usageCode(t, err))
	require.NoError(t, bin.Exited())
}

// The host closing during a read ends it as `cancelled`, group included.
func TestAgyPlanUsage_Cancel(t *testing.T) {
	prev := withPlanUsageTimeout
	t.Cleanup(func() { withPlanUsageTimeout = prev })
	withPlanUsageTimeout = context.WithCancel
	bin := copilottest.Write(t, copilottest.Fake{Hang: true}, true)
	releaseStalled(t, bin)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan error, 1)
	go func() {
		_, err := bin.Started()
		started <- err
		cancel()
	}()
	_, err := module{}.ReadPlanUsage(ctx, envWith(bin.Path))
	bin.Release()
	require.NoError(t, <-started)
	assert.Equal(t, planusage.CodeCancelled, usageCode(t, err))
	require.NoError(t, bin.Exited())
}

func TestAgyPlanUsage_NoPlanAccount(t *testing.T) {
	t.Skip("declared gap L0-14: no answer of an account without a plan was captured")
}

// The reader leaves the sign-in to agy: no file of the package names the
// macOS keychain or a Google endpoint.
func TestAgyPlanUsage_NoKeychainRead(t *testing.T) {
	forbidden := regexp.MustCompile(`(?i)keychain|SecItem|"(/usr/bin/)?security"|googleapis\.com|oauth_creds`)
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	read := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		read++
		assert.Empty(t, forbidden.FindString(string(readFile(t, f))), f)
	}
	assert.Greater(t, read, 5)
}

// The cap refuses the byte past it and keeps the ones before.
func TestAgyCappedOutput(t *testing.T) {
	c := &cappedOutput{left: 3}
	n, err := c.Write([]byte("abc"))
	require.NoError(t, err)
	require.Equal(t, 3, n)
	require.False(t, c.over)
	_, err = c.Write([]byte("d"))
	require.Error(t, err)
	assert.True(t, c.over)
	assert.Equal(t, "abc", string(c.data))
}

package agy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/aiconsent"
	"watchtower/internal/digest"
	"watchtower/internal/llmusage"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

func failureOf(t *testing.T, err error) *providers.Failure {
	t.Helper()
	var f *providers.Failure
	require.ErrorAs(t, err, &f)
	assert.Equal(t, string(ID), f.Provider)
	return f
}

type ledgerSink struct {
	mu    sync.Mutex
	calls []llmusage.Call
}

func (s *ledgerSink) Write(c llmusage.Call) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, c)
	return nil
}

// ledger collects the calls recorded from here on.
func ledger(t *testing.T) func() []llmusage.Call {
	t.Helper()
	sink := &ledgerSink{}
	llmusage.SetSink(sink)
	t.Cleanup(func() { llmusage.SetSink(&ledgerSink{}) })
	return func() []llmusage.Call {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return slices.Clone(sink.calls)
	}
}

// ctxFor bounds a call that would hang the test.
func ctxFor(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func shortGrace(t *testing.T) {
	t.Helper()
	was := agentGrace
	agentGrace = time.Millisecond
	t.Cleanup(func() { agentGrace = was })
}

func generateOn(t *testing.T, f *fakeAgy, user string) (string, error) {
	t.Helper()
	text, _, _, err := NewGenerator("", "", f.cfg).Generate(ctxFor(t), "", user, "")
	return text, err
}

// A background call: plan mode, no server, an empty folder, the origin, and no
// workbench row.
func TestAgyBatchModeIsPlan(t *testing.T) {
	f := newFakeAgy(t)
	t.Setenv(aiconsent.TerminalSessionEnv, "42")
	ctx := aiconsent.WithAdmitted(ctxFor(t), "phase:digests")
	text, _, session, err := NewGenerator("", "", f.cfg).Generate(ctx, "be short", "/hi", "")
	require.NoError(t, err)
	assert.Equal(t, "Hello", text)
	assert.Empty(t, session)
	assert.Contains(t, normal(f.requests(t, "session/set_config_option")), `"configId":"mode","value":"plan"`)
	require.Len(t, f.requests(t, "session/new"), 1)
	assert.Contains(t, f.requests(t, "session/new")[0], `"mcpServers":[]`)
	assert.Contains(t, f.requests(t, "session/prompt")[0], `Instructions:\n\nbe short\n\nRequest:\n\n/hi`)
	assert.Equal(t, []string{""}, f.lines(t, "files"), "agy runs in an empty folder")
	env := f.lines(t, "env")
	assert.Contains(t, env, aiconsent.EnvOrigin+"=background")
	assert.Contains(t, env, "HOME="+f.home, "another HOME would lose the sign-in")
	assert.NotContains(t, strings.Join(env, "\n"), aiconsent.TerminalSessionEnv)
	f.assertGone(t)
}

// Without its mode no prompt is sent: agy would run in the owner's default.
func TestAgyModeRequired(t *testing.T) {
	for name, call := range callers {
		f := newFakeAgy(t, noMode)
		assert.Equal(t, providers.Capability, failureOf(t, call(t, f)).Category, name)
		assert.Empty(t, f.requests(t, "session/prompt"), name)
	}
}

// A signed-out agy is told so to the owner. Nothing opens a browser for it.
func TestAgyNoBrowserFromBackground(t *testing.T) {
	check := func(t *testing.T, f *fakeAgy, err error) {
		t.Helper()
		assert.Equal(t, providers.Auth, failureOf(t, err).Category)
		assert.Contains(t, err.Error(), "Sign in to Antigravity CLI")
		assert.Empty(t, f.requests(t, "authenticate"))
		assert.Len(t, f.roots(t), 1, "no login command, and no second try")
	}
	for name, call := range callers {
		t.Run(name, func(t *testing.T) {
			f := newFakeAgy(t, signedOut)
			check(t, f, call(t, f))
			assert.Empty(t, f.requests(t, "session/prompt"))
		})
	}
	t.Run("signed out while it runs", func(t *testing.T) {
		f := newFakeAgy(t)
		_, err := generateOn(t, f, play(fails(-32000, "Authentication required")))
		check(t, f, err)
	})
}

func TestAgyFailuresAreTyped(t *testing.T) {
	kit := func(scenario, prompt string) func(*testing.T) (string, error) {
		return func(t *testing.T) (string, error) { return generateOn(t, kitAgy(t, scenario), prompt) }
	}
	fake := func(messages ...string) func(*testing.T) (string, error) {
		return func(t *testing.T) (string, error) { return generateOn(t, newFakeAgy(t), play(messages...)) }
	}
	for name, c := range map[string]struct {
		call func(*testing.T) (string, error)
		want providers.ErrorCategory
	}{
		"dies at the start":          {kit("dies", "hi"), providers.Transport},
		"another protocol":           {kit("v2", "hi"), providers.Transport},
		"no protocol":                {kit("garbage", "hi"), providers.Transport},
		"dies in the turn":           {fake(says("par"), `{"do":"exit"}`), providers.Transport},
		"an empty answer":            {fake(endsWith("end_turn")), providers.InvalidOutput},
		"a refusal":                  {fake(says("no"), endsWith("refusal")), providers.Policy},
		"too many requests":          {fake(says("a"), endsWith("max_turn_requests")), providers.Budget},
		"cut":                        {fake(says("a"), endsWith("max_tokens")), providers.InvalidOutput},
		"a tool, though it has none": {fake(toolCall("tool_call", "completed", "t", readTool, `{"Path":"/etc/hosts"}`), says("x"), endsWith("end_turn")), providers.Capability},
		"asks, though it has none":   {fake(asks("t", mcpTool, ownInput), says("x"), endsWith("end_turn")), providers.Capability},
	} {
		t.Run(name, func(t *testing.T) {
			text, err := c.call(t)
			assert.Equal(t, c.want, failureOf(t, err).Category, logredact.Full(err))
			assert.Empty(t, text)
		})
	}
	t.Run("leaves without an end", func(t *testing.T) {
		_, err := generateOn(t, newFakeAgy(t), play(says("par"), `{"do":"leave"}`))
		assert.Equal(t, providers.InvalidOutput, failureOf(t, err).Category, logredact.Full(err))
	})
	t.Run("cancelled before it starts", func(t *testing.T) {
		f := newFakeAgy(t)
		ctx, cancel := context.WithCancel(ctxFor(t))
		cancel()
		_, _, _, err := NewGenerator("", "", f.cfg).Generate(ctx, "", "hi", "")
		assert.Equal(t, providers.Cancelled, failureOf(t, err).Category)
		assert.Empty(t, f.launches(t))
	})
	t.Run("not installed", func(t *testing.T) {
		isolateLookup(t)
		_, _, _, err := NewGenerator("", "", cfg("")).Generate(ctxFor(t), "", "hi", "")
		assert.Equal(t, providers.Transport, failureOf(t, err).Category)
	})
}

// after gives a call whose agy hangs behind its first words, and what ends it
// then: end runs once those words are there.
func after(t *testing.T, f *fakeAgy, ctx context.Context, act string, end func()) error {
	t.Helper()
	r := NewGenerator("", "gemini-4-hydrogen-low", f.cfg).request(ctx, "", play(used(1, 1), used(20, 7), says("partial"), act, endsWith("cancelled")))
	_, _, _, err := oneShot(ctx, r, false, func(ai.StreamChunk) { end() })
	return err
}

// A turn has one row, with agy's last count of it; the counts are not added up,
// and thoughts are in the output already. A turn cut half-way has the count so
// far.
func TestAgyUsageLedgerOneRowPerTurn(t *testing.T) {
	calls := ledger(t)
	want := func(t *testing.T, c llmusage.Call, ok bool, tokens llmusage.Tokens) {
		t.Helper()
		assert.Equal(t, string(ID), c.Provider)
		assert.Equal(t, ok, c.OK)
		assert.False(t, c.Estimated)
		assert.Equal(t, tokens, c.Tokens)
	}
	t.Run("the captured turn", func(t *testing.T) {
		before := len(calls())
		f := newFakeAgy(t)
		c := NewClient("", "x.db", f.cfg)
		_, usage, err := c.QuerySync(ctxFor(t), "", capturedTurn(t), "")
		require.NoError(t, err, logredact.Full(err))
		tokens := llmusage.Tokens{Input: 14782, Output: 356, CacheRead: 16779}
		require.Len(t, calls(), before+1)
		want(t, calls()[before], true, tokens)
		assert.Equal(t, tokens, usage.Tokens)
	})
	t.Run("cancelled", func(t *testing.T) {
		before := len(calls())
		f := newFakeAgy(t)
		ctx, cancel := context.WithCancel(ctxFor(t))
		assert.Equal(t, providers.Cancelled, failureOf(t, after(t, f, ctx, `{"do":"await"}`, cancel)).Category)
		require.Len(t, calls(), before+1)
		want(t, calls()[before], false, llmusage.Tokens{Input: 20, Output: 7, CacheRead: 3})
		assert.Equal(t, "gemini-4-hydrogen-low", calls()[before].Model)
		f.assertGone(t)
	})
	t.Run("crashed", func(t *testing.T) {
		before := len(calls())
		_, err := generateOn(t, newFakeAgy(t), play(used(20, 7), `{"do":"exit"}`))
		require.ErrorIs(t, err, ErrTransportCrashed)
		require.Len(t, calls(), before+1)
		want(t, calls()[before], false, llmusage.Tokens{Input: 20, Output: 7, CacheRead: 3})
	})
	t.Run("no count", func(t *testing.T) {
		before := len(calls())
		_, err := generateOn(t, newFakeAgy(t), play(says("words"), endsWith("end_turn")))
		require.NoError(t, err)
		require.Len(t, calls(), before+1)
		assert.True(t, calls()[before].Estimated)
	})
	t.Run("no prompt", func(t *testing.T) {
		before := len(calls())
		_, err := generateOn(t, newFakeAgy(t, signedOut), "hi")
		require.Error(t, err)
		assert.Len(t, calls(), before)
	})
}

// An agy that heeds nothing is killed, with a cancel and with a deadline.
func TestAgyHangIsKilled(t *testing.T) {
	shortGrace(t)
	t.Run("cancel", func(t *testing.T) {
		f := newFakeAgy(t)
		ctx, cancel := context.WithCancel(ctxFor(t))
		assert.Equal(t, providers.Cancelled, failureOf(t, after(t, f, ctx, `{"do":"hang"}`, cancel)).Category)
		f.assertGone(t)
	})
	t.Run("deadline", func(t *testing.T) {
		f := newFakeAgy(t)
		e := expired{Context: ctxFor(t), done: make(chan struct{})}
		err := after(t, f, e, `{"do":"hang"}`, sync.OnceFunc(func() { close(e.done) }))
		assert.Equal(t, providers.Timeout, failureOf(t, err).Category)
		f.assertGone(t)
	})
}

// A model's used-up limit names that model as the caller spelled it, which is
// what the router compares.
func TestAgyQuotaFailureNamesModel(t *testing.T) {
	var said struct{ Message string }
	require.NoError(t, json.Unmarshal(readFile(t, "testdata/failures/quota_model_synthetic.txt"), &said))
	const model = "gemini-4-hydrogen-low"
	f := newFakeAgy(t)
	_, _, _, err := NewGenerator("light", model, f.cfg).Generate(ctxFor(t), "", play(fails(-32603, said.Message)), "")
	got := failureOf(t, err)
	assert.Equal(t, providers.Quota, got.Category)
	assert.Equal(t, "model", got.Scope)
	assert.Equal(t, model, got.Bucket)
	assert.Equal(t, *got, module{}.ClassifyFailure(err), "the facet passes it on unchanged")
	assert.Len(t, f.launches(t), 1)
}

// With no model configured the limit is of a model the caller never named. Its
// name must not reach the router, which would take the limit for the whole
// account's.
func TestAgyQuotaWithoutAModel(t *testing.T) {
	var said struct{ Message string }
	require.NoError(t, json.Unmarshal(readFile(t, "testdata/failures/quota_model_synthetic.txt"), &said))
	turn := play(fails(-32603, said.Message))
	for name, call := range map[string]func(f *fakeAgy) error{
		"generator": func(f *fakeAgy) error { _, err := generateOn(t, f, turn); return err },
		"client": func(f *fakeAgy) error {
			_, _, err := NewClient("", "", f.cfg).QuerySync(ctxFor(t), "", turn, "")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls := ledger(t)
			got := failureOf(t, call(newFakeAgy(t)))
			assert.Equal(t, providers.Unknown, got.Category)
			assert.Empty(t, got.Scope)
			assert.Empty(t, got.Bucket)
			require.Len(t, calls(), 1)
			assert.Equal(t, "gemini-4-hydrogen", calls()[0].Model, "the ledger has the session's model")
		})
	}
}

// What agy says of the account stays out of the error's text.
func TestAgyErrorHasNoAccount(t *testing.T) {
	_, err := generateOn(t, newFakeAgy(t), play(fails(-32603, "no luck, user@example.com")))
	assert.Equal(t, providers.Unknown, failureOf(t, err).Category)
	assert.NotContains(t, err.Error(), "user@")
	assert.Contains(t, logredact.Full(err), "user@")
}

func TestAgyImage(t *testing.T) {
	f := newFakeAgy(t)
	g := NewGenerator("", "", f.cfg)
	image := filepath.Join(t.TempDir(), "a.png")
	require.NoError(t, os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n0000"), 0o600))
	_, _, err := g.GenerateWithImage(ctxFor(t), "", "what is it", image, "")
	require.Error(t, err, "no work directory")
	root := filepath.Join(t.TempDir(), "media")
	text, _, err := g.GenerateWithImage(digest.WithWorkDir(ctxFor(t), root), "", "what is it", image, "")
	require.NoError(t, err)
	assert.Equal(t, "Hello", text)
	assert.Contains(t, f.requests(t, "session/prompt")[0], `"mimeType":"image/png"`)
	left, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, left)

	notes := filepath.Join(t.TempDir(), "a.txt")
	require.NoError(t, os.WriteFile(notes, []byte("words"), 0o600))
	_, _, err = g.GenerateWithImage(digest.WithWorkDir(ctxFor(t), root), "", "what is it", notes, "")
	assert.Equal(t, providers.Capability, failureOf(t, err).Category)

	launches := len(f.launches(t))
	pipe := filepath.Join(t.TempDir(), "pipe.png")
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	large := filepath.Join(t.TempDir(), "large.png")
	require.NoError(t, os.WriteFile(large, []byte("\x89PNG\r\n\x1a\n0000"), 0o600))
	require.NoError(t, os.Truncate(large, 1<<30)) // sparse
	for _, path := range []string{pipe, large, t.TempDir(), filepath.Join(t.TempDir(), "missing.png")} {
		_, _, err = g.GenerateWithImage(digest.WithWorkDir(ctxFor(t), root), "", "what is it", path, "")
		assert.Equal(t, providers.Capability, failureOf(t, err).Category, path)
	}
	assert.Len(t, f.launches(t), launches, "refused before agy starts")
}

// The light tier runs the light model.
func TestAgyTiers(t *testing.T) {
	g := NewGenerator("small", "big", nil)
	assert.Equal(t, "small", g.request(digest.WithModelTier(context.Background(), digest.TierLight), "", "").model)
	assert.Equal(t, "big", g.request(context.Background(), "", "").model)
	assert.Equal(t, providers.BatchText, g.InvocationProfile())
}

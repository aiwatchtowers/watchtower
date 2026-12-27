package localonly

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
	"watchtower/internal/sessions"
)

// sendRig is a rig whose local model is missing for long enough and whose owner
// allowed sending. The cloud asks what cmd's leaf asks (ask).
type sendRig struct {
	*rig
	mu      sync.Mutex
	age     time.Duration // of the outage
	seenAgo time.Duration
	noRow   bool
	rowErr  error
	sentErr error // of writing the list entry
	entries []SentEntry
	events  recorder                                  // "entry <provider>" and "sent <provider>", in order
	before  func()                                    // while the call waits for a worker
	answer  func(ctx context.Context) (string, error) // of the provider, "cloud" when nil
}

func newSendRig(t *testing.T) *sendRig {
	t.Helper()
	policytest.Set(t, nil)
	r := &sendRig{rig: newRig(t, config.LocalOnlySlack), age: 31 * time.Minute, seenAgo: time.Minute}
	r.setting = sendingSettings()
	r.state = localserver.State{Reachable: true} // the model is not installed
	settings := r.d.Settings
	r.d.Settings = func() (config.AIConfig, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return settings()
	}
	check := func(context.Context, string, string) (localserver.State, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.state, nil
	}
	r.d.CheckLocal, r.d.CheckOnThisMac = check, check
	r.d.HostWaits = func() bool { return false }
	r.d.Outage = func(context.Context) (Outage, bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.outage(), !r.noRow, r.rowErr
	}
	r.d.RecordSent = func(_ context.Context, e SentEntry) error {
		if r.sentErr != nil {
			return r.sentErr
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.entries = append(r.entries, e)
		r.events.add("entry " + e.Provider)
		return nil
	}
	r.cloud.on = r.ask("claude")
	return r
}

// logged keeps the lines of the log from now on.
func (r *sendRig) logged() *recorder {
	lines := &recorder{}
	r.d.Logf = func(format string, args ...any) { lines.add(fmt.Sprintf(format, args...)) }
	return lines
}

func (r *sendRig) outage() Outage {
	now := time.Now().Round(0)
	return Outage{Since: now.Add(-r.age), Seen: now.Add(-r.seenAgo), Server: "http://localhost:11434", Model: "local-model"}
}

// change changes the rig while a call may read it.
func (r *sendRig) change(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

// ask is what cmd's leaf does for provider.
func (r *sendRig) ask(provider string) func(context.Context, int, string) (string, error) {
	return func(ctx context.Context, _ int, _ string) (string, error) {
		if r.before != nil {
			r.before()
		}
		if err := CheckLeaving(ctx, r.d.Settings, false); err != nil {
			return "", err
		}
		digest.NoteProvider(ctx, provider)
		if err := digest.CheckSend(ctx); err != nil {
			return "", err
		}
		r.events.add("sent " + provider)
		if r.answer != nil {
			return r.answer(ctx)
		}
		return "cloud", nil
	}
}

// leaves is the cloud with the reserve on: claude, then codex.
func (r *sendRig) leaves(wrap wrapLeaf) digest.Generator {
	cfg := *r.cfg
	cfg.AI.Provider = "claude"
	cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex"}
	leaf := func(provider string) digest.Generator { return wrap(provider, &fakeGen{on: r.ask(provider)}) }
	return providerrouting.WrapGenerator(&cfg, leaf("claude"), leaf,
		providerrouting.GeneratorOptions{Router: &providerrouting.Router{Allowed: func(string) error { return nil }}})
}

// wrapLeaf puts something around the generator of provider.
type wrapLeaf func(provider string, g digest.Generator) digest.Generator

func bare(_ string, g digest.Generator) digest.Generator { return g }

func brokenServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func outOfQuota(provider string) error {
	return providers.WithFailure(provider, providers.Quota, errors.New("out of quota"))
}

// requireStaysHere asserts that no provider got the text and no entry says so.
func (r *sendRig) requireStaysHere(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	assert.True(t, NotSent(err), "%v", err)
	assert.False(t, digest.HitCallCap(err))
	assert.Empty(t, r.events.all())
}

func (r *sendRig) requireWaits(t *testing.T, err error, want Reason) {
	t.Helper()
	requireWaitReason(t, err, want)
	assert.True(t, digest.ProviderDeferred(err))
	r.requireStaysHere(t, err)
}

func TestSend_OnlyWhenOpen(t *testing.T) {
	stopped := stoppedServer()
	for name, tc := range map[string]struct {
		set  func(*sendRig)
		want Reason // "" = sent, for the model that is missing
	}{
		"open":                      {func(*sendRig) {}, ""},
		"open for exactly 30 min":   {func(r *sendRig) { r.age = 30 * time.Minute }, ""},
		"a second too early":        {func(r *sendRig) { r.age = 30*time.Minute - time.Second }, ModelMissing},
		"nobody looked lately":      {func(r *sendRig) { r.seenAgo = 3 * time.Minute }, ModelMissing},
		"seen in the future":        {func(r *sendRig) { r.seenAgo = -time.Minute }, ModelMissing},
		"no row":                    {func(r *sendRig) { r.noRow = true }, ModelMissing},
		"unreadable row":            {func(r *sendRig) { r.rowErr = errors.New("no such table") }, ModelMissing},
		"the choice is wait":        {func(r *sendRig) { r.setting.LocalOnly.WhenUnavailable = "wait" }, ModelMissing},
		"another model was watched": {func(r *sendRig) { r.setting.LocalOnly.Model = "other" }, ModelMissing},
		"another server was watched": {func(r *sendRig) {
			r.setting.OllamaURL = "http://localhost:1"
		}, ModelMissing},
		"no outage function": {func(r *sendRig) { r.d.Outage = nil }, ModelMissing},
		"no list":            {func(r *sendRig) { r.d.RecordSent = nil }, ModelMissing},
		"refused server": {func(r *sendRig) {
			r.d.CheckLocal = realCheck(stopped)
			r.noRow = true
		}, ServerDown},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t)
			tc.set(r)
			text, err := call(background("digest.channel"), r.wrap())
			assert.Empty(t, r.local.tags())
			if tc.want != "" {
				r.requireWaits(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "cloud", text)
			require.Len(t, r.entries, 1)
			e := r.entries[0]
			assert.WithinDuration(t, time.Now(), e.At, time.Minute)
			assert.WithinDuration(t, r.outage().Since, e.Outage, time.Minute)
			e.At, e.Outage = time.Time{}, time.Time{}
			assert.Equal(t, SentEntry{Tag: "digest.channel", Sources: []string{"slack"}, Provider: "claude", Reason: "model_missing"}, e)
		})
	}
}

// A model that this call loaded was there a moment ago, so when it is gone
// under the lock the call waits. One that the load did not find is sent, with
// the lock held.
func TestSend_MissingUnderTheLock(t *testing.T) {
	refused := realCheck(stoppedServer())
	ready := func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}, nil
	}
	for name, tc := range map[string]struct {
		after stateCheck
		want  Reason
	}{
		"loaded, then refused": {refused, ServerDown},
		"loaded, then no such model": {func(context.Context, string, string) (localserver.State, error) {
			return localserver.State{Reachable: true}, nil
		}, ModelMissing},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t)
			r.d.CheckLocal, r.d.CheckOnThisMac = ready, tc.after
			_, err := call(background("digest.channel"), r.wrap())
			r.requireWaits(t, err, tc.want)
			assert.Empty(t, r.local.tags())
		})
	}
	t.Run("loaded, then refused after the wait for the lock", func(t *testing.T) {
		r := newSendRig(t)
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		loads := 0
		r.d.CheckLocal = func(ctx context.Context, url, model string) (localserver.State, error) {
			if loads++; loads > 1 {
				return refused(ctx, url, model)
			}
			time.AfterFunc(200*time.Millisecond, unlock)
			return ready(ctx, url, model)
		}
		r.d.CheckOnThisMac = refused
		_, err = call(background("digest.channel"), r.wrap())
		r.requireWaits(t, err, ServerDown)
		assert.Empty(t, r.local.tags())
	})
	t.Run("not there for the load", func(t *testing.T) {
		r := newSendRig(t)
		r.d.CheckLocal, r.d.CheckOnThisMac = refused, refused
		r.answer = func(context.Context) (string, error) {
			held, err := fsutil.ProbeLockFile(r.lockPath(lockFile))
			assert.NoError(t, err)
			assert.True(t, held, "ticked data leaves one call at a time")
			return "cloud", nil
		}
		text, err := call(background("digest.channel"), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, "cloud", text)
		require.Len(t, r.entries, 1)
		assert.Equal(t, "server_down", r.entries[0].Reason)
		assert.Empty(t, r.local.tags())
	})
}

// What the caller gives the cloud call and gets from it.
func TestSend_CallIsPassedWhole(t *testing.T) {
	r := newSendRig(t)
	cloud := &passGen{}
	g := Wrap(r.cfg, cloud, r.d)
	text, usage, next, err := g.Generate(background("digest.channel"), "s", "u", "session-1")
	require.NoError(t, err)
	assert.Equal(t, []string{"s", "u", "session-1"}, cloud.args)
	assert.Equal(t, "text", text)
	assert.Same(t, passUsage, usage)
	assert.Equal(t, "session-2", next)
	tag, _ := digest.SourceFromContext(cloud.ctx)
	assert.Equal(t, "digest.channel", tag)
}

// With the choice made and the outage long enough, everything else still waits
// or fails as it does today.
func TestSend_NeverFor(t *testing.T) {
	stopped := stoppedServer()
	ready := localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}
	broken := func(err error) stateCheck {
		return func(context.Context, string, string) (localserver.State, error) { return localserver.State{}, err }
	}
	for name, tc := range map[string]struct {
		set func(*testing.T, *sendRig)
		ctx func(context.Context) context.Context
	}{
		"battery": {set: func(_ *testing.T, r *sendRig) { r.d.OnBattery = func() (bool, error) { return true, nil } }},
		"context too small": {set: func(_ *testing.T, r *sendRig) {
			r.state = ready
			r.state.ContextTokens = 8_000
		}},
		"busy": {ctx: WithoutQueue, set: func(t *testing.T, r *sendRig) {
			unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
			require.NoError(t, err)
			t.Cleanup(unlock)
		}},
		"local AI forbidden": {set: func(_ *testing.T, r *sendRig) { r.d.Allowed = func() error { return errors.New("no") } }},
		"sending forbidden": {set: func(t *testing.T, _ *sendRig) {
			policytest.Set(t, map[string]any{policy.KeyAllowCloudWhenLocalUnavailable: false})
		}},
		"consent": {set: func(_ *testing.T, r *sendRig) {
			r.d.Consent = func(context.Context) error { return aiconsent.ErrPaused }
		}},
		"settings unread":   {set: func(_ *testing.T, r *sendRig) { r.readErr = errors.New("damaged") }},
		"slow server":       {set: func(_ *testing.T, r *sendRig) { r.d.CheckLocal = broken(context.DeadlineExceeded) }},
		"no valid answer":   {set: func(_ *testing.T, r *sendRig) { r.d.CheckLocal = realCheck(brokenServer(t)) }},
		"address elsewhere": {set: func(_ *testing.T, r *sendRig) { r.state = localserver.State{} }},
		"model elsewhere":   {set: func(_ *testing.T, r *sendRig) { r.state = localserver.State{Reachable: true, Installed: true} }},
		"unknown error":     {set: func(_ *testing.T, r *sendRig) { r.d.CheckLocal = broken(errors.New("odd")) }},
		"model does not load": {set: func(_ *testing.T, r *sendRig) {
			r.d.CheckLocal = func(context.Context, string, string) (localserver.State, error) {
				return localserver.State{Reachable: true, Installed: true, OnThisMac: true}, errors.New("loading the model")
			}
		}},
		"refused during the load": {set: func(_ *testing.T, r *sendRig) {
			r.d.CheckLocal = func(ctx context.Context, url, model string) (localserver.State, error) {
				_, err := realCheck(stopped)(ctx, url, model)
				return localserver.State{Installed: true, OnThisMac: true}, err
			}
		}},
		"a lock that does not open": {set: func(t *testing.T, r *sendRig) {
			require.NoError(t, os.Symlink(lockFile, r.lockPath(lockFile))) // a loop
		}},
		"too long": {set: func(_ *testing.T, r *sendRig) {
			r.state = ready
			r.state.ContextTokens = minContextTokens
		}},
		"shortened":                               {ctx: WithShortened},
		"always-on host":                          {set: func(_ *testing.T, r *sendRig) { r.d.HostWaits = func() bool { return true } }},
		"nobody knows the host":                   {set: func(_ *testing.T, r *sendRig) { r.d.HostWaits = nil }},
		"main provider is Ollama":                 {set: func(_ *testing.T, r *sendRig) { r.setting.Provider, r.setting.InFile.Provider = "ollama", "ollama" }},
		"the call goes to Ollama":                 {set: func(_ *testing.T, r *sendRig) { r.cloud.on = r.ask("ollama") }},
		"the call goes to another cloud provider": {set: func(_ *testing.T, r *sendRig) { r.cloud.on = r.ask("opencode") }},
		"the call goes to nobody":                 {set: func(_ *testing.T, r *sendRig) { r.cloud.on = r.ask("nobody") }},
		"carried text, no fitting": {ctx: func(ctx context.Context) context.Context {
			return digest.WithCarriedSources(digest.WithSource(ctx, "day_plan.generate"), digest.RawSlack)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSendRig(t)
			if tc.set != nil {
				tc.set(t, r)
			}
			ctx := background("digest.channel")
			if tc.ctx != nil {
				ctx = tc.ctx(ctx)
			}
			long := strings.Repeat("7", (minContextTokens-replyTokens)*3+1)
			_, _, _, err := r.wrap().Generate(ctx, "", long, "")
			require.Error(t, err)
			assert.Empty(t, r.events.all(), "%v", err)
			assert.Empty(t, r.local.tags())
		})
	}

	t.Run("one item's timeout", func(t *testing.T) {
		r := newSendRig(t)
		r.state = ready
		r.local.on = func(_ context.Context, n int, _ string) (string, error) {
			if n == 1 {
				return "", context.DeadlineExceeded
			}
			return "OK", nil
		}
		_, err := call(background("digest.channel"), r.wrap())
		requireItem(t, err, TimedOut)
		assert.Empty(t, r.events.all())
	})
	t.Run("the server is gone after it had the prompt", func(t *testing.T) {
		r := newSendRig(t)
		r.state = ready
		r.local.on = func(context.Context, int, string) (string, error) {
			return "", providers.OllamaFailure(404, "model not found", errors.New("HTTP 404"))
		}
		_, err := call(background("digest.channel"), r.wrap())
		requireWaitReason(t, err, ModelMissing)
		assert.Empty(t, r.events.all())
	})
	t.Run("image", func(t *testing.T) {
		r := newSendRig(t)
		ig, ok := digest.ImageCapable(r.wrap())
		require.True(t, ok)
		_, _, err := ig.GenerateWithImage(digest.WithRawSources(background("media.describe"), digest.RawSlack), "", "", "", "")
		require.ErrorIs(t, err, digest.ErrImageHeld)
		assert.Empty(t, r.events.all())
		assert.Empty(t, r.cloud.tags())
	})
	t.Run("the owner's test", func(t *testing.T) {
		r := newSendRig(t)
		_, err := Test(button(""), r.cfg, r.setting, r.d)
		requireWaitReason(t, err, ModelMissing)
		assert.Empty(t, r.entries)
	})
}

// Between the guard's decision and the send anything may change.
func TestSend_LastCheckDecides(t *testing.T) {
	changes := map[string]struct {
		change func(*testing.T, *sendRig)
		want   Reason // "" = goes as any cloud call, without an entry
		// lock is the reason when the change came during the wait for the lock,
		// after which the local model is asked first.
		lock Reason
	}{
		"back to wait": {change: func(_ *testing.T, r *sendRig) { r.setting.LocalOnly.WhenUnavailable = "wait" }, want: ModelMissing},
		"unticked":     {change: func(_ *testing.T, r *sendRig) { r.setting.LocalOnly.Sources = []string{"email"} }},
		"policy": {change: func(t *testing.T, _ *sendRig) {
			policytest.Set(t, map[string]any{policy.KeyAllowCloudWhenLocalUnavailable: false})
		}, want: ModelMissing},
		"the count ended":  {change: func(_ *testing.T, r *sendRig) { r.noRow = true }, want: ModelMissing},
		"nobody looks":     {change: func(_ *testing.T, r *sendRig) { r.seenAgo = 3 * time.Minute }, want: ModelMissing},
		"another model":    {change: func(_ *testing.T, r *sendRig) { r.setting.LocalOnly.Model = "other" }, want: ModelMissing},
		"settings damaged": {change: func(_ *testing.T, r *sendRig) { r.readErr = errors.New("damaged") }, want: SettingsUnread},
	}
	check := func(t *testing.T, r *sendRig, text string, err error, want Reason) {
		if want != "" {
			r.requireWaits(t, err, want)
			return
		}
		require.NoError(t, err)
		assert.Equal(t, "cloud", text)
		assert.Equal(t, []string{"sent claude"}, r.events.all())
	}
	for name, tc := range changes {
		t.Run("for a worker/"+name, func(t *testing.T) {
			r := newSendRig(t)
			r.before = func() { r.change(func() { tc.change(t, r) }) }
			text, err := call(background("digest.channel"), r.wrap())
			check(t, r, text, err, tc.want)
			assert.Len(t, r.cloud.tags(), 1, "asked once: a refused send is not decided a second time")
		})
		t.Run("for the lock/"+name, func(t *testing.T) {
			r := newSendRig(t)
			g := r.wrap()
			synctest.Test(t, func(t *testing.T) {
				unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
				require.NoError(t, err)
				time.AfterFunc(time.Minute, func() {
					r.change(func() { tc.change(t, r) })
					unlock()
				})
				text, err := call(background("digest.channel"), g)
				check(t, r, text, err, tc.want)
			})
		})
	}

	// The other model that was chosen meanwhile is missing as long.
	t.Run("the outage is another model's", func(t *testing.T) {
		r := newSendRig(t)
		outage := r.d.Outage
		r.before = func() { r.change(func() { r.setting.LocalOnly.Model = "other" }) }
		r.d.Outage = func(ctx context.Context) (Outage, bool, error) {
			o, ok, err := outage(ctx)
			r.change(func() { o.Model = r.setting.LocalOnly.Model })
			return o, ok, err
		}
		_, err := call(background("digest.channel"), r.wrap())
		r.requireWaits(t, err, ModelMissing)
	})
	t.Run("the same model in another case", func(t *testing.T) {
		r := newSendRig(t)
		r.before = func() { r.change(func() { r.setting.LocalOnly.Model = "Local-Model" }) }
		_, err := call(background("digest.channel"), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, []string{"entry claude", "sent claude"}, r.events.all())
	})
	t.Run("the caller's own check", func(t *testing.T) {
		r := newSendRig(t)
		closed := errors.New("closed")
		_, err := call(digest.WithSendCheck(background("digest.channel"), func() error { return closed }), r.wrap())
		require.ErrorIs(t, err, closed)
		assert.Empty(t, r.events.all())
	})
	t.Run("the server is back after the lock", func(t *testing.T) {
		r := newSendRig(t)
		g := r.wrap()
		synctest.Test(t, func(t *testing.T) {
			unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
			require.NoError(t, err)
			time.AfterFunc(time.Minute, func() {
				r.change(func() {
					r.state = localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}
				})
				unlock()
			})
			text, err := call(background("digest.channel"), g)
			require.NoError(t, err)
			assert.Equal(t, localReply, text)
			assert.Empty(t, r.events.all())
		})
	})
}

func TestSend_EntryBeforeText(t *testing.T) {
	t.Run("one attempt", func(t *testing.T) {
		r := newSendRig(t)
		_, err := call(background("digest.channel"), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, []string{"entry claude", "sent claude"}, r.events.all())
	})
	t.Run("the reserve is a second one", func(t *testing.T) {
		r := newSendRig(t)
		r.answer = func(context.Context) (string, error) {
			if slices.Contains(r.events.all(), "sent codex") {
				return "cloud", nil
			}
			return "", outOfQuota("claude")
		}
		_, err := call(background("digest.channel"), Wrap(r.cfg, r.leaves(bare), r.d))
		require.NoError(t, err)
		assert.Equal(t, []string{"entry claude", "sent claude", "entry codex", "sent codex"}, r.events.all())
	})
	t.Run("the default provider has a name", func(t *testing.T) {
		r := newSendRig(t)
		r.cloud.on = r.ask("")
		_, err := call(background("digest.channel"), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, config.DefaultAIProvider, r.entries[0].Provider)
	})
	t.Run("no entry, no call", func(t *testing.T) {
		for name, cloud := range map[string]func(*sendRig) digest.Generator{
			"one provider": func(r *sendRig) digest.Generator { return r.cloud },
			"reserve on":   func(r *sendRig) digest.Generator { return r.leaves(bare) },
		} {
			r := newSendRig(t)
			r.sentErr = errors.New("database is read-only")
			var logs recorder
			r.d.Logf = func(format string, args ...any) { logs.add(strings.TrimSpace(fmt.Sprintf(format, args...))) }
			_, err := call(background("digest.channel"), Wrap(r.cfg, cloud(r), r.d))
			r.requireWaits(t, err, ModelMissing)
			last := logs.all()[len(logs.all())-1]
			assert.Contains(t, last, "digest.channel", name)
			assert.Contains(t, last, "database is read-only", name)
		}
	})
}

// A leaf that does not say whom it asks gets nothing.
func TestSend_NoProviderNoted(t *testing.T) {
	r := newSendRig(t)
	logged := r.logged()
	r.cloud.on = func(ctx context.Context, _ int, _ string) (string, error) {
		if err := digest.CheckSend(ctx); err != nil {
			return "", err
		}
		r.events.add("sent")
		return "cloud", nil
	}
	_, err := call(background("digest.channel"), r.wrap())
	r.requireWaits(t, err, ModelMissing)
	assert.Contains(t, logged.all(), "local model: digest.channel waits: Model isn't installed (the provider was not named, or takes no ticked data)")

	t.Run("the note of the first attempt is not the second's", func(t *testing.T) {
		r := newSendRig(t)
		r.cloud.on = func(ctx context.Context, _ int, _ string) (string, error) {
			digest.NoteProvider(ctx, "claude")
			require.NoError(t, digest.CheckSend(ctx))
			return "", digest.CheckSend(ctx)
		}
		_, err := call(background("digest.channel"), r.wrap())
		requireWaitReason(t, err, ModelMissing)
		assert.Len(t, r.entries, 1)
	})
	t.Run("the caller's note is told too", func(t *testing.T) {
		r := newSendRig(t)
		var noted []string
		ctx := digest.WithProviderNote(background("digest.channel"), func(p string) { noted = append(noted, p) })
		_, err := call(ctx, r.wrap())
		require.NoError(t, err)
		assert.Equal(t, []string{"claude"}, noted)
	})
}

// The guard's own send is the only call of a ticked source CheckLeaving lets
// pass, and only while the last check is there to decide it.
func TestSend_OnlyTheGuardGetsPastCheckLeaving(t *testing.T) {
	r := newSendRig(t)
	plain := background("digest.channel")
	assert.ErrorIs(t, CheckLeaving(plain, r.d.Settings, false), tickedInQueue, "sending is open, but the guard did not send this")
	assert.ErrorIs(t, CheckLeaving(digest.WithCloudPlan(plain), r.d.Settings, false), tickedInQueue)
	checked := digest.WithSendCheck(plain, func() error { return nil })
	assert.ErrorIs(t, CheckLeaving(checked, r.d.Settings, false), tickedInQueue)

	r.cloud.on = func(ctx context.Context, _ int, _ string) (string, error) {
		require.NoError(t, CheckLeaving(ctx, r.d.Settings, false))
		require.NoError(t, CheckLeaving(ctx, r.d.Settings, false), "asking writes nothing and decides nothing")
		assert.Empty(t, r.entries)
		assert.ErrorIs(t, CheckLeaving(ctx, r.d.Settings, true), digest.ErrImageHeld, "an image never leaves")
		text, err := r.ask("claude")(ctx, 1, "")

		for name, check := range map[string]func() error{
			"allows": func() error { return nil }, "refuses": func() error { return errors.New("closed") },
		} {
			err := CheckLeaving(digest.WithSendCheck(ctx, check), r.d.Settings, false)
			requireWaitReason(t, err, ModelMissing)
			assert.NotErrorIs(t, err, tickedInQueue, "%s: no second decision", name)
		}
		_, again := r.ask("claude")(ctx, 1, "")
		requireWaitReason(t, again, ModelMissing) // a refusal holds for the whole call
		return text, err
	}
	text, err := call(plain, r.wrap())
	require.NoError(t, err)
	assert.Equal(t, "cloud", text)
	assert.Len(t, r.entries, 1)
}

// A leaf that lost the guard's check refuses, and the guard does not try again.
func TestSend_WithoutTheLastCheckNothingLeaves(t *testing.T) {
	r := newSendRig(t)
	logged := r.logged()
	ask := r.cloud.on
	r.cloud.on = func(ctx context.Context, n int, user string) (string, error) {
		return ask(digest.WithSendCheck(ctx, func() error { return nil }), n, user)
	}
	_, err := call(background("digest.channel"), r.wrap())
	r.requireWaits(t, err, ModelMissing)
	assert.Contains(t, logged.all(), "local model: digest.channel waits: Model isn't installed (the last check was lost on the way)")
	assert.Len(t, r.cloud.tags(), 1)
}

// Ticked while the call waited as an ordinary cloud call: it is decided once
// more, and that decision may send it, with an entry.
func TestSend_TickedInTheQueueIsSentWithAnEntry(t *testing.T) {
	r := newSendRig(t)
	r.setting.LocalOnly.Sources = nil
	r.before = func() { r.change(func() { r.setting.LocalOnly.Sources = []string{"slack"} }) }
	text, err := call(background("digest.channel"), r.wrap())
	require.NoError(t, err)
	assert.Equal(t, "cloud", text)
	assert.Equal(t, []string{"entry claude", "sent claude"}, r.events.all())
}

func TestSend_TenMinutes(t *testing.T) {
	hang := func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	clouds := map[string]func(*sendRig, wrapLeaf) digest.Generator{
		"one provider": func(r *sendRig, wrap wrapLeaf) digest.Generator { return wrap("claude", r.cloud) },
		"reserve on":   func(r *sendRig, wrap wrapLeaf) digest.Generator { return r.leaves(wrap) },
		"bounded": func(r *sendRig, wrap wrapLeaf) digest.Generator {
			return digest.WithCallTimeout(wrap("claude", r.cloud), digest.DaemonAICallTimeout)
		},
	}
	for name, cloud := range clouds {
		t.Run("sent/"+name, func(t *testing.T) {
			r := newSendRig(t)
			r.answer = hang
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithTimeout(background("digest.channel"), time.Minute)
				defer cancel()
				_, err := call(ctx, Wrap(r.cfg, cloud(r, bare), r.d))
				assert.Equal(t, callLimit, time.Since(start), "the caller's shorter deadline does not count")
				assert.True(t, digest.HitCallCap(err), "%v", err)
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.ErrorIs(t, err, digest.ErrAICall)
				assert.False(t, NotSent(err))
				assert.Nil(t, AsWait(err))
				assert.Len(t, r.entries, 1)
			})
		})
		t.Run("no free worker/"+name, func(t *testing.T) {
			r := newSendRig(t)
			synctest.Test(t, func(t *testing.T) {
				pool := sessions.NewSessionPool(1)
				_, err := pool.Acquire(t.Context())
				require.NoError(t, err)
				queued := func(_ string, g digest.Generator) digest.Generator { return digest.NewPooledGenerator(g, pool) }
				start := time.Now()
				_, err = call(background("digest.channel"), Wrap(r.cfg, cloud(r, queued), r.d))
				assert.Equal(t, callLimit, time.Since(start))
				r.requireWaits(t, err, ModelMissing)
			})
		})
	}
	t.Run("claude had it, codex never got a worker", func(t *testing.T) {
		r := newSendRig(t)
		r.answer = func(context.Context) (string, error) { return "", outOfQuota("claude") }
		synctest.Test(t, func(t *testing.T) {
			pool := sessions.NewSessionPool(1)
			_, err := pool.Acquire(t.Context())
			require.NoError(t, err)
			cloud := r.leaves(func(provider string, g digest.Generator) digest.Generator {
				if provider == "codex" {
					return digest.NewPooledGenerator(g, pool)
				}
				return g
			})
			_, err = call(background("digest.channel"), Wrap(r.cfg, cloud, r.d))
			requireWaitReason(t, err, ModelMissing)
			assert.False(t, digest.HitCallCap(err))
			assert.Equal(t, []string{"entry claude", "sent claude"}, r.events.all(), "the entry of the first stays")
		})
	})
	t.Run("a button and background work behind it", func(t *testing.T) {
		r := newSendRig(t)
		r.answer = hang
		g := r.wrap()
		synctest.Test(t, func(t *testing.T) {
			var wg sync.WaitGroup
			var hung, pressed error
			wg.Go(func() { _, hung = call(background("digest.channel"), g) })
			time.Sleep(time.Second)
			r.change(func() {
				r.state = localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}
			})
			start := time.Now()
			wg.Go(func() { _, pressed = call(button("inbox.style_sample"), g) })
			var text string
			var after error
			wg.Go(func() { text, after = call(background("digest.channel"), g) })
			wg.Wait()
			assert.True(t, digest.HitCallCap(hung))
			assert.NoError(t, pressed, "it took its place while the call ran")
			require.NoError(t, after)
			assert.Equal(t, localReply, text, "the local model goes on")
			assert.LessOrEqual(t, time.Since(start), callLimit)
		})
	})
	t.Run("the caller's cancel", func(t *testing.T) {
		r := newSendRig(t)
		r.answer = hang
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(background("digest.channel"))
			time.AfterFunc(time.Minute, cancel)
			start := time.Now()
			_, err := call(ctx, r.wrap())
			assert.ErrorIs(t, err, context.Canceled)
			assert.False(t, digest.HitCallCap(err))
			assert.Equal(t, time.Minute, time.Since(start))
		})
	})
}

// The last check reads the settings and the outage and writes the entry, and the
// call can end meanwhile: then the text does not go.
func TestSend_CallEndsDuringTheLastCheck(t *testing.T) {
	for _, tc := range []struct {
		name          string
		write, cancel bool
	}{
		{"limit, reading", false, false},
		{"limit, writing the entry", true, false},
		{"cancel, reading", false, true},
		{"cancel, writing the entry", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSendRig(t)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(background("digest.channel"))
				defer cancel()
				end := func() {
					if tc.cancel {
						cancel()
						time.Sleep(time.Second)
						return
					}
					time.Sleep(callLimit + time.Second)
				}
				asked := false
				r.before = func() { asked = true }
				outage, record := r.d.Outage, r.d.RecordSent
				r.d.Outage = func(ctx context.Context) (Outage, bool, error) {
					if asked && !tc.write {
						end()
					}
					return outage(ctx)
				}
				r.d.RecordSent = func(ctx context.Context, e SentEntry) error {
					err := record(ctx, e)
					if tc.write {
						end()
					}
					return err
				}
				_, err := call(ctx, r.wrap())
				if tc.cancel {
					assert.ErrorIs(t, err, context.Canceled)
				} else {
					requireWaitReason(t, err, ModelMissing)
				}
				assert.False(t, digest.HitCallCap(err))
				if tc.write {
					assert.Equal(t, []string{"entry claude"}, r.events.all(), "a written entry stays")
				} else {
					assert.Empty(t, r.events.all())
				}
			})
		})
	}
}

// A button that comes while ticked data is being sent waits its ten minutes.
func TestSend_ButtonBehindACallIsBusy(t *testing.T) {
	r := newSendRig(t)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		defer unlock()
		start := time.Now()
		_, err = call(button("inbox.style_sample"), g)
		r.requireWaits(t, err, Busy)
		assert.Equal(t, ownerWait, time.Since(start))
	})
}

// A button whose model is missing keeps its place before background work.
func TestSend_ButtonGoesFirst(t *testing.T) {
	r := newSendRig(t)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		var order recorder
		var wg sync.WaitGroup
		for _, ctx := range []context.Context{background("digest.channel"), button("inbox.style_sample")} {
			wg.Go(func() {
				_, err := call(ctx, g)
				assert.NoError(t, err)
				tag, _ := digest.SourceFromContext(ctx)
				order.add(tag)
			})
			time.Sleep(time.Second)
		}
		unlock()
		wg.Wait()
		assert.Equal(t, []string{"inbox.style_sample", "digest.channel"}, order.all())
	})
}

// Work sized for the cloud goes to neither model once it has to stay here.
func TestSend_PlannedButBack(t *testing.T) {
	ready := localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}
	long := strings.Repeat("7", 64_000*3)
	for name, tc := range map[string]struct {
		set   func(*sendRig)
		asked bool // the server may be asked
	}{
		"the server is back, the row is old": {func(r *sendRig) { r.state, r.seenAgo = ready, 3*time.Minute }, false},
		"the server is back":                 {func(r *sendRig) { r.state = ready }, true},
		"sending was turned off":             {func(r *sendRig) { r.setting.LocalOnly.WhenUnavailable = "wait" }, false},
		"back while it waits for a worker": {func(r *sendRig) {
			r.before = func() { r.change(func() { r.noRow = true }) }
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			for _, user := range []string{"user", long} {
				r := newSendRig(t)
				tc.set(r)
				asked := false
				check := r.d.CheckOnThisMac
				r.d.CheckOnThisMac = func(ctx context.Context, url, model string) (localserver.State, error) {
					asked = true
					return check(ctx, url, model)
				}
				r.d.CheckLocal = func(context.Context, string, string) (localserver.State, error) {
					t.Error("the model is loaded for work it does not get")
					return r.state, nil
				}
				_, _, _, err := r.wrap().Generate(digest.WithCloudPlan(background("digest.channel")), "", user, "")
				r.requireWaits(t, err, ModelBack)
				assert.Empty(t, r.local.tags())
				assert.Equal(t, tc.asked, asked)
			}
		})
	}
	t.Run("not planned", func(t *testing.T) {
		r := newSendRig(t)
		r.state = ready
		text, err := call(background("digest.channel"), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, localReply, text)
	})
	t.Run("still open", func(t *testing.T) {
		r := newSendRig(t)
		text, err := call(digest.WithCloudPlan(background("digest.channel")), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, "cloud", text)
	})
	t.Run("unticked", func(t *testing.T) {
		r := newSendRig(t)
		r.setting.LocalOnly.Sources = nil
		text, err := call(digest.WithCloudPlan(background("digest.channel")), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, "cloud", text)
	})
}

// The provider's leaf asks the organization's policy before the guard's last
// check, so a provider forbidden on the way ends the call there.
func TestSend_ForbiddenOnTheWay(t *testing.T) {
	// forbidden is a rig whose leaf finds the providers other than allowed
	// forbidden.
	forbidden := func(t *testing.T, allowed ...any) *sendRig {
		r := newSendRig(t)
		ask := r.cloud.on
		r.cloud.on = func(ctx context.Context, n int, tag string) (string, error) {
			policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: allowed})
			if err := providers.Allowed("claude"); err != nil {
				return "", err
			}
			return ask(ctx, n, tag)
		}
		return r
	}
	t.Run("the call waits", func(t *testing.T) {
		r := forbidden(t, "ollama")
		_, err := call(background("digest.channel"), r.wrap())
		r.requireWaits(t, err, ModelMissing)
	})
	t.Run("planned for the cloud", func(t *testing.T) {
		r := forbidden(t, "ollama")
		_, err := call(digest.WithCloudPlan(background("digest.channel")), r.wrap())
		r.requireWaits(t, err, ModelBack)
	})
	t.Run("the settings are lost too", func(t *testing.T) {
		r := forbidden(t, "ollama")
		leaf := r.cloud.on
		r.cloud.on = func(ctx context.Context, n int, tag string) (string, error) {
			r.change(func() { r.readErr = errors.New("unreadable") })
			return leaf(ctx, n, tag)
		}
		_, err := call(background("digest.channel"), r.wrap())
		r.requireWaits(t, err, SettingsUnread)
	})
	t.Run("unticked too: a cloud call like any other", func(t *testing.T) {
		r := forbidden(t, "ollama")
		leaf := r.cloud.on
		r.cloud.on = func(ctx context.Context, n int, tag string) (string, error) {
			r.change(func() { r.setting.LocalOnly.Sources = nil })
			return leaf(ctx, n, tag)
		}
		_, err := call(background("digest.channel"), r.wrap())
		require.ErrorIs(t, err, policy.ErrNotAllowed)
		assert.False(t, digest.ProviderDeferred(err))
	})
	t.Run("never ticked", func(t *testing.T) {
		r := forbidden(t, "ollama")
		r.setting.LocalOnly.Sources = nil
		_, err := call(background("digest.channel"), r.wrap())
		require.ErrorIs(t, err, policy.ErrNotAllowed)
		assert.False(t, digest.ProviderDeferred(err))
	})
	t.Run("allowed", func(t *testing.T) {
		r := forbidden(t, "ollama", "claude")
		text, err := call(background("digest.channel"), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, "cloud", text)
	})
}

// A provider's failure is that of any cloud call, and the text does not go out
// a second time.
func TestSend_CloudFailureKeepsItsPlace(t *testing.T) {
	t.Run("provider error", func(t *testing.T) {
		r := newSendRig(t)
		failed := errors.New("the provider failed")
		r.answer = func(context.Context) (string, error) { return "", failed }
		_, err := call(background("digest.channel"), r.wrap())
		assert.Equal(t, failed, err)
		assert.False(t, IsItemError(err), "no local attempt is counted")
		assert.Len(t, r.entries, 1)
		assert.Len(t, r.cloud.tags(), 1)
	})
	t.Run("both out of quota", func(t *testing.T) {
		r := newSendRig(t)
		r.answer = func(context.Context) (string, error) {
			if slices.Contains(r.events.all(), "sent codex") {
				return "", outOfQuota("codex")
			}
			return "", outOfQuota("claude")
		}
		_, err := call(background("digest.channel"), Wrap(r.cfg, r.leaves(bare), r.d))
		require.ErrorIs(t, err, providerrouting.ErrDeferred)
		assert.True(t, digest.ProviderDeferred(err))
		assert.Nil(t, AsWait(err))
		assert.Len(t, r.entries, 2)
	})
}

// While sending is open the planners are answered as for a cloud call.
func TestSend_Planning(t *testing.T) {
	r := newSendRig(t)
	ctx := background("digest.channel")
	cloud := newRoutedCloud(true)
	routed := Wrap(r.cfg, cloud, r.d)
	plan := func(ctx context.Context) (planned, local bool) {
		next, local := digest.PlanCall(ctx, routed)
		assert.Equal(t, local, digest.StaysLocal(ctx, routed))
		return digest.CloudPlanned(next), local
	}

	planned, local := plan(ctx)
	assert.True(t, planned)
	assert.False(t, local)
	assert.ErrorIs(t, digest.Preflight(ctx, routed), cloud.wait, "the quota of the cloud counts")

	planned, local = plan(WithShortened(ctx))
	assert.False(t, planned)
	assert.True(t, local, "a shortened text is the local model's")

	planned, local = plan(background("digest.daily"))
	assert.False(t, planned, "nothing raw: an ordinary cloud call")
	assert.False(t, local)

	r.noRow = true
	planned, local = plan(ctx)
	assert.False(t, planned)
	assert.True(t, local)
	assert.NoError(t, digest.Preflight(ctx, routed))

	r.readErr = errors.New("damaged")
	planned, local = plan(ctx)
	assert.False(t, planned)
	assert.False(t, local)
}

// With Wait nobody looks at the host or the row.
func TestSend_WaitAsksNothingNew(t *testing.T) {
	r := newSendRig(t)
	r.setting.LocalOnly.WhenUnavailable = ""
	r.d.HostWaits = func() bool { t.Error("the host is asked"); return false }
	r.d.Outage = func(context.Context) (Outage, bool, error) { t.Error("the row is read"); return Outage{}, false, nil }
	_, err := call(background("digest.channel"), r.wrap())
	r.requireWaits(t, err, ModelMissing)
	assert.True(t, digest.StaysLocal(background("digest.channel"), r.wrap()))
}

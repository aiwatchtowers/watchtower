package localonly

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

var outageStart = time.Date(2026, 3, 1, 14, 20, 0, 0, time.UTC)

// sendingSettings is a setting that allows sending, as Deps.Settings reads it.
func sendingSettings() config.AIConfig {
	return config.AIConfig{
		Provider: "claude", OllamaURL: "http://localhost:11434",
		LocalOnly: config.LocalOnlyConfig{Enabled: true, Sources: []string{config.LocalOnlySlack},
			Model: "local-model", WhenUnavailable: config.LocalOnlyCloud},
		InFile: &config.AIConfig{Provider: "claude"},
	}
}

// watchRig is an OutageWatch with a fake clock, server and row. The model is
// missing until a test changes that.
type watchRig struct {
	t       *testing.T
	w       *OutageWatch
	now     time.Time
	ai      config.AIConfig
	readErr error
	state   localserver.State
	check   stateCheck // replaces state when set
	asked   int
	row     *Outage
	extErr  error
	saveErr error
	clrErr  error
	logs    recorder
}

func newWatchRig(t *testing.T) *watchRig {
	t.Helper()
	policytest.Set(t, nil)
	r := &watchRig{t: t, now: outageStart, ai: sendingSettings(), state: localserver.State{Reachable: true}}
	r.w = r.watch()
	return r
}

func (r *watchRig) watch() *OutageWatch {
	return &OutageWatch{
		Settings: func() (config.AIConfig, error) { return r.ai, r.readErr },
		Allowed:  SendingAllowed,
		Check: func(ctx context.Context, url, model string) (localserver.State, error) {
			r.asked++
			if r.check != nil {
				return r.check(ctx, url, model)
			}
			return r.state, nil
		},
		Save: func(o Outage) error {
			if r.saveErr == nil {
				r.row = &o
			}
			return r.saveErr
		},
		Extend: func(o Outage, seen time.Time) (bool, error) {
			if r.extErr != nil || r.row == nil || *r.row != o {
				return false, r.extErr
			}
			o.Seen = seen
			r.row = &o
			return true, nil
		},
		Clear: func(context.Context) error {
			if r.clrErr == nil {
				r.row = nil
			}
			return r.clrErr
		},
		Now: func() time.Time { return r.now },
		Logf: func(format string, args ...any) {
			r.logs.add(format)
			r.t.Logf(format, args...)
		},
	}
}

// looks is n looks, one a minute, the first one now.
func (r *watchRig) looks(n int) {
	for i := range n {
		if i > 0 {
			r.now = r.now.Add(time.Minute)
		}
		r.w.Look(context.Background())
	}
}

// open is the answer to a reader with the same settings.
func (r *watchRig) open() bool {
	return r.row != nil && r.row.Open(r.now, r.ai.OllamaURL, r.ai.LocalOnly.Model)
}

// at29 has counted 29 minutes.
func (r *watchRig) at29() {
	r.looks(30)
	require.NotNil(r.t, r.row)
	require.Equal(r.t, outageStart, r.row.Since)
	require.Equal(r.t, outageStart.Add(29*time.Minute), r.now)
	require.False(r.t, r.open())
}

// startsAnew looks for 30 more minutes from now on and wants sending to open
// at the end of them and not before.
func (r *watchRig) startsAnew() {
	r.t.Helper()
	from := r.now
	for r.now.Before(from.Add(30 * time.Minute)) {
		r.w.Look(context.Background())
		require.False(r.t, r.open(), "open %s after the count began anew", r.now.Sub(from))
		r.now = r.now.Add(time.Minute)
	}
	r.w.Look(context.Background())
	assert.True(r.t, r.open())
}

func TestOutage_OpensAfter30Minutes(t *testing.T) {
	since := outageStart
	at := since.Add(30 * time.Minute)
	assert.Equal(t, at, Outage{Since: since, Seen: since}.OpensAt())
	const server, model = "http://localhost:11434", "local-model"
	for name, tc := range map[string]struct {
		since, seen, now time.Time
		open             bool
	}{
		"29:59":                         {since, at.Add(-time.Second), at.Add(-time.Second), false},
		"30:00":                         {since, at, at, true},
		"seen 2:00 ago":                 {since, at, at.Add(2 * time.Minute), true},
		"seen 2:01 ago":                 {since, at, at.Add(2*time.Minute + time.Second), false},
		"seen in the future":            {since, at.Add(time.Second), at, false},
		"since in the future":           {at.Add(time.Hour), at, at, false},
		"no times":                      {time.Time{}, time.Time{}, at, false},
		"another time zone, same times": {since, at, at.In(time.FixedZone("x", 5*3600)), true},
	} {
		o := Outage{Since: tc.since, Seen: tc.seen, Server: server, Model: model}
		assert.Equal(t, tc.open, o.Open(tc.now, server, model), name)
	}
}

// The status names the time from which data may go before that time comes.
func TestOutage_GoesOnBeforeItOpens(t *testing.T) {
	const server, model = "http://localhost:11434", "local-model"
	o := Outage{Since: outageStart, Seen: outageStart, Server: server, Model: model}
	assert.True(t, o.GoesOn(outageStart, server, model))
	assert.False(t, o.Open(outageStart, server, model))
	assert.True(t, o.GoesOn(outageStart.Add(2*time.Minute), server, model))
	assert.False(t, o.GoesOn(outageStart.Add(2*time.Minute+time.Second), server, model), "nobody looked since")
	assert.False(t, o.GoesOn(outageStart, "http://localhost:1", model))
	assert.False(t, o.GoesOn(outageStart, server, "other"))
	assert.False(t, Outage{}.GoesOn(outageStart, server, model), "no outage")
}

func TestOutage_OpensOnlyForItsServerAndModel(t *testing.T) {
	at := outageStart.Add(30 * time.Minute)
	for name, tc := range map[string]struct {
		counted, model string // what the daemon looked for
		asked, asks    string // what the reader's settings name
		open           bool
	}{
		"the same":            {"http://localhost:11434", "a", "http://localhost:11434", "a", true},
		"written differently": {"http://localhost:11434", "a", "HTTP://LocalHost:11434/", "a", true},
		"with a password":     {"http://u:secret@localhost:1", "a", "http://localhost:1", "a", true},
		"another port":        {"http://localhost:11434", "a", "http://localhost:11435", "a", false},
		"another name":        {"http://localhost:11434", "a", "http://127.0.0.1:11434", "a", false},
		"another path":        {"http://localhost:11434", "a", "http://localhost:11434/v1", "a", false},
		"another model":       {"http://localhost:11434", "a", "http://localhost:11434", "b", false},
		"in another case":     {"http://localhost:11434", "acme:30b", "http://localhost:11434", "Acme:30B", true},
		"the default asked":   {"http://localhost:11434", "a", "", "a", true},
		"the default counted": {"", "a", "http://localhost:11434", "a", true},
		"not the default":     {"http://localhost:1", "a", "", "a", false},
		"no model asked":      {"http://localhost:11434", "a", "http://localhost:11434", "", false},
		"no model at all":     {"", "", "", "", false},
		"no address":          {"localhost", "a", "localhost", "a", false},
	} {
		o := Outage{Since: outageStart, Seen: at, Server: serverKey(tc.counted), Model: tc.model}
		assert.Equal(t, tc.open, o.Open(at, tc.asked, tc.asks), name)
		assert.NotContains(t, o.Server, "secret", name)
	}
}

func TestWatch_AnAddressNobodyCanMatchIsNotCounted(t *testing.T) {
	r := newWatchRig(t)
	r.ai.OllamaURL = "localhost"
	r.looks(2)
	assert.Nil(t, r.row)
}

func TestWatch_AnEmptyAddressIsTheDefault(t *testing.T) {
	r := newWatchRig(t)
	r.ai.OllamaURL = ""
	r.startsAnew()
}

// A write that hangs holds up neither the daemon's start, which resets twice,
// nor its stop.
func TestWatch_ResetHasALimit(t *testing.T) {
	r := newWatchRig(t)
	synctest.Test(t, func(t *testing.T) {
		r.w.Clear = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		began := time.Now()
		r.w.Reset()
		r.w.Reset()
		assert.Equal(t, 5*time.Second, time.Since(began))
		assert.Len(t, r.logs.all(), 1)
	})
}

func TestWatch_CountsAndOpens(t *testing.T) {
	r := newWatchRig(t)
	r.at29()
	r.now = r.now.Add(time.Minute)
	r.w.Look(context.Background())
	assert.True(t, r.open())
	assert.Equal(t, Outage{Since: outageStart, Seen: r.now, Server: "http://localhost:11434", Model: "local-model"}, *r.row)
	assert.Empty(t, r.logs.all())
}

// The same model written in another case goes on being missing.
func TestWatch_AnotherCaseOfTheNameGoesOnCounting(t *testing.T) {
	r := newWatchRig(t)
	r.at29()
	r.ai.LocalOnly.Model = "Local-Model"
	r.now = r.now.Add(time.Minute)
	r.w.Look(context.Background())
	assert.True(t, r.open())
}

// The row holds whole seconds: cutting since would open sending early.
func TestWatch_PartOfASecondNeverOpensEarly(t *testing.T) {
	r := newWatchRig(t)
	r.now = outageStart.Add(900 * time.Millisecond)
	r.looks(1)
	assert.Equal(t, outageStart.Add(time.Second), r.row.Since)
	assert.Equal(t, outageStart, r.row.Seen)
	r.looks(2)
	assert.Equal(t, outageStart.Add(time.Second), r.row.Since, "the count goes on")
}

func TestWatch_RestartsTheCount(t *testing.T) {
	for name, between := range map[string]func(r *watchRig){
		"sleep":         func(r *watchRig) { r.now = r.now.Add(8 * time.Hour) },
		"a short sleep": func(r *watchRig) { r.now = r.now.Add(2*time.Minute + time.Second) },
		"dark wake": func(r *watchRig) {
			for range 12 {
				r.now = r.now.Add(15 * time.Minute)
				r.w.Look(context.Background())
				require.False(r.t, r.open())
			}
			r.now = r.now.Add(15 * time.Minute)
		},
		"login": func(r *watchRig) { // a new daemon at once, and the old row stays
			r.clrErr = errors.New("locked")
			r.w = r.watch()
			r.w.Reset()
			require.NotNil(r.t, r.row)
			r.clrErr = nil
			r.now = r.now.Add(time.Minute)
		},
		"clock forward": func(r *watchRig) { r.now = r.now.Add(time.Hour) },
		"clock back":    func(r *watchRig) { r.now = r.now.Add(-time.Hour) },
		"sleep during a look": func(r *watchRig) {
			r.now = r.now.Add(time.Minute)
			r.check = func(context.Context, string, string) (localserver.State, error) {
				r.now, r.check = r.now.Add(8*time.Hour), nil
				return r.state, nil
			}
			r.w.Look(context.Background())
			require.False(r.t, r.open())
		},
		"one good look": func(r *watchRig) {
			r.state = localserver.State{Reachable: true, Installed: true, OnThisMac: true}
			r.now = r.now.Add(time.Minute)
			r.w.Look(context.Background())
			require.Nil(r.t, r.row)
			r.state = localserver.State{Reachable: true}
			r.now = r.now.Add(time.Minute)
		},
		"a good look whose row stays": func(r *watchRig) {
			r.state, r.clrErr = localserver.State{Reachable: true, Installed: true, OnThisMac: true}, errors.New("locked")
			r.now = r.now.Add(time.Minute)
			r.w.Look(context.Background())
			require.NotNil(r.t, r.row)
			r.state, r.clrErr = localserver.State{Reachable: true}, nil
			r.now = r.now.Add(time.Minute)
		},
		"a row nobody here wrote": func(r *watchRig) {
			r.row = &Outage{Since: r.now.Add(-time.Hour), Seen: r.now, Server: r.row.Server, Model: r.row.Model}
			r.now = r.now.Add(time.Minute)
		},
		"the row was deleted": func(r *watchRig) { // `ai local set`
			r.row = nil
			r.now = r.now.Add(time.Minute)
		},
		"another model": func(r *watchRig) {
			r.ai.LocalOnly.Model = "other-model"
			r.now = r.now.Add(time.Minute)
		},
		"another address": func(r *watchRig) {
			r.ai.OllamaURL = "http://localhost:11435"
			r.now = r.now.Add(time.Minute)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWatchRig(t)
			r.at29()
			between(r)
			r.startsAnew()
		})
	}
}

func TestWatch_OnlyMissingCounts(t *testing.T) {
	broken := httptest.NewServer(http.NotFoundHandler())
	defer broken.Close()
	stopped := stoppedServer()
	fails := func(err error) stateCheck {
		return func(context.Context, string, string) (localserver.State, error) { return localserver.State{}, err }
	}
	state := func(st localserver.State) stateCheck {
		return func(context.Context, string, string) (localserver.State, error) { return st, nil }
	}
	late := func(ctx context.Context, _, model string) (localserver.State, error) {
		ctx, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
		defer cancel()
		return localserver.Registered().CheckOnThisMac(ctx, stopped, model)
	}
	for name, tc := range map[string]struct {
		check  stateCheck
		answer localserver.Answer
		counts bool
	}{
		"refused":   {realCheck(stopped), localserver.AnswerRefused, true},
		"no model":  {state(localserver.State{Reachable: true}), localserver.AnswerNoModel, true},
		"ready":     {state(localserver.State{Reachable: true, Installed: true, OnThisMac: true}), localserver.AnswerReady, false},
		"late":      {late, localserver.AnswerLate, false},
		"invalid":   {realCheck(broken.URL), localserver.AnswerInvalid, false},
		"elsewhere": {state(localserver.State{Reachable: true, Installed: true}), localserver.AnswerElsewhere, false},
		"unknown":   {fails(errors.New("odd")), localserver.AnswerUnknown, false},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.answer, localserver.AnswerFrom(tc.check(context.Background(), "", "local-model")))
			r := newWatchRig(t)
			r.check = tc.check
			r.looks(1)
			assert.Equal(t, tc.counts, r.row != nil, "a first look")

			r = newWatchRig(t)
			r.at29()
			r.check = tc.check
			r.looks(2)
			assert.Equal(t, tc.counts, r.row != nil, "in the middle of a count")
		})
	}
}

// A server that hangs ends the look, not the daemon's minute.
func TestWatch_ALookHasALimit(t *testing.T) {
	r := newWatchRig(t)
	synctest.Test(t, func(t *testing.T) {
		r.check = func(ctx context.Context, _, _ string) (localserver.State, error) {
			<-ctx.Done()
			return localserver.State{}, ctx.Err()
		}
		began := time.Now()
		r.looks(1)
		assert.Equal(t, 10*time.Second, time.Since(began))
		assert.Nil(t, r.row)
	})
}

func TestWatch_ConditionsEnd(t *testing.T) {
	file := func(provider string) func(*testing.T, *watchRig) {
		return func(_ *testing.T, r *watchRig) { r.ai.InFile = &config.AIConfig{Provider: provider} }
	}
	forbid := func(raw map[string]any) func(*testing.T, *watchRig) {
		return func(t *testing.T, _ *watchRig) { policytest.Set(t, raw) }
	}
	for name, end := range map[string]func(*testing.T, *watchRig){
		"switch off":             func(_ *testing.T, r *watchRig) { r.ai.LocalOnly.Enabled = false },
		"nothing ticked":         func(_ *testing.T, r *watchRig) { r.ai.LocalOnly.Sources = nil },
		"wait":                   func(_ *testing.T, r *watchRig) { r.ai.LocalOnly.WhenUnavailable = config.LocalOnlyWait },
		"provider Ollama":        file("ollama"),
		"environment's provider": func(_ *testing.T, r *watchRig) { r.ai.Provider = "ollama" },
		"key forbids":            forbid(map[string]any{policy.KeyAllowCloudWhenLocalUnavailable: false}),
		"local AI forbidden":     forbid(map[string]any{policy.KeyAllowedAIProviders: []any{"claude"}}),
		"Claude forbidden":       forbid(map[string]any{policy.KeyAllowedAIProviders: []any{"ollama"}}),
		"settings unread":        func(_ *testing.T, r *watchRig) { r.readErr = errors.New("damaged") },
		"always-on host":         func(_ *testing.T, r *watchRig) { r.w.Allowed = func(config.AIConfig) bool { return false } },
	} {
		t.Run(name, func(t *testing.T) {
			r := newWatchRig(t)
			r.at29()
			asked := r.asked
			r.now = r.now.Add(time.Minute)
			end(t, r)
			r.w.Look(context.Background())
			assert.Nil(t, r.row)
			assert.Equal(t, asked, r.asked, "the server was asked")

			policytest.Set(t, nil)
			r.ai, r.readErr, r.w.Allowed = sendingSettings(), nil, SendingAllowed
			r.now = r.now.Add(time.Minute)
			r.startsAnew()
		})
	}
}

func TestSendingAllowed_Provider(t *testing.T) {
	policytest.Set(t, nil)
	reserve := func(id string, on bool) config.AIFallbackConfig {
		return config.AIFallbackConfig{Provider: id, Enabled: on}
	}
	for name, tc := range map[string]struct {
		provider string
		fallback config.AIFallbackConfig
		allowed  bool
	}{
		"the default":               {"", config.AIFallbackConfig{}, true},
		"Claude":                    {"claude", config.AIFallbackConfig{}, true},
		"Codex":                     {"codex", config.AIFallbackConfig{}, true},
		"Claude, reserve Codex":     {"claude", reserve("codex", true), true},
		"Claude, reserve Codex off": {"claude", reserve("codex", false), true},
		"Codex, reserve Claude":     {"codex", reserve("claude", true), true},
		"Codex, reserve Claude off": {"codex", reserve("claude", false), true},
		"Ollama":                    {"ollama", config.AIFallbackConfig{}, false},
		"Ollama, reserve off":       {"ollama", reserve("claude", false), false},
		"unreadable: Ollama and on": {"ollama", reserve("claude", true), false},
		"unknown":                   {"gemini", config.AIFallbackConfig{}, false},
	} {
		good, routing := sendingSettings(), config.AIConfig{Provider: tc.provider, Fallback: tc.fallback}
		both := good
		both.Provider, both.Fallback, both.InFile = tc.provider, tc.fallback, &routing
		assert.Equal(t, tc.allowed, SendingAllowed(both), name)

		file := good
		file.InFile = &routing
		assert.Equal(t, tc.allowed, SendingAllowed(file), "%s, only in the file", name)

		env := good
		env.Provider, env.Fallback = tc.provider, tc.fallback
		assert.Equal(t, tc.allowed, SendingAllowed(env), "%s, only in the environment", name)
	}

	unread := sendingSettings()
	unread.InFile = nil
	assert.False(t, SendingAllowed(unread), "nobody read what the file names")
	noModel := sendingSettings()
	noModel.LocalOnly.Model = " "
	assert.False(t, SendingAllowed(noModel), "a look without a model reads as missing")
}

func TestSendingAllowed_ProvidersForbidden(t *testing.T) {
	for name, tc := range map[string]struct {
		allowed    []any
		on         bool // the reserve
		wantSender bool
	}{
		"main only, reserve on":     {[]any{"ollama", "codex"}, true, false},
		"main only, reserve off":    {[]any{"ollama", "codex"}, false, false},
		"reserve only, reserve on":  {[]any{"ollama", "claude"}, true, true},
		"reserve only, reserve off": {[]any{"ollama", "claude"}, false, true},
		"both, reserve on":          {[]any{"ollama"}, true, false},
		"both, reserve off":         {[]any{"ollama"}, false, false},
	} {
		policytest.Set(t, map[string]any{policy.KeyAllowedAIProviders: tc.allowed})
		ai := sendingSettings()
		ai.Fallback = config.AIFallbackConfig{Provider: "codex", Enabled: tc.on}
		ai.InFile.Fallback = ai.Fallback
		assert.Equal(t, tc.wantSender, SendingAllowed(ai), name)
	}
}

func TestWatch_DaemonStartClears(t *testing.T) {
	r := newWatchRig(t)
	r.row = &Outage{Since: outageStart.Add(-time.Hour), Seen: outageStart, Server: "http://localhost:11434", Model: "local-model"}
	require.True(t, r.open())
	r.w.Reset()
	assert.Nil(t, r.row)
	r.startsAnew()
}

func TestWatch_ALookCutOffByTheShutdownWritesNothing(t *testing.T) {
	r := newWatchRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	r.check = func(context.Context, string, string) (localserver.State, error) {
		cancel()
		return localserver.State{Reachable: true}, nil
	}
	r.w.Run(ctx)
	assert.Equal(t, 1, r.asked)
	assert.Nil(t, r.row)
}

func TestWatch_RunLooksOnceAMinute(t *testing.T) {
	r := newWatchRig(t)
	writes := 0
	synctest.Test(t, func(t *testing.T) {
		r.w.Now = time.Now
		var mu sync.Mutex // this goroutine reads between two looks
		save, extend := r.w.Save, r.w.Extend
		r.w.Save = func(o Outage) error {
			mu.Lock()
			defer mu.Unlock()
			writes++
			return save(o)
		}
		r.w.Extend = func(o Outage, seen time.Time) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			writes++
			return extend(o, seen)
		}
		after := func(d time.Duration) (Outage, int) {
			time.Sleep(d)
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			return *r.row, writes
		}
		began := time.Now()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); r.w.Run(ctx) }()
		row, n := after(30*time.Minute - time.Second)
		assert.Equal(t, 30, n)
		assert.False(t, row.Open(time.Now(), r.ai.OllamaURL, r.ai.LocalOnly.Model))
		row, n = after(time.Second)
		assert.Equal(t, 31, n)
		assert.True(t, row.Since.Equal(began))
		assert.True(t, row.Open(time.Now(), r.ai.OllamaURL, r.ai.LocalOnly.Model))
		cancel()
		<-done
	})
}

func TestWatch_RowCannotBeWritten(t *testing.T) {
	locked := errors.New("database is locked")
	t.Run("never", func(t *testing.T) {
		r := newWatchRig(t)
		r.saveErr = locked
		r.looks(40)
		assert.Nil(t, r.row)
		assert.Len(t, r.logs.all(), 1, "the same trouble is logged once")
	})
	t.Run("from minute 29 on", func(t *testing.T) {
		r := newWatchRig(t)
		r.at29()
		r.saveErr, r.extErr = locked, locked
		for range 40 {
			r.now = r.now.Add(time.Minute)
			r.w.Look(context.Background())
		}
		assert.False(t, r.open(), "the row grew old")
		r.saveErr, r.extErr = nil, nil
		r.now = r.now.Add(time.Minute)
		r.startsAnew()
	})
	t.Run("not cleared", func(t *testing.T) {
		r := newWatchRig(t)
		r.looks(31)
		require.True(t, r.open())
		r.state, r.clrErr = localserver.State{Reachable: true, Installed: true, OnThisMac: true}, locked
		for range 3 {
			r.now = r.now.Add(time.Minute)
			r.w.Look(context.Background())
		}
		assert.False(t, r.open(), "the row grew old")
		assert.Len(t, r.logs.all(), 1)
	})
}

package localonly

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/llmusage"
	"watchtower/internal/providers"
)

func requireItem(t *testing.T, err error, want ItemKind) {
	t.Helper()
	var item *ItemError
	require.ErrorAs(t, err, &item)
	assert.Equal(t, want, item.Kind)
	assert.False(t, digest.ProviderDeferred(err))
}

// Text dense in digits and ids has fewer than four bytes per token.
func TestLocal_PromptIsCountedAtThreeBytesPerToken(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.state.ContextTokens = minContextTokens
	room := (minContextTokens - replyTokens) * 3
	g := r.wrap()

	_, _, _, err := g.Generate(background("digest.channel"), "", strings.Repeat("7", room), "")
	require.NoError(t, err, "a prompt that just fits is sent")
	_, _, _, err = g.Generate(background("digest.channel"), "7", strings.Repeat("7", room), "")
	requireItem(t, err, TooLong)
	assert.True(t, NotSent(err))
	assert.Len(t, r.local.tags(), 1)
}

// The refusal of one prompt tells whether another would fit.
func TestLocal_RefusalKnowsTheLimit(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.state.ContextTokens = minContextTokens
	room := (minContextTokens - replyTokens) * 3
	_, _, _, err := r.wrap().Generate(background("digest.channel"), "", strings.Repeat("7", 2*room), "")
	requireItem(t, err, TooLong)
	assert.False(t, OverLimit(err, "", strings.Repeat("7", room)))
	assert.True(t, OverLimit(err, "7", strings.Repeat("7", room)))
	assert.False(t, OverLimit(&ItemError{Kind: TooLong}, "", strings.Repeat("7", 2*room)), "the limit is not known")
	assert.False(t, OverLimit(nil, "", ""))
}

// meteredGen reports input prompt tokens.
type meteredGen struct {
	input int64
	err   error
	calls int
}

func (g *meteredGen) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	g.calls++
	usage := &digest.Usage{Tokens: llmusage.Tokens{Input: g.input, Output: 5}}
	if g.err != nil {
		return "", usage, "", g.err
	}
	return localReply, usage, "", nil
}

// A server cuts a prompt that does not fit without a word; its own count at
// the edge of the room shows it.
func TestLocal_PromptCountAtTheLimitIsTooLong(t *testing.T) {
	edge := int64(minContextTokens - replyTokens)
	for _, tc := range []struct {
		name  string
		input int64
		err   error
		long  bool
	}{
		{"under", edge - 1, nil, false},
		{"at the edge, a good reply", edge, nil, true},
		{"over, a cut reply", edge + 1, invalid(localserver.ErrCutReply), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			r.state.ContextTokens = minContextTokens
			gen := &meteredGen{input: tc.input, err: tc.err}
			r.d.NewLocal = func(string, string) digest.Generator { return gen }
			text, usage, _, err := r.wrap().Generate(background("digest.channel"), "", "user", "")
			assert.Equal(t, 1, gen.calls, "asking again cannot help")
			require.NotNil(t, usage)
			assert.Equal(t, tc.input, usage.Input)
			if !tc.long {
				require.NoError(t, err)
				return
			}
			requireItem(t, err, TooLong)
			assert.Empty(t, text)
			assert.False(t, NotSent(err))
		})
	}
}

// The first try fails near the end of the ten minutes and the check call uses
// up the rest: the server answered it, so the item is to blame.
func TestLocal_SecondTryOutOfTimeIsTheItems(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.d.CheckOnThisMac = func(ctx context.Context, _, _ string) (localserver.State, error) {
		if err := ctx.Err(); err != nil {
			return localserver.State{}, err
		}
		return r.state, nil
	}
	r.local.on = func(_ context.Context, n int, _ string) (string, error) {
		if n == 1 {
			time.Sleep(callLimit - 30*time.Second)
			return "", providers.OllamaFailure(500, "runner stopped", errors.New("HTTP 500"))
		}
		time.Sleep(40 * time.Second)
		return "OK", nil
	}
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		_, err := call(background("digest.channel"), g)
		requireItem(t, err, TimedOut)
		assert.Equal(t, []string{"digest.channel", "probe"}, r.local.tags())
	})
}

func TestLocal_BatteryIsReadAgainAfterTheWaitForTheLock(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	start := time.Time{}
	r.d.OnBattery = func() (bool, error) { return time.Since(start) > 10*time.Minute, nil }
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		start = time.Now()
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		time.AfterFunc(20*time.Minute, unlock)
		_, err = call(background("digest.channel"), g)
		requireWaiting(t, r, err, OnBattery)
		assert.Empty(t, r.local.tags())
		held, err := fsutil.ProbeLockFile(r.lockPath(lockFile))
		require.NoError(t, err)
		assert.False(t, held)
	})
}

// The model that others unloaded meanwhile can take minutes to load again, and
// the Mac can be unplugged in these too.
func TestLocal_BatteryIsReadAgainAfterTheSecondLoad(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	var start time.Time
	checks := 0
	r.d.OnBattery = func() (bool, error) { return time.Since(start) > 6*time.Minute, nil }
	check := r.d.CheckLocal
	r.d.CheckLocal = func(ctx context.Context, url, model string) (localserver.State, error) {
		if checks++; checks == 2 {
			time.Sleep(2 * time.Minute)
		}
		return check(ctx, url, model)
	}
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		start = time.Now()
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		time.AfterFunc(5*time.Minute, unlock)
		_, err = call(background("digest.channel"), g)
		requireWaiting(t, r, err, OnBattery)
		assert.Equal(t, 2, checks, "unplugged during the second load")
		assert.Empty(t, r.local.tags())
		held, err := fsutil.ProbeLockFile(r.lockPath(lockFile))
		require.NoError(t, err)
		assert.False(t, held)
	})
}

func TestLocal_BatteryIsReadAgainBeforeTheSecondTry(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	unplugged := false
	r.d.OnBattery = func() (bool, error) { return unplugged, nil }
	r.local.on = func(context.Context, int, string) (string, error) {
		unplugged = true
		return "sorry", nil
	}
	_, err := call(background("digest.channel"), r.wrap())
	requireWaiting(t, r, err, OnBattery)
	assert.Equal(t, []string{"digest.channel"}, r.local.tags(), "one bad reply, no second request")
	held, err := fsutil.ProbeLockFile(r.lockPath(lockFile))
	require.NoError(t, err)
	assert.False(t, held)
}

// The wait for the model has no limit, so what was found out before it may be
// stale: a server restarted with a smaller context would cut the prompt without
// a word.
func TestLocal_WhatChangedDuringTheWaitForTheLockCounts(t *testing.T) {
	prompt := strings.Repeat("7", 3*(minContextTokens-replyTokens)+3) // too long for the smallest context only
	here := localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}
	with := func(contextTokens int) localserver.State {
		st := here
		st.ContextTokens = contextTokens
		return st
	}
	for name, tc := range map[string]struct {
		state  localserver.State // from the fifth minute on
		policy error
		check  func(t *testing.T, err error)
	}{
		"the same server":     {here, nil, func(t *testing.T, err error) { require.NoError(t, err) }},
		"a smaller context":   {with(minContextTokens), nil, func(t *testing.T, err error) { requireItem(t, err, TooLong) }},
		"too small a context": {with(4096), nil, func(t *testing.T, err error) { requireWaitReason(t, err, ContextTooSmall) }},
		"a cloud model under the name": {localserver.State{Reachable: true, Installed: true}, nil,
			func(t *testing.T, err error) { requireWaitReason(t, err, NotThisMac) }},
		"the organization's policy": {here, errors.New("not allowed"), func(t *testing.T, err error) { requireWaitReason(t, err, Policy) }},
	} {
		for who, ctx := range map[string]context.Context{"background": background("digest.channel"), "button": button("digest.channel")} {
			t.Run(name+", "+who, func(t *testing.T) {
				r := newRig(t, config.LocalOnlySlack)
				var start time.Time
				changed := func() bool { return time.Since(start) >= 5*time.Minute }
				r.d.CheckLocal = func(context.Context, string, string) (localserver.State, error) {
					if changed() {
						return tc.state, nil
					}
					return here, nil
				}
				r.d.Allowed = func() error {
					if changed() {
						return tc.policy
					}
					return nil
				}
				g := r.wrap()
				synctest.Test(t, func(t *testing.T) {
					start = time.Now()
					unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
					require.NoError(t, err)
					time.AfterFunc(5*time.Minute, unlock)
					_, _, _, err = g.Generate(ctx, "", prompt, "")
					tc.check(t, err)
					if err != nil {
						assert.Empty(t, r.local.tags(), "the prompt is not sent")
						assert.True(t, NotSent(err))
					}
				})
			})
		}
	}
}

// The server that went away while it loaded the model is no model that cannot be
// loaded.
func TestLocal_ServerGoneDuringTheLoadIsTheServersTrouble(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.d.CheckLocal = func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Installed: true, OnThisMac: true}, errors.New("connection reset")
	}
	_, err := call(background("digest.channel"), r.wrap())
	requireWaiting(t, r, err, ServerDown)
}

// The server has the model and works on it until the load's own time is over.
func TestLocal_ALoadThatTakesTooLongIsAModelThatDoesNotLoad(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.d.CheckLocal = func(ctx context.Context, _, _ string) (localserver.State, error) {
		<-ctx.Done()
		return localserver.State{Installed: true, OnThisMac: true}, ctx.Err()
	}
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		_, err := call(background("digest.channel"), g)
		requireWaiting(t, r, err, ModelNotLoaded)

		ctx, cancel := context.WithCancel(background("digest.channel"))
		time.AfterFunc(time.Minute, cancel)
		_, err = call(ctx, g)
		require.ErrorIs(t, err, context.Canceled, "the caller stopped it, not the model")
	})

	r.d.CheckLocal = func(ctx context.Context, _, _ string) (localserver.State, error) {
		<-ctx.Done()
		return localserver.State{}, ctx.Err()
	}
	g = r.wrap()
	synctest.Test(t, func(t *testing.T) {
		_, err := call(background("digest.channel"), g)
		requireWaiting(t, r, err, ServerDown)
	})
}

// A lock file that is there and cannot be opened, for a button, for background
// work and for work that does not queue.
func TestLocal_UnopenableLockFileIsNotBusy(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"button": button("digest.channel"), "background": background("digest.channel"),
		"without a queue": WithoutQueue(background("digest.channel")),
	} {
		for _, file := range []string{lockFile, ownerLockFile} {
			t.Run(name+", "+file, func(t *testing.T) {
				r := newRig(t, config.LocalOnlySlack)
				require.NoError(t, os.Symlink(file, r.lockPath(file))) // a loop
				_, err := call(ctx, r.wrap())
				requireWaiting(t, r, err, LockFileTrouble)
				assert.Empty(t, r.local.tags())
			})
		}
	}
}

func TestNotSent(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.d.OnBattery = func() (bool, error) { return true, nil }
	_, err := call(background("digest.channel"), r.wrap())
	assert.True(t, NotSent(err))

	r = newRig(t, config.LocalOnlySlack)
	r.local.on = func(context.Context, int, string) (string, error) {
		return "", providers.OllamaFailure(503, "", errors.New("HTTP 503"))
	}
	_, err = call(background("digest.channel"), r.wrap())
	requireWaiting(t, r, err, ServerInvalid)
	assert.False(t, NotSent(err), "the model had the prompt")

	assert.False(t, NotSent(errors.New("a cloud failure")))
	assert.False(t, NotSent(nil))
}

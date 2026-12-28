package localonly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/powerstate"
	"watchtower/internal/providers"
)

func TestReason_EveryOneHasItsText(t *testing.T) {
	for reason, want := range map[Reason]string{
		ServerDown:      "Local server isn't running",
		ModelMissing:    "Model isn't installed",
		NotThisMac:      "Server or model isn't on this Mac",
		ContextTooSmall: "Local model's context is too small",
		OnBattery:       "Waiting for power",
		Policy:          "Local AI is turned off by your organization",
		Busy:            "The local model is busy",
		ImageHeld:       "The local model takes no images",
		SettingsUnread:  "Watchtower's settings can't be read",
		ServerSlow:      "Local server is slow to answer",
		ServerInvalid:   "Local server gives no valid answer",
		ModelBack:       "The local model is back. Try again.",
		ModelNotLoaded:  "The local model couldn't be loaded",
		LockFileTrouble: "Watchtower can't open the local model's lock file",
	} {
		assert.Equal(t, want, reason.Text())
		assert.EqualError(t, &Waiting{Reason: reason}, want)
	}
	assert.Len(t, reasonTexts, 14)
}

// The send check is asked before each prompt that leaves, after the wait for
// the model.
func TestGuard_AsksTheSendCheckRightBeforeEachSend(t *testing.T) {
	closed := errors.New("closed")
	t.Run("local", func(t *testing.T) {
		r := newRig(t, config.LocalOnlyMeetings)
		r.local.reply = "not json" // asked a second time
		asked := 0
		ctx := digest.WithSendCheck(button("meeting.recap"), func() error {
			held, err := fsutil.ProbeLockFile(r.lockPath(lockFile))
			require.NoError(t, err)
			assert.True(t, held)
			if asked++; asked == 2 {
				return closed
			}
			return nil
		})
		_, err := call(ctx, r.wrap())
		require.ErrorIs(t, err, closed)
		assert.False(t, IsItemError(err))
		assert.Len(t, r.local.tags(), 1)
	})
	t.Run("cloud", func(t *testing.T) {
		r := newRig(t)
		_, err := call(digest.WithSendCheck(button("meeting.recap"), func() error { return closed }), r.wrap())
		require.ErrorIs(t, err, closed)
		assert.Empty(t, r.cloud.tags())
	})
}

// requireWaiting asserts a deferral for want and that nothing raw left.
func requireWaiting(t *testing.T, r *rig, err error, want Reason) {
	t.Helper()
	var w *Waiting
	require.ErrorAs(t, err, &w)
	assert.Equal(t, want, w.Reason)
	assert.True(t, digest.ProviderDeferred(err))
	assert.True(t, digest.ProviderDeferred(fmt.Errorf("wrapped by a pipeline: %w", err)))
	assert.ErrorIs(t, err, digest.ErrAICall)
	assert.NotErrorIs(t, err, context.DeadlineExceeded)
	assert.False(t, IsItemError(err))
	assert.Empty(t, r.cloud.tags(), "nothing goes to the cloud")
}

func TestLocal_NotReadyWaits(t *testing.T) {
	down := errors.New("connection refused")
	for _, tc := range []struct {
		name string
		set  func(*rig)
		want Reason
	}{
		{"policy", func(r *rig) { r.d.Allowed = func() error { return errors.New("not allowed") } }, Policy},
		{"battery", func(r *rig) { r.d.OnBattery = func() (bool, error) { return true, nil } }, OnBattery},
		{"server down", func(r *rig) {
			r.d.CheckLocal = func(context.Context, string, string) (localserver.State, error) { return localserver.State{}, down }
		}, ServerDown},
		{"model does not load", func(r *rig) {
			r.d.CheckLocal = func(context.Context, string, string) (localserver.State, error) {
				return localserver.State{Reachable: true, Installed: true, OnThisMac: true}, errors.New("out of memory")
			}
		}, ModelNotLoaded},
		{"address elsewhere", func(r *rig) { r.state = localserver.State{} }, NotThisMac},
		{"model missing", func(r *rig) { r.state = localserver.State{Reachable: true} }, ModelMissing},
		{"cloud model", func(r *rig) { r.state = localserver.State{Reachable: true, Installed: true} }, NotThisMac},
		{"context too small", func(r *rig) { r.state.ContextTokens = minContextTokens - 1 }, ContextTooSmall},
		{"context unknown", func(r *rig) { r.state.ContextTokens = 0 }, ContextTooSmall},
		{"moved elsewhere before the call", func(r *rig) {
			r.d.CheckOnThisMac = func(context.Context, string, string) (localserver.State, error) {
				return localserver.State{Reachable: true, Installed: true}, nil
			}
		}, NotThisMac},
		{"gone before the call", func(r *rig) {
			r.d.CheckOnThisMac = func(context.Context, string, string) (localserver.State, error) {
				return localserver.State{OnThisMac: true}, down
			}
		}, ServerDown},
		{"no workspace folder", func(r *rig) { r.t.Setenv("HOME", filepath.Join(r.t.TempDir(), "missing")) }, LockFileTrouble},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			tc.set(r)
			_, err := call(background("digest.channel"), r.wrap())
			requireWaiting(t, r, err, tc.want)
			assert.Empty(t, r.local.tags(), "the prompt is not sent")
		})
	}
}

func TestLocal_Battery(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.d.OnBattery = func() (bool, error) { return true, nil }
	r.setting.LocalOnly.OnBattery = true
	_, err := call(background("digest.channel"), r.wrap())
	assert.NoError(t, err, "the owner allows battery power")

	r = newRig(t, config.LocalOnlySlack)
	r.d.OnBattery = func() (bool, error) { return false, errors.New("no power source") }
	_, err = call(background("digest.channel"), r.wrap())
	assert.NoError(t, err, "no battery information counts as mains power")
}

// The power source is asked before every call; one that cannot be read is worth
// one line, not a line each time.
func TestLocal_UnreadablePowerSourceIsLoggedOnce(t *testing.T) {
	batteryErrLogged.Store(false)
	r := newRig(t, config.LocalOnlySlack)
	r.d.OnBattery = func() (bool, error) { return false, errors.New("no power source") }
	var lines []string
	r.d.Logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	for range 2 {
		_, err := call(background("digest.channel"), r.wrap())
		require.NoError(t, err)
	}
	require.Len(t, lines, 1)
	assert.Contains(t, lines[0], "no power source")
}

// Production leaves Deps.OnBattery out: the guard then asks this Mac's own power
// source.
func TestLocal_AsksTheRealPowerSourceByDefault(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.d.OnBattery = nil
	t.Cleanup(powerstate.SetBatteryReaderForTest(func() (bool, error) { return true, nil }))
	_, err := call(background("digest.channel"), r.wrap())
	requireWaiting(t, r, err, OnBattery)
	assert.Empty(t, r.local.tags())
}

func TestLocal_PausedBackgroundAIIsRefusedAsToday(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.d.Consent = func(context.Context) error { return aiconsent.ErrPaused }
	_, err := call(background("digest.channel"), r.wrap())
	assert.ErrorIs(t, err, aiconsent.ErrPaused)
	assert.Empty(t, r.checks.all())
	assert.Empty(t, r.local.tags())
	assert.Empty(t, r.cloud.tags())
}

func TestLocal_ChecksTheAddressAndModelOfTheMoment(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.setting.OllamaURL, r.setting.LocalOnly.Model = "http://127.0.0.1:9", "other-model"
	var seen []string
	check := func(_ context.Context, url, model string) (localserver.State, error) {
		seen = append(seen, url+" "+model)
		return r.state, nil
	}
	r.d.CheckLocal, r.d.CheckOnThisMac = check, check
	r.d.NewLocal = func(url, model string) digest.Generator {
		seen = append(seen, url+" "+model)
		return r.local
	}
	_, err := call(background("digest.channel"), r.wrap())
	require.NoError(t, err)
	want := "http://127.0.0.1:9 other-model"
	assert.Equal(t, []string{want, want, want}, seen)
}

func TestLocal_EveryTryIsCheckedFirst(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.local.on = func(_ context.Context, n int, _ string) (string, error) {
		r.checks.add("prompt")
		if n == 1 {
			return "{", nil
		}
		return localReply, nil
	}
	_, usage, _, err := r.wrap().Generate(background("digest.channel"), "", "user", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"load", "light", "prompt", "light", "prompt"}, r.checks.all())
	assert.EqualValues(t, 20, usage.Input, "both tries are counted")
}

func invalid(cause error) error {
	return providers.WithFailure("ollama", providers.InvalidOutput, cause)
}

func TestLocal_ItemErrors(t *testing.T) {
	always := func(text string, err error) func(context.Context, int, string) (string, error) {
		return func(_ context.Context, _ int, user string) (string, error) {
			if user != "user" {
				return "OK", nil // the one-word check
			}
			return text, err
		}
	}
	for _, tc := range []struct {
		name  string
		on    func(context.Context, int, string) (string, error)
		want  ItemKind
		tries int
	}{
		{"not JSON", always("sorry", nil), BadReply, 2},
		{"off the schema", always(`{"other":1}`, nil), BadReply, 2},
		{"empty", always("", invalid(errors.New("empty result"))), BadReply, 2},
		{"cut", always("", invalid(localserver.ErrCutReply)), BadReply, 2},
		{"refused by a working server", always("", providers.OllamaFailure(400, "bad request", errors.New("HTTP 400"))), BadReply, 2},
		{"crashes the model", always("", providers.OllamaFailure(500, "runner stopped", errors.New("HTTP 500"))), BadReply, 2},
		{"over the context", always("", providers.OllamaFailure(400, "context length exceeded", errors.New("HTTP 400"))), TooLong, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			r.local.on = tc.on
			_, err := call(background("digest.channel"), r.wrap())
			var item *ItemError
			require.ErrorAs(t, err, &item)
			assert.Equal(t, tc.want, item.Kind)
			assert.True(t, IsItemError(fmt.Errorf("wrapped: %w", err)))
			assert.False(t, digest.ProviderDeferred(err))
			assert.NotErrorIs(t, err, digest.ErrAICall)
			assert.Empty(t, r.cloud.tags())
			tries := 0
			for _, tag := range r.local.tags() {
				if tag == "digest.channel" {
					tries++
				}
			}
			assert.Equal(t, tc.tries, tries)
		})
	}
	assert.False(t, IsItemError(errors.New("a cloud failure")))
}

func TestLocal_ServerTroubleWaits(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want Reason
	}{
		"restart in the middle": {providers.OllamaRequestFailure(fmt.Errorf("ollama request failed: %w", syscall.ECONNRESET)), ServerInvalid},
		"cut answer":            {providers.OllamaRequestFailure(fmt.Errorf("decoding: %w", io.ErrUnexpectedEOF)), ServerInvalid},
		"overloaded":            {providers.OllamaFailure(503, "", errors.New("HTTP 503")), ServerInvalid},
		"model removed":         {providers.OllamaFailure(404, "model not found", errors.New("HTTP 404")), ModelMissing},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			r.local.on = func(context.Context, int, string) (string, error) { return "", tc.err }
			_, err := call(background("digest.channel"), r.wrap())
			requireWaiting(t, r, err, tc.want)
			assert.Equal(t, []string{"digest.channel"}, r.local.tags(), "the server is not asked again: it may be back already")
		})
	}
}

// The failure of the check call after an error decides that the server is down.
func TestLocal_ErrorAndNoAnswerWaits(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.local.on = func(context.Context, int, string) (string, error) {
		return "", providers.OllamaFailure(500, "", errors.New("HTTP 500"))
	}
	_, err := call(background("digest.channel"), r.wrap())
	requireWaiting(t, r, err, ServerInvalid)
	assert.Equal(t, []string{"digest.channel", "probe"}, r.local.tags())
}

func TestLocal_TimeoutAsksWhetherTheServerWorks(t *testing.T) {
	for _, answers := range []bool{true, false} {
		t.Run(fmt.Sprintf("answers=%v", answers), func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			g := r.wrap()
			synctest.Test(t, func(t *testing.T) {
				r.local.on = func(ctx context.Context, n int, user string) (string, error) {
					if n == 2 {
						assert.NotContains(t, user, "user", "the check call holds nothing of the prompt")
						if answers {
							return "OK", nil
						}
					}
					<-ctx.Done()
					return "", ctx.Err()
				}
				start := time.Now()
				_, err := call(background("digest.channel"), g)
				if answers {
					var item *ItemError
					require.ErrorAs(t, err, &item)
					assert.Equal(t, TimedOut, item.Kind)
					assert.False(t, digest.ProviderDeferred(err))
					assert.Equal(t, callLimit, time.Since(start))
				} else {
					requireWaiting(t, r, err, ServerSlow)
					assert.Equal(t, callLimit+answerLimit, time.Since(start))
				}
				assert.Equal(t, []string{"digest.channel", "probe"}, r.local.tags(), "a timeout gets no second try")
			})
		})
	}
}

// slow answers after d, or fails when its context ends.
func slow(d time.Duration) func(context.Context, int, string) (string, error) {
	return func(ctx context.Context, _ int, _ string) (string, error) {
		select {
		case <-time.After(d):
			return localReply, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func TestLocal_CallersDeadlineDoesNotCutTheCall(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.local.on = slow(90 * time.Second)
	g := r.wrap()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(background("digest.channel"), 60*time.Second)
		defer cancel()
		text, err := call(ctx, g)
		require.NoError(t, err)
		assert.Equal(t, localReply, text)
	})
}

func TestLocal_CallersCancelStopsTheCall(t *testing.T) {
	for name, deadline := range map[string]time.Duration{"before its deadline": time.Hour, "after its deadline": time.Second} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			r.local.on = slow(5 * time.Minute)
			g := r.wrap()
			synctest.Test(t, func(t *testing.T) {
				command, shutdown := context.WithCancel(background("digest.channel"))
				defer shutdown()
				ctx, cancel := context.WithTimeout(WithStop(command), deadline)
				defer cancel()
				time.AfterFunc(time.Minute, shutdown)
				start := time.Now()
				_, err := call(ctx, g)
				assert.ErrorIs(t, err, context.Canceled)
				assert.False(t, digest.ProviderDeferred(err), "a cancel is not a wait")
				assert.Equal(t, time.Minute, time.Since(start))
				assert.Len(t, r.local.tags(), 1)
			})
		})
	}
}

func TestLocal_EndedContextStartsNothing(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	ctx, cancel := context.WithCancel(background("digest.channel"))
	cancel()
	_, err := call(ctx, r.wrap())
	assert.ErrorIs(t, err, context.Canceled)
	assert.False(t, digest.ProviderDeferred(err))
	assert.Empty(t, r.checks.all())
}

// A check that fails because the caller cancelled is a cancel, not a server
// that is down.
func TestLocal_CancelDuringACheckIsACancel(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	ctx, cancel := context.WithCancel(background("digest.channel"))
	r.d.CheckLocal = func(ctx context.Context, _, _ string) (localserver.State, error) {
		cancel()
		<-ctx.Done()
		return localserver.State{}, ctx.Err()
	}
	_, err := call(ctx, r.wrap())
	assert.ErrorIs(t, err, context.Canceled)
	assert.False(t, digest.ProviderDeferred(err))
}

func TestLocal_ReplyShape(t *testing.T) {
	own := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"own": {Type: "string"}}, Required: []string{"own"}}
	fixed := map[string]*jsonschema.Schema{"digest.channel": textSchema(), "meeting.recap": textSchema()}
	for _, tc := range []struct {
		tag       string
		withOwn   bool
		reply     string
		schema    *jsonschema.Schema
		reasoning string
	}{
		{"digest.channel", false, localReply, fixed["digest.channel"], "none"},
		{"digest.channel", true, localReply, fixed["digest.channel"], "none"}, // a stray schema changes nothing
		{"meeting.recap", false, localReply, fixed["meeting.recap"], "medium"},
		{"meeting.notes", true, "free text", nil, "medium"},
		{"automation.llm", false, "free text", nil, "none"},
		{"automation.llm", true, "the step checks it", own, "none"},
		{"reactioncmd.command", true, `{"own":"x"}`, own, "none"},
		{"", true, "free text", nil, "none"},
	} {
		t.Run(fmt.Sprintf("%s own=%v", tc.tag, tc.withOwn), func(t *testing.T) {
			r := newRig(t, "slack", "email", "meetings")
			r.d.Schema = func(tag string) *jsonschema.Schema { return fixed[tag] }
			r.local.reply = tc.reply
			ctx := background(tc.tag)
			if tc.withOwn {
				ctx = digest.WithReplySchema(ctx, own)
			}
			got, err := guard{d: r.d}.replyFor(ctx)
			require.NoError(t, err)
			assert.Same(t, tc.schema, got.options.Schema)
			assert.Equal(t, tc.reasoning, got.options.Reasoning)
			text, err := call(ctx, r.wrap())
			require.NoError(t, err)
			assert.Equal(t, tc.reply, text)
		})
	}
}

func TestLocal_NoSchemaNoCall(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.d.Schema = func(string) *jsonschema.Schema { return nil }
	_, err := call(background("reactioncmd.command"), r.wrap())
	require.ErrorContains(t, err, "reactioncmd.command has no reply schema")
	assert.Empty(t, r.local.tags())
	assert.Empty(t, r.cloud.tags())
}

// Without call options a request would lose the proxy bypass, the check of the
// peer, the refusal of redirects and the report of a cut reply, and nothing
// would say so. The real client shows it: with options a cut reply is an error,
// without them it is a good one. Free text, because it has no schema to send.
func TestLocal_FreeTextIsSentWithCallOptions(t *testing.T) {
	var efforts recorder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		var chat struct {
			Reasoning string `json:"reasoning_effort"`
		}
		assert.NoError(t, json.Unmarshal(body, &chat))
		efforts.add(chat.Reasoning)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"half a sen"},"finish_reason":"length"}]}`)
	}))
	defer server.Close()
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")

	r := newRig(t, config.LocalOnlyMeetings)
	r.setting.OllamaURL = server.URL
	r.d.NewLocal = nil // the real client
	_, err := call(background("meeting.notes"), r.wrap())
	var item *ItemError
	require.ErrorAs(t, err, &item)
	assert.Equal(t, BadReply, item.Kind)
	assert.ErrorIs(t, item.Cause, localserver.ErrCutReply)
	assert.Equal(t, []string{"medium", "medium"}, efforts.all())
}

package localonly

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/fsutil"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/providers"
)

type stateCheck = func(context.Context, string, string) (localserver.State, error)

// realCheck asks the server at url with the real check, for errors as
// production has them.
func realCheck(url string) stateCheck {
	return func(ctx context.Context, _, model string) (localserver.State, error) {
		ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		return localserver.Registered().CheckOnThisMac(ctx, url, model)
	}
}

func stoppedServer() string {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	return srv.URL
}

func TestWaiting_MissingOnlyBeforeSending(t *testing.T) {
	stopped := stoppedServer()
	broken := httptest.NewServer(http.NotFoundHandler())
	defer broken.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"id":"x"}]}`))
	}))
	defer other.Close()
	release := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer silent.Close()
	defer close(release)

	load := func(check stateCheck) func(*rig) { return func(r *rig) { r.d.CheckLocal = check } }
	state := func(st localserver.State) func(*rig) { return func(r *rig) { r.state = st } }
	for name, tc := range map[string]struct {
		set     func(*rig)
		want    Reason
		missing bool
	}{
		"refused":                {load(realCheck(stopped)), ServerDown, true},
		"refused right before":   {func(r *rig) { r.d.CheckOnThisMac = realCheck(stopped) }, ServerDown, false},
		"model not listed":       {state(localserver.State{Reachable: true}), ModelMissing, true},
		"slow":                   {load(realCheck(silent.URL)), ServerSlow, false},
		"no valid answer":        {load(realCheck(broken.URL)), ServerInvalid, false},
		"another program's list": {load(realCheck(other.URL)), ServerInvalid, false},
		"an error nobody checked": {load(func(context.Context, string, string) (localserver.State, error) {
			return localserver.State{}, errors.New("odd")
		}), ServerDown, false},
		"address elsewhere":         {state(localserver.State{}), NotThisMac, false},
		"cloud model":               {state(localserver.State{Reachable: true, Installed: true}), NotThisMac, false},
		"context too small":         {state(localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 8_000}), ContextTooSmall, false},
		"battery":                   {func(r *rig) { r.d.OnBattery = func() (bool, error) { return true, nil } }, OnBattery, false},
		"policy":                    {func(r *rig) { r.d.Allowed = func() error { return errors.New("no") } }, Policy, false},
		"a lock that does not open": {func(r *rig) { require.NoError(t, os.Symlink(lockFile, r.lockPath(lockFile))) }, LockFileTrouble, false},
		"a model that does not load": {load(func(context.Context, string, string) (localserver.State, error) {
			return localserver.State{Reachable: true, Installed: true, OnThisMac: true}, errors.New("out of memory")
		}), ModelNotLoaded, false},
		"refused during the load": {load(func(ctx context.Context, url, model string) (localserver.State, error) {
			_, err := realCheck(stopped)(ctx, url, model)
			return localserver.State{Installed: true, OnThisMac: true}, err
		}), ServerInvalid, false},
		"settings unread": {func(r *rig) { r.readErr = errors.New("damaged") }, SettingsUnread, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, config.LocalOnlySlack)
			tc.set(r)
			_, err := call(background("digest.channel"), r.wrap())
			requireWaiting(t, r, err, tc.want)
			assert.Equal(t, tc.missing, AsWait(err).Missing)
			assert.Empty(t, r.local.tags())
		})
	}

	t.Run("busy", func(t *testing.T) {
		r := newRig(t, config.LocalOnlySlack)
		unlock, err := fsutil.LockFile(context.Background(), r.lockPath(lockFile))
		require.NoError(t, err)
		defer unlock()
		_, err = call(WithoutQueue(background("digest.channel")), r.wrap())
		requireWaiting(t, r, err, Busy)
		assert.False(t, AsWait(err).Missing)
		assert.Empty(t, r.local.tags())
	})
	t.Run("refused after sending", func(t *testing.T) {
		r := newRig(t, config.LocalOnlySlack)
		r.setting.OllamaURL = stopped
		r.d.NewLocal = nil // the real client
		_, err := call(background("digest.channel"), r.wrap())
		requireWaiting(t, r, err, ServerDown)
		assert.False(t, AsWait(err).Missing)
		assert.True(t, AsWait(err).Sent)
	})
	t.Run("model removed after sending", func(t *testing.T) {
		r := newRig(t, config.LocalOnlySlack)
		r.local.on = func(context.Context, int, string) (string, error) {
			return "", providers.OllamaFailure(404, "model not found", errors.New("HTTP 404"))
		}
		_, err := call(background("digest.channel"), r.wrap())
		requireWaiting(t, r, err, ModelMissing)
		assert.False(t, AsWait(err).Missing)
	})
	t.Run("refused before the second try", func(t *testing.T) {
		r := newRig(t, config.LocalOnlySlack)
		r.local.reply = "not json"
		asked := 0
		r.d.CheckOnThisMac = func(ctx context.Context, url, model string) (localserver.State, error) {
			if asked++; asked == 2 {
				return realCheck(stopped)(ctx, url, model)
			}
			return r.state, nil
		}
		_, err := call(background("digest.channel"), r.wrap())
		requireWaiting(t, r, err, ServerDown)
		require.Len(t, r.local.tags(), 1)
		assert.False(t, AsWait(err).Missing, "the first try had the prompt")
	})
}

package localonly

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/config"
	"watchtower/internal/digest"
)

// passGen has every optional interface a caller looks for and records what
// reaches it.
type passGen struct {
	ctx     context.Context
	args    []string
	dropped []string
	err     error
}

var passUsage = &digest.Usage{Model: "cloud-model"}

func (g *passGen) Generate(ctx context.Context, system, user, session string) (string, *digest.Usage, string, error) {
	g.ctx, g.args = ctx, []string{system, user, session}
	return "text", passUsage, "session-2", g.err
}

func (g *passGen) GenerateWithImage(ctx context.Context, system, user, path, mediaType string) (string, *digest.Usage, error) {
	g.ctx, g.args = ctx, []string{system, user, path, mediaType}
	return "seen", passUsage, g.err
}

func (g *passGen) RoutingPreflight(ctx context.Context) error {
	g.ctx = ctx
	return g.err
}

func (g *passGen) CallTimeout() (time.Duration, bool) { return 7 * time.Minute, true }

func (g *passGen) SetIsolatedChild(dropEnv ...string) { g.dropped = dropEnv }

// requirePassed asserts that the cloud got the caller's own context. A call with
// raw text also carries the question asked right before it is sent: a source may
// be ticked while it waits. With the switch still off that lets it go.
func requirePassed(t *testing.T, ctx, got context.Context) {
	t.Helper()
	require.NotNil(t, got)
	if len(digest.RawSourcesFor(ctx)) == 0 {
		assert.Equal(t, ctx, got)
		return
	}
	assert.Equal(t, "caller", got.Value(callName{}))
	wantTag, _ := digest.SourceFromContext(ctx)
	tag, _ := digest.SourceFromContext(got)
	assert.Equal(t, wantTag, tag)
	want, _ := aiconsent.OriginOf(ctx)
	origin, _ := aiconsent.OriginOf(got)
	assert.Equal(t, want, origin)
	assert.Equal(t, ctx.Done(), got.Done(), "no deadline or cancel of its own")
	assert.NoError(t, digest.CheckSend(got))
}

func TestGuard_SwitchOffPassesEverythingThrough(t *testing.T) {
	for _, tag := range []string{"digest.channel", "digest.daily", "media.describe", ""} {
		for _, wantErr := range []error{nil, errors.New("cloud failure")} {
			t.Run(fmt.Sprintf("%q err=%v", tag, wantErr), func(t *testing.T) {
				r := newRig(t, config.LocalOnlySlack)
				r.cfg.AI.LocalOnly.Enabled, r.setting.LocalOnly.Enabled = false, false
				cloud := &passGen{err: wantErr}
				g := Wrap(r.cfg, cloud, r.d)
				ctx := context.WithValue(background(tag), callName{}, "caller")

				text, usage, session, err := g.Generate(ctx, "s", "u", "session-1")
				assert.Equal(t, "text", text)
				assert.Same(t, passUsage, usage)
				assert.Equal(t, "session-2", session)
				assert.Equal(t, wantErr, err)
				requirePassed(t, ctx, cloud.ctx)
				assert.Equal(t, []string{"s", "u", "session-1"}, cloud.args)

				ig, ok := digest.ImageCapable(g, ctx)
				require.True(t, ok)
				text, usage, err = ig.GenerateWithImage(ctx, "s", "u", "image.png", "image/png")
				assert.Equal(t, "seen", text)
				assert.Same(t, passUsage, usage)
				assert.Equal(t, wantErr, err)
				requirePassed(t, ctx, cloud.ctx)
				assert.Equal(t, []string{"s", "u", "image.png", "image/png"}, cloud.args)

				cloud.ctx = nil
				assert.True(t, digest.RoutingEnabled(g))
				assert.Equal(t, wantErr, digest.Preflight(ctx, g))
				assert.Equal(t, ctx, cloud.ctx, "the cloud router is asked")

				d, ok := digest.CallTimeout(g)
				assert.True(t, ok)
				assert.Equal(t, 7*time.Minute, d)
				g.(interface{ SetIsolatedChild(...string) }).SetIsolatedChild("MARKER")
				assert.Equal(t, []string{"MARKER"}, cloud.dropped)

				assert.Empty(t, r.checks.all(), "no request to the local server")
				assert.Empty(t, r.local.tags())
				files, err := os.ReadDir(r.cfg.WorkspaceDir())
				require.NoError(t, err)
				assert.Empty(t, files, "no lock is touched")
			})
		}
	}
}

// What the cloud generator cannot do, the guard does not claim.
func TestGuard_SwitchOffClaimsNothingTheCloudLacks(t *testing.T) {
	r := newRig(t)
	r.cfg.AI.LocalOnly.Enabled, r.setting.LocalOnly.Enabled = false, false
	g := Wrap(r.cfg, &fakeGen{}, r.d)
	assert.False(t, digest.RoutingEnabled(g))
	assert.NoError(t, digest.Preflight(background("digest.channel"), g))
	_, ok := digest.ImageCapable(g)
	assert.False(t, ok)
	_, ok = digest.CallTimeout(g)
	assert.False(t, ok)
}

func TestGuard_ResolvedWithTheSwitchOffIsGuardedOnceItIsOn(t *testing.T) {
	r := newRig(t)
	r.cfg.AI.LocalOnly.Enabled, r.setting.LocalOnly.Enabled = false, false
	early := digest.ResolveGenerator(context.Background(), r.wrap())
	image, ok := digest.ImageCapable(early)
	require.True(t, ok)
	ctx := background("digest.channel")
	_, err := call(ctx, early)
	require.NoError(t, err)
	require.Len(t, r.cloud.tags(), 1)

	r.setting.LocalOnly.Enabled = true
	r.setting.LocalOnly.Sources = []string{config.LocalOnlySlack}
	_, err = call(ctx, early)
	require.NoError(t, err)
	_, _, err = image.GenerateWithImage(background("media.describe"), "", "", "", "")
	require.ErrorIs(t, err, digest.ErrImageHeld)
	assert.Len(t, r.cloud.tags(), 1, "no Slack call after the first goes to the cloud")
	assert.Len(t, r.local.tags(), 1)
}

// The setting cannot change a call that holds nothing raw, so an unreadable
// one does not stop it.
func TestGuard_UnreadableSettingLeavesCallsWithNothingRaw(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.readErr = errors.New("broken file")
	cloud := &passGen{}
	g := Wrap(r.cfg, cloud, r.d)
	require.NoError(t, digest.Preflight(background("digest.daily"), g))
	_, err := call(background("digest.daily"), g)
	require.NoError(t, err)
	ig, _ := digest.ImageCapable(g)
	_, _, err = ig.GenerateWithImage(digest.WithRawSources(background("media.describe")), "", "", "", "")
	require.NoError(t, err)
}

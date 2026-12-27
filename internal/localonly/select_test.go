package localonly

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/providerrouting"
)

const localReply = `{"text":"local"}`

// config and digest name the sources each on their own (neither imports the
// other); a source one side does not know would protect nothing.
func TestSources_ConfigAndTableAgree(t *testing.T) {
	assert.Equal(t, config.LocalOnlySlack, string(digest.RawSlack))
	assert.Equal(t, config.LocalOnlyEmail, string(digest.RawEmail))
	assert.Equal(t, config.LocalOnlyMeetings, string(digest.RawMeetings))
	for _, tag := range digest.LocalCallTags() {
		row, _ := digest.LocalCallFor(tag)
		for _, source := range row.Raw {
			ai := config.AIConfig{LocalOnly: config.LocalOnlyConfig{Sources: []string{string(source)}}}
			assert.NoError(t, ai.Validate(), "%s: the config does not know %q", tag, source)
		}
	}
}

func TestGuard_Choice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		ticked []string
		tag    string
		local  bool
	}{
		{"ticked source", []string{"slack"}, "digest.channel", true},
		{"another source is ticked", []string{"email"}, "digest.channel", false},
		{"one of several sources is ticked", []string{"email"}, "meeting.prep", true},
		{"nothing raw", []string{"slack", "email", "meetings"}, "digest.daily", false},
		{"nothing ticked", nil, "digest.channel", false},
		{"nothing ticked, no tag", nil, "", false},
		{"no tag sees everything", []string{"meetings"}, "", true},
		{"unknown tag sees everything", []string{"meetings"}, "no.such.call", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.ticked...)
			text, err := call(background(tc.tag), r.wrap())
			require.NoError(t, err)
			if tc.local {
				assert.Equal(t, localReply, text)
				assert.Empty(t, r.cloud.tags())
			} else {
				assert.Equal(t, "cloud", text)
				assert.Empty(t, r.local.tags())
				assert.Empty(t, r.checks.all(), "a cloud call asks the local server nothing")
			}
		})
	}
}

// The digests ask it to plan their calls (digest.StaysLocal).
func TestGuard_StaysLocal(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	for name, gen := range map[string]digest.Generator{
		"guard":    r.wrap(),
		"router":   Wrap(r.cfg, newRoutedCloud(false), r.d),
		"selector": Wrap(r.cfg, providerrouting.NewContextGenerator(func(context.Context) digest.Generator { return r.cloud }), r.d),
		"wrapped":  digest.WithCallTimeout(r.wrap(), time.Minute),
	} {
		assert.True(t, digest.StaysLocal(background("digest.channel"), gen), name)
		assert.False(t, digest.StaysLocal(background("digest.daily"), gen), name)
		r.setting.LocalOnly.Enabled = false
		assert.False(t, digest.StaysLocal(background("digest.channel"), gen), name)
		r.setting.LocalOnly.Enabled = true
	}
	assert.False(t, digest.StaysLocal(background("digest.channel"), r.cloud))
	r.readErr = errors.New("cannot read")
	assert.False(t, digest.StaysLocal(background("digest.channel"), r.wrap()))
}

// The digests cut a window only for a prompt that is too long.
func TestItemError_TellsTheDigestsWhatFailed(t *testing.T) {
	for _, kind := range []ItemKind{TooLong, TimedOut, BadReply} {
		for _, wantSent := range []bool{false, true} {
			tooLong, sent := (&ItemError{Kind: kind, Sent: wantSent}).LocalItemFailure()
			assert.Equal(t, kind == TooLong, tooLong, kind)
			assert.Equal(t, wantSent, sent, kind)
		}
	}
}

func TestGuard_ResolvedBeforeTheCallIsStillChecked(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	early := digest.ResolveGenerator(context.Background(), r.wrap())
	_, err := call(background("digest.channel"), early)
	require.NoError(t, err)
	assert.Empty(t, r.cloud.tags())
	assert.Len(t, r.local.tags(), 1)
}

func TestGuard_SelectorHandsOutGuardedGenerators(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	routed := newRoutedCloud(false)
	var inner digest.Generator = routed
	g := Wrap(r.cfg, providerrouting.NewContextGenerator(func(context.Context) digest.Generator { return inner }), r.d)

	assert.True(t, digest.RoutingEnabled(g))
	for name, gen := range map[string]digest.Generator{
		"dispatcher": g, "resolved": digest.ResolveGenerator(context.Background(), g),
	} {
		_, err := call(background("digest.channel"), gen)
		require.NoError(t, err, name)
		text, err := call(background("digest.daily"), gen)
		require.NoError(t, err, name)
		assert.Equal(t, "cloud", text, name)
	}
	assert.Equal(t, []string{"digest.daily", "digest.daily"}, routed.tags())

	inner = &cloudGen{}
	assert.False(t, digest.RoutingEnabled(g))
}

func TestGuard_ImageResolvedWithoutTagIsStillRefused(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	ig, ok := digest.ImageCapable(r.wrap(), context.Background())
	require.True(t, ok)
	image := func(sources ...digest.RawSource) error {
		ctx := digest.WithRawSources(background("media.describe"), sources...)
		_, _, err := ig.GenerateWithImage(ctx, "s", "u", "image.png", "image/png")
		return err
	}

	for name, err := range map[string]error{
		"slack": image(digest.RawSlack),
		"unknown source": func() error {
			_, _, err := ig.GenerateWithImage(background("media.describe"), "", "", "", "")
			return err
		}(),
		"untagged": func() error { _, _, err := ig.GenerateWithImage(context.Background(), "", "", "", ""); return err }(),
	} {
		assert.ErrorIs(t, err, digest.ErrImageHeld, name)
		assert.True(t, digest.ProviderDeferred(err), name)
	}
	assert.Empty(t, r.cloud.tags())
	assert.Empty(t, r.local.tags())

	require.NoError(t, image(), "an image with nothing raw goes on")
	require.NoError(t, image(digest.RawEmail), "and one of a source that is not ticked")
	assert.Len(t, r.cloud.tags(), 2)

	// Only a held image is told apart; an unavailable model is not one.
	assert.NotErrorIs(t, &Waiting{Reason: ServerDown}, digest.ErrImageHeld)
}

func TestGuard_ImageCapabilityIsTheCloudsOwn(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	_, ok := digest.ImageCapable(Wrap(r.cfg, &fakeGen{}, r.d))
	assert.False(t, ok)
	_, ok = digest.ImageCapable(r.wrap())
	assert.True(t, ok)
}

func TestGuard_RoutingEnabledIsTheCloudsOwn(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	routed := newRoutedCloud(false)
	for name, cloud := range map[string]digest.Generator{
		"plain":            &cloudGen{},
		"plain, bounded":   digest.WithCallTimeout(&cloudGen{}, time.Minute),
		"routed":           routed,
		"routed in a wrap": digest.WithCallTimeout(routed, time.Minute),
	} {
		assert.Equal(t, digest.RoutingEnabled(cloud), digest.RoutingEnabled(Wrap(r.cfg, cloud, r.d)), name)
	}
}

func TestGuard_CloudOutOfQuotaDoesNotHoldLocalWork(t *testing.T) {
	for source, tag := range map[string]string{
		config.LocalOnlySlack: "digest.channel_batch",
		config.LocalOnlyEmail: "ideas.digest_email",
	} {
		t.Run(tag, func(t *testing.T) {
			r := newRig(t, source)
			cloud := newRoutedCloud(true)
			g := Wrap(r.cfg, cloud, r.d)

			require.NoError(t, digest.Preflight(background(tag), g))
			assert.Zero(t, cloud.preflights, "the cloud router is not asked")
			_, err := call(background(tag), g)
			require.NoError(t, err)

			r.setting.LocalOnly.Sources = nil
			assert.True(t, digest.ProviderDeferred(digest.Preflight(background(tag), g)))
			_, err = call(background(tag), g)
			assert.True(t, digest.ProviderDeferred(err))
			assert.Len(t, r.local.tags(), 1)
		})
	}
}

func TestGuard_PreflightWithoutATagAsksTheRouter(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	cloud := newRoutedCloud(true)
	err := digest.Preflight(context.Background(), Wrap(r.cfg, cloud, r.d))
	assert.ErrorIs(t, err, cloud.wait)
}

func TestGuard_UnreadableSettingMeansNoCall(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.readErr = errors.New("broken file")
	cloud := newRoutedCloud(false)
	g := Wrap(r.cfg, cloud, r.d)

	_, textErr := call(background("digest.channel"), g)
	_, untaggedErr := call(background(""), g)
	ig, _ := digest.ImageCapable(g)
	_, _, imageErr := ig.GenerateWithImage(background("media.describe"), "", "", "", "")
	for name, err := range map[string]error{
		"text": textErr, "untagged": untaggedErr, "image": imageErr,
		"preflight": digest.Preflight(background("digest.channel"), g),
	} {
		assert.True(t, digest.ProviderDeferred(err), name)
		assert.NotErrorIs(t, err, digest.ErrImageHeld, name)
	}
	assert.Empty(t, cloud.tags())
	assert.Empty(t, r.local.tags())
}

func TestGuard_SettingIsReadForEveryCall(t *testing.T) {
	r := newRig(t)
	g := r.wrap()
	ctx := background("digest.channel")
	text, err := call(ctx, g)
	require.NoError(t, err)
	assert.Equal(t, "cloud", text)

	r.setting.LocalOnly.Sources = []string{config.LocalOnlySlack}
	text, err = call(ctx, g)
	require.NoError(t, err)
	assert.Equal(t, localReply, text)

	r.setting.LocalOnly.Enabled = false
	text, err = call(ctx, g)
	require.NoError(t, err)
	assert.Equal(t, "cloud", text)
}

// A text shortened for the local model is not the cloud's to read: the call
// waits, and its caller starts again with the whole text.
func TestGuard_ShortenedTextNeverGoesToTheCloud(t *testing.T) {
	r := newRig(t, config.LocalOnlyEmail)
	g := r.wrap()
	ctx := WithShortened(background("memory.extract_email_episodes"))
	text, err := call(ctx, g)
	require.NoError(t, err)
	assert.Equal(t, localReply, text)

	r.setting.LocalOnly.Sources = nil
	_, err = call(ctx, g)
	assert.True(t, digest.ProviderDeferred(err), "%v", err)
	assert.ErrorIs(t, err, digest.ErrAICall)
	assert.Empty(t, r.cloud.tags())

	text, err = call(background("memory.extract_email_episodes"), g)
	require.NoError(t, err)
	assert.Equal(t, "cloud", text, "a whole text goes as always")
}

func TestGuard_ChangeDuringACallDoesNotMoveIt(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	r.local.on = func(_ context.Context, n int, _ string) (string, error) {
		r.setting.LocalOnly.Sources = nil
		if n == 1 {
			return "cut", nil // the second try stays here too
		}
		return localReply, nil
	}
	text, err := call(background("digest.channel"), r.wrap())
	require.NoError(t, err)
	assert.Equal(t, localReply, text)
	assert.Empty(t, r.cloud.tags())

	// The other way round: a cloud call that is running finishes there.
	r = newRig(t)
	r.cloud.on = func(context.Context, int, string) (string, error) {
		r.setting.LocalOnly.Sources = []string{config.LocalOnlySlack}
		return "cloud", nil
	}
	text, err = call(background("digest.channel"), r.wrap())
	require.NoError(t, err)
	assert.Equal(t, "cloud", text)
	assert.Empty(t, r.local.tags())
}

// What a cloud provider asks right before it sends.
func TestCheckLeaving(t *testing.T) {
	r := newRig(t)
	ctx := background("digest.channel")
	require.NoError(t, CheckLeaving(ctx, r.d.Settings, false))

	r.setting.LocalOnly.Sources = []string{config.LocalOnlySlack}
	err := CheckLeaving(ctx, r.d.Settings, false)
	assert.ErrorIs(t, err, tickedInQueue)
	assert.True(t, digest.ProviderDeferred(err))
	requireWaitReason(t, CheckLeaving(ctx, r.d.Settings, true), ImageHeld)

	r.readErr = errors.New("broken file")
	requireWaitReason(t, CheckLeaving(ctx, r.d.Settings, false), SettingsUnread)
	assert.NoError(t, CheckLeaving(background("digest.daily"), r.d.Settings, false), "nothing raw, nothing read")
}

// A tick while a call waits to be sent is a second look at the choice, one and
// no more: the caller gets a local reply or an ordinary Waiting.
func TestGuard_TickBeforeTheSendDecidesOnceMore(t *testing.T) {
	leaf := func(r *rig, sources ...[]string) func(context.Context, int, string) (string, error) {
		return func(ctx context.Context, n int, _ string) (string, error) {
			r.setting.LocalOnly.Sources = []string{config.LocalOnlySlack}
			err := CheckLeaving(ctx, r.d.Settings, false)
			r.setting.LocalOnly.Sources = sources[n-1]
			return "cloud", err
		}
	}
	slack := []string{config.LocalOnlySlack}

	t.Run("the local model answers", func(t *testing.T) {
		r := newRig(t)
		r.cloud.on = leaf(r, slack)
		text, err := call(background("digest.channel"), r.wrap())
		require.NoError(t, err)
		assert.Equal(t, localReply, text)
		assert.Len(t, r.cloud.tags(), 1)
		assert.Len(t, r.local.tags(), 1)
	})
	t.Run("the local model is away", func(t *testing.T) {
		r := newRig(t)
		r.state = localserver.State{Reachable: true}
		r.cloud.on = leaf(r, slack)
		_, err := call(background("digest.channel"), r.wrap())
		requireWaitReason(t, err, ModelMissing)
		assert.True(t, NotSent(err))
	})
	t.Run("unticked and ticked again", func(t *testing.T) {
		r := newRig(t)
		r.cloud.on = leaf(r, nil, nil)
		_, err := call(background("digest.channel"), r.wrap())
		require.NotNil(t, AsWait(err), "%v", err)
		assert.True(t, digest.ProviderDeferred(err))
		assert.True(t, NotSent(err))
		assert.Len(t, r.cloud.tags(), 2, "no loop")
		assert.Empty(t, r.local.tags())
	})
}

func requireWaitReason(t *testing.T, err error, want Reason) {
	t.Helper()
	var wait *Waiting
	require.ErrorAs(t, err, &wait)
	assert.Equal(t, want, wait.Reason)
}

type isolatedGen struct {
	fakeGen
	dropped []string
}

func (g *isolatedGen) SetIsolatedChild(dropEnv ...string) { g.dropped = dropEnv }

func TestGuard_KeepsTheCloudsBoundAndIsolation(t *testing.T) {
	r := newRig(t, config.LocalOnlySlack)
	inner := &isolatedGen{}
	g := Wrap(r.cfg, digest.WithCallTimeout(inner, time.Minute), r.d)
	d, ok := digest.CallTimeout(g)
	assert.True(t, ok)
	assert.Equal(t, time.Minute, d)
	s, ok := g.(interface{ SetIsolatedChild(...string) })
	require.True(t, ok)
	s.SetIsolatedChild("MARKER")
	assert.Equal(t, []string{"MARKER"}, inner.dropped)
}

// A recipe's prompt may carry text of a source its script read before. The call
// then stays here also when its own row does not name the source; one that no
// local model can run is refused, and nothing is sent.
func TestGuard_CarriedText(t *testing.T) {
	slack, email := digest.RawSlack, digest.RawEmail
	for _, tc := range []struct {
		name    string
		ticked  []string
		carried []digest.RawSource
		tag     string
		want    string // the reply; "" = refused
	}{
		{"the row does not name the source", []string{"email"}, []digest.RawSource{email}, "tracks.extract_batch", localReply},
		{"the row names it", []string{"slack"}, []digest.RawSource{slack}, "tracks.extract_batch", localReply},
		{"cloud-only call", []string{"slack"}, []digest.RawSource{slack, email}, "day_plan.generate", ""},
		{"cloud-only call, another source ticked", []string{"meetings"}, []digest.RawSource{slack}, "day_plan.generate", "cloud"},
		{"cloud-only call, nothing ticked", nil, []digest.RawSource{slack}, "day_plan.generate", "cloud"},
		{"cloud-only call, nothing carried", []string{"slack"}, nil, "day_plan.generate", "cloud"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.ticked...)
			text, err := call(digest.WithCarriedSources(background(tc.tag), tc.carried...), r.wrap())
			assert.Equal(t, tc.want, text)
			if tc.want != "" {
				require.NoError(t, err)
				return
			}
			var refused *CloudOnly
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, []string{"slack"}, refused.Sources)
			assert.False(t, digest.ProviderDeferred(err), "waiting would not help")
			assert.True(t, NotSent(err))
			assert.Empty(t, r.cloud.tags())
			assert.Empty(t, r.local.tags())
		})
	}
}

func TestGuard_CarriedTextWithAnUnreadableSetting(t *testing.T) {
	r := newRig(t, "slack")
	r.readErr = errors.New("cut")
	_, err := call(digest.WithCarriedSources(background("day_plan.generate"), digest.RawSlack), r.wrap())
	var wait *Waiting
	require.ErrorAs(t, err, &wait)
	assert.Equal(t, SettingsUnread, wait.Reason)
	assert.Empty(t, r.cloud.tags())
}

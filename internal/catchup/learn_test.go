package catchup

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
)

// seedReadyRecap persists a 'ready' recap whose single topic cites the given
// digest, so per-topic feedback has a concrete target to learn from.
func seedReadyRecap(t *testing.T, d *db.DB, digestID int64) int64 {
	t.Helper()
	id, err := d.InsertCatchupRecap(1000, 2000, 0)
	require.NoError(t, err)
	body := fmt.Sprintf(`{"topics":[{"title":"Noise from #eng","narrative":"deploy chatter all day","priority":"low","refs":[{"area":"digests","id":%d,"label":"#eng"}]}],"decisions":[],"meetings":[],"needs_you":[]}`, digestID)
	require.NoError(t, d.FinishCatchupRecap(id, "quiet day", body, `{"topup":"skipped"}`, "", 0, 0, 0))
	return id
}

// learnMuteRule is what the interpreter returns for "this channel is noise":
// one digest-pipeline rule keyed on the channel id the scope hints supplied.
const learnMuteRule = `{"rules":[{"pipeline":"digest","rule_type":"source_mute","scope_key":"digest:channel:1:C1","weight":-1,"reason":"noise"}],"regenerate":false}`

// allRulePipelines is every pipeline a catch-up rule can be addressed to.
var allRulePipelines = []string{"inbox", "digest", "tracks", "briefing", "catchup"}

func TestSubmitTopicFeedback_BareRatingWritesNoRuleAndNoAICall(t *testing.T) {
	gen := &mockGenerator{}
	p, d := newPipeline(t, gen, &fakeTopUp{})
	recapID := seedReadyRecap(t, d, seedDigest(t, d, 1500, 1900))

	regen, err := p.SubmitTopicFeedback(context.Background(), recapID, 0, 1, "")
	require.NoError(t, err)
	assert.Zero(t, regen, "a bare rating regenerates nothing")

	fb, err := d.GetFeedback(db.FeedbackFilter{EntityType: "catchup_theme"})
	require.NoError(t, err)
	require.Len(t, fb, 1, "the raw signal is always recorded")
	assert.Equal(t, fmt.Sprintf("%d:0", recapID), fb[0].EntityID)
	assert.Equal(t, 1, fb[0].Rating)
	assert.Empty(t, fb[0].Comment)

	// A whitespace-only comment is a bare rating too.
	regen, err = p.SubmitTopicFeedback(context.Background(), recapID, 0, -1, "   ")
	require.NoError(t, err)
	assert.Zero(t, regen)

	assert.False(t, gen.called, "no comment to interpret → no AI call")
	for _, pipeline := range allRulePipelines {
		rules, rerr := d.ListLearnedRulesByPipeline(pipeline, 10)
		require.NoError(t, rerr)
		assert.Empty(t, rules, "a bare rating derived a rule under %q", pipeline)
	}
}

func TestSubmitTopicFeedback_CommentDerivesTargetedRule(t *testing.T) {
	var learnSystem, learnUser string
	gen := &mockGenerator{fn: func(system, user string) string {
		if !strings.HasPrefix(system, prompts.Defaults[prompts.CatchupLearn]) {
			t.Errorf("unexpected AI call with system prompt %q", system)
			return ""
		}
		learnSystem, learnUser = system, user
		return learnMuteRule
	}}
	p, d := newPipeline(t, gen, &fakeTopUp{})
	recapID := seedReadyRecap(t, d, seedDigest(t, d, 1500, 1900))

	regen, err := p.SubmitTopicFeedback(context.Background(), recapID, 0, -1, "this channel is noise")
	require.NoError(t, err)
	assert.Zero(t, regen, "regenerate:false → no new recap")

	rules, err := d.ListLearnedRulesByPipeline("digest", 10)
	require.NoError(t, err)
	require.Len(t, rules, 1)
	assert.Equal(t, "source_mute", rules[0].RuleType)
	assert.Equal(t, "digest:channel:1:C1", rules[0].ScopeKey)
	assert.Equal(t, -1.0, rules[0].Weight)
	assert.Equal(t, "explicit_feedback", rules[0].Source)
	assert.Equal(t, 1, rules[0].EvidenceCount)

	inboxRules, err := d.ListLearnedRulesByPipeline("inbox", 10)
	require.NoError(t, err)
	assert.Empty(t, inboxRules, "a digest rule must not leak into the inbox pipeline")

	assert.Contains(t, learnUser, "channel_id=1:C1", "the resolved scope hint reaches the interpreter")
	assert.Contains(t, learnUser, "this channel is noise")
	assert.Contains(t, learnSystem, prompts.Directive("Russian"))
	assert.Equal(t, "catchup.learn", gen.source, "the learn call must carry its tier tag")
}

func TestSubmitTopicFeedback_PresentationCorrectionRegeneratesRecap(t *testing.T) {
	gen := &mockGenerator{}
	p, d := newPipeline(t, gen, &fakeTopUp{})
	digestID := seedDigest(t, d, 1500, 1900)
	recapID := seedReadyRecap(t, d, digestID)
	var composeUser string
	gen.fn = func(system, user string) string {
		if strings.HasPrefix(system, prompts.Defaults[prompts.CatchupLearn]) {
			return `{"rules":[],"regenerate":true}`
		}
		composeUser = user
		return fmt.Sprintf(composeOK, digestID)
	}

	newID, err := p.SubmitTopicFeedback(context.Background(), recapID, 0, -1, "the title is misleading")
	require.NoError(t, err)
	require.Greater(t, newID, int64(0), "a presentation correction regenerates the recap")
	assert.NotEqual(t, recapID, newID)

	r, err := d.GetCatchupRecap(newID)
	require.NoError(t, err)
	assert.Equal(t, recapID, r.RegenOfID, "the regen links back to the recap it corrects")
	assert.Equal(t, "ready", r.Status)
	assert.Contains(t, composeUser, "OPERATOR CORRECTION: the title is misleading")
}

// The regen is a second AI call that can fail on its own. It fails the way any
// compose failure does — a persisted 'failed' row and NO Go error — so the
// caller still gets the new recap's id and can report what it became (the CLI's
// "Regenerated as recap N — failed: …" line).
func TestSubmitTopicFeedback_FailedRegenerationStillReportsItsRecap(t *testing.T) {
	gen := &mockGenerator{}
	p, d := newPipeline(t, gen, &fakeTopUp{})
	recapID := seedReadyRecap(t, d, seedDigest(t, d, 1500, 1900))
	gen.fn = func(system, _ string) string {
		if strings.HasPrefix(system, prompts.Defaults[prompts.CatchupLearn]) {
			return `{"rules":[],"regenerate":true}`
		}
		return "not json"
	}

	newID, err := p.SubmitTopicFeedback(context.Background(), recapID, 0, -1, "the title is misleading")
	require.NoError(t, err, "a failed compose is persisted, not returned")
	require.Greater(t, newID, int64(0), "the operator is still told which recap to look at")

	r, err := d.GetCatchupRecap(newID)
	require.NoError(t, err)
	assert.Equal(t, "failed", r.Status)
	assert.NotEmpty(t, r.Error)
}

// The owner's correction needs the local model: the caller gets the reason, and
// what the owner said is kept.
func TestSubmitTopicFeedback_LocalModelDownKeepsTheCorrection(t *testing.T) {
	gen := &mockGenerator{}
	p, d := newPipeline(t, gen, &fakeTopUp{})
	recapID := seedReadyRecap(t, d, seedDigest(t, d, 1500, 1900))
	gen.fn = func(_, _ string) string { // the learn call; the next one composes
		gen.err = &localonly.Waiting{Reason: localonly.ServerDown}
		return strings.Replace(learnMuteRule, `"regenerate":false`, `"regenerate":true`, 1)
	}

	newID, err := p.SubmitTopicFeedback(context.Background(), recapID, 0, -1, "the title is misleading")
	var wait *localonly.Waiting
	require.ErrorAs(t, err, &wait)
	require.Greater(t, newID, int64(0))

	r, err := d.GetCatchupRecap(newID)
	require.NoError(t, err)
	assert.Equal(t, "failed", r.Status)
	assert.Equal(t, wait.Error(), r.Error)
	var comment string
	require.NoError(t, d.QueryRow(`SELECT comment FROM feedback WHERE entity_type = 'catchup_theme'`).Scan(&comment))
	assert.Equal(t, "the title is misleading", comment)
	rules, err := d.ListLearnedRulesByPipeline("digest", 10)
	require.NoError(t, err)
	assert.Len(t, rules, 1)
}

// regenFixture is a ready recap rated with a correction whose rebuild fails
// while down is set. learned counts the learn calls, corrected the composes
// that were given the correction.
type regenFixture struct {
	p                  *Pipeline
	d                  *db.DB
	recapID            int64
	down               error
	learned, corrected int
}

const correction = "the title is misleading"

func newRegenFixture(t *testing.T) *regenFixture {
	t.Helper()
	f := &regenFixture{down: &localonly.Waiting{Reason: localonly.ServerDown}}
	gen := &mockGenerator{}
	f.p, f.d = newPipeline(t, gen, &fakeTopUp{})
	digestID := seedDigest(t, f.d, 1500, 1900)
	f.recapID = seedReadyRecap(t, f.d, digestID)
	f.p.gen = generatorFunc(func(system, user string) (string, error) {
		if strings.HasPrefix(system, prompts.Defaults[prompts.CatchupLearn]) {
			f.learned++
			return `{"rules":[],"regenerate":true}`, nil
		}
		if strings.Contains(user, "OPERATOR CORRECTION: "+correction) {
			f.corrected++
		}
		return fmt.Sprintf(composeOK, digestID), f.down
	})
	return f
}

type generatorFunc func(system, user string) (string, error)

func (g generatorFunc) Generate(_ context.Context, system, user, _ string) (string, *digest.Usage, string, error) {
	out, err := g(system, user)
	return out, &digest.Usage{}, "", err
}

func (f *regenFixture) submit(t *testing.T) (int64, error) {
	t.Helper()
	return f.p.SubmitTopicFeedback(context.Background(), f.recapID, 0, -1, correction)
}

func (f *regenFixture) feedbackRows(t *testing.T) int {
	t.Helper()
	rows, err := f.d.GetFeedback(db.FeedbackFilter{EntityType: "catchup_theme"})
	require.NoError(t, err)
	return len(rows)
}

func TestSubmitTopicFeedback_RepeatFinishesTheCorrection(t *testing.T) {
	f := newRegenFixture(t)
	for range 2 {
		_, err := f.submit(t)
		require.Error(t, err)
	}
	assert.Equal(t, 1, f.feedbackRows(t), "the same correction is stored once")
	assert.Equal(t, 1, f.learned, "what succeeded is not run again")
	assert.Equal(t, 2, f.corrected)

	f.down = nil
	id, err := f.submit(t)
	require.NoError(t, err)
	r, err := f.d.GetCatchupRecap(id)
	require.NoError(t, err)
	assert.Equal(t, "ready", r.Status)
	assert.Equal(t, 3, f.corrected)
	assert.Equal(t, 1, f.feedbackRows(t))
	assert.Equal(t, 1, f.learned)

	// Nothing is left to finish: the same words are a new request.
	_, err = f.submit(t)
	require.NoError(t, err)
	assert.Equal(t, 2, f.learned)
}

// A rating in between, or a change of mind, is stored as before.
func TestSubmitTopicFeedback_OnlyTheNewestRowIsARepeat(t *testing.T) {
	f := newRegenFixture(t)
	for _, rating := range []int{1, 1, -1, 1} {
		_, err := f.p.SubmitTopicFeedback(context.Background(), f.recapID, 0, rating, "")
		require.NoError(t, err)
	}
	assert.Equal(t, 3, f.feedbackRows(t))
}

// Retry on a failed rebuild sends no comment: the rebuild keeps its own.
func TestRun_RetryOfAFailedRegenKeepsTheCorrection(t *testing.T) {
	f := newRegenFixture(t)
	failed, err := f.submit(t)
	require.Error(t, err)
	again, err := f.p.Run(context.Background(), RunOptions{RegenOfID: failed})
	require.NoError(t, err)
	require.Equal(t, "failed", again.Status)
	assert.Equal(t, 2, f.corrected)

	f.down = nil
	done, err := f.p.Run(context.Background(), RunOptions{RegenOfID: again.RecapID})
	require.NoError(t, err)
	assert.Equal(t, "ready", done.Status)
	assert.Equal(t, 3, f.corrected, "also after a second failure")

	_, err = f.p.Run(context.Background(), RunOptions{RegenOfID: done.RecapID})
	require.NoError(t, err)
	assert.Equal(t, 3, f.corrected, "a finished recap is rebuilt from scratch")
}

// Everything that would leave a feedback row pointing at nothing is rejected
// before the first write.
func TestSubmitTopicFeedback_InvalidTargetWritesNothing(t *testing.T) {
	gen := &mockGenerator{}
	p, d := newPipeline(t, gen, &fakeTopUp{})
	recapID := seedReadyRecap(t, d, seedDigest(t, d, 1500, 1900))
	building, err := d.InsertCatchupRecap(1000, 2000, 0)
	require.NoError(t, err)

	cases := []struct {
		name     string
		recapID  int64
		topicIdx int
	}{
		{"topic past the end", recapID, 5},
		{"negative topic", recapID, -1},
		{"missing recap", 999, 0},
		{"unfinished recap", building, 0},
	}
	for _, c := range cases {
		_, err := p.SubmitTopicFeedback(context.Background(), c.recapID, c.topicIdx, -1, "this channel is noise")
		assert.Error(t, err, c.name)
	}

	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM feedback`).Scan(&n))
	assert.Equal(t, 0, n, "a rejected target must not leave a feedback row")
	assert.False(t, gen.called)
}

// The model proposes, code disposes: an invented id, an unknown pipeline or
// rule_type, or a key in the wrong shape is skipped (not persisted, not fatal),
// an out-of-range weight is clamped, and the rest of the pass — later valid
// rules and the regeneration — still runs.
func TestSubmitTopicFeedback_InvalidRulesAreSkippedNotPersisted(t *testing.T) {
	gen := &mockGenerator{}
	p, d := newPipeline(t, gen, &fakeTopUp{})
	digestID := seedDigest(t, d, 1500, 1900)
	recapID := seedReadyRecap(t, d, digestID)
	gen.fn = func(system, _ string) string {
		if strings.HasPrefix(system, prompts.Defaults[prompts.CatchupLearn]) {
			return `{"rules":[
				{"pipeline":"digest","rule_type":"source_mute","scope_key":"digest:channel:Cxxx","weight":-1},
				{"pipeline":"digest","rule_type":"trigger_nonsense","scope_key":"digest:channel:1:C1","weight":-1},
				{"pipeline":"marketing","rule_type":"source_mute","scope_key":"marketing:channel:1:C1","weight":-1},
				{"pipeline":"digest","rule_type":"source_mute","scope_key":"channel:1:C1","weight":-1},
				{"pipeline":"inbox","rule_type":"source_mute","scope_key":"digest:channel:1:C1","weight":-1},
				{"pipeline":"digest","rule_type":"source_mute","scope_key":"","weight":-1},
				{"pipeline":"digest","rule_type":"source_mute","scope_key":"digest:channel:1:C1","weight":-7},
				{"rule_type":"source_boost","scope_key":"channel:1:C1","weight":3}
			],"regenerate":true}`
		}
		return fmt.Sprintf(composeOK, digestID)
	}

	newID, err := p.SubmitTopicFeedback(context.Background(), recapID, 0, -1, "this channel is noise, and fix the title")
	require.NoError(t, err, "an invalid rule must not abort the pass")
	assert.Greater(t, newID, int64(0), "the regeneration still runs after skipped rules")

	digestRules, err := d.ListLearnedRulesByPipeline("digest", 10)
	require.NoError(t, err)
	require.Len(t, digestRules, 1, "only the well-formed digest rule persists")
	assert.Equal(t, "digest:channel:1:C1", digestRules[0].ScopeKey)
	assert.Equal(t, -1.0, digestRules[0].Weight, "weight clamped to [-1, 1]")

	inboxRules, err := d.ListLearnedRulesByPipeline("inbox", 10)
	require.NoError(t, err)
	require.Len(t, inboxRules, 1, "an empty pipeline defaults to inbox with a bare key")
	assert.Equal(t, "channel:1:C1", inboxRules[0].ScopeKey)
	assert.Equal(t, 1.0, inboxRules[0].Weight)

	for _, pipeline := range []string{"tracks", "briefing", "catchup", "marketing"} {
		rules, rerr := d.ListLearnedRulesByPipeline(pipeline, 10)
		require.NoError(t, rerr)
		assert.Empty(t, rules, "nothing leaks into %q", pipeline)
	}
}

func TestValidateLearnRule_SenderKeyAndNaN(t *testing.T) {
	refs := []learnRef{{Area: "inbox", ChannelID: "1:D9", SenderID: "1:U7"}}
	r, why := validateLearnRule(learnRule{Pipeline: "tracks", RuleType: "source_boost", ScopeKey: "tracks:sender:1:U7", Weight: 0.5}, refs)
	assert.Empty(t, why)
	assert.Equal(t, 0.5, r.Weight)

	_, why = validateLearnRule(learnRule{Pipeline: "tracks", RuleType: "source_boost", ScopeKey: "tracks:sender:U7", Weight: 0.5}, refs)
	assert.NotEmpty(t, why, "a raw id where the hint was namespaced is not the supplied id")

	_, why = validateLearnRule(learnRule{Pipeline: "inbox", RuleType: "source_mute", ScopeKey: "sender:1:U7", Weight: math.NaN()}, refs)
	assert.NotEmpty(t, why, "NaN weight is rejected")

	_, why = validateLearnRule(learnRule{Pipeline: "inbox", RuleType: "source_mute", ScopeKey: "sender:1:U7", Weight: -0.3}, nil)
	assert.NotEmpty(t, why, "no refs → no key can be valid")
}

// TestSubmitTopicFeedback_UsesPromptStoreOverride pins the catchup.learn
// registration: a customized store row, not the registered default, reaches
// the AI call.
func TestSubmitTopicFeedback_UsesPromptStoreOverride(t *testing.T) {
	const sentinel = "SENTINEL-CUSTOMIZED-CATCHUP-LEARN-8B3C"
	var learnSystem string
	gen := &mockGenerator{fn: func(system, _ string) string {
		learnSystem = system
		return learnMuteRule
	}}
	p, d := newPipeline(t, gen, &fakeTopUp{})
	store := prompts.New(d, nil)
	require.NoError(t, store.Seed())
	require.NoError(t, store.Update(prompts.CatchupLearn, sentinel, "test customization"))
	p.SetPromptStore(store)
	recapID := seedReadyRecap(t, d, seedDigest(t, d, 1500, 1900))

	_, err := p.SubmitTopicFeedback(context.Background(), recapID, 0, -1, "this channel is noise")
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(learnSystem, sentinel), "the customized template must lead the system prompt")
	assert.NotContains(t, learnSystem, "You are the learning interpreter", "the registered default leaked through a customized store")
}

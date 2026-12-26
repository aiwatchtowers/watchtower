package coach

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentreport"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/prompts"
)

// proposeInputs is the shared input of the Validate tests: sessions s1-s3 (s1
// has two lines), a chat, three spec reviews, one review round with two
// comments, and five current texts.
func proposeInputs() Inputs {
	return Inputs{
		Signals: []Signal{
			{Ref: "s1", Kind: KindOwnerLine, WorkbenchID: 1, Text: "only run the package tests"},
			{Ref: "s1", Kind: KindOwnerLine, WorkbenchID: 1, Text: "again: just the package"},
			{Ref: "s2", Kind: KindOwnerLine, WorkbenchID: 1, Text: "run the package tests only"},
			{Ref: "s3", Kind: KindOwnerLine, WorkbenchID: 1, Text: "no full suite please"},
			{Ref: "c7", Kind: KindOwnerLine, Text: "shorter answers"},
			{Ref: "ask:10#ag:1", Kind: KindSpecNoise, WorkbenchID: 1, Text: "coverage numbers missing"},
			{Ref: "ask:11#bs:2", Kind: KindSpecNoise, WorkbenchID: 1, Text: "no coverage target"},
			{Ref: "ask:12#ck:1", Kind: KindSpecNoise, WorkbenchID: 1, Text: "coverage not stated"},
			{Ref: "round:5#c1", Kind: KindCodeReview, WorkbenchID: 1, Text: "do not rename this"},
			{Ref: "round:5#c2", Kind: KindCodeReview, WorkbenchID: 1, Text: "rename again?"},
		},
		Texts: []CurrentText{
			{Destination: DestSession, Text: "Run tests. Run lint.\nKeep commits small.", Budget: 1000},
			{Destination: DestProcedure, WorkbenchID: 1, Budget: 1000},
			{Destination: DestChat, Budget: 1000},
			{Destination: DestPromptAdd, PromptID: prompts.SpecReview, Text: "Do not flag naming choices.", Budget: prompts.MaxAdditionRunes},
			{Destination: DestSettingsAllow, Text: "Bash(ls:*)"},
		},
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return string(b)
}

func titles(ps []db.CoachProposal) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Title)
	}
	return out
}

func TestValidate_DropsUnknownRefs(t *testing.T) {
	got, err := Validate(fixture(t, "propose_unknown_refs.json"), proposeInputs())
	require.NoError(t, err)
	require.Len(t, got, 1, "the proposal resting on invented sessions is dropped")
	p := got[0]
	assert.Equal(t, "Run only the touched package's tests", p.Title)
	assert.Equal(t, []db.CoachEvidence{{Kind: "session", Ref: "s1"}, {Kind: "session", Ref: "s2"}, {Kind: "session", Ref: "s3"}}, p.Evidence)
	assert.Equal(t, 3, p.Sources)
	assert.Equal(t, "Run tests. Run lint.\nKeep commits small.", p.BeforeText)
	assert.Equal(t, "Run tests. Run lint.\nKeep commits small.\nRun only the tests of the package you changed.", p.AfterText)
	assert.Equal(t, DestSession, p.Destination)
	assert.NotEmpty(t, p.Fingerprint)
}

func TestValidate_RecountsSources(t *testing.T) {
	// The model claims six occurrences; the refs are one session and one
	// review round.
	got, err := Validate(fixture(t, "propose_recount.json"), proposeInputs())
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestValidate_FindMustMatchOnce(t *testing.T) {
	got, err := Validate(fixture(t, "propose_find_once.json"), proposeInputs())
	require.NoError(t, err)
	require.Equal(t, []string{"Smaller commits"}, titles(got))
	assert.Equal(t, "Run tests. Run lint.\nKeep commits small and focused.", got[0].AfterText)
}

func TestValidate_OverBudgetDropped(t *testing.T) {
	in := proposeInputs()
	in.Texts[0].Budget = 60
	got, err := Validate(fixture(t, "propose_over_budget.json"), in)
	require.NoError(t, err)
	assert.Empty(t, got)

	in.Texts[0].Budget = 1000
	got, err = Validate(fixture(t, "propose_over_budget.json"), in)
	require.NoError(t, err)
	assert.Len(t, got, 1, "the same edit fits a larger budget")
}

func TestValidate_AdditionWithPercentDropped(t *testing.T) {
	// Percent, braces, part of a line and a built-in-owned prompt are dropped;
	// the clean whole-line addition is kept.
	got, err := Validate(fixture(t, "propose_addition.json"), proposeInputs())
	require.NoError(t, err)
	require.Equal(t, []string{"Skip test-coverage findings"}, titles(got))
	assert.Equal(t, "Do not flag naming choices.\nDo not flag missing test coverage numbers.", got[0].AfterText)
	assert.Equal(t, prompts.SpecReview, got[0].PromptID)
	assert.Equal(t, []db.CoachEvidence{{Kind: "ask", Ref: "ask:10#ag:1"}, {Kind: "ask", Ref: "ask:11#bs:2"},
		{Kind: "ask", Ref: "ask:12#ck:1"}}, got[0].Evidence)
}

func TestValidate_AdditionsOverBudgetDropped(t *testing.T) {
	in := proposeInputs()
	in.Texts[3].Text = strings.Repeat("x", prompts.MaxAdditionRunes-10)
	got, err := Validate(fixture(t, "propose_addition.json"), in)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestValidate_BareBashAllowDropped(t *testing.T) {
	// A bare Bash, an unsafe verb, a removal and a workbench id the allow list
	// does not have: only the safe add survives, as a global edit.
	got, err := Validate(fixture(t, "propose_allow.json"), proposeInputs())
	require.NoError(t, err)
	require.Equal(t, []string{"Allow the package tests"}, titles(got))
	assert.Equal(t, "Bash(ls:*)\nBash(go test:*)", got[0].AfterText)
	assert.Zero(t, got[0].WorkbenchID)
}

func TestValidate_DeclinedFingerprintDropped(t *testing.T) {
	in := proposeInputs()
	first, err := Validate(fixture(t, "propose_find_once.json"), in)
	require.NoError(t, err)
	require.Len(t, first, 1)

	in.Declined = []db.CoachProposal{{ID: 4, Fingerprint: first[0].Fingerprint, Destination: DestSession, Status: "declined"}}
	got, err := Validate(fixture(t, "propose_find_once.json"), in)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestValidate_WiderFindSameFingerprint(t *testing.T) {
	in := proposeInputs()
	narrow, err := Validate(fixture(t, "propose_find_once.json"), in)
	require.NoError(t, err)
	wide, err := Validate(fixture(t, "propose_wider_find.json"), in)
	require.NoError(t, err)
	require.Len(t, narrow, 1)
	require.Len(t, wide, 1)
	assert.Equal(t, narrow[0].AfterText, wide[0].AfterText)
	assert.Equal(t, narrow[0].Fingerprint, wide[0].Fingerprint, "the same edit with a wider find is the same edit")

	in.Declined = []db.CoachProposal{{ID: 4, Fingerprint: narrow[0].Fingerprint, Destination: DestSession, Status: "declined"}}
	got, err := Validate(fixture(t, "propose_wider_find.json"), in)
	require.NoError(t, err)
	assert.Empty(t, got, "a declined edit does not come back under a wider find")
}

func TestFingerprint_PartsCannotBeConfused(t *testing.T) {
	k := keyOf(DestSession, 0, "", "")
	// Removing " a b" and turning "a" into "b" normalise to the same words;
	// their fingerprints must still differ.
	cut, ok := fingerprint(k, "keep a b", "keep")
	require.True(t, ok)
	swap, ok := fingerprint(k, "keep a", "keep b")
	require.True(t, ok)
	assert.NotEqual(t, cut, swap)

	// Spacing and case do not change the fingerprint.
	a, _ := fingerprint(k, "Keep it.", "Keep it.\nRun   the TESTS.")
	b, _ := fingerprint(k, "Keep it.", "Keep it.\nrun the tests")
	assert.Equal(t, a, b)

	_, ok = fingerprint(k, "Keep it small.", "Keep  it small")
	assert.False(t, ok, "a spacing or punctuation change is no edit")
}

func TestValidate_KeepsAtMostSlots(t *testing.T) {
	in := proposeInputs()
	in.Open = []db.CoachProposal{{ID: 1, Fingerprint: "other", Destination: DestProcedure, WorkbenchID: 1, Status: "open"}}
	got, err := Validate(fixture(t, "propose_slots.json"), in)
	require.NoError(t, err)
	assert.Equal(t, []string{"One", "Two"}, titles(got), "two free slots, best first")

	in.Open = append(in.Open, db.CoachProposal{ID: 2, Fingerprint: "o2", Destination: DestSession, Status: "open"})
	got, err = Validate(fixture(t, "propose_slots.json"), in)
	require.NoError(t, err)
	assert.Equal(t, []string{"Two"}, titles(got), "a text with an open proposal is not edited twice")
}

func TestValidate_MalformedReply(t *testing.T) {
	_, err := Validate("no json here", proposeInputs())
	require.Error(t, err)
	_, err = Validate(`{"other": []}`, proposeInputs())
	require.Error(t, err)
}

func TestSafeAllowRule(t *testing.T) {
	for rule, want := range map[string]bool{
		"Bash(go test:*)":             true,
		"Bash(cat:*)":                 true,
		"Bash":                        false,
		"Bash(*)":                     false,
		"Bash(:*)":                    false,
		"Bash(rm:*)":                  false,
		"Bash(git push:*)":            false,
		"Bash(sed:*)":                 false,
		"Bash(sed -i:*)":              false,
		"Bash(find:*)":                false,
		"Bash(find . -delete:*)":      false,
		"Bash(find . -exec rm -rf:*)": false,
		"Bash(make:*)":                false,
		"Bash(npm run:*)":             false,
		"Bash(rg:*)":                  false,
		"Bash(rg foo:*)":              false,
		"Bash(go test; rm:*)":         false,
		"Bash(go  test:*)":            false,
		"Read":                        false,
		"Write":                       false,
		"mcp__x__send":                false,
	} {
		assert.Equal(t, want, SafeAllowRule(rule), rule)
	}
}

// countingGen counts calls and returns a fixed reply.
type countingGen struct {
	calls        int
	source, user string
	out          string
}

func (g *countingGen) Generate(ctx context.Context, _, user, _ string) (string, *digest.Usage, string, error) {
	g.calls++
	g.source, _ = digest.SourceFromContext(ctx)
	g.user = user
	return g.out, &digest.Usage{}, "", nil
}

func TestProposer_NoCallWhenFull(t *testing.T) {
	d := openDBs(t)
	gen := &countingGen{out: fixture(t, "propose_slots.json")}
	p := &Proposer{DB: d.DB, Gen: gen, Now: func() time.Time { return sigNow }}

	in := proposeInputs()
	in.Open = []db.CoachProposal{{ID: 1}, {ID: 2}, {ID: 3}}
	n, usage, err := p.Run(context.Background(), in)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Nil(t, usage)

	in = proposeInputs()
	in.Signals = in.Signals[:3] // s1 twice and s2: two sources
	n, _, err = p.Run(context.Background(), in)
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Zero(t, gen.calls, "no model call without a free slot or three sources")
}

func TestProposer_RunWritesValidProposals(t *testing.T) {
	d := openDBs(t)
	gen := &countingGen{out: fixture(t, "propose_slots.json")}
	var logs bytes.Buffer
	p := &Proposer{DB: d.DB, Gen: gen, Now: func() time.Time { return sigNow }, Logger: log.New(&logs, "", 0), Lang: "Russian"}

	n, _, err := p.Run(context.Background(), proposeInputs())
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.Equal(t, 1, gen.calls)
	assert.Equal(t, "coach.propose", gen.source)
	assert.Contains(t, gen.user, "=== DATA ===")
	assert.Contains(t, gen.user, "SLOTS: 3\nLANGUAGE: Russian\n")
	assert.Contains(t, gen.user, "--- text destination=session workbench_id=0 prompt_id= budget=1000 used=40\nRun tests. Run lint.\nKeep commits small.\n--- end\n")
	assert.Contains(t, gen.user, "s1 (owner_line, workbench 1): only run the package tests\n")
	assert.NotContains(t, logs.String(), "package tests", "no owner text in logs")

	open, err := d.ListCoachProposals("open")
	require.NoError(t, err)
	require.Len(t, open, 3)

	// A second run with the same reply: the fingerprints are known, nothing new.
	in := proposeInputs()
	n, _, err = p.Run(context.Background(), in)
	require.NoError(t, err)
	assert.Zero(t, n)
}

func TestProposer_PreviewWritesNothing(t *testing.T) {
	d := openDBs(t)
	gen := &countingGen{out: fixture(t, "propose_slots.json")}
	p := &Proposer{DB: d.DB, Gen: gen, Now: func() time.Time { return sigNow }, Logger: log.New(&bytes.Buffer{}, "", 0)}

	props, _, err := p.Preview(context.Background(), proposeInputs())
	require.NoError(t, err)
	assert.Len(t, props, 3)
	open, err := d.ListCoachProposals()
	require.NoError(t, err)
	assert.Empty(t, open, "a preview stores nothing")
}

func TestChangedLines(t *testing.T) {
	removed, added := ChangedLines("Keep it short.\nUse tests.", "Keep it short.\nUse table tests.\nRun them.")
	assert.Equal(t, []string{"Use tests."}, removed)
	assert.Equal(t, []string{"Use table tests.", "Run them."}, added)

	removed, added = ChangedLines("", "Be brief.")
	assert.Empty(t, removed)
	assert.Equal(t, []string{"Be brief."}, added)

	removed, added = ChangedLines("A\nB\nC", "A\nC")
	assert.Equal(t, []string{"B"}, removed)
	assert.Empty(t, added)

	removed, added = ChangedLines("same", "same")
	assert.Empty(t, removed)
	assert.Empty(t, added)
}

// TestCoachPrompt_AllowTableMatchesGo pins coach.propose's allow-rule list to
// safeAllowVerbs and every Bash(...) example the prompt allows to SafeAllowRule:
// the prompt never teaches a rule Go refuses.
func TestCoachPrompt_AllowTableMatchesGo(t *testing.T) {
	tmpl := prompts.Defaults[prompts.CoachPropose]
	const lead = "where <command> is exactly one of: "
	i := strings.Index(tmpl, lead)
	require.GreaterOrEqual(t, i, 0, "the prompt lists the allowed commands")
	list := tmpl[i+len(lead):]
	list = list[:strings.Index(list, ".")]
	var listed []string
	for _, v := range strings.Split(list, ", ") {
		listed = append(listed, strings.TrimSpace(v))
	}
	var want []string
	for v := range safeAllowVerbs {
		want = append(want, v)
	}
	assert.ElementsMatch(t, want, listed)

	assert.True(t, SafeAllowRule("Bash(go test:*)"))
	assert.Contains(t, tmpl, "Bash(go test:*) is allowed")
	assert.False(t, SafeAllowRule("Bash(make:*)"))
	assert.Contains(t, tmpl, "Bash(make:*) is not")
	assert.NotContains(t, tmpl, "Bash(rg:*)")
}

func TestValidateAfter_AllowListMustGrow(t *testing.T) {
	cur := CurrentText{Destination: DestSettingsAllow, Text: "Bash(ls:*)\nBash(go test:*)"}
	require.Error(t, ValidateAfter(cur, "Bash(ls:*)\nBash(go test:*)\nBash(ls:*)"), "an already-listed rule is no change")
	require.NoError(t, ValidateAfter(cur, "Bash(ls:*)\nBash(go test:*)\nBash(cat:*)"))
}

// A suggestion the owner added or dismissed keeps blocking its text: a model
// proposal adding it (trimmed, case-folded) is dropped.
func TestPropose_AddedOrDismissedSuggestionTextBlocked(t *testing.T) {
	for _, status := range []string{"added", "dismissed"} {
		d := openDBs(t)
		require.NoError(t, d.UpsertInstructionSuggestion(db.InstructionSuggestion{Text: "  answer in short BULLET points. ",
			Field: db.InstructionSession, SessionCount: 3, Fingerprint: "fp"}, sigNow))
		var id int64
		require.NoError(t, d.QueryRow(`SELECT id FROM instruction_suggestions`).Scan(&id))
		require.NoError(t, d.DecideInstructionSuggestion(id, status, sigNow))
		gen := &countingGen{out: fixture(t, "propose_slots.json")}
		p := &Proposer{DB: d.DB, Gen: gen, Now: func() time.Time { return sigNow }, Logger: log.New(&bytes.Buffer{}, "", 0)}

		props, _, err := p.Preview(context.Background(), proposeInputs())
		require.NoError(t, err)
		assert.Equal(t, []string{"Three"}, titles(props), status)
	}
}

func TestKeyOf_SkillSeparatesSkillDestinations(t *testing.T) {
	assert.NotEqual(t, keyOf(DestClaudeSkillUser, 0, "", "a"), keyOf(DestClaudeSkillUser, 0, "", "b"))
	assert.Equal(t, keyOf(DestClaudeSkillUser, 0, "", "a"), keyOf(DestClaudeSkillUser, 0, "", "a"))
	assert.Equal(t, keyOf(DestSession, 0, "", "a"), keyOf(DestSession, 0, "", ""), "skill only for skill destinations")
	assert.Equal(t, keyOf(DestPromptAdd, 0, "p", "a"), keyOf(DestPromptAdd, 0, "p", ""))
	assert.Equal(t, int64(0), keyOf(DestPackOverlay, 7, "", "x").wb, "a pack overlay is global")
	assert.Equal(t, "x", keyOf(DestPackOverlay, 7, "", "x").skill)
	assert.Equal(t, "", keyOf(DestCodexSkillUser, 0, "p", "x").prompt, "prompt only for prompt additions")
	for _, d := range []string{DestClaudeSkillUser, DestCodexSkillUser, DestPackOverlay, DestCodexAgentsMDUser, DestCodexRulesAllow} {
		assert.Equal(t, int64(0), keyOf(d, 5, "", "").wb, d)
	}
}

func TestFingerprint_ExistingFormatUnchanged(t *testing.T) {
	fp, ok := fingerprint(keyOf(DestSession, 3, "", ""), "a", "a\nKeep it short.")
	require.True(t, ok)
	assert.Equal(t, "session|3|||keep it short", fp, "stored fingerprints must keep matching")
	fp, ok = fingerprint(keyOf(DestPromptAdd, 3, "p.x", ""), "a", "a\nKeep it short.")
	require.True(t, ok)
	assert.Equal(t, "prompt_addition|0|p.x||keep it short", fp)

	fp, ok = fingerprint(keyOf(DestClaudeSkillUser, 0, "", "review-pr"), "a", "a\nKeep it short.")
	require.True(t, ok)
	assert.Contains(t, fp, "|0|review-pr|")
	other, _ := fingerprint(keyOf(DestClaudeSkillUser, 0, "", "spec"), "a", "a\nKeep it short.")
	assert.NotEqual(t, fp, other, "the same edit to two skills is two edits")
}

// sessionAddReply is a weekly reply with one valid add to the global session text.
const sessionAddReply = `{"proposals":[{"title":"Short","why":"w","destination":"session","workbench_id":0,"prompt_id":"",` +
	`"kind":"add","find":"","replace":"Keep answers short.","metric":"corrections","signal":"none","evidence":["s1","s2","s3"]}]}`

func chatOpen(dests ...[2]string) []db.CoachProposal {
	var out []db.CoachProposal
	for i, d := range dests {
		out = append(out, db.CoachProposal{ID: int64(i + 1), Fingerprint: "chat" + strconv.Itoa(i), Origin: "chat",
			Destination: d[0], Skill: d[1], Status: "open"})
	}
	return out
}

func TestValidate_ChatProposalTakesNoWeeklySlot(t *testing.T) {
	in := proposeInputs()
	in.Open = chatOpen([2]string{DestClaudeSkillUser, "a"}, [2]string{DestClaudeSkillUser, "b"}, [2]string{DestCodexSkillUser, "a"})
	got, err := Validate(sessionAddReply, in)
	require.NoError(t, err)
	assert.Equal(t, []string{"Short"}, titles(got), "three open chat proposals leave every weekly slot free")
	assert.Equal(t, "", got[0].Skill)

	in.Open = append(in.Open, db.CoachProposal{ID: 9, Fingerprint: "w1", Origin: "weekly", Destination: DestChat, Status: "open"},
		db.CoachProposal{ID: 10, Fingerprint: "w2", Destination: DestProcedure, WorkbenchID: 1, Status: "open"},
		db.CoachProposal{ID: 11, Fingerprint: "w3", Destination: DestPromptAdd, PromptID: prompts.SpecReview, Status: "open"})
	got, err = Validate(sessionAddReply, in)
	require.NoError(t, err)
	assert.Empty(t, got, "three weekly proposals (\"\" origin counts as weekly) fill the slots")
}

func TestValidate_ChatProposalBlocksSameText(t *testing.T) {
	in := proposeInputs()
	in.Open = chatOpen([2]string{DestSession, ""})
	got, err := Validate(sessionAddReply, in)
	require.NoError(t, err)
	assert.Empty(t, got, "a chat proposal on the same text blocks the weekly one")
}

func TestProposer_ChatProposalsDoNotFillSlots(t *testing.T) {
	d := openDBs(t)
	gen := &countingGen{out: fixture(t, "propose_slots.json")}
	p := &Proposer{DB: d.DB, Gen: gen, Now: func() time.Time { return sigNow }}

	in := proposeInputs()
	in.Open = chatOpen([2]string{DestClaudeSkillUser, "a"}, [2]string{DestCodexSkillUser, "b"}, [2]string{DestPackOverlay, "c"})
	_, _, err := p.Run(context.Background(), in)
	require.NoError(t, err)
	assert.Equal(t, 1, gen.calls, "chat proposals take no weekly slot")
	assert.Contains(t, gen.user, "SLOTS: 3\n")
}

// signalProposal is one weekly proposal of a reply: an add to dest (global,
// empty find) citing evidence, with signal and signalArg ("-" leaves the
// signal field out).
func signalProposal(dest, replace, signal, signalArg string, evidence ...string) string {
	sig := ""
	if signal != "-" {
		sig = `"signal":` + strconv.Quote(signal) + `,"signal_arg":` + strconv.Quote(signalArg) + `,`
	}
	ev := make([]string, len(evidence))
	for i, e := range evidence {
		ev[i] = strconv.Quote(e)
	}
	return `{"title":"t ` + dest + `","why":"w","destination":"` + dest + `","workbench_id":0,"prompt_id":"",` +
		`"kind":"add","find":"","replace":` + strconv.Quote(replace) + `,"metric":"corrections",` + sig +
		`"evidence":[` + strings.Join(ev, ",") + `]}`
}

func signalReply(props ...string) string {
	return `{"proposals":[` + strings.Join(props, ",") + `]}`
}

// signalInputs is proposeInputs with a fired H1 hint (its counter is
// repeat_runs), a hint no signal counts (H2), an H6 whose counter stayed at 0
// (it fired on cache cost alone) and ten more sessions s4-s13.
func signalInputs() Inputs {
	in := proposeInputs()
	in.Signals = append(in.Signals,
		Signal{Ref: "hint:H1@wb1", Kind: KindHint, WorkbenchID: 1, Text: "go test ran 4 times", counter: "repeat_runs"},
		Signal{Ref: "hint:H2@wb1", Kind: KindHint, WorkbenchID: 1, Text: "a slow read"},
		Signal{Ref: "hint:H6@wb1", Kind: KindHint, WorkbenchID: 1, Text: "cache cost"})
	for i := 4; i <= 13; i++ {
		in.Signals = append(in.Signals, Signal{Ref: "s" + strconv.Itoa(i), Kind: KindOwnerLine, WorkbenchID: 1, Text: "x"})
	}
	return in
}

// twelveSessions is s1-s12: as many refs as a proposal stores.
func twelveSessions() []string {
	var out []string
	for i := 1; i <= maxEvidence; i++ {
		out = append(out, "s"+strconv.Itoa(i))
	}
	return out
}

var threeSessions = []string{"s1", "s2", "s3"}

func TestValidate_SignalStored(t *testing.T) {
	got, err := Validate(signalReply(signalProposal("session", "Run one package.", "repeat_runs", "", threeSessions...)), signalInputs())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "repeat_runs", got[0].Signal)
	assert.Empty(t, got[0].SignalArg)
}

func TestValidate_UnknownSignalRejected(t *testing.T) {
	got, err := Validate(signalReply(
		signalProposal("session", "Run one package.", "speed", "", threeSessions...),
		signalProposal("chat", "Answer briefly.", "interrupts", "", threeSessions...)), signalInputs())
	require.NoError(t, err)
	require.Len(t, got, 1, "the unknown signal is dropped, the next proposal kept")
	assert.Equal(t, DestChat, got[0].Destination)
	assert.Equal(t, "interrupts", got[0].Signal)
}

func TestValidate_BadSignalArgRejected(t *testing.T) {
	for _, c := range []struct{ signal, arg string }{{"denied", "git push"}, {"repeat_runs", "git"}, {"denied", strings.Repeat("a", 65)}} {
		got, err := Validate(signalReply(signalProposal("session", "Run one package.", c.signal, c.arg, threeSessions...)), signalInputs())
		require.NoError(t, err)
		assert.Empty(t, got, "%s %q", c.signal, c.arg)
	}
	got, err := Validate(signalReply(signalProposal("session", "Run one package.", "denied", "git", threeSessions...)), signalInputs())
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "denied", got[0].Signal)
	assert.Equal(t, "git", got[0].SignalArg)
}

func TestValidate_NoneWithHintEvidenceRejected(t *testing.T) {
	got, err := Validate(signalReply(signalProposal("session", "Run one package.", "none", "", "hint:H1@wb1", "s1", "s2")), signalInputs())
	require.NoError(t, err)
	assert.Empty(t, got, "a hint whose counter names a signal cannot back an unmeasured edit")

	// A counted hint past the stored evidence (the 13th ref) still counts.
	got, err = Validate(signalReply(signalProposal("session", "Run one package.", "none", "",
		append(twelveSessions(), "hint:H1@wb1")...)), signalInputs())
	require.NoError(t, err)
	assert.Empty(t, got, "every cited ref is checked, before the evidence cap")

	// A fired hint cited without its workbench part, or a hint ref naming no
	// hint, cannot back none either.
	for _, bad := range []string{"hint:H1", "hint:H1@wbX", "hint:"} {
		got, err = Validate(signalReply(signalProposal("session", "Run one package.", "none", "", "s1", "s2", "s3", bad)), signalInputs())
		require.NoError(t, err)
		assert.Empty(t, got, bad)
	}

	// A mapped hint whose counter stayed at 0 (H6 on cache cost alone) does
	// not forbid none, like an unmapped one (H2).
	for _, ev := range [][]string{threeSessions, {"ask:10#ag:1", "ask:11#bs:2", "ask:12#ck:1"},
		{"hint:H2@wb1", "s1", "s2"}, {"hint:H6@wb1", "s1", "s2"}} {
		got, err := Validate(signalReply(signalProposal("session", "Run one package.", "none", "", ev...)), signalInputs())
		require.NoError(t, err)
		require.Len(t, got, 1, ev)
		assert.Equal(t, "none", got[0].Signal)
	}
}

// Review Focus 4: a reply without a signal (an old prompt, a model that
// skipped it) writes nothing and is no error.
func TestValidate_ReplyWithoutSignalWritesNothing(t *testing.T) {
	got, err := Validate(signalReply(signalProposal("session", "Run one package.", "-", "", threeSessions...)), signalInputs())
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestSignalFits(t *testing.T) {
	byID := func(_, id string) string { return map[string]string{"T2": "denied"}[id] }
	assert.False(t, signalFits("none", []string{"s1", " hint:T2@wb12 "}, byID))
	assert.False(t, signalFits("none", []string{"hint:T2"}, byID), "no workbench part")
	assert.False(t, signalFits("none", []string{"hint:T2@wbX"}, byID), "a bad workbench part")
	assert.False(t, signalFits("none", []string{"hint:"}, byID), "a hint ref naming no hint")
	assert.True(t, signalFits("none", []string{"hint:H6@wb12", "s1"}, byID))
	assert.True(t, signalFits("denied", []string{"hint:T2@wb12", "hint:"}, byID))
	assert.True(t, signalFits("none", nil, byID))
}

func TestHintID(t *testing.T) {
	for ref, want := range map[string][2]string{"hint:T2@wb12": {"T2", "T2@wb12"}, "hint:T2": {"T2", "T2"},
		"hint:T2@wbX": {"T2", "T2"}, "hint:T2@wb007": {"T2", "T2@wb7"}, "hint:": {"", ""}, "hint:@wb1": {"", ""},
		"hint:T2@wb12:copilot": {"T2", "T2@wb12:copilot"}, "hint:T2@wb007:copilot": {"T2", "T2@wb7:copilot"},
		"hint:T2@wb12:": {"T2", "T2@wb12"}, "hint:T2@wbX:copilot": {"T2", "T2"}} {
		id, key, ok := hintID(ref)
		assert.True(t, ok, ref)
		assert.Equal(t, want, [2]string{id, key}, ref)
	}
	_, _, ok := hintID("s1")
	assert.False(t, ok)
}

// The weekly pass judges a cited hint by its own workbench: H6 fired on wb2
// only, so wb1's H6 (shown with no signal) backs none, wb2's does not, and a
// citation with no workbench, or of a workbench never shown H6, falls back to
// fired on any workbench.
func TestValidate_NoneJudgedPerWorkbench(t *testing.T) {
	in := signalInputs()
	in.Signals = append(in.Signals,
		Signal{Ref: "hint:H6@wb2", Kind: KindHint, WorkbenchID: 2, Text: "compactions", counter: "compactions"})
	for ref, keep := range map[string]bool{"hint:H6@wb1": true, "hint:H6@wb2": false, "hint:H6": false, "hint:H6@wbX": false,
		"hint:H6@wb999": false} {
		got, err := Validate(signalReply(signalProposal("session", "Run one package.", "none", "", "s1", "s2", "s3", ref)), in)
		require.NoError(t, err)
		if keep {
			assert.Len(t, got, 1, ref)
		} else {
			assert.Empty(t, got, ref)
		}
	}
}

// TestCoachPrompt_SignalsMatchGo pins coach.propose's signal list to the
// catalogue: every id the prompt names, with its label, and nothing Go refuses.
func TestCoachPrompt_SignalsMatchGo(t *testing.T) {
	tmpl := prompts.Defaults[prompts.CoachPropose]
	for _, id := range []string{"repeat_runs", "fail_streaks", "serial_subagents", "owner_wait", "compactions",
		"repeat_reads", "denied", "interrupts", "spec_findings", "none"} {
		require.True(t, agentreport.ValidSignal(id, ""), id)
		assert.Contains(t, tmpl, `"`+id+`" (`+agentreport.SignalLabel(id, "")+`)`, id)
	}
}

// The owner's ~/.claude/settings.json gets an allow rule from Claude Code's
// own hints alone: another agent's blocked or slow calls say nothing of its
// permissions. A hint given per agent has a ref of its own (hintRef), so another
// agent's cannot pass as Claude Code's.
func TestValidate_SettingsAllowNeedsItsAgentsHints(t *testing.T) {
	hint := func(id string, agents ...string) Signal {
		return Signal{Ref: "hint:" + id + "@wb1", Kind: KindHint, WorkbenchID: 1, Text: "x", counter: "denied", agents: agents}
	}
	reply := signalReply(signalProposal(DestSettingsAllow, "Bash(go test:*)", "denied", "go", "s1", "s2", "hint:T2@wb1"))
	for _, tc := range []struct {
		name  string
		hints []Signal
		kept  bool
	}{
		{"claude", []Signal{hint("T2", "claude")}, true},
		{"agent not known", []Signal{hint("T2")}, true},
		{"claude among several", []Signal{hint("T2", "claude", "codex")}, true},
		{"copilot", []Signal{hint("T2", "copilot")}, false},
		{"codex and opencode", []Signal{hint("T2", "codex", "opencode")}, false},
		{"no module registers it", []Signal{hint("T2", "someone-new")}, false},
	} {
		in := proposeInputs()
		in.Signals = append(in.Signals, tc.hints...)
		got, err := Validate(reply, in)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.kept, len(got) == 1, tc.name)
		// The same evidence still backs an edit that every agent reads.
		got, err = Validate(signalReply(signalProposal(DestSession, "Run one package.", "denied", "go", "s1", "s2", "hint:T2@wb1")), in)
		require.NoError(t, err, tc.name)
		assert.Len(t, got, 1, tc.name)
	}

	// Both agents have a T2 on the workbench: Claude Code's ref backs the edit,
	// Copilot's does not.
	both := proposeInputs()
	co := hint("T2", "copilot")
	co.Ref = "hint:T2@wb1:copilot"
	both.Signals = append(both.Signals, co, hint("T2", "claude"))
	for ref, kept := range map[string]bool{"hint:T2@wb1": true, "hint:T2@wb1:copilot": false} {
		got, err := Validate(signalReply(signalProposal(DestSettingsAllow, "Bash(go test:*)", "denied", "go", "s1", "s2", ref)), both)
		require.NoError(t, err, ref)
		assert.Equal(t, kept, len(got) == 1, ref)
	}
	// Two agents' hints of one id are one source: together they never fill
	// two of the three.
	got, err := Validate(signalReply(signalProposal(DestSession, "Run one package.", "denied", "go", "s1", "hint:T2@wb1",
		"hint:T2@wb1:copilot")), both)
	require.NoError(t, err)
	assert.Empty(t, got)

	// With enough other sources the proposal stays, without the foreign ref.
	in := proposeInputs()
	in.Signals = append(in.Signals, hint("T2", "copilot"))
	got, err = Validate(signalReply(signalProposal(DestSettingsAllow, "Bash(go test:*)", "denied", "go", "s1", "s2", "s3", "hint:T2@wb1")), in)
	require.NoError(t, err)
	require.Len(t, got, 1)
	for _, e := range got[0].Evidence {
		assert.NotEqual(t, "hint", e.Kind)
	}
}

// The evidence kind and source of a hint ref, with and without the agent
// part; rows stored before it was added keep the short form.
func TestSourceOf_HintForms(t *testing.T) {
	for ref, want := range map[string]string{"hint:T2@wb1": "hint:T2@wb1", "hint:T2@wb1:copilot": "hint:T2@wb1",
		"hint:T2@wb12:codex": "hint:T2@wb12", "hint:T2": "hint:T2"} {
		kind, src := sourceOf(ref)
		assert.Equal(t, "hint", kind, ref)
		assert.Equal(t, want, src, ref)
	}
	ev, n := chatEvidence([]string{"hint:T2@wb1", "hint:T2@wb1:copilot", "s1"})
	assert.Equal(t, 2, n)
	assert.Equal(t, []db.CoachEvidence{{Kind: "hint", Ref: "hint:T2@wb1"}, {Kind: "hint", Ref: "hint:T2@wb1:copilot"},
		{Kind: "session", Ref: "s1"}}, ev, "both stay as cited")
}

// A hint of an agent that does not store the event backs an edit no signal
// measures, beside the default agent's hint of the same id, which does not.
func TestValidate_NoneJudgedPerAgent(t *testing.T) {
	in := signalInputs()
	in.Signals = append(in.Signals,
		Signal{Ref: "hint:H6@wb2", Kind: KindHint, WorkbenchID: 2, Text: "x", counter: "compactions", agents: []string{"claude"}},
		Signal{Ref: "hint:H6@wb2:codex", Kind: KindHint, WorkbenchID: 2, Text: "y", agents: []string{"codex"}})
	for ref, keep := range map[string]bool{"hint:H6@wb2": false, "hint:H6@wb2:codex": true} {
		got, err := Validate(signalReply(signalProposal("session", "Run one package.", "none", "", "s1", "s2", "s3", ref)), in)
		require.NoError(t, err)
		assert.Equal(t, keep, len(got) == 1, ref)
	}
}

func TestChatHintSignal(t *testing.T) {
	for key, want := range map[string]string{"T2": "denied", "T2@wb1": "denied", "T2@wb1:copilot": "denied",
		"T2@wb1:codex": "", "H6@wb1": "compactions", "H6@wb1:codex": "", "H6@wb1:copilot": "", "H1@wb1:codex": "repeat_runs", "S1@wb1": "",
		"T2@wb1:nosuch": "denied", "H6@wb1:": "compactions"} {
		id, _, _ := strings.Cut(key, "@")
		assert.Equal(t, want, chatHintSignal(key, id), key)
	}
}

func TestHintRef(t *testing.T) {
	for _, tc := range []struct {
		h    agentreport.Hint
		want string
	}{
		{agentreport.Hint{ID: "T2", PerAgent: true, Agents: []string{"claude"}}, "hint:T2@wb3"},
		{agentreport.Hint{ID: "T2", PerAgent: true, Agents: []string{"copilot"}}, "hint:T2@wb3:copilot"},
		{agentreport.Hint{ID: "H1", Agents: []string{"codex"}}, "hint:H1@wb3"},
		{agentreport.Hint{ID: "H1", Agents: []string{"claude", "codex"}}, "hint:H1@wb3"},
	} {
		assert.Equal(t, tc.want, hintRef(tc.h, 3))
	}
}

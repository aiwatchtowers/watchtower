package ideas

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/instructions"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
	"watchtower/internal/textutil"
)

// consolidateOp is one registry mutation the AI proposes for a consolidate
// cycle: mint a new idea/decision (or, from chat material only, a note), or
// attach a fresh sighting to an existing registry item instead of duplicating
// it (see internal/prompts/defaults.go's defaultIdeasConsolidate).
type consolidateOp struct {
	Op        string         `json:"op"` // new_idea|new_decision|new_note|attach_mention
	Title     string         `json:"title"`
	Essence   string         `json:"essence"`
	IdeaID    int64          `json:"idea_id"`
	SimilarTo int64          `json:"similar_to"`
	Mentions  []mentionInput `json:"mentions"`
	Mention   *mentionInput  `json:"mention"`
}

// mentionInput is one sighting the AI cites, copied verbatim from a
// new-material line. The ref is validated against this run's rendered material
// before it is trusted — the model only proposes a ref, Go disposes (IDEA-02).
//
// Source is never a gate and never written as given: the authoritative source
// is whatever the run's own validRefs map recorded for that ref. A model token
// as a gate is only another way to get a legitimate sighting silently dropped,
// or (worse, before this) to write a source string outside idea_mentions'
// CHECK and abort the whole transaction. Its one use is a tiebreak: when the
// same ref was rendered under two sources (a Jira and a Linear issue sharing a
// key), a Source naming one of them picks it (mentionSources).
type mentionInput struct {
	Source string `json:"source"` // tiebreak only — see the type comment
	Ref    string `json:"ref"`
	Quote  string `json:"quote"`
	Author string `json:"author"`
	SaidAt string `json:"said_at"`
}

// consolidateResult is the structured AI response for a consolidate cycle.
// Ops is a POINTER so a syntactically-valid reply that simply omits the "ops"
// key is distinguishable from one that explicitly returns none: the former is
// a model error (it answered nothing), the latter is the ordinary "no changes
// this run" answer. Only the latter may advance the floors.
type consolidateResult struct {
	Ops *[]consolidateOp `json:"ops"`
}

// consolidateInput is the gathered, budget-capped stage-1 material for one
// consolidate cycle: the rendered "=== NEW MATERIAL ===" body, the set of
// refs it actually contains (ref -> source, "slack"|"meeting"|"gmail"|"imap"|
// "jira"|"chat"), and the per-source floor each should advance to — the
// highest id among the units this run actually consumed, never past a unit that was
// left out for lack of budget (IDEA-01). The start* fields hold the floors as
// read, so a run that consumed units without rendering any of them can still
// tell that its floors moved.
type consolidateInput struct {
	startTopicID, startStreamID, startTranscriptID, startChatID int64
	maxTopicID, maxStreamID, maxTranscriptID, maxChatID         int64
	validRefs                                                   map[string][]string // ref -> every source it was rendered under
	block                                                       string
	included                                                    int
	units                                                       []string // the ids of the included units
	// cutAtFailing: the input ends before or after a unit that has to go alone
	// (unitPlan), not at the budget.
	cutAtFailing bool
	// chatTurns is who said each rendered chat ref and when (mentionRow).
	chatTurns map[string]chatTurnMeta
	// memFloors, when set (Backfill), holds the floors this run started from
	// and is advanced in their place: the run then writes no stored floor.
	memFloors *workspaceFloors
}

// chatTurnMeta is the author ("owner"/"assistant"), created_at and rendered
// text of one rendered chat turn.
type chatTurnMeta struct{ author, saidAt, text string }

// workspaceFloors is the four workspace floors (ideas_digest_floor,
// ideas_stream_digest_floor, ideas_transcript_floor, ideas_chat_floor) as
// Backfill keeps them in memory, so a killed backfill never leaves a lowered
// floor in the DB.
type workspaceFloors struct {
	topic, stream, transcript, chat int64
}

// advanceFloors moves the run's floors to what it consumed: the stored ones
// inside tx, or the in-memory ones of a Backfill run (only once the caller's
// commit succeeded — see commitMemFloors).
func (in *consolidateInput) advanceFloors(database *db.DB, tx *sql.Tx) error {
	if in.memFloors != nil {
		return nil
	}
	if err := database.SetIdeasFloorsTx(tx, in.maxTopicID, in.maxStreamID, in.maxTranscriptID); err != nil {
		return err
	}
	return database.SetIdeasChatFloorTx(tx, in.maxChatID)
}

// commitMemFloors advances a Backfill run's in-memory floors after its apply
// committed; a no-op on the ordinary path.
func (in *consolidateInput) commitMemFloors() {
	if in.memFloors != nil {
		*in.memFloors = workspaceFloors{topic: in.maxTopicID, stream: in.maxStreamID, transcript: in.maxTranscriptID, chat: in.maxChatID}
	}
}

// floorsAdvanced reports whether this run consumed any unit at all — whether
// or not the unit produced material for the prompt.
func (in *consolidateInput) floorsAdvanced() bool {
	return in.maxTopicID != in.startTopicID ||
		in.maxStreamID != in.startStreamID ||
		in.maxTranscriptID != in.startTranscriptID ||
		in.maxChatID != in.startChatID
}

// chatQuietWindow is how long a chat message rests before the consolidator
// may mine it, so a live discussion is not mined half-way.
const chatQuietWindow = 30 * time.Minute

// chatTurnsPerRun caps the chat turns one consolidate run reads; the prompt
// budget usually stops the run well before it, and the rest waits above the
// floor for the next run.
const chatTurnsPerRun = 1000

// chatAssistantRuneCap and chatOwnerRuneCap cut one rendered chat turn: an
// assistant reply's long tail is rarely where a decision or a fact is stated,
// and a pasted block from the owner must not take the whole prompt budget.
const (
	chatAssistantRuneCap = 1500
	chatOwnerRuneCap     = 4000
	chatImageLineRuneCap = 700
	// chatImageLinesPerTurn caps the image lines one owner turn renders: a
	// turn pasting a whole album must not take the prompt budget.
	chatImageLinesPerTurn = 5
)

// transcriptRecapWaitWindow is how long a just-finished transcript is given
// a chance for its recap to land before the consolidator stops waiting and
// treats it as recap-less for real (spec §7).
const transcriptRecapWaitWindow = 48 * time.Hour

// waitingRecapWindow is the same for a recap that waits for the local model. One
// that model times out on every day would hold the later meetings for ever.
const waitingRecapWindow = 30 * 24 * time.Hour

// transcriptRecap is the subset of meeting.recap's RecapResult the
// consolidator cares about, parsed leniently from a transcript's resolved
// recap JSON (TranscriptForIdeas.RecapJSON) — a malformed or absent recap
// unmarshals to a zero value, which the caller treats as "no recap yet".
type transcriptRecap struct {
	Ideas        []string `json:"ideas"`
	KeyDecisions []string `json:"key_decisions"`
}

// runConsolidate is the ideas registry's stage-2 pass: it folds newly mined
// stage-1 material (Slack digest topics, stream_digests rows, meeting
// recaps) into the durable registry via one AI call, then applies the
// model's ops and advances the registry floors inside a single transaction —
// a failure anywhere (the AI call, the parse, or an apply write) leaves the
// registry, its mentions, and the floors untouched (IDEA-01). Returns the
// number of ideas/decisions rows created this run. A nil generator (the
// runEmailDigests/runJiraDigests precedent) is a clean no-op. It reads every
// listing unbounded (Run's ordinary daemon/incremental path); Backfill calls
// consolidate with a window instead.
// Returns the number of ideas/decisions rows created and the number of
// mentions dropped because their ref was already recorded (IDEA-05).
func (p *Pipeline) runConsolidate(ctx context.Context) (proposed, mentionsDeduped int, err error) {
	return p.consolidate(ctx, time.Time{}, time.Time{}, nil, "")
}

// consolidate is runConsolidate with an optional [from, to] window on every
// listing the pass reads (the zero value for either is unbounded) and an
// optional in-memory floor set. A backfill run passes both bounds to scope
// one pass to a slice of history — from matters only for
// ListDigestTopicIdeasAfter's lower bound (GB3: a regenerated old-period
// digest topic can carry a high id despite an old content period, and must
// not be swept into a window it predates) — and the backfill engine's drain
// loop watches mentionsDeduped to know when re-mining an already-mined
// window has stopped finding anything new. A nil mem reads and advances the
// stored floors; Backfill passes its own, which the run starts from and
// advances instead (after a committed apply), writing no stored floor. prompt,
// when non-empty, overrides the consolidate template for this call only (a
// parameter, never a field: the pipeline is shared with phaseStreamDigests).
//
// A cloud run is one call. The local model may need several, each committing its
// part of the input (consolidate_local_limit.go), so the counts can be above
// zero next to an error.
func (p *Pipeline) consolidate(ctx context.Context, from, to time.Time, mem *workspaceFloors, prompt string) (proposed, mentionsDeduped int, err error) {
	if p.generator == nil {
		return 0, 0, nil
	}

	p.countedTopics = nil
	var run localRun
	for {
		planned, local := p.planFor(ctx, prompts.IdeasConsolidate)
		in, err := p.gatherUnits(p.maxPromptChars(), from, to, mem, p.planUnits(local, &run))
		if err != nil {
			return proposed, mentionsDeduped, fmt.Errorf("gathering consolidate input: %w", err)
		}
		if in.included == 0 {
			// Nothing rendered — no AI call. But units may still have been
			// CONSUMED (empty stage-1 rows, stale recap-less transcripts, a unit
			// too big to ever fit): their floors have to land, or every future
			// run re-reads the same inert material forever.
			return proposed, mentionsDeduped, p.consumeWithoutOps(in)
		}
		if !p.begin(local, &run, in) {
			continue
		}
		created, deduped, err := p.consolidateUnits(planned, local, in, &run, prompt)
		proposed += created
		mentionsDeduped += deduped
		if err != nil {
			again, err := p.afterUnitFailure(ctx, &run, in, err)
			if err != nil {
				p.cutShort(&run, in, err)
				return proposed, mentionsDeduped, err
			}
			if again {
				continue
			}
		} else {
			run.worked = max(run.worked, in.included)
		}
		if run.finish(in) {
			if mem == nil {
				p.unitBatch = 0
			}
			return proposed, mentionsDeduped, nil
		}
	}
}

// consumeWithoutOps moves the floors past an input that brings no ops.
func (p *Pipeline) consumeWithoutOps(in *consolidateInput) error {
	if err := persistFloorsOnly(p.db, in); err != nil {
		return err
	}
	in.commitMemFloors()
	return nil
}

// consolidateUnits is one call: it asks the model about the gathered input and
// applies its ops. ctx and local are the input's plan (planFor). run says how
// far the registry of a local prompt is cut, and learns its size and whether it
// could fit uncut.
func (p *Pipeline) consolidateUnits(ctx context.Context, local bool, in *consolidateInput, run *localRun, prompt string) (proposed, mentionsDeduped int, err error) {
	registry, err := p.db.ListIdeasForPrompt()
	if err != nil {
		return 0, 0, fmt.Errorf("listing registry for prompt: %w", err)
	}
	callCtx := digest.WithSource(ctx, prompts.IdeasConsolidate)
	run.registrySize = len(registry)
	fullSection := registrySection(registry)
	section := fullSection
	if local && run.registryStep > 0 {
		registry = registry[:registryEntries(len(registry), run.registryStep)] // the newest: the listing starts with them
		section = shortRegistrySection(registry)
		callCtx = localonly.WithShortened(callCtx)
	}

	tmpl := p.getPrompt(prompts.IdeasConsolidate, prompt)
	system := fmt.Sprintf(tmpl, prompts.Directive(p.language()))
	prefs := buildPreferencesBlock(p.db)
	userMsg := buildConsolidateUserMessage(section, prefs, in.block)

	reply, usage, _, err := p.generator.Generate(callCtx, system, userMsg, "")
	localonly.NoteCall(ctx, p.db, p.logf, prompts.IdeasConsolidate, err)
	p.accumulateUsage(usage)
	if err != nil {
		if localonly.OverLimit(err, system, buildConsolidateUserMessage(fullSection, prefs, "")) {
			run.titlesOnly = true
		}
		return 0, 0, fmt.Errorf("consolidate AI call: %w", err)
	}

	ops, err := parseConsolidateReply(reply)
	if err == nil && local && in.citesOnlyInvented(ops) {
		err = errNothingShownCited
	}
	if err != nil {
		return 0, 0, p.localBadReply(ctx, prompts.IdeasConsolidate, local, err)
	}

	// Parsing succeeded — only now do we start mutating (compose.go:123
	// parse-before-mutate precedent).
	shownIDs := make(map[int64]bool, len(registry))
	for _, idea := range registry {
		shownIDs[idea.ID] = true
	}

	proposed, refsRejected, mentionsDeduped, err := applyConsolidateOps(p.db, ops, shownIDs, in)
	if err != nil {
		return 0, 0, err
	}
	in.commitMemFloors()
	p.clearLocalUnits(in)
	if refsRejected > 0 {
		p.refsRejected += refsRejected
		p.logf("ideas: consolidate dropped %d invented ref(s)", refsRejected)
	}
	if mentionsDeduped > 0 {
		p.logf("ideas: consolidate deduped %d already-mined mention(s)", mentionsDeduped)
	}
	return proposed, mentionsDeduped, nil
}

func parseConsolidateReply(reply string) ([]consolidateOp, error) {
	raw, err := prompts.ExtractJSONObject(reply)
	if err != nil {
		return nil, fmt.Errorf("extracting consolidate JSON: %w", err)
	}
	var res consolidateResult
	if err := json.Unmarshal([]byte(raw), &res); err != nil {
		return nil, fmt.Errorf("parsing consolidate JSON: %w", err)
	}
	if res.Ops == nil {
		// Valid JSON that answers nothing is a model failure, not an empty
		// verdict — treat it exactly like malformed JSON: no commit, no floor
		// advance, so the material comes back next run.
		return nil, fmt.Errorf("consolidate reply has no \"ops\" key")
	}
	return *res.Ops, nil
}

// maxPromptChars returns the configured input-assembly budget, falling back
// to the documented default when cfg is nil or unset (a zero budget would
// otherwise exclude every unit, breaking every run).
func (p *Pipeline) maxPromptChars() int {
	if p.cfg != nil && p.cfg.Ideas.MaxPromptChars > 0 {
		return p.cfg.Ideas.MaxPromptChars
	}
	return config.DefaultIdeasMaxPromptChars
}

// gatherConsolidateInput reads the four registry floors, lists everything
// past them (and, when to is non-zero, at or before it — plus, when from is
// non-zero, at or after it, digest topics only — see GB3), and renders a
// budget-capped "=== NEW MATERIAL ===" body in deterministic order — Slack
// digest topics, then stream digests (Gmail/Jira), then meeting transcripts,
// then AI chat turns (past chatQuietWindow, and at or before to) — appending
// whole units until maxChars is spent. Once a unit doesn't fit,
// consumption stops entirely (no smaller later unit is smuggled in out of
// order), so each source's floor advances only past the units this run
// actually included; a source that contributed nothing keeps its old floor
// (IDEA-01). mem, when non-nil (Backfill), replaces the stored floors as the
// starting point and is what the run advances.
func (p *Pipeline) gatherConsolidateInput(maxChars int, from, to time.Time, mem *workspaceFloors) (*consolidateInput, error) {
	return p.gatherUnits(maxChars, from, to, mem, unitPlan{})
}

// gatherUnits is gatherConsolidateInput under a plan for the local model.
func (p *Pipeline) gatherUnits(maxChars int, from, to time.Time, mem *workspaceFloors, plan unitPlan) (*consolidateInput, error) {
	var topicFloor, streamFloor, transcriptFloor, chatFloor int64
	if mem != nil {
		topicFloor, streamFloor, transcriptFloor, chatFloor = mem.topic, mem.stream, mem.transcript, mem.chat
	} else {
		var err error
		topicFloor, streamFloor, transcriptFloor, err = p.db.GetIdeasFloors()
		if err != nil {
			return nil, fmt.Errorf("getting ideas floors: %w", err)
		}
		chatFloor, err = p.db.GetIdeasChatFloor()
		if err != nil {
			return nil, fmt.Errorf("getting ideas chat floor: %w", err)
		}
	}
	fromUnix, toUnix, toISO := consolidateWindowBounds(from, to)

	topics, err := p.db.ListDigestTopicIdeasAfter(topicFloor, fromUnix, toUnix)
	if err != nil {
		return nil, fmt.Errorf("listing digest topic ideas: %w", err)
	}
	streams, err := p.db.ListStreamDigestsAfter(streamFloor, toISO)
	if err != nil {
		return nil, fmt.Errorf("listing stream digests: %w", err)
	}
	transcripts, err := p.db.ListTranscriptsForIdeasAfter(transcriptFloor, toISO)
	if err != nil {
		return nil, fmt.Errorf("listing transcripts for ideas: %w", err)
	}
	chatCutoff := time.Now().Add(-chatQuietWindow)
	if !to.IsZero() && to.Before(chatCutoff) {
		chatCutoff = to
	}
	chatTurns, err := p.db.ListChatTurnsForIdeas(chatFloor, chatCutoff.UTC().Format(time.RFC3339), chatTurnsPerRun)
	if err != nil {
		return nil, fmt.Errorf("listing chat turns for ideas: %w", err)
	}

	in := &consolidateInput{
		startTopicID: topicFloor, startStreamID: streamFloor, startTranscriptID: transcriptFloor, startChatID: chatFloor,
		maxTopicID: topicFloor, maxStreamID: streamFloor, maxTranscriptID: transcriptFloor, maxChatID: chatFloor,
		validRefs: map[string][]string{}, memFloors: mem,
	}
	m := newMaterialAssembler(p, in, maxChars, plan)
	if err := m.addTopics(topics); err != nil {
		return nil, err
	}
	m.addStreams(streams)
	if err := m.addTranscripts(transcripts); err != nil {
		return nil, err
	}
	m.addChatTurns(chatTurns)

	in.block = m.b.String()
	return in, nil
}

// consolidateWindowBounds converts gatherConsolidateInput's optional
// [from, to] time.Time window (GB3: from matters only for
// ListDigestTopicIdeasAfter's lower bound) into the unix/ISO forms its
// three listing calls each need — split out to keep gatherConsolidateInput
// itself down to "read floors, list, delegate, done".
func consolidateWindowBounds(from, to time.Time) (fromUnix, toUnix int64, toISO string) {
	if !from.IsZero() {
		fromUnix = from.Unix()
	}
	if !to.IsZero() {
		toUnix = to.Unix()
		toISO = to.UTC().Format(time.RFC3339)
	}
	return fromUnix, toUnix, toISO
}

// materialAssembler accumulates gatherConsolidateInput's budget-capped
// "=== NEW MATERIAL ===" body across all three sources (Slack digest
// topics, then stream digests, then meeting transcripts, in that
// deterministic order) — split out of gatherConsolidateInput itself to keep
// each piece's own branching small. Once a unit doesn't fit, consumption
// stops entirely (no smaller later unit is smuggled in out of order), so
// each source's floor advances only past the units this run actually
// included; a source that contributed nothing keeps its old floor
// (IDEA-01).
type materialAssembler struct {
	p        *Pipeline
	in       *consolidateInput
	b        strings.Builder
	maxChars int
	budget   int
	stopped  bool
	plan     unitPlan
}

func newMaterialAssembler(p *Pipeline, in *consolidateInput, maxChars int, plan unitPlan) *materialAssembler {
	return &materialAssembler{p: p, in: in, maxChars: maxChars, budget: maxChars, plan: plan}
}

// include appends a rendered unit if it still fits the budget. An empty
// unit (a stage-1 row that ended up with no surviving candidates) costs
// nothing and is always "included" for floor-advancement purposes. A unit
// bigger than the WHOLE budget can never fit in any run, so it is skipped
// and consumed rather than left wedging the floor forever. Once stopped is
// set it stays set: no later, possibly-smaller unit is allowed to jump the
// queue. The plan for the local model stops the input early in the same way, and
// a unit it passes over is consumed like an oversized one.
func (m *materialAssembler) include(id, unit string, refs map[string]string) bool {
	if unit == "" {
		return true
	}
	if m.stopped {
		return false
	}
	if len(unit) > m.maxChars {
		m.p.logf("ideas: consolidate skipping oversized unit %s (%d chars > %d budget)", id, len(unit), m.maxChars)
		return true
	}
	if m.plan.skipped != nil && m.plan.skipped(id) {
		return true
	}
	if len(unit) > m.budget || (m.plan.limit > 0 && m.in.included == m.plan.limit) {
		m.stopped = true
		return false
	}
	if m.plan.failing[id] {
		m.stopped, m.in.cutAtFailing = true, true
		if m.in.included > 0 {
			return false
		}
	}
	m.b.WriteString(unit)
	m.budget -= len(unit)
	m.in.included++
	m.in.units = append(m.in.units, id)
	for ref, src := range refs {
		m.in.addValidRef(ref, src)
	}
	return true
}

// addValidRef records that ref was rendered under src. A ref rendered under
// two sources (the same issue key in a Jira and a Linear stream) keeps both,
// so neither overwrites the other's provenance (IDEA-02).
func (in *consolidateInput) addValidRef(ref, src string) {
	if !slices.Contains(in.validRefs[ref], src) {
		in.validRefs[ref] = append(in.validRefs[ref], src)
	}
}

// mentionSources returns the sources a cited ref resolves to: none for an
// invented ref; its one source when unambiguous; for a ref rendered under
// several sources, the one the model named when it names one of them, else all
// of them (each is a real sighting the model was shown).
func (in *consolidateInput) mentionSources(m mentionInput) []string {
	srcs := in.validRefs[m.Ref]
	if len(srcs) > 1 {
		for _, s := range srcs {
			if strings.EqualFold(s, strings.TrimSpace(m.Source)) {
				return []string{s}
			}
		}
	}
	return srcs
}

// mentionRow is the idea_mentions row for one validated sighting. For a chat
// ref the author, said_at and quote come from the rendered turn itself
// ("owner" or "assistant", its created_at, the turn text as rendered) — the
// model's values are never trusted there: a chat line shows neither author
// nor time, and a model-written quote must never become stored text that
// reads as someone's words (ask #516).
func (in *consolidateInput) mentionRow(src string, m mentionInput) db.IdeaMention {
	row := db.IdeaMention{Source: src, Ref: m.Ref, Quote: m.Quote, Author: m.Author, SaidAt: m.SaidAt}
	if src == "chat" {
		turn := in.chatTurns[m.Ref]
		row.Author, row.SaidAt, row.Quote = turn.author, turn.saidAt, turn.text
	}
	return row
}

// addTopics is materialAssembler's Slack-digest-topics pass. It is the only
// pass that can fail: rendering a topic reads the messages table to verify
// each candidate's ts (IDEA-02), and that read failing is an infrastructure
// error the whole run must surface rather than silently render a topic as
// candidate-less.
func (m *materialAssembler) addTopics(topics []db.DigestTopicForIdeas) error {
	for _, t := range topics {
		unit, refs, err := m.p.renderTopicUnit(t)
		if err != nil {
			return err
		}
		if !m.include(fmt.Sprintf("digest topic %d", t.TopicID), unit, refs) {
			return nil
		}
		m.in.maxTopicID = t.TopicID
	}
	return nil
}

// addStreams is materialAssembler's stream-digests (Gmail/Jira) pass.
func (m *materialAssembler) addStreams(streams []db.StreamDigest) {
	for _, s := range streams {
		unit, refs := m.p.renderStreamUnit(s)
		if !m.include(fmt.Sprintf("stream digest %d", s.ID), unit, refs) {
			return
		}
		m.in.maxStreamID = s.ID
	}
}

// addTranscripts is materialAssembler's meeting-transcripts pass: a
// recap-less transcript is skipped-and-counted (free) once it's no longer
// recent enough to still be waiting on its recap (spec §7); a still-recent
// one stops the pass entirely, giving the recap a chance to arrive next run.
// So does an older one whose recap waits for the local model (recapWaits).
func (m *materialAssembler) addTranscripts(transcripts []db.TranscriptForIdeas) error {
	for _, t := range transcripts {
		recap := parseTranscriptRecap(t.RecapJSON)
		if len(recap.Ideas) == 0 && len(recap.KeyDecisions) == 0 {
			if createdWithin(t.CreatedAt, transcriptRecapWaitWindow) {
				return nil
			}
			if waits, err := m.recapWaits(t); err != nil || waits {
				return err
			}
			m.in.maxTranscriptID = t.ID
			continue
		}
		unit, refs := renderTranscriptUnit(t, recap)
		if !m.include(fmt.Sprintf("transcript %d", t.ID), unit, refs) {
			return nil
		}
		m.in.maxTranscriptID = t.ID
	}
	return nil
}

// recapWaits reports whether the recap of a recording past
// transcriptRecapWaitWindow is still to come: its meeting.recap row waits, and
// the daemon makes it (phaseWaitingRecaps), through the cloud once Meetings are
// no longer ticked. A recap given up on has no such row. A recording older than
// waitingRecapWindow is passed all the same.
func (m *materialAssembler) recapWaits(t db.TranscriptForIdeas) (bool, error) {
	waits, err := m.p.db.IsTranscriptWaiting(prompts.MeetingRecap, t.ID)
	if err != nil || !waits {
		return false, err
	}
	if !createdWithin(t.CreatedAt, waitingRecapWindow) {
		m.p.logf("ideas: recording %d: its recap still waits after %v, going on without it", t.ID, waitingRecapWindow)
		return false, nil
	}
	return true, nil
}

// addChatTurns is materialAssembler's AI-chat pass. Turns arrive in id order;
// consecutive turns of one conversation share one header. An owner turn that
// is a knowledge prefix (written straight to the registry by the app) or a
// remember command (an owner instruction) is consumed without being rendered,
// as is an empty turn. The pass stops at the first turn the budget drops, so
// the chat floor only ever reaches the last rendered or skipped turn (IDEA-01).
func (m *materialAssembler) addChatTurns(turns []db.ChatTurnForIdeas) {
	var conv int64
	for _, t := range turns {
		if skipChatTurn(t) {
			if m.stopped {
				return
			}
			m.in.maxChatID = t.ID
			continue
		}
		header := t.ConversationID != conv
		before := m.in.included
		ref := fmt.Sprintf("chat:%d:%d", t.ConversationID, t.ID)
		if !m.include(fmt.Sprintf("chat message %d", t.ID), renderChatUnit(t, header), map[string]string{ref: "chat"}) {
			return
		}
		if m.in.included > before {
			conv = t.ConversationID // the header is in the block only once a unit carrying it was written
			if m.in.chatTurns == nil {
				m.in.chatTurns = map[string]chatTurnMeta{}
			}
			m.in.chatTurns[ref] = chatTurnMeta{author: chatRole(t.Role), saidAt: t.CreatedAt, text: chatTurnText(t)}
		}
		m.in.maxChatID = t.ID
	}
}

// skipChatTurn reports a turn that is consumed but never rendered: an empty
// one, or an owner turn the app already acted on (a knowledge prefix or a
// remember command).
func skipChatTurn(t db.ChatTurnForIdeas) bool {
	if strings.TrimSpace(t.Text) == "" {
		return true
	}
	if t.Role != "user" {
		return false
	}
	if _, _, ok := ParseKnowledgePrefix(t.Text); ok {
		return true
	}
	_, ok := instructions.ParseRemember(t.Text)
	return ok
}

// renderChatUnit renders one chat turn as a single line — "owner: <text>
// ref=chat:<conv>:<msg>" or "assistant: …", whitespace collapsed and cut to
// the role's rune cap — preceded, when header is set, by its conversation's
// `[chat "<title>"]` line.
func renderChatUnit(t db.ChatTurnForIdeas, header bool) string {
	var b strings.Builder
	if header {
		title := t.ConversationTitle
		if title == "" {
			title = "(untitled chat)"
		}
		fmt.Fprintf(&b, "[chat %q]\n", title)
	}
	text := chatTurnText(t)
	if chatRole(t.Role) == "owner" {
		for i, line := range t.ImageLines {
			if i == chatImageLinesPerTurn {
				text += fmt.Sprintf(" [+%d more images]", len(t.ImageLines)-i)
				break
			}
			text += " " + textutil.Truncate(strings.Join(strings.Fields(line), " "), chatImageLineRuneCap, "…]")
		}
	}
	fmt.Fprintf(&b, "%s: %s ref=chat:%d:%d\n", chatRole(t.Role), text, t.ConversationID, t.ID)
	return b.String()
}

// chatTurnText is a chat turn's typed text as the material renders it:
// whitespace collapsed and capped per speaker. It is also the stored quote of
// a chat mention (mentionRow); image descriptions (ImageLines) are rendered
// after it but never stored as the owner's words.
func chatTurnText(t db.ChatTurnForIdeas) string {
	limit := chatOwnerRuneCap
	if chatRole(t.Role) == "assistant" {
		limit = chatAssistantRuneCap
	}
	return textutil.Truncate(strings.Join(strings.Fields(t.Text), " "), limit, "…")
}

// chatRole names a chat turn's speaker as the material shows it.
func chatRole(role string) string {
	if role == "assistant" {
		return "assistant"
	}
	return "owner"
}

// persistFloorsOnly commits the floors a run advanced when it produced no
// material to send the model (every consumed unit was inert). Without this the
// same empty stream-digest rows and stale recap-less transcripts are re-read on
// every single run, forever. A run that consumed nothing writes nothing.
func persistFloorsOnly(database *db.DB, in *consolidateInput) error {
	if !in.floorsAdvanced() || in.memFloors != nil { // a Backfill run advances its in-memory floors instead
		return nil
	}
	tx, err := database.Begin()
	if err != nil {
		return fmt.Errorf("beginning ideas floor-only tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed

	if err := in.advanceFloors(database, tx); err != nil {
		return fmt.Errorf("advancing ideas floors: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing ideas floor-only advance: %w", err)
	}
	return nil
}

// renderTopicUnit renders one Slack digest topic's idea/decision candidates,
// one line each, ending in " ref=<channel_id>|<message_ts>" — the exact ref
// shape a consolidate mention must copy to survive validation. Returns ""
// when the topic carries no candidates, which ListDigestTopicIdeasAfter's
// `!= '[]'` filter catches for every row written since the digest pipeline
// started marshaling empty arrays as "[]" (marshalArray), but not for a
// legacy row that stored a bare "null" — and equally when no candidate's ts
// survived validation.
//
// Unlike a stream digest's refs (validated at stage 1) or a transcript's
// (code-constructed), a topic's message_ts is emitted by the digest model and
// can be hallucinated: a real 2026-08-10 incident had a topic citing
// 1754131080.000000 where the genuine message was 1785746329.642879, the model
// having shifted the year. So each candidate's ts is resolved against a real,
// non-deleted messages row here, at material-assembly time (IDEA-02) — an
// unresolvable one is dropped from the rendered unit AND from the run's
// valid-ref set, so the model is never shown, and can never cite, evidence
// nobody could follow. One batched db.FilterExistingMessageTS per topic does
// the resolving; the match is exact: no normalization, no prefix repair
// (MEM-13's strict-set precedent). Every drop is counted onto the pipeline
// (slackRefsDropped) as well as logged, so a caller can tell "this run mined
// no Slack ideas" apart from "this run discarded every Slack idea it had".
func (p *Pipeline) renderTopicUnit(t db.DigestTopicForIdeas) (string, map[string]string, error) {
	var ideas []digest.IdeaCandidate
	if err := json.Unmarshal([]byte(t.Ideas), &ideas); err != nil {
		p.logf("ideas: digest topic %d has unreadable ideas JSON: %v", t.TopicID, err)
	}
	var decisions []digest.Decision
	if err := json.Unmarshal([]byte(t.Decisions), &decisions); err != nil {
		p.logf("ideas: digest topic %d has unreadable decisions JSON: %v", t.TopicID, err)
	}
	if len(ideas) == 0 && len(decisions) == 0 {
		return "", nil, nil
	}

	tss := make([]string, 0, len(ideas)+len(decisions))
	for _, c := range ideas {
		tss = append(tss, c.MessageTS)
	}
	for _, c := range decisions {
		tss = append(tss, c.MessageTS)
	}
	verified, err := p.db.FilterExistingMessageTS(t.ChannelID, tss)
	if err != nil {
		// An unreachable messages table is an infrastructure failure, not a
		// verdict that every candidate is invented — fail the run and leave the
		// floors where they are (IDEA-01).
		return "", nil, fmt.Errorf("verifying slack refs for digest topic %d: %w", t.TopicID, err)
	}

	label := t.ChannelName
	if label == "" {
		label = t.ChannelID
	}
	refs := map[string]string{}
	var b strings.Builder
	dropped := 0
	for _, c := range ideas {
		if _, ok := verified[c.MessageTS]; !ok {
			dropped++
			continue
		}
		ref := t.ChannelID + "|" + c.MessageTS
		refs[ref] = "slack"
		fmt.Fprintf(&b, "[#%s] idea: %q — %s ref=%s\n", label, c.Text, c.By, ref)
	}
	for _, c := range decisions {
		if _, ok := verified[c.MessageTS]; !ok {
			dropped++
			continue
		}
		ref := t.ChannelID + "|" + c.MessageTS
		refs[ref] = "slack"
		fmt.Fprintf(&b, "[#%s] decision: %q — %s ref=%s\n", label, c.Text, c.By, ref)
	}
	if dropped > 0 && !p.countedTopics[t.TopicID] {
		if p.countedTopics == nil {
			p.countedTopics = map[int64]bool{}
		}
		p.countedTopics[t.TopicID] = true
		p.slackRefsDropped += dropped
		p.logf("ideas: digest topic %d: dropped %d unverifiable slack ref(s)", t.TopicID, dropped)
	}
	if b.Len() == 0 {
		return "", nil, nil
	}
	return b.String(), refs, nil
}

// renderStreamUnit renders one stream_digests row's (Gmail, IMAP or Jira) already
// stage-1-validated candidates, one line each. Refs come verbatim from
// topics_json (gmail:<acct>:<thread>, imap:<acct>:<uidvalidity>-<uid> or a
// bare Jira key) — no reconstruction.
// topics_json holds a bare JSON array of streamTopic (see
// runEmailDigestAccount/runJiraDigestAccount's json.Marshal(topics) — not
// wrapped in a streamTopics envelope). Returns "" for a row whose candidates
// were all stripped at stage 1 (topics_json == "[]").
func (p *Pipeline) renderStreamUnit(s db.StreamDigest) (string, map[string]string) {
	var topics []streamTopic
	if err := json.Unmarshal([]byte(s.TopicsJSON), &topics); err != nil {
		p.logf("ideas: stream digest %d has unreadable topics JSON: %v", s.ID, err)
		return "", nil
	}
	refs := map[string]string{}
	var b strings.Builder
	label := strings.ToUpper(s.Source)
	for _, topic := range topics {
		for _, c := range topic.Ideas {
			if c.Ref == "" {
				continue
			}
			refs[c.Ref] = s.Source
			fmt.Fprintf(&b, "[%s/%s] idea: %q — %s ref=%s\n", label, topic.Title, c.Text, c.Author, c.Ref)
		}
		for _, c := range topic.Decisions {
			if c.Ref == "" {
				continue
			}
			refs[c.Ref] = s.Source
			fmt.Fprintf(&b, "[%s/%s] decision: %q — %s ref=%s\n", label, topic.Title, c.Text, c.Author, c.Ref)
		}
	}
	if b.Len() == 0 {
		return "", nil
	}
	return b.String(), refs
}

// renderTranscriptUnit renders one meeting's recap ideas/decisions, one line
// each, all sharing a single ref — "transcript:<id>" — since a recap's
// ideas/key_decisions are plain strings with no per-item citation of their
// own.
func renderTranscriptUnit(t db.TranscriptForIdeas, recap transcriptRecap) (string, map[string]string) {
	ref := fmt.Sprintf("transcript:%d", t.ID)
	refs := map[string]string{ref: "meeting"}
	title := t.Title
	if title == "" {
		title = "(untitled meeting)"
	}
	var b strings.Builder
	for _, idea := range recap.Ideas {
		fmt.Fprintf(&b, "[%s] idea: %q ref=%s\n", title, idea, ref)
	}
	for _, dec := range recap.KeyDecisions {
		fmt.Fprintf(&b, "[%s] decision: %q ref=%s\n", title, dec, ref)
	}
	return b.String(), refs
}

// parseTranscriptRecap parses a transcript's resolved recap JSON leniently:
// an empty string or a malformed document both come back as the zero value,
// which the caller reads as "no recap yet" (spec §7).
func parseTranscriptRecap(raw string) transcriptRecap {
	var r transcriptRecap
	if raw == "" {
		return r
	}
	_ = json.Unmarshal([]byte(raw), &r)
	return r
}

// createdWithin reports whether createdAt is within window of now. An unparseable timestamp is treated as
// NOT recent, so a transcript the code can't date falls through to the
// skip-and-count path rather than blocking transcript consumption forever.
func createdWithin(createdAt string, window time.Duration) bool {
	t, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return false
	}
	return time.Since(t) < window
}

// buildConsolidateUserMessage assembles the consolidator's user message —
// the registry (registrySection), the owner's preferences, and the new
// material — in the section shape defaultIdeasConsolidate's own prose describes.
func buildConsolidateUserMessage(registry, prefsBlock, materialBlock string) string {
	var b strings.Builder
	b.WriteString("=== REGISTRY ===\n")
	b.WriteString(registry)

	if prefsBlock != "" {
		b.WriteString("\n\n=== OWNER PREFERENCES ===\n")
		b.WriteString(prefsBlock)
	}

	b.WriteString("\n\n=== NEW MATERIAL ===\n")
	b.WriteString(materialBlock)
	return b.String()
}

// registrySection renders the current registry as one line per item:
// "#<id> [<kind>/<status>] <title> — <essence>".
func registrySection(registry []db.Idea) string {
	if len(registry) == 0 {
		return "(empty — nothing tracked yet)"
	}
	var b strings.Builder
	for _, idea := range registry {
		fmt.Fprintf(&b, "#%d [%s/%s] %s — %s\n", idea.ID, idea.Kind, idea.Status, idea.Title, idea.Essence)
	}
	return b.String()
}

// applyConsolidateOps applies the AI's ops and advances the registry's
// floors inside a single transaction: any error rolls back every mutation
// from this pass, so a partial write can never leave the registry, its
// mentions, or the floors disagreeing with each other (IDEA-01). Returns the
// number of ideas/decisions rows created, the number of invented refs
// dropped (IDEA-02), and the number of mentions dropped because their ref
// was already recorded — re-mining already-mined material (IDEA-05). shownIDs
// are the registry items the prompt listed: an op may name only those.
func applyConsolidateOps(database *db.DB, ops []consolidateOp, shownIDs map[int64]bool, in *consolidateInput) (proposed, refsRejected, mentionsDeduped int, err error) {
	tx, err := database.Begin()
	if err != nil {
		return 0, 0, 0, fmt.Errorf("beginning consolidate apply tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed

	// mintedThisTx tracks (source, ref) mentions inserted by an EARLIER
	// new_idea/new_decision op in THIS SAME apply pass — see
	// applyNewIdeaOp's doc comment (GB6, [OWNER] confirmed 2026-08-08).
	mintedThisTx := map[string]map[string]struct{}{}

	for _, op := range ops {
		switch op.Op {
		case "new_idea", "new_decision", "new_note":
			created, rejected, deduped, aerr := applyNewIdeaOp(tx, database, op, shownIDs, in, mintedThisTx)
			refsRejected += rejected
			mentionsDeduped += deduped
			if aerr != nil {
				return proposed, refsRejected, mentionsDeduped, aerr
			}
			if created {
				proposed++
			}

		case "attach_mention":
			deduped, rejected, aerr := applyAttachMentionOp(tx, database, op, shownIDs, in)
			refsRejected += rejected
			mentionsDeduped += deduped
			if aerr != nil {
				return proposed, refsRejected, mentionsDeduped, aerr
			}
		}
	}

	if err := in.advanceFloors(database, tx); err != nil {
		return proposed, refsRejected, mentionsDeduped, fmt.Errorf("advancing ideas floors: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return proposed, refsRejected, mentionsDeduped, fmt.Errorf("committing consolidate apply: %w", err)
	}
	return proposed, refsRejected, mentionsDeduped, nil
}

// applyNewIdeaOp applies one new_idea/new_decision op inside tx (split out
// of applyConsolidateOps to keep that function's own branching down to just
// the op-kind dispatch): validates the op's mention refs against a real
// rendered candidate (IDEA-02), drops any ref already mined anywhere in
// idea_mentions (IDEA-05) — EXCEPT a ref mintedThisTx itself just inserted
// for an earlier op in this same pass, which does not count as "already
// known" (GB6, [OWNER] confirmed 2026-08-08): SQLite's same-connection reads
// see this tx's own uncommitted writes, so without that exclusion a ref
// minted by an earlier op would make a later op's IDENTICAL ref look
// pre-existing and get it dropped, even though nothing was known before
// this pass began — silently losing one of two genuinely distinct new
// ideas evidenced by the same message. A ref only ever lands in
// mintedThisTx after surviving its OWN IDEA-05 check, so by construction it
// was not pre-existing — excluding it here can never let a genuinely
// already-mined ref slip through. If anything survives both drops, creates
// the idea/decision row plus one idea_mentions row per surviving mention.
// Returns whether a row was created, the invented-ref count, the
// already-mined count, and any error.
func applyNewIdeaOp(tx *sql.Tx, database *db.DB, op consolidateOp, shownIDs map[int64]bool, in *consolidateInput, mintedThisTx map[string]map[string]struct{}) (created bool, refsRejected, mentionsDeduped int, err error) {
	kind := "idea"
	switch op.Op {
	case "new_decision":
		kind = "decision"
	case "new_note":
		kind = "note"
	}

	// First pass: drop invented refs (IDEA-02).
	type candidate struct {
		m   mentionInput
		src string
	}
	candidates := make([]candidate, 0, len(op.Mentions))
	for _, m := range op.Mentions {
		srcs := in.mentionSources(m)
		if len(srcs) == 0 {
			refsRejected++
			continue
		}
		for _, src := range srcs {
			candidates = append(candidates, candidate{m: m, src: src})
		}
	}

	// A note is a fact or state change stated in an AI chat: only chat evidence
	// may carry one, so a note citing anything else is dropped whole, its
	// non-chat refs counted as rejected — no other source's behaviour changes.
	if kind == "note" {
		nonChat := 0
		for _, c := range candidates {
			if c.src != "chat" {
				nonChat++
			}
		}
		if nonChat > 0 {
			return false, refsRejected + nonChat, mentionsDeduped, nil
		}
	}

	// Second pass: drop refs already mined before this pass began (IDEA-05)
	// — batched per source, one lookup per distinct source in this op
	// (almost always exactly one).
	refsBySrc := map[string][]string{}
	for _, c := range candidates {
		refsBySrc[c.src] = append(refsBySrc[c.src], c.m.Ref)
	}
	knownBySrc := make(map[string]map[string]int64, len(refsBySrc))
	for src, refs := range refsBySrc {
		known, kerr := database.IdeaMentionRefsKnownTx(tx, src, refs)
		if kerr != nil {
			return false, refsRejected, mentionsDeduped, fmt.Errorf("checking known mention refs: %w", kerr)
		}
		for ref := range mintedThisTx[src] {
			delete(known, ref)
		}
		knownBySrc[src] = known
	}

	valid := make([]db.IdeaMention, 0, len(candidates))
	for _, c := range candidates {
		if _, dup := knownBySrc[c.src][c.m.Ref]; dup {
			mentionsDeduped++
			continue
		}
		valid = append(valid, in.mentionRow(c.src, c.m))
	}
	if len(valid) == 0 {
		return false, refsRejected, mentionsDeduped, nil // invented (IDEA-02) or already mined (IDEA-05)
	}

	idea := db.Idea{Kind: kind, Title: op.Title, Essence: op.Essence, ChatBorn: allChat(valid)}
	switch {
	case idea.ChatBorn:
		// Evidence from AI chats only: the owner's own conversation with the
		// assistant is not yet a record, so even a decision waits for Approve.
		idea.Status = "proposed"
	case kind == "decision":
		// Decisions are a journal, not a triage queue: the decision already
		// happened, so there is nothing to approve.
		idea.Status = "active"
	}
	if shownIDs[op.SimilarTo] {
		idea.SimilarToID = sql.NullInt64{Int64: op.SimilarTo, Valid: true}
	}
	id, cerr := database.CreateIdeaTx(tx, idea)
	if cerr != nil {
		return false, refsRejected, mentionsDeduped, fmt.Errorf("creating %s: %w", kind, cerr)
	}
	for _, m := range valid {
		m.IdeaID = id
		if merr := database.InsertIdeaMentionTx(tx, m); merr != nil {
			return false, refsRejected, mentionsDeduped, fmt.Errorf("recording mention for idea %d: %w", id, merr)
		}
		if mintedThisTx[m.Source] == nil {
			mintedThisTx[m.Source] = map[string]struct{}{}
		}
		mintedThisTx[m.Source][m.Ref] = struct{}{}
	}
	return true, refsRejected, mentionsDeduped, nil
}

// allChat reports whether every mention is chat evidence (ms is never empty).
func allChat(ms []db.IdeaMention) bool {
	for _, m := range ms {
		if m.Source != "chat" {
			return false
		}
	}
	return len(ms) > 0
}

// applyAttachMentionOp applies one attach_mention op inside tx (split out of
// applyConsolidateOps, the applyNewIdeaOp precedent): resolves the target
// idea (following merged_into_id exactly one hop, read from the database: the
// prompt need not have shown the survivor, IDEA-03), validates the ref
// against a real rendered candidate (IDEA-02), and — unless the ref is
// already recorded on the TARGET specifically (IDEA-05, target-scoped by
// design — GB5, [OWNER] confirmed: attach dedup stays target-scoped, via
// db.IdeaHasMentionRefTx rather than the ref -> idea_id map
// IdeaMentionRefsKnownTx uses for clause 2, since a ref may legitimately be
// recorded on more than one idea) — inserts the mention and, if the
// target's status is not_now/dropped/rejected, flags it for review
// (IDEA-04). It never changes the target's status: in particular, evidence
// from another source never approves a chat-born item. Returns the
// already-mined count, the invented-ref count, and any error.
func applyAttachMentionOp(tx *sql.Tx, database *db.DB, op consolidateOp, shownIDs map[int64]bool, in *consolidateInput) (mentionsDeduped, refsRejected int, err error) {
	if op.Mention == nil {
		return 0, 0, nil
	}
	if !shownIDs[op.IdeaID] {
		return 0, 0, nil // hallucinated idea id — skip (compose.go merge-op precedent)
	}
	target, err := database.GetIdeaTx(tx, op.IdeaID)
	if err != nil {
		return 0, 0, err
	}
	if target == nil {
		// Deleted during the call: the whole pass rolls back and is asked again.
		return 0, 0, fmt.Errorf("attaching mention: idea %d is gone", op.IdeaID)
	}
	if target.MergedIntoID.Valid {
		merged, err := database.GetIdeaTx(tx, target.MergedIntoID.Int64)
		if err != nil {
			return 0, 0, err
		}
		if merged != nil {
			target = merged // follow merged_into_id exactly one hop
		}
	}
	srcs := in.mentionSources(*op.Mention)
	if len(srcs) == 0 {
		return 0, 1, nil
	}
	for _, src := range srcs {
		deduped, aerr := attachMentionSource(tx, database, *target, in.mentionRow(src, *op.Mention))
		if aerr != nil {
			return 0, 0, aerr
		}
		mentionsDeduped += deduped
	}
	return mentionsDeduped, 0, nil
}

// attachMentionSource attaches one (source, ref) sighting to target unless the
// target already records it (IDEA-05, target-scoped), flagging a
// not_now/dropped/rejected target for review (IDEA-04). Returns 1 when it was
// already recorded.
func attachMentionSource(tx *sql.Tx, database *db.DB, target db.Idea, mention db.IdeaMention) (int, error) {
	src := mention.Source
	dup, derr := database.IdeaHasMentionRefTx(tx, target.ID, src, mention.Ref)
	if derr != nil {
		return 0, fmt.Errorf("checking known mention ref for idea %d: %w", target.ID, derr)
	}
	if dup {
		// Already on the target idea — no new evidence, so this must not
		// resurface a not_now/dropped/rejected verdict either (IDEA-05 x
		// IDEA-04, mirroring PR #78's IDEA-02x04 finding).
		return 1, nil
	}
	mention.IdeaID = target.ID
	if merr := database.InsertIdeaMentionTx(tx, mention); merr != nil {
		return 0, fmt.Errorf("attaching mention to idea %d: %w", target.ID, merr)
	}
	if target.Status == "not_now" || target.Status == "dropped" || target.Status == "rejected" {
		reason := fmt.Sprintf("brought up again: %s %s", src, mention.Ref)
		if rerr := database.SetIdeaNeedsReviewTx(tx, target.ID, reason); rerr != nil {
			return 0, fmt.Errorf("flagging idea %d for review: %w", target.ID, rerr)
		}
	}
	return 0, nil
}

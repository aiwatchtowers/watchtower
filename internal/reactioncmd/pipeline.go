package reactioncmd

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/slack-go/slack"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/prompts"
	"watchtower/internal/tools"
)

// maxDispatchPerRun bounds the AI compose calls one Run may spend across ALL
// accounts. reactions.list has no time filter, so a poll always re-enumerates
// the owner's ~2000 most recent reactions; the ledger is what makes that cheap,
// and this budget is what keeps a burst (or a dictionary edit that re-opens an
// emoji's history) from turning into an unbounded batch of AI calls in one
// cycle. Polling every daemon cycle (the default), an over-budget backlog
// drains within a few cycles; `watchtower reaction-commands poll` is the
// owner's manual drain when that is too slow.
const maxDispatchPerRun = 25

// strandedAfter is how long a provisional ledger row may stay unfinalized
// before a poll surfaces it as `failed`. A live dispatch holds its row only for
// one compose call plus one Propose, far below this; a row older than that was
// stranded by a crash or a failed ledger write between claim and finalize.
const strandedAfter = time.Hour

// strandedDetail is the error a stranded provisional row is failed with. The
// outcome is unknown — Propose may have run — so the row is never retried.
const strandedDetail = "stranded provisional row: outcome unknown (a proposal or entity may exist — check the Actions strip); not retried to avoid a duplicate"

// dispatchBudget is one Run's shared compose allowance. It counts AI calls, not
// ledger rows: a candidate whose emoji maps to no built-in tool (or to a tool
// the registry does not hold) is recorded `skipped` before compose is reached
// and costs nothing, so it must not consume a slot. It also carries the run's
// issue-routing cache, so the tracker prefixes are read once per Run, by the
// first issue reaction that reaches compose.
type dispatchBudget struct {
	remaining int
	deferred  int
	waits     int   // commands released because the model is not available
	lastWait  error // the latest of them
	prefixes  prefixCache
}

// take claims one compose call, reporting false once the run's budget is spent.
// A refused candidate is counted as deferred and must NOT be recorded: it stays
// unseen and the next poll picks it up, which is exactly the semantics a
// transient failure already relies on (FilterUnseenReactionCommands).
func (b *dispatchBudget) take() bool {
	if b.remaining <= 0 || b.waits >= maxDispatchPerRun {
		b.deferred++
		return false
	}
	b.remaining--
	return true
}

// refund returns a slot taken for a candidate that never reached compose (its
// ledger claim failed or was lost to a concurrent poll).
func (b *dispatchBudget) refund() { b.remaining++ }

// wait returns the slot of a command that has to wait for the model: no model
// answered it. The waits have a cap of their own (take), so a model that is
// away does not make one poll walk a whole backlog.
func (b *dispatchBudget) wait(err error) {
	b.refund()
	b.waits++
	b.lastWait = err
}

// ReactionLister is the slice of the Slack client the pipeline needs: list the
// items a user reacted to. *slack.Client (internal/slack) satisfies it.
type ReactionLister interface {
	ListUserReactions(ctx context.Context, userID string) ([]slack.ReactedItem, error)
}

// Account is one connected Slack account the pipeline polls: its id, the
// owner's user id (raw or namespaced — processAccount strips it), and a lister.
type Account struct {
	AccountID int64
	OwnerID   string
	Lister    ReactionLister
}

// Pipeline detects owner reaction-commands and dispatches them as agent-actions
// through the shared tools registry. It never touches Slack write scopes and
// never posts anything back to Slack (REACT-05); the agent-action row is the
// feedback surface the Desktop reads.
type Pipeline struct {
	db          *db.DB
	cfg         *config.Config
	generator   digest.Generator
	registry    *tools.Registry
	accountsFn  func(context.Context) ([]Account, error)
	promptStore *prompts.Store
	logger      *log.Logger
	skip        func(accountID int64) bool // accounts not to poll (purged or being purged, #601); nil = none
	dispatcher  atomic.Pointer[Dispatcher] // nil = the built-in DispatchWith (SetDispatcher)
	paused      atomic.Bool                // SetDispatchPaused
	lastWait    error                      // LastWait
}

// New builds a reaction-commands pipeline. accountsFn resolves the connected
// Slack accounts (with a live client each) at run time; the generator and
// registry are shared with the rest of the daemon.
func New(database *db.DB, cfg *config.Config, gen digest.Generator, registry *tools.Registry,
	accountsFn func(context.Context) ([]Account, error), logger *log.Logger) *Pipeline {
	return &Pipeline{db: database, cfg: cfg, generator: gen, registry: registry, accountsFn: accountsFn, logger: logger}
}

// SetAccountSkip sets which accounts a poll leaves out: the daemon skips the
// accounts it is purging or has purged (#601).
func (p *Pipeline) SetAccountSkip(skip func(accountID int64) bool) { p.skip = skip }

// SetPromptStore injects the owner-customizable prompt store.
func (p *Pipeline) SetPromptStore(s *prompts.Store) { p.promptStore = s }

// Run polls every connected account's reactions.list and dispatches new
// commands, returning the count dispatched (tool dispatches only; published
// events are not counted). With events wanting slack.reaction_added it also
// publishes one event per new owner reaction; events may be nil, which
// leaves the reaction-event state untouched. One
// account's failure never blocks the others (the sync-wiring fan-out
// precedent); the first error is returned for the daemon's run stats after
// every account has been tried.
func (p *Pipeline) Run(ctx context.Context, events EventSink) (int, error) {
	p.lastWait = nil
	// A nil sink leaves the event state alone (the manual CLI poll); a sink
	// nobody listens on clears the seed stamps.
	wants := events != nil && events.Wants(automations.SlackReactionAdded)
	if events != nil && !wants {
		p.resetEventSeeds()
	}
	if !wants {
		events = nil
	}
	dict, err := p.db.ListReactionCommandMap()
	if err != nil {
		return 0, fmt.Errorf("loading reaction command map: %w", err)
	}
	if len(dict) == 0 && !wants {
		return 0, nil
	}
	accounts, err := p.accountsFn(ctx)
	if err != nil {
		return 0, fmt.Errorf("resolving reaction accounts: %w", err)
	}
	total := 0
	var firstErr error
	budget := &dispatchBudget{remaining: maxDispatchPerRun}
	for _, acct := range accounts {
		if p.skip != nil && p.skip(acct.AccountID) {
			continue
		}
		n, err := p.processAccount(ctx, acct, dict, budget, events)
		total += n
		if err != nil {
			p.logf("reaction-commands: account #%d: %v", acct.AccountID, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if p.lastWait = budget.lastWait; p.lastWait != nil {
		p.logf("reaction-commands: %d command(s) wait for the model: %v", budget.waits, p.lastWait)
	}
	if budget.deferred > 0 {
		p.logf("reaction-commands: dispatched %d, deferred %d to the next cycle (cap %d)",
			total, budget.deferred, maxDispatchPerRun)
	}
	return total, firstErr
}

// LastWait is why the last Run released commands to wait for the model, nil
// when it released none. The next poll tries them again, so it is no error of
// Run.
func (p *Pipeline) LastWait() error { return p.lastWait }

// processAccount runs one account's dictionary path (when the dictionary has
// entries) and, with a sink, its event path, over one shared reactions.list
// call (an account whose dictionary history is not yet seeded makes a second
// call once: seedAccount lists on its own). The two are independent: a
// failure in one never skips the other, and the dictionary path's error wins
// the return.
func (p *Pipeline) processAccount(ctx context.Context, acct Account, dict map[string]db.ReactionCommandMapping, budget *dispatchBudget, events EventSink) (int, error) {
	list := newReactionList(acct)
	dispatched := 0
	var cmdErr error
	if len(dict) > 0 {
		dispatched, cmdErr = p.processCommands(ctx, list, dict, budget)
	}
	if events == nil {
		return dispatched, cmdErr
	}
	if err := p.publishReactionEvents(ctx, list, events); err != nil {
		if cmdErr != nil {
			p.logf("reaction-commands: account #%d: reaction events: %v", acct.AccountID, err)
			return dispatched, cmdErr
		}
		return dispatched, fmt.Errorf("reaction events: %w", err)
	}
	return dispatched, cmdErr
}

func (p *Pipeline) processCommands(ctx context.Context, list *reactionList, dict map[string]db.ReactionCommandMapping, budget *dispatchBudget) (int, error) {
	acct := list.acct
	// An account whose history was never seeded (an install that never ran
	// `features enable` — the feature defaults to on — or a Slack account added
	// after the enable) is seeded by this poll instead of dispatched: FEAT-03's
	// "never replay history" holds by construction, not only via the enable hook.
	seeded, err := p.db.ReactionCommandsSeeded(acct.AccountID)
	if err != nil {
		return 0, err
	}
	if !seeded {
		n, err := seedAccount(ctx, p.db, acct)
		if err != nil {
			return 0, fmt.Errorf("seeding reaction history on first poll: %w", err)
		}
		p.logf("reaction-commands: account #%d polled for the first time, recorded %d pre-existing reaction(s) as seen", acct.AccountID, n)
		return 0, nil
	}
	p.failStranded(acct.AccountID)
	if p.dispatchPaused() {
		// Paused: claim nothing — no ledger row, not even a free skip, and no
		// budget — so every command stays unseen until dispatching resumes.
		return 0, nil
	}
	items, err := list.get(ctx)
	if err != nil {
		return 0, err
	}
	cands := extractOwnerReactions(items, list.rawOwner, dict, acct.AccountID)
	if len(cands) == 0 {
		return 0, nil
	}

	byKey := make(map[string]candidate, len(cands))
	owned := make([]db.OwnerReaction, 0, len(cands))
	for _, c := range cands {
		byKey[ledgerKey(c.ChannelID, c.MessageTS, c.Emoji)] = c
		owned = append(owned, db.OwnerReaction{
			AccountID: c.AccountID, ChannelID: c.ChannelID, MessageTS: c.MessageTS, Emoji: c.Emoji,
		})
	}
	// Only reactions not already in the ledger are dispatched; a transient
	// failure below releases its provisional row, so it stays unseen and
	// retries next poll.
	unseen, err := p.db.FilterUnseenReactionCommands(acct.AccountID, owned)
	if err != nil {
		return 0, fmt.Errorf("filtering reaction commands: %w", err)
	}

	dispatched := 0
	for _, u := range unseen {
		if p.dispatchOne(ctx, u, byKey[ledgerKey(u.ChannelID, u.MessageTS, u.Emoji)], budget) {
			dispatched++
		}
	}
	return dispatched, nil
}

// failStranded surfaces this account's stranded provisional rows as `failed`
// and logs each one. Best-effort: a failure here is logged and never blocks
// the poll, since a stranded row is already filtered out as seen either way.
func (p *Pipeline) failStranded(accountID int64) {
	rows, err := p.db.FailStrandedReactionCommands(accountID, time.Now().Add(-strandedAfter), strandedDetail)
	if err != nil {
		p.logf("reaction-commands: account #%d: surfacing stranded provisional rows: %v", accountID, err)
		return
	}
	for _, r := range rows {
		p.logf("reaction-commands: ERROR ledger row #%d (:%s: on %s@%s) was stranded provisional for over %s and is now failed — outcome unknown, a proposal may exist; it will not be retried",
			r.ID, r.Emoji, r.ChannelID, r.MessageTS, strandedAfter)
	}
}

// dispatchOne runs one unseen command through the ledger state machine and
// reports whether it dispatched. A side-effect-free skip is recorded terminal
// directly; anything that reaches compose/Propose first claims a provisional
// row, so the row exists BEFORE the side effect: a failed finalize can only
// strand that row (never re-dispatch), a transient failure that provably
// proposed nothing releases it for the next poll, and a failed claim
// dispatches nothing (retried next poll).
func (p *Pipeline) dispatchOne(ctx context.Context, u db.OwnerReaction, c candidate, budget *dispatchBudget) bool {
	tool, detail, ok := p.resolveTool(c)
	if !ok {
		if err := p.db.InsertReactionCommand(u, "skipped", 0, detail); err != nil {
			p.logf("reaction-commands: recording skipped outcome for :%s: (will retry next poll): %v", u.Emoji, err)
		}
		return false
	}
	// The budget is claimed HERE, past the free skips above, and refunded when
	// the claim below does not lead to the AI call — so only compose calls
	// spend a slot.
	if !budget.take() {
		return false
	}
	id, claimed, err := p.db.ClaimReactionCommand(u)
	if err != nil {
		budget.refund()
		p.logf("reaction-commands: claiming ledger row for :%s: failed, nothing dispatched, will retry next poll: %v", u.Emoji, err)
		return false
	}
	if !claimed {
		budget.refund()
		return false // a concurrent poll already holds this key
	}
	out := p.runDispatcher(ctx, p.newDispatch(c, tool, &budget.prefixes))
	switch out.Step {
	case StepRelease:
		if out.Wait != nil {
			budget.wait(out.Wait)
		}
		p.release(id, u.Emoji)
		return false
	case StepStrand:
		p.logf("reaction-commands: ERROR ledger row #%d for :%s: left provisional — whether an action was recorded is unknown; it will not be retried and surfaces as failed after %s",
			id, u.Emoji, strandedAfter)
		return false
	case StepFinalize:
	}
	status, actionID := out.Status, out.ActionID
	applied, err := p.db.FinalizeReactionCommand(id, status, actionID, out.Detail)
	switch {
	case err != nil:
		p.logf("reaction-commands: ERROR recording %s outcome (action #%d) for :%s: — ledger row #%d stays provisional; it will not re-dispatch and surfaces as failed after %s: %v",
			status, actionID, u.Emoji, id, strandedAfter, err)
	case !applied:
		p.logf("reaction-commands: ERROR ledger row #%d for :%s: was no longer provisional when its %s outcome (action #%d) arrived — the row keeps its stranded status; the outcome is known only from this line",
			id, u.Emoji, status, actionID)
	}
	return status == "dispatched"
}

// release deletes a claimed row after a transient failure that proposed
// nothing, so the next poll retries. A failed or no-op release strands the row:
// safe (no duplicate), but this reaction will not be retried.
func (p *Pipeline) release(id int64, emoji string) {
	applied, err := p.db.ReleaseReactionCommand(id)
	switch {
	case err != nil:
		p.logf("reaction-commands: ERROR releasing ledger row #%d for :%s: after a transient failure — it will NOT be retried and surfaces as failed after %s: %v", id, emoji, strandedAfter, err)
	case !applied:
		p.logf("reaction-commands: ERROR ledger row #%d for :%s: was no longer provisional when its transient failure came back — it will NOT be retried", id, emoji)
	}
}

// reactionSurface is the registry surface reaction commands propose on.
const reactionSurface = "reaction"

func ledgerKey(channelID, ts, emoji string) string {
	return channelID + "\x00" + ts + "\x00" + emoji
}

// resolveTool returns the registered tool a candidate's emoji maps to, or
// ok=false with the detail of the terminal `skipped` outcome to record — every
// check is free (no AI call, no side effect). A tool the reaction surface does
// not list is refused here, before the compose call, as Propose would.
func (p *Pipeline) resolveTool(c candidate) (tool *tools.Tool, detail string, ok bool) {
	if c.Mapping.Kind != "builtin_tool" || c.Mapping.Tool == "" {
		return nil, "emoji maps to no built-in tool", false
	}
	tool, ok = p.registry.Get(c.Mapping.Tool)
	if !ok {
		return nil, "tool not registered: " + c.Mapping.Tool, false
	}
	if !tool.VisibleOn(reactionSurface) {
		return nil, tool.Name + " is not available on the reaction surface", false
	}
	return tool, "", true
}

// newDispatch builds the Dispatch for a claimed command: it reads the
// thread once (compose grounds on it, issue routing scans it) and routes an
// issue tool to the tracker the channel's keys belong to (routeIssue) — free,
// and only for a candidate that won a budget slot and its claim.
func (p *Pipeline) newDispatch(c candidate, tool *tools.Tool, prefixes *prefixCache) Dispatch {
	var thread []string
	if c.ThreadTS != "" {
		thread = p.threadContext(c)
	}
	if isIssueTool(tool.Name) {
		tool = p.routeIssue(c, tool, prefixes, thread)
	}
	return Dispatch{
		AccountID: c.AccountID, ChannelID: c.ChannelID, MessageTS: c.MessageTS,
		ThreadTS: c.ThreadTS, Emoji: c.Emoji, Tool: tool.Name,
		c: c, tool: tool, thread: thread,
	}
}

// compose runs the one AI call that turns the reacted message into the tool's
// argument JSON. transient=true means the generator itself failed (provider
// down / timeout) and the caller should retry later rather than record a
// terminal failure; a reply that arrived but carried no JSON is terminal.
// thread is the thread's lines (threadContext); the first maxThreadLines go
// into the brief. system is the system prompt. usage is the call's (nil when
// the generator reported none).
func (p *Pipeline) compose(ctx context.Context, c candidate, tool *tools.Tool, thread []string, system string) (args json.RawMessage, usage *digest.Usage, transient bool, err error) {
	choices := p.issueChoices(tool.Name)
	threadLines := thread[:min(len(thread), maxThreadLines)]
	// The daemon runs in the owner's TZ (the create_target due precedent), so
	// time.Local is the owner's zone — both the date and the clock below are
	// the owner's, so "tomorrow" cannot straddle a UTC midnight.
	now := time.Now()
	today := now.Format("2006-01-02")
	ownerNow := now.Format("2006-01-02T15:04:05-07:00 (MST)")
	userMsg := buildComposeUserMessage(tool.Name, c, argGuide(tool.Name), threadLines, choices, today, ownerNow, prompts.Directive(p.language()))

	// A local model is held to this tool's arguments, not to any tool's.
	ctx = digest.WithReplySchema(ctx, CommandSchema(tool))
	reply, usage, _, err := p.generator.Generate(digest.WithSource(ctx, prompts.ReactionCommand), system, userMsg, "")
	// The Reactions recipe has less time than a local call may take.
	err = localonly.CutAsTimeout(err)
	localonly.NoteCall(ctx, p.db, p.logf, prompts.ReactionCommand, err)
	if err != nil {
		return nil, usage, true, err
	}
	obj, err := prompts.ExtractJSONObject(reply)
	if err != nil {
		return nil, usage, false, fmt.Errorf("no JSON object in reply: %w", err)
	}
	return json.RawMessage(obj), usage, false, nil
}

// issueChoices lists the projects (Jira) or teams (Linear) an issue tool may
// file into, for grounding; nil for any other tool. Best-effort: a read
// error composes without the list.
func (p *Pipeline) issueChoices(toolName string) []string {
	switch toolName {
	case toolJiraIssue:
		keys, err := p.db.ListSyncedJiraProjectKeys()
		if err != nil {
			p.logf("reaction-commands: listing jira projects (composing without them): %v", err)
			return nil
		}
		return keys
	case toolLinearIssue:
		teams, err := p.db.ListReactionLinearTeams()
		if err != nil {
			p.logf("reaction-commands: listing linear teams (composing without them): %v", err)
			return nil
		}
		return formatLinearTeams(teams)
	default:
		return nil
	}
}

// maxThreadLines caps the thread lines the compose brief carries.
const maxThreadLines = 10

// threadContext returns the thread's non-empty messages as "user: text"
// lines, oldest first: compose grounds on the first maxThreadLines, issue
// routing scans them all. Best-effort: any error or a message outside the
// sync window just yields a thinner brief, never a failure.
func (p *Pipeline) threadContext(c candidate) []string {
	msgs, err := p.db.GetThreadReplies(c.ChannelID, c.ThreadTS)
	if err != nil {
		p.logf("reaction-commands: thread context for :%s: unavailable (composing without it): %v", c.Emoji, err)
		return nil
	}
	var out []string
	for _, m := range msgs {
		text := strings.TrimSpace(m.Text)
		if text == "" {
			continue
		}
		out = append(out, fmt.Sprintf("%s: %s", m.UserID, text))
	}
	return out
}

// getPrompt resolves a prompt via prompts.Resolve: the store row, else the
// registered default.
func (p *Pipeline) getPrompt(id string) (string, int) {
	tmpl, version, err := prompts.Resolve(p.promptStore, id, "")
	if err != nil {
		p.logf("reactioncmd: %v — using the built-in default", err)
	}
	return tmpl, version
}

func (p *Pipeline) language() string {
	if p.cfg == nil {
		return ""
	}
	return p.cfg.Digest.Language
}

func (p *Pipeline) logf(format string, args ...any) {
	if p.logger != nil {
		p.logger.Printf(format, args...)
	}
}

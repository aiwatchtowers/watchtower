// Package daemon provides background daemon and service management capabilities.
package daemon

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gosync "sync"
	"sync/atomic"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/aiconsent"
	"watchtower/internal/automations"
	"watchtower/internal/automations/builtin"
	"watchtower/internal/briefing"
	"watchtower/internal/caldav"
	"watchtower/internal/calendar"
	"watchtower/internal/config"
	"watchtower/internal/dayplan"
	"watchtower/internal/db"
	"watchtower/internal/digest"
	"watchtower/internal/doclinks/linkscan"
	"watchtower/internal/extsync"
	"watchtower/internal/freshstart"
	"watchtower/internal/fsutil"
	"watchtower/internal/gmail"
	"watchtower/internal/guide"
	"watchtower/internal/ideas"
	"watchtower/internal/imap"
	"watchtower/internal/inbox"
	"watchtower/internal/jira"
	"watchtower/internal/kb"
	"watchtower/internal/linear"
	"watchtower/internal/media"
	"watchtower/internal/meeting"
	"watchtower/internal/memory"
	"watchtower/internal/oauthclient"

	"watchtower/internal/automations/authoring"
	"watchtower/internal/customtracks"
	"watchtower/internal/localonly"
	"watchtower/internal/logredact"
	"watchtower/internal/reactioncmd"
	"watchtower/internal/sessions"
	"watchtower/internal/sync"
	"watchtower/internal/targets"
	"watchtower/internal/tracks"
)

// DayPlanRunner is the interface the daemon uses to generate day plans and
// keep calendar items / conflicts in sync every cycle. *dayplan.Pipeline
// satisfies this interface.
type DayPlanRunner interface {
	Run(ctx context.Context, opts dayplan.RunOptions) (*db.DayPlan, error)
	DetectConflicts(ctx context.Context, userID, date string) error
	SyncCalendarItemsForDate(ctx context.Context, userID, date string) error
	AccumulatedUsage() (int, int, float64, int)
	LastPromptNote() string
}

// linearAccountSyncer is the slice of *linear.Syncer behaviour phaseLinearSync uses.
type linearAccountSyncer interface {
	Sync(ctx context.Context) (int, error)
	AccountID() int64
}

// jiraAccountSyncer is the slice of *jira.Syncer behaviour phaseJiraSync uses.
// The phase keeps it as an interface (the DayPlanRunner precedent) because the
// branch that matters — a revoked grant reaching the account row — is only
// produced by a live 401 from Atlassian, which no offline test can stage
// through the concrete Syncer.
type jiraAccountSyncer interface {
	Sync(ctx context.Context) (int, error)
	ResolveUsers(ctx context.Context, manualMap map[string]string) error
	AccountID() int64
	BoardAnalyzerUsage() (inputTokens, outputTokens, totalAPITokens int)
	FirstSyncFrom() (time.Time, bool)
	CheckDeletedIssues(ctx context.Context, now time.Time) (int, error)
	ReachedSource() bool
}

// mailSyncer is the slice of *gmail.Syncer and *imap.Syncer behaviour the
// mail sync phases and the history backfill use — an interface, like
// jiraAccountSyncer, so a test can stage a first sync without a mail server.
type mailSyncer interface {
	Sync(ctx context.Context) (int, error)
	FetchRange(ctx context.Context, from, to time.Time) (int, error)
	AccountID() int64
	FirstSyncFrom() (time.Time, bool)
}

// deletionsChecker is the optional daily source-deletions diff a mailSyncer
// may offer (*gmail.Syncer does; IMAP and test fakes need not).
type deletionsChecker interface {
	CheckDeletions(ctx context.Context, now time.Time) (int, error)
}

// The Gmail syncer must keep offering the optional check; a signature drift
// would otherwise silently drop the daily diff.
var _ deletionsChecker = (*gmail.Syncer)(nil)

// minPollInterval is the minimum allowed poll interval. Values below this
// (e.g. nanosecond-scale durations from misconfigured integer values) are
// replaced with DefaultPollInterval. Tests may lower this for fast execution.
var minPollInterval = 1 * time.Second

// maxDailyAIAttempts caps how many real (error-producing) attempts the
// day-plan, briefing, daily-rollup and people-cards phases make in one calendar day before
// backing off until the next day. A "real attempt" is one that reached the
// AI/parse/store step and failed — a benign skip (no current user yet, no
// data yet, fewer than 2 channel digests, nothing new since the last rollup)
// costs nothing and is not counted (see
// recordBriefingAttempt/recordDayPlanAttempt/recordRollupAttempt).
// Deliberately a code constant, not a config key: owner decision 9 (the
// 2026-09-13 audit fix wave) forbids a new config key for this backoff.
const maxDailyAIAttempts = 3

// Daemon runs periodic incremental syncs on a timer and after wake-from-sleep events.
type Daemon struct {
	aiWorkerPool *sessions.SessionPool
	routingJob   func(context.Context, context.Context) (context.Context, context.Context)
	routingWatch func(context.Context)

	orchestrators       []*sync.Orchestrator
	config              *config.Config
	logger              *log.Logger
	wakeCh              <-chan time.Duration // WatchWake: how long the machine slept
	triggerCh           <-chan struct{}
	automationWakeCh    <-chan struct{}                                // AutomationWakeSignal watcher (WatchAutomationWake)
	watchmanWakeCh      chan struct{}                                  // the twin's wake, ticked by every AutomationWakeSignal (forwardWakes)
	watchmanTwin        WatchmanTwin                                   // nil = the twin worker is not wired (SetWatchmanTwin)
	watchmanClose       sessionCloser                                  // the close after a merge (SetWatchmanClose); nil = none
	watchmanTwinCycle   chan struct{}                                  // each cycle's nudge to the twin worker (nudgeWatchmanTwin)
	watchmanJudge       func(ctx context.Context, now time.Time) error // nil = the goal judge is not wired (SetWatchmanJudge)
	watchmanCheckin     *CheckinDeps                                   // nil = the goal check-in is not wired (SetWatchmanCheckin)
	watchmanRelWake     chan struct{}                                  // the relevance pass's wake (wakeWatchmanRelevance)
	watchmanLines       OwnerLineSaver                                 // the owner's lines kept past their sessions (SetWatchmanTwin)
	watchmanLinesWake   chan struct{}                                  // asks for a save of what is due
	watchmanLearnWake   chan struct{}                                  // the learner's wake, ticked with watchmanWakeCh (forwardWakes)
	watchmanLearnCycle  chan struct{}                                  // each cycle's nudge to the learner (nudgeWatchmanLearner)
	watchmanLearnFailed map[int64]bool                                 // workbenches whose learner pass failed, retried next cycle (learner goroutine only)
	orchestratorRetain  time.Time                                      // the last orchestrator retention run (cycle goroutine only)
	automationScheduler AutomationRunner                               // nil = automations not wired
	automationExecutor  AutomationRunner
	automationEvents    AutomationEvents // nil = no event automations
	cycleEvents         AutomationEvents // this sync cycle's bus, nil = none (beginAutomationEvents); runSync and startupCalendarSync only
	planUsage           PlanUsageRunner  // nil = Claude plan limits not wired
	planUsageDisable    func() error
	localOutage         LocalOutageWatch                             // nil = nobody counts how long the local model is missing
	messages            MessageDeliverer                             // nil = agent messages not delivered by this daemon
	specReviewLaunch    func(ctx context.Context, askID int64) error // nil = the spec review sweep is off
	// sessionCleanup is one automatic session-cleanup pass (#2131,
	// session_cleanup.go); nil = none.
	sessionCleanup func(ctx context.Context)
	// watchmanBacktestLaunch starts a detached backtest child; nil = the weekly backtest is off.
	watchmanBacktestLaunch func(ctx context.Context, workbenchID int64) error
	pidPath                string
	db                     *db.DB
	agentLog               *agentlogdb.DB // nil = agentlog.db did not open; the analytics phase skips
	agentLogPath           string         // agentLog's file, for the move lock beside it
	digestPipe             *digest.Pipeline
	tracksPipe             *tracks.Pipeline
	peoplePipe             *guide.Pipeline
	briefingPipe           *briefing.Pipeline
	inboxPipe              *inbox.Pipeline
	ideasPipe              *ideas.Pipeline
	memoryPipe             *memory.Pipeline
	memoryOpen             func() (*memory.Pipeline, error)
	memoryOpenFailed       memoryOpenFailure // the last one recorded (recordMemoryOpenFailure)
	memoryNow              func() time.Time  // its clock, nil = time.Now; a seam for tests
	// backfillResume is where a held Gmail/Jira history-backfill chunk's
	// stage-1 drain got to, so its retry starts there (backfillStreams).
	// In memory only: a restart re-drains the chunk once. Touched only by
	// the sequential history-backfill phase.
	backfillResume   map[backfillResumeKey]time.Time
	backfillCursor   int64 // the last history-backfill row a Step got to (Runner.Cursor); in memory only
	nextStepPipe     *targets.Pipeline
	customTracksPipe *customtracks.Pipeline
	reactionCmdPipe  *reactioncmd.Pipeline
	calendarSyncers  []*calendar.Syncer
	calDAVSyncers    []*caldav.Syncer
	gmailSyncers     []mailSyncer
	imapSyncers      []mailSyncer
	jiraSyncers      []jiraAccountSyncer
	pdrAccounts      []PDRAccount        // Atlassian Personal Data Reporting (atlassian_pdr.go)
	pdrNow           func() time.Time    // its clock, nil = time.Now; a seam for tests
	pdrRetryAt       map[int64]time.Time // a failed account's next try, in memory
	pdrIncomplete    map[int64]int       // incomplete PDR runs in a row per account, in memory
	externalSync     ExternalSyncRunner
	mediaPipe        *media.Pipeline
	meetingPipe      *meeting.Pipeline
	// sweepLinkMedia is the media phase's link-row sweep; nil =
	// mediaPipe.Sweep. A seam so tests can make it fail.
	sweepLinkMedia  func(context.Context) (int64, error)
	dayPlanPipeline DayPlanRunner

	// consent reads the background-AI consent (SetConsent; nil =
	// aiconsent.Current); consentLogged is the last state consentNow saw,
	// for the once-per-change paused line. Read on the cycle's goroutine only.
	consent       aiconsent.Reader
	consentLogged aiconsent.State

	// mbMu guards what the Morning brief's gate and primitives read and write
	// (lastBriefing, the briefing/day-plan attempt counters, lastDayPlanDate,
	// briefNoDataAt, mbOwner, mbNow): a primitive runs on the script's
	// goroutine, which can outlive the slot when the executor abandons it.
	mbMu                gosync.Mutex
	briefNoDataAt       time.Time                        // when a sync brief last found no data (the no-data backoff)
	builtinsSwept       atomic.Bool                      // sweepBuiltinRuns succeeded this process
	builtinSweepMu      gosync.Mutex                     // serialises ensureBuiltinsSwept (a slot, the executor's lease check)
	markBuiltinRuns     func(now time.Time) (int, error) // nil: db.MarkInterruptedBuiltinRuns (a test fails it)
	builtins            *builtin.Runner                  // the built-ins' slot runner (SetBuiltins); nil = legacy phases
	builtinActive       map[string]bool                  // by built-in id: false = its producers run as legacy phases
	mbOwner             db.Owner                         // phaseMorningBrief's owner for this cycle (day-plan gate)
	mbNow               time.Time                        // phaseMorningBrief's clock while its slot runs; zero = time.Now
	lastJira            time.Time
	linearSyncers       []linearAccountSyncer
	purgeHold           map[purgeKey]bool // accounts purged or being purged; refreshed by phaseAccountPurge, read by the sync phases
	policySkipMu        gosync.Mutex
	policySkipping      map[string]bool // sources the last check found forbidden by policy (sourceAllowed); logs once per change
	lastLinear          time.Time
	lastPeople          time.Time // when people cards last ran (once per day)
	lastBriefing        time.Time // when briefing last ran (once per day)
	lastIdeas           time.Time // when the ideas registry last ran (throttled by ideas.mine_interval_hours); ideasMu
	ideasWaitedAt       time.Time // when an ideas run last started and had to wait for the model; ideasMu
	lastCoach           time.Time // when the agent coach last ran (weekly, no catch-up)
	lastCoachFailed     time.Time // when the coach's last run failed (retried a day later)
	lastCoachCommits    time.Time // when the coach's daily commit check last ran (in memory: a restart checks again)
	lastLLMPrune        time.Time // when phaseLLMLedger last pruned llm_calls (once per day)
	lastLocalStatePrune time.Time // when phaseLocalState last pruned ai_local_state (once per day)
	lastIdeasLockSkip   time.Time // when phaseIdeas last LOGGED a lock-held skip (GB7 — throttles the log line, not the skip itself)
	lastStreams         time.Time // when the stage-1 stream digests last ran (throttled by streams.interval_hours, decoupled from ideas.enabled)
	lastStreamsLockSkip time.Time // when phaseStreamDigests last LOGGED a lock-held skip (the lastIdeasLockSkip precedent)
	lastReactionCmd     time.Time // when phaseReactionCommands last polled reactions.list (throttled by reaction_commands.interval_hours)
	lastDayPlanDate     string    // YYYY-MM-DD of last generation, for dedup
	// waitingShown is the fingerprint Waiting for me's last succeeded slot
	// run showed, waitingSeen the one its gate read this cycle (both ""
	// until known); phaseWaitingForMe's goroutine only.
	waitingShown, waitingSeen string

	// llmRolledDay is the local YYYY-MM-DD of phaseLLMLedger's last
	// successful llm_daily rollup; the ledger prune waits for today's.
	// llmNow (nil = time.Now) and loc (nil = time.Local, the daemon's zone
	// for local days) are seams for tests.
	llmRolledDay string
	llmNow       func() time.Time
	loc          *time.Location
	// rollupMu guards lastRollup, phaseAgentAnalytics' per-workbench state
	// of the agent_log_daily rollup (in memory: a restart rolls up again,
	// which rewrites only the days whose signature changed).
	rollupMu   gosync.Mutex
	lastRollup map[int64]rollupState

	// ideasMu guards lastIdeas, ideasWaitedAt and lastIdeasLockSkip on
	// every path: the Idea finder's gate reads them on the slot's goroutine
	// and its primitive stamps them on the script's, which can outlive the
	// slot; the legacy phaseIdeas takes it too.
	ideasMu gosync.Mutex
	// tracksMu guards tracksRanAt (when tracks.extract last started, set by
	// runTracksTracked on the script's goroutine) and tracksFailedAt (a Track
	// my threads run that failed before tracks.extract ran: the gate waits
	// for digests newer than it).
	tracksMu       gosync.Mutex
	tracksRanAt    time.Time
	tracksFailedAt time.Time
	// reactionSlot carries each Reactions run's claimed command to its
	// reaction.compose primitive (one per daemon; the reaction pass).
	reactionSlot *builtin.ReactionSlot

	// Real-failure attempt budgets for day plan / briefing / daily rollup (max
	// 3/day, see maxDailyAIAttempts). Loaded from disk at daemon start
	// (loadDayPlanAttempts/loadBriefingAttempts/loadRollupAttempts) and
	// persisted after every real attempt, so an exhausted budget survives a
	// daemon restart — the flaw the bare in-memory lastDayPlanDate/lastBriefing
	// fields had. rollupAttemptDate is keyed on the UTC calendar date (not
	// local, unlike the other two) — see rollupAttemptsExhausted's doc comment.
	dayPlanAttemptDate  string // YYYY-MM-DD the counter below is for
	dayPlanAttempts     int
	briefingAttemptDate string // YYYY-MM-DD the counter below is for
	briefingAttempts    int
	rollupAttemptDate   string // YYYY-MM-DD (UTC) the counter below is for
	rollupAttempts      int
	peopleAttemptDate   string // YYYY-MM-DD the counter below is for
	peopleAttempts      int

	// mentionsBackfilled is the mentionsMark of the last mention backfill that
	// succeeded (onSlackBackfillDone); in memory only.
	mentionsBackfilled string

	// noOwnerLoggedDay maps a phase to the UTC day its "no owner identity"
	// skip line was last printed (logNoOwnerOnce).
	noOwnerLoggedDay map[string]string
	noOwnerMu        gosync.Mutex // guards noOwnerLoggedDay (a Morning brief primitive may log from the script's goroutine)

	heartbeatErrLogged atomic.Bool // one-shot latch for sync_progress.json write failures
	agentLogSkipLogged atomic.Bool // one-shot latch for the analytics phase's nil-agentlog.db skip line
	agentLogMoveLogged atomic.Bool // one-shot latch for the analytics phase's failed-move line
	// searchRebuildDiskLogged latches the search fill's not-enough-disk line:
	// logged once while the disk stays short, again after a cycle found room.
	searchRebuildDiskLogged atomic.Bool

	lockStats sql.DBStats // pool stats at the last cycle's lock sample (sampleLockStats)

	// cycleSection is the running cycle's cycleSection (runSync moves it
	// along), and fetchProgressAt (monoNow, markFetchProgress) is stamped
	// whenever its fetches move on; runLoop reads both from its own goroutine
	// to decide what a sleep or a manual trigger does to the cycle.
	cycleSection    atomic.Int32
	fetchProgressAt atomic.Int64
	loopMono        func() time.Duration // runLoop's monotonic clock, nil = time.Since(monoEpoch); a seam for tests
	// cycleEnded, a test seam, runs on the cycle's goroutine after each
	// cycle's runSync returned, so a test waits for the cycle instead of a
	// fixed run window; nil outside tests.
	cycleEnded func()
	// heartbeatBeat, a test seam, runs on the sync heartbeat's goroutine
	// after each ticker beat's write, so a test waits for beats instead of
	// sleeping through them; nil outside tests.
	heartbeatBeat func()
	// syncStartClock, a test seam, reads runSync's sync-start instant
	// (INBOX-09), so a test moves it across a sync instead of sleeping
	// through one; nil = time.Now.
	syncStartClock func() time.Time
	// slackCadences is each Slack account's adaptive cadence (slack_cadence.go),
	// by account id; in memory, so a restart runs every account at once.
	// slackCadenceBase is its level-0 interval, the loop's poll interval set
	// by Run; zero (a test driving a phase directly) makes every run due.
	// cadenceNow, a test seam, is its clock; nil = time.Now.
	slackCadences    map[int64]*slackCadence
	slackCadenceBase time.Duration
	cadenceNow       func() time.Time
	// slackTokenFreshener reads an account's token fresh (a rotated token
	// refreshed when due) for every account at the start of the Slack phase
	// (SetSlackTokenFreshener); nil = tokens are used as wired.
	slackTokenFreshener func(ctx context.Context, accountID int64) (accessToken string, err error)
	// fullWake reports the system capability bits and whether the Mac is in
	// a full wake rather than a Power Nap DarkWake (SetFullWakeProbe);
	// runLoop starts no scheduled cycle while it says no. nil = always a
	// full wake.
	fullWake func() (caps uint32, full bool)
	// accountAllowed is the policy's per-account verdict
	// (SetAccountSyncAllowed); nil allows every account. accountSkipping
	// holds the accounts the last check found stopped (logs once per change).
	accountAllowed  func(source string, id int64) bool
	accountSkipping map[purgeKey]bool

	// watchmanUpkeep is phaseWatchmanUpkeep's state (watchman_upkeep.go).
	watchmanUpkeep watchmanUpkeepState

	// syncPaused reports whether sync is paused (SetSyncPaused): the owner's
	// pause or --no-sync. nil = never.
	syncPaused func() bool

	// aoh is the always-on hub's writer-lease gate (aoh_gate.go).
	aoh aohGate
	// held is the step of a new hold of the writer lease and the Inbox
	// rules while it lasts (lease_held.go).
	held leaseHeld
}

// New creates a Daemon. Slack orchestrators are attached separately via
// SetOrchestrators — an empty (or nil) set means Slack is not connected, in
// which case the Slack sync phase is skipped while the other source syncers
// and pipelines still run.
func New(cfg *config.Config) *Daemon {
	return &Daemon{
		config:       cfg,
		logger:       log.New(os.Stderr, "[daemon] ", log.LstdFlags),
		reactionSlot: builtin.NewReactionSlot(),
		fullWake:     alwaysFullWake,
	}
}

// alwaysFullWake is the default full-wake probe: no dark wake gate.
func alwaysFullWake() (caps uint32, full bool) { return 0, true }

// SetFullWakeProbe sets the probe runLoop asks before it starts a scheduled
// cycle (the first one, a poll tick, the end of the post-wake wait): while it
// reports a dark wake (full false), the cycle is deferred until it reports a
// full wake. caps are the raw system capability bits the dark/full log lines
// carry (powerstate.Probe). A manual trigger is never gated. The probe must
// fail open — report a full wake when it cannot tell. nil restores the
// default (always a full wake). Call it before Run.
func (d *Daemon) SetFullWakeProbe(probe func() (caps uint32, full bool)) {
	if probe == nil {
		probe = alwaysFullWake
	}
	d.fullWake = probe
}

// wakeState asks the full-wake probe; a Daemon built without New has none
// and is always in a full wake.
func (d *Daemon) wakeState() (caps uint32, full bool) {
	if d.fullWake == nil {
		return alwaysFullWake()
	}
	return d.fullWake()
}

// SetOrchestrators attaches one Slack sync orchestrator per connected account.
// An empty or nil slice disables the Slack sync phase.
func (d *Daemon) SetOrchestrators(o []*sync.Orchestrator) {
	d.orchestrators = o
}

// SetSlackTokenFreshener sets the per-cycle token read: fresh returns the
// account's current access token ("" = none), refreshing a rotated one when
// due. The Slack phase calls it for every account, due or not, and hands the
// token to the account's client.
func (d *Daemon) SetSlackTokenFreshener(fresh func(ctx context.Context, accountID int64) (string, error)) {
	d.slackTokenFreshener = fresh
}

// SetLogger replaces the daemon's logger.
func (d *Daemon) SetLogger(l *log.Logger) {
	d.logger = l
}

// SetDB sets the database for post-pipeline operations like auto-marking read status.
func (d *Daemon) SetDB(database *db.DB) {
	d.db = database
}

// SetAgentLogDB sets the agentlog.db handle the agent analytics phase
// writes to, and its file's path (the move lock sits beside it).
func (d *Daemon) SetAgentLogDB(al *agentlogdb.DB, path string) {
	d.agentLog, d.agentLogPath = al, path
}

// SetDigestPipeline sets the digest pipeline for post-sync digest generation.
func (d *Daemon) SetDigestPipeline(p *digest.Pipeline) {
	d.digestPipe = p
}

// SetTracksPipeline sets the tracks pipeline for post-digest extraction.
func (d *Daemon) SetTracksPipeline(p *tracks.Pipeline) {
	d.tracksPipe = p
}

// SetBriefingPipeline sets the daily briefing pipeline.
func (d *Daemon) SetBriefingPipeline(p *briefing.Pipeline) {
	d.briefingPipe = p
}

// SetInboxPipeline sets the inbox detection pipeline.
func (d *Daemon) SetInboxPipeline(p *inbox.Pipeline) {
	d.inboxPipe = p
}

// SetIdeasPipeline sets the ideas & decisions registry pipeline (also used
// by the independently-gated stage-1 stream digests phase, phaseStreamDigests).
func (d *Daemon) SetIdeasPipeline(p *ideas.Pipeline) {
	d.ideasPipe = p
}

// SetReactionCommandsPipeline sets the reaction-commands pipeline (owner drives
// Watchtower by reacting in Slack; gated by reaction_commands.enabled).
func (d *Daemon) SetReactionCommandsPipeline(p *reactioncmd.Pipeline) {
	if p != nil {
		p.SetAccountSkip(func(id int64) bool { return d.purgeHeld("slack", id) })
	}
	d.reactionCmdPipe = p
}

// HasIdeasPipeline reports whether an ideas.Pipeline is wired — cmd/sync.go's
// wireIdeasPipeline attaches one when either the registry consolidator
// (ideas.enabled) or the stream digests phase (streams.enabled) needs it, so
// callers can't infer "wired" from ideas.enabled alone.
func (d *Daemon) HasIdeasPipeline() bool {
	return d.ideasPipe != nil
}

// SetMemoryPipeline sets the memory consolidation pipeline (internal/memory).
// The daemon owns the run context, so the pipeline's pipeline_runs rows are
// stamped source="daemon" here regardless of how the caller constructed it.
func (d *Daemon) SetMemoryPipeline(p *memory.Pipeline) {
	if p != nil {
		p.Source = "daemon"
	}
	d.memoryPipe = p
}

// SetMemoryPipelineOpener wires a lazy constructor for the memory pipeline:
// phaseMemory calls it while no pipeline is set, so a vault that fails to
// open is retried every cycle instead of disabling Memory until a restart.
func (d *Daemon) SetMemoryPipelineOpener(open func() (*memory.Pipeline, error)) {
	d.memoryOpen = open
}

// SetNextStepPipeline sets the targets pipeline used to refresh AI next-step
// suggestions for active targets each cycle.
func (d *Daemon) SetNextStepPipeline(p *targets.Pipeline) {
	d.nextStepPipe = p
}

// SetCustomTracksPipeline sets the pipeline that scans user-authored custom
// tracks over recent cross-source activity, producing their event timelines.
// It runs BEFORE auto-track extraction so custom narratives/fingerprints are
// current when the auto splitter dedups against them.
func (d *Daemon) SetCustomTracksPipeline(p *customtracks.Pipeline) {
	d.customTracksPipe = p
}

// SetCalendarSyncers sets the per-account Google Calendar syncers — one per
// connected google_accounts row with calendar enabled and a live token
// (mirrors SetCalDAVSyncers/SetImapSyncers).
func (d *Daemon) SetCalendarSyncers(s []*calendar.Syncer) {
	d.calendarSyncers = s
}

// SetCalDAVSyncers sets the per-account CalDAV/ICS calendar syncers — one
// per connected calendar_accounts row, unlike Google Calendar's single
// syncer, since a workspace can have any number of connected calendar
// sources (mirrors SetImapSyncers).
func (d *Daemon) SetCalDAVSyncers(s []*caldav.Syncer) {
	d.calDAVSyncers = s
}

// SetGmailSyncers sets the per-account Gmail syncers — one per connected
// google_accounts row with gmail enabled and a live token (mirrors
// SetCalendarSyncers/SetImapSyncers).
func (d *Daemon) SetGmailSyncers(s []*gmail.Syncer) {
	d.gmailSyncers = make([]mailSyncer, len(s))
	for i, syncer := range s {
		d.gmailSyncers[i] = syncer
	}
}

// SetImapSyncers sets the per-account IMAP/Outlook syncers for post-sync mail
// fetch — one per connected email_accounts row, unlike Gmail's single syncer,
// since a workspace can have any number of connected mailboxes.
func (d *Daemon) SetImapSyncers(s []*imap.Syncer) {
	d.imapSyncers = make([]mailSyncer, len(s))
	for i, syncer := range s {
		d.imapSyncers[i] = syncer
	}
}

// SetJiraSyncers sets the per-account Jira syncers — one per connected,
// enabled jira_accounts row with a live token (mirrors SetCalendarSyncers/
// SetGmailSyncers). An empty or nil slice disables the Jira sync phase.
func (d *Daemon) SetJiraSyncers(s []*jira.Syncer) {
	d.jiraSyncers = make([]jiraAccountSyncer, len(s))
	for i, syncer := range s {
		d.jiraSyncers[i] = syncer
	}
}

// SetLinearSyncers sets the per-account Linear syncers — one per enabled
// linear_accounts row with a saved token. An empty or nil slice disables the
// Linear sync phase.
func (d *Daemon) SetLinearSyncers(s []*linear.Syncer) {
	d.linearSyncers = make([]linearAccountSyncer, len(s))
	for i, syncer := range s {
		d.linearSyncers[i] = syncer
	}
}

// ExternalSyncRunner is the slice of *extsync.Engine behaviour
// phaseExternalSync uses. The daemon holds ONE runner across cycles: the
// engine keeps its source-rotation state in memory.
type ExternalSyncRunner interface {
	Run(ctx context.Context) (extsync.Stats, error)
	// HasRunnable reports whether Run would sync any of srcs (an enabled
	// source whose account is wired).
	HasRunnable(srcs []db.ExtSource) bool
}

// SetExternalSync sets the external knowledge sync engine (Confluence
// spaces). nil disables the external-sync phase.
func (d *Daemon) SetExternalSync(e ExternalSyncRunner) {
	d.externalSync = e
}

// SetMediaPipeline sets the media describe pass (images become
// knowledge). nil disables the media-describe phase.
func (d *Daemon) SetMediaPipeline(p *media.Pipeline) {
	d.mediaPipe = p
}

// MediaPipeline returns the media describe pass (nil when unset), so a
// source's wiring can add its openers, resolvers and hooks.
func (d *Daemon) MediaPipeline() *media.Pipeline {
	return d.mediaPipe
}

// SetPeoplePipeline sets the people card pipeline (REDUCE phase).
func (d *Daemon) SetPeoplePipeline(p *guide.Pipeline) {
	d.peoplePipe = p
}

// SetDayPlanPipeline sets the day-plan pipeline for post-briefing generation
// and per-cycle calendar sync + conflict detection.
func (d *Daemon) SetDayPlanPipeline(p DayPlanRunner) {
	d.dayPlanPipeline = p
}

// SetPIDPath sets the path where the daemon will write its PID file.
func (d *Daemon) SetPIDPath(path string) {
	d.pidPath = path
}

// Run starts the daemon poll loop. It blocks until ctx is cancelled.
// The caller is responsible for wiring signal handling into the context.
// Each tick or wake event triggers an incremental sync.
func (d *Daemon) Run(ctx context.Context) error {
	d.setLeaseHeldContext(ctx)
	// Before anything that can call a model: an old count of the local model's
	// outage could let ticked data out.
	d.resetLocalOutage()
	// Before the PID file exists: a process that finds the daemon through it
	// may send AutomationWakeSignal at once.
	d.watchAutomationWake(ctx)
	d.installApprovalHook()
	if d.pidPath != "" {
		if err := WritePID(d.pidPath); err != nil {
			return fmt.Errorf("writing pid file: %w", err)
		}
		defer RemovePID(d.pidPath)
		// The wake watcher is installed above: advertise it — the automations
		// wake only when the scheduler and executor will run, so the CLI never
		// signals a daemon that would drop the wake (or, built before
		// automations, has no handler for it); the Watchman wake always.
		defer d.advertiseCaps()()
	}

	if d.routingWatch != nil {
		watchCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); d.routingWatch(watchCtx) }()
		defer func() { cancel(); <-done }()
	}

	pollInterval := d.config.Sync.PollInterval
	if pollInterval < minPollInterval {
		pollInterval = config.DefaultPollInterval
	}
	d.slackCadenceBase = pollInterval

	// Always watched, whatever sync.sync_on_wake says: a sleep that
	// interrupts a cycle cancels it (runLoop). Only when not already wired: a
	// test drives the loop through an injected channel.
	if d.wakeCh == nil {
		d.wakeCh = WatchWake(ctx)
	}
	// Only when not already wired: a test drives the loop through an injected
	// channel, and installing the real signal handler would replace it.
	if d.triggerCh == nil {
		d.triggerCh = WatchTrigger(ctx)
	}

	// Restore last pipeline times from disk so throttle guards survive restarts.
	d.loadLastPeople()
	d.loadLastBriefing()
	d.loadLastIdeas()
	d.loadLastCoach()
	d.loadLastStreams()
	d.loadDayPlanAttempts()
	d.loadBriefingAttempts()
	d.loadRollupAttempts()
	d.loadPeopleAttempts()
	d.reapStalePipelineRuns()
	d.sweepStaleTemp()
	d.importLegacyDraftCache()
	// Once per start, before anything syncs: a forced company bundle that
	// changed an app marks its accounts Re-login (#1887).
	d.applyForcedCompany()
	d.cleanStaleBadDrafts(time.Now())

	d.logger.Printf("daemon started, polling every %s", pollInterval)

	// Before the owner-recipe executor's own start sweep and the first slot:
	// a built-in run left running would block its slot (the executor may not
	// be wired at all).
	d.sweepBuiltinRuns()

	// Automations run beside the sync loop, not in it; stopped and reaped
	// before Run returns (and before the PID file is removed).
	stopAutomations := d.startAutomations(ctx)
	defer stopAutomations()
	// Stopped before the runners (defers run last-in first-out): it calls
	// their Wake.
	stopWakes := d.startWakeForwarder(ctx)
	defer stopWakes()
	// The twin worker, woken by the forwarder: stopped (and its deciding
	// items waited for) before the forwarder.
	stopTwin := d.startWatchmanTwin(ctx)
	defer stopTwin()
	// The goal judge, stopped (a run in hand put back) before the twin.
	stopJudge := d.startWatchmanJudge(ctx)
	defer stopJudge()
	// The goal check-in beside it: stopped (a run in hand put back, its
	// lease holding the slot) before the judge.
	stopCheckin := d.startWatchmanCheckin(ctx)
	defer stopCheckin()
	// The learner, woken with the twin: stopped (its pass ended) before the
	// twin, which it nudges when a workbench is learned.
	stopLearner := d.startWatchmanLearner(ctx)
	defer stopLearner()
	stopPlanUsage := d.startPlanUsage(ctx)
	defer stopPlanUsage()
	stopLocalOutage := d.startLocalOutage(ctx)
	defer stopLocalOutage()
	stopMessages := d.startSessionMessages(ctx)
	defer stopMessages()
	stopSessionCleanup := d.startSessionCleanup(ctx)
	defer stopSessionCleanup()

	// Calendars first on startup: a calendar sync takes seconds, while the
	// first cycle's Slack sync of a fresh install takes minutes and runSync
	// puts it ahead of the calendar phases. A daemon (re)started right after
	// a calendar connect — onboarding's finish, the Add sheet — so shows
	// events within seconds (#740). The cycle below syncs them a second time —
	// a few API calls per account, accepted on a (re)start for that latency.
	// The purge hold first (#601): a purged or half-purged account's
	// calendar must not be refilled before the first cycle's purge phase.
	d.refreshPurgeHold()
	if d.isSyncPaused() {
		d.logger.Println("sync paused: no startup calendar sync")
	} else {
		d.startupCalendarSync(ctx)
	}

	return d.runLoop(ctx, pollInterval)
}

// wakeChannel returns the wake channel or a nil channel (blocks forever) once
// the watcher has closed it.
func (d *Daemon) wakeChannel() <-chan time.Duration {
	if d.wakeCh != nil {
		return d.wakeCh
	}
	return nil
}

// triggerChannel returns the manual-trigger channel or a nil channel (blocks
// forever) when no watcher is wired — a Daemon driven directly by a test never
// installs the signal handler.
func (d *Daemon) triggerChannel() <-chan struct{} {
	if d.triggerCh != nil {
		return d.triggerCh
	}
	return nil
}

// runSync runs one cycle: the source fetches and the history backfill on
// fetchCtx, the pipelines on ctx. fetchCtx derives from ctx; runLoop cancels
// it alone (a sleep, a Sync Now restart), which stops the fetches and skips
// the pipelines but never cuts off pipelines already running — their attempt
// budgets, throttle stamps and pipeline_runs rows see a cancel only on
// shutdown. It moves d.cycleSection along for runLoop.
func (d *Daemon) runSync(ctx, fetchCtx context.Context) {
	defer d.aohCycleEnd()
	if d.routingJob != nil {
		ctx, fetchCtx = d.routingJob(ctx, fetchCtx)
	}
	// First of all: this cycle's AI usage counts the calls other processes
	// spooled since the last one.
	d.phaseLLMLedger(ctx)
	d.phaseLocalState(ctx)
	// Every cycle, before the fetches: the keep-awake hold while anything
	// is handed to Watchman, the arm sidecar, the slept-through gaps.
	d.phaseWatchmanUpkeep(ctx)
	// The twin's pass (scan, then lease) and the learner's run on their own
	// goroutines: the cycle only nudges them.
	d.nudgeWatchmanTwin()
	d.nudgeWatchmanLearner()
	d.setSection(sectionSlackFetch)
	d.markFetchProgress()
	d.sampleLockStats(fetchCtx)
	// First: schedule/cancel/run account purges (#601), so a purged account's
	// syncer is skipped this very cycle. On fetchCtx: a sleep or a restart
	// pauses a purge (it resumes next cycle); the stall clock restarts after it.
	d.phaseAccountPurge(fetchCtx)
	d.markFetchProgress()
	// Every source sync below starts after this instant, so the data the
	// inbox scans at the end of the cycle is complete up to it (INBOX-09).
	syncStart := time.Now()
	if d.syncStartClock != nil {
		syncStart = d.syncStartClock()
	}
	d.cycleEvents = d.beginAutomationEvents()
	var syncErr, inboxSyncErr error
	// The source syncs, the derive phases and the automations below are
	// lease-gated (aoh_gate.go, leaseAllows): on a linked host each asks the
	// writer lease afresh first.
	if d.leaseAllows("slack") {
		d.observePhase(fetchCtx, automations.SlackSource(d.db), func() { syncErr, inboxSyncErr = d.phaseSlackSync(fetchCtx) })
	}
	// From here a manual trigger waits for the cycle: no other fetch shows
	// progress while it runs (manualRestartAfter).
	d.setSection(sectionOtherFetch)
	d.markFetchProgress()
	// Owner commands first: the reaction poll needs only the freshly synced
	// Slack messages (thread context) and is what `Sync Now` is usually pressed
	// for, so it runs before the other source syncs (Jira alone can take
	// minutes) — never on a cancelled fetch ctx, like every pipeline.
	if fetchCtx.Err() == nil && d.leaseAllows("reaction-commands") {
		d.phaseReactionCommands(fetchCtx)
	}
	// One calendar snapshot spans both calendar phases.
	if d.leaseAllows("calendar") {
		d.observePhase(fetchCtx, automations.CalendarSource(d.db, automations.RealClock{}), func() {
			d.phaseCalendarSync(fetchCtx)
			d.markFetchProgress()
			if d.leaseAllows("caldav") {
				d.phaseCalDAVSync(fetchCtx)
			}
		})
	}
	d.markFetchProgress()
	if d.leaseAllows("gmail") {
		d.phaseGmailSync(fetchCtx)
	}
	d.markFetchProgress()
	if d.leaseAllows("imap") {
		d.phaseImapSync(fetchCtx)
	}
	d.markFetchProgress()
	if d.leaseAllows("jira") {
		d.observePhase(fetchCtx, automations.JiraSource(d.db), func() { d.phaseJiraSync(fetchCtx) })
	}
	d.markFetchProgress()
	if d.leaseAllows("linear") {
		d.phaseLinearSync(fetchCtx)
	}
	d.markFetchProgress()
	d.aohPhaseEnd() // ungated: a hand-back need not wait on it
	d.observePhase(fetchCtx, automations.ConfluenceSource(d.db), func() { d.phaseExternalSync(fetchCtx) })
	d.markFetchProgress()
	// After the Jira and Confluence syncs, so a profile they just re-wrote
	// for a closed account is erased in the same cycle (#1887 §6).
	if d.leaseAllows("atlassian-pdr") {
		d.phaseAtlassianPDR(fetchCtx)
	}
	d.markFetchProgress()
	// Lease purges are scheduled only now, after every source sync had its
	// chance to prove access this cycle (#601).
	d.phaseAccountPurgeLeases(fetchCtx, syncStart)
	// Once per cycle, also on a cancelled ctx: it only queues rows.
	d.flushAutomationEvents(syncStart)
	d.phaseAgentAnalytics(fetchCtx)
	// The source-fetch section ends here: a sleep from now on lets the
	// pipelines finish (runLoop).
	d.setSection(sectionPipelines)

	// Run pipelines even if sync had a non-fatal error (e.g. rate-limited,
	// partial fetch). The DB still has messages that need processing.
	// Only skip them when the fetches were cancelled: a sleep or a Sync Now
	// restart (a fresh cycle follows), or a shutdown.
	if fetchCtx.Err() != nil {
		d.logger.Printf("source syncs stopped by %s, skipping pipelines", fetchStopReason(fetchCtx))
		return
	}
	if syncErr != nil {
		d.logger.Printf("sync had errors, but running pipelines on existing data")
	}

	if d.leaseAllows("digests") {
		d.aiPhase(ctx, "digests", d.phaseChannelDigests)
	}
	if d.leaseAllows("unsnooze") {
		d.phaseUnsnooze()
	}
	if d.leaseAllows("approval-sweep") {
		d.phaseApprovalSweep(ctx)
	}
	d.phaseArtifactEditScrub()
	d.phaseTranscriptAudioCleanup()
	// Before the index, so this cycle's descriptions are searchable now.
	d.aiPhase(ctx, "media", d.phaseMediaDescribe)
	d.aohPhaseEnd() // ungated, and a local model takes minutes over each
	d.aiPhase(ctx, "waiting-recaps", d.phaseWaitingRecaps)
	d.phaseKnowledgeIndex(ctx)
	// Watchman's learning, profiles and weekly backtest (background AI).
	d.phaseWatchmanAI(ctx)
	// The old console chats' 14-day retention and the settle of interrupted
	// goal chat actions (both mechanical).
	d.orchestratorPhases(ctx, time.Now())
	// After the knowledge index: the fill is mechanical (no AI) and needs no
	// fresh sync — Slack sync's own writes already reach the new index
	// through the triggers — so it runs once the cycle's sync is done.
	d.phaseMessagesSearchRebuild(ctx)

	// The custom-track slot: before auto extraction so folds land.
	if d.leaseAllows("watch-slot") {
		d.phaseWatchSlot(ctx)
	}

	// Phases 2-4 run in parallel where possible:
	//   Group A: Track my threads → inject track context → Rollups
	//   Group B: People Cards (only depends on Phase 1 channel digests)
	// The consent is read once, when the group starts. Paused, People cards
	// do not start, and Track my threads skips its legacy tracks phase and
	// the rollups (before any stamp, attempt or file write); only the
	// built-in's slot runs there, gating itself (a queued Run Now still
	// runs).
	tracksCtx, peopleCtx, aiOK := ctx, ctx, d.consentNow().Allowed()
	if aiOK {
		tracksCtx = aiconsent.WithAdmitted(ctx, "phase:tracks")
		peopleCtx = aiconsent.WithAdmitted(ctx, "phase:people")
	}
	var phasesWg gosync.WaitGroup
	rollupNow := time.Now()
	// The lease is asked here, before each goroutine starts.
	if d.leaseAllows("tracks") {
		phasesWg.Go(func() { d.phaseTrackMyThreads(tracksCtx, rollupNow, aiOK) })
	}
	if aiOK && d.leaseAllows("people") {
		phasesWg.Go(func() { d.phasePeopleCards(peopleCtx) })
	}
	phasesWg.Wait()

	// Auto-mark digests and tracks as read based on Slack read cursors.
	// Runs once after all analysis phases so channel digests, rollups, and tracks
	// are all available for marking.
	if d.leaseAllows("auto-mark-read") {
		d.autoMarkRead()
	}

	if d.inboxPipe != nil {
		d.inboxPipe.SetSyncResult(syncStart, inboxSyncErr)
	}
	if d.leaseAllows("inbox") {
		d.phaseInbox(ctx)
	}
	if d.leaseAllows("waiting-for-me") {
		d.phaseWaitingForMe(ctx)
	}
	if d.leaseAllows("stream-digests") {
		d.aiPhase(ctx, "stream-digests", d.phaseStreamDigests)
	}
	if d.leaseAllows("ideas") {
		d.phaseIdeaFinder(ctx)
	}
	d.aiPhase(ctx, "memory", d.phaseMemory)
	if d.leaseAllows("next-step") {
		d.aiPhase(ctx, "next-step", d.phaseNextStep)
	}
	if d.leaseAllows("morning-brief") {
		d.phaseMorningBrief(ctx, time.Now())
	}

	// Last, and alone: it shares the digest pipeline and the ideas lock with
	// the forward phases above, so it must stay out of any parallel group.
	// It fetches, so it runs on fetchCtx: a sleep cancels it (or, detected
	// during the pipelines, skips it), while a trigger waits for it.
	// Paused, it holds whole (D12): no fetch, no row change, no strike.
	if fetchCtx.Err() == nil {
		d.setSection(sectionBackfill)
		if d.leaseAllows("history-backfill") {
			d.aiPhase(fetchCtx, "history-backfill", d.phaseHistoryBackfill)
		}
		d.setSection(sectionPipelines)
	}
	d.aohPhaseEnd() // the ungated tail: a hand-back need not wait on it
	d.coachPhases(ctx)
	d.phaseSpecReviewSweep(ctx)
}

// sampleLockStats writes this cycle's WAL and connection-pool wait sample to
// the lock-metrics sink (db.SampleLockStats). Never on a cancelled ctx.
func (d *Daemon) sampleLockStats(ctx context.Context) {
	if d.db == nil || ctx.Err() != nil {
		return
	}
	d.lockStats = d.db.SampleLockStats(ctx, d.lockStats)
}

// pipelineRunStats are the bookkeeping metrics recorded for a daemon-managed
// pipeline run. Period bounds (pFrom/pTo) are only set by tracks.
type pipelineRunStats struct {
	items    int
	inTok    int
	outTok   int
	cost     float64
	totalAPI int
	pFrom    *float64
	pTo      *float64
	err      error
}

// trackedPipelineRun creates a pipeline_runs row, runs the work closure, then
// records the completion. fn always runs (even when DB is unavailable) so the
// caller sees consistent semantics. Idempotent on CreatePipelineRun failure.
func (d *Daemon) trackedPipelineRun(name string, fn func() pipelineRunStats) {
	if d.db == nil {
		fn()
		return
	}
	runID, err := d.db.CreatePipelineRun(name, "daemon", "auto")
	if err != nil {
		d.logger.Printf("pipeline_runs: %s run not recorded: %v", name, err)
	}
	stats := fn()
	if runID <= 0 {
		return
	}
	errMsg := ""
	switch {
	case errors.Is(stats.err, aiconsent.ErrPaused):
		// Refused by the backstop: a skip, not a failure.
		d.logger.Printf("%s: skipped: background AI is paused", name)
	case stats.err != nil:
		errMsg = logredact.Full(stats.err)
	}
	if err := d.db.CompletePipelineRun(runID, stats.items, stats.inTok, stats.outTok, stats.cost, stats.totalAPI, stats.pFrom, stats.pTo, errMsg); err != nil {
		d.logger.Printf("pipeline_runs: %s run %d not completed: %v", name, runID, err)
	}
}

// memoryOpenFailure is a failed vault open's error text and when it was
// recorded.
type memoryOpenFailure struct {
	msg string
	at  time.Time
}

// memoryOpenFailureRepeat is how often a vault that keeps failing to open
// with the same error is recorded again.
const memoryOpenFailureRepeat = time.Hour

// recordMemoryOpenFailure surfaces a failed vault open where every other
// phase's failure shows — a failed "memory" pipeline_runs row (Usage) and a
// log line — instead of skipping the phase silently while Memory shows on.
// The open is retried every cycle, but the same error is recorded at most
// once per memoryOpenFailureRepeat, so a vault that stays unopenable does
// not flood the day's Usage list; a new error text is recorded at once.
func (d *Daemon) recordMemoryOpenFailure(err error) {
	now := time.Now()
	if d.memoryNow != nil {
		now = d.memoryNow()
	}
	last := d.memoryOpenFailed
	if last.msg == err.Error() && now.Sub(last.at) < memoryOpenFailureRepeat {
		return
	}
	d.memoryOpenFailed = memoryOpenFailure{msg: err.Error(), at: now}
	d.logger.Printf("memory: pipeline unavailable, skipping cycles until it opens: %v", err)
	d.trackedPipelineRun("memory", func() pipelineRunStats {
		return pipelineRunStats{err: err}
	})
}

// stalePipelineRunAfter is how long another process's pipeline_runs row may
// stay 'running' before a daemon start treats it as abandoned. Generous on
// purpose: a CLI run (a backfill) another live process is still working on
// must not be failed under it.
const stalePipelineRunAfter = 24 * time.Hour

// stalePipelineRunError is the error_msg a reaped run carries.
const stalePipelineRunError = "interrupted: the process running it exited before it finished"

// staleTempAge is how old a prompt temp file or an extract spool file must
// be before the startup sweep removes it: a live call removes its own long
// before, or holds a long-lived one, which the sweep skips (fsutil.HoldTempFile;
// fsutil.StaleTempPatterns, extract.StaleTempAge).
const staleTempAge = 10 * time.Minute

// sweepStaleTemp removes what a killed process left holding the owner's
// data: the prompt and MCP-config temp files (fsutil.SweepStaleTemp, every
// CLI start does the same) and the <ws>/tmp/extract spool. Best-effort: a
// failure is logged and never keeps the daemon from starting.
func (d *Daemon) sweepStaleTemp() {
	now := time.Now()
	n, err := fsutil.SweepStaleTemp(staleTempAge, now)
	if n > 0 {
		d.logger.Printf("removed %d stale prompt temp file(s)", n)
	}
	if err != nil {
		d.logger.Printf("sweeping prompt temp files: %v", err)
	}
	n, err = fsutil.SweepStaleDir(filepath.Join(d.config.WorkspaceDir(), "tmp", "extract"), staleTempAge, now)
	if n > 0 {
		d.logger.Printf("removed %d stale extract spool file(s)", n)
	}
	if err != nil {
		d.logger.Printf("sweeping the extract spool: %v", err)
	}
}

// importLegacyDraftCache moves an older version's automation editor draft
// cache files into the database once (#604 G2). Best-effort: a failure is
// logged and the files stay for the next start.
func (d *Daemon) importLegacyDraftCache() {
	if d.db == nil {
		return
	}
	n, err := authoring.ImportLegacyDraftCache(d.db, d.config.WorkspaceDir())
	if n > 0 {
		d.logger.Printf("imported %d automation draft cache file(s) into the database", n)
	}
	if err != nil {
		d.logger.Printf("importing automation draft cache files: %v", err)
	}
}

// reapStalePipelineRuns fails every pipeline_runs row a killed process left in
// 'running' (the catchup reapStaleRecaps precedent), so the Pipeline Progress
// view and run statistics stop counting runs that will never finish. Runs once
// at daemon start, before this process opens any run of its own. Every
// 'daemon' row still running then is an orphan whatever its age — the daemon
// holds sync.lock, so no other daemon can be writing one; other sources only
// past stalePipelineRunAfter. Best-effort: a failed cleanup must not keep the
// daemon from starting.
func (d *Daemon) reapStalePipelineRuns() {
	if d.db == nil {
		return
	}
	n, err := d.db.FailStalePipelineRuns("daemon", time.Now().Add(-stalePipelineRunAfter), stalePipelineRunError)
	if err != nil {
		d.logger.Printf("pipeline_runs: reaping abandoned runs failed: %v", err)
		return
	}
	if n > 0 {
		d.logger.Printf("pipeline_runs: marked %d abandoned run(s) as error", n)
	}
}

// phaseSlackSync runs every connected account's orchestrator and persists one
// aggregated last_sync.json. One account's error is logged and does not block
// the others (the wireImapSyncers/wireGoogleSyncers fan-out pattern) — each
// orchestrator advances its own account's sync_state independently, so a
// failed account never freezes a healthy one's watermark. The returned error
// is the first account's error (non-nil for non-fatal sync issues); pipelines
// still run. An empty orchestrator set means Slack is not connected — the
// phase is skipped and the other sources still sync.
//
// inboxErr is what must freeze the inbox watermark (INBOX-09): every account
// whose sync failed or left its search window incomplete (a rate limit,
// broken pagination — Run returns nil for those), named by account — except
// an account whose token is revoked or signed in to another Slack team
// (sync.ErrSlackTeamMismatch, amended 2026-11-03, ask #454). Either fails
// every cycle until the owner reconnects it, so freezing on it would stop
// every other account's watermark for good; recordAuthResult marks its
// status row (revoked, or the mismatch's Re-login error), and the error is
// still logged and returned as the cycle's sync error.
//
// Each account runs only when its adaptive cadence says it is due
// (slack_cadence.go); a manual trigger runs them all. When none is due the
// phase writes nothing at all: no pipeline run, no last_sync.json.
func (d *Daemon) phaseSlackSync(ctx context.Context) (syncErr, inboxErr error) {
	if len(d.orchestrators) == 0 {
		return nil, nil
	}
	if !d.sourceAllowed("slack") {
		return nil, nil
	}
	relogin := d.freshenSlackTokens(ctx)
	// The accounts whose Slack run is due (the adaptive cadence). A skipped
	// account writes nothing, is no sync error and does not freeze the Inbox:
	// detection reads when a message was stored, so what its later run
	// stores is still found.
	manual := isManualSync(ctx)
	now := d.cadenceClock()
	due := make([]*sync.Orchestrator, 0, len(d.orchestrators))
	var skipped []int64
	for _, o := range d.orchestrators {
		if relogin[o.AccountID()] {
			continue // its sign-in is dead (freshenSlackTokens)
		}
		if !d.slackCadence(o.AccountID()).due(now, manual) {
			skipped = append(skipped, o.AccountID())
			continue
		}
		due = append(due, o)
	}
	if len(skipped) > 0 {
		d.logger.Printf("slack accounts %v: not due yet (adaptive cadence), skipping this cycle", skipped)
	}
	if len(due) == 0 {
		return nil, nil
	}
	var firstErr error
	var freezing []error
	snaps := make([]sync.Snapshot, 0, len(due))
	// Tracked like every other pipeline so the Slack sync finally shows up in
	// pipeline_runs (and the Desktop's Pipeline Progress window) — it was the
	// one phase that ran invisibly.
	d.trackedPipelineRun("slack-sync", func() pipelineRunStats {
		messages := 0
		for _, o := range due {
			if d.purgeHeld("slack", o.AccountID()) {
				continue
			}
			cadence := d.slackCadence(o.AccountID())
			stopBeat := d.startSyncHeartbeat(o)
			err := o.Run(ctx, sync.SyncOptions{})
			stopBeat()
			if out := o.RunOutcome(); err == nil || out.RateLimited {
				// Anchored at the phase's start, not this account's: a slow
				// account before it must not push it off the next tick.
				cadence.after(out, d.slackCadenceBase, now)
			} else {
				cadence.retryNextCycle()
			}
			if from, ok := o.FirstSyncFrom(); ok {
				d.startHistoryBackfill("slack", o.AccountID(), from)
			}
			switch {
			case err != nil:
				d.logger.Printf("sync error: %v", err)
				if firstErr == nil {
					firstErr = err
				}
				if !sync.IsRevokedAuthError(err) && !errors.Is(err, sync.ErrSlackTeamMismatch) {
					freezing = append(freezing, fmt.Errorf("slack account %d: %w", o.AccountID(), err))
				}
			case o.SearchIncomplete():
				freezing = append(freezing, fmt.Errorf("slack account %d: search sync incomplete, retrying next cycle", o.AccountID()))
			}
			snap := o.Progress().Snapshot()
			snaps = append(snaps, snap)
			messages += snap.MessagesFetched
		}
		reportErr := firstErr
		if isBenignShutdownErr(ctx, firstErr) {
			// Cancelled, not failed: the run did not finish, and the next
			// cycle resumes from the watermarks it left (the knowledge-index
			// precedent). No "context canceled" error row.
			d.logger.Printf("slack sync: stopped by %s", fetchStopReason(ctx))
			reportErr = nil
		}
		return pipelineRunStats{items: messages, err: reportErr}
	})
	d.writeSyncProgress(sync.IdleProgress())
	if ctx.Err() != nil {
		// A cancelled run is no sync result: the Desktop reads last_sync.json's
		// mtime as "a sync finished".
		return firstErr, errors.Join(freezing...)
	}
	resultPath := filepath.Join(d.config.WorkspaceDir(), "last_sync.json")
	if err := sync.WriteSyncResult(resultPath, sync.ResultFromSnapshots(snaps, firstErr)); err != nil {
		d.logger.Printf("failed to write sync result: %v", err)
	}
	return firstErr, errors.Join(freezing...)
}

// syncHeartbeatInterval is how often a running sync republishes its progress.
// Fast enough that the tray line moves while a phase grinds through hundreds
// of rate-limited API calls, slow enough to stay a rounding error on disk. A
// var so tests can shorten it.
var syncHeartbeatInterval = 3 * time.Second

// syncProgressPath is the heartbeat file read by the tray — the live
// counterpart to last_sync.json, which only records finished runs.
func (d *Daemon) syncProgressPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "sync_progress.json")
}

// writeSyncProgress publishes one heartbeat. Failures are logged at most once
// per daemon lifetime: this runs on a ticker, and a workspace directory we
// cannot write is not a reason to fill the log or to stop syncing.
func (d *Daemon) writeSyncProgress(p sync.SyncProgress) {
	if err := sync.WriteSyncProgress(d.syncProgressPath(), p); err != nil {
		if d.heartbeatErrLogged.CompareAndSwap(false, true) {
			d.logger.Printf("failed to write sync progress: %v (further heartbeat errors suppressed)", err)
		}
	}
}

// startSyncHeartbeat publishes one orchestrator's live progress until the
// returned stop function is called; stop waits for the writer to finish, so
// the caller can immediately publish a final state without racing it. A beat
// whose progress moved, or that sees a Slack API call answered since the last
// one (the read-state, deletion-sweep and reaction passes move no progress
// counter), or that finds the sync waiting out a Slack Retry-After hold
// (Snapshot.RateLimitedUntil: no call is answered while it lasts), stamps the
// cycle's fetch progress (markFetchProgress), so a long but moving Slack sync
// is never taken for a stalled one.
func (d *Daemon) startSyncHeartbeat(o *sync.Orchestrator) (stop func()) {
	// Touched by write only: the call below, then the writer goroutine.
	var last sync.Snapshot
	var lastAnswered uint64
	write := func() {
		snap := o.Progress().Snapshot()
		answered := o.SlackCallsAnswered()
		held := snap.RateLimitedUntil.After(time.Now())
		if snap != last || answered != lastAnswered || held {
			last, lastAnswered = snap, answered
			d.markFetchProgress()
		}
		d.writeSyncProgress(sync.ProgressFromSnapshot(snap))
	}
	write()

	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(syncHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				write()
				if d.heartbeatBeat != nil {
					d.heartbeatBeat()
				}
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// startupCalendarSync is Run's calendar pass ahead of the first cycle (#740),
// observed as its own event cycle — Begin, the calendar phases under one
// snapshot, Flush keyed by its own start — so a calendar change made while
// the daemon was stopped still fires, though this pass writes it before the
// first runSync's snapshot. With no bus, or no calendar subscriber, it just
// runs the two phases. In a Power Nap dark wake (SetFullWakeProbe) it syncs
// nothing: the pass would be cut off when the Mac sleeps again, and the
// first cycle, deferred to the full wake, syncs the calendars anyway.
func (d *Daemon) startupCalendarSync(ctx context.Context) {
	if caps, full := d.wakeState(); !full {
		d.logger.Printf("dark wake (Power Nap, caps 0x%02x), skipping the startup calendar sync; the first full-wake cycle syncs calendars", caps)
		return
	}
	defer d.aohCycleEnd()
	start := time.Now()
	d.cycleEvents = d.beginAutomationEvents()
	if d.leaseAllows("calendar") {
		d.observePhase(ctx, automations.CalendarSource(d.db, automations.RealClock{}), func() {
			d.phaseCalendarSync(ctx)
			if d.leaseAllows("caldav") {
				d.phaseCalDAVSync(ctx)
			}
		})
	}
	d.flushAutomationEvents(start)
}

// phaseCalendarSync pulls Google Calendar events for every connected
// google_accounts row with calendar enabled. Lightweight, runs every cycle.
// Like phaseCalDAVSync/phaseImapSync, this loops over one syncer per
// account — a per-account failure is logged and skipped rather than
// aborting the rest of the accounts.
func (d *Daemon) phaseCalendarSync(ctx context.Context) {
	if len(d.calendarSyncers) == 0 || !d.sourceAllowed("google") {
		return
	}
	for _, s := range d.calendarSyncers {
		if d.purgeHeld("google", s.AccountID()) || !d.accountPhaseAllowed("google", s.AccountID()) {
			continue
		}
		n, err := s.Sync(ctx)
		if err != nil {
			d.logger.Printf("calendar sync error: %v", err)
		} else if n > 0 {
			d.logger.Printf("calendar: %d events synced", n)
		}
	}
}

// phaseCalDAVSync pulls calendar events for every connected CalDAV/ICS
// account. Lightweight, runs every cycle. Like phaseImapSync, this loops
// over one syncer per account — a per-account failure is logged and skipped
// rather than aborting the rest of the accounts.
func (d *Daemon) phaseCalDAVSync(ctx context.Context) {
	if len(d.calDAVSyncers) == 0 || !d.sourceAllowed("caldav") {
		return
	}
	for _, s := range d.calDAVSyncers {
		n, err := s.Sync(ctx)
		if err != nil {
			d.logger.Printf("caldav sync error: %v", err)
		} else if n > 0 {
			d.logger.Printf("caldav: %d events synced", n)
		}
	}
}

// phaseGmailSync pulls Gmail inbox messages for every connected
// google_accounts row with gmail enabled. Lightweight, runs every cycle.
// Like phaseCalDAVSync/phaseImapSync, this loops over one syncer per
// account — a per-account failure is logged and skipped rather than
// aborting the rest of the accounts.
func (d *Daemon) phaseGmailSync(ctx context.Context) {
	if len(d.gmailSyncers) == 0 || !d.sourceAllowed("google") {
		return
	}
	for _, s := range d.gmailSyncers {
		if d.purgeHeld("google", s.AccountID()) || !d.accountPhaseAllowed("google", s.AccountID()) {
			continue
		}
		var n int
		var err error
		d.observePhase(ctx, automations.MailSource(d.db, "gmail", s.AccountID()), func() { n, err = s.Sync(ctx) })
		if from, ok := s.FirstSyncFrom(); ok {
			d.startHistoryBackfill("gmail", s.AccountID(), from)
		}
		if err != nil {
			d.logger.Printf("gmail sync error: %v", err)
		} else {
			if n > 0 {
				d.logger.Printf("gmail: %d messages synced", n)
			}
			// Outside observePhase: deletions publish no event.
			if c, ok := s.(deletionsChecker); ok {
				if removed, derr := c.CheckDeletions(ctx, time.Now()); derr != nil {
					d.logger.Printf("gmail deletions check error (%d removed before it): %v", removed, derr)
				} else if removed > 0 {
					d.logger.Printf("gmail: %d deleted messages removed", removed)
				}
			}
		}
	}
}

// phaseImapSync pulls new mail for every connected IMAP/Outlook account.
// Lightweight, runs every cycle. Unlike phaseGmailSync's single nil-check,
// this loops over one syncer per account — a per-account failure is logged
// and skipped rather than aborting the rest of the accounts.
func (d *Daemon) phaseImapSync(ctx context.Context) {
	if len(d.imapSyncers) == 0 || !d.sourceAllowed("imap") {
		return
	}
	for _, s := range d.imapSyncers {
		var n int
		var err error
		d.observePhase(ctx, automations.MailSource(d.db, "imap", s.AccountID()), func() { n, err = s.Sync(ctx) })
		if from, ok := s.FirstSyncFrom(); ok {
			d.startHistoryBackfill("imap", s.AccountID(), from)
		}
		if err != nil {
			d.logger.Printf("imap sync error: %v", err)
		} else if n > 0 {
			d.logger.Printf("imap: %d messages synced", n)
		}
	}
}

// phaseJiraSync pulls Jira issues for every connected account respecting the
// configured interval, then records board-analyzer LLM usage and reflects
// target statuses. One account's sync error is logged and confined to that
// account — it never blocks the other accounts, nor their target reflection
// (the phaseCalendarSync/phaseGmailSync fan-out pattern).
//
// A pass never writes a blanket "ok" back. Syncer.Sync deliberately keeps going
// across ordinary per-project failures (those are logged and skipped), so a nil
// error is not proof the account is healthy — flipping the row to "ok" on it
// would paint a half-broken account green in Settings and hide its Re-login
// button. Only the OAuth connect (connectJiraAccount), which has just proven
// access, clears the state to "ok".
//
// The one failure a pass DOES persist is jira.ErrAuthRevoked: the grant itself
// is gone, Sync aborts on it, and the row needs status "revoked" for the
// Settings Re-login button to appear; and jira.ErrClientRejected, recorded as
// "error" with its client code (recordJiraClientRejected). A dead API token
// (jira.ErrAPITokenDead) is recorded by its client at the 401 as "error" /
// api_token_dead (D22: never "revoked") and proves no access here. Every other Sync error is logged and
// left off the row entirely — a rate limit, a dropped connection or a failing
// local read says nothing about the grant, and stamping it would strand a red
// badge that only a re-login could clear. A cancelled context (shutdown, or
// runLoop cancelling the cycle's fetches) is checked first for the same
// reason. Errors still accumulate into firstErr, which is what the
// jira-boards pipeline_runs row records.
func (d *Daemon) phaseJiraSync(ctx context.Context) {
	if len(d.jiraSyncers) == 0 {
		return
	}
	if !d.sourceAllowed("jira") {
		return
	}
	interval := time.Duration(d.config.Jira.SyncIntervalMins) * time.Minute
	if interval <= 0 {
		interval = time.Duration(config.DefaultJiraSyncIntervalMins) * time.Minute
	}
	if !d.lastJira.IsZero() && time.Since(d.lastJira) < interval {
		return
	}
	prevJira := d.lastJira
	d.lastJira = time.Now()
	defer func() {
		// A cancelled pass (shutdown, or a sleep interrupting the cycle) did
		// not sync: the next cycle tries again instead of waiting out the
		// interval.
		if ctx.Err() != nil {
			d.lastJira = prevJira
		}
	}()

	var firstErr error
	anyClean := false
	for _, s := range d.jiraSyncers {
		if d.purgeHeld("jira", s.AccountID()) {
			continue
		}
		n, err := s.Sync(ctx)
		// Read after every Sync, whatever it returned (R13).
		if from, ok := s.FirstSyncFrom(); ok {
			d.startHistoryBackfill("jira", s.AccountID(), from)
		}
		// A pass that reached Atlassian proved access, whatever failed after
		// (one board, a later request); a revoked grant never does. No
		// request (no boards selected) proves nothing. access_ok_at only,
		// never status: a pass still never writes "ok" (#601, LINEAR-03).
		if s.ReachedSource() && !errors.Is(err, jira.ErrAuthRevoked) && !errors.Is(err, jira.ErrAPITokenDead) {
			d.markAccessOK("jira", s.AccountID())
		}
		if err != nil {
			d.logger.Printf("jira: account %d: sync error: %v", s.AccountID(), err)
			if firstErr == nil {
				firstErr = err
			}
			switch {
			case ctx.Err() != nil:
				// Cancelled, not an auth problem — leave the account's state
				// alone rather than stamping "context canceled" on it, which
				// nothing but a re-login could clear.
				d.logger.Printf("jira: account %d: sync cancelled, leaving auth state untouched", s.AccountID())
			case errors.Is(err, jira.ErrAuthRevoked):
				if d.db != nil {
					if dbErr := d.db.SetJiraAccountAuthState(s.AccountID(), "revoked", logredact.Full(err)); dbErr != nil {
						d.logger.Printf("jira: account %d: record auth state: %v", s.AccountID(), dbErr)
					}
				}
			case errors.Is(err, jira.ErrClientRejected):
				d.recordJiraClientRejected(s.AccountID())
			}
			// jira.ErrAPITokenDead is recorded by the client itself, at the
			// 401 (Client.SetOnAPITokenDead): a write here, after the whole
			// pass, could mark dead a token a re-auth replaced meanwhile.
			continue
		}
		anyClean = true
		d.resolveJiraUsers(ctx, s)
		if n > 0 {
			d.logger.Printf("jira: account %d: %d issues synced", s.AccountID(), n)
		}
		// Daily per project (the syncer keeps the stamp). Log only: a revoked
		// grant is recorded by the next Sync through the path above. Safe
		// inside observePhase(JiraSource): a removed issue publishes no event.
		removed, derr := s.CheckDeletedIssues(ctx, time.Now())
		if removed > 0 {
			d.logger.Printf("jira: account %d: %d deleted issues removed", s.AccountID(), removed)
		}
		if derr != nil {
			d.logger.Printf("jira: account %d: deletion check: %v", s.AccountID(), derr)
		}
	}

	// Record board analyzer LLM usage if any boards were re-analyzed.
	if d.db != nil {
		var inTok, outTok, totalAPI int
		for _, s := range d.jiraSyncers {
			in, out, api := s.BoardAnalyzerUsage()
			inTok += in
			outTok += out
			totalAPI += api
		}
		if inTok > 0 || outTok > 0 {
			reportErr := firstErr
			if isBenignShutdownErr(ctx, firstErr) {
				reportErr = nil // cancelled, not failed (the slack-sync row's rule)
			}
			d.trackedPipelineRun("jira-boards", func() pipelineRunStats {
				return pipelineRunStats{inTok: inTok, outTok: outTok, totalAPI: totalAPI, err: reportErr}
			})
		}
	}

	// Reflect Jira issue statuses onto targets as soon as ANY account's pass
	// came back clean. Gating on "no account failed" would let one broken
	// account freeze every other account's targets in their stale status
	// indefinitely — the same fan-out isolation the auth-state write follows.
	// Zero syncers never reaches here (the early return above).
	if anyClean && d.db != nil {
		if synced, serr := d.db.SyncJiraTargetStatuses(); serr != nil {
			d.logger.Printf("jira target status sync warning: %v", serr)
		} else if synced > 0 {
			d.logger.Printf("jira-targets: synced %d target status(es)", synced)
		}
	}
}

// phaseLinearSync pulls Linear issues for every connected account respecting
// the configured interval. One account's error is logged and confined to that
// account. A pass never writes a blanket "ok" back (a nil error does not prove
// health; only a login clears the state); the failures it persists are
// linear.ErrAuthRevoked, which needs status "revoked" for the Re-login button,
// and oauthclient.ErrClientRejected, recorded as "error" with its client code
// (recordClientRejected; #1887, never revoked). Other errors (rate limit,
// network) say nothing about the grant and are only logged, and a cancelled
// context (shutdown, or runLoop cancelling the cycle's fetches) is checked
// first.
func (d *Daemon) phaseLinearSync(ctx context.Context) {
	if len(d.linearSyncers) == 0 {
		return
	}
	if !d.sourceAllowed("linear") {
		return
	}
	interval := time.Duration(d.config.Linear.SyncIntervalMins) * time.Minute
	if interval <= 0 {
		interval = time.Duration(config.DefaultLinearSyncIntervalMins) * time.Minute
	}
	if !d.lastLinear.IsZero() && time.Since(d.lastLinear) < interval {
		return
	}
	prevLinear := d.lastLinear
	d.lastLinear = time.Now()
	defer func() {
		// A cancelled pass did not sync (phaseJiraSync's rule).
		if ctx.Err() != nil {
			d.lastLinear = prevLinear
		}
	}()

	anyClean := false
	for _, s := range d.linearSyncers {
		if d.purgeHeld("linear", s.AccountID()) {
			continue
		}
		n, err := s.Sync(ctx)
		if err != nil {
			d.logger.Printf("linear: account %d: sync error: %v", s.AccountID(), err)
			switch {
			case ctx.Err() != nil:
				d.logger.Printf("linear: account %d: sync cancelled, leaving auth state untouched", s.AccountID())
			case errors.Is(err, linear.ErrAuthRevoked):
				if d.db != nil {
					if dbErr := d.db.SetLinearAccountAuthState(s.AccountID(), "revoked", err.Error()); dbErr != nil {
						d.logger.Printf("linear: account %d: record auth state: %v", s.AccountID(), dbErr)
					}
				}
			case errors.Is(err, oauthclient.ErrClientRejected):
				d.recordClientRejected("linear", s.AccountID())
			}
			continue
		}
		anyClean = true
		// Every Linear pass starts with an authenticated viewer query, so a
		// nil error proves access. access_ok_at only, never status (#601).
		d.markAccessOK("linear", s.AccountID())
		if n > 0 {
			d.logger.Printf("linear: account %d: %d issues synced", s.AccountID(), n)
		}
	}

	// Reflect Linear issue statuses onto targets once any account's pass came
	// back clean (phaseJiraSync's rule: one broken account never freezes the
	// others' targets).
	if anyClean && d.db != nil {
		if synced, err := d.db.SyncLinearTargetStatuses(); err != nil {
			d.logger.Printf("linear target status sync warning: %v", err)
		} else if synced > 0 {
			d.logger.Printf("linear-targets: synced %d target status(es)", synced)
		}
	}
}

// resolveJiraUsers runs one account's Jira→Slack identity resolution after a
// clean pass, so the Slack id columns the syncer denormalizes onto every issue
// are actually populated on a daemon-driven install. The syncer alone never
// resolves anything: it creates shell jira_user_map rows and reads them back.
//
// A failure here is logged and goes no further. Mapping identities is
// bookkeeping over data already synced — it says nothing about the grant, so
// it must not reach the account row, which this phase may only ever stamp
// "revoked" (see phaseJiraSync's doc comment). A cancelled context skips the
// work entirely, for the same reason the auth-state write does.
func (d *Daemon) resolveJiraUsers(ctx context.Context, s jiraAccountSyncer) {
	if ctx.Err() != nil {
		return
	}
	if err := s.ResolveUsers(ctx, d.config.Jira.UserMap); err != nil {
		d.logger.Printf("jira: account %d: user resolve error: %v", s.AccountID(), err)
	}
}

// phaseChannelDigests generates per-channel digests (MAP phase that produces
// people_signals consumed later by phasePeopleCards).
func (d *Daemon) phaseChannelDigests(ctx context.Context) {
	if !d.config.Digest.Enabled {
		return
	}
	if d.digestPipe == nil {
		return
	}
	d.digestPipe.DeferredSchedule = true
	d.trackedPipelineRun("digests", func() pipelineRunStats {
		n, usage, err := d.digestPipe.RunChannelDigestsOnly(ctx)
		// Here and not in the pipeline: localonly builds on package digest. A
		// run with no digest and no error may have made no call at all.
		if d.db != nil && (err != nil || n > 0) {
			localonly.NoteCall(ctx, d.db, d.logger.Printf, "digest.channel", err)
		}
		switch {
		case err != nil:
			d.logger.Printf("digest error: %v", err)
		case n > 0 && usage != nil && (usage.InputTokens() > 0 || usage.OutputTokens() > 0):
			d.logger.Printf("generated %d digest(s) (%d+%d tokens)", n, usage.InputTokens(), usage.OutputTokens())
		case n > 0:
			d.logger.Printf("generated %d digest(s)", n)
		}
		stats := pipelineRunStats{items: n, err: err}
		if usage != nil {
			stats.inTok = usage.InputTokens()
			stats.outTok = usage.OutputTokens()
			stats.totalAPI = usage.TotalAPITokens()
		}
		return stats
	})
}

// phaseUnsnooze releases snoozed targets and inbox items whose snooze_until
// has passed, then surfaces any newly-overdue targets to the inbox so they
// reach the user through the same channel as Slack/Jira/Calendar reminders.
func (d *Daemon) phaseUnsnooze() {
	if d.db == nil {
		return
	}
	if n, err := d.db.UnsnoozeExpiredTargets(); err != nil {
		d.logger.Printf("unsnooze targets error: %v", err)
	} else if n > 0 {
		d.logger.Printf("unsnoozed %d target(s)", n)
	}
	if n, err := d.db.UnsnoozeExpiredInboxItems(); err != nil {
		d.logger.Printf("unsnooze inbox error: %v", err)
	} else if n > 0 {
		d.logger.Printf("unsnoozed %d inbox item(s)", n)
	}
	if n, err := d.db.NotifyDueTargets(time.Now().UTC()); err != nil {
		d.logger.Printf("notify due targets error: %v", err)
	} else if n > 0 {
		d.logger.Printf("surfaced %d due target(s) to inbox", n)
	}
}

// phaseTranscriptAudioCleanup deletes meeting-recording audio files past the
// retention window and NULLs audio_path. Transcript text is never touched.
// Missing files are fine (idempotent re-runs). It then sweeps the recordings
// directory for orphaned rec_* files no transcript row references.
func (d *Daemon) phaseTranscriptAudioCleanup() {
	if d.db == nil {
		return
	}
	days := d.config.Transcripts.AudioRetentionDays
	if days <= 0 {
		return // retention disabled
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	rows, err := d.db.ExpiredTranscriptAudio(cutoff.Format(time.RFC3339))
	if err != nil {
		d.logger.Printf("transcript cleanup query error: %v", err)
		return
	}
	for _, tr := range rows {
		if err := os.Remove(tr.AudioPath.String); err != nil && !os.IsNotExist(err) {
			d.logger.Printf("transcript cleanup: removing %s: %v", tr.AudioPath.String, err)
			continue // keep audio_path so a later run retries
		}
		if err := d.db.ClearMeetingTranscriptAudio(tr.ID); err != nil {
			d.logger.Printf("transcript cleanup: clearing row %d: %v", tr.ID, err)
		}
	}
	if len(rows) > 0 {
		d.logger.Printf("transcript cleanup: processed %d expired recording(s)", len(rows))
	}

	d.cleanupOrphanRecordings(cutoff)
}

// cleanupOrphanRecordings deletes rec_* files in the recordings directory that
// are older than the retention window (by modification time) and not
// referenced by any meeting_transcripts.audio_path. Recordings whose Center
// run failed never get a DB row, so the row-driven pass above would leave them
// on disk forever.
func (d *Daemon) cleanupOrphanRecordings(cutoff time.Time) {
	dir := d.config.RecordingsDir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			d.logger.Printf("transcript cleanup: reading recordings dir %s: %v", dir, err)
		}
		return
	}
	referenced, err := d.db.TranscriptAudioPaths()
	if err != nil {
		d.logger.Printf("transcript cleanup: listing referenced audio paths: %v", err)
		return
	}
	refSet := make(map[string]bool, len(referenced))
	for _, p := range referenced {
		refSet[p] = true
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "rec_") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if refSet[path] {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue // young orphans get a full retention window before deletion
		}
		if err := os.Remove(path); err != nil {
			d.logger.Printf("transcript cleanup: removing orphan %s: %v", path, err)
			continue
		}
		removed++
	}
	if removed > 0 {
		d.logger.Printf("transcript cleanup: removed %d orphaned recording(s)", removed)
	}
}

// kbCycleBudget bounds one cycle's indexing so the first Slack backfill
// spreads across cycles instead of delaying every later phase.
const kbCycleBudget = 60 * time.Second

// phaseKnowledgeIndex brings the knowledge-search index up to date.
// Mechanical (no AI, KB-02); off = no indexing of the owner's data, the
// existing index stays readable (FEAT-01/02). The built-in user guide is not
// owner data: it is indexed every cycle even when the switch is off, with no
// pipeline_runs row (FEAT-01), and nothing tied to the switch deletes it.
// On the always-on host the phase runs as with the switch off
// (knowledgeOffOnAOH).
func (d *Daemon) phaseKnowledgeIndex(ctx context.Context) {
	if d.db == nil {
		return
	}
	off := !d.config.Knowledge.Enabled
	if !off {
		if why := d.knowledgeOffOnAOH(); why != "" {
			d.logger.Printf("knowledge index: owner data skipped: %s", why)
			off = true
		}
	}
	if off {
		if ctx.Err() != nil {
			return
		}
		if _, err := kb.Run(ctx, d.db, kb.Options{Budget: kbCycleBudget, Sources: []string{kb.GuideSource}}); err != nil && !isBenignShutdownErr(ctx, err) {
			d.logger.Printf("knowledge index (guide): %v", err)
		}
		// With the switch off nothing drains kb_dirty; marks of a source
		// never indexed here (an always-on host applying journals) are
		// redundant, since a first index reads every row.
		if n, err := kb.PruneUnindexedDirty(ctx, d.db); err != nil && !isBenignShutdownErr(ctx, err) {
			d.logger.Printf("knowledge index (dirty prune): %v", err)
		} else if n > 0 {
			d.logger.Printf("knowledge index: pruned %d dirty marks of unindexed sources", n)
		}
		return
	}
	d.trackedPipelineRun("knowledge-index", func() pipelineRunStats {
		st, err := kb.Run(ctx, d.db, kb.Options{Budget: kbCycleBudget})
		reportErr := err
		if err != nil {
			if isBenignShutdownErr(ctx, err) {
				// Daemon shutdown mid-cycle, not a real failure: cursors are
				// tx-safe (runSource.go saves a cursor only with the batch
				// that advanced it), so the next cycle resumes cleanly. Don't
				// stamp "context canceled" onto the pipeline_runs row as
				// status "error" — the phaseJiraSync precedent for the same
				// shape.
				d.logger.Printf("knowledge index: stopped by shutdown")
				reportErr = nil
			} else {
				d.logger.Printf("knowledge index: %v", err)
			}
		}
		if st.Incomplete {
			d.logger.Printf("knowledge index: cycle budget reached (%d written, %d deleted), continuing next cycle", st.Written, st.Deleted)
		}
		return pipelineRunStats{items: st.Written + st.Deleted, err: reportErr}
	})
}

// phaseExternalSync pulls the selected external knowledge sources
// (Confluence spaces) into ext_* for the knowledge index. Mechanical (no
// AI); off = no sync, the synced ext_* rows and the index stay readable
// (FEAT-01/02). With no runnable source it writes nothing, not even a
// pipeline_runs row — the feature is inert until a space is picked, and
// goes inert again when every selected space belongs to a removed or
// disabled Jira account (no fetcher wired), instead of logging an empty run
// every cycle.
func (d *Daemon) phaseExternalSync(ctx context.Context) {
	if !d.config.Knowledge.Connectors.Enabled || d.externalSync == nil || d.db == nil {
		return
	}
	if why := d.knowledgeOffOnAOH(); why != "" {
		d.logger.Printf("external sync: skipping: %s", why)
		return
	}
	if !d.sourceAllowed("jira") { // Confluence comes with the jira source
		return
	}
	if ctx.Err() != nil {
		return // shutting down: start nothing, record no pipeline run
	}
	srcs, err := d.db.ListExtSources("confluence")
	if err != nil {
		d.logger.Printf("external sync: listing sources: %v", err)
		return
	}
	if !d.externalSync.HasRunnable(srcs) {
		return
	}
	d.trackedPipelineRun("external-sync", func() pipelineRunStats {
		st, err := d.externalSync.Run(ctx)
		d.markConfluenceAccess(srcs)
		reportErr := err
		if err != nil {
			if isBenignShutdownErr(ctx, err) {
				// Cancelled mid-cycle: cursors and page tokens are saved with
				// the batch that advanced them, so the next cycle resumes.
				d.logger.Printf("external sync: stopped by %s", fetchStopReason(ctx))
				reportErr = nil
			} else {
				d.logger.Printf("external sync: %v", err)
			}
		}
		if st.Incomplete {
			d.logger.Printf("external sync: cycle budget reached (%d fetched, %d deleted), continuing next cycle", st.Fetched, st.Deleted)
		}
		linked, linkErr := d.scanDocLinks(ctx)
		return pipelineRunStats{items: st.Fetched + st.Deleted + st.Comments + linked, err: errors.Join(reportErr, linkErr)}
	})
}

// markConfluenceAccess stamps access_ok_at of every Jira account one of
// whose Confluence spaces the engine just synced cleanly (its last_synced_at
// moved; #601): one Atlassian grant covers both, and an account used only for
// Confluence makes no Jira request, so the lease must see this too.
func (d *Daemon) markConfluenceAccess(before []db.ExtSource) {
	prev := make(map[int64]string, len(before))
	for _, s := range before {
		prev[s.ID] = s.LastSyncedAt
	}
	after, err := d.db.ListExtSources("confluence")
	if err != nil {
		d.logger.Printf("external sync: reading sources for access: %v", err)
		return
	}
	marked := map[int64]bool{}
	for _, s := range after {
		if s.JiraAccountID == 0 || marked[s.JiraAccountID] || s.LastSyncedAt == "" || s.LastSyncedAt == prev[s.ID] ||
			d.purgeHeld("jira", s.JiraAccountID) {
			continue
		}
		marked[s.JiraAccountID] = true
		d.markAccessOK("jira", s.JiraAccountID)
	}
}

// docLinkScanBudget bounds one cycle's doc_links detection (Confluence page
// URLs in Slack/mail/Jira). The first run backfills history over as many
// cycles as it takes; cursors persist per batch.
const docLinkScanBudget = 20 * time.Second

// scanDocLinks runs linkscan.ScanSources after the engine (spec §10). It
// runs only inside phaseExternalSync's gates (feature on, ≥1 space
// selected) and ScanSources itself skips when no enabled source or no
// connected site exists. A shutdown mid-scan is not an error: every
// committed batch saved its cursor.
func (d *Daemon) scanDocLinks(ctx context.Context) (int, error) {
	select {
	case <-ctx.Done():
		return 0, nil // shutting down: nothing started, nothing to report
	default:
	}
	n, err := linkscan.ScanSources(ctx, d.db, docLinkScanBudget)
	if err != nil {
		if isBenignShutdownErr(ctx, err) {
			return n, nil
		}
		d.logger.Printf("doc links: %v", err)
		return n, fmt.Errorf("doc links: %w", err)
	}
	return n, nil
}

// isBenignShutdownErr reports whether err is fully explained by ctx being
// done — a daemon shutdown mid-cycle, or runLoop cancelling a cycle's fetches
// (a sleep, a Sync Now restart) — rather than a genuine failure. kb.Run
// joins per-source errors via errors.Join, so a cancellation that occurred
// after a real source error already landed comes back as both in one joined
// error; only a result where EVERY leaf is the cancellation/deadline error is
// benign; a genuine error joined alongside the cancel must still be reported.
func isBenignShutdownErr(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		leaves := joined.Unwrap()
		if len(leaves) == 0 {
			return false
		}
		for _, e := range leaves {
			if !errors.Is(e, context.Canceled) && !errors.Is(e, context.DeadlineExceeded) {
				return false
			}
		}
		return true
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// phaseTracks is Track my threads' legacy phase (the built-in not active):
// one tracks run, tracked as pipeline_runs "tracks". It is compound-gated on
// Digest.Enabled too: tracks mine digests (its own Run reads from the
// digests table), so with tracks.enabled but digest.enabled off there is
// nothing for it to read — gating on Tracks.Enabled alone would still
// create an empty pipeline_runs row every cycle instead of skipping
// outright. The Desktop mirrors the gate as readiness "Needs Slack Digests"
// (ReadinessFeature.runsOnlyWithDigests, #575): keep the two in step.
func (d *Daemon) phaseTracks(ctx context.Context) {
	if !d.config.Tracks.Enabled || !d.config.Digest.Enabled || d.tracksPipe == nil {
		return
	}
	_, _, _ = d.runTracksTracked(func() (int, int, error) { return d.tracksPipe.Run(ctx) })
}

// runTracksTracked runs one tracks run (run) as pipeline_runs "tracks", with
// the run's window as period_from/period_to and its usage, and logs it: the
// legacy phase's run and the tracks.extract primitive's.
func (d *Daemon) runTracksTracked(run func() (int, int, error)) (int, int, error) {
	d.tracksMu.Lock()
	d.tracksRanAt, d.tracksFailedAt = time.Now(), time.Time{}
	d.tracksMu.Unlock()
	var n, updated int
	var runErr error
	d.trackedPipelineRun("tracks", func() pipelineRunStats {
		n, updated, runErr = run()
		if runErr != nil {
			d.logger.Printf("tracks error: %v", runErr)
		} else if n > 0 || updated > 0 {
			d.logger.Printf("tracks: created %d, updated %d", n, updated)
		}
		if errors.Is(runErr, tracks.ErrStillRunning) {
			return pipelineRunStats{err: runErr} // the rest is the other run's
		}
		inTok, outTok, cost, totalAPI := d.tracksPipe.AccumulatedUsage()
		stats := pipelineRunStats{
			items: n + updated, inTok: inTok, outTok: outTok,
			cost: cost, totalAPI: totalAPI, err: runErr,
		}
		if from := d.tracksPipe.LastFrom; from > 0 {
			stats.pFrom = &from
		}
		if to := d.tracksPipe.LastTo; to > 0 {
			stats.pTo = &to
		}
		return stats
	})
	return n, updated, runErr
}

// injectTrackContext hands the active tracks to the digest pipeline for
// track-aware rollups, while tracks and digests are on.
func (d *Daemon) injectTrackContext() {
	if !d.config.Tracks.Enabled || !d.config.Digest.Enabled || d.tracksPipe == nil {
		return
	}
	if trackCtx, err := d.tracksPipe.FormatActiveTracksForPrompt(); err == nil && trackCtx != "" {
		if d.digestPipe != nil {
			d.digestPipe.TrackContext = trackCtx
		}
	}
}

// runRollupPhase runs daily/weekly rollups (track-aware), gated by a
// persisted real-attempt budget mirroring day-plan/briefing
// (maxDailyAIAttempts) — RunRollups returns nil for every benign outcome
// (feature off, lock held by another process, fewer than 2 channel digests,
// nothing new since the last rollup) and non-nil only for a real failure, so
// ordinary errors consume budget, matching day-plan/briefing. Pure provider
// deferral preserves the attempt marker, including its UTC calendar date. See rollupAttemptsExhausted's
// doc comment for why the budget key is the UTC date, not local.
func (d *Daemon) runRollupPhase(ctx context.Context, now time.Time) {
	if !d.config.Digest.Enabled || d.digestPipe == nil {
		return
	}
	d.digestPipe.DeferredSchedule = true
	if err := d.digestPipe.PreflightRollups(ctx); err != nil {
		if !digest.ProviderDeferred(err) && !isBenignShutdownErr(ctx, err) {
			d.logger.Printf("rollup preflight error: %v", err)
		}
		return
	}
	date := rollupBudgetDate(now)
	if d.rollupAttemptsExhausted(date) {
		return
	}
	if err := d.digestPipe.RunRollups(ctx); err != nil {
		// A provider deferral or a background-AI-paused refusal is not an
		// attempt.
		if !digest.ProviderDeferred(err) && !errors.Is(err, aiconsent.ErrPaused) {
			d.recordRollupAttempt(date)
		}
		d.logger.Printf("rollup error: %v", err)
	}
}

// prunePreUpgradePeopleCards runs the one-time pass deleting people cards of
// non-partners. It runs every cycle with no process-wide memo: the per-account
// people_prune_done_at stamp is the only state, so a finished account costs
// one SELECT over slack_accounts, and an account that was removed
// during an earlier pass and reconnected later is pruned in the next cycle
// (#2019), not after a restart. Accounts without a known owner stay pending.
func (d *Daemon) prunePreUpgradePeopleCards(ctx context.Context) {
	if d.db == nil {
		return
	}
	if _, err := guide.PrunePreUpgradeCards(ctx, d.db, d.logger); err != nil {
		if !isBenignShutdownErr(ctx, err) {
			d.logger.Printf("people: %v", err)
		}
	}
}

// phasePeopleCards (group B) generates per-user people cards from people_signals
// produced by phaseChannelDigests. Throttled to once per 24h; a cycle with no
// data yet (no active users or no situations, the fresh-install first cycle)
// neither stamps the throttle nor spends the budget nor writes a
// pipeline_runs row, so cards appear in the first cycle that has situations.
// Compound-gated on Digest.Enabled too: people cards mine people_signals that
// only phaseChannelDigests produces — starved without them, and gating on
// People.Enabled alone would still create an empty pipeline_runs row every
// throttle window instead of skipping outright. Dual path with the Desktop's
// readiness "Needs Slack Digests" (ReadinessFeature.runsOnlyWithDigests, #575).
// A run that left people waiting for the local model does not stamp the
// throttle: the next cycles run for them alone, until the day ends.
func (d *Daemon) phasePeopleCards(ctx context.Context) {
	// The one-time upgrade prune runs whatever the generation gates say:
	// stored cards of non-partners must go even when no card is made (A13).
	d.prunePreUpgradePeopleCards(ctx)
	if !d.config.People.Enabled || !d.config.Digest.Enabled {
		return
	}
	if d.peoplePipe == nil {
		return
	}
	d.peoplePipe.DeferredSchedule = true
	waiting, err := d.peoplePipe.HasWaiting()
	if err != nil {
		d.logger.Printf("people: %v", err)
	}
	if !waiting { // else the run needs only the local model
		if err := d.peoplePipe.Preflight(ctx); err != nil {
			if !digest.ProviderDeferred(err) && !isBenignShutdownErr(ctx, err) {
				d.logger.Printf("people preflight error: %v", err)
			}
			return
		}
	}
	now := time.Now()
	if !d.lastPeople.IsZero() && now.Sub(d.lastPeople) < 24*time.Hour {
		return
	}
	// A failed run does not stamp lastPeople, so without this budget an AI
	// outage would re-run every batch on every cycle (the day-plan/briefing
	// shape, maxDailyAIAttempts).
	date := now.Format("2006-01-02")
	if d.peopleAttemptsExhausted(date) {
		return
	}
	// Until the first stamped run the window ends now, not at the start of
	// today: a fresh install's first digests end now, and cards should not
	// wait for midnight.
	d.peoplePipe.FirstRun = d.lastPeople.IsZero()
	// No data yet: skip before trackedPipelineRun so a workspace that stays
	// without data writes no empty "people" row every cycle (the
	// phaseCustomTrackScan precedent). A failed check falls through so Run
	// reports the error in a tracked row.
	if has, err := d.peoplePipe.HasData(ctx); err != nil {
		d.logger.Printf("people: data check failed, running anyway: %v", err)
	} else if !has {
		// No Slack owner makes no cards, never cards for everyone (A13):
		// say why, once a day.
		if known, err := d.peoplePipe.OwnerKnown(); err != nil {
			d.logger.Printf("people: owner check failed: %v", err)
		} else if !known {
			d.logSkipOnce(now, "people", "no Slack account with a known user, so no people cards (people cards are made only for the people you work with)")
		}
		// Current source eligibility can remove all input from an old window.
		// Drop that empty descriptor without claiming success for newer data.
		if err := d.peoplePipe.AcknowledgeWindow(ctx); err != nil {
			d.logger.Printf("people: %v", err)
		}
		return
	}

	d.trackedPipelineRun("people", func() pipelineRunStats {
		n, err := d.peoplePipe.Run(ctx)
		if err != nil {
			d.logger.Printf("people cards error: %v", err)
			// A shutdown mid-run is not a failed attempt: the next start
			// resumes the users still without a card.
			if !isBenignShutdownErr(ctx, err) && !digest.ProviderDeferred(err) {
				d.recordPeopleAttempt(date)
			}
		} else if o := d.peoplePipe.LastOutcome(); o == guide.OutcomeNoData || o == guide.OutcomeNoOwner {
			// No data despite the pre-check (a transient pre-check failure,
			// or the window moved between the two), or no owner yet: no
			// stamp, retry.
			d.logger.Printf("people: run found no data; not stamping")
		} else {
			if n > 0 {
				d.logger.Printf("generated %d people card(s)", n)
			}
			previous := d.lastPeople
			d.lastPeople = now
			if !d.peoplePipe.RunStartedAt.IsZero() {
				d.lastPeople = d.peoplePipe.RunStartedAt
			}
			if stampErr := d.saveLastPeople(); stampErr != nil {
				d.lastPeople = previous
				err = fmt.Errorf("saving people success stamp: %w", stampErr)
			} else {
				if ackErr := d.peoplePipe.AcknowledgeWindow(ctx); ackErr != nil {
					d.logger.Printf("people: %v", ackErr)
				}
			}
		}
		inTok, outTok, cost, totalAPI := d.peoplePipe.AccumulatedUsage()
		return pipelineRunStats{items: n, inTok: inTok, outTok: outTok, cost: cost, totalAPI: totalAPI, err: err}
	})
}

// phaseInbox runs the inbox detection pipeline (mechanical, no AI):
// Slack/Jira/Calendar/Gmail/IMAP triggers, briefing_ready, auto-resolve,
// archive. Runs after digest/tracks/people so detectors see fresh data.
func (d *Daemon) phaseInbox(ctx context.Context) {
	if !d.config.Inbox.Enabled {
		return
	}
	if d.inboxPipe == nil {
		return
	}
	if !d.applyInboxOwner(time.Now()) {
		return
	}

	d.trackedPipelineRun("inbox", func() pipelineRunStats {
		created, resolved, err := d.inboxPipe.Run(ctx)
		if err != nil {
			d.logger.Printf("inbox error: %v", err)
		} else if created > 0 || resolved > 0 {
			d.logger.Printf("inbox: %d new, %d resolved", created, resolved)
		}
		inTok, outTok, cost, totalAPI := d.inboxPipe.AccumulatedUsage()
		if inTok > 0 || outTok > 0 {
			d.logger.Printf("inbox: %d+%d tokens", inTok, outTok)
		}
		return pipelineRunStats{
			items: created + resolved, inTok: inTok, outTok: outTok,
			cost: cost, totalAPI: totalAPI, err: err,
		}
	})
}

// ideasLockSkipLogThrottle bounds how often phaseIdeas LOGS a lock-held skip
// (GB7): the phase is polled every daemon tick, so a long-running CLI
// backfill would otherwise flood the log with an identical skip line on
// every single tick for its entire duration. The skip itself is never
// throttled — only the log line.
const ideasLockSkipLogThrottle = 10 * time.Minute

// phaseIdeas runs the ideas & decisions registry pipeline (Gmail/Jira
// pre-digests, then the stage-2 consolidator). Runs after inbox so the
// registry sees fresh digests/transcripts. Gated on ideas.enabled FIRST,
// before even the nil-pipe check: wireIdeasPipeline attaches an ideas.Pipeline
// unconditionally now (Task 3), shared with the independently-gated
// phaseStreamDigests, so d.ideasPipe is non-nil even when the registry
// consolidator itself is off — without this gate, a disabled registry would
// still fall through to the throttle and ACQUIRE the backfill lock below for
// nothing (the quirk this gate closes). Throttled to once per
// ideas.mine_interval_hours (default 6 when unset/non-positive, the
// DefaultIdeasMineIntervalHours precedent) — the phasePeopleCards pattern.
// When the throttle says it's time to run, phaseIdeas ACQUIRES the same
// cross-process backfill lock a CLI `ideas mine --from` backfill takes
// (spec §5, GB7) for the duration of its run, released on return — mutual
// exclusion now runs both ways: the daemon steps aside for an in-progress
// CLI backfill exactly as the CLI steps aside for an in-progress daemon
// cycle, instead of only ever checking freshness read-only. The throttle
// check runs BEFORE the lock acquire so an idle poll tick (nothing due to
// run yet) never touches the lock file at all.
func (d *Daemon) phaseIdeas(ctx context.Context) {
	if !d.config.Ideas.Enabled {
		return
	}
	if d.ideasPipe == nil {
		return
	}
	now := time.Now()
	if !d.ideasThrottleElapsed(now) {
		return
	}

	release, err := ideas.AcquireBackfillLock(d.config.WorkspaceDir(), "daemon")
	if err != nil {
		d.ideasMu.Lock()
		if d.lastIdeasLockSkip.IsZero() || now.Sub(d.lastIdeasLockSkip) >= ideasLockSkipLogThrottle {
			d.logger.Printf("ideas: skipping cycle — %v", err)
			d.lastIdeasLockSkip = now
		}
		d.ideasMu.Unlock()
		return
	}
	defer release()

	_, _ = d.runIdeasTracked(func() (int, error) { return d.ideasPipe.Run(ctx) })
}

// runIdeasTracked runs one ideas run (run) as pipeline_runs "ideas" and
// stamps the lastIdeas throttle whenever it ran, error or not, unless it has
// to wait for the model: the legacy phase's run and the ideas.consolidate primitive's.
func (d *Daemon) runIdeasTracked(run func() (int, error)) (int, error) {
	now := time.Now()
	var proposed int
	var runErr error
	d.trackedPipelineRun("ideas", func() pipelineRunStats {
		// The pipeline instance outlives this cycle — and is shared with
		// phaseStreamDigests — so both its drop counters and its usage
		// counters are lifetime totals across BOTH phases: log/report this
		// run's delta, never the running sum, or phaseStreamDigests' stage-1
		// tokens double-count into this phase's reported usage too.
		dropped0, rejected0 := d.ideasPipe.AccumulatedDrops()
		inTok0, outTok0, cost0, totalAPI0 := d.ideasPipe.AccumulatedUsage()
		proposed, runErr = run()
		if runErr != nil {
			d.logger.Printf("ideas error: %v", runErr)
		} else if proposed > 0 {
			d.logger.Printf("ideas: proposed %d", proposed)
		}
		if dropped, rejected := d.ideasPipe.AccumulatedDrops(); dropped > dropped0 || rejected > rejected0 {
			d.logger.Printf("ideas: slack_refs_dropped=%d refs_rejected=%d", dropped-dropped0, rejected-rejected0)
		}
		// The throttle advances whenever the pipeline RAN, error or not.
		// ideas.Run's partial-failure contract already carries the state:
		// every floor is honest about what was actually consumed, so
		// unconsumed material simply waits. Retrying an erroring pipeline on
		// the very next cycle buys nothing but repeated AI cost — and one
		// stuck account would otherwise pin the whole phase to every cycle.
		// A run that has to wait for the model did not run: it is due again
		// next cycle.
		d.ideasMu.Lock()
		if digest.ProviderDeferred(runErr) {
			d.ideasWaitedAt = now
		} else {
			d.lastIdeas = now
			d.saveLastIdeas()
		}
		d.ideasMu.Unlock()
		inTok, outTok, cost, totalAPI := d.ideasPipe.AccumulatedUsage()
		return pipelineRunStats{items: proposed, inTok: inTok - inTok0, outTok: outTok - outTok0, cost: cost - cost0, totalAPI: totalAPI - totalAPI0, err: runErr}
	})
	return proposed, runErr
}

// streamsLockSkipLogThrottle is the ideasLockSkipLogThrottle precedent
// applied to phaseStreamDigests' own lock-skip log line.
const streamsLockSkipLogThrottle = 10 * time.Minute

// phaseStreamDigests runs the ideas registry's stage-1 Gmail/Jira stream
// pre-digests (ideas.Pipeline.RunStreamDigests) on its own schedule and gate
// (streams.enabled), independent of the stage-2 consolidator's phaseIdeas —
// the stream digests feed the Desktop Digests tab on their own. Runs right
// before phaseIdeas so both stages see the freshest inbox/digest state, and
// shares the same ideas.Pipeline instance (and its AI-usage accumulation)
// since both stages belong to the same package. Throttled to once per
// streams.interval_hours (default DefaultStreamsIntervalHours when
// unset/non-positive), and takes the same cross-process backfill lock
// phaseIdeas does — the two never interleave consumption of the same
// account floors — with the same log-throttle-not-skip-throttle shape (GB7).
func (d *Daemon) phaseStreamDigests(ctx context.Context) {
	if !d.config.Streams.Enabled {
		return
	}
	if d.ideasPipe == nil {
		return
	}
	interval := time.Duration(d.config.Streams.IntervalHours) * time.Hour
	if d.config.Streams.IntervalHours <= 0 {
		interval = time.Duration(config.DefaultStreamsIntervalHours) * time.Hour
	}
	now := time.Now()
	if !d.lastStreams.IsZero() && now.Sub(d.lastStreams) < interval {
		return
	}

	release, err := ideas.AcquireBackfillLock(d.config.WorkspaceDir(), "daemon")
	if err != nil {
		if d.lastStreamsLockSkip.IsZero() || now.Sub(d.lastStreamsLockSkip) >= streamsLockSkipLogThrottle {
			d.logger.Printf("stream-digests: skipping cycle — %v", err)
			d.lastStreamsLockSkip = now
		}
		return
	}
	defer release()

	d.trackedPipelineRun("stream-digests", func() pipelineRunStats {
		// The pipeline instance is shared with phaseIdeas, so AccumulatedUsage
		// is a lifetime total across BOTH phases — snapshot before the run and
		// report only this phase's own delta (the phaseIdeas precedent),
		// otherwise phaseIdeas' stage-2 tokens (from an earlier or later cycle
		// sharing the same instance) would double-count into this phase too.
		inTok0, outTok0, cost0, totalAPI0 := d.ideasPipe.AccumulatedUsage()
		err := d.ideasPipe.RunStreamDigests(ctx)
		if err != nil {
			d.logger.Printf("stream-digests error: %v", err)
		}
		// A pure provider wait is still due; account input receipts keep its
		// original bounds. Ordinary/mixed errors retain the legacy throttle.
		if !digest.ProviderDeferred(err) {
			d.lastStreams = now
			d.saveLastStreams()
		}
		inTok, outTok, cost, totalAPI := d.ideasPipe.AccumulatedUsage()
		return pipelineRunStats{inTok: inTok - inTok0, outTok: outTok - outTok0, cost: cost - cost0, totalAPI: totalAPI - totalAPI0, err: err}
	})
}

// phaseReactionCommands polls each connected Slack account's reactions.list for
// owner reactions whose emoji is in the dictionary and dispatches them as
// agent-actions. Gated by reaction_commands.enabled (FEAT-01: off = zero API
// calls). reaction_commands.interval_hours > 0 throttles; the default (0)
// polls every cycle — a reaction is a command the owner is waiting on, so the
// poll rides every tick and every `Sync Now`, and runs right after the Slack
// sync, before the other source syncs and the AI pipelines (runSync). Two
// costs of that placement, accepted: a revoked-but-present Slack token fails
// reactions.list and records an error pipeline_runs row every cycle (the
// phaseSlackSync shape), and a backlog burst spends up to maxDispatchPerRun
// compose calls before Calendar/Gmail/Jira sync. Detection is idempotent (the
// ledger, REACT-03), so an in-memory throttle is enough — a restart simply
// re-polls and re-dispatches nothing already seen.
func (d *Daemon) phaseReactionCommands(ctx context.Context) {
	// A reaction from the owner's dictionary is the owner's gesture (D3):
	// the poll and the runs it dispatches are owner-started, so they run
	// while background AI is paused.
	// Nobody watches the poll, though: a command that has to wait for the
	// local model is background work that waits.
	ctx = localonly.WithBackgroundWait(aiconsent.WithOwnerStarted(ctx))
	if !d.config.ReactionCommands.Enabled {
		// Nobody polls, so reactions placed now must not fire when the
		// feature comes back: clear the event seed stamps (a no-op read when
		// none is set).
		d.resetReactionEventSeeds()
		return
	}
	// A Slack source the organization's policy forbids (#608) polls
	// nothing; like a disabled feature it clears the event seed stamps, so
	// reactions placed while it was forbidden never fire once it is allowed
	// again.
	if !d.sourceAllowed("slack") {
		d.resetReactionEventSeeds()
		return
	}
	if d.reactionCmdPipe == nil || d.db == nil {
		return
	}
	// A Slack-less install (Google/Jira-only — the feature is on by default)
	// has nothing to poll: skip before the tracked run so no 0-item
	// pipeline_runs row lands every cycle (the phaseSlackSync precedent).
	accounts, err := d.db.ListEnabledSlackAccounts()
	if err != nil {
		d.logger.Printf("reaction-commands: listing slack accounts: %v", err)
		return
	}
	if len(accounts) == 0 {
		return
	}
	now := time.Now()
	if d.config.ReactionCommands.IntervalHours > 0 {
		interval := time.Duration(d.config.ReactionCommands.IntervalHours) * time.Hour
		if !d.lastReactionCmd.IsZero() && now.Sub(d.lastReactionCmd) < interval {
			// A throttled cycle polls nothing, but nobody listening still
			// means reactions placed now must not fire later.
			if d.reactionEventsUnheard() {
				d.resetReactionEventSeeds()
			}
			return
		}
	}

	d.setReactionDispatch()
	sink := d.reactionEventSink()
	d.trackedPipelineRun("reaction-commands", func() pipelineRunStats {
		dispatched, err := d.reactionCmdPipe.Run(ctx, sink)
		switch {
		case isBenignShutdownErr(ctx, err):
			// Cancelled, not failed (the slack-sync row's rule).
			d.logger.Printf("reaction-commands: stopped by %s", fetchStopReason(ctx))
			err = nil
		case err != nil:
			d.logger.Printf("reaction-commands error: %v", err)
		case dispatched > 0:
			d.logger.Printf("reaction-commands: dispatched %d", dispatched)
		}
		// A cancelled poll did not finish: the next cycle polls again
		// instead of waiting out the interval.
		if ctx.Err() == nil {
			d.lastReactionCmd = now
		}
		return pipelineRunStats{items: dispatched, err: err}
	})
}

// resetReactionEventSeeds clears the reaction-event seed stamps; an error is
// logged.
func (d *Daemon) resetReactionEventSeeds() {
	if d.db == nil {
		return
	}
	if err := d.db.ResetReactionEventsSeeded(); err != nil {
		d.logger.Printf("reaction-commands: resetting event seeds: %v", err)
	}
}

// reactionEventSink is the reaction poll's sink: the cycle's bus. With no bus
// wired, a sink nobody listens on (never a typed nil) so the pipeline clears
// its event seed stamps. With a bus wired whose Begin failed this cycle, nil:
// the state is left alone, because a reset would drop the reactions placed
// meanwhile.
func (d *Daemon) reactionEventSink() reactioncmd.EventSink {
	switch {
	case d.cycleEvents != nil:
		return d.cycleEvents
	case d.automationEvents == nil:
		return noReactionBus{}
	}
	return nil
}

// reactionEventsUnheard reports that no recipe can receive reaction events
// this cycle: no bus is wired, or the cycle's bus has no listener. A wired
// bus whose Begin failed (cycleEvents nil) is unknown, not unheard.
func (d *Daemon) reactionEventsUnheard() bool {
	if d.automationEvents == nil {
		return true
	}
	return d.cycleEvents != nil && !d.cycleEvents.Wants(automations.SlackReactionAdded)
}

// noReactionBus is the reaction poll's sink when the cycle has no event bus
// (automations not wired): it wants nothing and drops everything.
type noReactionBus struct{}

func (noReactionBus) Wants(string) bool            { return false }
func (noReactionBus) Publish(...automations.Event) {}

// memoryBackfillWaitMax is how long memory waits for a running history
// backfill row, counted from the row's started_at (#578). Dual path with the
// Desktop's FeatureReadiness.memoryBackfillWaitMax: the Memory tab says
// "Waiting for history to load" for exactly this window.
const memoryBackfillWaitMax = 24 * time.Hour

// memoryWaitsForBackfill reports whether phaseMemory holds this cycle for the
// history backfill (#578, docs/features/history-backfill.md § Memory gate).
// Extraction is oldest-first behind a watermark, so the gate only keeps
// memory's FIRST run off a half-loaded month: once a memory run has
// succeeded, its watermark is past anything a backfill lands, and waiting
// would only stall memory. Before that it waits for a running row (a held one
// included), at most memoryBackfillWaitMax after the row started; a paused
// row (a revoked account) never holds it, and neither does the kill switch
// (sync.backfill_days <= 0: the phase does not run, so the rows never end).
// Dual path with the Desktop's FeatureReadiness.memoryWaitsForHistory.
func (d *Daemon) memoryWaitsForBackfill() (bool, error) {
	if d.config.Sync.BackfillDays <= 0 {
		return false, nil
	}
	lastDone, err := d.db.GetLatestPipelineRunStartedAt("memory")
	if err != nil {
		return false, err
	}
	if lastDone != "" {
		return false, nil
	}
	now := time.Now()
	if d.memoryNow != nil {
		now = d.memoryNow()
	}
	return d.db.HasRunningHistoryBackfillSince(now.Add(-memoryBackfillWaitMax))
}

// phaseMemory runs the memory consolidation pipeline (vault reconcile, entity
// seeding, episode extraction). Runs after inbox, before next-step. The
// pipeline records its own pipeline_runs row (source="daemon", see
// SetMemoryPipeline), so there is no trackedPipelineRun wrapper here — except
// for a failed open through SetMemoryPipelineOpener, which has no pipeline to
// record it. Errors are logged and never abort the cycle; watermark freeze on
// failure is the pipeline's own business (MEM-04).
func (d *Daemon) phaseMemory(ctx context.Context) {
	if !d.config.Memory.Enabled {
		d.logger.Printf("memory: disabled, skipping")
		return
	}
	if why := d.memoryOffOnAOH(); why != "" {
		d.logger.Printf("memory: skipping: %s", why)
		return
	}
	if d.db != nil {
		active, err := d.memoryWaitsForBackfill()
		if err != nil {
			// Unknown backfill state: skip rather than fail open — running
			// extraction past an unfinished backfill moves its watermark
			// over rows that have not landed yet.
			d.logger.Printf("memory: skipping cycle, history backfill check failed: %v", err)
			return
		}
		if active {
			d.logger.Printf("memory: waiting for the history backfill to finish")
			return
		}
	}
	if d.memoryPipe == nil && d.memoryOpen != nil {
		p, err := d.memoryOpen()
		if err != nil {
			d.recordMemoryOpenFailure(err)
			return
		}
		d.memoryOpenFailed.msg = ""
		d.SetMemoryPipeline(p)
	}
	if d.memoryPipe == nil {
		return
	}
	stats, err := d.memoryPipe.Run(ctx)
	if errors.Is(err, memory.ErrLocked) {
		// A CLI consolidate/seed/reindex holds the memory lock — skip this
		// cycle, the next one picks up where the other run left off.
		d.logger.Printf("memory: skipping cycle — %v", err)
		return
	}
	if err != nil {
		d.logger.Printf("memory error: %v", err)
		return
	}
	if stats.Seeded > 0 || stats.Episodes > 0 || stats.WindowsFailed > 0 {
		d.logger.Printf("memory: %d seeded, %d episode(s) from %d window(s) (%d failed, %d quarantined, %d refs rejected)",
			stats.Seeded, stats.Episodes, stats.Windows, stats.WindowsFailed, stats.WindowsQuarantined, stats.RefsRejected)
	}
}

// phaseNextStep refreshes AI next-step suggestions for active targets whose
// suggestion is missing or stale (regenerated after a user edit). Runs after
// inbox so any targets just surfaced/created are included.
func (d *Daemon) phaseNextStep(ctx context.Context) {
	if !d.config.Targets.NextStep.Enabled {
		return
	}
	if d.nextStepPipe == nil {
		return
	}
	d.trackedPipelineRun("next_step", func() pipelineRunStats {
		n, attempted, err := d.nextStepPipe.GenerateAllNextSteps(ctx)
		switch {
		case err != nil:
			d.logger.Printf("next-step error: %v", err)
		case attempted > 0 && n == 0:
			// Distinguish "every selected target failed" from "nothing
			// needed a refresh" — both used to record identically as
			// items_found=0 with no error, so an owner could not tell a
			// silently-failing batch from a quiet one.
			err = fmt.Errorf("next-step: all %d selected target(s) failed this cycle", attempted)
			d.logger.Printf("%v", err)
		case n > 0:
			d.logger.Printf("next-step: refreshed %d target(s)", n)
		}
		return pipelineRunStats{items: n, err: err}
	})
}

// phaseCustomTrackScan is the custom-track slot's legacy scan (until the
// custom-tracks move is done): it runs the enabled custom tracks bound to no
// watch recipe over recent activity, appending timeline events (a bound
// track is its recipe's, phaseWatchSlot). Runs before auto-track extraction
// so folds land. Compound-gated on Digest.Enabled too: the activity it scans
// (db.GetScanActivity) includes digest-derived events, so with digest off
// there is materially less for it to find — the same "tracks mine digests"
// dependency phaseTracks has (and the same Desktop dual path,
// ReadinessFeature.runsOnlyWithDigests, #575).
func (d *Daemon) phaseCustomTrackScan(ctx context.Context) {
	if !d.config.Tracks.Enabled || !d.config.Digest.Enabled {
		return
	}
	if d.customTracksPipe == nil {
		return
	}
	// Nothing to scan (no custom track, or every one has spent today's
	// failure budget): skip before trackedPipelineRun so the day's error rows
	// are not buried under a 0-item "done" row every cycle — the
	// day-plan/briefing/people budget precedent. A failed check falls through
	// so Run reports the same error in a tracked row.
	if due, err := d.customTracksPipe.HasDueTracks(); err == nil && !due {
		return
	}
	d.trackedPipelineRun("custom_tracks", func() pipelineRunStats {
		n, err := d.customTracksPipe.Run(ctx)
		if err != nil {
			d.logger.Printf("custom tracks error: %v", err)
		} else if n > 0 {
			d.logger.Printf("custom tracks: created %d event(s)", n)
		}
		return pipelineRunStats{items: n, err: err}
	})
}

// phaseBriefing generates the daily briefing once per scheduled day.
func (d *Daemon) phaseBriefing(ctx context.Context) { d.phaseBriefingAt(ctx, time.Now()) }

// phaseBriefingAt is phaseBriefing at the cycle's clock now.
func (d *Daemon) phaseBriefingAt(ctx context.Context, now time.Time) {
	if !d.config.Briefing.Enabled {
		return
	}
	if d.briefingPipe == nil || !d.shouldRunBriefingAt(now) || !d.briefingHasOwner(now) {
		return
	}
	today := now.Format("2006-01-02")
	d.trackedPipelineRun("briefing", func() pipelineRunStats {
		id, err := d.briefingPipe.RunForDate(ctx, today)
		if errors.Is(err, db.ErrNoOwner) {
			// No owner is a benign skip: no budget, one line a day. The
			// briefingHasOwner gate normally catches it before this run is
			// tracked; this covers a daemon with no DB of its own.
			d.logNoOwnerOnce(now, "briefing")
			err = nil
		}
		if err != nil {
			// A real failure (AI generate/parse/store error) reached this
			// point — RunForDate's benign skips (no owner, handled above;
			// "no data yet", (0, nil)) never consume budget; only a real
			// error does. A refusal because background AI is paused, and a
			// call that has to wait for the local model, are deferred, not an attempt.
			if !errors.Is(err, aiconsent.ErrPaused) && localonly.AsWait(err) == nil {
				d.recordBriefingAttempt(today)
			}
			d.logger.Printf("briefing error: %v", err)
		} else if id > 0 {
			d.logger.Printf("generated briefing (id=%d)", id)
			d.lastBriefing = now
			d.saveLastBriefing()
		}
		items := 0
		if id > 0 {
			items = 1
		}
		inTok, outTok, cost, totalAPI := d.briefingPipe.AccumulatedUsage()
		return pipelineRunStats{
			items: items, inTok: inTok, outTok: outTok,
			cost: cost, totalAPI: totalAPI, err: err,
		}
	})
}

// applyInboxOwner hands the inbox pipeline this cycle's owner (the resolver
// does the Slack → Google → Jira fallback, so Calendar/Gmail detection works
// on an install without Slack). It reports false when the phase should skip:
// no owner identity is a benign skip, logged once per UTC day. A lookup error
// clears the pipeline's owner without logging, so Run resolves again and
// reports the failure once — logged as the phase's error and recorded in
// pipeline_runs — rather than running on last cycle's owner. No DB → Run
// resolves from its own.
func (d *Daemon) applyInboxOwner(now time.Time) bool {
	if d.db == nil {
		return true
	}
	owner, err := d.db.ResolveOwner()
	if err != nil {
		d.inboxPipe.SetOwner(db.Owner{})
		return true
	}
	if !owner.Known() {
		d.logNoOwnerOnce(now, "inbox")
		return false
	}
	d.inboxPipe.SetOwner(owner)
	return true
}

// autoMarkRead marks digests as read based on Slack read cursors.
// Safe to call when db is nil (no-op).
func (d *Daemon) autoMarkRead() {
	if d.db == nil {
		return
	}
	digestsMarked, tracksMarked, err := d.db.AutoMarkReadFromSlack()
	if err != nil {
		d.logger.Printf("auto-mark read error: %v", err)
	} else if digestsMarked > 0 || tracksMarked > 0 {
		d.logger.Printf("auto-marked %d digest(s), %d track(s) as read", digestsMarked, tracksMarked)
	}
}

func (d *Daemon) lastPeoplePath() string {
	return filepath.Join(d.config.WorkspaceDir(), "last_people.txt")
}

func (d *Daemon) loadLastPeople() {
	data, err := os.ReadFile(d.lastPeoplePath())
	if err != nil {
		return
	}
	unix, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return
	}
	d.lastPeople = time.Unix(unix, 0)
	d.logger.Printf("restored last people time: %s", d.lastPeople.Format(time.RFC3339))
}

func (d *Daemon) saveLastPeople() error {
	data := strconv.FormatInt(d.lastPeople.Unix(), 10)
	if err := fsutil.WriteFileAtomic(d.lastPeoplePath(), []byte(data), 0o600); err != nil {
		d.logger.Printf("failed to save last people time: %v", err)
		return err
	}
	return nil
}

func (d *Daemon) lastIdeasPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "last_ideas.txt")
}

func (d *Daemon) loadLastIdeas() {
	data, err := os.ReadFile(d.lastIdeasPath())
	if err != nil {
		return
	}
	unix, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return
	}
	d.lastIdeas = time.Unix(unix, 0)
	d.logger.Printf("restored last ideas time: %s", d.lastIdeas.Format(time.RFC3339))
}

func (d *Daemon) saveLastIdeas() {
	data := strconv.FormatInt(d.lastIdeas.Unix(), 10)
	if err := os.WriteFile(d.lastIdeasPath(), []byte(data), 0o600); err != nil {
		d.logger.Printf("failed to save last ideas time: %v", err)
	}
}

func (d *Daemon) lastStreamsPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "last_streams.txt")
}

func (d *Daemon) loadLastStreams() {
	data, err := os.ReadFile(d.lastStreamsPath())
	if err != nil {
		return
	}
	unix, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return
	}
	d.lastStreams = time.Unix(unix, 0)
	d.logger.Printf("restored last streams time: %s", d.lastStreams.Format(time.RFC3339))
}

func (d *Daemon) saveLastStreams() {
	data := strconv.FormatInt(d.lastStreams.Unix(), 10)
	if err := os.WriteFile(d.lastStreamsPath(), []byte(data), 0o600); err != nil {
		d.logger.Printf("failed to save last streams time: %v", err)
	}
}

// shouldRunBriefing checks if the daily briefing should run now.
func (d *Daemon) shouldRunBriefing() bool {
	return d.shouldRunBriefingAt(time.Now())
}

// shouldRunBriefingAt is the briefing gate at a given clock. Runs at most once
// per calendar day, after the configured briefing.hour — except the first
// briefing on a fresh install (briefingFresh), which does not wait for the
// hour. The budget still applies, so the bypass moves the first run earlier
// without adding a run.
func (d *Daemon) shouldRunBriefingAt(now time.Time) bool {
	if !d.lastBriefing.IsZero() && sameCalendarDay(d.lastBriefing, now) {
		return false
	}

	targetHour := d.config.Briefing.Hour
	if targetHour <= 0 {
		targetHour = config.DefaultBriefingHour
	}
	// briefingFresh queries the DB, so it is asked only when the hour refuses.
	if now.Hour() < targetHour && !d.briefingFresh() {
		return false
	}

	if d.briefingAttemptsExhausted(now.Format("2006-01-02")) {
		return false
	}
	// The clearing of the Inbox deleted today's brief: it was made, here or
	// on the other host, and only the owner makes a second one (Run Now
	// asks no gate). In doubt none is made.
	made, err := d.briefRemembered(now)
	if err != nil {
		d.logger.Printf("briefing: not made while it is unknown whether today's was: %v", err)
		return false
	}
	return !made
}

// briefingFresh reports a fresh install: no briefing ever generated, neither
// a last_briefing.txt stamp nor a briefings row, and the Inbox, with its
// briefs, was never cleared (db.FreshStartMoment). A nil DB or a DB
// error reads as not fresh, so the hour gate keeps applying.
//
// Dual path: the Desktop's readiness model mirrors this rule in
// WatchtowerDesktop/Sources/WatchtowerCore/Services/FeatureReadiness.swift —
// change both together.
func (d *Daemon) briefingFresh() bool {
	if d.db == nil || !d.lastBriefing.IsZero() {
		return false
	}
	has, err := d.db.HasAnyBriefing()
	if err != nil {
		d.logger.Printf("briefing: fresh-install check failed, keeping the hour gate: %v", err)
		return false
	}
	if has {
		return false
	}
	cleared, err := freshstart.Load(context.Background(), d.db)
	if err != nil {
		d.logger.Printf("briefing: fresh-install check failed, keeping the hour gate: %v", err)
		return false
	}
	return cleared.T == 0
}

func sameCalendarDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func (d *Daemon) lastBriefingPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "last_briefing.txt")
}

func (d *Daemon) loadLastBriefing() {
	data, err := os.ReadFile(d.lastBriefingPath())
	if err != nil {
		return
	}
	unix, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return
	}
	d.lastBriefing = time.Unix(unix, 0)
	d.logger.Printf("restored last briefing time: %s", d.lastBriefing.Format(time.RFC3339))
}

func (d *Daemon) saveLastBriefing() {
	data := strconv.FormatInt(d.lastBriefing.Unix(), 10)
	if err := os.WriteFile(d.lastBriefingPath(), []byte(data), 0o600); err != nil {
		d.logger.Printf("failed to save last briefing time: %v", err)
	}
}

// attemptMarker is the on-disk shape of a real-attempt budget: the calendar
// date the count applies to, plus how many real (error-producing) attempts
// have been made on that date. Encoded as "date,attempts" — a plain-text
// extension of the bare-timestamp `<name>.txt` marker family (last_briefing.txt
// et al.), not a new mechanism.
type attemptMarker struct {
	date     string
	attempts int
}

func loadAttemptMarker(path string) attemptMarker {
	data, err := os.ReadFile(path)
	if err != nil {
		return attemptMarker{}
	}
	date, countStr, ok := strings.Cut(strings.TrimSpace(string(data)), ",")
	if !ok {
		return attemptMarker{}
	}
	n, err := strconv.Atoi(countStr)
	if err != nil {
		return attemptMarker{}
	}
	return attemptMarker{date: date, attempts: n}
}

func saveAttemptMarker(path string, m attemptMarker) error {
	data := m.date + "," + strconv.Itoa(m.attempts)
	return os.WriteFile(path, []byte(data), 0o600)
}

func (d *Daemon) dayPlanAttemptsPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "day_plan_attempts.txt")
}

// loadDayPlanAttempts restores the day-plan real-attempt budget from disk at
// daemon start, so an already-exhausted budget stays exhausted across a
// restart instead of resetting to zero.
func (d *Daemon) loadDayPlanAttempts() {
	m := loadAttemptMarker(d.dayPlanAttemptsPath())
	d.dayPlanAttemptDate = m.date
	d.dayPlanAttempts = m.attempts
}

// recordDayPlanAttempt registers one real (error-producing) day-plan attempt
// for date, resetting the counter first if date is a new calendar day, and
// persists the result immediately so a crash right after does not lose it.
func (d *Daemon) recordDayPlanAttempt(date string) {
	if d.dayPlanAttemptDate != date {
		d.dayPlanAttemptDate = date
		d.dayPlanAttempts = 0
	}
	d.dayPlanAttempts++
	if err := saveAttemptMarker(d.dayPlanAttemptsPath(), attemptMarker{date: date, attempts: d.dayPlanAttempts}); err != nil {
		d.logger.Printf("failed to save day-plan attempt marker: %v", err)
	}
	// Logged once, the moment the budget is actually spent — not on every
	// later cycle's silent skip — so the owner can tell "gave up for today"
	// (this line, plus maxDailyAIAttempts error rows already in
	// pipeline_runs) apart from "not generated yet" (no rows, no line) in the
	// daemon log without drowning it in a repeat every poll interval.
	if d.dayPlanAttempts == maxDailyAIAttempts {
		d.logger.Printf("dayplan: giving up for %s after %d failed attempts, will retry tomorrow", date, d.dayPlanAttempts)
	}
}

// dayPlanAttemptsExhausted reports whether the day-plan budget for date has
// already been spent (maxDailyAIAttempts real failures). A different date
// (including one never recorded) is never exhausted — the budget resets
// every calendar day.
func (d *Daemon) dayPlanAttemptsExhausted(date string) bool {
	return d.dayPlanAttemptDate == date && d.dayPlanAttempts >= maxDailyAIAttempts
}

func (d *Daemon) briefingAttemptsPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "briefing_attempts.txt")
}

// loadBriefingAttempts is the briefing counterpart to loadDayPlanAttempts.
func (d *Daemon) loadBriefingAttempts() {
	m := loadAttemptMarker(d.briefingAttemptsPath())
	d.briefingAttemptDate = m.date
	d.briefingAttempts = m.attempts
}

// recordBriefingAttempt is the briefing counterpart to recordDayPlanAttempt.
func (d *Daemon) recordBriefingAttempt(date string) {
	if d.briefingAttemptDate != date {
		d.briefingAttemptDate = date
		d.briefingAttempts = 0
	}
	d.briefingAttempts++
	if err := saveAttemptMarker(d.briefingAttemptsPath(), attemptMarker{date: date, attempts: d.briefingAttempts}); err != nil {
		d.logger.Printf("failed to save briefing attempt marker: %v", err)
	}
	// See recordDayPlanAttempt's comment: logged once, when the budget is
	// actually spent.
	if d.briefingAttempts == maxDailyAIAttempts {
		d.logger.Printf("briefing: giving up for %s after %d failed attempts, will retry tomorrow", date, d.briefingAttempts)
	}
}

// briefingAttemptsExhausted is the briefing counterpart to
// dayPlanAttemptsExhausted.
func (d *Daemon) briefingAttemptsExhausted(date string) bool {
	return d.briefingAttemptDate == date && d.briefingAttempts >= maxDailyAIAttempts
}

// rollupBudgetDate returns the calendar date the daily-rollup attempt budget
// is keyed on for the instant now: the UTC date, not local. A pure,
// clock-free function (now is a parameter, not read internally) so the
// UTC-vs-local choice is unit-testable with a fixed instant whose local and
// UTC dates differ, independent of the machine's own time zone — see
// rollupAttemptsExhausted's doc comment for why UTC is correct here.
func rollupBudgetDate(now time.Time) string {
	return now.UTC().Format("2006-01-02")
}

func (d *Daemon) rollupAttemptsPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "rollup_attempts.txt")
}

// loadRollupAttempts is the daily-rollup counterpart to loadDayPlanAttempts.
func (d *Daemon) loadRollupAttempts() {
	m := loadAttemptMarker(d.rollupAttemptsPath())
	d.rollupAttemptDate = m.date
	d.rollupAttempts = m.attempts
}

// recordRollupAttempt is the daily-rollup counterpart to
// recordDayPlanAttempt/recordBriefingAttempt.
func (d *Daemon) recordRollupAttempt(date string) {
	if d.rollupAttemptDate != date {
		d.rollupAttemptDate = date
		d.rollupAttempts = 0
	}
	d.rollupAttempts++
	if err := saveAttemptMarker(d.rollupAttemptsPath(), attemptMarker{date: date, attempts: d.rollupAttempts}); err != nil {
		d.logger.Printf("failed to save rollup attempt marker: %v", err)
	}
	// See recordDayPlanAttempt's comment: logged once, when the budget is
	// actually spent. The daemon's rollup call is not wrapped in
	// trackedPipelineRun (unlike day-plan/briefing), so this line is the
	// owner's only signal that the rollup gave up for the day — there is no
	// pipeline_runs error row to fall back on.
	if d.rollupAttempts == maxDailyAIAttempts {
		d.logger.Printf("rollup: giving up for %s after %d failed attempts, will retry tomorrow", date, d.rollupAttempts)
	}
}

// rollupAttemptsExhausted is the daily-rollup counterpart to
// dayPlanAttemptsExhausted/briefingAttemptsExhausted.
//
// Deliberately keyed on the UTC calendar date, not local, unlike the other
// two budgets: RunDailyRollup computes its own window in UTC ("M12 fix: use
// UTC for consistent timezone-independent digest deduplication",
// internal/digest/pipeline.go), so keying this budget on the local date would
// let the budget's day boundary and the rollup's own day boundary drift apart
// by hours outside UTC — a budget spent on "today local" while the rollup
// still targets "yesterday UTC", or a free budget the moment local midnight
// passes even though the UTC day (and the rollup it targets) hasn't changed.
func (d *Daemon) rollupAttemptsExhausted(date string) bool {
	return d.rollupAttemptDate == date && d.rollupAttempts >= maxDailyAIAttempts
}

func (d *Daemon) peopleAttemptsPath() string {
	return filepath.Join(d.config.WorkspaceDir(), "people_attempts.txt")
}

// loadPeopleAttempts is the people-cards counterpart to loadDayPlanAttempts.
func (d *Daemon) loadPeopleAttempts() {
	m := loadAttemptMarker(d.peopleAttemptsPath())
	d.peopleAttemptDate = m.date
	d.peopleAttempts = m.attempts
}

// recordPeopleAttempt is the people-cards counterpart to recordDayPlanAttempt.
func (d *Daemon) recordPeopleAttempt(date string) {
	if d.peopleAttemptDate != date {
		d.peopleAttemptDate = date
		d.peopleAttempts = 0
	}
	d.peopleAttempts++
	if err := saveAttemptMarker(d.peopleAttemptsPath(), attemptMarker{date: date, attempts: d.peopleAttempts}); err != nil {
		d.logger.Printf("failed to save people attempt marker: %v", err)
	}
	// See recordDayPlanAttempt's comment: logged once, when the budget is
	// actually spent.
	if d.peopleAttempts == maxDailyAIAttempts {
		d.logger.Printf("people: giving up for %s after %d failed attempts, will retry tomorrow", date, d.peopleAttempts)
	}
}

// peopleAttemptsExhausted is the people-cards counterpart to
// dayPlanAttemptsExhausted.
func (d *Daemon) peopleAttemptsExhausted(date string) bool {
	return d.peopleAttemptDate == date && d.peopleAttempts >= maxDailyAIAttempts
}

// runDayPlanPhases runs Phases 7 and 8 over one owner resolved once for the
// cycle, so a lookup error is logged once per cycle, not once per phase.
func (d *Daemon) runDayPlanPhases(ctx context.Context, now time.Time) {
	if !d.config.DayPlan.Enabled || d.dayPlanPipeline == nil || d.db == nil {
		return
	}
	owner := d.dayPlanOwner(now)
	d.runDayPlanPhase(ctx, now, owner)
	d.runDayPlanConflictPhase(ctx, now, owner)
}

// shouldRunDayPlan returns true when the day-plan pipeline should generate a
// plan: enabled, hour gate passed (briefing.hour — the Morning brief's one
// time; skipped for the first plan on a fresh install, dayPlanFresh),
// real-attempt budget not exhausted today, a known owner, no plan yet for
// today.
func (d *Daemon) shouldRunDayPlan(now time.Time, owner db.Owner) bool {
	if d.dayPlanPipeline == nil {
		return false
	}
	cfg := d.config.DayPlan
	if !cfg.Enabled {
		return false
	}
	targetHour := d.config.Briefing.Hour
	if targetHour <= 0 {
		targetHour = config.DefaultBriefingHour
	}
	// dayPlanFresh queries the DB, so it is asked only when the hour refuses.
	if now.Hour() < targetHour && !d.dayPlanFresh() {
		return false
	}
	date := now.Format("2006-01-02")
	if d.lastDayPlanDate == date {
		return false
	}
	if d.dayPlanAttemptsExhausted(date) {
		return false
	}
	if d.db == nil {
		return true
	}
	if !owner.Known() {
		return false
	}
	existing, _ := d.db.GetDayPlan(owner.ID, date)
	return existing == nil
}

// dayPlanFresh reports a fresh install: no day plan ever generated, no
// day_plans row at all. DB-only, because lastDayPlanDate is in memory and
// lost on restart. A nil DB or a DB error reads as not fresh, so the hour
// gate keeps applying.
//
// Dual path: the Desktop's readiness model mirrors this rule in
// WatchtowerDesktop/Sources/WatchtowerCore/Services/FeatureReadiness.swift —
// change both together.
func (d *Daemon) dayPlanFresh() bool {
	if d.db == nil {
		return false
	}
	has, err := d.db.HasAnyDayPlan()
	if err != nil {
		d.logger.Printf("day plan: fresh-install check failed, keeping the hour gate: %v", err)
		return false
	}
	return !has
}

// runDayPlanPhase is Phase 7: generate today's day plan once per day after
// the configured hour, immediately after the briefing phase.
func (d *Daemon) runDayPlanPhase(ctx context.Context, now time.Time, owner db.Owner) {
	if !d.config.DayPlan.Enabled {
		return
	}
	if !d.shouldRunDayPlan(now, owner) {
		return
	}
	if d.db == nil {
		return
	}
	date := now.Format("2006-01-02")
	d.trackedPipelineRun("day_plan", func() pipelineRunStats {
		plan, err := d.dayPlanPipeline.Run(ctx, dayplan.RunOptions{UserID: owner.ID, Owner: owner, Date: date})
		items := 0
		if plan != nil {
			items = 1
		}
		inTok, outTok, cost, totalAPI := d.dayPlanPipeline.AccumulatedUsage()
		if err != nil {
			// shouldRunDayPlan already filtered out the "no owner"
			// case before Run was ever called (see its own gate above), so
			// every Run invocation reaching this point is a real attempt —
			// any error here is a real failure and consumes budget —
			// except a refusal because background AI is paused (deferred).
			if !errors.Is(err, aiconsent.ErrPaused) {
				d.recordDayPlanAttempt(date)
			}
			d.logger.Printf("dayplan: generation failed: %v", err)
		} else {
			d.lastDayPlanDate = date
			d.logger.Printf("dayplan: generated plan for %s", date)
		}
		return pipelineRunStats{items: items, inTok: inTok, outTok: outTok, cost: cost, totalAPI: totalAPI, err: err}
	})
}

// runDayPlanConflictPhase is Phase 8: every cycle, sync calendar items and
// re-detect conflicts on today's plan. Fires a log notice on false→true flip.
// Unlike runDayPlanPhase, this has no shouldRunDayPlan to inherit a
// cfg.Enabled check from — it previously had no Enabled gate of its own at
// all, so disabling day_plan after a plan already existed for today left
// this phase syncing/re-detecting conflicts on it forever.
func (d *Daemon) runDayPlanConflictPhase(ctx context.Context, now time.Time, owner db.Owner) {
	if !d.config.DayPlan.Enabled {
		return
	}
	if d.dayPlanPipeline == nil || d.db == nil || !owner.Known() {
		return
	}
	userID := owner.ID
	date := now.Format("2006-01-02")

	prev, _ := d.db.GetDayPlan(userID, date)
	if prev == nil {
		return
	}
	prevHad := prev.HasConflicts

	if err := d.dayPlanPipeline.SyncCalendarItemsForDate(ctx, userID, date); err != nil {
		d.logger.Printf("dayplan: sync calendar items: %v", err)
	}
	if err := d.dayPlanPipeline.DetectConflicts(ctx, userID, date); err != nil {
		d.logger.Printf("dayplan: detect conflicts: %v", err)
	}

	updated, _ := d.db.GetDayPlan(userID, date)
	if updated != nil && !prevHad && updated.HasConflicts {
		summary := ""
		if updated.ConflictSummary.Valid {
			summary = updated.ConflictSummary.String
		}
		d.logger.Printf("dayplan: conflicts detected: %s", summary)
	}
}

// markAccessOK stamps an account's access_ok_at after a pass that reached
// the source (#601). A failure is logged: the lease clock then just keeps
// its older value.
func (d *Daemon) markAccessOK(source string, id int64) {
	if d.db == nil {
		return
	}
	if err := d.db.MarkAccountAccessOK(source, id); err != nil {
		d.logger.Printf("%s: account %d: record access: %v", source, id, err)
	}
}

// recordJiraClientRejected marks a Jira account whose OAuth client Atlassian
// refused: status 'error' (never 'revoked', so PURGE-01 schedules no purge),
// code invalid_client for an account tied to a company, unknown_client for
// one on no company (#1887 P5). Only a new sign-in clears it.
func (d *Daemon) recordJiraClientRejected(id int64) {
	if d.db == nil {
		return
	}
	acct, err := d.db.GetJiraAccount(id)
	if err != nil {
		d.logger.Printf("jira: account %d: read account: %v", id, err)
		return
	}
	if acct.Status == "revoked" {
		// A revoked grant stays revoked: its purge notice must not be reset.
		// (A revocation another process records between this read and the
		// write below is overwritten — a narrow race, accepted: the account
		// still shows Re-login needed.)
		return
	}
	if err := d.db.SetJiraAccountAuthState(id, "error", jira.ClientRejectedCode(acct.CompanySlug)); err != nil {
		d.logger.Printf("jira: account %d: record auth state: %v", id, err)
	}
}

// recordClientRejected marks source's account id whose OAuth client the
// vendor refused (oauthclient.ErrClientRejected): status 'error' with
// invalid_client (tied to a company) or unknown_client (on none), never
// 'revoked', so PURGE-01 schedules no purge; a revoked, removed or purged row
// is left as it is (db.MarkAccountClientRejected). Only a new sign-in clears
// it.
func (d *Daemon) recordClientRejected(source string, id int64) {
	if d.db == nil {
		return
	}
	if _, err := d.db.MarkAccountClientRejected(source, id); err != nil {
		d.logger.Printf("%s: account %d: record auth state: %v", source, id, err)
	}
}

// SetRoutingJob installs the immutable routing snapshot captured per sync job.
// It is configured before Run; pipelines and their checkpoints remain intact.
func (d *Daemon) SetRoutingJob(bind func(context.Context, context.Context) (context.Context, context.Context)) {
	d.routingJob = bind
}

// SetRoutingWatch installs the routing publisher after the daemon owns its PID.
func (d *Daemon) SetRoutingWatch(watch func(context.Context)) { d.routingWatch = watch }

// SetAIWorkerPool shares admission with separately constructed coach factories.
func (d *Daemon) SetAIWorkerPool(pool *sessions.SessionPool) { d.aiWorkerPool = pool }

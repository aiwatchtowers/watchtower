import AppKit
import Foundation
import GRDB
import Observation
import WatchtowerCore

/// The Workbench tab (spec §6.1). Owned by `AppState` so a create or repair in
/// flight — and the selection — survive navigating away (house rule).
///
/// The daemon/CLI/MCP server write these tables from other processes, so
/// nothing here observes the DB: the view reloads on appear and the
/// notification center's 30 s poll reloads it (Task 18).
@MainActor
@Observable
final class WorkbenchesViewModel {
    /// The code viewer's file trees and open buffers (POC), here so unsaved
    /// edits survive switching panes and tabs.
    let codeFiles: CodeFilesCenter
    /// The owner asks: open lists, drafts and answers (spec 2026-10-03 Part 8).
    let asks: OwnerAsksViewModel
    /// The session decisions' Discuss chats (board #2640); AppState gives
    /// it the chat center where a CLI can run the assistant.
    let decisionDiscuss: SessionDecisionDiscussCenter
    /// Every line the app types into a session's prompt — an ask's answer,
    /// later the phone's input — one queue per session (PROJ-12). AppState
    /// passes its own; nil = one of the VM's own over `terminalCenter`.
    let lineDelivery: SessionLineDelivery
    /// The gates a line, an Esc and a permission answer pass (PROJ-16/21),
    /// shared by the phone's handlers and the Workchat (#711). AppState
    /// passes its own; nil without one.
    let sessionControl: SessionControl?

    private(set) var summaries: [WorkbenchSummary] = []
    /// `summaries` was read at least once, so an empty one means no workbench.
    private(set) var listWasRead = false
    @ObservationIgnored private var listReadError: String?
    /// The explanation was reached from Watchman's Try (`+FirstFolder`).
    var explainsForWatchman = false
    /// The workbench switcher's rows (board #250), read when its popover opens.
    private(set) var switcherSummaries: [WorkbenchSwitcherSummary] = []
    /// Why the last switcher read failed; the next successful read clears it.
    private(set) var switcherError: String?
    // Go-to palette state. Written only by WorkbenchesViewModel+GoTo.swift,
    // which cannot reach a `private(set)` setter from its own file.

    /// The go-to palette's sessions of every workbench (board #252), read
    /// when it opens; its workbenches are `switcherSummaries`.
    var goToSessions: [TerminalSession] = []
    /// Why the last palette read of the sessions failed; the next success clears it.
    var goToError: String?
    var selectedWorkbenchID: Int64? {
        didSet {
            // One thing is on screen: a project, or a standalone terminal.
            // Selecting a project also drills the panel into it.
            if let selectedWorkbenchID {
                selectedStandaloneID = nil
                drilledWorkbenchID = selectedWorkbenchID
            } else {
                drilledWorkbenchID = nil
            }
            refreshStickySection()
            if let selectedWorkbenchID, selectedWorkbenchID != oldValue { workbenchOpened?(selectedWorkbenchID) }
        }
    }
    private(set) var isCreating = false
    /// `workbench create` runs: the CLI may have stored a workbench whose id
    /// is not known here yet (`refusesInstall`).
    private var isCreatingRow = false
    private(set) var repairing: Set<Int64> = []
    private(set) var resyncing: Set<Int64> = []
    /// The last Re-run setup result per project, until the owner dismisses it.
    private(set) var resyncResults: [Int64: WorkbenchResynced] = [:]
    private(set) var resyncErrors: [Int64: String] = [:]
    var errorMessage: String?
    /// Why the last "Archive Closed Targets After" write failed, per
    /// workbench; the next successful write clears it.
    private(set) var archiveSettingErrors: [Int64: String] = [:]
    /// A failed save of the worktree setup command, per workbench.
    private(set) var worktreeSetupErrors: [Int64: String] = [:]
    /// Each workbench's methodology as `watchtower workbench methodology`
    /// last reported it (the Agent settings sheet, board #266).
    private(set) var methodology: [Int64: WorkbenchMethodologyState] = [:]
    /// The Agent settings sheet's last failure per workbench; nil once a call
    /// does everything it ran.
    private(set) var methodologyErrors: [Int64: String] = [:]
    /// Each workbench's latest methodology call: an older call's answer
    /// (a sheet's load still in flight when a picker changed) is dropped.
    @ObservationIgnored private var methodologyCallSeq: [Int64: Int] = [:]
    /// Project setup → Worktrees (#2987): the stored cleanup settings, the last
    /// failed write's error, an add's refusal text and the disk counts, per
    /// workbench. In memory only; a write replaces the settings with the CLI's
    /// answer, never an optimistic edit.
    private(set) var worktreeCleanup: [Int64: WorktreeCleanupSettings] = [:]
    private(set) var worktreeCleanupErrors: [Int64: String] = [:]
    private(set) var worktreeCleanupRefusals: [Int64: String] = [:]
    private(set) var worktreeDisk: [Int64: WorktreeDisk] = [:]
    /// Sequencing of the Worktrees reads and writes, per workbench; the rules
    /// are on `loadWorktreeCleanup`. `worktreeLoadSeq`: the screen's latest load
    /// (owns the disk scan). `worktreeReadSeq`: the latest settings read, a
    /// load's or a failed write's re-read. `worktreeWriteSeq` and
    /// `worktreeWritesInFlight`: the latest write and the writes still waiting
    /// for the CLI.
    @ObservationIgnored private var worktreeLoadSeq: [Int64: Int] = [:]
    @ObservationIgnored private var worktreeReadSeq: [Int64: Int] = [:]
    @ObservationIgnored private var worktreeWriteSeq: [Int64: Int] = [:]
    @ObservationIgnored private var worktreeWritesInFlight: [Int64: Int] = [:]
    /// Project setup → "Your instructions": the owner's texts per workbench,
    /// and the last refusal per field (the sheet keeps its draft on one).
    private(set) var instructions: [Int64: OwnerInstructionsState] = [:]
    private(set) var instructionErrors: [Int64: [InstructionField: String]] = [:]
    private(set) var installStatus: [Int64: WorkbenchInstallStatus] = [:]
    /// The default agent (Settings → Workbench → Default agent, D1) as last
    /// read: menus label themselves with it. A launch reads it afresh
    /// (`currentDefaultAgent`), since Settings saves from another window.
    private(set) var defaultAgent: AgentKind = .primary
    /// Opens only a confined, decoded raster mockup selected in an ask.
    @ObservationIgnored var openAskImage: @MainActor (URL) -> Bool = { NSWorkspace.shared.open($0) }
    /// Reads `workbench.default_agent`; AppState wires the config file. A
    /// test VM launches Claude Code unless it sets this.
    @ObservationIgnored var readDefaultAgent: @MainActor () -> AgentKind = { .primary }
    /// The organization policy (#608); AppState wires its center. An agent
    /// whose provider it forbids is neither offered nor started.
    @ObservationIgnored var managedPolicy: @MainActor () -> ManagedPolicy = { .none }
    /// The transcript home a relaunch of an agent that mints its own id looks
    /// in (`SessionAgent.transcriptHome`): Codex's is the login shell's
    /// CODEX_HOME (spec 2026-10-12 §7), resolved off the main thread; nil when
    /// the login shell did not answer (asked again on the next relaunch) —
    /// the relaunch then resets nothing.
    @ObservationIgnored var resolveAgentHome: (AgentKind) async -> URL? = { agent in
        await Constants.resolvedLoginEnvironment().flatMap { agent.session.transcriptHome(environment: $0) }
    }
    /// Why installing or repairing a project's install failed. It explains
    /// the Repair button, so it stays until a status read finds nothing to
    /// repair — the page's own `.task` read races `createWorkbench`'s and must
    /// not wipe it.
    private var installNotes: [Int64: String] = [:]
    /// Why the last status read failed; the next successful read clears it.
    private var statusReadErrors: [Int64: String] = [:]
    /// The page's error line, per project — never the shared `errorMessage`,
    /// where one project's failure would outlive a switch to another.
    var installErrors: [Int64: String] {
        installNotes.merging(agentSetupErrors.mapValues { byAgent in
            byAgent.keys.sorted().compactMap { byAgent[$0] }.joined(separator: " ")
        }) { note, setup in "\(note) \(setup)" }
            .merging(statusReadErrors) { note, read in "\(note) \(read)" }
    }
    /// Why the last setup of an agent's part (Setup, Set up Codex or
    /// Repair) failed, by workbench and registry id: the one state that
    /// warns while the part is not set up. Cleared by a successful run or a
    /// status whose row for that agent is whole.
    private(set) var agentSetupErrors: [Int64: [String: String]] = [:]

    /// Why the last setup of `agent`'s part in the workbench failed; nil
    /// when it did not, or a status since found the part whole.
    func setupError(projectID: Int64, agent: String) -> String? {
        agentSetupErrors[projectID]?[agent]
    }

    private func setSetupError(_ message: String?, projectID: Int64, agent: String) {
        var byAgent = agentSetupErrors[projectID] ?? [:]
        byAgent[agent] = message
        agentSetupErrors[projectID] = byAgent.isEmpty ? nil : byAgent
    }
    /// A project was created: Task 18 seeds its notification baseline.
    var onWorkbenchCreated: ((Workbench, _ installed: Bool) -> Void)?
    /// The embedded terminals. AppState passes its own; nil (most tests) =
    /// nothing launches.
    let terminalCenter: TerminalCenter?
    /// What the live sessions' agents are doing (board #312). AppState passes
    /// its own; nil = plain running dots.
    let agentStates: SessionAgentStateCenter?
    /// The sessions' report lines and the Session view's report (spec
    /// 2026-10-03-workbench-session-report Part 7). AppState wires its own;
    /// nil = rows without a report line, a Session view with nothing to show.
    @ObservationIgnored weak var sessionReports: SessionReportCenter?
    /// The spec review author loop's rounds per session (#1121).
    @ObservationIgnored weak var specReviewLoop: SpecReviewLoopCenter?
    /// Agent analytics (#298): the Analytics pane's reports. AppState wires
    /// its own; nil = a pane with nothing to show.
    @ObservationIgnored weak var agentAnalytics: AgentAnalyticsCenter?
    /// The agent coach (#1120): the Analytics pane's proposals. AppState
    /// wires its own; nil = a pane without the coach section.
    @ObservationIgnored weak var coach: CoachCenter?
    /// Watchman (#1823): the session strip's Watchman button, and which
    /// sessions show their Watchman view (`layout`).
    /// AppState wires its own; nil = a strip without it.
    @ObservationIgnored weak var watchman: WatchmanCenter? {
        didSet { watchman?.armingChanged = { [weak self] in self?.keepWatchmanPanes(before: $0) } }
    }

    /// A session's title on any workbench (the Watchman arm sheet's list).
    func sessionTitle(_ id: Int64) -> String? {
        terminalSessions.values.lazy.flatMap { $0 }.first { $0.id == id }?.title
    }
    /// The agent browser's panels (#3215), one per session.
    @ObservationIgnored var browserPanels = AgentBrowserHome.panels
    /// Takes the keyboard from a terminal that a panel is about to cover.
    @ObservationIgnored var releaseTerminalKeyboard: @MainActor () -> Void = { TerminalHostAttachment.releaseKeyboard(in: NSApp.keyWindow) }
    /// Which pane of a split has the keyboard: a drawer never opens over it by itself.
    @ObservationIgnored let paneKeyboard = WorkspacePaneKeyboard()
    @ObservationIgnored lazy var paneHoldsKeyboard: @MainActor (WorkspacePane, Int64) -> Bool = { [paneKeyboard] in
        paneKeyboard.isIn($0, projectID: $1)
    }
    /// Each workbench's **Agent browser** switch: a write in flight outlives the screen.
    @ObservationIgnored private var browserSwitches: [Int64: BrowserSwitchModel] = [:]

    func browserSwitch(projectID: Int64) -> BrowserSwitchModel {
        if let model = browserSwitches[projectID] { return model }
        let model = BrowserSwitchModel(scope: .workbench(projectID), pool: dbPool, runner: cli?.runner)
        browserSwitches[projectID] = model
        return model
    }

    /// The Analytics pane's period per workbench (7 days until picked).
    var analyticsPeriod: [Int64: AgentAnalyticsCenter.Period] = [:]
    /// The Analytics pane's agent filter per workbench (All until picked;
    /// an older CLI's refusal of `--agent` removes the entry).
    var analyticsAgent: [Int64: AgentAnalyticsCenter.Agent] = [:]
    /// The session (its uuid) whose detail the Analytics pane shows per
    /// workbench; none = the overview.
    var analyticsSession: [Int64: String] = [:]
    /// The workbenches whose Analytics pane shows the History screen
    /// (**History…**, #3124); a session detail opened meanwhile wins.
    var analyticsHistory: Set<Int64> = []
    /// The workbenches whose Analytics pane shows the tuning side panel
    /// (**Tune**, #1517); closed when analytics goes off or the workbench goes.
    var tuningOpen: Set<Int64> = []
    /// What each workbench's tuning panel shows (`tuneSession`); kept while
    /// the panel is closed, so Tune shows the same session again.
    var tuningState: [Int64: TuningPanelState] = [:]
    /// The workbenches whose tuning session is being started or resumed: a
    /// second Tune meanwhile is ignored.
    var startingTuning: Set<Int64> = []
    /// What Try Again runs once more after a failed start, per workbench.
    @ObservationIgnored var tuningRetry: [Int64: TuningRetry] = [:]
    /// Bumped when a workbench goes: a start or resume begun before applies
    /// nothing after it.
    @ObservationIgnored var tuningGeneration: [Int64: Int] = [:]
    /// The finished `propose_tuning_edit` steps already seen in a tuning
    /// session's Workchat: each new one reloads the coach's proposals once.
    @ObservationIgnored var tuningProposalSteps: Set<String> = []
    /// Whether each tuning session's last live snapshot was inside a turn:
    /// its end reloads the coach's proposals once (`tuningFeedChanged`).
    @ObservationIgnored var tuningTurnActive: [Int64: Bool] = [:]
    /// Runs after `tuneSession`'s read of the remembered session returns; a
    /// test's suspension point for a delete landing mid-read, nil otherwise.
    @ObservationIgnored var tuningReadReturned: (@MainActor () async -> Void)?
    /// A section of the Analytics overview to scroll to once per workbench
    /// (`CoachSectionsView.acceptedID` from the panel's Show in Accepted
    /// edits); the overview clears it after scrolling.
    var analyticsScroll: [Int64: String] = [:]

    /// The Analytics overview, scrolled to the section `id` (a session
    /// detail open beside the tuning panel goes back to the overview first).
    func showAnalyticsSection(_ id: String, projectID: Int64) {
        analyticsSession[projectID] = nil
        analyticsHistory.remove(projectID)
        analyticsScroll[projectID] = id
    }
    /// Session cleanup (board #535): the Clean Up screen, the placed
    /// sessions' cleanup and every delete's background cleanup (#1716).
    /// Held here, on the AppState-owned view model, so a run survives
    /// navigating away. AppState wires its own; nil = a deleted session's
    /// cleanup cannot run (it stays Not fully cleaned).
    @ObservationIgnored var sessionCleanup: SessionCleanupCenter?
    /// The sessions' stored cleanup results (`cleanup_result`), for the
    /// report's Cleanup line; a session without one has no entry.
    var cleanupRecords: [Int64: SessionCleanupRecord] = [:]
    /// The sessions a cleanup apply runs on (board #535) — the Clean Up
    /// screen's in a session's scope, a placed session's: the row is busy,
    /// it does not delete (✕, ⌘⌫, Delete) or start fresh, and shows
    /// "Cleaning up…".
    var cleaningUpSessions: Set<Int64> = []
    /// The automatic cleanups of finished placed sessions whose agent
    /// exited (session worktrees spec §9), per session; gone when done.
    @ObservationIgnored var placedCleanupRuns: [Int64: Task<Void, Never>] = [:]
    /// The deleted sessions waiting for their background cleanup, per
    /// workbench, in request order (board #1716, spec 2026-11-10 §1); the
    /// first one runs. A row here is hidden, its terminal closed, and it
    /// does not resume (`closedForCleanup`).
    var autoCleanupQueue: [Int64: [Int64]] = [:] {
        didSet { closedForCleanup = Set(autoCleanupQueue.values.joined()) }
    }
    /// The rows in `autoCleanupQueue`, kept with it: hidden, their terminal
    /// closed, and they do not resume.
    private(set) var closedForCleanup: Set<Int64> = []
    /// Per workbench, the row whose background cleanup has started (the
    /// apply may still wait for the slot); nil between rows.
    @ObservationIgnored var autoCleanupRunning: [Int64: Int64] = [:]
    /// Not fully cleaned rows in a transition — a Resume clearing the
    /// delete request, a Delete Anyway's DELETE, the listing of a Stop and
    /// Clean Up press: the other actions refuse the row meanwhile.
    var autoCleanupBusy: Set<Int64> = []
    /// Per row, the Resumes whose delete-request write is in flight: a
    /// further Resume of the same row joins them (every click resumes
    /// through that write, a fast A → B → A included), it is not refused
    /// as a transition. The row leaves `autoCleanupBusy` with the last.
    @ObservationIgnored var resumesClearing: [Int64: Int] = [:]
    /// Rows still marked deleted whose terminal was live at launch: queued
    /// for their cleanup once that terminal ends.
    @ObservationIgnored var deletingLiveAtLaunch: [Int64: PendingSessionDeletes.Entry] = [:]
    /// The launch re-queue's read of every deleting row. A seam for tests.
    @ObservationIgnored lazy var deletingRowsRead: @Sendable () async throws -> [TerminalSession] = { [dbPool] in
        try await dbPool.read { try TerminalSessionQueries.fetchDeleting($0, projectID: nil) }
    }
    /// A row's `delete_requested_at` read by id (`exists` false: the row is
    /// gone). A seam for tests.
    @ObservationIgnored lazy var deleteMarkRead: @Sendable (Int64) async throws -> (exists: Bool, mark: String?) = { [dbPool] id in
        try await dbPool.read { try TerminalSessionQueries.deleteRequestMark($0, id: id) }
    }
    /// The `delete_requested_at` each re-queued row (launch or hub
    /// reconnect) carried when it was queued: the hub may be deciding a
    /// close of it, so the cleanup only goes on while the mark is still
    /// this value (spec 2026-12-12-phone-session-close §5.2). Cleared when
    /// the row's re-queued run ends.
    @ObservationIgnored var requeuedMarks: [Int64: String] = [:]
    /// Clears a row's delete request for a Resume, only while it still
    /// carries the mark the Resume read; false when it does not (the hub
    /// marked the row anew). A seam for tests.
    @ObservationIgnored lazy var clearDeleteRequestWrite: @Sendable (Int64, String) async throws -> Bool = { [dbPool] id, mark in
        try await dbPool.write { try TerminalSessionQueries.clearDeleteRequested($0, id: id, ifMark: mark) }
    }
    /// The DELETE of a re-queued row, only while it still carries the mark
    /// it was queued with; false when it does not (the hub decided). A seam
    /// for tests.
    @ObservationIgnored lazy var commitMarkedDelete: @Sendable (Int64, String) async throws -> Bool = { [dbPool] id, mark in
        try await dbPool.write { try TerminalSessionQueries.delete($0, id: id, ifMark: mark) }
    }
    /// Rows the hub closed (`session_closed`) while their background
    /// cleanup ran: that run ends without a DELETE, a re-mark or a notice.
    @ObservationIgnored var closedWhileCleaning: Set<Int64> = []
    /// A deleted session whose background cleanup could not remove
    /// everything: its "Not fully cleaned: …" line (`SessionAutoCleanupOutcome`).
    /// In memory: the next launch cleans the row up again.
    var notFullyCleaned: [Int64: NotFullyCleanedMark] = [:] {
        didSet { closeStopSheetOfGoneRow() }
    }
    /// Per workbench, the Not fully cleaned rows (`fetchDeleting`, marked
    /// and not queued) for the finished group.
    var notFullyCleanedRows: [Int64: [TerminalSession]] = [:] {
        didSet { closeStopSheetOfGoneRow() }
    }
    /// The Not fully cleaned rows whose Clean Up Again is queued or runs:
    /// they stay listed, reading "Cleaning up…", until the outcome.
    var cleaningAgain: Set<Int64> = []
    /// The rows of `cleaningAgain` whose cleanup came from Stop and Clean
    /// Up…: that button stays on them while it runs.
    var cleaningAfterStop: Set<Int64> = []
    /// The open Stop and Clean Up sheet; nil = closed. It closes with its row.
    var stopConfirmation: StopConfirmation?
    /// The delete mark `stopConfirmation`'s row carried when it was listed:
    /// a Confirm acts only while the row still carries it.
    @ObservationIgnored var stopConfirmationMark: String?
    /// The process keys the owner confirmed, per queued row: its next
    /// cleanup takes them out as it starts, so they are used once. In memory
    /// only: a relaunch runs an ordinary cleanup.
    @ObservationIgnored var autoCleanupStopKeys: [Int64: [String]] = [:]
    /// The quiet notice of the background cleanups that ended clean, on the
    /// Undo bar's place for `cleanupNoticeDuration`; deletes in a row join
    /// into one.
    var cleanupNotice: SessionCleanupNotice?
    /// Each queued row's title, for the notice.
    @ObservationIgnored var autoCleanupTitles: [Int64: String] = [:]
    /// The queue's runner per workbench while it has work.
    @ObservationIgnored var autoCleanupWorkers: [Int64: Task<Void, Never>] = [:]
    /// What the shown notice joins.
    @ObservationIgnored var cleanupNoticeEntries: [(title: String, result: SessionCleanupPlan)] = []
    @ObservationIgnored var cleanupNoticeTask: Task<Void, Never>?
    /// The notice's wait. A seam for tests.
    @ObservationIgnored var cleanupNoticeSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// Set by the quit: no further background cleanup starts, and an
    /// outcome that arrives is dropped (the row keeps `delete_requested_at`).
    @ObservationIgnored var autoCleanupStopped = false
    /// The launch's re-queue read the deleting rows (once per view model).
    @ObservationIgnored var requeuedAtLaunch = false
    /// The launch's re-queue failed to read them: the next `reload` tries
    /// again.
    @ObservationIgnored var launchRequeueFailed = false
    /// A launch re-queue is under way (no second one starts beside it).
    @ObservationIgnored var launchRequeueRunning = false
    /// Told when an automatic cleanup starts waiting for another cleanup
    /// apply of its workbench to end (tests await it instead of a clock).
    @ObservationIgnored var placedCleanupWaitsForApply: (Int64) -> Void = { _ in }
    /// The Clean Up screen's applies this view model owns, per workbench
    /// (either scope): closing the screen or leaving the page cancels none.
    var sweepRuns: [Int64: Task<Bool, Never>] = [:]
    /// The scope each `sweepRuns` apply runs for: the screen says "Another
    /// cleanup is running" when it shows another scope.
    var sweepRunScopes: [Int64: SessionCleanupScope] = [:]
    /// The Clean Up screen per workbench while it is open (board #1107,
    /// spec 2026-10-26-worktree-cleanup-screen §3.1): page state in memory
    /// only, never a `WorkspacePane` or a `WorkspaceLayout` value.
    var cleanupScreens: [Int64: CleanupScreenState] = [:]
    /// The workbenches whose Project setup screen is open (#2731, Agent
    /// Settings before it, board #1150): in memory only, like
    /// `cleanupScreens`; one page screen at a time.
    var projectSetupScreens: Set<Int64> = []
    /// The section an open Project setup should scroll to, once
    /// (`takeProjectSetupSection`).
    var projectSetupSections: [Int64: ProjectSetupSection] = [:]
    /// The pane Files took the place of (#2731 §4.1), kept while Files is
    /// on screen: closing the last file brings it back (`settleFilesPane`).
    var filesReplacedPanes: [Int64: WorkspacePane] = [:]
    /// The file tab's ✕ met edits whose save was refused (#2731 §4.1), per
    /// workbench and code root: the header shows the Files pane's refusal
    /// dialog for the page's root's (`pendingFileCloseRefusals`).
    var fileCloseRefusals: [Int64: [CodeRoot: FileCloseRefusals]] = [:]
    /// The workbenches whose Decisions screen is open (board #2640): in
    /// memory only, like `projectSetupScreens`.
    var decisionsScreens: Set<Int64> = []
    /// Project setup's unsaved instruction text per workbench and field: it
    /// outlives the screen (a workbench switch, Esc, ✕) until Save stores
    /// it, and never shows in another workbench's field.
    var agentSettingsDrafts: [Int64: [InstructionField: String]] = [:]
    /// Per workbench, the one-time "old worktrees use ~N GB" hint while it
    /// is up (open question 2 of the cleanup spec, owner approved).
    var cleanupHints: [Int64: String] = [:]
    /// The workbenches whose hint plan finished this launch, whatever it
    /// found (a failed one is not retried on every visit).
    @ObservationIgnored var cleanupHintChecked: Set<Int64> = []
    /// The workbench whose hint plan runs: one at a time, app-wide.
    @ObservationIgnored var cleanupHintRunning: Int64?
    /// How long a page stays on screen before its hint plan starts.
    @ObservationIgnored var cleanupHintDelay: Duration = .seconds(30)
    /// The hint's wait; throws once its page goes away. A seam for tests.
    @ObservationIgnored var cleanupHintSleep: (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    /// The longest a hint plan may run before it is stopped and the slot
    /// freed.
    @ObservationIgnored var cleanupHintTimeLimit: Duration = .seconds(5 * 60)
    /// The wait for `cleanupHintTimeLimit`; throws once the plan ended first.
    /// A seam for tests.
    @ObservationIgnored var cleanupHintLimitSleep: @Sendable (Duration) async throws -> Void = {
        try await Task.sleep(for: $0)
    }
    /// The hint's clock (the 7-day re-check). A seam for tests.
    @ObservationIgnored var cleanupHintNow: () -> Date = { Date() }
    /// Where each session's agent works (board #565): the rows' place line
    /// and the header's worktree crumb.
    let sessionPlaces: SessionPlaceCenter
    /// The code root last worked out per workbench and session, with what
    /// it was worked out from (`codeRoot(sessionID:project:)`): view bodies
    /// read it without touching the disk again.
    @ObservationIgnored var codeRootMemo: [CodeRootMemoKey: CodeRootMemo] = [:]
    /// Per workbench: the panes besides Files a code jump can land in
    /// (Branch review, board #960), asked while one is key.
    @ObservationIgnored var codeDestinations: [Int64: [WeakCodeLocationDestination]] = [:]
    /// The ask link clicked last per workbench, while it runs
    /// (`clickAskLink`): a newer click cancels it, and so does its view
    /// (`owner`) going away.
    @ObservationIgnored var askLinkTasks: [Int64: AskLinkInFlight] = [:]
    /// How long an ask link waits for a session brought onto the page to
    /// prove its place. Internal for tests.
    @ObservationIgnored var askPlaceTimeout: Duration = .seconds(3)
    /// A target the Board of that workbench opens once it is on screen
    /// (`showTargetOnBoard`); the Board takes it (`takeBoardFocus`).
    var boardFocus: [Int64: Int64] = [:]
    /// By session: the task its Watchman panel opens once it is on screen
    /// (`revealTask`); the view takes it (`takeWatchmanTask`).
    var watchmanTasks: [Int64: Int64] = [:]
    /// Bumped per workbench after a board write made here outside the Board's
    /// own view model (Work on It's status, board #499): the Board reloads at
    /// once instead of at its next poll.
    var boardReloads: [Int64: Int] = [:]
    /// Each workbench's GitHub repository from its `origin` remote, for the
    /// Session view's PR links; `.some(nil)` = read, not on GitHub.
    var gitHubRepositories: [Int64: URL?] = [:]
    @ObservationIgnored var gitHubRepositoryReads: Set<Int64> = []
    /// A folder's GitHub repository (`origin`), by folder path: a merge
    /// card's PR lives in the repository its item was queued for.
    var folderGitHubRepositories: [String: URL?] = [:]
    @ObservationIgnored var folderGitHubRepositoryReads: Set<String> = []
    /// `git remote get-url origin` of a folder. A seam for tests.
    @ObservationIgnored var readOriginRemote: (URL) async -> String? = { await GitHubRemote.readOrigin(folder: $0) }
    /// Runs `watchtower terminal title` for a session row; nil without a CLI. A seam for tests.
    @ObservationIgnored var titleService: ((TerminalSession) async throws -> TerminalTitleResult)?
    @ObservationIgnored var now: () -> Date = Date.init

    // Session state. Written only by WorkbenchesViewModel+Sessions.swift, which
    // cannot reach a `private(set)` setter from its own file.

    /// Each project's `terminal_sessions` rows, most recently active first.
    var terminalSessions: [Int64: [TerminalSession]] = [:]
    /// Standalone terminals (`project_id` NULL), most recently active first.
    var standaloneSessions: [TerminalSession] = []
    /// The left panel's level 2: the project drilled into (nil = level 1).
    /// Always nil or `selectedWorkbenchID`: selecting a project drills into
    /// it, Back sets it to nil.
    var drilledWorkbenchID: Int64?
    /// Whether the left panel is shown. Persisted under the key the view's
    /// `@AppStorage` used (the `projects.` prefix predates the rename, spec
    /// 2026-10-02 A1), so the owner's choice carries over.
    var panelVisible: Bool {
        didSet { defaults.set(panelVisible, forKey: Self.panelVisibleKey) }
    }
    static let panelVisibleKey = "projects.panelVisible"
    /// The standalone terminal on screen; mutually exclusive with
    /// `selectedWorkbenchID` (setting a project clears it).
    var selectedStandaloneID: Int64?
    /// Sessions whose `--resume` exited non-zero within
    /// `resumeFailureWindow` of launch: the pane offers "Start fresh".
    var resumeFailed: Set<Int64> = []
    /// Why the last session action failed, keyed by project (nil =
    /// standalone) — never the shared `errorMessage`, where one project's
    /// failure would follow a switch. The next action on it clears it.
    var sessionActionErrors: [Int64?: String] = [:]
    /// The row whose open last yielded to another one's, by project
    /// (`rowRunning`).
    @ObservationIgnored var yieldedOpens: [Int64?: Int64] = [:]
    /// Why the last list load failed; the next successful load clears it
    /// (kept apart so a load after a failed action does not wipe that error).
    var sessionLoadErrors: [Int64?: String] = [:]
    /// Layouts touched this run; the rest are read from `defaults`.
    var layouts: [Int64: WorkspaceLayout] = [:]
    /// The panel's dragged session orders touched this run (key nil = the
    /// standalone terminals); the rest are read from `defaults`.
    var sessionOrders: [Int64?: [Int64]] = [:]
    /// The sessions panel's "▸ N finished" folds touched this run (board
    /// #480); the rest are read from `defaults`.
    var finishedGroupFolds: [Int64: Bool] = [:]
    /// The goals whose fold in the sessions panel is open, by workbench,
    /// touched this run; the rest are read from `defaults`.
    var goalFolds: [Int64: Set<Int64>] = [:]
    /// The on-screen session's kept panel section (spec
    /// 2026-10-12-sessions-panel-design §3.3): a session finishing in front
    /// of the owner keeps its main-list slot until another one comes on
    /// screen (`refreshStickySection`).
    var stickySection: SessionPanelSections.Sticky?
    /// The sessions panel's keyboard highlight (spec
    /// 2026-10-12-sessions-panel-design §4.4): the row ↑ ↓ move over and ⌘⌫
    /// deletes, apart from the session on screen; moving it opens nothing.
    var panelCursor: Int64?
    /// Bumped to hand the keyboard to the sessions panel
    /// (`requestPanelKeyboard`): its key view takes first responder.
    var panelKeyboardSerial = 0
    /// Failed AI-title attempts per session id, this run only.
    @ObservationIgnored var titleAttempts: [Int64: Int] = [:]
    /// Consecutive "no owner message yet" title answers per session; at
    /// `maxNotYetTitledPolls` the poll leaves it until the owner switches back.
    @ObservationIgnored var notYetTitledStreak: [Int64: Int] = [:]
    /// When each running resume launched, until its process exits.
    @ObservationIgnored var resumeStarts: [Int64: Date] = [:]
    /// The launch-time reattach (`startHostReattach`, board #496): a launch
    /// waits for it, so a row whose run the host still holds is adopted,
    /// not relaunched beside it.
    @ObservationIgnored var hostReattach: Task<Void, Never>?
    /// The loop that adopts runs started outside the app
    /// (`followOutsideRuns`).
    @ObservationIgnored var outsideRunsLoop: Task<Void, Never>?
    /// The last look for them failed: logged once per streak.
    @ObservationIgnored var outsideRunsFailing = false
    /// The v1-host restart's list (`HostRestartList`, go hub spec §8 p. 4b),
    /// read by the reattach and the attachment sweep; nil (tests, unless
    /// they set one) = no list.
    @ObservationIgnored var hostRestartListURL: URL?
    /// Projects an `openMostRecentSession` is running for, and targets a
    /// `workOn` is running for: a double click must not create two rows.
    @ObservationIgnored var openingSession: Set<Int64> = []
    @ObservationIgnored var workingOnTarget: Set<Int64> = []
    /// Per workbench, one line about where its last new session started
    /// when that was not the plain choice (spec 2026-10-14-session-worktrees
    /// §7: "Started in the folder: …", a `base_dirty` or worktree warning);
    /// nil once a start had nothing to say. Shown above the sessions panel.
    var startNotice: [Int64: String] = [:]
    /// Per workbench, the last start's placement turn (decide, make the
    /// worktree, insert the row): the next start awaits it before deciding,
    /// so two starts at one moment do not both see the folder free (§4).
    @ObservationIgnored var placementTurns: [Int64: Task<Void, Never>] = [:]
    /// Rows a start inserted whose launch has not returned yet, by id: they
    /// count as live for the next start's decision.
    @ObservationIgnored var startingRows: [Int64: TerminalSession] = [:]
    /// New agent rows on screen while their start decides the place and
    /// makes the worktree: the pane shows "Starting…" instead of a Resume
    /// button until the launch.
    var preparingSessions: Set<Int64> = []
    /// Set (by AppState): new workbench agent sessions start in Go —
    /// `workbench session start`, then the pane attaches to the run Go
    /// launched (Go hub 3 Task 8, `startInGo`). Unset (no CLI), the Swift
    /// launch path starts them.
    @ObservationIgnored var goSessionStart: GoSessionStartWait?
    /// A seam for tests: the pause between two looks at a launch's record
    /// (`confirmStart`).
    @ObservationIgnored var startConfirmationSleep: @MainActor (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// Per workbench, the starts that began (`beginStart`) and were not
    /// withdrawn (`withdrawStart`), by ticket: `startNoticeSerial` at each
    /// one's begin. The highest ticket is the latest start (#1190).
    @ObservationIgnored var startsBegun: [Int64: [Int: Int]] = [:]
    /// Per workbench, the lines `startNotice` was joined from (`setStartNotice`).
    @ObservationIgnored var startNoticeLines: [Int64: [StartNoticeLine]] = [:]
    /// The sentences each session's last launch left on its workbench's
    /// `startNotice`, by row (`showLaunchNotice`).
    @ObservationIgnored var launchNoticeLines: [Int64: LaunchNoticeLine] = [:]
    /// Counts the lines `setStartNotice` has shown, so a start knows which
    /// lines came after it began.
    @ObservationIgnored var startNoticeSerial = 0
    /// `startNoticeSerial` when each recent ticket was taken (`beginSwitch`,
    /// `beginBackgroundStart`): a start's snapshot of the notice is taken
    /// with its ticket, at its entry point, before its first await.
    @ObservationIgnored var noticeSerialAtTicket: [Int: Int] = [:]
    /// Per workbench, the ticket of the session switch the owner asked for
    /// last (`beginSwitch`); only that switch may still move the layout.
    @ObservationIgnored var latestSwitch: [Int64: Int] = [:]
    /// The switch that opens an ask or a closed list, per workbench: its
    /// session comes on screen for the drawer, so it closes no other drawer.
    @ObservationIgnored var drawerSwitch: [Int64: Int] = [:]
    /// The drawers open when the latest switch began, per workbench: only
    /// those close for what it puts on screen, however long it takes.
    @ObservationIgnored var drawersAtSwitch: [Int64: Set<OpenDrawer>] = [:]
    @ObservationIgnored var switchSerial = 0
    @ObservationIgnored var titleTask: Task<Void, Never>?
    /// Standalone list reads started; only the latest one is applied.
    @ObservationIgnored var standaloneLoads = 0
    /// Per project, session list reads started and the newest one applied.
    struct SessionLoads {
        var started = 0
        var applied = 0
    }
    @ObservationIgnored var workbenchLoads: [Int64: SessionLoads] = [:]
    /// Reads a project's sessions. A seam for tests (overlapping reads).
    @ObservationIgnored lazy var readWorkbenchSessions: (Int64) async throws -> [TerminalSession] = { [dbPool] projectID in
        try await dbPool.read { try TerminalSessionQueries.fetchForWorkbench($0, projectID: projectID) }
    }
    /// The title poll's wait. A seam for tests.
    @ObservationIgnored var titleSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// The deleted sessions whose DELETE waits for the Undo window (board
    /// #480, PROJ-17): hidden from every read here, restored by Undo,
    /// committed when the window ends or the app quits. Here, on the
    /// AppState-owned view model, so the toast and its Undo survive
    /// navigating away. A change of the hidden ids is reported to
    /// `onPendingDeletesChanged`.
    var pendingDeletes = PendingSessionDeletes() {
        didSet {
            if oldValue.ids != pendingDeletes.ids {
                onPendingDeletesChanged?(pendingDeletes.ids)
                onHiddenSessionsChanged?(pendingDeletes.ids)
            }
        }
    }
    /// The hidden ids changed: a refused Remove of the Workbench module
    /// asks again (`AppState.removalBlocker`).
    @ObservationIgnored var onPendingDeletesChanged: ((Set<Int64>) -> Void)?
    /// The same change for the Go hub's `desktop_view` (`HubCenter.follow`).
    @ObservationIgnored var onHiddenSessionsChanged: ((Set<Int64>) -> Void)?
    /// Waits out the Undo window, then commits the batch; re-armed by every
    /// delete, cancelled by Undo and the quit commit.
    @ObservationIgnored var deleteCommitTask: Task<Void, Never>?
    /// The deleted sessions whose process is still closing (up to
    /// `TerminalCenter.killGrace`): the batch never commits while one of
    /// its rows is here.
    @ObservationIgnored var closingDeletes: Set<Int64> = []
    /// Sessions whose batch left `pendingDeletes` and whose delete write
    /// (`delete_requested_at`, or the standalone DELETE) has not settled:
    /// still deleted as far as the owner can tell, so the ask explain chat's
    /// folder treats them as gone (`deletingSessionIDs`). Observed: a view
    /// that hides them (the decisions lists) shows them again the moment a
    /// failed write settles, without waiting for another change.
    var committingDeletes: Set<Int64> = []
    /// Sessions whose delete write succeeded in this run (left on a new
    /// delete of the same row). Observed: a view that hid them while they
    /// were deleting keeps them hidden until its own read shows the delete
    /// (`SessionDecisionsViewModel.deletedSessions`), rather than show its
    /// older read of them alive.
    var committedDeletes: Set<Int64> = []
    /// The window ran out while a row of the batch was still closing: the
    /// last close to finish commits the batch.
    @ObservationIgnored var deleteCommitDue = false
    /// Every deferred DELETE write in flight (the timer's and the quit's):
    /// the quit waits on it, bounded by `quitDeleteWait`.
    @ObservationIgnored let deleteWrites = DispatchGroup()
    /// How long the quit commit of the Undo batch may hold the quit: the
    /// write's busy budget plus 3 s, so a write that waited the whole budget
    /// still lands (board #588).
    nonisolated static let defaultQuitDeleteWait = TimeInterval(DBLockInstrumentation.busyTimeoutMS) / 1000 + 3
    /// `defaultQuitDeleteWait`; a seam for tests.
    @ObservationIgnored var quitDeleteWait: TimeInterval = WorkbenchesViewModel.defaultQuitDeleteWait
    /// Arms the quit's bound: calls `fire` once `quitDeleteWait` has passed.
    /// A seam for tests, which fire it by hand.
    @ObservationIgnored var quitDeleteTimeout: @Sendable (TimeInterval, @escaping @Sendable () -> Void) -> Void = { bound, fire in
        DispatchQueue.global(qos: .userInitiated).asyncAfter(deadline: .now() + bound, execute: fire)
    }
    /// The Undo window's wait. A seam for tests.
    @ObservationIgnored var deleteSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// Runs deferred DELETEs in one write — the only DELETE path of the
    /// deferred delete, the timer's and the quit's. Off the main actor. A seam for
    /// tests (a failing or a slow write).
    @ObservationIgnored lazy var commitSessionDeletes: @Sendable ([Int64]) async throws -> Void = { [dbPool] ids in
        try await dbPool.write { db in
            for id in ids { try TerminalSessionQueries.delete(db, id: id) }
        }
    }
    /// Marks workbench rows deleted in one write when the Undo window ends
    /// or the app quits (`delete_requested_at`, board #1716): they leave
    /// every list and wait for their background cleanup. Off the main actor.
    /// A seam for tests.
    /// Returns the ids it marked: a row already marked (by the hub, for a
    /// phone close) is not its to clean up.
    @ObservationIgnored lazy var commitDeleteRequests: @Sendable ([Int64], Date) async throws -> Set<Int64> = { [dbPool] ids, at in
        try await dbPool.write { db in try TerminalSessionQueries.markDeleteRequested(db, ids: ids, at: at) }
    }

    /// The owner changed something in a project (a comment, a status): the
    /// notification policy must not report it back (Task 18).
    var onOwnerWrite: ((Int64, WorkbenchSubject) -> Void)?
    /// A session of the target runs now, however it was started
    /// (`TerminalCenter.onRowRunning`): Watchman's notice that nobody works
    /// on it goes.
    @ObservationIgnored var onWorkStarted: ((_ target: Int64) -> Void)?
    /// Where Work on It's status write goes (`targets.work_on`), set by
    /// AppState; nil: the write fails with the daemon's sentence.
    @ObservationIgnored var tower: (any TowerSending)?
    /// Closes every embedded terminal of a project (SIGHUP → SIGKILL).
    /// AppState wires it to `TerminalCenter.closeAll(where:)` over the
    /// project's sessions in initWorkbenches; a project with none is a no-op,
    /// so calling it twice is harmless.
    var closeTerminal: ((Int64) async -> Void)?
    /// A workbench was deleted here, or left the list (deleted by the CLI):
    /// AppState lets the code questions forget it (their rows went with the
    /// delete). Calling it twice is harmless.
    var onWorkbenchRemoved: ((Int64) -> Void)?
    /// Another workbench is selected, for the Stream Deck. Only the running
    /// app sets it, so a test's view model writes no preferences.
    @ObservationIgnored var workbenchOpened: ((Int64) -> Void)?
    /// Whether the Workbench tab is what the owner is looking at (AppState:
    /// sidebar on Projects, main window visible). The git status refresh
    /// runs only then. Unwired = never on screen.
    var isTabOnScreen: () -> Bool = { false }
    /// `refreshOnPoll`'s visibility gate (board #731).
    @ObservationIgnored private var pollRefreshGate = ForegroundRefreshGate()
    /// The reload `setOnScreen` started — held so tests can await it.
    @ObservationIgnored private(set) var onScreenRefresh: Task<Void, Never>?
    /// The project a delete is running for; the page disables Delete meanwhile.
    private(set) var deletingWorkbenchID: Int64?
    /// Why the last delete failed; the page shows it in an alert.
    var deleteError: String?
    /// Why the last **Session Target** change failed (board #1352); the
    /// sessions panel shows it in an alert.
    var sessionTargetError: String?
    /// Each workbench's board tree for the row menu's **Session Target ▸**,
    /// read when its session rows come on screen.
    var sessionTargetRoots: [Int64: [WorkbenchBoardNode]] = [:] {
        didSet { sessionTargetIndex = sessionTargetRoots.mapValues(SessionTargetBranch.index) }
    }
    /// `sessionTargetRoots` indexed by target id (`SessionTargetBranch.index`),
    /// built when the tree is read rather than on every render of the place
    /// lines. Observed: the place lines re-render on a new tree through it.
    private(set) var sessionTargetIndex: [Int64: [Int64: SessionTargetBranch.Entry]] = [:]
    /// Each workbench's session work links and lane worktrees on disk
    /// (board #987), read with its session list; the row's place line.
    var sessionWork: [Int64: SessionWorkSnapshot] = [:]
    /// `loadSessionWork`'s reads started per workbench: only the latest applies.
    @ObservationIgnored var sessionWorkReads: [Int64: Int] = [:]
    /// Which lane worktree roots exist (a seam for tests; stat'ed off the main actor).
    @ObservationIgnored var statLaneRoots: @Sendable (Set<String>) async -> Set<String> = { roots in
        await WorkbenchesViewModel.existingLaneRoots(roots)
    }
    /// The worktrees the last delete kept because work was in them
    /// (`keptWorktreesNotice`): a neutral line under the list, not an error,
    /// until the owner dismisses it or the next delete replaces it.
    var deleteNotice: String?
    /// The last board drift check per workbench (PROJ-07, `workbench check`).
    /// Kept here, not on the board pane, so a result survives navigation.
    private(set) var drift: [Int64: WorkbenchDriftReport] = [:]
    /// Why the last drift check of a project failed; the next success clears it.
    private(set) var driftErrors: [Int64: String] = [:]
    private var driftCheckedAt: [Int64: Date] = [:]
    /// The Fix sessions the drift popover started, per workbench, newest
    /// last (spec 2026-10-20 §4); one is "live" while its agent works
    /// (`liveDriftFix`).
    var driftFixSessions: [Int64: [DriftFixSession]] = [:]
    /// The workbenches whose Fix start is in flight: a second press then
    /// starts nothing.
    var startingDriftFix: Set<Int64> = []
    private var checkingDrift: Set<Int64> = []
    /// How often the open Board pane re-runs the check (git work in the folder).
    static let driftMinInterval: TimeInterval = 30

    // Git state (#233). Written only by WorkbenchesViewModel+Git.swift,
    // keyed by the root the branch menu works on (board #565: the main
    // folder, `[workbenchID]`, or a session's worktree, `[codeRoot]`); kept
    // here so a switch in flight, its pending confirmation and the last
    // status survive navigating away.

    /// The last `workbench git status` per root.
    var gitStatus: [GitRootKey: WorkbenchGitStatus] = [:]
    /// The popover's branch list: the last one read in full.
    var gitBranches: [GitRootKey: WorkbenchGitBranches] = [:]
    /// Where the latest read of that list stands; a failure beside a list
    /// in `gitBranches` means that list is stale. nil before the first read.
    var branchListStates: [GitRootKey: BranchListState] = [:]
    /// Board targets carrying a branch, by branch name — the `#id` badges.
    var branchTargets: [GitRootKey: [String: [WorkbenchBranchTarget]]] = [:]
    /// Why the last branch action (list, switch, create) failed or was
    /// refused; the popover shows it. The next action clears it.
    var gitErrors: [GitRootKey: String] = [:]
    /// Why the last status read failed; the next successful read clears it.
    var gitStatusErrors: [GitRootKey: String] = [:]
    /// A worktree root Go did not place in that worktree (board #565:
    /// `outside`/`missing`/unresolved — the envelope was the main folder's):
    /// why its branch menu is off. A neutral note, not a failed read; the
    /// next read that places the folder in its worktree clears it.
    var gitScopeNotes: [GitRootKey: String] = [:]
    /// What the last branch action left to note (git's warning).
    var gitNotices: [GitRootKey: String] = [:]
    /// The stash entry the latest stashing switch left, with its sha (Go
    /// keeps no record of it). In memory only: it survives popover reopens
    /// and status reads until the owner dismisses it, a newer stash replaces
    /// it or the app quits — after that `git stash list` finds the entry by
    /// its `watchtower: switching from …` message.
    var gitStashNotes: [GitRootKey: WorkbenchBranchPresentation.StashNote] = [:]
    /// The branch a switch or create is running for.
    var switchingBranch: [GitRootKey: String] = [:]
    /// A switch Go refused until the owner confirms (dirty tree, live agent).
    var pendingBranchConfirmation: [GitRootKey: BranchSwitchConfirmation] = [:]
    /// The popover's `git fetch origin` per repository (board #563), keyed
    /// by its common dir: one fetch at a time, shared by its worktrees.
    var gitFetchStates: [String: GitFetchState] = [:]
    /// The fetch in flight per repository: owned here, not by the popover,
    /// so closing it never cancels a fetch half way.
    @ObservationIgnored var gitFetchTasks: [String: Task<Void, Never>] = [:]
    /// A seam for tests: the fetch's clock.
    @ObservationIgnored var gitFetchNow: () -> Date = Date.init
    /// The header's label when Go asked: a status showing anything else
    /// means the branch moved since, and the question is dropped.
    @ObservationIgnored var pendingBranchBase: [GitRootKey: String] = [:]
    /// Status reads running, and those asked for again meanwhile: at most
    /// one read in flight per root plus one rerun.
    @ObservationIgnored var gitRefreshing: Set<GitRootKey> = []
    @ObservationIgnored var gitRefreshQueued: Set<GitRootKey> = []
    /// Workbench pages on screen that watch their refs.
    @ObservationIgnored var gitWatching: Set<Int64> = []
    /// The root a watching page's branch menu works on — a worktree, or a
    /// bench folder other than home (#2003) — watched beside its main
    /// folder; none while the page shows the home folder's main root.
    @ObservationIgnored var gitWatchedWorktree: [Int64: CodeRoot] = [:]
    /// Each workbench's folder rows and home (#2003), read with the list;
    /// FILES draws a root per live folder, Open Folder… matches any of them.
    var benchFolders: [Int64: BenchFolders] = [:]
    /// `loadBenchFolders`' last failure per workbench, until a read succeeds.
    var benchFolderErrors: [Int64: String] = [:]
    /// Live folders whose directory was gone at the last read (FILES says
    /// `Folder not found`), per workbench.
    var missingFolders: [Int64: Set<Int64>] = [:]
    /// `workbench folder list`'s install flag per folder id, per workbench;
    /// a folder not listed counts as installed (no icon before the read).
    var folderInstalled: [Int64: [Int64: Bool]] = [:]
    /// FILES roots the owner opened (folder ids), per workbench. The active
    /// session's folder is open whatever this holds.
    var expandedFolderRoots: [Int64: Set<Int64>] = [:]
    /// The root Put on the Bench… pointed at (`already_here`, a new folder),
    /// highlighted in FILES until another one is.
    var highlightedFolderRoot: [Int64: Int64] = [:]
    /// The FILES root the owner last opened (a folder id), per workbench:
    /// ⌘T starts there while no session is on screen (spec §6.4).
    var selectedFolderRoot: [Int64: Int64] = [:]
    /// The FILES root a file was opened from when it is not the page
    /// session's (#2003), per workbench; stale once the session changes.
    var selectedFilesRoot: [Int64: FilesRootSelection] = [:]
    /// The last Put on the Bench… failure per workbench, under the FILES header.
    var putOnBenchErrors: [Int64: String] = [:]
    /// Workbenches with a Put on the Bench… add in flight.
    var puttingOnBench: Set<Int64> = []
    /// The merge confirmation on screen (spec §6.13): another bench's
    /// folder was put on this one.
    var mergeOffer: BenchMergeOffer?
    /// A merge refused while the merged bench has live sessions.
    var mergeRefusal: BenchMergeRefusal?
    /// Workbenches a merge into is in flight for.
    var merging: Set<Int64> = []
    /// A merge done but a later step of it failed, per workbench: the
    /// warning line under the FILES header.
    var mergeWarnings: [Int64: String] = [:]
    /// A seam for tests: whether a folder's directory exists.
    @ObservationIgnored var folderExists: (String) -> Bool = { CodeRootPolicy.directoryExists(URL(fileURLWithPath: $0)) }
    /// A seam for tests: the sessions running now (Remove from Bench… counts
    /// a folder's before it asks).
    @ObservationIgnored lazy var liveSessionIDs: () -> Set<Int64> = { [weak self] in self?.terminalCenter?.liveIDs ?? [] }
    @ObservationIgnored var gitWatchers: [GitRootKey: any GitRefsWatching] = [:]
    @ObservationIgnored var gitWatchedDirs: [GitRootKey: [String]] = [:]
    @ObservationIgnored var gitTimers: [Int64: Task<Void, Never>] = [:]
    @ObservationIgnored var gitActivationObserver: NSObjectProtocol?
    /// Set for good by `stop()` (the view model was replaced): no page
    /// watching starts or arms again, even one in flight across an await.
    @ObservationIgnored var isStopped = false
    /// Seams for tests: the refs watcher, the dirty-dot poll's wait, the
    /// notification center, the clipboard.
    @ObservationIgnored var makeGitWatcher: (_ gitDir: String, _ commonDir: String, _ onChange: @escaping @MainActor (GitRefsChange) -> Void)
        -> any GitRefsWatching = { GitRefsWatcher(gitDir: $0, commonDir: $1, onChange: $2) }
    @ObservationIgnored var gitPollSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    @ObservationIgnored var gitNotificationCenter: NotificationCenter = .default
    @ObservationIgnored var copyToPasteboard: (String) -> Void = { text in
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    /// One Changes pane model per session (board #328), so its round,
    /// drafts and selection survive the pane leaving the screen; dropped
    /// when the session is deleted (`forgetProcessState`). Created during a
    /// view's body, hence not observed.
    @ObservationIgnored var reviewModels: [Int64: ReviewChangesModel] = [:]
    /// One Workchat composer per session (#711), so its draft and queued
    /// lines survive pane switches; dropped with the session
    /// (`forgetProcessState`). Created during a view's body, hence not observed.
    @ObservationIgnored var workchatModels: [Int64: WorkchatModel] = [:]
    /// The Workchat feed stores kept while the app runs (#2065), so a pane
    /// shown again paints its entries at once and reads only after the
    /// cursor; at most `keptFeedStores`, the least recently shown dropped
    /// first (`feedStoreOrder`, oldest first; an open pane's store is
    /// skipped), and dropped with the session
    /// (`forgetProcessState`). A kept store off screen runs no CLI: only an
    /// open pane's `follow` polls it. Created during a view's body, hence not
    /// observed.
    @ObservationIgnored var feedStores: [Int64: SessionFeedStore] = [:]
    @ObservationIgnored var feedStoreOrder: [Int64] = []
    /// Panes on screen per session: their stores are never dropped.
    @ObservationIgnored var feedStorePanes: [Int64: Int] = [:]
    static let keptFeedStores = 8
    /// Workchat panes' in-memory toggles (the 👥 list's Done), kept for the
    /// app's lifetime and never persisted (#2065).
    let paneMemory = WorkchatPaneMemory()
    /// `<workspace>/workchat-attachments`, next to the open database.
    @ObservationIgnored var attachmentStore: WorkchatAttachmentStore?
    /// Branch review's reviewer (board #1025): set by the app with its
    /// embedded chat center; nil in a test VM (the panel has no switch then).
    @ObservationIgnored var reviewer: ReviewerCenter?
    /// Find Repeats' model per workbench, made on first use.
    @ObservationIgnored var reviewLessonModels: [Int64: ReviewLessonsModel] = [:]

    /// `automations rescan --workbench N` (spec §13.4); nil without a CLI.
    /// A seam for tests.
    @ObservationIgnored var rescanAutomations: ((_ workbenchID: Int64) async throws -> Void)?
    /// How long recipe-folder changes settle before one rescan runs.
    @ObservationIgnored var automationRescanDelay: Duration = .seconds(1)
    /// Waits out `automationRescanDelay` (a seam: tests open the wait by hand).
    @ObservationIgnored var automationRescanSleep: @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    /// The debounced rescan waiting per workbench (`automationRecipesChanged`).
    @ObservationIgnored var automationRescanTimers: [Int64: Task<Void, Never>] = [:]
    /// The workbenches with a rescan running, and those asked for again
    /// meanwhile (one follow-up rescan, not one per ask).
    @ObservationIgnored var automationRescansInFlight: Set<Int64> = []
    @ObservationIgnored var automationRescansAgain: Set<Int64> = []
    /// The running rescan per workbench (`automationRescansSettled`).
    @ObservationIgnored var automationRescanRuns: [Int64: Task<Void, Never>] = [:]
    /// The workbenches asked for a rescan before the Feature Manager state
    /// loaded: rescanned once it has.
    @ObservationIgnored var automationRescansDeferred: Set<Int64> = []
    /// A Feature Manager load has succeeded (`AppState.automationsReady`);
    /// before that, no rescan runs (R-P5-8).
    @ObservationIgnored var automationsReady: () -> Bool = { false }

    let dbPool: DatabasePool
    /// Not private: WorkbenchesViewModel+Git.swift runs the `workbench git` calls.
    let cli: WorkbenchCLI?
    let defaults: UserDefaults

    private static func recordHookNotice(
        _ sentence: String?, row: Int64, launchGen: Int64?, agent: AgentKind, in dbPool: DatabasePool
    ) async {
        do {
            try await HookNotice.record(sentence, row: row, launchGen: launchGen, agent: agent.displayName, in: dbPool)
        } catch {
            NSLog("WorkbenchesViewModel: session %lld: the start notice was not recorded: %@", row, error.localizedDescription)
        }
    }

    init(
        dbPool: DatabasePool,
        cli: WorkbenchCLI?,
        defaults: UserDefaults = .standard,
        terminalCenter: TerminalCenter? = nil,
        agentStates: SessionAgentStateCenter? = nil,
        lineDelivery: SessionLineDelivery? = nil,
        sessionControl: SessionControl? = nil
    ) {
        self.dbPool = dbPool
        self.cli = cli
        self.defaults = defaults
        self.terminalCenter = terminalCenter
        self.agentStates = agentStates
        panelVisible = defaults.object(forKey: Self.panelVisibleKey) as? Bool ?? true
        codeFiles = CodeFilesCenter(defaults: defaults)
        sessionPlaces = Self.makeSessionPlaces(dbPool: dbPool, cli: cli, terminalCenter: terminalCenter)
        let lineDelivery = lineDelivery ?? SessionLineDelivery(terminalCenter: terminalCenter)
        self.lineDelivery = lineDelivery
        self.sessionControl = sessionControl
        asks = OwnerAsksViewModel(dbPool: dbPool, terminalCenter: terminalCenter, lineDelivery: lineDelivery, defaults: defaults)
        decisionDiscuss = SessionDecisionDiscussCenter(dbPool: dbPool, defaults: defaults)
        if let cli {
            let service = TerminalTitleService(runner: cli.runner)
            titleService = { try await service.title(session: $0) }
            terminalCenter?.agentLaunchArgs = { try await cli.launchArgs(agent: $0, workbenchID: $1, session: $2) }
            terminalCenter?.recordHookNotice = { [dbPool] in await Self.recordHookNotice($3, row: $0, launchGen: $1, agent: $2, in: dbPool) }
            let automations = AutomationsCLI(runner: cli.runner)
            asks.wakeAutomations = { try await automations.wake() }
            rescanAutomations = { try await automations.rescan(workbenchID: $0) }
            asks.folderCLI = cli
        }
        terminalCenter?.useRows(of: dbPool)
        codeFiles.onAutomationRecipesChanged = { [weak self] in self?.automationRecipesChanged(workbenchID: $0) }
        terminalCenter?.onRowRunning = { [weak self] in self?.rowRunning($0) }
        terminalCenter?.onSessionExit = { [weak self] id, code, closedByApp in
            self?.sessionExited(id, code: code, closedByApp: closedByApp)
        }
        terminalCenter?.onPathLink = { [weak self] workbenchID, sessionID, location in
            Task { await self?.openTerminalLink(location, workbenchID: workbenchID, sessionID: sessionID) }
        }
        terminalCenter?.pathLinkRoot = { [weak self] workbenchID, sessionID in
            self?.terminalLinkFolder(workbenchID: workbenchID, sessionID: sessionID)
        }
        // A hover card that cannot be read shows nothing (logged); a click
        // still reports the failure (`openTerminalAskLink`).
        terminalCenter?.askLinkLookUp = { [weak self] workbenchID, askID in
            do {
                return try await self?.asks.linkedAsk(askID: askID, projectID: workbenchID)
            } catch {
                NSLog("OwnerAsks: ask #%lld link lookup failed: %@", askID, error.localizedDescription)
                return nil
            }
        }
        terminalCenter?.onAskLink = { [weak self] workbenchID, askID in
            Task { await self?.openTerminalAskLink(askID, workbenchID: workbenchID) }
        }
        asks.isTabOnScreen = { [weak self] in self?.isTabOnScreen() ?? false }
        // A session in its delete's Undo window is gone for the explain chat's folder.
        asks.hiddenSessions = { [weak self] in self?.deletingSessionIDs ?? [] }
        decisionDiscuss.hiddenSessions = { [weak self] in self?.deletingSessionIDs ?? [] }
        asks.watchedProjectID = { [weak self] in self?.selectedWorkbenchID }
        asks.onLoaded = { [weak self] projectID in self?.openNewAsk(projectID: projectID) }
        asks.heldState = { [weak self] in self?.watchman?.heldState(sessionID: $0) }
        asks.onDelivered = { [weak self] projectID, sessionID, delivery in
            self?.showAnsweredSession(sessionID, projectID: projectID, delivery: delivery)
        }
        // A closed session's ring follows its open asks without a poll.
        asks.onAnswered = { [weak agentStates] in await agentStates?.poll() }
        asks.addSuggestedFolder = { [weak self] path, projectID in
            guard let self else { throw FolderSuggestionError.noCLI }
            return try await self.addSuggestedFolder(path: path, projectID: projectID)
        }
        asks.offerMerge = { [weak self] ask, bench, path in
            await self?.offerMerge(fromID: bench.id, fromName: bench.name, into: ask.projectID, path: path, askID: ask.id)
        }
        // A line (an answer's) is held while its session waits on a permission
        // prompt and goes once the states show it answered (PROJ-12); its
        // Return only into a session whose hooks reported this run (a
        // state, or the mark of a run not yet turned to — board #396).
        lineDelivery.follow(agentStates)
        Self.followStates(agentStates, in: terminalCenter)
        // The states' hooks are single slots: `follow` set them for the held
        // lines; these keep that call and add the panel's and the places'.
        agentStates?.onChange = { [weak self, weak lineDelivery, weak sessionPlaces = self.sessionPlaces] in
            lineDelivery?.statesRead()
            // The session on screen keeps its panel section (#480).
            self?.refreshStickySection()
            // A session started, stopped or began a run: whether its stored
            // cwd is trusted may have moved (board #565).
            sessionPlaces?.cwdsMayHaveChanged()
        }
        agentStates?.onRead = { [weak lineDelivery, weak sessionPlaces = self.sessionPlaces, weak agentStates] in
            lineDelivery?.statesRead()
            // A hook may have stored a new cwd: re-read only on a new stamp.
            sessionPlaces?.stateRowsRead(agentStates?.rows ?? [])
        }
    }

    /// The Workbench tab appeared: the list reloads, and the sessions'
    /// states are read even with none live.
    func tabAppeared() async {
        agentStates?.refresh()
        await reload()
    }

    var selectedWorkbench: Workbench? {
        summaries.first { $0.id == selectedWorkbenchID }?.project
    }

    /// Sidebar badge: open asks plus unread agent comments (spec 2026-10-03 Part 8).
    var badgeCount: Int {
        summaries.reduce(0) { $0 + badgeCount(for: $1) }
    }

    /// A workbench row's blue badge: open asks plus unread agent comments.
    func badgeCount(for summary: WorkbenchSummary) -> Int {
        summary.openAsks + summary.unreadAgentComments
    }

    /// The default agent, read now; the menus' copy follows it.
    func currentDefaultAgent() -> AgentKind {
        let agent = readDefaultAgent()
        if defaultAgent != agent { defaultAgent = agent }
        return agent
    }

    /// Whether `agent`'s CLI is there for this workbench, as its last install
    /// status read says. Unknown (not read yet, or the read failed) counts as
    /// there: the launch itself says when it is not.
    func agentAvailable(_ agent: AgentKind, projectID: Int64) -> Bool {
        installStatus[projectID]?.agentFound(agent) ?? true
    }

    /// false = the read failed and its error is in `errorMessage`.
    @discardableResult
    func reload() async -> Bool {
        _ = currentDefaultAgent()
        let previousIDs = summaries.map(\.id)
        do {
            let read = try await dbPool.read { db in
                (try WorkbenchQueries.summaries(db), try WorkbenchFolderQueries.allBenchFolders(db))
            }
            summaries = read.0
            applyBenchFolders(read.1)
            listWasRead = true
            if let listReadError, errorMessage == listReadError { errorMessage = nil }
        } catch {
            listReadError = "Could not load workbenches: \(error.localizedDescription)"
            errorMessage = listReadError
            return false
        }
        for id in Self.vanished(previous: previousIDs, current: summaries.map(\.id)) {
            await closeTerminal?(id)
            discardPendingDeletes(workbenchID: id)
            terminalSessions[id] = nil
            sessionPlaces.forgetWorkbench(id)
            codeFiles.forgetRemovedBuffers(workbenchID: id)
            codeFiles.retireWorkbenchRoots(workbenchID: id)
            askLinkTasks.removeValue(forKey: id)?.task.cancel()
            fileCloseRefusals[id] = nil
            onWorkbenchRemoved?(id)
            // Deleted elsewhere (CLI): never leave its id selected.
            if selectedWorkbenchID == id { selectedWorkbenchID = nil }
        }
        if let selectedWorkbenchID { await loadSessions(projectID: selectedWorkbenchID) }
        await loadSessions(projectID: nil)
        if launchRequeueFailed { await requeueDeletingRowsAtLaunch() }
        return true
    }

    /// The switcher popover's read. A failure keeps the rows of the last
    /// read beside the error.
    func loadSwitcherSummaries() async {
        do {
            let read = try await dbPool.read { db in
                (try WorkbenchQueries.switcherSummaries(db), try WorkbenchFolderQueries.allBenchFolders(db))
            }
            switcherSummaries = read.0
            applyBenchFolders(read.1)
            switcherError = nil
        } catch {
            switcherError = "Could not load workbenches: \(error.localizedDescription)"
        }
    }

    /// The workbench on screen last, else (none opened since launch) the one
    /// with the latest session activity; nil without workbenches.
    func mostRecentWorkbenchID() async -> Int64? {
        if let selectedWorkbenchID { return selectedWorkbenchID }
        await loadSwitcherSummaries()
        return WorkbenchSwitcherPresentation.ordered(switcherSummaries).first?.id
    }

    /// Deletes a project (spec §6.1, Review Focus #5). Order matters: the
    /// terminal — and with it the Claude Code session writing through
    /// `mcp --workbench` — closes first, then `watchtower workbench delete N`
    /// removes the rows and the folder install, then the list reloads. A CLI
    /// failure keeps the project listed and reports the CLI's error. A folder
    /// cleanup failure (`removal_ok == false`) still deletes the project and
    /// leaves a non-blocking warning in `errorMessage`; kept worktrees go to
    /// `deleteNotice`. A second call while one runs is refused.
    @discardableResult
    func deleteWorkbench(_ id: Int64) async -> Bool {
        guard deletingWorkbenchID == nil else { return false }
        guard let cli else {
            deleteError = "The watchtower CLI was not found."
            return false
        }
        deletingWorkbenchID = id
        deleteError = nil
        defer { deletingWorkbenchID = nil }
        await closeTerminal?(id)
        let result: WorkbenchDeleted
        do {
            result = try await cli.delete(projectID: id)
        } catch {
            deleteError = "Could not delete the workbench: \(error.localizedDescription)"
            return false
        }
        // The rows are gone: an answer still streaming stops now, not at the
        // reload (a failed delete above leaves the questions as they were).
        onWorkbenchRemoved?(id)
        // Its asks went with the cascade: so do its closed lists and drawer (#1713).
        asks.forgetClosedLists(projectID: id)
        // Its hidden sessions went with the cascade: nothing to commit or restore.
        discardPendingDeletes(workbenchID: id)
        if let warning = result.cleanupWarning { errorMessage = warning }
        deleteNotice = result.keptWorktreesNotice
        if selectedWorkbenchID == id { selectedWorkbenchID = nil }
        await reload()
        return true
    }

    /// The notification center's 30 s poll. The agent writes comments and
    /// asks from another process (DB only), so the list — and the badge —
    /// reloads, while the UI is on screen (board #731; the notices
    /// themselves go out either way). Off screen only the workbench ids are
    /// read: one deleted elsewhere (the CLI) still has its terminals closed
    /// and its state dropped by a full reload at once.
    func refreshOnPoll() async {
        if pollRefreshGate.tick() {
            await reload()
            return
        }
        let ids: [Int64]
        do {
            ids = try await dbPool.read { try WorkbenchQueries.fetchAll($0).map(\.id) }
        } catch {
            print("[Workbenches] off-screen poll read failed: \(error.localizedDescription)")
            return
        }
        if !Self.vanished(previous: summaries.map(\.id), current: ids).isEmpty { await reload() }
    }

    /// The UI went on or off screen: back on screen after a skipped poll,
    /// the list reloads at once.
    func setOnScreen(_ onScreen: Bool) {
        guard pollRefreshGate.setOnScreen(onScreen) else { return }
        onScreenRefresh = Task { _ = await reload() }
    }

    nonisolated static func vanished(previous: [Int64], current: [Int64]) -> [Int64] {
        let now = Set(current)
        return previous.filter { !now.contains($0) }
    }

    /// A deep link puts its pane on screen the way a panel click does. An
    /// ask's notice (`route.askID`) opens that ask the way a stack row does
    /// (`showAsk`): its session on screen and the drawer on it; an ask gone
    /// meanwhile falls back to the notice's pane and session — unless a
    /// later click in that workbench (a Project link, another row) took over
    /// while the ask was read. Every route takes its switch ticket here, on
    /// arrival, so of two notices the later one wins whichever finishes its
    /// reads first. Returns the route's task when it has one, for tests.
    @discardableResult
    func reveal(_ route: WorkbenchRoute) -> Task<Void, Never>? {
        selectedWorkbenchID = route.projectID
        let ticket = beginSwitch(projectID: route.projectID)
        if let askID = route.askID {
            return Task {
                guard await !showAsk(askID, projectID: route.projectID, ticket: ticket),
                      isLatestSwitch(ticket, projectID: route.projectID) else { return }
                await showPane(of: route, ticket: ticket)?.value
            }
        }
        return showPane(of: route, ticket: ticket)
    }

    /// The board, Watchman and Changes branches switch at once (each takes
    /// its own, later ticket); a terminal or task one reads first and uses
    /// `ticket`.
    private func showPane(of route: WorkbenchRoute, ticket: Int) -> Task<Void, Never>? {
        switch route.pane {
        case .board:
            // The Board itself on screen, as the header's Board tab: no sheet over it.
            closePageScreen(projectID: route.projectID)
            layout.show(.board)
            uncover(.board, projectID: route.projectID, closing: drawersAtSwitch[route.projectID])
        case .watchman:
            // The project console is gone (#3058): a stored Watchman route
            // lands on the Board with Project setup over it, at Watchman.
            layout.show(.board)
            uncover(.board, projectID: route.projectID, closing: drawersAtSwitch[route.projectID])
            openProjectSetup(projectID: route.projectID, section: .watchman)
        case .task:
            let projectID = route.projectID
            guard let taskID = route.subjectID else { return showPane(of: .init(projectID: projectID, pane: .board), ticket: ticket) }
            return Task { await revealTask(taskID, projectID: projectID, ticket: ticket) }
        case .terminal:
            let projectID = route.projectID
            let sessionID = route.subjectID
            return Task { await revealTerminal(projectID: projectID, sessionID: sessionID, ticket: ticket) }
        case .review:
            let projectID = route.projectID
            guard let sessionID = route.subjectID else {
                return Task { await revealTerminal(projectID: projectID, ticket: ticket) }
            }
            showChanges(sessionID: sessionID, projectID: projectID)
        }
        return nil
    }

    /// An answer's line was typed or copied into `sessionID` (spec 2026-10-03
    /// Part 5): that terminal goes on its workbench's page and the keyboard
    /// into it, so the owner reads the line (or pastes it) and presses
    /// Return. Keyed by the ask's own workbench, never the selection. Takes
    /// a switch ticket: a slower session switch still pending must not land
    /// afterwards and move the keyboard off the line (board #187).
    /// A line the owner must still press or paste (`typed`, `copied`) needs
    /// the terminal; a submitted, held or queued one shows the session in
    /// the mode it was last shown in, and only a terminal takes the keyboard.
    /// A session Watchman has shows its Watchman view either way.
    /// It follows a delivery, not a click on the pane: another ask over that
    /// pane, which the owner may be reading, stays; only a browser gives way.
    func showAnsweredSession(_ sessionID: Int64, projectID: Int64, delivery: SessionLineDelivery.Delivery) {
        beginSwitch(projectID: projectID)
        var updated = layout(projectID: projectID)
        let ownerActs = delivery == .typed || delivery == .copied
        let pane = ownerActs ? updated.offered(.session(sessionID)) : updated.pane(forSession: sessionID)
        updated.show(pane)
        setLayout(updated, projectID: projectID, asking: pane, closing: openBrowsers(projectID: projectID))
        guard pane == .session(sessionID) else { return }
        terminalCenter?.focus(sessionID)
        terminalCenter?.requestKeyboardFocus(sessionID)
    }

    /// A task that needs the owner (#1397), where he settles it: its detail
    /// in the Watchman panel of the session Watchman has over it now, else
    /// the Board with it open. Starts no agent (`revealTerminal`).
    private func revealTask(_ taskID: Int64, projectID: Int64, ticket: Int) async {
        var session: Int64?
        do {
            session = try await dbPool.read { try WatchmanArmingQueries.session($0, showing: taskID) }
        } catch {
            // The Board shows the task all the same.
            NSLog("WorkbenchesViewModel: finding the session of task %lld: %@", taskID, error.localizedDescription)
        }
        guard isLatestSwitch(ticket, projectID: projectID) else { return }
        closePageScreen(projectID: projectID)
        guard let session else {
            showTargetOnBoard(taskID, projectID: projectID)
            return
        }
        watchmanTasks[session] = taskID
        await revealTerminal(projectID: projectID, sessionID: session, ticket: ticket)
        // A move of the goal took it to another session; none: its view has it.
        let holder = watchmanTasks[session] == taskID ? session : watchmanTasks.first { $0.value == taskID }?.key
        guard let holder, !layout(projectID: projectID).visiblePanes.contains(.sessionWatchman(holder)) else { return }
        // Its panel did not open (the sessions were not read, a later press won): a later visit must not jump there.
        watchmanTasks[holder] = nil
        if isLatestSwitch(ticket, projectID: projectID) { showTargetOnBoard(taskID, projectID: projectID) }
    }

    /// The Watchman view of `sessionID` takes the task it should open, once.
    func takeWatchmanTask(sessionID: Int64) -> Int64? { watchmanTasks.removeValue(forKey: sessionID) }

    /// `sessionID` (a session notice's click, board #312) puts that session
    /// of the workbench on screen: a live one the way a panel row click does,
    /// one that stopped since the banner without starting it — a stale
    /// banner never launches an agent; its pane offers Resume. Without one, or when
    /// it names no session of the workbench (deleted meanwhile), the live
    /// session, else the most recent one (its pane offers Resume) — read
    /// first, since a project just selected has no list yet. `ticket`: the
    /// switch a caller already took at its own entry, before its first await
    /// (`showAsk`); nil takes one here.
    func revealTerminal(projectID: Int64, sessionID: Int64? = nil, ticket: Int? = nil) async {
        let ticket = ticket ?? beginSwitch(projectID: projectID)
        // A session created since the last read is not in the list yet.
        let listed = terminalSessions[projectID]
        let unlisted = sessionID.map { id in !(listed ?? []).contains { $0.id == id } } ?? false
        if listed == nil || unlisted {
            guard await loadSessions(projectID: projectID) else { return }
        }
        let subject = sessionID.flatMap { id in terminalSessions[projectID]?.first { $0.id == id } }
        if let subject, terminalCenter?.liveIDs.contains(subject.id) == true {
            drill(into: projectID)
            await open(subject, placement: .show, ticket: ticket)
            return
        }
        if subject != nil { drill(into: projectID) }
        let id = subject?.id ?? activeSessionID(projectID: projectID) ?? terminalSessions[projectID]?.first?.id
        guard let id, isLatestSwitch(ticket, projectID: projectID) else { return }
        var updated = layout(projectID: projectID)
        // In the mode it was last shown in, as a panel click (#711).
        let pane = updated.pane(forSession: id)
        updated.show(pane)
        setLayout(updated, projectID: projectID, asking: drawerSwitch[projectID] == ticket ? nil : pane,
                  closing: drawersAtSwitch[projectID])
    }

    /// The create flow's note for a failed folder install. A symlink the CLI
    /// refuses to write through fails Repair the same way, so that note is the
    /// CLI's own message, which says how to fix the link. The two texts are
    /// Go's `devpack.ErrSymlinkOutsideFolder` and `devpack.ErrSymlinkInPlace`,
    /// pinned by `TestInstallErrorTextsTheDesktopMatches`.
    nonisolated static func createInstallNote(_ detail: String) -> String {
        let linkRefusals = ["outside the workbench folder", "is a symlink; not writing through it"]
        if linkRefusals.contains(where: detail.contains) {
            return "The workbench was created, but installing into the folder failed: " + detail
        }
        return "The workbench was created, but installing into the folder failed — use Repair. " + detail
    }

    /// What Open Folder… did with the picked folder (board #778).
    enum OpenFolderOutcome: Equatable {
        /// The workbench bound to the folder is open.
        case opened
        /// `workbench create` ran; the list, or the first workbench's
        /// explanation, shows its progress and errors.
        case created
        /// The folder lies under this TCC-sensitive `~/…` location: the
        /// owner confirms first, then `createFromOpenedFolder`.
        case confirmLocation(String)
        /// Nothing done: a create is in flight, or the reload failed (its
        /// error is in `errorMessage`, the list on screen).
        case stopped
    }

    /// Open Folder… (board #778), decided on a fresh list: a folder some
    /// workbench is already bound to — any of its folders, not only home
    /// (#2003) — opens that workbench, as the switcher's
    /// pick does, with no location warning (owner decision #778) —
    /// `workbench create` would refuse it. Any other folder becomes a new
    /// workbench, after the owner confirms a TCC-sensitive location.
    @discardableResult
    func openFolder(
        _ folder: URL,
        home: String = FileManager.default.homeDirectoryForCurrentUser.resolvingSymlinksInPath().path
    ) async -> OpenFolderOutcome {
        guard !isCreating else { return .stopped }
        guard await reload() else {
            showAllWorkbenches()
            return .stopped
        }
        if let bound = workbenchID(boundTo: folder) {
            await switchTo(workbenchID: bound)
            return .opened
        }
        if let location = WorkbenchFolderPolicy.tccSensitiveLocation(path: folder.path, home: home) {
            return .confirmLocation(location)
        }
        await createFromOpenedFolder(folder)
        return .created
    }

    /// Open Folder…'s create: the list, which carries its progress and errors
    /// (`pageShowsError`), comes on screen first (the switcher runs this at
    /// level 2, or with the panel hidden).
    func createFromOpenedFolder(_ folder: URL) async {
        showAllWorkbenches()
        await createWorkbench(folder: folder)
    }

    /// The listed workbench bound to `folder`, as `workbench create` compares
    /// folders: APFS is case-insensitive, so any spelling of it, with or
    /// without the `/private` of /tmp and /var (`comparableFolder`).
    func workbenchID(boundTo folder: URL) -> Int64? {
        let path = Self.comparableFolder(folder.path)
        let same = { (other: String) in Self.comparableFolder(other).caseInsensitiveCompare(path) == .orderedSame }
        if let home = summaries.first(where: { same($0.project.folderPath) }) { return home.id }
        // Any folder on a bench, not only its home (#2003, spec §6.1).
        return summaries.first { summary in
            benchFolders[summary.id]?.live.contains { same($0.folderPath) } ?? false
        }?.id
    }

    /// Go's `EvalSymlinks` keeps the `/private` of /tmp and /var in a bound
    /// folder; Foundation's `resolvingSymlinksInPath` strips it from the
    /// picked one. Both sides drop it, and a trailing slash, before comparing.
    static func comparableFolder(_ path: String) -> String {
        var path = path
        if path.hasPrefix("/private/") { path.removeFirst("/private".count) }
        while path.count > 1, path.hasSuffix("/") { path.removeLast() }
        return path
    }

    /// `workbench create`'s refusal of a folder already bound to a
    /// workbench (Go's `db.ErrWorkbenchFolderTaken`).
    static func isFolderTaken(_ error: Error) -> Bool {
        guard case let CLIRunnerError.nonZeroExit(_, stderr) = error else { return false }
        return stderr.contains("folder is already bound to a workbench")
    }

    /// Open Folder… → `workbench create`, then the folder install. A failed
    /// install keeps the project (it exists now), shows the install error,
    /// points at Repair and reports `installed: false` to `onWorkbenchCreated`.
    /// A folder bound since the list was read (another window, the CLI)
    /// opens its workbench instead of the refusal.
    /// From the first install to the end it holds the folder's install lock
    /// (`isInstalling`), and before that no install starts at all
    /// (`refusesInstall`). The owner may open another workbench meanwhile: the
    /// notice and the setup session stay with the created one.
    func createWorkbench(folder: URL) async {
        guard !isCreating else { return }
        guard let cli else {
            errorMessage = "The watchtower CLI was not found."
            return
        }
        isCreating = true
        errorMessage = nil
        defer { isCreating = false }

        let created: WorkbenchCreated
        isCreatingRow = true
        do {
            created = try await cli.create(folder: folder.path, name: nil)
        } catch {
            isCreatingRow = false
            if Self.isFolderTaken(error), await reload(), let bound = workbenchID(boundTo: folder) {
                await switchTo(workbenchID: bound)
                return
            }
            errorMessage = "Could not create the workbench: \(error.localizedDescription)"
            return
        }
        repairing.insert(created.id) // no await since the create: nothing gets in between
        isCreatingRow = false
        defer { repairing.remove(created.id) }
        var installed = true
        do {
            try await cli.install(projectID: created.id)
        } catch {
            installed = false
            installNotes[created.id] = Self.createInstallNote(error.localizedDescription)
        }
        await reload()
        selectedWorkbenchID = created.id
        await refreshInstallStatus(projectID: created.id)
        // D5: the Codex part only when codex is found (the status says so);
        // its failure never fails the Claude Code setup.
        var failed: Set<String> = []
        if let status = installStatus[created.id], status.codexNeedsSetup || status.codexNeedsRepair {
            let ran = await setUpCodexPartAfterCreate(status, projectID: created.id)
            // Taken before the refresh, which drops the error of a part that
            // reads as whole.
            failed.formUnion((agentSetupErrors[created.id] ?? [:]).keys)
            if ran { await refreshInstallStatus(projectID: created.id) }
        }
        failed.formUnion(await setUpOtherPartsAfterCreate(projectID: created.id))
        guard let project = summaries.first(where: { $0.id == created.id })?.project else { return }
        onWorkbenchCreated?(project, installed)
        // After a failed install the setup would run without the skill, hook
        // and MCP server it relies on, so no first-run session.
        if installed {
            await startNewSession(project: project, title: TerminalSessionNaming.setupTitle,
                                  prompt: TerminalLaunch.firstRunPrompt,
                                  agent: setupAgent(projectID: project.id, failed: failed), folder: .home)
        }
    }

    /// The first-run session's agent: the default one, unless its part is
    /// not in the folder (`AgentPart.canRunSetup`: its CLI missing, or its
    /// setup failed) — then the primary agent (Claude Code), whose
    /// install (`integrate`) just succeeded; never the failed default again.
    /// An id no row has, or an agent that cannot start yet, is returned as is:
    /// the start refuses it by name (spec P1), it is never swapped for the
    /// primary agent.
    /// `failed` are the agents whose own step just failed or could not run:
    /// none of them runs, whatever the status read after it says (another
    /// agent's step may have written the skill they share).
    private func setupAgent(projectID: Int64, failed: Set<String>) -> AgentKind {
        let agent = currentDefaultAgent()
        guard agent.isKnown, agent.launchRefusal == nil else { return agent }
        guard let part = installStatus[projectID]?.agentParts[agent], part.canRunSetup,
              !failed.contains(part.id) else { return .primary }
        return agent
    }

    /// Setup's step of every installed agent with files of its own in the
    /// folder, after the primary agent's install and Codex's step: the row's
    /// `repair_argv` when its state says never set up or broken (a folder can
    /// hold files of an earlier workbench). One failing is kept under its id
    /// and does not stop the next. Without `agents[]` there is none. The
    /// status is read again after a step. Returns the ids whose step failed.
    private func setUpOtherPartsAfterCreate(projectID: Int64) async -> Set<String> {
        guard let status = installStatus[projectID], status.hasAgentRows else { return [] }
        let done = [AgentKind.primary.rawValue, WorkbenchInstallStatus.codexID]
        let parts = (status.repairParts + status.setupParts).filter { !done.contains($0.id) }
        guard !parts.isEmpty else { return [] }
        var failed: Set<String> = []
        for part in parts {
            let name = AgentKind(registryID: part.id).displayName
            let failure = "Setting up \(name) failed — use Re-run Setup."
            if await !runSetupStep(part, projectID: projectID, failure: failure) { failed.insert(part.id) }
        }
        await refreshInstallStatus(projectID: projectID)
        return failed
    }

    /// Runs the part's own `repair_argv`; a failure is kept as its setup
    /// error. Returns whether it succeeded.
    @discardableResult
    private func runSetupStep(_ part: WorkbenchInstallStatus.AgentPart, projectID: Int64, failure: String) async -> Bool {
        guard let cli else { return false }
        do {
            try await cli.runRepair(argv: part.repairArgv)
            setSetupError(nil, projectID: projectID, agent: part.id)
            return true
        } catch {
            setSetupError("\(failure) \(error.localizedDescription)", projectID: projectID, agent: part.id)
            return false
        }
    }

    /// Setup's Codex step (`setUpCodexPart`). A failure points at the
    /// control that runs the same step again: Set up Codex for a part never
    /// set up, Repair install for a broken one. Returns whether a step ran.
    private func setUpCodexPartAfterCreate(_ status: WorkbenchInstallStatus, projectID: Int64) async -> Bool {
        let failure = status.codexNeedsRepair
            ? "Repairing Codex failed — use Repair install."
            : "Setting up Codex failed — use Set up Codex."
        return await setUpCodexPart(status, projectID: projectID, failure: failure)
    }

    /// The Codex step of Setup and Set up Codex. With `agents[]` it runs only
    /// the Codex row's own `repair_argv` when Repair may run it
    /// (`codexRowStep`); a row without one gets no step, only its setup
    /// error (`codexNoStepError`). The hard-coded `integrate codex` is for a
    /// status from a CLI without `agents[]`. Returns whether a step ran.
    private func setUpCodexPart(_ status: WorkbenchInstallStatus, projectID: Int64, failure: String) async -> Bool {
        guard cli != nil else { return false }
        guard status.hasAgentRows else {
            await installCodexPart(projectID: projectID, failure: failure)
            return true
        }
        guard let part = status.codexRowStep else {
            setSetupError(status.codexNoStepError, projectID: projectID, agent: WorkbenchInstallStatus.codexID)
            return false
        }
        await runSetupStep(part, projectID: projectID, failure: failure)
        return true
    }

    /// `integrate codex`: Setup's, Set up Codex's and Repair's Codex step.
    /// A failure is kept in `agentSetupErrors` under Codex's id, apart from
    /// the Claude Code part's notes.
    private func installCodexPart(projectID: Int64, failure: String) async {
        guard let cli else { return }
        do {
            try await cli.installCodex(projectID: projectID)
            setSetupError(nil, projectID: projectID, agent: WorkbenchInstallStatus.codexID)
        } catch {
            setSetupError("\(failure) \(error.localizedDescription)", projectID: projectID, agent: WorkbenchInstallStatus.codexID)
        }
    }

    /// Drops each agent's setup error once the status's row for it is
    /// neither never set up nor broken (a row gone with it).
    private func clearSetupErrors(projectID: Int64, against status: WorkbenchInstallStatus) {
        for agent in agentSetupErrors[projectID]?.keys.sorted() ?? [] {
            let state = status.agentParts[AgentKind(registryID: agent)]?.state
            if state != .notSetUp, state != .broken { setSetupError(nil, projectID: projectID, agent: agent) }
        }
    }

    /// The header's "Set up Codex" (a workbench whose Codex part was never
    /// set up — `canSetUpCodex`): Setup's Codex step (`setUpCodexPart`) —
    /// the row's own argv with `agents[]`, else `integrate codex`. Re-checked
    /// at click time: with no install status yet nothing runs, and a Codex
    /// part that no longer needs setup or repair runs nothing either. A
    /// no-op does not refresh the status.
    func setUpCodex(projectID: Int64) async {
        guard !refusesInstall(projectID: projectID),
              let status = installStatus[projectID],
              status.codexNeedsSetup || status.codexNeedsRepair else { return }
        repairing.insert(projectID)
        defer { repairing.remove(projectID) }
        if await setUpCodexPart(status, projectID: projectID, failure: "Setting up Codex failed:") {
            await refreshInstallStatus(projectID: projectID)
        }
    }

    /// Whether the skill the agent's session reads knows the group first
    /// prompt (`WorkbenchInstallStatus.skillKnowsGroupPrompt`); yes while the
    /// status is unknown, as the shipped skill does.
    func skillKnowsGroupPrompt(projectID: Int64, agent: AgentKind) -> Bool {
        installStatus[projectID]?.skillKnowsGroupPrompt(agent) ?? true
    }

    /// Reads `integrate status` for one project. The page runs this in
    /// `.task(id: project.id)`, so switching projects while the CLI is still
    /// running (it takes seconds) cancels it: a cancelled read is not a
    /// failure — it keeps the last known status and reports nothing. A result
    /// is keyed by its own project id, so it never lands on another project.
    func refreshInstallStatus(projectID: Int64) async {
        guard let cli else { return }
        do {
            let status = try await cli.status(projectID: projectID)
            installStatus[projectID] = status
            statusReadErrors[projectID] = nil
            if status.hasAgentRows {
                // Spec §4.5: an unknown trust offers no Repair, only this line.
                for part in status.agents {
                    if let trustError = part.trustError {
                        NSLog("WorkbenchesViewModel: %@ hook trust check failed for workbench %lld: %@",
                              part.id, projectID, trustError)
                    }
                }
            } else if let codex = status.codex, let trustError = codex.trustError {
                // Spec §4.5: an unknown trust offers no Repair, only this line.
                NSLog("WorkbenchesViewModel: codex hook trust check failed for workbench %lld: %@",
                      projectID, trustError)
            } else if let codex = status.codex, codex.found, codex.hooksTrusted == nil {
                NSLog("WorkbenchesViewModel: codex could not be asked about hook trust for workbench %lld", projectID)
            }
            if !status.needsRepair { installNotes[projectID] = nil }
            clearSetupErrors(projectID: projectID, against: status)
        } catch {
            // The process runner terminates the child on cancel, which can
            // surface as a non-zero exit rather than CancellationError.
            if error is CancellationError || Task.isCancelled { return }
            // The last known status stays, so its Repair button stays too.
            statusReadErrors[projectID] = "Could not read the install status: \(error.localizedDescription)"
        }
    }

    /// Runs the offline drift check for a project. The open Board pane's poll
    /// asks for it on every tick and gets one at most every `driftMinInterval`
    /// (`force` = the owner's Refresh or the pane appearing); one check per
    /// project runs at a time, and a result is keyed by its own project id.
    func refreshDrift(projectID: Int64, force: Bool = false, now: Date = Date()) async {
        guard let cli, !checkingDrift.contains(projectID) else { return }
        if !force, let last = driftCheckedAt[projectID], now.timeIntervalSince(last) < Self.driftMinInterval { return }
        checkingDrift.insert(projectID)
        defer { checkingDrift.remove(projectID) }
        driftCheckedAt[projectID] = now
        do {
            drift[projectID] = try await cli.checkDrift(projectID: projectID)
            driftErrors[projectID] = nil
        } catch {
            if error is CancellationError || Task.isCancelled { return }
            // The last known result stays on screen beside the error.
            driftErrors[projectID] = "Could not check the board against git: \(error.localizedDescription)"
        }
    }

    func repairInstall(projectID: Int64) async {
        // On a folder set up before the Workbench rename the install is the
        // migration (spec 2026-10-02 §5.4); its report — the permission
        // rules to re-allow, an edited old skill that was kept — only comes
        // back from the resync, so Repair runs that and shows its summary.
        if installStatus[projectID]?.legacy == true {
            await resync(projectID: projectID)
            return
        }
        guard let cli, !refusesInstall(projectID: projectID) else { return }
        repairing.insert(projectID)
        defer { repairing.remove(projectID) }
        installNotes[projectID] = nil
        let status = installStatus[projectID]
        if let status, status.hasAgentRows {
            await repairParts(of: status, projectID: projectID)
            await refreshInstallStatus(projectID: projectID)
            return
        }
        // A CLI without `agents[]`: each agent's part only when it needs it;
        // a status not read yet repairs Claude Code, as before Codex.
        if status?.claudeNeedsRepair ?? true {
            do {
                try await cli.install(projectID: projectID)
            } catch {
                installNotes[projectID] = "Repair failed: \(error.localizedDescription)"
            }
        }
        // A Codex part never set up comes along (D5) — it is not why Repair
        // is on, but the owner asked to fix the folder.
        if status?.codexNeedsRepair == true || status?.codexNeedsSetup == true {
            await installCodexPart(projectID: projectID, failure: "Repairing Codex failed:")
        }
        await refreshInstallStatus(projectID: projectID)
    }

    /// Repair from `agents[]`: each broken part's `repair_argv`, then each
    /// part never set up (D5: it comes along, as Codex's did). A failure of
    /// a part never set up is kept under that agent's id in
    /// `agentSetupErrors` (Codex's feeds the header's setup notice); any
    /// other goes to the install note. One part failing does not stop the
    /// next.
    private func repairParts(of status: WorkbenchInstallStatus, projectID: Int64) async {
        guard let cli else { return }
        var notes: [String] = []
        let top = status.agents.first?.id
        for part in status.repairParts + status.setupParts {
            do {
                try await cli.runRepair(argv: part.repairArgv)
                if part.state == .notSetUp { setSetupError(nil, projectID: projectID, agent: part.id) }
            } catch {
                let name = AgentKind(registryID: part.id).displayName
                if part.state == .notSetUp {
                    setSetupError("Repairing \(name) failed: \(error.localizedDescription)", projectID: projectID, agent: part.id)
                } else {
                    notes.append(part.id == top
                        ? "Repair failed: \(error.localizedDescription)"
                        : "Repairing \(name) failed: \(error.localizedDescription)")
                }
            }
        }
        if !notes.isEmpty { installNotes[projectID] = notes.joined(separator: " ") }
    }

    /// Re-run setup (#91): `workbench resync` re-indexes the folder's
    /// documents for search and re-installs missing or outdated integration pieces, then
    /// the page reloads what it may have changed. Additive only — it never
    /// creates targets; the result's suggestions say what to ask the agent.
    func resync(projectID: Int64) async {
        guard !refusesInstall(projectID: projectID) else { return }
        guard let cli else {
            // The button is always shown, so say why nothing happened.
            resyncErrors[projectID] = "The watchtower CLI was not found."
            return
        }
        resyncing.insert(projectID)
        defer { resyncing.remove(projectID) }
        resyncErrors[projectID] = nil
        resyncResults[projectID] = nil
        do {
            resyncResults[projectID] = try await cli.resync(projectID: projectID)
        } catch is DecodingError {
            resyncErrors[projectID] = "Re-run Setup ran, but its report could not be read (is the CLI out of date?)."
        } catch {
            resyncErrors[projectID] = "Re-run Setup failed: \(error.localizedDescription)"
        }
        // The CLI may have installed files even when it failed or its report
        // could not be read.
        await reload()
        await refreshInstallStatus(projectID: projectID)
    }

    /// Setup, Repair and Re-run Setup all run the folder install (`claude mcp`
    /// remove/add, the settings merge); never two at once for one project.
    func isInstalling(projectID: Int64) -> Bool {
        repairing.contains(projectID) || resyncing.contains(projectID)
    }

    /// Whether an install of this project would start nothing now: one runs,
    /// or `workbench create` does. The list may show the new workbench before
    /// its id is known here, so it cannot be told from the others yet.
    func refusesInstall(projectID: Int64) -> Bool {
        isCreatingRow || isInstalling(projectID: projectID)
    }

    /// The header menu's "Archive Closed Targets After" (board #301). The
    /// board picks the change up through its fingerprint; the reload refreshes
    /// the menu's checkmark.
    func setArchiveAfterDays(_ days: Int, projectID: Int64) async {
        do {
            try await dbPool.write { try WorkbenchQueries.setArchiveAfterDays($0, projectID: projectID, days: days) }
            archiveSettingErrors[projectID] = nil
        } catch {
            archiveSettingErrors[projectID] = "Could not change the archive setting: \(error.localizedDescription)"
            return
        }
        await reload()
    }

    /// The header menu's "Worktree Setup Command…" (board #229): the command
    /// a new session's worktree runs before the agent starts; empty = none.
    /// Returns whether it was saved, so the sheet stays open on a failure.
    @discardableResult
    func setWorktreeSetup(_ command: String, projectID: Int64) async -> Bool {
        do {
            try await dbPool.write { try WorkbenchQueries.setWorktreeSetup($0, projectID: projectID, command: command) }
            worktreeSetupErrors[projectID] = nil
        } catch {
            worktreeSetupErrors[projectID] = "Could not save the worktree setup command: \(error.localizedDescription)"
            return false
        }
        await reload()
        return true
    }

    func loadInstructions(projectID: Int64) async {
        await runInstructions(projectID: projectID, field: nil) { try await $0.instructions(workbenchID: projectID) }
    }

    /// Saves this workbench's text for one field; false = refused or failed
    /// (the message is in `instructionErrors`, nothing was stored).
    @discardableResult
    func saveInstruction(projectID: Int64, field: InstructionField, body: String) async -> Bool {
        await runInstructions(projectID: projectID, field: field) {
            try await $0.setInstruction(field: field, workbenchID: projectID, body: body)
        }
    }

    @discardableResult
    private func runInstructions(
        projectID: Int64,
        field: InstructionField?,
        _ call: (WorkbenchCLI) async throws -> OwnerInstructionsState
    ) async -> Bool {
        guard let cli else {
            setInstructionError("The watchtower command-line tool is not available.", projectID: projectID, field: field)
            return false
        }
        do {
            instructions[projectID] = try await call(cli)
            instructionErrors[projectID] = nil
            return true
        } catch is CancellationError {
            return false
        } catch {
            setInstructionError(error.localizedDescription, projectID: projectID, field: field)
            return false
        }
    }

    private func setInstructionError(_ message: String, projectID: Int64, field: InstructionField?) {
        instructionErrors[projectID, default: [:]][field ?? .session] = message
    }

    /// The Agent settings sheet's read (spec 2026-10-15 §8).
    func loadMethodology(projectID: Int64) async {
        await runMethodology(projectID: projectID) { try await $0.methodology(projectID: projectID) }
    }

    /// One picker's change; `WorkbenchMethodologyKey.fromFile` drops the
    /// personal setting. Go updates the folder's skills after a preset change.
    func setMethodology(_ key: WorkbenchMethodologyKey, to choice: String, projectID: Int64) async {
        await runMethodology(projectID: projectID) {
            try await $0.setMethodology(projectID: projectID, key: key, choice: choice)
        }
    }

    /// "Create workflow.md": the commented template, never over a file.
    func createWorkflowFile(projectID: Int64) async {
        await runMethodology(projectID: projectID) { try await $0.createWorkflowFile(projectID: projectID) }
    }

    /// Runs one methodology call: its answer replaces the shown state and its
    /// failure (if any) is shown; a call that could not run keeps the last
    /// state and shows why. Only the workbench's latest call lands — a stale
    /// read never overwrites a newer change — and a cancelled call (the
    /// sheet closed) changes nothing.
    private func runMethodology(
        projectID: Int64,
        _ call: (WorkbenchCLI) async throws -> WorkbenchMethodologyState
    ) async {
        guard let cli else {
            methodologyErrors[projectID] = "The watchtower command-line tool is not available."
            return
        }
        let seq = (methodologyCallSeq[projectID] ?? 0) + 1
        methodologyCallSeq[projectID] = seq
        do {
            let state = try await call(cli)
            guard methodologyCallSeq[projectID] == seq else { return }
            methodology[projectID] = state
            methodologyErrors[projectID] = state.failure
        } catch is CancellationError {
            return
        } catch {
            guard methodologyCallSeq[projectID] == seq else { return }
            methodologyErrors[projectID] = "Could not run watchtower workbench methodology: \(error.localizedDescription)"
        }
    }

    /// Project setup's Worktrees section (#2987 spec §4.5): reads the settings,
    /// then the disk counts (lazily, after the settings).
    ///
    /// Every Worktrees read and write keeps these rules:
    /// 1. A successful write's answer is authoritative: its settings always land.
    /// 2. A settings read (this load's, or a failed write's re-read) lands only
    ///    if no newer settings read began, no write was in flight when it began
    ///    and no write began while it ran. A landing read is then newer than
    ///    every write's outcome.
    /// 3. A failed write's re-read never touches the error or the refusal.
    /// 4. The error and the refusal belong to the latest write: a write clears
    ///    both when it starts and publishes its own failure or refusal only
    ///    while it is still the latest write. The one other owner is this load,
    ///    and only when its read lands (rule 2, so it is newer than every write):
    ///    it clears both on success (an old refusal never sits under an empty
    ///    field) or shows its own read failure (the section would be blank).
    /// 5. The `--disk` scan runs only from the latest load and lands only while
    ///    that load is still the latest; leaving the screen cancels it. The
    ///    line is "—" while it runs and after a failure.
    /// No counter is held across an `await` except `worktreeWritesInFlight`,
    /// which is released on every exit of the write call, cancellation included.
    func loadWorktreeCleanup(projectID: Int64) async {
        guard let cli else {
            worktreeCleanupErrors[projectID] = Self.cliMissingMessage
            return
        }
        let load = (worktreeLoadSeq[projectID] ?? 0) + 1
        worktreeLoadSeq[projectID] = load
        switch await readWorktreeSettings(projectID: projectID, cli: cli) {
        case .success?:
            worktreeCleanupErrors[projectID] = nil
            worktreeCleanupRefusals[projectID] = nil
        case .failure(let error)?:
            worktreeCleanupErrors[projectID] = Self.boardColumnsMessage(error)
        case nil:
            break
        }
        guard !Task.isCancelled, worktreeLoadSeq[projectID] == load, worktreeCleanup[projectID] != nil else { return }
        worktreeDisk[projectID] = nil
        do {
            let disk = try await cli.worktreeDisk(projectID: projectID)
            try Task.checkCancellation()
            guard worktreeLoadSeq[projectID] == load else { return }
            worktreeDisk[projectID] = disk
        } catch is CancellationError {
            return
        } catch {
            // The line stays "—"; the counts are a courtesy, not a setting.
            if worktreeLoadSeq[projectID] == load { worktreeDisk[projectID] = nil }
        }
    }

    /// One settings read under rule 2 of `loadWorktreeCleanup`: on success the
    /// settings are stored. Returns the outcome when the read lands, nil when
    /// it was dropped or cancelled. Never touches the error or the refusal.
    private func readWorktreeSettings(projectID: Int64, cli: WorkbenchCLI) async -> Result<Void, Error>? {
        let read = (worktreeReadSeq[projectID] ?? 0) + 1
        worktreeReadSeq[projectID] = read
        let writesAtStart = worktreeWriteSeq[projectID] ?? 0
        let noWriteInFlight = (worktreeWritesInFlight[projectID] ?? 0) == 0
        let outcome: Result<WorktreeCleanupSettings, Error>
        do {
            outcome = .success(try await cli.worktreeCleanup(projectID: projectID))
        } catch is CancellationError {
            return nil
        } catch {
            outcome = .failure(error)
        }
        guard !Task.isCancelled, noWriteInFlight, worktreeReadSeq[projectID] == read,
              (worktreeWriteSeq[projectID] ?? 0) == writesAtStart else { return nil }
        if case .success(let state) = outcome { worktreeCleanup[projectID] = state }
        return outcome.map { _ in () }
    }

    /// One write, under the rules on `loadWorktreeCleanup`. The state becomes
    /// the CLI's answer; a refusal (its text kept for the add field) writes
    /// nothing; a failure shows its error, then re-reads the stored settings
    /// (not the disk), so the screen shows what is stored even if a concurrent
    /// load was dropped for this write. True when the write was applied.
    @discardableResult
    func setWorktreeCleanup(projectID: Int64, change: WorktreeCleanupChange) async -> Bool {
        guard let cli else {
            worktreeCleanupErrors[projectID] = Self.cliMissingMessage
            return false
        }
        let seq = (worktreeWriteSeq[projectID] ?? 0) + 1
        worktreeWriteSeq[projectID] = seq
        worktreeCleanupErrors[projectID] = nil
        worktreeCleanupRefusals[projectID] = nil
        let state: WorktreeCleanupSettings
        do {
            worktreeWritesInFlight[projectID, default: 0] += 1
            defer { worktreeWritesInFlight[projectID, default: 1] -= 1 }
            state = try await cli.setWorktreeCleanup(projectID: projectID, change: change)
        } catch is CancellationError {
            return false
        } catch {
            if worktreeWriteSeq[projectID] == seq { worktreeCleanupErrors[projectID] = Self.boardColumnsMessage(error) }
            _ = await readWorktreeSettings(projectID: projectID, cli: cli)
            return false
        }
        worktreeCleanup[projectID] = state
        if worktreeWriteSeq[projectID] == seq { worktreeCleanupRefusals[projectID] = state.refused?.message }
        return state.refused == nil
    }

    /// Project setup's column write (#2731 §4.3; board #267, #713 AI-14 §1;
    /// `WorkbenchBoardViewModel.editColumns`): Go replaces the whole
    /// definition or refuses it (nothing written).
    func saveBoardColumns(_ def: WorkbenchBoardColumns, projectID: Int64) async throws -> WorkbenchBoardColumns {
        guard let cli else { throw WorkbenchBoardColumnsError.cliUnavailable }
        return try await cli.setBoardColumns(projectID: projectID, def)
    }

    /// A refused definition's own message (Go prints it alone on stderr);
    /// anything else as the error describes itself.
    static func boardColumnsMessage(_ error: Error) -> String {
        if case let CLIRunnerError.nonZeroExit(code, stderr) = error {
            let text = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
            return text.isEmpty ? "watchtower exited with code \(code)" : text
        }
        return error.localizedDescription
    }

    /// The header menu's "Archive Closed Targets Now" (board #415): every
    /// target closed by now leaves the board. The board picks the stamp up
    /// through its fingerprint; the reload shows "Undo Archive Now".
    func archiveClosedTargetsNow(projectID: Int64) async {
        do {
            try await dbPool.write { try WorkbenchQueries.archiveClosedTargetsNow($0, projectID: projectID) }
            archiveSettingErrors[projectID] = nil
        } catch {
            archiveSettingErrors[projectID] = "Could not archive closed targets: \(error.localizedDescription)"
            return
        }
        await reload()
    }

    /// The header menu's "Undo Archive Now" (board #415): forgets the stamp,
    /// so only the age rule archives again.
    func undoArchiveNow(projectID: Int64) async {
        do {
            try await dbPool.write { try WorkbenchQueries.clearArchivedThrough($0, projectID: projectID) }
            archiveSettingErrors[projectID] = nil
        } catch {
            archiveSettingErrors[projectID] = "Could not undo Archive Now: \(error.localizedDescription)"
            return
        }
        await reload()
    }

    func dismissResync(projectID: Int64) {
        resyncResults[projectID] = nil
        resyncErrors[projectID] = nil
    }
}

/// Why a board column edit could not run its CLI call.
enum WorkbenchBoardColumnsError: LocalizedError {
    case cliUnavailable

    var errorDescription: String? {
        "The watchtower command-line tool is not available."
    }
}

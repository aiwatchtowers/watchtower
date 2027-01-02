import AppKit
import Foundation
import GRDB
import Observation
import WatchtowerCore

/// The owner asks of the workbench on screen (spec 2026-10-03 Parts 5 and 8).
/// Owned by `WorkbenchesViewModel` (AppState), so the drafts, a pending
/// answer and its notice survive navigation (house rule).
///
/// The agent writes asks from another process (`watchtower mcp --workbench`),
/// which ValueObservation cannot see, so the board's pattern applies: a cheap
/// fingerprint read every 5 s while the Workbench tab is on screen, and on
/// app activation; the asks reload only when it moved.
@MainActor
@Observable
final class OwnerAsksViewModel {
    /// Where a written answer's line went (PROJ-12, board #379): the
    /// session line delivery's own (`SessionLineDelivery.Delivery`).
    typealias Delivery = SessionLineDelivery.Delivery

    /// What one `answer(_:with:)` call came to.
    enum AnswerResult: Equatable {
        /// Written; the line went as the delivery says.
        case delivered(Delivery)
        /// An answer to the ask was already being written: nothing done.
        case busy
        /// The ask was no longer open (withdrawn, superseded): nothing written.
        case notOpen
        /// Not written: Go's reader would refuse it (`OwnerAskAnswerProblem.message`,
        /// also in `answerErrors`).
        case invalid(String)
        /// Not written: the write failed (the reason, also in `answerErrors`).
        case failed(String)

        var delivery: Delivery? {
            if case let .delivered(delivery) = self { delivery } else { nil }
        }
    }

    /// A Quick answer's notice where the owner tapped (`quickNotices`).
    struct QuickNotice: Identifiable, Equatable {
        let ask: OwnerAsk
        let notice: AnswerNotice
        var id: Int64 { ask.id }
    }

    /// What the last answer to an ask came to, shown beside it.
    enum AnswerNotice: Equatable {
        /// Written; the line went as the delivery says. An ask without a
        /// session counts as `.noSession`.
        case delivered(Delivery)
        /// Written; the line is held (`.held`) because Watchtower lost the
        /// agent's events (`SessionLineDelivery.HoldCause.eventsLost`).
        case heldEventsLost
        /// Not written: the ask was no longer open (withdrawn, superseded).
        case withdrawn

        /// The text for a session of the primary agent (`text(agent:)`).
        var text: String { text(agent: .primary) }

        /// The text, naming the agent the line went to (nil: not known).
        func text(agent: AgentKind?) -> String {
            switch self {
            case .delivered(.submitted): OwnerAsksViewModel.answerSentNote(to: agent)
            case .delivered(.typed): OwnerAsksViewModel.answerTypedNote
            case .delivered(.returnHeld): OwnerAsksViewModel.answerReturnHeldNote
            case .delivered(.copied): OwnerAsksViewModel.answerCopiedNote
            case .delivered(.held): OwnerAsksViewModel.answerHeldNote(for: agent)
            case .delivered(.queued): OwnerAsksViewModel.answerQueuedNote
            case .delivered(.noSession): OwnerAsksViewModel.noSessionNote
            case .delivered(.unknown): OwnerAsksViewModel.answerUnknownNote
            case .heldEventsLost: OwnerAsksViewModel.answerEventsLostNote(for: agent)
            case .withdrawn: OwnerAsksViewModel.withdrawnNote
            }
        }
    }

    /// The agent's name in the notes that name it (board #399): its row's
    /// short tag ("Claude" for Claude Code, the notes' wording before
    /// Codex). No agent named (nil) reads as the primary agent's, as before;
    /// an id no session row has is "unknown agent <id>", never another's.
    nonisolated static func agentNoteName(_ agent: AgentKind?) -> String {
        guard let agent else {
            return AgentKind.primary.row.map { $0.tag.isEmpty ? $0.displayName : $0.tag } ?? "the agent"
        }
        return agent.row.map { $0.tag.isEmpty ? $0.displayName : $0.tag } ?? AgentKind.unknownLabel(agent.rawValue)
    }

    /// The session pane's paste and clipboard hints of a comment's Send or a
    /// hand-off (`TerminalCenter.pasteHints`/`clipboardHints`).
    nonisolated static func sentNote(into agent: AgentKind?) -> String {
        "Pasted into \(agentNoteName(agent)) — press Return to send"
    }
    nonisolated static let sentNote = sentNote(into: .primary)
    /// The paste hint when the line shares the prompt with other text not
    /// sent — an answer left typed, a draft (`TerminalCenter.sharedPrompts`).
    nonisolated static func sentBesideTextNote(into agent: AgentKind?) -> String {
        "Pasted into \(agentNoteName(agent)) next to text not sent yet — press Return to send them together"
    }
    nonisolated static let sentBesideTextNote = sentBesideTextNote(into: .primary)
    /// The pane's bar of a pasted line. `eventsLost`, `toolOpen`: it says to
    /// look at the terminal first, for the reason `WorkchatOutgoing.lookFirst` gives.
    nonisolated static func pastedNote(
        into agent: AgentKind?, besideText: Bool, eventsLost: Bool, toolOpen: Bool = false
    ) -> String {
        guard let look = WorkchatOutgoing.lookFirst(eventsLost: eventsLost, toolOpen: toolOpen) else {
            return besideText ? sentBesideTextNote(into: agent) : sentNote(into: agent)
        }
        let place = besideText ? " next to text not sent yet" : ""
        return "Pasted into \(agentNoteName(agent))\(place), not sent. \(look)"
    }
    /// The same bar while the session host holds the Return for an open tool
    /// call (`TerminalCenter.heldReturns`): nothing to press, as a Return may
    /// answer the prompt that call waits at.
    nonisolated static func returnHeldNote(into agent: AgentKind?) -> String {
        "Pasted into \(agentNoteName(agent)) — \(WorkchatOutgoing.goesByItself)"
    }
    nonisolated static let copiedNote = "Prompt copied — press ⌘V in the terminal"
    nonisolated static func answerSentNote(to agent: AgentKind?) -> String {
        "Answer sent to \(agentNoteName(agent))"
    }
    nonisolated static let answerSentNote = answerSentNote(to: .primary)
    /// An answer's line not sent yet (boards #364, #379): the drawer's
    /// notice and the session pane's hint (`TerminalCenter.answerHints`).
    nonisolated static func answerHeldNote(for agent: AgentKind?) -> String {
        "Answer saved — it goes to \(agentNoteName(agent)) once the permission prompt is resolved"
    }
    nonisolated static let answerHeldNote = answerHeldNote(for: .primary)
    /// Held for the rest of this run: the next one's brief has the answer.
    nonisolated static func answerEventsLostNote(for agent: AgentKind?) -> String {
        "Answer saved — not typed: Watchtower lost \(agentNoteName(agent))'s events. Start the session again to give it the answer"
    }
    nonisolated static let answerStillHeldNote =
        "Still waiting for the permission prompt — Dismiss to send the answer through the session's brief instead"
    nonisolated static let answerQueuedNote = "Answer saved — sending after the previous answer"
    /// The session's channel did not confirm the line (`.unknown`, P25):
    /// it is not sent again; the answer is in the session's next brief.
    nonisolated static let answerUnknownNote = "May not have reached the session. The answer is saved."
    nonisolated static let answerTypedNote = "Answer typed into the terminal — press Return to send"
    nonisolated static let answerReturnHeldNote = "Answer typed into the terminal — \(WorkchatOutgoing.goesByItself)"
    /// `answerTypedNote` when the prompt holds other text not sent too, such
    /// as a hand-off that crossed the answer (`TerminalCenter.sharedPrompts`).
    nonisolated static let answerTypedBesideTextNote =
        "Answer typed next to text not sent yet — press Return to send them together"
    /// The same for an answer left typed (the drawer's notice, the pane's bar).
    nonisolated static func answerTypedNote(besideText: Bool, eventsLost: Bool, toolOpen: Bool = false) -> String {
        guard let look = WorkchatOutgoing.lookFirst(eventsLost: eventsLost, toolOpen: toolOpen) else {
            return besideText ? answerTypedBesideTextNote : answerTypedNote
        }
        return "Answer typed\(besideText ? " next to text not sent yet" : ""), not sent. \(look)"
    }
    nonisolated static let answerCopiedNote = "Answer copied — paste it into the terminal and press Return"
    nonisolated static let noSessionNote = "Answer saved — it goes to the session's brief when it starts"
    /// An automation's ask (spec §13.3): its run reads the answer, no session does.
    nonisolated static let automationAnswerNote = "Answer saved — the automation goes on with it"
    nonisolated static let withdrawnNote = "The agent withdrew this ask — your draft is kept"
    static let pollInterval: Duration = .seconds(5)
    /// A line held behind a permission prompt this long with no change
    /// gets the "still waiting" hint. It is never sent on a timer: only the
    /// prompt's answer (or Dismiss) ends the hold.
    static let stillHeldAfter: Duration = .seconds(60)
    static let drawerWidthKey = "workbench.asks.drawerWidth"
    nonisolated static let drawerWidthRange: ClosedRange<Double> = 320...900
    static let defaultDrawerWidth: Double = 440

    /// One session's closed list, or (`sessionID` nil) the asks filed from
    /// outside the app — with `automations`, the automation runs' asks.
    struct ClosedListKey: Hashable {
        let projectID: Int64
        let sessionID: Int64?
        var automations = false
    }

    /// Never written to the DB; answering is what persists a draft.
    let drafts = OwnerAskDrafts()
    /// The comment fields that hold unsaved text, each with its ask
    /// (`reportUnsavedComment`). Not observed: read when an answer comes from
    /// outside the drawer, never drawn.
    @ObservationIgnored private var unsavedComments: [UUID: Int64] = [:]
    /// The review marks being written, and the comments no write has stored.
    let markWrites = SpecReviewMarkWrites()
    /// The text in the comment composer of each ask's document, by ask: it stays with its ask while the drawer shows
    /// another one, and goes when the owner closes the drawer (`closeDrawer`) or with the ask's answer.
    private var composerTexts: [Int64: (projectID: Int64, text: String)] = [:]
    /// The open review screens with discussions (`trackDiscussionDrafts`).
    @ObservationIgnored private let discussionModels = NSHashTable<SpecReviewModel>.weakObjects()
    /// Review snapshots rendered for the drawer.
    let reviewDocuments = OwnerAskReviewDocuments()
    /// Each workbench's open asks, oldest first, as last read.
    private(set) var openAsks: [Int64: [OwnerAsk]] = [:]
    /// Each workbench's folders as the last read of its asks saw them: a
    /// review's `doc_path` is relative to its `doc_folder_id` (#2003).
    private(set) var benchFolders: [Int64: BenchFolders] = [:]
    /// The last answer's outcome per ask id, until dismissed.
    private(set) var answerNotices: [Int64: AnswerNotice] = [:]
    /// The session each of those answers went to: a stall restart may have
    /// moved the ask after its card was read.
    private(set) var answeredSessions: [Int64: Int64] = [:]
    /// The asks answered (or found withdrawn) from a Quick ask's row, and
    /// any answer whose line may not have reached the session (`.unknown`:
    /// the drawer closed, and no pane bar asks for a Return), as they were,
    /// until their notice is dismissed (`quickNotices`).
    private(set) var quickAnswered: [Int64: OwnerAsk] = [:]
    /// Why the last read of a workbench's asks failed; the next read clears it.
    private(set) var loadErrors: [Int64: String] = [:]
    /// Why the last answer to an ask failed, apart from the reads: a good
    /// reload never hides it; the next answer that saves clears it.
    private(set) var answerErrors: [Int64: String] = [:]
    /// A folder suggestion card's phase by ask id (#2003, spec §6.7): busy
    /// while its add runs, failed with its line until `OK`. Absent = ready.
    private(set) var folderPhases: [Int64: FolderSuggestionPresentation.Phase] = [:]
    /// Folder asks answered with a failed add, as they were: their card
    /// stays on screen with the reason until `OK` (`folderCardDone`).
    private(set) var heldFolderAsks: [Int64: OwnerAsk] = [:]
    /// Folder cards with an action running (Put on Bench, Not Now, Never,
    /// Retry), claimed before its first await: one action per card at a time.
    private(set) var folderWorking: Set<Int64> = []
    /// `workbench folder quiet|decline` for the folder cards (Go writes
    /// `session_outside_touches.quiet` and `workbench_folder_declines`; the
    /// Desktop never does). Set by `WorkbenchesViewModel`.
    @ObservationIgnored var folderCLI: WorkbenchCLI?
    /// Put on Bench's `workbench folder add` (`agent_suggestion`), which also
    /// refreshes FILES; set by `WorkbenchesViewModel`.
    @ObservationIgnored var addSuggestedFolder: ((_ path: String, _ projectID: Int64) async throws -> FolderResult)?
    /// The bench a card's folder turned out to be on when Put on Bench ran
    /// (F14, spec §7 "suggestion"): the card switches to the merge variant.
    private(set) var folderMergeBench: [Int64: FolderSuggestionPayload.OtherBench] = [:]
    /// Merge Benches… on a card: opens the merge confirmation for that
    /// bench into the ask's; set by `WorkbenchesViewModel`.
    @ObservationIgnored var offerMerge: ((_ ask: OwnerAsk, _ bench: FolderSuggestionPayload.OtherBench, _ path: String) async -> Void)?
    /// Each workbench's open asks the app saw bound to a session that has
    /// since been deleted (board #542): in the DB they are session-less like
    /// one filed outside the app; only this run of the app tells them apart.
    private(set) var sessionDeletedAskIDs: [Int64: Set<Int64>] = [:]
    /// Each workbench's closed asks per session (nil = outside the app), as
    /// the session rows count them.
    private(set) var closedCounts: [Int64: [Int64?: Int]] = [:]
    /// Each workbench's closed automation asks, as the stack's automations
    /// line counts them (`OwnerAskQueries.closedAutomationCount`).
    private(set) var closedAutomationCounts: [Int64: Int] = [:]
    /// Each workbench's automation asks → "⚙ <automation> · run #N"
    /// (`AutomationQueries.askLabels`) — the open ones, the drawer's and
    /// those of the automations' closed list — as last read.
    private(set) var automationLabels: [Int64: [Int64: String]] = [:]
    /// Each workbench's superseded ask id → the round that replaced it.
    private(set) var replacements: [Int64: [Int64: Int64]] = [:]
    /// The read-only lists behind "N closed", read when one opens.
    private(set) var closedLists: [ClosedListKey: [OwnerAsk]] = [:]
    /// Why the last read of a list failed: the first read's error, or a
    /// reload's over the list kept on screen (`ClosedAskListCopy`). The
    /// next good read clears it.
    private(set) var closedErrors: [ClosedListKey: String] = [:]
    /// The rows of a list's last good read that could not be decoded.
    private(set) var closedUnreadable: [ClosedListKey: String] = [:]
    /// When each list was last read without an error.
    private(set) var closedReadAt: [ClosedListKey: Date] = [:]
    /// Lists being read: the header's spinner.
    private(set) var closedLoading: Set<ClosedListKey> = []
    /// A row's ask was gone when clicked; cleared by the next open of the list.
    var closedListNotices: [ClosedListKey: String] = [:]
    /// Each list's newest started read; an older read that finishes later is dropped.
    @ObservationIgnored private var closedGenerations: [ClosedListKey: Int] = [:]
    /// The closed list each workbench's drawer shows in place of an ask
    /// (#1713); never set together with `drawerAskIDs`.
    private(set) var drawerClosedLists: [Int64: ClosedListKey] = [:]
    /// The list the drawer's ask was opened from: it draws the back row,
    /// and Esc goes back. Any other way of opening an ask clears it.
    private(set) var closedListOrigins: [Int64: ClosedListKey] = [:]
    /// Each list's search text and keyboard cursor, for the app run.
    var closedListQueries: [ClosedListKey: String] = [:]
    var closedListCursors: [ClosedListKey: Int64] = [:]
    /// The asks a drawer shows that are no longer open (answered, withdrawn
    /// meanwhile, or picked from a closed list), as last read.
    private(set) var shownAsks: [Int64: OwnerAsk] = [:]
    /// Asks an answer is being written for: Answer is disabled meanwhile,
    /// and a second click writes nothing.
    private(set) var answering: Set<Int64> = []
    /// The ask each workbench's drawer shows (nil = closed). An answer that
    /// went to its session (sent, typed, copied or held) closes it: the
    /// terminal takes over.
    private(set) var drawerAskIDs: [Int64: Int64] = [:]
    /// Per workbench, the open asks the owner closed a drawer on (Later, ×,
    /// an answer): the drawer does not open on them by itself again — only
    /// a new ask opens it (board #364). Pruned to the open asks on each read.
    private(set) var dismissedAskIDs: [Int64: Set<Int64>] = [:]
    /// Session panes on screen with room for a drawer beside the terminal
    /// (`OwnerAskDrawerLayout.fitsBeside`), as their views measured them.
    /// A drawer opens by itself only there: elsewhere — too narrow, or not
    /// measured yet — it would cover a terminal that may hold the keyboard.
    @ObservationIgnored private(set) var roomySessions: Set<Int64> = []
    /// The drawer takes the whole session pane; closing it resets this.
    var drawerExpanded = false
    /// The item whose "Not clear?" chat each ask's drawer shows in place of
    /// the question (specs 2026-11-24 "The chat view", 2026-11-27 D10): per
    /// ask, at most one item, in memory only; closing the drawer forgets it,
    /// the chats themselves are kept (D5).
    private(set) var explainOpen: [Int64: AskExplainItem] = [:]
    /// Each open explain chat's surface by subject (ask + item), once its
    /// conversation is known: the engine lives in `chats` by its key.
    /// Dropped on close.
    private var explainSpecs: [AskExplainSubject: ChatSurfaceSpec] = [:]
    /// Why an explain chat could not be opened (its conversation or the
    /// workbench could not be read), by subject; cleared on close and on the
    /// next open.
    private(set) var explainErrors: [AskExplainSubject: String] = [:]
    /// The workbench of each ask in `explainOpen`, so a drawer's close
    /// forgets its asks' mode only.
    @ObservationIgnored private var explainProjects: [Int64: Int64] = [:]
    /// Failed opens Retry cannot mend (the workbench is gone), by subject:
    /// their failure shows without Retry. Cleared on close and on the next open.
    private(set) var explainFinal: Set<AskExplainSubject> = []
    /// Subjects whose `openExplain` is running, claimed before its first
    /// await: a second open meanwhile starts no second hidden turn.
    @ObservationIgnored private var explainStarting: Set<AskExplainSubject> = []
    /// An open asked while one of the same subject was running (Back, then
    /// reopen before `chat.new` answered), with that open's ask: the running
    /// open reads the surface again for it, so the latest open's read wins.
    @ObservationIgnored private var explainReopened: [AskExplainSubject: OwnerAsk] = [:]
    /// The sessions waiting in the Undo window of a session delete
    /// (`WorkbenchesViewModel.pendingDeletes`, PROJ-17): deleted as far as
    /// the owner can tell, so an explain chat never reads their folder.
    @ObservationIgnored var hiddenSessions: @MainActor () -> Set<Int64> = { [] }
    /// The app's embedded chats, set only where a CLI can run the assistant
    /// (AppState); nil: no "Not clear?" chat.
    @ObservationIgnored var chats: EmbeddedChatCenter?
    @ObservationIgnored var chatWrites: ChatWrites = .notReady
    /// Seams for tests: the provider and capability rows an explain turn's
    /// folder access follows.
    @ObservationIgnored var explainConfigProvider: @MainActor () -> String? = { ConfigService().aiProvider }
    @ObservationIgnored var explainCatalog: AIModelCatalog = .shared
    /// Each explain engine made again after the center let it go, counted by
    /// subject: what `explainEngine(for:item:)` observes.
    private var explainBuilds: [AskExplainSubject: Int] = [:]
    /// A (or ⌃⌘A) on the workbench page (board #412): that workbench's
    /// stack gives its oldest card the keyboard once its
    /// `OwnerAskStackSection` shows it (`takeStackKeyboardRequest`).
    private(set) var stackKeyboardRequest: StackKeyboardRequest?
    /// Workbenches whose drawer takes the bare keys (board #412): a click
    /// in it, or an ask opened or switched from the keyboard, made it
    /// active; a click elsewhere or the drawer going ends it. Read at key
    /// time only.
    @ObservationIgnored private(set) var drawerKeysActive: Set<Int64> = []
    /// Per workbench, what a click in its drawer took the keyboard from
    /// (board #536): shared by every host the drawer moves through, so the
    /// real close hands it back. Never observed.
    @ObservationIgnored private var keyboardLoans: [Int64: OwnerAskKeyboardLoan] = [:]
    /// The drawer's width, kept across launches under `drawerWidthKey`.
    private(set) var drawerWidth: Double

    /// Whether the Workbench tab is what the owner sees; the poll reads only then.
    @ObservationIgnored var isTabOnScreen: () -> Bool = { false }
    /// The workbench on screen, whose asks the poll follows.
    @ObservationIgnored var watchedProjectID: () -> Int64? = { nil }
    /// An answer's line went to `sessionID` (sent, typed, copied or held):
    /// the page shows that terminal and moves the keyboard into it.
    @ObservationIgnored var onDelivered: ((_ projectID: Int64, _ sessionID: Int64, _ delivery: Delivery) -> Void)?
    /// How Watchman has a session that shows its Watchman view, not its
    /// terminal; nil for any other.
    @ObservationIgnored var heldState: (Int64) -> WatchmanArmedState? = { _ in nil }
    /// A workbench's open asks were read: the page opens a new one's drawer
    /// if its session is on screen (`WorkbenchesViewModel.openNewAsk`).
    @ObservationIgnored var onLoaded: ((_ projectID: Int64) -> Void)?
    /// An answer was saved: the session states re-read their open asks.
    @ObservationIgnored var onAnswered: (() async -> Void)?
    /// `automations wake` after an automation's ask was answered, so its
    /// waiting run resumes now rather than on the daemon's next tick.
    @ObservationIgnored var wakeAutomations: (() async throws -> Void)?
    /// The delivery's gates (`SessionLineDelivery`), set here by the
    /// wiring and the tests: a permission prompt holds a line, the hooks'
    /// report this run allows its Return, and a fresh read precedes it.
    var needsApproval: (_ sessionID: Int64) -> Bool {
        get { lineDelivery.needsApproval }
        set { lineDelivery.needsApproval = newValue }
    }
    var eventsLost: (_ sessionID: Int64) -> Bool {
        get { lineDelivery.eventsLost }
        set { lineDelivery.eventsLost = newValue }
    }
    var hasHookState: (_ sessionID: Int64) -> Bool {
        get { lineDelivery.hasHookState }
        set { lineDelivery.hasHookState = newValue }
    }
    var refreshStates: () async -> Bool {
        get { lineDelivery.refreshStates }
        set { lineDelivery.refreshStates = newValue }
    }
    /// Seams for tests: the poll's wait, the held hint's wait and the
    /// activation notifications.
    @ObservationIgnored var pollSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    @ObservationIgnored var holdSleep: (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    @ObservationIgnored var notificationCenter: NotificationCenter = .default
    /// Seam for tests: the read behind `refreshIfChanged`.
    @ObservationIgnored lazy var readFingerprint: (Int64) async throws -> String = { [dbPool] projectID in
        try await dbPool.read { try Self.fingerprint($0, projectID: projectID) }
    }

    private let dbPool: DatabasePool
    private let terminalCenter: TerminalCenter?
    private let defaults: UserDefaults
    @ObservationIgnored private var fingerprints: [Int64: String] = [:]
    /// Where an answer's line goes (PROJ-12): its held and queued lines
    /// (in memory only: after a quit the ask stays `answered` and the
    /// session's next brief lists it), one queue per session.
    @ObservationIgnored private let lineDelivery: SessionLineDelivery
    /// The latest held hint's watch per session (`watchHold`): an older
    /// watch never marks a newer hold.
    @ObservationIgnored private var heldSerials: [Int64: Int] = [:]
    @ObservationIgnored private var holdSerial = 0
    /// Each running hold watch by its serial, until it ends; tests await one.
    @ObservationIgnored private(set) var holdWatches: [Int: Task<Void, Never>] = [:]
    @ObservationIgnored private var pollTask: Task<Void, Never>?
    @ObservationIgnored private var activationObserver: NSObjectProtocol?

    init(
        dbPool: DatabasePool,
        terminalCenter: TerminalCenter?,
        lineDelivery: SessionLineDelivery,
        defaults: UserDefaults = .standard
    ) {
        self.dbPool = dbPool
        self.terminalCenter = terminalCenter
        self.lineDelivery = lineDelivery
        self.defaults = defaults
        drawerWidth = Self.clampDrawerWidth(defaults.object(forKey: Self.drawerWidthKey) as? Double ?? Self.defaultDrawerWidth)
        // Each sentence goes with its own cause. A comment being saved again counts: it may fail again.
        markWrites.onSettled = { [weak self] askID in
            guard let self, let error = answerErrors[askID] else { return }
            if (error == Self.commentNotSavedMessage && !markWrites.holdsComment(askID: askID))
                || (error == Self.markNotSavedMessage && !markWrites.holdsFailure(askID: askID)) {
                answerErrors[askID] = nil
            }
        }
    }

    func stack(projectID: Int64) -> OwnerAskStack {
        OwnerAskStack(openAsks[projectID] ?? [])
    }

    // MARK: - Loading

    /// What one read of a workbench's asks gives.
    private struct Snapshot {
        let open: OwnerAskRows
        let fingerprint: String
        let closedCounts: [Int64?: Int]
        let closedAutomationCount: Int
        let replacements: [Int64: Int64]
        /// The drawer's ask when it is no longer open.
        let shown: OwnerAsk?
        let automationLabels: [Int64: String]
        let folders: BenchFolders
    }

    func load(projectID: Int64) async {
        let drawerID = drawerAskIDs[projectID]
        let closedAutomationAsks = closedLists[ClosedListKey(projectID: projectID, sessionID: nil, automations: true)] ?? []
        do {
            let snapshot = try await dbPool.read { db in
                let open = try OwnerAskQueries.openAsks(db, projectID: projectID)
                let shown = try drawerID.flatMap { id in
                    open.asks.contains { $0.id == id } ? nil : try OwnerAskQueries.ask(db, id: id, projectID: projectID)
                }
                let automationAsks = (open.asks + [shown].compactMap(\.self) + closedAutomationAsks)
                    .filter { $0.automationRunID != nil }
                return Snapshot(
                    open: open,
                    fingerprint: try Self.fingerprint(db, projectID: projectID),
                    closedCounts: try OwnerAskQueries.closedCounts(db, projectID: projectID),
                    closedAutomationCount: try OwnerAskQueries.closedAutomationCount(db, projectID: projectID),
                    replacements: try OwnerAskQueries.replacements(db, projectID: projectID),
                    shown: shown,
                    automationLabels: try AutomationQueries.askLabels(db, askIDs: automationAsks.map(\.id)),
                    folders: try WorkbenchFolderQueries.benchFolders(db, workbenchID: projectID)
                )
            }
            noteDeletedSessions(projectID: projectID, reread: snapshot.open.asks)
            openAsks[projectID] = snapshot.open.asks
            benchFolders[projectID] = snapshot.folders
            fingerprints[projectID] = snapshot.fingerprint
            closedCounts[projectID] = snapshot.closedCounts
            closedAutomationCounts[projectID] = snapshot.closedAutomationCount
            replacements[projectID] = snapshot.replacements
            automationLabels[projectID] = snapshot.automationLabels
            if let shown = snapshot.shown { shownAsks[shown.id] = shown }
            dismissedAskIDs[projectID]?.formIntersection(snapshot.open.asks.map(\.id))
            // A row it cannot read is left out of the stack and named here.
            loadErrors[projectID] = snapshot.open.problem
            onLoaded?(projectID)
            // A list on screen — or behind the ask opened from it, which the
            // back row returns to — follows every change the fingerprint saw (#1713).
            if let key = drawerClosedLists[projectID] ?? closedListOrigins[projectID] {
                await loadClosed(projectID: key.projectID, sessionID: key.sessionID, automations: key.automations)
            }
        } catch {
            // The last list stays beside the error.
            loadErrors[projectID] = "Could not load the asks: \(error.localizedDescription)"
        }
    }

    /// The ask an `ask #N` in a session's terminal names (board #500), any
    /// status, only when it is one of `projectID`'s: from the open list,
    /// else read. nil — no link — for a number of another workbench or one
    /// that names no ask, or an ask hidden in the spec review author loop
    /// (the reviewer's findings line names it); a failed read throws.
    /// Writes no state.
    func linkedAsk(askID: Int64, projectID: Int64) async throws -> OwnerAsk? {
        if let ask = openAsks[projectID]?.first(where: { $0.id == askID }) { return ask }
        return try await storedAsk(askID: askID, projectID: projectID)
    }

    /// `linkedAsk` as the database has it now, never from the open list, which
    /// may be behind: what a press on the Stream Deck is checked against.
    func storedAsk(askID: Int64, projectID: Int64) async throws -> OwnerAsk? {
        try await dbPool.read { try OwnerAskQueries.visibleAsk($0, id: askID, projectID: projectID) }
    }

    /// "⚙ <automation> · run #N" for an ask an automation run filed, as the
    /// stack names it in place of a session; nil for an agent's ask.
    func automationLabel(_ ask: OwnerAsk) -> String? {
        guard let runID = ask.automationRunID else { return nil }
        return automationLabels[ask.projectID]?[ask.id] ?? "⚙ Automation · run #\(runID)"
    }

    /// The ask a stack row, a closed list or a notice names: from the open
    /// list, else read (a closed one is kept for the drawer, an open one not
    /// listed yet reloads the list). nil, with the reason in `loadErrors`,
    /// when it is gone, hidden in the spec review author loop, or the read
    /// failed.
    func lookUp(askID: Int64, projectID: Int64) async -> OwnerAsk? {
        if let ask = openAsks[projectID]?.first(where: { $0.id == askID }) { return ask }
        let found: OwnerAsk?
        do {
            found = try await dbPool.read { try OwnerAskQueries.visibleAsk($0, id: askID, projectID: projectID) }
        } catch {
            loadErrors[projectID] = "Could not load the ask: \(error.localizedDescription)"
            return nil
        }
        guard let found else {
            loadErrors[projectID] = "That ask no longer exists."
            return nil
        }
        guard found.isOpen else {
            shownAsks[found.id] = found
            return found
        }
        await load(projectID: projectID)
        return openAsks[projectID]?.first { $0.id == askID } ?? found
    }

    /// Open asks last read bound to a session and now session-less: their
    /// session was deleted (ON DELETE SET NULL). Kept while they stay open.
    private func noteDeletedSessions(projectID: Int64, reread asks: [OwnerAsk]) {
        let wasBound = Set((openAsks[projectID] ?? []).filter { $0.sessionID != nil }.map(\.id))
        let open = Set(asks.map(\.id))
        let unbound = asks.filter { $0.sessionID == nil && wasBound.contains($0.id) }.map(\.id)
        let kept = (sessionDeletedAskIDs[projectID] ?? []).intersection(open).union(unbound)
        sessionDeletedAskIDs[projectID] = kept.isEmpty ? nil : kept
    }

    /// The document snapshot of ask `askID` of the workbench, any status
    /// (a review re-round's previous round, for its diff); nil when the ask
    /// is gone.
    func snapshot(askID: Int64, projectID: Int64) async throws -> String? {
        try await dbPool.read { try OwnerAskQueries.ask($0, id: askID, projectID: projectID)?.docSnapshot }
    }

    /// A session's (nil: outside the app; with `automations`, the automation
    /// runs') answered, delivered and withdrawn asks, newest first, for its
    /// "N closed" list.
    func loadClosed(projectID: Int64, sessionID: Int64?, automations: Bool = false) async {
        let key = ClosedListKey(projectID: projectID, sessionID: sessionID, automations: automations)
        let generation = beginClosedRead(key)
        do {
            // The counts come with the list, so "N closed" matches what it opens.
            let read = try await dbPool.read { db in
                let asks = try OwnerAskQueries.closedAsks(db, projectID: projectID, sessionID: sessionID,
                                                          automations: automations)
                return ClosedRead(
                    asks: asks,
                    replaced: try OwnerAskQueries.replacements(db, projectID: projectID),
                    counts: try OwnerAskQueries.closedCounts(db, projectID: projectID),
                    automationCount: try OwnerAskQueries.closedAutomationCount(db, projectID: projectID),
                    labels: try AutomationQueries.askLabels(
                        db, askIDs: asks.asks.filter { $0.automationRunID != nil }.map(\.id)))
            }
            finishClosedRead(key, generation: generation, result: .success(read))
        } catch {
            finishClosedRead(key, generation: generation, result: .failure(error))
        }
    }

    /// One read of a closed list, all in one database snapshot.
    struct ClosedRead {
        let asks: OwnerAskRows
        let replaced: [Int64: Int64]
        let counts: [Int64?: Int]
        let automationCount: Int
        let labels: [Int64: String]
    }

    /// Starts a read of `key`'s list: the spinner, and the number only its
    /// result may apply under.
    func beginClosedRead(_ key: ClosedListKey) -> Int {
        let generation = (closedGenerations[key] ?? 0) + 1
        closedGenerations[key] = generation
        closedLoading.insert(key)
        return generation
    }

    /// Applies a read of `key`'s list unless a newer one started since. A
    /// failure keeps the list last read, if any, under a refresh error.
    func finishClosedRead(_ key: ClosedListKey, generation: Int, result: Result<ClosedRead, Error>, now: Date = Date()) {
        guard closedGenerations[key] == generation else { return }
        closedLoading.remove(key)
        switch result {
        case let .success(read):
            let projectID = key.projectID
            closedLists[key] = read.asks.asks
            replacements[projectID] = read.replaced
            closedCounts[projectID] = read.counts
            closedAutomationCounts[projectID] = read.automationCount
            automationLabels[projectID, default: [:]].merge(read.labels) { $1 }
            closedUnreadable[key] = read.asks.problem
            closedErrors[key] = nil
            closedReadAt[key] = now
        case let .failure(error):
            let reason = error.localizedDescription
            if closedLists[key] != nil, let readAt = closedReadAt[key] {
                closedErrors[key] = ClosedAskListCopy.refreshFailed(reason, readAt: Self.clockTime(readAt))
            } else {
                closedErrors[key] = ClosedAskListCopy.loadFailed(reason)
            }
        }
    }

    /// "14:32", in the Mac's time zone.
    nonisolated static func clockTime(_ date: Date) -> String {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.dateFormat = "HH:mm"
        return formatter.string(from: date)
    }

    /// Reloads a workbench's asks when anything about them changed since the
    /// last read — a workbench never read counts as changed. Returns whether
    /// it reloaded.
    @discardableResult
    func refreshIfChanged(projectID: Int64) async -> Bool {
        let current: String
        do {
            current = try await readFingerprint(projectID)
        } catch {
            loadErrors[projectID] = "Could not load the asks: \(error.localizedDescription)"
            return false
        }
        guard current != fingerprints[projectID] else { return false }
        await load(projectID: projectID)
        return true
    }

    /// The 5 s poll and app activation, for the whole app run (AppState).
    func start() {
        guard pollTask == nil else { return }
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                await self?.pollSleep(Self.pollInterval)
                guard !Task.isCancelled, let self else { return }
                await self.pollTick()
            }
        }
        activationObserver = notificationCenter.addObserver(
            forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated {
                guard let self, let id = self.watchedProjectID() else { return }
                Task { await self.refreshIfChanged(projectID: id) }
            }
        }
    }

    func stop() {
        pollTask?.cancel()
        pollTask = nil
        if let activationObserver { notificationCenter.removeObserver(activationObserver) }
        activationObserver = nil
    }

    /// One poll tick: the watched workbench, only while the tab is on screen.
    func pollTick() async {
        guard isTabOnScreen(), let id = watchedProjectID() else { return }
        await refreshIfChanged(projectID: id)
    }

    /// Counts plus the latest stamps of a workbench's asks. Go files and
    /// withdraws asks and marks them delivered in place: the open count, the
    /// max id or a stamp moves with every such write. A session delete sets
    /// its asks' `session_id` NULL and moves none of those: the session-less
    /// count does (board #542; nothing ever binds an ask later).
    nonisolated private static func fingerprint(_ db: Database, projectID: Int64) throws -> String {
        guard let row = try Row.fetchOne(
            db,
            sql: """
                SELECT COUNT(*), MAX(id), SUM(CASE WHEN status = 'open' THEN 1 ELSE 0 END),
                       MAX(answered_at), MAX(delivered_at), SUM(CASE WHEN session_id IS NULL THEN 1 ELSE 0 END)
                FROM owner_asks WHERE project_id = ? AND \(OwnerAskQueries.notInSpecLoop("owner_asks"))
                """,
            arguments: [projectID]
        ) else { return "" }
        let count: Int = row[0]
        let maxID: Int64? = row[1]
        let open: Int? = row[2]
        let answered: String? = row[3]
        let delivered: String? = row[4]
        let unbound: Int? = row[5]
        // The bench's folders and its home (#2003): a review's `<folder>/<rel>`
        // label follows a folder put on or taken off the bench.
        let folders = try String.fetchOne(db, sql: """
            SELECT COALESCE((SELECT group_concat(id || ':' || name || ':' || (removed_at IS NULL), ',')
                             FROM (SELECT id, name, removed_at FROM workbench_folders WHERE workbench_id = ? ORDER BY id)), '')
                   || '|' || COALESCE((SELECT folder_path FROM projects WHERE id = ?), '')
            """, arguments: [projectID, projectID]) ?? ""
        return "\(count)|\(maxID ?? 0)|\(open ?? 0)|\(answered ?? "")|\(delivered ?? "")|\(unbound ?? 0)|\(folders)"
    }

    // MARK: - Keyboard (board #412)

    struct StackKeyboardRequest: Equatable {
        let projectID: Int64
        let at: Date
    }

    /// How long a stack request waits for its section: one never shown
    /// must not move the keyboard on a later visit.
    static let stackKeyboardWindow: TimeInterval = 2

    func requestStackKeyboard(projectID: Int64, now: Date = Date()) {
        stackKeyboardRequest = StackKeyboardRequest(projectID: projectID, at: now)
    }

    /// Whether `projectID`'s section gives its oldest card the keyboard
    /// now: once per request, only its own workbench's, and only while
    /// fresh. Another workbench's request stays for its own section.
    func takeStackKeyboardRequest(projectID: Int64, now: Date = Date()) -> Bool {
        guard let request = stackKeyboardRequest, request.projectID == projectID else { return false }
        stackKeyboardRequest = nil
        return now.timeIntervalSince(request.at) < Self.stackKeyboardWindow
    }

    /// `projectID`'s keyboard loan, made on first use.
    func keyboardLoan(projectID: Int64) -> OwnerAskKeyboardLoan {
        if let loan = keyboardLoans[projectID] { return loan }
        let loan = OwnerAskKeyboardLoan()
        keyboardLoans[projectID] = loan
        return loan
    }

    func setDrawerKeysActive(_ active: Bool, projectID: Int64) {
        if active { drawerKeysActive.insert(projectID) } else { drawerKeysActive.remove(projectID) }
    }

    // MARK: - Drawer

    func openDrawer(askID: Int64, projectID: Int64) {
        leaveClosedList(projectID: projectID)
        drawerAskIDs[projectID] = askID
    }

    /// Opens the drawer on `ask`; a closed one shows read-only.
    func openDrawer(_ ask: OwnerAsk) {
        if !ask.isOpen { shownAsks[ask.id] = ask }
        leaveClosedList(projectID: ask.projectID)
        drawerAskIDs[ask.projectID] = ask.id
    }

    /// "Later" and the drawer's close: the drafts stay, the text in the
    /// comment composers of the workbench's asks goes.
    func closeDrawer(projectID: Int64) {
        putDrawerAway(projectID: projectID)
        dropComposerTexts(projectID: projectID)
    }

    /// The owner's close and a delivered answer. The drawer's session's open
    /// asks count as seen — none of them opens the drawer by itself again
    /// (board #364).
    func putDrawerAway(projectID: Int64) {
        dismissShownOpenAsk(projectID: projectID)
        hideDrawer(projectID: projectID)
    }

    private func dropComposerTexts(projectID: Int64) {
        composerTexts = composerTexts.filter { $0.value.projectID != projectID }
    }

    /// The owner moved off the drawer's open ask (closed it, or put a
    /// closed list in its place): its session's open asks count as seen.
    /// A closed ask looked at from a closed list dismisses nothing.
    private func dismissShownOpenAsk(projectID: Int64) {
        if let shown = drawerAsk(projectID: projectID), shown.isOpen, let session = shown.sessionID {
            let seen = (openAsks[projectID] ?? []).filter { $0.sessionID == session }.map(\.id)
            dismissedAskIDs[projectID, default: []].formUnion(seen)
        }
    }

    /// The drawer's session left the screen: the drawer goes, and opens
    /// again by itself when the session comes back with an ask not closed.
    func hideDrawer(projectID: Int64) {
        if let id = drawerAskIDs[projectID] { shownAsks[id] = nil }
        drawerAskIDs[projectID] = nil
        leaveClosedList(projectID: projectID)
        drawerKeysActive.remove(projectID)
        drawerExpanded = false
        for (askID, project) in explainProjects where project == projectID { closeExplain(askID) }
    }

    // MARK: - Not clear? (specs 2026-11-24, 2026-11-27)

    func isExplaining(_ askID: Int64) -> Bool {
        explainOpen[askID] != nil
    }

    /// The item whose chat the ask's drawer shows; nil: the question.
    func explainItem(_ askID: Int64) -> AskExplainItem? {
        explainOpen[askID]
    }

    /// Shows the chat of `item` of `ask`: reads its workbench, finds or
    /// creates its conversation, then starts the item's hidden first turn
    /// when the chat's history was read and holds nothing, no turn is busy
    /// and no other open of this item is under way. A chat whose last reply
    /// ended partial or in a retryable error offers Retry instead (never a
    /// second hidden turn on its own), unless the owner stopped it. Nothing
    /// without a CLI, or for an item the ask does not have (out of range, or
    /// a kind the entry does not show on). A failure lands in
    /// `explainErrors`; a gone workbench's also in `explainFinal` (no Retry).
    ///
    /// An open asked while one of the same item runs (Back, then reopen
    /// before `chat.new` answered) adds nothing of its own: the running one
    /// reads the surface again for it — `chat.new` finds the same
    /// conversation — so there is one conversation, one engine and one
    /// hidden turn, carrying the latest read. An open whose item is no longer
    /// the drawer's (Back, or Back and another item) writes nothing.
    func openExplain(_ ask: OwnerAsk, item: AskExplainItem) async {
        guard chats != nil, AskExplainCard.make(ask: ask, item: item) != nil else { return }
        let subject = AskExplainSubject(askID: ask.id, item: item)
        // Another item shown without Back: it is left as Back leaves it.
        if let shown = explainOpen[ask.id], shown != item {
            forgetExplain(AskExplainSubject(askID: ask.id, item: shown))
        }
        explainOpen[ask.id] = item
        explainProjects[ask.id] = ask.projectID
        explainErrors[subject] = nil
        explainFinal.remove(subject)
        guard explainStarting.insert(subject).inserted else {
            explainReopened[subject] = ask
            return
        }
        defer {
            explainStarting.remove(subject)
            explainReopened[subject] = nil
        }
        var current = ask
        var spec: ChatSurfaceSpec?
        while spec == nil {
            do {
                spec = try await explainSpec(current, item: item)
            } catch {
                if let again = explainReopened.removeValue(forKey: subject), explainOpen[ask.id] == item {
                    current = again
                    continue
                }
                NSLog("OwnerAsksViewModel: opening the explain chat of ask %lld %@: %@",
                      ask.id, item.token, error.localizedDescription)
                // Back pressed meanwhile: closing already forgot this item.
                guard explainOpen[ask.id] == item else { return }
                explainErrors[subject] = error.localizedDescription
                // A gone workbench took its chat along: never served or made
                // again, and a Retry would fail the same way.
                if error is ExplainWorkbenchGone {
                    explainSpecs[subject] = nil
                    explainFinal.insert(subject)
                }
                return
            }
            // Back and a reopen meanwhile: read again for that open.
            if let again = explainReopened.removeValue(forKey: subject), explainOpen[ask.id] == item {
                current = again
                spec = nil
            }
        }
        // Back pressed (or another item opened) while the conversation was
        // found: the result is dropped, no engine is made and no turn starts.
        guard explainOpen[ask.id] == item, let spec else { return }
        explainSpecs[subject] = spec
        guard let engine = ensureExplainEngine(current, item: item) else { return }
        if !engine.startFirstTurnIfEmpty(hidden: AskExplainPrompt.firstTurn(item)) {
            // The history may have been read only now (its first read failed).
            offerExplainRetry(engine, item: item)
        }
    }

    /// Whether a failed open's line offers Retry: not when the workbench is
    /// gone (Retry would fail the same way).
    func explainOffersRetry(_ subject: AskExplainSubject) -> Bool {
        !explainFinal.contains(subject)
    }

    /// Back to the question: the chat (and a running turn) stays in `chats`
    /// by its key (D5); the shown item's surface, error and rebuild count
    /// are forgotten — the next open reads them again.
    func closeExplain(_ askID: Int64) {
        explainProjects[askID] = nil
        guard let item = explainOpen.removeValue(forKey: askID) else { return }
        forgetExplain(AskExplainSubject(askID: askID, item: item))
    }

    private func forgetExplain(_ subject: AskExplainSubject) {
        explainSpecs[subject] = nil
        explainErrors[subject] = nil
        explainFinal.remove(subject)
        explainBuilds[subject] = nil
    }

    /// The item's explain chat as the center holds it; nil until its
    /// conversation is known, without a CLI, or after the center let an idle
    /// one go (`ensureExplainEngine` makes it again). Only reads: safe in a
    /// view's body.
    func explainEngine(for ask: OwnerAsk, item: AskExplainItem) -> EmbeddedChatEngine? {
        let subject = AskExplainSubject(askID: ask.id, item: item)
        _ = explainBuilds[subject]  // a rebuild shows
        guard let chats, let spec = explainSpecs[subject] else { return nil }
        return chats.loaded(spec.key)
    }

    /// The item's explain chat, made again from its surface when the center
    /// let it go while idle (its history reloads): a stored partial or failed
    /// reply offers Retry, as on open, unless the owner stopped it; nothing
    /// is sent. An engine still held under the ask's old workbench (a merge
    /// re-keyed the chat, a turn may still run) is moved to the new key, so
    /// the chat never has two engines. nil until `openExplain` found the
    /// conversation. The chat view calls it from `.task`, never from its body.
    @discardableResult
    func ensureExplainEngine(_ ask: OwnerAsk, item: AskExplainItem) -> EmbeddedChatEngine? {
        let subject = AskExplainSubject(askID: ask.id, item: item)
        guard let chats, let spec = explainSpecs[subject] else { return nil }
        if chats.loaded(spec.key) == nil, chats.adopt(spec) != nil {
            explainBuilds[subject, default: 0] += 1
        }
        let kept = chats.loaded(spec.key) != nil
        // A kept engine takes the surface read on this open (its prompt
        // follows the ask's target as it is now); its history stays.
        let engine = chats.engine(for: spec)
        engine.onOwnerStop = { [weak self] turnID in self?.recordExplainStop(turnID) }
        if kept { return engine }
        offerExplainRetry(engine, item: item)
        explainBuilds[subject, default: 0] += 1
        return engine
    }

    /// The stored reply's Retry (`offerRetryOfStoredReply`), re-sending the
    /// item's own first turn, except for a reply the owner stopped: Stop and
    /// quit store the same `partial` row, so the stop is remembered here
    /// (D12, ask #1849).
    private func offerExplainRetry(_ engine: EmbeddedChatEngine, item: AskExplainItem) {
        if let last = engine.messages.last, stoppedExplainTurns.contains(last.message.turnID) { return }
        engine.offerRetryOfStoredReply(hiddenPrompt: AskExplainPrompt.firstTurn(item))
    }

    /// The explain turns the owner stopped, by turn id, newest last, kept
    /// across launches (only this surface reads them); the oldest go past
    /// `stoppedExplainRepliesLimit`. A turn id is a random UUID the engine
    /// gave the turn and wrote into its reply row (`turn_id`), so a marker
    /// never matches a reply of another item's chat, of another workspace's
    /// database sharing these preferences, nor of a database recreated since
    /// (row ids restart, turn ids do not).
    private var stoppedExplainTurns: [String] {
        defaults.stringArray(forKey: Self.stoppedExplainRepliesKey) ?? []
    }

    private func recordExplainStop(_ turnID: String) {
        var ids = stoppedExplainTurns.filter { $0 != turnID }
        ids.append(turnID)
        defaults.set(Array(ids.suffix(Self.stoppedExplainRepliesLimit)), forKey: Self.stoppedExplainRepliesKey)
    }

    static let stoppedExplainRepliesKey = "askExplain.stoppedTurnIDs"
    static let stoppedExplainRepliesLimit = 200

    /// The item's surface: its workbench (gone: no conversation is made),
    /// the conversation, the ask's folder (`AskExplainSurface.readFolder`)
    /// and the ask's target. On the ask's only item the same read looks for
    /// a 0.29.5 whole-ask chat first (spec D4): found, it is the item's chat
    /// under its own key and no `chat.new` is sent. A workbench deleted
    /// between the read and `chat.new` is refused there (Go checks it in the
    /// creating transaction), and the refusal reads as a gone workbench.
    private func explainSpec(_ ask: OwnerAsk, item: AskExplainItem) async throws -> ChatSurfaceSpec {
        let hidden = hiddenSessions()
        let looksForLegacy = AskExplainItem.isOnlyItem(item, of: ask)
        let (folder, target, legacy) = try await dbPool.read { db -> (String?, Target?, Int64?) in
            guard let workbench = try WorkbenchQueries.fetch(db, id: ask.projectID) else { return (nil, nil, nil) }
            let folder = try AskExplainSurface.readFolder(db, ask: ask, homeFolder: workbench.folderPath,
                                                          hiddenSessions: hidden)
            let target = try ask.targetID.flatMap { try TargetQueries.fetchByID(db, id: Int($0)) }
            let legacy = looksForLegacy ? try AskExplainSurface.legacyConversationID(db, ask: ask) : nil
            return (folder, target, legacy)
        }
        guard let folder else { throw ExplainWorkbenchGone() }
        let contextID: String
        let conversationID: Int64
        if let legacy {
            contextID = AskExplainKey.legacyContextID(workbenchID: ask.projectID, askID: ask.id)
            conversationID = legacy
        } else {
            contextID = AskExplainKey.contextID(workbenchID: ask.projectID, askID: ask.id, item: item)
            conversationID = try await newExplainConversation(ask, item: item)
        }
        return AskExplainSurface.spec(ask: ask, item: item, contextID: contextID, conversationID: conversationID,
                                      folder: folder, target: target.map { (title: $0.text, intent: $0.intent) },
                                      configProvider: explainConfigProvider, catalog: explainCatalog)
    }

    /// The item's conversation through `chat.new`; a refusal because the
    /// workbench went meanwhile reads as a gone workbench. A failed re-read
    /// keeps the original error (logged; Retry stays).
    private func newExplainConversation(_ ask: OwnerAsk, item: AskExplainItem) async throws -> Int64 {
        do {
            return try await AskExplainSurface.conversationID(ask: ask, item: item, dbPool: dbPool, writes: chatWrites)
        } catch {
            do {
                if try await dbPool.read({ try WorkbenchQueries.fetch($0, id: ask.projectID) == nil }) {
                    throw ExplainWorkbenchGone()
                }
            } catch let gone as ExplainWorkbenchGone {
                throw gone
            } catch {
                NSLog("OwnerAsksViewModel: re-reading workbench %lld after a failed chat.new: %@",
                      ask.projectID, error.localizedDescription)
            }
            throw error
        }
    }

    private struct ExplainWorkbenchGone: LocalizedError {
        var errorDescription: String? { "This workbench no longer exists." }
    }

    /// The ask the workbench's drawer shows: open, or as last read once
    /// it closed (answered, withdrawn meanwhile).
    func drawerAsk(projectID: Int64) -> OwnerAsk? {
        guard let id = drawerAskIDs[projectID] else { return nil }
        return openAsks[projectID]?.first { $0.id == id } ?? shownAsks[id]
    }

    /// A session pane measured itself (false also when it leaves the screen).
    func setRoomBeside(_ fits: Bool, sessionID: Int64) {
        if fits { roomySessions.insert(sessionID) } else { roomySessions.remove(sessionID) }
    }

    func setDrawerWidth(_ width: Double) {
        drawerWidth = Self.clampDrawerWidth(width)
        defaults.set(drawerWidth, forKey: Self.drawerWidthKey)
    }

    static func clampDrawerWidth(_ width: Double) -> Double {
        min(max(width, drawerWidthRange.lowerBound), drawerWidthRange.upperBound)
    }

    /// An answer notice's text, naming the agent of the session the answer
    /// went to (board #399), else the card's. A line the owner must send by
    /// hand needs the terminal: it says what to take back first when
    /// Watchman has that session.
    func noticeText(_ notice: AnswerNotice, ask: OwnerAsk) -> String {
        if ask.automationRunID != nil, notice == .delivered(.noSession) { return Self.automationAnswerNote }
        let sessionID = answeredSessions[ask.id] ?? ask.sessionID
        let lost = sessionID.map(lineDelivery.eventsLost) == true
        let open = sessionID.map(lineDelivery.toolCallOpen) == true
        let text = notice == .delivered(.typed) && (lost || open)
            ? Self.answerTypedNote(besideText: false, eventsLost: lost, toolOpen: open)
            : notice.text(agent: sessionID.flatMap { terminalCenter?.agent(of: $0) })
        guard notice == .delivered(.typed) || notice == .delivered(.copied),
              let state = sessionID.flatMap(heldState) else { return text }
        return WatchmanArmingCopy.takeBackFirst(state, note: text)
    }

    func dismissNotice(askID: Int64) {
        answerNotices[askID] = nil
        answeredSessions[askID] = nil
        quickAnswered[askID] = nil
    }

    // MARK: - Unsaved comment text

    /// One comment field's report (`View.reportsUnsavedComment`): it holds
    /// text for `askID` that nobody saved, or no longer does. A field is on
    /// one ask at a time, so its last report replaces the one before.
    func reportUnsavedComment(askID: Int64, field: UUID, holdsText: Bool) {
        unsavedComments[field] = holdsText ? askID : nil
    }

    /// A review screen whose discussions may hold unsent text
    /// (from its `load`, or `SpecReviewModel.setThreadDraft`). Held weakly: once the drawer lets the screen's model
    /// go, its texts count no more; `SpecReviewThreadCenter` keeps them for
    /// the next screen.
    func trackDiscussionDrafts(of model: SpecReviewModel) {
        discussionModels.add(model)
    }

    func composerText(askID: Int64) -> String { composerTexts[askID]?.text ?? "" }

    func setComposerText(_ ask: OwnerAsk, _ text: String) {
        guard composerText(askID: ask.id) != text else { return }
        composerTexts[ask.id] = text.isEmpty ? nil : (ask.projectID, text)
    }

    /// The ask's review screen holds text the owner typed and did not save
    /// or send: in a comment field, in a comment whose write runs or failed,
    /// or in a discussion, hidden or on another page too.
    func hasUnsavedComment(askID: Int64) -> Bool {
        holdsCommentText(askID: askID) || unsentDiscussion(askID: askID) != nil
    }

    private func holdsCommentText(askID: Int64) -> Bool {
        unsavedComments.values.contains(askID) || markWrites.holdsComment(askID: askID)
            || holdsComposerText(askID: askID)
    }

    /// The composer of the ask's document holds words, in view or not: the review screen has no such field.
    func holdsComposerText(askID: Int64) -> Bool {
        !composerText(askID: askID).trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// The title of the discussion that holds such text (of several, the one
    /// whose item key sorts first), so the owner can find a hidden one. Nil
    /// while a comment field holds text too: a discussion is then not the
    /// one place to look.
    func unsentDiscussionTitle(askID: Int64) -> String? {
        guard !holdsCommentText(askID: askID), let found = unsentDiscussion(askID: askID) else { return nil }
        return found.model.threadTitle(found.key)
    }

    /// Why a press on the owner's Stream Deck did not approve `askID`, above
    /// the drawer's buttons; the next answer that saves clears it.
    func reportDeckRefusal(askID: Int64, _ sentence: String) {
        answerErrors[askID] = sentence
    }

    /// Counts the words in a discussion's field, those that came back to its
    /// chat while it was hidden, a message that waits for a slot, and those
    /// behind its reply, also in a discussion this screen has not opened
    /// since an earlier one closed. An item the result no longer has counts nothing: no field shows its words.
    private func unsentDiscussion(askID: Int64) -> (model: SpecReviewModel, key: String)? {
        discussionModels.allObjects
            .filter { $0.ask.id == askID }
            .flatMap { model in
                let drafts = model.threadDrafts
                let chats = model.loadedThreadChats
                // The states: a discussion opened later is looked at again.
                let keys = Set(drafts.keys).union(model.threadStates.keys).union(chats.keys)
                let unsent = keys.filter { key in
                    guard !model.isOrphanedItem(key) else { return false }
                    let chat = chats[key]
                    let queued = chat?.isQueued == true ? chat?.queuedText : nil
                    return chat?.waiting.isEmpty == false || [drafts[key], chat?.draft, queued].contains {
                        $0?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty == false
                    }
                }
                return unsent.map { (model: model, key: $0) }
            }
            .min { $0.key < $1.key }
    }

    // MARK: - Answering

    /// An answer is being written for askID: its draft takes no edits.
    func isAnswering(_ askID: Int64) -> Bool {
        answering.contains(askID)
    }

    /// Every draft edit of the views. Refused while the ask's answer is
    /// being written: the write took the draft as it was, and its success
    /// discards it, so a later edit would be lost.
    @discardableResult
    func editDraft(_ askID: Int64, _ change: (inout OwnerAskDraft) -> Void) -> Bool {
        guard !isAnswering(askID) else { return false }
        drafts.update(askID, change)
        return true
    }

    /// One of the drawer's answer buttons pressed — clicked, or by its key
    /// (`pressKey`): `answer` with its verdict, only while the button is
    /// enabled (`OwnerAskPresentation.canAnswer`), so a disabled one
    /// changes nothing, not even the draft's verdict. A review's buttons
    /// pass their verdict, written into the draft here first, none
    /// included: Send answer (board #1260) clears one an earlier Request
    /// changes press left. Unstructured: a view-bound task cancelled by navigation would
    /// surface as a failed answer. Returns the answer's task, nil when the
    /// button is off.
    @discardableResult
    func press(_ action: OwnerAskPresentation.AnswerAction, on ask: OwnerAsk) -> Task<Void, Never>? {
        let draft = drafts.askDraft(for: ask.id)
        guard OwnerAskPresentation.canAnswer(ask, draft: draft, with: action, answering: isAnswering(ask.id)) else { return nil }
        if ask.kind == .review { editDraft(ask.id) { $0 = OwnerAskPresentation.draft($0, for: ask, with: action) } }
        return Task { await answer(ask, verdict: action.verdict) }
    }

    /// Dismiss (board #223): `ask` closes unanswered — an
    /// dismissal down the one answer path, so its line reaches the session
    /// and the agent goes on without it. The draft's note goes with it;
    /// its picks and marks do not. Nil while an answer to it runs or once
    /// it is closed.
    @discardableResult
    func dismiss(_ ask: OwnerAsk) -> Task<Void, Never>? {
        guard ask.isOpen, !isAnswering(ask.id) else { return nil }
        let note = drafts.askDraft(for: ask.id).note
        return Task { await answer(ask, with: OwnerAskAnswer(note: note, dismissed: true)) }
    }

    /// ⌘↩ (`shift`: ⌘⇧↩) in an ask's drawer (owner ask #90): presses the
    /// button the key names (`OwnerAskPresentation.keyAction`) as a click
    /// would; nil when it names none or that button is off.
    @discardableResult
    func pressKey(on ask: OwnerAsk, shift: Bool) -> Task<Void, Never>? {
        guard let action = OwnerAskPresentation.keyAction(for: ask, shift: shift)
        else { return nil }
        return press(action, on: ask)
    }

    /// Answers `ask` from its draft (spec 2026-10-03 Part 5, PROJ-12 as
    /// amended 2026-10-04): one guarded write, and only then the
    /// `OwnerAskPrompt` line to the ask's session (`SessionLineDelivery`) — pasted and
    /// submitted, or held while that session waits on a permission prompt.
    /// An ask without a session, or one not running, gets nothing typed: the
    /// brief delivers it. An ask the agent withdrew meanwhile writes nothing
    /// and keeps the draft. Returns the delivery, nil when nothing was written
    /// (an incomplete draft, an answer already running, a failure).
    /// A non-nil `verdict` is set on the draft first: `press` has already
    /// written a button's (nil included), but a caller that answers a
    /// review directly, with no button (the spec review loop's tests),
    /// passes its verdict here; nil keeps the draft's.
    @discardableResult
    func answer(_ ask: OwnerAsk, verdict: OwnerAskAnswer.Verdict? = nil) async -> Delivery? {
        if let verdict { editDraft(ask.id) { $0.verdict = verdict } }
        let draft = drafts.askDraft(for: ask.id)
        guard !isAnswering(ask.id), draft.isAnswerable(for: ask) else { return nil }
        return await answer(ask, with: draft.answer(for: ask)).delivery
    }

    /// Writes `answer` to `ask` and delivers its line — the one path of the
    /// drawer's answer, a Quick ask's tap or Reply (spec 2026-10-10 Part
    /// 9.1) and the phone's answer (mobile POC spec §6.2), PROJ-12: the
    /// answer as it would be stored (`OwnerAskAnswer.normalized`; a draft's
    /// comes back unchanged), the guarded write, then `SessionLineDelivery`
    /// into the session the row names at the write (not the card's).
    /// Nothing is written while an answer to it is running (`busy`), for an
    /// answer Go's reader would refuse (`invalid`, the reason in
    /// `answerErrors`), for a review with a comment that could not be stored
    /// (`invalid` too), for an ask no longer open (`notOpen`: the
    /// `withdrawn` notice, the list reloaded) or when the write fails
    /// (`failed`). A success discards the ask's draft; otherwise it is kept.
    /// An automation's ask (spec §13.3) is never delivered to a session —
    /// its run reads the answer once the daemon is woken (`wakeAutomations`).
    /// A review ask's answer (not a dismissal) gets its spec review's
    /// comment marks, read from the database now (`specReviewAnswer`), so
    /// every path sends them once, whatever screen was loaded.
    @discardableResult
    func answer(_ ask: OwnerAsk, with given: OwnerAskAnswer) async -> AnswerResult {
        guard !isAnswering(ask.id) else { return .busy }
        let (askID, projectID) = (ask.id, ask.projectID)
        answering.insert(askID)
        defer { answering.remove(askID) }
        let began = markWrites.activity(askID: askID)
        var answer: OwnerAskAnswer
        var read: Int
        do {
            repeat {
                if let problem = await unstoredMarks(ask, given, since: began) {
                    answerErrors[askID] = problem
                    return .invalid(problem)
                }
                read = markWrites.activity(askID: askID)
                answer = try await specReviewAnswer(ask, given).normalized(for: ask)
            } while sendsMarks(ask, given) && markWrites.activity(askID: askID) != read // One began after the wait.
        } catch {
            let reason = "Could not read the spec review's comments: \(error.localizedDescription)"
            answerErrors[askID] = reason
            return .failed(reason)
        }
        if let problem = answer.problem(kind: ask.kind, docType: ask.docType, payload: ask.payload) {
            answerErrors[askID] = "This answer cannot be sent: \(problem.message)"
            return .invalid(problem.message)
        }
        // The session the row names at the write, not the card's: a stall
        // restart may have carried the ask to its replacement meanwhile.
        let sessionAtWrite: Int64?
        do {
            sessionAtWrite = try await dbPool.write { [answer] db in
                try OwnerAskQueries.answer(db, askID: askID, projectID: projectID, with: answer)
            }
        } catch AskAnswerError.notOpen {
            answerNotices[askID] = .withdrawn
            await load(projectID: projectID)
            return .notOpen
        } catch {
            let reason = "Could not save the answer: \(error.localizedDescription)"
            answerErrors[askID] = reason
            return .failed(reason)
        }
        answerErrors[askID] = nil
        drafts.discard(askID)
        markWrites.discard(askID: askID)
        composerTexts[askID] = nil
        let line = OwnerAskPrompt.line(id: askID, kind: ask.kind, answer: answer)
        var delivery = Delivery.noSession
        // Never typed, held or queued for an automation's ask, whatever
        // session it names (Go files it with none).
        if let sessionID = sessionAtWrite, ask.automationRunID == nil {
            delivery = await lineDelivery.deliverLine(line, key: .ask(askID), sessionID: sessionID) { [weak self] event in
                self?.heldAnswerTried(event, ask: ask, sessionID: sessionID)
            }
        }
        answerNotices[askID] = answerNotice(delivery, askID: askID)
        if delivery == .unknown { quickAnswered[askID] = ask }
        answeredSessions[askID] = sessionAtWrite
        if delivery != .noSession, let sessionID = sessionAtWrite {
            showHint(delivery, askID: askID, sessionID: sessionID)
            if drawerAskIDs[projectID] == askID { putDrawerAway(projectID: projectID) }
            onDelivered?(projectID, sessionID, delivery)
        }
        await load(projectID: projectID)
        await onAnswered?()
        if ask.automationRunID != nil { await wakeAutomationRun(askID: askID) }
        return .delivered(delivery)
    }

    /// Why an answer stops at a comment whose write failed.
    static let commentNotSavedMessage = "A comment could not be saved, so nothing was sent. Save it again or cancel it."
    /// The same for a mark without the owner's words, which nothing keeps.
    static let markNotSavedMessage = "A mark could not be saved, so nothing was sent. Check your marks and try again."

    static func isNotSavedMessage(_ message: String) -> Bool { [commentNotSavedMessage, markNotSavedMessage].contains(message) }

    /// The answer carries the ask's review marks (`specReviewAnswer`).
    private func sendsMarks(_ ask: OwnerAsk, _ answer: OwnerAskAnswer) -> Bool {
        ask.kind == .review && !answer.dismissed
    }

    /// Waits for the ask's mark writes under way. Why the answer cannot go: one of them failed since the answer
    /// `began`, or a comment is kept from a failed one. Nil: every mark is stored.
    private func unstoredMarks(_ ask: OwnerAsk, _ answer: OwnerAskAnswer, since began: Int) async -> String? {
        guard sendsMarks(ask, answer) else { return nil }
        let stored = await markWrites.finishWriting(askID: ask.id, since: began)
        if !markWrites.failedKeys(askID: ask.id).isEmpty { return Self.commentNotSavedMessage }
        return stored ? nil : Self.markNotSavedMessage
    }

    /// `answer` with the comments of the ask's spec review marks
    /// (`SpecReviewAnswer`, F5): `spec_review_marks` and the reviewer's
    /// result and the findings added from a Discuss thread as stored now —
    /// no result (queued, running, failed) sends every other comment mark as
    /// "From the previous run". Placed off the main
    /// actor on the drawer's rendered snapshot when it has one. A finished
    /// author loop sends the loop's comments with the owner's own verdict
    /// (the loop screen's Approve is `approved`). Any other
    /// ask, a dismissal, or an ask without comment marks is unchanged.
    private func specReviewAnswer(_ ask: OwnerAsk, _ answer: OwnerAskAnswer) async throws -> OwnerAskAnswer {
        guard sendsMarks(ask, answer) else { return answer }
        let askID = ask.id
        let (row, marks, threadFindings) = try await dbPool.read { db in
            (try SpecReviewQueries.row(db, askID: askID), try SpecReviewQueries.marks(db, askID: askID),
             try SpecReviewThreadQueries.threadFindings(db, askID: askID))
        }
        // A finished author loop's answer carries the loop's comments
        // (spec 2026-10-26 §7), with or without comment marks.
        let loop = row?.loop == .owner ? row?.ledger : nil
        guard loop != nil || marks.values.contains(where: { $0.state == .comment }) else { return answer }
        let result = row?.result
        let snapshot = ask.docSnapshot
        let cached = reviewDocuments.rendered[askID]
        return await Task.detached(priority: .userInitiated) {
            SpecReviewAnswer.build(
                result: result, marks: marks, threadFindings: threadFindings, loop: loop, base: answer, snapshot: snapshot,
                rendered: cached.map { doc in { doc } }
            )
        }.value
    }

    /// Best effort: the answer is saved either way, and the daemon's next
    /// tick resumes the run when the wake fails.
    private func wakeAutomationRun(askID: Int64) async {
        guard let wakeAutomations else { return }
        do {
            try await wakeAutomations()
        } catch {
            NSLog("OwnerAsks: waking the automations after ask #%lld failed: %@", askID, error.localizedDescription)
        }
    }

    /// A Quick ask's tap or Reply (spec 2026-10-10 Part 9.1): `answer(_:with:)`,
    /// then the ask's notice is shown where the owner tapped
    /// (`quickNotices`) — the card goes, the notice stays until dismissed.
    /// A written answer also leaves the open list at once, so no live
    /// buttons remain even when the reload after it failed.
    @discardableResult
    func answerQuick(_ ask: OwnerAsk, with answer: OwnerAskAnswer) async -> AnswerResult {
        let result = await self.answer(ask, with: answer)
        switch result {
        case let .delivered(delivery):
            // A sent line needs no notice where the owner tapped.
            if delivery != .submitted { quickAnswered[ask.id] = ask }
            openAsks[ask.projectID]?.removeAll { $0.id == ask.id }
        case .notOpen:
            quickAnswered[ask.id] = ask
        case .busy, .invalid, .failed:
            break
        }
        return result
    }

    // MARK: - Folder suggestions (#2003, spec §6.7)

    /// Put on Bench on a folder card: Open Folder…'s TCC-sensitive location
    /// asks first, unchanged (`PutOnBenchStep.confirmLocation`); any other
    /// folder is added now (`putSuggestedFolderOnBench`).
    @discardableResult
    func putOnBench(
        _ ask: OwnerAsk,
        home: String = FileManager.default.homeDirectoryForCurrentUser.resolvingSymlinksInPath().path
    ) async -> PutOnBenchStep {
        guard let suggestion = ask.folderSuggestion else { return .done }
        if let location = WorkbenchFolderPolicy.tccSensitiveLocation(path: suggestion.path, home: home) {
            return .confirmLocation(location)
        }
        await putSuggestedFolderOnBench(ask)
        return .done
    }

    /// `workbench folder add --added-by agent_suggestion` as the owner's
    /// action (§6.1), then the answer: the folder's stored name and how to
    /// start there. A folder that turned out to be on another bench switches
    /// the card to the merge variant (F14; the agent hears how it ends: the
    /// merge's added answer, or Not Now). Any other refused or failed add
    /// answers the agent with the reason (`sendFolderFailure`).
    func putSuggestedFolderOnBench(_ ask: OwnerAsk) async {
        guard ask.folderSuggestion != nil, claimFolderCard(ask.id) else { return }
        defer { folderWorking.remove(ask.id) }
        await resolveAndAdd(ask, offeringMerge: false)
    }

    /// The add behind Put on Bench and Merge Benches…, on a claimed card. On
    /// another bench, `offeringMerge` opens the merge confirmation for the
    /// bench the add names now; otherwise the card becomes the merge variant.
    private func resolveAndAdd(_ ask: OwnerAsk, offeringMerge: Bool) async {
        guard let suggestion = ask.folderSuggestion else { return }
        let name = FolderSuggestionPresentation.folderName(suggestion.path)
        folderPhases[ask.id] = .busy
        let reason: String
        do {
            guard let addSuggestedFolder else { throw FolderSuggestionError.noCLI }
            let result = try await addSuggestedFolder(suggestion.path, ask.projectID)
            if result.ok || result.code == .alreadyHere {
                folderPhases[ask.id] = nil
                folderMergeBench[ask.id] = nil
                let stored = result.folder?.name ?? name
                await answer(ask, with: OwnerAskAnswer(note: FolderSuggestionPresentation.addedAnswer(name: stored)))
                return
            }
            if result.code == .otherBench, let other = result.otherBench {
                folderPhases[ask.id] = nil
                let bench = FolderSuggestionPayload.OtherBench(id: other.id, name: other.name)
                folderMergeBench[ask.id] = bench
                if offeringMerge { await offerMerge?(ask, bench, suggestion.path) }
                return
            }
            reason = result.reason
        } catch {
            if error is CancellationError { folderPhases[ask.id] = nil; return }
            NSLog("OwnerAsks: putting %@ on bench %lld failed: %@", suggestion.path, ask.projectID, error.localizedDescription)
            reason = error.localizedDescription
        }
        await sendFolderFailure(ask, line: FolderSuggestionPresentation.failed(name: name, reason: reason))
    }

    /// Retry on a card whose failure answer was not saved: that answer again.
    func retryFolderAnswer(_ ask: OwnerAsk) async {
        guard case let .unsent(line) = folderPhases[ask.id], claimFolderCard(ask.id) else { return }
        defer { folderWorking.remove(ask.id) }
        await sendFolderFailure(ask, line: line)
    }

    /// The failure line as the agent's answer. Saved (or the ask closed
    /// meanwhile): the card shows the line with `OK` until dismissed. Not
    /// saved: the card keeps the line with an answer-only Retry.
    private func sendFolderFailure(_ ask: OwnerAsk, line: String) async {
        switch await answer(ask, with: OwnerAskAnswer(note: line)) {
        case .delivered, .notOpen:
            folderPhases[ask.id] = .failed(line)
            heldFolderAsks[ask.id] = ask
        case .busy, .invalid, .failed:
            folderPhases[ask.id] = .unsent(line)
        }
    }

    /// Not Now: the outside-bench hook stays quiet for the root for the rest
    /// of the session (`workbench folder quiet`; best effort — the hook
    /// nudges once per session and root anyway), then the answer.
    func notNow(_ ask: OwnerAsk) async {
        guard let suggestion = ask.folderSuggestion, claimFolderCard(ask.id) else { return }
        defer { folderWorking.remove(ask.id) }
        if let sessionID = ask.sessionID, let folderCLI {
            let root = suggestion.repoRoot.isEmpty ? suggestion.path : suggestion.repoRoot
            do {
                let ack = try await folderCLI.folderQuiet(sessionID: sessionID, root: root)
                if !ack.ok { NSLog("OwnerAsks: workbench folder quiet for ask #%lld refused: %@", ask.id, ack.error) }
            } catch {
                NSLog("OwnerAsks: workbench folder quiet for ask #%lld failed: %@", ask.id, error.localizedDescription)
            }
        }
        await answer(ask, with: OwnerAskAnswer(note: FolderSuggestionPresentation.notNowAnswer))
    }

    /// Never for This Folder: `workbench folder decline` writes the decline
    /// (Go is its only writer), then the answer. A decline that did not
    /// happen answers nothing: the card says why and stays.
    func never(_ ask: OwnerAsk) async {
        guard let suggestion = ask.folderSuggestion, claimFolderCard(ask.id) else { return }
        defer { folderWorking.remove(ask.id) }
        let name = FolderSuggestionPresentation.folderName(suggestion.path)
        do {
            guard let folderCLI else { throw FolderSuggestionError.noCLI }
            let ack = try await folderCLI.folderDecline(workbenchID: ask.projectID, path: suggestion.path)
            guard ack.ok else {
                answerErrors[ask.id] = WorkbenchRefusalCode.sentence(ack.error, code: ack.errorCode)
                return
            }
        } catch {
            answerErrors[ask.id] = error.localizedDescription
            return
        }
        await answer(ask, with: OwnerAskAnswer(note: FolderSuggestionPresentation.neverAnswer(name: name)))
    }

    /// Whether a folder card's buttons wait: one of its actions (or an
    /// answer to it) is running.
    func isFolderCardWorking(_ askID: Int64) -> Bool {
        folderWorking.contains(askID) || isAnswering(askID)
    }

    /// Takes the card for one action, before any await: a second click —
    /// Never during Put on Bench, or the reverse — does nothing.
    private func claimFolderCard(_ askID: Int64) -> Bool {
        guard !isFolderCardWorking(askID) else { return false }
        folderWorking.insert(askID)
        return true
    }

    /// Merge Benches… on a card's merge variant (§6.13). The bench the card
    /// names may be stale (the folder moved since it was filed), so the
    /// folder's bench is resolved again first, through Put on Bench's own
    /// add: on another bench → the confirmation for that bench into the
    /// ask's (the card stays until the merge is done, `answerMergedSuggestion`,
    /// or Not Now); already free or here → it is on the bench now and the
    /// agent hears so; any other refusal → the card's failure line.
    func mergeBenches(_ ask: OwnerAsk) async {
        guard ask.folderSuggestion != nil, claimFolderCard(ask.id) else { return }
        defer { folderWorking.remove(ask.id) }
        await resolveAndAdd(ask, offeringMerge: true)
    }

    /// The merge a card offered is done: the folder is on the ask's bench
    /// now as `name`, which the agent hears as Put on Bench's answer.
    func answerMergedSuggestion(askID: Int64, name: String) async {
        folderMergeBench[askID] = nil
        guard let ask = openAsks.values.lazy.flatMap({ $0 }).first(where: { $0.id == askID }) else { return }
        await answer(ask, with: OwnerAskAnswer(note: FolderSuggestionPresentation.addedAnswer(name: name)))
    }

    /// `OK` on a failed card: it goes (the agent already has the reason).
    func folderCardDone(_ askID: Int64) {
        folderPhases[askID] = nil
        heldFolderAsks[askID] = nil
    }

    /// The workbench's folder cards answered with a failed add, oldest
    /// first, shown until `OK`; one still open shows in the stack itself.
    func heldFolderCards(projectID: Int64) -> [OwnerAsk] {
        let open = Set((openAsks[projectID] ?? []).map(\.id))
        return heldFolderAsks.values.filter { $0.projectID == projectID && !open.contains($0.id) }.sorted { $0.id < $1.id }
    }

    /// Whether an answer to `askID` was written (its notice says where the
    /// line went): a Quick ask's row takes no more taps.
    func isAnswered(_ askID: Int64) -> Bool {
        switch answerNotices[askID] {
        case .delivered?, .heldEventsLost?: true
        case .withdrawn?, nil: false
        }
    }

    /// What became of the workbench's Quick answers (and of any answer that
    /// may not have reached its session), oldest ask first, for
    /// the banner and the stack (the drawer shows its own): every notice
    /// but "sent" — a line held, queued, typed or copied, an answer left
    /// for the brief, an ask withdrawn under the tap. Until dismissed.
    func quickNotices(projectID: Int64) -> [QuickNotice] {
        quickAnswered.values
            .filter { $0.projectID == projectID }
            .sorted { $0.id < $1.id }
            .compactMap { ask in
                guard let notice = answerNotices[ask.id],
                      notice != .delivered(.submitted) else { return nil }
                return QuickNotice(ask: ask, notice: notice)
            }
    }

    /// The session states changed or were read again
    /// (`SessionAgentStateCenter.onChange`/`onRead`): each held answer whose
    /// session no longer waits on a permission prompt goes now
    /// (`SessionLineDelivery.deliverHeld`). One whose session stopped or
    /// started again meanwhile goes nowhere — the session's brief lists it.
    func deliverHeldAnswers() async {
        await lineDelivery.deliverHeld()
    }

    /// A held answer's line was tried again: its notice and the session's
    /// hint follow.
    private func heldAnswerTried(_ event: SessionLineDelivery.HeldEvent, ask: OwnerAsk, sessionID: Int64) {
        let askID = ask.id
        switch event {
        case .awaitingApproval:
            // Queued behind a line that went meanwhile, and now a
            // permission prompt holds it. Its own notice says so: the
            // session's hint may be the earlier answer's by now.
            guard answerNotices[askID] == .delivered(.queued) else { return }
            answerNotices[askID] = .delivered(.held)
            showHint(.held, askID: askID, sessionID: sessionID)
        case .eventsLost:
            // A prompt it waited for may still be up, but nobody can see its
            // end now. Set once, and never over a notice the owner dismissed.
            guard [.delivered(.held), .delivered(.queued)].contains(answerNotices[askID]) else { return }
            answerNotices[askID] = .heldEventsLost
            show(.heldEventsLost, sessionID: sessionID)
        case let .tried(delivery):
            // Dismissing the held notice forgot where the answer went.
            answeredSessions[askID] = sessionID
            answerNotices[askID] = answerNotice(delivery, askID: askID)
            // Sent: its Quick notice, if any, has nothing left to say. Not
            // confirmed: the notice says so wherever the answer was given.
            if delivery == .submitted { quickAnswered[askID] = nil }
            if delivery == .unknown { quickAnswered[askID] = ask }
            showHint(delivery, askID: askID, sessionID: sessionID)
        }
    }

    /// The notice of an answer whose last try came to `delivery`.
    private func answerNotice(_ delivery: Delivery, askID: Int64) -> AnswerNotice {
        isHeldForLostEvents(delivery, askID: askID) ? .heldEventsLost : .delivered(delivery)
    }

    private func isHeldForLostEvents(_ delivery: Delivery, askID: Int64) -> Bool {
        delivery == .held && lineDelivery.holdCause(.ask(askID)) == .eventsLost
    }

    /// The held bar's Dismiss: the session's held answers are not typed
    /// at all — they stay answered, and the session's next brief lists them.
    func cancelHeldAnswers(sessionID: Int64) {
        for key in lineDelivery.dropHeld(sessionID: sessionID, where: { $0.askID != nil }) {
            if let askID = key.askID { answerNotices[askID] = .delivered(.noSession) }
        }
        terminalCenter?.dismissClipboardHint(sessionID: sessionID)
    }

    /// The pane's hint for a line not sent yet. A submitted one needs none
    /// (the paste already cleared the session's hints), and an undelivered
    /// one has no running session to show it over.
    private func showHint(_ delivery: Delivery, askID: Int64, sessionID: Int64) {
        let hint: TerminalCenter.AnswerHint? = switch delivery {
        // The bar's words follow `TerminalCenter.heldReturns`.
        case .typed, .returnHeld: .typed
        case .copied: .copied
        case .held: isHeldForLostEvents(delivery, askID: askID) ? .heldEventsLost : .held
        case .queued: .queued
        // An unknown line asks for no Return: it may have arrived (P25).
        case .submitted, .noSession, .unknown: nil
        }
        guard let hint else { return }
        show(hint, sessionID: sessionID)
    }

    private func show(_ hint: TerminalCenter.AnswerHint, sessionID: Int64) {
        guard let center = terminalCenter else { return }
        center.showAnswerHint(hint, sessionID: sessionID)
        if hint == .held { watchHold(sessionID: sessionID) }
    }

    /// A held hint still showing `stillHeldAfter` later, with the session's
    /// held lines and run unchanged, says so — and that Dismiss hands the
    /// answer to the session's brief. Nothing is sent.
    private func watchHold(sessionID: Int64) {
        holdSerial += 1
        let serial = holdSerial
        heldSerials[sessionID] = serial
        let snapshot = heldAskIDs(sessionID: sessionID)
        holdWatches[serial] = Task { [weak self] in
            await self?.holdSleep(Self.stillHeldAfter)
            guard let self else { return }
            holdWatches[serial] = nil
            guard heldSerials[sessionID] == serial,
                  terminalCenter?.answerHints[sessionID] == .held,
                  heldAskIDs(sessionID: sessionID) == snapshot else { return }
            terminalCenter?.showAnswerHint(.stillHeld, sessionID: sessionID)
        }
    }

    private func heldAskIDs(sessionID: Int64) -> Set<Int64> {
        Set(lineDelivery.heldKeys(sessionID: sessionID).compactMap(\.askID))
    }
}

// MARK: - Closed asks list

/// The closed asks list in the ask drawer (#1713 spec): "▸ N closed" shows
/// it in place of an ask, a row opens its ask read-only with a way back.
extension OwnerAsksViewModel {
    /// The workbench's drawer shows nothing: no ask and no closed list.
    func drawerIsEmpty(projectID: Int64) -> Bool {
        drawerAskIDs[projectID] == nil && drawerClosedLists[projectID] == nil
    }

    /// The closed list the workbench's drawer shows, if any.
    func drawerClosedList(projectID: Int64) -> ClosedListKey? {
        drawerClosedLists[projectID]
    }

    /// Shows `key`'s list in the drawer in place of whatever it showed (an
    /// ask's draft stays in `drafts`), then reads it.
    func openClosedList(_ key: ClosedListKey) async {
        let projectID = key.projectID
        // Like a close: the open ask it replaces does not come back by itself.
        dismissShownOpenAsk(projectID: projectID)
        if let id = drawerAskIDs[projectID] { shownAsks[id] = nil }
        drawerAskIDs[projectID] = nil
        closedListOrigins[projectID] = nil
        closedListNotices[key] = nil
        drawerClosedLists[projectID] = key
        await loadClosed(projectID: key.projectID, sessionID: key.sessionID, automations: key.automations)
    }

    /// The drawer's ask came from `key`'s list (its row was opened): the
    /// back row shows and the list's cursor sits on it.
    func noteOpenedFromClosedList(_ key: ClosedListKey, askID: Int64) {
        guard drawerAskIDs[key.projectID] == askID else { return }
        closedListOrigins[key.projectID] = key
        closedListCursors[key] = askID
    }

    /// A clicked row's ask was gone: the list stays and says so, then reads again.
    func closedAskGone(_ key: ClosedListKey) async {
        closedListNotices[key] = ClosedAskListCopy.askGone
        await loadClosed(projectID: key.projectID, sessionID: key.sessionID, automations: key.automations)
    }

    /// Esc in the drawer (#1713): back to the list its ask came from — only
    /// with the drawer's keys active, a bare Esc, not a held key's repeat
    /// (whose next press would reach the list and close the drawer).
    func escapeInDrawer(projectID: Int64, otherModifiers: Bool, isRepeat: Bool) -> Bool {
        guard drawerKeysActive.contains(projectID), !otherModifiers, !isRepeat else { return false }
        return backToClosedList(projectID: projectID)
    }

    /// The back row, or Esc in an ask opened from a list: that list again,
    /// with its query and cursor. False when the drawer's ask did not come
    /// from a list.
    @discardableResult
    func backToClosedList(projectID: Int64) -> Bool {
        guard let key = closedListOrigins[projectID] else { return false }
        if let id = drawerAskIDs[projectID] { shownAsks[id] = nil }
        drawerAskIDs[projectID] = nil
        closedListOrigins[projectID] = nil
        drawerClosedLists[projectID] = key
        return true
    }

    /// Drops the list from the drawer (another ask opened, or the drawer
    /// closed); the lists' queries and cursors stay for next time.
    func leaveClosedList(projectID: Int64) {
        drawerClosedLists[projectID] = nil
        closedListOrigins[projectID] = nil
    }

    /// A deleted workbench: its lists, their state and its drawer go.
    func forgetClosedLists(projectID: Int64) {
        hideDrawer(projectID: projectID)
        dropComposerTexts(projectID: projectID)
        // Every key any list state holds, a first read still running included.
        var keys = Set(closedLists.keys)
        keys.formUnion(closedErrors.keys)
        keys.formUnion(closedUnreadable.keys)
        keys.formUnion(closedReadAt.keys)
        keys.formUnion(closedLoading)
        keys.formUnion(closedListNotices.keys)
        keys.formUnion(closedGenerations.keys)
        keys.formUnion(closedListQueries.keys)
        keys.formUnion(closedListCursors.keys)
        for key in keys where key.projectID == projectID { dropClosedListState(key) }
    }

    private func dropClosedListState(_ key: ClosedListKey) {
        closedLists[key] = nil
        closedErrors[key] = nil
        closedUnreadable[key] = nil
        closedReadAt[key] = nil
        closedLoading.remove(key)
        closedListNotices[key] = nil
        closedListQueries[key] = nil
        closedListCursors[key] = nil
        // A read still in flight for it applies nothing.
        closedGenerations[key, default: 0] += 1
    }

    /// Moves the list's cursor one row up or down among `ids` (the rows on
    /// screen, top to bottom); the first press lands on the first row.
    func moveClosedListCursor(_ key: ClosedListKey, ids: [Int64], forward: Bool) {
        guard !ids.isEmpty else { return }
        guard let current = closedListCursors[key], let index = ids.firstIndex(of: current) else {
            closedListCursors[key] = forward ? ids.first : ids.last
            return
        }
        let next = forward ? min(index + 1, ids.count - 1) : max(index - 1, 0)
        closedListCursors[key] = ids[next]
    }
}

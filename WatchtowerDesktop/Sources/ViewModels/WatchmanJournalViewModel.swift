import Foundation
import GRDB
import Observation
import WatchtowerCore
import WatchtowerInterface

/// The Inbox's Watchman entry (spec §10): the list of nights and the
/// selected night's journal — Waiting for you, Decided, Checks nobody ran,
/// the gaps the Mac slept through and the night's cost. App-wide on
/// `AppState`. The owner's OK, Correct… and Mark done write only the
/// feedback columns (`WatchmanFeedbackQueries`); Correct… then sends the
/// correction to the session, or starts a new one with it (D26).
@MainActor
@Observable
final class WatchmanJournalViewModel {
    /// One read: the newest nights and the items being decided now.
    struct Snapshot: Equatable, Sendable {
        var nights: [WatchmanNight]
        var deciding: [WatchmanItem]
        /// What the decided items leaned on, by precedent id.
        var precedents: [Int64: String] = [:]
        /// Queued items waiting for their workbench's learning to end, by
        /// workbench id (`WatchmanJournalQueries.waitingForLearningByWorkbench`).
        var waitingForLearning: [Int64: Int] = [:]
        /// The merges that wait for the owner (`WatchmanJournalQueries.ownerMerges`), read with the nights.
        var merges: [WatchmanOwnerMerge] = []
    }

    /// One entry of every Waiting for you: a merge that waits for the owner,
    /// or a night's card.
    enum WaitingEntry: Identifiable, Equatable {
        case merge(WatchmanOwnerMerge)
        case card(Card)

        var id: String {
            switch self {
            case .merge(let merge): "merge-\(merge.itemID)"
            case .card(let card): "card-\(card.id)"
            }
        }
    }

    enum Phase: Equatable { case loading, empty, failed, journal }

    /// One row of the night list.
    struct NightRow: Identifiable, Equatable {
        let id: Date
        let title: String
        let line: String
        let live: Bool
        let selected: Bool
    }

    /// A card of Waiting for you or of Decided.
    struct Card: Identifiable, Equatable {
        let id: Int64
        let place: String
        let question: String
        /// The Unsure badge; nil on a waiting card.
        let badge: String?
        let reason: String?
        let choice: String?
        let rationale: String?
        let precedents: [String]
        let meta: String
        let outcome: String?
        let handed: Bool
        /// A stalled session (tuning spec §4b): its own symbol, Open session
        /// and Mark done only.
        var stall = false
        /// OK and Correct… are offered: a twin decision not judged yet.
        var canJudge = false
        /// What the owner said about it: OK'd, or his correction.
        var feedbackLine: String?
        /// Where the correction went, or why it did not.
        var sendLine: String?
        /// The correction is stored but not delivered: Retry is offered.
        var sendFailed = false
        /// Open session is offered: the item has a session.
        var canOpen = false
        /// Mark done is offered (a waiting item the owner can clear).
        var canMarkDone = false
        /// Undo is offered: a task Watchman closed the owner can reopen.
        var canUndo = false
        /// Its Undo is under way (the press and the reread after it): the
        /// button is off, so a second click sends nothing.
        var undoing = false
        /// A stopped command the owner can answer here; nil on every other card.
        var stop: WatchmanBlockDesk.Card?
    }

    /// A one-line decision (sure) or a check nobody ran.
    struct Line: Identifiable, Equatable {
        let id: Int64
        let title: String
        let note: String?
        let meta: String
        /// Mark done is offered (a check nobody ran).
        var canMarkDone = false
        /// The line's own symbol; nil = its section's.
        var icon: String?
    }

    /// The symbol of a superseded item's line (its ask was withdrawn), apart
    /// from the owner-answered one.
    static let supersededIcon = "arrow.uturn.backward.circle"
    /// The symbol of a stall card (tuning spec §4b), in `Tone.warning`.
    static let stallIcon = "pause.circle"

    /// The Correct… sheet's draft.
    struct CorrectDraft: Identifiable, Equatable {
        let id: Int64
        let question: String
        let choice: String?
        /// Where the correction goes (`WatchmanJournalCopy.correctNote`).
        let note: String
        /// The session whose Watchman view opened the sheet; nil = the
        /// journal. Only that view presents it.
        var origin: Int64?
        var text = ""
        /// The save failed; the sheet stays open with the text.
        var error: String?
        var saving = false

        var canSend: Bool { !saving && !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
        /// Cancel (and Escape) is off while the correction is being saved.
        var canCancel: Bool { !saving }
    }

    /// A correction on its way to a session.
    enum Send: Equatable {
        case sending
        case done(String)
        case failed(String)
    }

    /// What became of the courier's line: where it went, or cut off mid-way (`SessionLineDelivery.wasCutOff`) — it
    /// may or may not be in the prompt, so it is not counted sent.
    enum CourierOutcome: Equatable {
        case delivered(SessionLineDelivery.Delivery)
        case cutOff
    }

    /// What the journal's actions reach beyond its own reads. `write` runs
    /// one feedback write and says whether it wrote; `undo` sends Undo on a
    /// relevance close to Go (`watchman.undo_relevance`: the task's status is
    /// Go's to write), reports the task and the parents it rolled up as the
    /// owner's writes when it applied, and says whether it applied; `deliver` types a line
    /// into a session (`SessionLineDelivery`, PROJ-12) and reports a held
    /// line's later tries; `startSession` starts a new session with the
    /// line as its first instruction (the target's start path, never armed)
    /// and returns its id; `open` puts a workbench pane on screen; `merged`
    /// sends a merge card's I merged it / Check again / Settle anyway
    /// (`watchman.merged`; `anyway` settles on the owner's word).
    struct Actions {
        var write: @Sendable (WatchmanFeedbackWrite) async throws -> Bool
        var undo: @Sendable (_ item: WatchmanItem) async throws -> Bool
        var isLive: @MainActor (_ sessionID: Int64) -> Bool
        var deliver: @MainActor (_ line: String, _ itemID: Int64, _ sessionID: Int64,
                                 _ onHeld: @escaping (SessionLineDelivery.HeldEvent) -> Void) async -> SessionLineDelivery.Delivery
        var startSession: @MainActor (_ item: WatchmanItem, _ line: String) async throws -> Int64
        var open: @MainActor (WorkbenchRoute) -> Void
        /// Start the agent again on a stop whose session ended: the board's Work on It for its task.
        var startAgain: @MainActor (_ item: WatchmanItem) async -> String? = { _ in nil }
        /// The courier's (#2732 H1–H3): the launch's reattach of the session host's runs is done
        /// (`SessionLineDelivery.hostRunsSettled`); the phones that may type into sessions now (PROJ-16's grant, by
        /// hub device id); and its line into a live session — never the clipboard, never a new session, and a held
        /// line is not kept in the session's queue (the next sweep tries it again, after the grant is read again).
        /// `courierDeliver`'s `mayType` reads the grant again after the session's first state read; false types
        /// nothing (#2811). What remains before the paste is the state re-read after it (for a hosted session up to the
        /// host's list reply, `SessionHostClient.replyTimeout`, 2 s) and the hosted handoff — accepted, since reading
        /// the grant once more would reopen the prompt window.
        var settled: @MainActor () -> Bool = { false }
        var typingDevices: @Sendable () async throws -> Set<String> = { [] }
        /// `.cutOff`: the line was cut off mid-way and may be in the prompt, so it is never counted sent (#2732 S2).
        var courierDeliver: @MainActor (
            _ line: String, _ itemID: Int64, _ sessionID: Int64, _ mayType: @escaping SessionLineDelivery.FreshCheck
        ) async -> CourierOutcome = { _, _, _, _ in .delivered(.noSession) }
        /// The session's current run (`TerminalCenter.runs`); nil = none. A line held in one run never goes into
        /// another (PROJ-16's held-line rule, #2732 J3).
        var sessionRun: @MainActor (_ sessionID: Int64) -> Int? = { _ in nil }
        /// What a line left typed says in place of "press Return" (`SessionLineDelivery.lookFirst`).
        var lookFirst: @MainActor (_ sessionID: Int64) -> String? = { _ in nil }
        var merged: @Sendable (_ itemID: Int64, _ anyway: Bool) async throws -> Void = { _, _ in
            throw WatchmanCorrectionError(reason: "the journal is read-only here")
        }

        /// Nothing reachable (the design shots): every write and send fails.
        static var none: Self {
            Self(
                write: { _ in throw WatchmanCorrectionError(reason: "the journal is read-only here") },
                undo: { _ in throw WatchmanCorrectionError(reason: "the journal is read-only here") },
                isLive: { _ in false },
                deliver: { _, _, _, _ in .noSession },
                startSession: { _, _ in throw WatchmanCorrectionError(reason: "no terminal is available") },
                open: { _ in }
            )
        }

        /// The writes over the app's database.
        static func write(_ pool: DatabasePool) -> @Sendable (WatchmanFeedbackWrite) async throws -> Bool {
            { change in try await pool.write { try change.apply($0) } }
        }
    }

    /// A courier line its session held, and the session's run then (nil = none known).
    private struct CourierHold {
        let run: Int?
    }

    /// A courier sweep's read: the window's start, the ids this run tried, the held ones.
    typealias UnsentRead = @Sendable (Date, Set<Int64>, Set<Int64>) async throws -> WatchmanJournalQueries.UnsentSweep

    /// The selected night as the reading pane draws it.
    struct Page: Equatable {
        let title: String
        let span: String
        let gapLines: [String]
        let cost: String
        let busyLine: String?
        let waiting: [Card]
        let decided: [Card]
        let sureLines: [Line]
        /// Items the owner answered before the twin: lines, never counted.
        let ownerFirst: [Line]
        /// Stopped commands and what became of them: lines, never counted.
        let commands: [Line]
        let decidedCount: Int
        let decidedSummary: String
        let checks: [Line]
    }

    /// How many nights the list reads.
    nonisolated static let nightLimit = 30
    /// The reread while the journal is on screen: the daemon writes from
    /// another process, which a GRDB observation does not see (as Home).
    nonisolated static let tickInterval: Duration = .seconds(30)

    private(set) var phase: Phase = .loading
    private(set) var snapshot = Snapshot(nights: [], deciding: [])
    /// The night the pane shows; nil = the newest with more than commands.
    var selectedNight: Date?
    /// The workbench the journal is narrowed to; nil = all.
    var scope: Int64?
    /// The session the journal is narrowed to (a session's Journal); nil =
    /// every session. `filter(session:)` sets it.
    private(set) var session: SessionFilter?
    /// `watchman status --json`'s `daemon_running`.
    var daemon: WatchmanDaemonState = .unknown
    /// `watchman status --json`'s learning percent of each workbench still
    /// learning (`WatchmanStatus.learningPercents`).
    var learningPercents: [Int64: Int] = [:]
    /// Background AI is paused (`AppState.backgroundAI`): learning does not
    /// run, so the busy line says so instead of a percent.
    var backgroundAIPaused = false
    /// The Correct… sheet; nil = closed.
    var correcting: CorrectDraft?
    /// An OK or Mark done that could not be saved.
    private(set) var actionError: String?
    /// Corrections sent (or not) this run, by item id — the app's store, so
    /// a journal closed and reopened mid-send (or a session's Watchman view)
    /// sees Sending, not Not sent with a second Retry.
    private(set) var sends: [Int64: Send] {
        get { correctionSends.states }
        set { correctionSends.states = newValue }
    }
    /// Sessions a correction started, by item id: Open session opens them.
    private(set) var startedSessions: [Int64: Int64] {
        get { correctionSends.startedSessions }
        set { correctionSends.startedSessions = newValue }
    }
    @ObservationIgnored let correctionSends: WatchmanCorrectionSends
    /// Items whose Undo is under way, each with the first read token whose
    /// snapshot may clear it: `.max` while the press is out, then the token of
    /// the first read started after the write. Only a snapshot read after the
    /// write ends it, whichever load applies it.
    @ObservationIgnored private var undoReads: [Int64: Int] = [:]
    /// Items whose Undo is off: pressed, and no snapshot read since the write applied.
    private(set) var undoing: Set<Int64> = []
    /// Decisions OK'd here: judged from the press on, before the reread shows it. A refused or failed save takes
    /// the id out; a stored OK is never taken back, so it stays.
    private var okPressed: Set<Int64> = []
    /// Items whose Mark done is under way: the button is off meanwhile. A reread overtaken by a newer one can give
    /// it back a moment before the item leaves; a press then writes nothing.
    private(set) var markingDone: Set<Int64> = []
    @ObservationIgnored private let actions: Actions
    /// Allow and Don't allow… on a stopped command (`WatchmanCenter.blocks`); nil: its row has no buttons.
    var blocks: WatchmanBlockDesk?
    /// Go's question for each of these stops (`WatchmanCenter.stopQuestions`); nil = not read.
    @ObservationIgnored var readStopQuestions: (_ items: [Int64]) async -> [Int64: WatchmanBlock]? = { _ in nil }
    /// Go's question for a stop, and the row it was read for: it says nothing about a row that changed since.
    private var stopQuestions: [Int64: (row: StopRow, block: WatchmanBlock)] = [:]
    /// The last read of Go's questions failed: the journal's next read tries it again.
    @ObservationIgnored private var stopQuestionsFailed = false
    private var stopReadTries = 0

    /// Reads the nights of one session, or of all.
    @ObservationIgnored private let read: @Sendable (_ session: Int64?) async throws -> Snapshot
    /// Decisions a session's Watchman view shows, which the nights read here
    /// may lack (older than `nightLimit`, or outside the filter).
    @ObservationIgnored private var known: [Int64: WatchmanItem] = [:]
    /// The items whose agent did not start: their rows may leave the list.
    @ObservationIgnored private var starting: [Int64: WatchmanItem] = [:]
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let calendar: Calendar
    @ObservationIgnored private let pool: DatabasePool?
    @ObservationIgnored private let tick: @Sendable (Duration) async -> Void
    /// Bumped by every read, and by a new session filter: an older reply
    /// never overwrites a newer one. Readable for tests only.
    @ObservationIgnored private(set) var readToken = 0
    /// Reads that are out, and who waits for one to end (`reread`).
    @ObservationIgnored private(set) var loads = 0
    @ObservationIgnored private var loadWaiters: [CheckedContinuation<Void, Never>] = []
    /// The read behind the snapshot on screen, nil while none has applied:
    /// its token (`readToken`'s numbering; a merge press trusts the snapshot
    /// only once a read started after it did) and its session filter (nil =
    /// every session; a read for another session lacks a merge only because
    /// it is out of scope). `filter` clears it with the snapshot.
    @ObservationIgnored private var applied: (token: Int, session: Int64?)?

    /// The applied read saw every merge a press under `pressSession` saw: an
    /// All read covers any session, a session's read only its own; no read
    /// covers nothing.
    private func appliedReadCovers(_ pressSession: Int64?) -> Bool {
        guard let applied else { return false }
        return applied.session == nil || applied.session == pressSession
    }
    /// The merge whose failed press `actionError` holds, and the session
    /// filter it was pressed under: a read under that filter that no longer
    /// lists it clears the line (it was settled elsewhere). The line shows on
    /// that merge's card (`mergeError`), never on the journal's line.
    private var mergeErrorItem: (id: Int64, session: Int64?)?
    /// Corrections stored this run, by item id (Retry's text before the
    /// reread has it).
    @ObservationIgnored private var storedCorrections: [Int64: String] = [:]
    /// A courier sweep's read from the window's start, the ids this run tried and the held ones
    /// (`WatchmanJournalQueries.unsentSweep`).
    @ObservationIgnored private let readUnsent: UnsentRead
    /// The courier's lines their session held, each with the run it was held in: tried again on the next sweep,
    /// only into that run.
    @ObservationIgnored private var courierHeld: [Int64: CourierHold] = [:]
    /// The courier's reasons whose write failed: written again on the next sweep, so the phone still learns why.
    /// The correction stays this run's (`sends`), so a retried reason never makes it deliverable again.
    @ObservationIgnored private var unstoredProblems: [Int64: String] = [:]
    /// The app's courier task (`startCourier`).
    @ObservationIgnored private var courier: Task<Void, Never>?

    convenience init(
        read: @escaping @Sendable () async throws -> Snapshot,
        now: @escaping () -> Date = Date.init,
        calendar: Calendar = .current,
        pool: DatabasePool? = nil,
        actions: Actions = .none,
        correctionSends: WatchmanCorrectionSends? = nil,
        readUnsent: @escaping UnsentRead = { _, _, _ in .init() },
        tick: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.init(readSession: { _ in try await read() }, now: now, calendar: calendar, pool: pool, actions: actions,
                  correctionSends: correctionSends, readUnsent: readUnsent, tick: tick)
    }

    init(
        readSession read: @escaping @Sendable (_ session: Int64?) async throws -> Snapshot,
        now: @escaping () -> Date = Date.init,
        calendar: Calendar = .current,
        pool: DatabasePool? = nil,
        actions: Actions = .none,
        correctionSends: WatchmanCorrectionSends? = nil,
        readUnsent: @escaping UnsentRead = { _, _, _ in .init() },
        tick: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.read = read
        self.correctionSends = correctionSends ?? WatchmanCorrectionSends()
        self.readUnsent = readUnsent
        self.actions = actions
        self.now = now
        self.calendar = calendar
        self.pool = pool
        self.tick = tick
    }

    /// The journal over the app's database; `actions` reach the sessions
    /// (its `write` is replaced by the database's).
    convenience init(
        pool: DatabasePool,
        actions: Actions,
        calendar: Calendar = .current,
        correctionSends: WatchmanCorrectionSends? = nil
    ) {
        var actions = actions
        actions.write = Actions.write(pool)
        let readUnsent: UnsentRead = { since, tried, held in
            try await pool.read { try WatchmanJournalQueries.unsentSweep($0, since: since, tried: tried, held: held) }
        }
        self.init(readSession: { session in
            try await pool.read { db in
                let nights = try WatchmanJournalQueries.nights(db, limit: Self.nightLimit, session: session, calendar: calendar)
                let ids = Set(nights.flatMap { $0.items.flatMap(\.precedentIDs) })
                return Snapshot(nights: nights, deciding: try WatchmanJournalQueries.liveDeciding(db),
                                precedents: try WatchmanJournalQueries.precedentTitles(db, ids: ids),
                                waitingForLearning: try WatchmanJournalQueries.waitingForLearningByWorkbench(db),
                                merges: try WatchmanJournalQueries.ownerMerges(db, workbench: nil, session: session))
            }
        }, calendar: calendar, pool: pool, actions: actions, correctionSends: correctionSends, readUnsent: readUnsent)
    }

    // MARK: - Reads

    func load() async {
        loads += 1
        defer {
            loads -= 1
            let waiters = loadWaiters
            loadWaiters = []
            waiters.forEach { $0.resume() }
        }
        readToken += 1
        let token = readToken
        let readSession = session?.id
        let result: Result<Snapshot, Error>
        do {
            result = .success(try await read(readSession))
        } catch {
            result = .failure(error)
        }
        guard token == readToken else { return }
        if case .failure(let error) = result, error is CancellationError { return }
        if case .success = result {
            applied = (token, readSession)
            if stopQuestionsFailed {
                stopQuestionsFailed = false
                stopReadTries += 1
            }
        }
        apply(result)
        if case .success = result, !undoReads.isEmpty {
            undoReads = undoReads.filter { token < $0.value }
            undoing = Set(undoReads.keys)
        }
    }

    /// Reads after a press on a stopped command; the line of a failed read, nil once a read that began after the
    /// press is on screen.
    func reread() async -> String? {
        let wanted = readToken + 1
        await load()
        // A newer read may have overtaken this one, which says nothing by itself: that one began after the press too.
        while (applied?.token ?? 0) < wanted, loads > 0 { await withCheckedContinuation { loadWaiters.append($0) } }
        return (applied?.token ?? 0) >= wanted ? nil : WatchmanJournalCopy.readFailed
    }

    /// What a stop's question depends on; a renamed session or a new place is no other question.
    private struct StopRow: Equatable, Hashable {
        let id: Int64
        let target: Int64
        let text: String
        let pull: String
        let ended: Bool

        init(_ item: WatchmanItem) {
            (id, target, text) = (item.id, item.targetID, item.guardText)
            (pull, ended) = (item.mergePR, item.sessionEnded)
        }
    }

    /// Changes when Go's questions are to be read: a stop on screen changed, or the last read of them failed and the
    /// journal was read again since.
    var stopsToRead: AnyHashable { [AnyHashable(stopReadTries), AnyHashable(openStops.map(StopRow.init))] }

    /// The stopped commands on screen the owner can answer.
    var openStops: [WatchmanItem] {
        blocks == nil ? [] : (shownNight?.waiting ?? []).filter { WatchmanBlock(stopped: $0) != nil }
    }

    /// Reads Go's questions for the stops on screen, so a row asks what the panel asks.
    func loadStopQuestions() async {
        let stops = openStops
        guard !stops.isEmpty else { return }
        let read = await readStopQuestions(stops.map(\.id))
        guard !Task.isCancelled else { return }
        guard let read else {
            stopQuestionsFailed = true
            return
        }
        stopQuestions = Dictionary(stops.compactMap { item in read[item.id].map { (item.id, (StopRow(item), $0)) } }) { $1 }
    }

    /// What a stopped command's row asks: Go's question once read for the row as it is, else the general one.
    private func stop(_ item: WatchmanItem) -> WatchmanBlockDesk.Card? {
        guard blocks != nil, let general = WatchmanBlock(stopped: item) else { return nil }
        let read = stopQuestions[item.id].flatMap { $0.row == StopRow(item) ? $0.block : nil }
        let block = read ?? general
        return .init(block: item.targetID > 0 ? block : block.withoutStartAgain(), target: item.targetID, inJournal: true)
    }

    /// Decide could not read its item, so the journal opened whole; nil: it opened at the item.
    func opened(failure: String?) {
        actionError = failure
        mergeErrorItem = nil
    }

    /// Puts `item`'s night on screen.
    func show(night item: WatchmanItem) { selectedNight = WatchmanNight.start(of: item.createdAt, calendar: calendar) }

    /// Start the agent again on a stopped command's row, or from the notice of one that is gone by now; why nobody
    /// started.
    func startAgain(_ itemID: Int64) async -> String? {
        guard let item = item(itemID) ?? starting[itemID] else { return Self.workbenchesNotLoaded }
        starting[itemID] = item
        let line = await actions.startAgain(item)
        if line == nil { starting[itemID] = nil }
        return line
    }

    /// Takes one read's outcome. A failure while a night is on screen
    /// keeps the night (the next change rereads).
    func apply(_ result: Result<Snapshot, Error>) {
        switch result {
        case .success(let next):
            snapshot = next
            if let error = mergeErrorItem, appliedReadCovers(error.session),
               !next.merges.contains(where: { $0.itemID == error.id }) {
                actionError = nil
                mergeErrorItem = nil
            }
            // A workbench gone from the read (its last merge settled) is no
            // scope any more: the journal shows every workbench again.
            if let scope, !scopeOptions.contains(where: { $0.id == scope }) { self.scope = nil }
            pruneKnown()
            phase = next.nights.isEmpty && next.merges.isEmpty ? .empty : .journal
        case .failure(let error):
            NSLog("WatchmanJournal: reading the journal: %@", error.localizedDescription)
            if phase != .journal { phase = .failed }
        }
    }

    func retry() async {
        phase = .loading
        await load()
    }

    /// Reads now, again whenever this process changes the journal's tables
    /// and every `tickInterval` (the daemon's writes), until the calling
    /// task ends (the pane's `.task`: the journal left the screen).
    /// `readStatus` rereads `watchman status` at the start and on every
    /// tick, so the daemon line follows a daemon that stops or starts
    /// while the journal is open.
    /// The callback is held by this call only, never by the model (it
    /// captures the app state, which holds the model).
    func watch(readStatus: (() async -> Void)? = nil) async {
        await load()
        await readStatus?()
        let observer = pool.map { pool in Task { await self.observe(pool) } }
        defer { observer?.cancel() }
        await rereadOnTick(readStatus)
    }

    private func rereadOnTick(_ readStatus: (() async -> Void)?) async {
        while !Task.isCancelled {
            await tick(Self.tickInterval)
            guard !Task.isCancelled else { return }
            await load()
            await readStatus?()
        }
    }

    private func observe(_ pool: DatabasePool) async {
        let regions: [any DatabaseRegionConvertible] = WatchmanJournalQueries.observedTables.map { Table($0) }
        let observation = ValueObservation.tracking(regions: regions) { _ in }
        do {
            for try await _ in observation.values(in: pool).dropFirst() {
                guard !Task.isCancelled else { return }
                await load()
            }
        } catch {
            guard !Task.isCancelled else { return }
            NSLog("WatchmanJournal: observing the journal: %@", error.localizedDescription)
        }
    }

    // MARK: - Copy

    var title: String { WatchmanJournalCopy.title }
    var loadingText: String { WatchmanJournalCopy.loading }
    var readFailedText: String { WatchmanJournalCopy.readFailed }
    var retryTitle: String { WatchmanJournalCopy.retry }
    var emptyHint: String { session == nil ? WatchmanJournalCopy.emptyHint : WatchmanJournalCopy.emptySessionHint }
    var emptyCopy: EmptyStateCopy {
        if session != nil {
            return EmptyStateCopy(icon: WatchmanStyle.icon, title: WatchmanJournalCopy.emptySession, landsHere: "",
                                  feature: nil, primaryAction: nil)
        }
        return EmptyStateCopyTable.copy(for: WatchmanJournalCopy.emptyCopyKey, briefingHour: 0)
            ?? EmptyStateCopy(icon: WatchmanStyle.icon, title: "", landsHere: "", feature: nil, primaryAction: nil)
    }

    var daemonLine: String? { daemon == .stopped ? WatchmanJournalCopy.daemonStopped : nil }

    var waitingTitle: String { WatchmanJournalCopy.waitingTitle }
    var decidedTitle: String { WatchmanJournalCopy.decidedTitle }
    var checksTitle: String { WatchmanJournalCopy.checksTitle }
    var choseLabel: String { WatchmanJournalCopy.choseLabel }
    var leanedOn: String { WatchmanJournalCopy.leanedOn }
    var okTitle: String { WatchmanJournalCopy.ok }
    var correctTitle: String { WatchmanJournalCopy.correct }
    var openSessionTitle: String { WatchmanJournalCopy.openSession }
    var markDoneTitle: String { WatchmanJournalCopy.markDone }
    var undoTitle: String { WatchmanJournalCopy.undo }
    var sheetTitle: String { WatchmanJournalCopy.correctTitle }
    var sheetQuestion: String { WatchmanJournalCopy.correctQuestion }
    var cancelTitle: String { WatchmanJournalCopy.cancel }
    var sendTitle: String { WatchmanJournalCopy.sendCorrection }

    // MARK: - Scope

    /// One session's journal.
    struct SessionFilter: Equatable {
        let id: Int64
        let title: String
    }

    /// Narrows the journal to one session, or opens it whole (nil). The
    /// nights on screen are another list's: they go, and a read of the old
    /// list that is still out is dropped (`readToken`).
    func filter(session: SessionFilter?) {
        guard session?.id != self.session?.id else { return }
        self.session = session
        scope = nil
        selectedNight = nil
        snapshot = Snapshot(nights: [], deciding: [])
        applied = nil
        phase = .loading
        // A read for the old filter still out is dropped now, even before
        // the new read starts.
        readToken += 1
        Task { await load() }
    }

    /// The scope menu: one workbench, or all; a session's filter ends.
    func pick(scope id: Int64?) {
        filter(session: nil)
        scope = id
    }

    /// The scope menu is shown: there is something to pick, or to clear.
    var showsScope: Bool { scopeOptions.count > 1 || scope != nil || session != nil }

    var scopeTitle: String {
        if let session { return session.title }
        return scope.flatMap { id in scopeOptions.first { $0.id == id }?.name } ?? WatchmanJournalCopy.scopeAll
    }

    /// Every workbench with an item in the nights read or a merge that
    /// waits (a merge has no night limit), by name.
    var scopeOptions: [(id: Int64, name: String)] {
        var names: [Int64: String] = [:]
        let entries = snapshot.nights.flatMap(\.items).map { ($0.workbenchID, $0.workbenchName) }
            + snapshot.merges.map { ($0.workbenchID, $0.workbenchName) }
        for (id, name) in entries where names[id] == nil {
            names[id] = name.isEmpty ? "#\(id)" : name
        }
        return names.map { (id: $0.key, name: $0.value) }.sorted { $0.name < $1.name }
    }

    // MARK: - Nights

    /// The nights in scope, newest first.
    var nights: [WatchmanNight] {
        snapshot.nights.map { $0.scoped(to: scope) }.filter { !$0.items.isEmpty }
    }

    /// The journal's action line: a failed merge press shows on its own card
    /// instead (`mergeError`), so a scope without that card never shows it.
    var journalActionError: String? { mergeErrorItem == nil ? actionError : nil }

    /// A failed merge press's line and its merge: only that card shows it,
    /// and only while it is in scope (an out-of-scope card is not drawn).
    var mergeError: (itemID: Int64, line: String)? {
        guard let item = mergeErrorItem, let actionError else { return nil }
        return (item.id, actionError)
    }

    /// Merge cards name their workbench while the journal shows every
    /// workbench; a workbench scope or a session filter already names it.
    var mergesNameTheirWorkbench: Bool { scope == nil && session == nil }

    /// The merges that wait for the owner in scope, oldest first.
    var merges: [WatchmanOwnerMerge] {
        snapshot.merges.filter { scope == nil || $0.workbenchID == scope }
    }

    /// Everything that waits for the owner in scope: the merges first, then
    /// every night's Waiting for you cards, newest night first.
    var allWaiting: [WaitingEntry] {
        merges.map(WaitingEntry.merge) + nights.flatMap { $0.waiting.map { WaitingEntry.card(waitingCard($0)) } }
    }

    var nightRows: [NightRow] {
        let shown = shownNight?.date
        return nights.map { night in
            let live = isLive(night)
            return NightRow(id: night.date, title: nightTitle(night), line: WatchmanJournalCopy.nightListLine(night, live: live),
                            live: live, selected: night.date == shown)
        }
    }

    var page: Page? {
        guard let night = shownNight else { return nil }
        let live = isLive(night)
        // Merges, task checks and target entries are always cards: what
        // Watchman did, not a question it answered.
        let unsure = night.decided.filter { $0.unsure || $0.isAutofinish }
        let sure = night.decided.filter { !$0.unsure && !$0.isAutofinish }
        let deciding = snapshot.deciding.filter {
            (scope == nil || $0.workbenchID == scope) && (session == nil || $0.sessionID == session?.id)
        }
        return Page(
            title: nightTitle(night),
            span: WatchmanJournalCopy.nightSpan(night, live: live, calendar: calendar),
            gapLines: night.gaps.map { WatchmanJournalCopy.gapLine($0, calendar: calendar) },
            cost: WatchmanJournalCopy.cost(night.costUSD, tonight: isTonight(night)),
            // Whatever night is open: something is being decided now, else
            // questions wait for learning.
            busyLine: deciding.first.map { WatchmanJournalCopy.deciding($0.question) } ?? waitingForLearningLine,
            waiting: night.waiting.map(waitingCard),
            decided: unsure.map(decidedCard),
            sureLines: sure.map(sureLine),
            ownerFirst: night.ownerFirst.map(ownerFirstLine),
            commands: night.commands.map(commandLine),
            decidedCount: night.decided.count,
            decidedSummary: WatchmanJournalCopy.decidedSummary(unsure: night.decided.filter(\.unsure).count,
                                                               sure: night.decided.filter { !$0.unsure }.count),
            checks: night.checks.map(checkLine)
        )
    }

    // MARK: - Feedback

    /// OK: the twin's decision stands and becomes a precedent (WATCHMAN-03).
    /// Returns this press's failure (nil = saved), for a caller that shows
    /// it under the item: `actionError` is the last press's, whichever item.
    /// An OK refused because the decision was judged elsewhere is a failure
    /// too. A press on one already OK'd is ignored (nil).
    @discardableResult
    func ok(_ itemID: Int64) async -> String? {
        guard okPressed.insert(itemID).inserted else { return nil }
        let write = actions.write
        let error = await save(notWritten: WatchmanJournalCopy.judgedElsewhere) { try await write(.ok(itemID)) }.error
        if error != nil { okPressed.remove(itemID) }
        return error
    }

    /// Mark done on a check nobody ran (it was run), or on a waiting item
    /// (the owner dealt with it): either leaves its list.
    /// Returns the failed write's line; nil when it saved, or when the press
    /// was ignored because one is under way.
    @discardableResult
    func markDone(_ itemID: Int64) async -> String? {
        guard markingDone.insert(itemID).inserted else { return nil }
        defer { markingDone.remove(itemID) }
        // Every Waiting for you item (parked, handed, a failed handover start)
        // is cleared with owner_done_at; only a check takes check_done_at.
        let waiting = item(itemID).map { $0.isWaitingKind || $0.hasFailedStep } == true
        return await save(waiting ? .ownerDone(itemID) : .checkDone(itemID))
    }

    /// A merge card's I merged it / Check again (`anyway` false: Go checks
    /// the base) or Settle anyway (true), through `watchman.merged`. Every
    /// press rereads: a merge settled elsewhere (the phone, Go — whose late
    /// tap Go refuses as changed) leaves quietly; a failure is the action
    /// line unless a read started after the press shows the card gone (a
    /// superseded or failed reread proves nothing, so the line stays; the
    /// next read that drops the card clears it).
    func merged(itemID: Int64, anyway: Bool) async {
        actionError = nil
        mergeErrorItem = nil
        // A read that starts once the press is under way is fresh: one that
        // applies while the request is in flight and shows the card gone counts.
        let pressRead = readToken + 1
        let pressSession = session?.id
        var line: String?
        do {
            try await actions.merged(itemID, anyway)
        } catch {
            NSLog("WatchmanJournal: settling merge %lld: %@", itemID, error.localizedDescription)
            line = Self.reason(error)
        }
        await load()
        guard let line else { return }
        // Fresh only for a read that covers the press's session filter:
        // another session's read misses the merge because it is out of scope.
        let fresh = (applied?.token ?? 0) >= pressRead && appliedReadCovers(pressSession)
        if fresh && !snapshot.merges.contains(where: { $0.itemID == itemID }) { return }
        actionError = line
        mergeErrorItem = (itemID, pressSession)
    }

    /// Undo: reopens a task Watchman closed, through Go. A close that no
    /// longer stands (the task moved since) writes nothing and says so on the
    /// action line (`undoNothing`); the reload then drops its Undo.
    /// A second Undo on an item whose Undo is still under way is ignored:
    /// sent again, it would find its own reopen and say there was nothing to undo.
    /// Returns this press's failure or "nothing reopened" line, like `ok`.
    @discardableResult
    func undo(_ itemID: Int64) async -> String? {
        guard !undoing.contains(itemID), let item = item(itemID) else { return nil }
        setUndo(itemID, clearsFrom: .max)
        let undo = actions.undo
        let saved = await save(notWritten: WatchmanJournalCopy.undoNothing,
                               beforeReread: { setUndo(itemID, clearsFrom: readToken + 1) },
                               { try await undo(item) })
        if !saved.landed { setUndo(itemID, clearsFrom: nil) }
        return saved.error
    }

    private func setUndo(_ itemID: Int64, clearsFrom token: Int?) {
        undoReads[itemID] = token
        undoing = Set(undoReads.keys)
    }

    /// The decisions a session's Watchman view shows: OK and Correct… there
    /// reach them through here, so a correction's delivery outlives the view.
    func know(_ items: [WatchmanItem]) {
        for item in items { known[item.id] = item }
    }

    /// A session view's decisions stay known only while the journal still acts on them — a correction sheet
    /// open, or a correction on its way or not sent — and not once its own read has them.
    private func pruneKnown() {
        let read = Set(snapshot.nights.lazy.flatMap(\.items).map(\.id)).union(snapshot.deciding.map(\.id))
        known = known.filter { id, _ in !read.contains(id) && (correcting?.id == id || sends[id] != nil) }
    }

    /// Where a decision's correction went, for the session's Watchman view: the journal's own send line,
    /// failed when Retry is offered.
    func delivery(_ item: WatchmanItem) -> (line: String, failed: Bool)? {
        guard let line = sendLine(item) else { return nil }
        if case .failed? = sendState(item) { return (line, true) }
        return (line, false)
    }

    /// Retry from the session's Watchman view: the same send as the journal's card.
    func retrySend(_ item: WatchmanItem) async {
        if self.item(item.id) == nil { know([item]) }
        await retrySend(item.id)
    }

    /// OK from a session's Watchman view; nil once it is stored, else why
    /// not, for that view to show.
    func okFromSession(_ itemID: Int64) async -> String? {
        do {
            guard try await actions.write(.ok(itemID)) else { return WatchmanJournalCopy.judgedElsewhere }
        } catch {
            NSLog("WatchmanJournal: saving the OK of item %lld: %@", itemID, error.localizedDescription)
            return WatchmanJournalCopy.saveFailed(Self.reason(error))
        }
        await load()
        return nil
    }

    /// Opens the Correct… sheet on a decision; `origin` is the session whose
    /// view opens it, nil for the journal.
    func beginCorrect(_ itemID: Int64, origin: Int64? = nil) {
        guard let item = item(itemID) else { return }
        correcting = CorrectDraft(
            id: itemID, question: WatchmanJournalCopy.question(item), choice: item.choice.isEmpty ? nil : item.choice,
            note: WatchmanJournalCopy.correctNote(item, sessionAlive: item.sessionID > 0 && actions.isLive(item.sessionID)),
            origin: origin)
    }

    /// Cancel: closes the sheet, never while its correction is being saved.
    func cancelCorrect() {
        guard correcting?.canCancel == true else { return }
        correcting = nil
    }

    /// Send Correction: the owner's words are stored first, so a delivery
    /// that fails keeps them (and offers Retry); then they go to the
    /// session as a typed line, or a new session starts with them. A
    /// decision judged meanwhile keeps the sheet and its text, and says so.
    func sendCorrection() async {
        guard var draft = correcting, draft.canSend, let item = item(draft.id) else { return }
        let text = draft.text.trimmingCharacters(in: .whitespacesAndNewlines)
        draft.saving = true
        draft.error = nil
        correcting = draft
        let wrote: Bool
        do {
            wrote = try await actions.write(.correct(item.id, text))
        } catch {
            NSLog("WatchmanJournal: saving the correction of item %lld: %@", item.id, error.localizedDescription)
            keepSheet(draft, error: WatchmanJournalCopy.saveFailed(Self.reason(error)))
            return
        }
        guard wrote else {
            keepSheet(draft, error: WatchmanJournalCopy.alreadyJudged)
            await load()
            return
        }
        if correcting?.id == draft.id { correcting = nil }
        storedCorrections[item.id] = text
        sends[item.id] = .sending
        await load()
        await deliver(item, text: text)
    }

    /// Retry: a stored correction that did not reach a session goes again —
    /// only from Not sent, and once at a time.
    func retrySend(_ itemID: Int64) async {
        guard let item = item(itemID), case .failed? = sendState(item) else { return }
        sends[itemID] = .sending
        await deliver(item, text: storedCorrections[itemID] ?? item.feedbackText)
    }

    // MARK: - Corrections sent on their own

    /// How long a phone's stored correction waits for this Mac to send it on its own; an older one waits for Retry
    /// (a Mac away for longer would otherwise type a stale correction into a session that moved on).
    nonisolated static let courierWindow: TimeInterval = 86_400
    /// How often the courier looks for a correction the phone stored.
    nonisolated static let courierInterval: Duration = .seconds(30)

    /// Starts the app's courier (`deliverUnsentCorrections`) for as long as the app runs; a second start replaces it.
    func startCourier() {
        courier?.cancel()
        courier = Task { await self.deliverUnsentCorrections() }
    }

    /// The courier (#2732, the controller's ruling of fix round 2): every `courierInterval` until the calling task
    /// ends (the app's, from launch), once the launch's reattach of the session host's runs is done (H1) — before
    /// it, a session not live may only be one not reattached yet — it sweeps the phones' stored corrections.
    func deliverUnsentCorrections() async {
        while !Task.isCancelled {
            if actions.settled() { await deliverUnsent() }
            await tick(Self.courierInterval)
        }
    }

    /// One sweep: a phone's correction within the window is typed into its session only while that session runs
    /// on this Mac and the phone that sent it may type into sessions (read right before each line, H3, J2).
    /// Anything else is Not sent with the reason, and Retry is the owner's, on Correct…'s path; the courier never
    /// starts a session and never touches the clipboard (H2). One this run tried is not read again (H4), held ones
    /// included, so they never count against the read's limit (J1) — a held one is read again by id and tried
    /// again, but only into the run it was held in (J3). A phone's correction first seen past the window gets
    /// its reason stored, so the phone shows Not sent (J5). Delivery is at least once: a crash between the send
    /// and its mark sends it again on the next run.
    func deliverUnsent() async {
        await storeUnstoredProblems()
        let since = now().addingTimeInterval(-Self.courierWindow)
        let sweep: WatchmanJournalQueries.UnsentSweep
        do {
            sweep = try await readUnsent(since, Set(sends.keys), Set(courierHeld.keys))
        } catch {
            if !(error is CancellationError) {
                NSLog("WatchmanJournal: reading the unsent corrections: %@", error.localizedDescription)
            }
            return
        }
        // A held one the read no longer has was sent elsewhere or deleted since: the journal's reread shows it.
        for id in Set(courierHeld.keys).subtracting(sweep.held.map(\.id)) {
            courierHeld[id] = nil
            sends[id] = nil
        }
        var ours: [WatchmanItem] = []
        for item in sweep.held where courierHeld[item.id] != nil {
            if (item.feedbackAt ?? .distantPast) < since {
                await courierFailed(item.id, WatchmanJournalCopy.waitedTooLong)
            } else {
                ours.append(item)
            }
        }
        for id in sweep.expired where sends[id] == nil {
            await courierFailed(id, WatchmanJournalCopy.waitedTooLong)
        }
        // One whose problem is stored already failed (before a relaunch, say): only the owner's Retry sends it (#2811).
        ours += sweep.fresh.filter { !$0.feedbackDevice.isEmpty && $0.correctionProblem.isEmpty && sends[$0.id] == nil }
        for item in ours.sorted(by: { ($0.feedbackAt ?? .distantPast, $0.id) < ($1.feedbackAt ?? .distantPast, $1.id) }) {
            await courierSend(item)
        }
    }

    /// The courier's try of one phone correction: the phone's grant is read right before the line (J2), and a
    /// held one goes only into the run it was held in (J3). The free local checks come before the grant read, so a
    /// line that cannot go costs no CLI call; after that await the correction must still be the courier's (an
    /// owner's Retry may have claimed it) and still within the window.
    private func courierSend(_ item: WatchmanItem) async {
        guard item.sessionID > 0, !heldRunMoved(item) else {
            return await courierFailed(item.id, WatchmanJournalCopy.sessionNotRunning)
        }
        let typing: Set<String>?
        do {
            typing = try await actions.typingDevices()
        } catch {
            NSLog("WatchmanJournal: reading the phones' typing grants: %@", error.localizedDescription)
            typing = nil
        }
        // Claimed meanwhile: a fresh one has a state of the owner's now (a held one keeps its hold).
        guard courierHeld[item.id] != nil || sends[item.id] == nil else { return }
        guard (item.feedbackAt ?? .distantPast) >= now().addingTimeInterval(-Self.courierWindow) else {
            return await courierFailed(item.id, WatchmanJournalCopy.waitedTooLong)
        }
        guard let typing else { return await courierFailed(item.id, WatchmanJournalCopy.grantsUnread) }
        guard typing.contains(item.feedbackDevice) else {
            return await courierFailed(item.id, WatchmanJournalCopy.phoneMayNotType)
        }
        // Read again with no await before the line: the run may have changed during the grant read.
        guard !heldRunMoved(item) else { return await courierFailed(item.id, WatchmanJournalCopy.sessionNotRunning) }
        let run = actions.sessionRun(item.sessionID)
        courierHeld[item.id] = nil
        sends[item.id] = .sending
        let line = WatchmanJournalCopy.correctionLine(item, text: item.feedbackText)
        // Why the grant read inside the delivery refused the line; nil = it went on.
        var refusal: String?
        let outcome = await actions.courierDeliver(line, item.id, item.sessionID) { [actions] in
            refusal = await Self.grantRefusal(item.feedbackDevice, actions.typingDevices)
            return refusal == nil
        }
        await courierSettle(item, outcome, refusal: refusal, run: run)
    }

    /// What the courier's line came to: sent, held for the next sweep, or Not sent with its reason (`refusal` is the
    /// grant re-read's, when that stopped it).
    private func courierSettle(_ item: WatchmanItem, _ outcome: CourierOutcome, refusal: String?, run: Int?) async {
        // The grant went or could not be read during the delivery's state read: nothing was typed (#2811).
        if let refusal { return await courierFailed(item.id, refusal) }
        guard case let .delivered(delivery) = outcome else {
            // Cut off mid-way: maybe in the prompt, maybe not — never stamped sent; the owner looks (#2732 S2).
            return await courierFailed(item.id, WatchmanJournalCopy.cutOff(item.sessionID))
        }
        switch delivery {
        case .submitted, .ownerReturned, .typed, .returnHeld:
            if let sent = sentText(delivery, item.sessionID) { sends[item.id] = .done(sent) }
            await markSent(item.id)
        case .held, .queued:
            courierHeld[item.id] = CourierHold(run: run)
            sends[item.id] = .done(WatchmanJournalCopy.waitingForSession(item.sessionID))
        case .copied:
            await courierFailed(item.id, WatchmanJournalCopy.noPaste)
        case .noSession:
            await courierFailed(item.id, WatchmanJournalCopy.sessionNotRunning)
        case .unknown:
            // A correction always pastes (`LineKey.goesNative`); an unconfirmed line is a cut-off one: never
            // stamped sent, never sent again (P25).
            await courierFailed(item.id, WatchmanJournalCopy.cutOff(item.sessionID))
        }
    }

    /// The grant read again inside the delivery, after its first state read (`courierDeliver`'s `mayType`): why it
    /// refuses the line, nil = it goes on.
    private static func grantRefusal(
        _ device: String, _ typingDevices: @Sendable () async throws -> Set<String>
    ) async -> String? {
        do {
            return try await typingDevices().contains(device) ? nil : WatchmanJournalCopy.phoneMayNotType
        } catch {
            NSLog("WatchmanJournal: reading the phones' typing grants: %@", error.localizedDescription)
            return WatchmanJournalCopy.grantsUnread
        }
    }

    /// A held line whose session's run ended or changed since it was held (J3).
    private func heldRunMoved(_ item: WatchmanItem) -> Bool {
        guard let held = courierHeld[item.id] else { return false }
        return held.run != actions.sessionRun(item.sessionID)
    }

    private func courierFailed(_ itemID: Int64, _ reason: String) async {
        courierHeld[itemID] = nil
        sends[itemID] = .failed(WatchmanJournalCopy.notSent(reason))
        // The phone that sent it shows the same reason (H7); a failed write is tried again on the next sweep.
        await storeProblem(itemID, reason)
    }

    private func storeUnstoredProblems() async {
        for itemID in unstoredProblems.keys.sorted() {
            // Read again at each: a delivery during an earlier write may have dropped it (`markSent`).
            guard let reason = unstoredProblems[itemID] else { continue }
            await storeProblem(itemID, reason)
        }
    }

    /// Writes why the courier did not send it (CAS `correction_sent_at IS NULL`, so a send wins over it).
    private func storeProblem(_ itemID: Int64, _ reason: String) async {
        do {
            _ = try await actions.write(.correctionProblem(itemID, reason))
            unstoredProblems[itemID] = nil
        } catch {
            // Kept for the next sweep only while the card still says Not sent: a Retry that went meanwhile is not.
            if case .failed? = sends[itemID] { unstoredProblems[itemID] = reason } else { unstoredProblems[itemID] = nil }
            NSLog("WatchmanJournal: storing why the correction of item %lld was not sent: %@", itemID,
                  error.localizedDescription)
        }
    }

    /// Open session: the item's session (or the one its correction started)
    /// on its workbench's page; one that stopped is shown, never started.
    /// A session whose row is gone is never opened (its id would land on
    /// another session).
    func openSession(_ itemID: Int64) {
        guard let item = item(itemID) else { return }
        let sessionID = startedSessions[itemID] ?? (item.sessionExists ? item.sessionID : 0)
        guard sessionID > 0 else { return }
        actions.open(WorkbenchRoute(projectID: item.workbenchID, pane: .terminal, subjectID: sessionID))
    }

    private func keepSheet(_ draft: CorrectDraft, error: String) {
        var draft = draft
        draft.saving = false
        draft.error = error
        if correcting?.id == draft.id { correcting = draft }
    }

    @discardableResult
    private func save(_ change: WatchmanFeedbackWrite) async -> String? {
        let write = actions.write
        return await save { try await write(change) }.error
    }

    /// Runs one write, then rereads; a failure is the action line, and so is
    /// `notWritten` when the write wrote nothing. `beforeReread` runs once
    /// the write answered. `landed` false: the write failed (no reread);
    /// `error` is this write's line (nil = none).
    @discardableResult
    private func save(
        notWritten: String? = nil, beforeReread: () -> Void = {}, _ write: () async throws -> Bool
    ) async -> (landed: Bool, error: String?) {
        actionError = nil
        mergeErrorItem = nil
        var line: String?
        do {
            if try await write() == false, let notWritten { line = notWritten }
        } catch {
            NSLog("WatchmanJournal: saving feedback: %@", error.localizedDescription)
            line = WatchmanJournalCopy.saveFailed(Self.reason(error))
            // This write's line now: a merge failure that landed meanwhile
            // must not let a read that drops its merge clear it.
            actionError = line
            mergeErrorItem = nil
            return (false, line)
        }
        if let line {
            actionError = line
            mergeErrorItem = nil
        }
        beforeReread()
        await load()
        return (true, line)
    }

    /// Sends the stored correction; the caller has set `.sending`.
    private func deliver(_ item: WatchmanItem, text: String) async {
        let line = WatchmanJournalCopy.correctionLine(item, text: text)
        if item.sessionID > 0 {
            // The held line may go after this journal is gone (its screen
            // closed): the app's store and the write are held, not the journal.
            let store = correctionSends
            let write = actions.write
            let lookFirst = actions.lookFirst
            let delivery = await actions.deliver(line, item.id, item.sessionID) { [weak self] event in
                // As `markSent`: a held line that reached its session drops a reason still waiting for its write.
                if case let .tried(tried) = event, Self.reachedSession(tried) { self?.unstoredProblems[item.id] = nil }
                Self.heldLineTried(event, item: item, store: store, write: write, lookFirst: lookFirst)
            }
            if let sent = sentText(delivery, item.sessionID) {
                sends[item.id] = .done(sent)
                if Self.reachedSession(delivery) { await markSent(item.id) }
                return
            }
        }
        // No live session (or it ended meanwhile): a new one, in the owner's name.
        do {
            let started = try await actions.startSession(item, line)
            startedSessions[item.id] = started
            sends[item.id] = .done(WatchmanJournalCopy.startedSession(started))
            await markSent(item.id)
        } catch {
            NSLog("WatchmanJournal: starting a session for the correction of item %lld: %@", item.id,
                  error.localizedDescription)
            sends[item.id] = .failed(WatchmanJournalCopy.notSent(Self.reason(error)))
        }
    }

    /// The correction reached a session: stored, so a relaunch does not
    /// call it Not sent. A failed write is logged; this run still shows
    /// where it went.
    private func markSent(_ itemID: Int64) async {
        // A reason still waiting for its write would only contradict this send (its CAS sees `correction_sent_at`,
        // which a failed mark below leaves empty).
        unstoredProblems[itemID] = nil
        await Self.markSent(itemID, write: actions.write)
    }

    private static func markSent(
        _ itemID: Int64, write: @Sendable (WatchmanFeedbackWrite) async throws -> Bool
    ) async {
        do {
            _ = try await write(.correctionSent(itemID))
        } catch {
            NSLog("WatchmanJournal: storing that the correction of item %lld was sent: %@", itemID,
                  error.localizedDescription)
        }
    }

    /// A held correction was tried again — into the app's store, so a
    /// journal opened later reads Sent (or Not sent with Retry), never a
    /// Held left over from a screen that closed.
    private static func heldLineTried(
        _ event: SessionLineDelivery.HeldEvent,
        item: WatchmanItem,
        store: WatchmanCorrectionSends,
        write: @escaping @Sendable (WatchmanFeedbackWrite) async throws -> Bool,
        lookFirst: @MainActor (_ sessionID: Int64) -> String?
    ) {
        // Not on a permission prompt anybody can see: only that it waits.
        if event == .eventsLost { store.states[item.id] = .done(WatchmanJournalCopy.waitingForSession(item.sessionID)) }
        guard case let .tried(delivery) = event else { return }
        if let sent = sentText(delivery, sessionID: item.sessionID, lookFirst: lookFirst(item.sessionID)) {
            store.states[item.id] = .done(sent)
            if reachedSession(delivery) { Task { await markSent(item.id, write: write) } }
        } else {
            store.states[item.id] = .failed(WatchmanJournalCopy.notSent(WatchmanJournalCopy.sessionStopped))
        }
    }

    /// This run's send state; else, for a correction stored but never delivered: one written on this Mac is Not
    /// sent with Retry (never sent on its own); a phone's is Sending while the courier may still take it
    /// (`deliverUnsent`), Not sent with Retry once it is older than that or once the courier's stored problem says why.
    private func sendState(_ item: WatchmanItem) -> Send? {
        if let send = sends[item.id] { return send }
        guard item.correctionUnsent else { return nil }
        guard !item.feedbackDevice.isEmpty else { return .failed(WatchmanJournalCopy.notSent(WatchmanJournalCopy.appQuit)) }
        if !item.correctionProblem.isEmpty { return .failed(WatchmanJournalCopy.notSent(item.correctionProblem)) }
        if let at = item.feedbackAt, at >= now().addingTimeInterval(-Self.courierWindow) { return .sending }
        return .failed(WatchmanJournalCopy.notSent(WatchmanJournalCopy.waitedTooLong))
    }

    /// The line is in the session's prompt (submitted, or typed for the
    /// owner's Return), or may have gone (`.unknown`: never offered for a
    /// second send), so it is stamped sent. On the clipboard only, held or
    /// queued it is not: a relaunch shows Not sent with Retry (the owner's).
    private static func reachedSession(_ delivery: SessionLineDelivery.Delivery) -> Bool {
        [.submitted, .ownerReturned, .typed, .returnHeld, .unknown].contains(delivery)
    }

    private func sentText(_ delivery: SessionLineDelivery.Delivery, _ sessionID: Int64) -> String? {
        Self.sentText(delivery, sessionID: sessionID, lookFirst: actions.lookFirst(sessionID))
    }

    /// Where a delivered line went; nil = no session took it.
    private static func sentText(
        _ delivery: SessionLineDelivery.Delivery, sessionID: Int64, lookFirst: String?
    ) -> String? {
        switch delivery {
        case .submitted: WatchmanJournalCopy.sentToSession(sessionID)
        case .typed: WatchmanJournalCopy.typedIntoSession(sessionID, lookFirst: lookFirst)
        case .ownerReturned: WatchmanJournalCopy.ownerReturnedInSession(sessionID)
        case .returnHeld: WatchmanJournalCopy.returnHeldInSession(sessionID)
        case .copied: WatchmanJournalCopy.copiedForSession(sessionID)
        case .held, .queued: WatchmanJournalCopy.heldForSession(sessionID)
        case .unknown: WatchmanJournalCopy.mayHaveReached(sessionID)
        case .noSession: nil
        }
    }

    // MARK: - Why a new session did not start (`Not sent — <reason>`)

    nonisolated static let workbenchesNotLoaded = "the workbenches are not loaded yet"

    nonisolated static func startFailure(_ error: WorkbenchesViewModel.TargetStartError, targetID: Int64) -> String {
        switch error {
        case .notOnBoard: "target #\(targetID) is not on a workbench board"
        case .inProgress: "a session on target #\(targetID) is starting right now"
        case let .failed(message): message
        case let .agentNotFound(agent): "\(agent.displayName) was not found on this Mac"
        case let .unsupportedAgent(kind): "this version cannot start a \(kind) session"
        case .cleaningUp: "the session is being deleted"
        case .closingElsewhere: "the session is being closed from the iPhone"
        case .closedElsewhere: "the session was closed"
        }
    }

    private static func reason(_ error: Error) -> String {
        (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
    }

    /// An item of the nights read, one being decided, or one a session's view shows.
    private func item(_ id: Int64) -> WatchmanItem? {
        snapshot.nights.lazy.flatMap(\.items).first { $0.id == id } ?? snapshot.deciding.first { $0.id == id } ?? known[id]
    }

    // MARK: - Private

    private var shownNight: WatchmanNight? {
        let nights = nights
        return nights.first { $0.date == selectedNight } ?? nights.first { !$0.hasOnlyCommands } ?? nights.first
    }

    /// "Waiting for learning (42%): 3 questions" over the workbenches in
    /// scope, at the least learned one's percent among those a status read
    /// gave (an unknown percent is unknown, not 0; none known: no percent);
    /// the paused line while background AI is paused; nil while nothing
    /// waits.
    private var waitingForLearningLine: String? {
        // Counted by workbench: it says nothing about one session.
        guard session == nil else { return nil }
        let waiting = snapshot.waitingForLearning.filter { scope == nil || $0.key == scope }
        let count = waiting.values.reduce(0, +)
        guard count > 0 else { return nil }
        if backgroundAIPaused { return WatchmanJournalCopy.waitingForLearningPaused }
        let percent = waiting.keys.compactMap { learningPercents[$0] }.min()
        return WatchmanJournalCopy.waitingForLearning(percent: percent, count: count)
    }

    private func isTonight(_ night: WatchmanNight) -> Bool {
        night.date == WatchmanNight.start(of: now(), calendar: calendar)
    }

    /// Tonight with an item still queued or being decided.
    private func isLive(_ night: WatchmanNight) -> Bool {
        isTonight(night) && !night.pending.isEmpty
    }

    private func nightTitle(_ night: WatchmanNight) -> String {
        WatchmanJournalCopy.nightTitle(night.date, now: now(), calendar: calendar)
    }

    private func sureLine(_ item: WatchmanItem) -> Line {
        Line(id: item.id, title: WatchmanJournalCopy.question(item), note: nil, meta: WatchmanJournalCopy.meta(item))
    }

    private func ownerFirstLine(_ item: WatchmanItem) -> Line {
        Line(id: item.id, title: WatchmanJournalCopy.question(item), note: WatchmanJournalCopy.outcome(item),
             meta: WatchmanJournalCopy.place(item, calendar: calendar),
             icon: item.outcome == "superseded" ? Self.supersededIcon : nil)
    }

    private func commandLine(_ item: WatchmanItem) -> Line {
        Line(id: item.id, title: WatchmanJournalCopy.question(item), note: WatchmanJournalCopy.commandNote(item),
             meta: WatchmanJournalCopy.place(item, calendar: calendar))
    }

    private func checkLine(_ item: WatchmanItem) -> Line {
        Line(id: item.id, title: WatchmanJournalCopy.question(item), note: WatchmanJournalCopy.checkLine,
             meta: WatchmanJournalCopy.place(item, calendar: calendar), canMarkDone: true)
    }

    private func waitingCard(_ item: WatchmanItem) -> Card {
        if item.isStall { return stallCard(item) }
        let stop = stop(item)
        return Card(id: item.id, place: WatchmanJournalCopy.place(item, calendar: calendar),
                    question: WatchmanJournalCopy.question(item), badge: nil,
                    reason: WatchmanJournalCopy.waitingReason(item), choice: nil, rationale: nil, precedents: [],
                    meta: WatchmanJournalCopy.meta(item), outcome: nil, handed: item.outcome == "handed",
                    canOpen: item.sessionID > 0 && item.sessionExists, canMarkDone: stop == nil, stop: stop)
    }

    /// A stalled session: titled by the session, the stored reason, Open
    /// session while its row is there and Mark done (it is not a decision:
    /// no OK, no Correct…).
    private func stallCard(_ item: WatchmanItem) -> Card {
        // The waiting card draws `place` as its meta line; `meta` is the
        // decided card's.
        Card(id: item.id, place: WatchmanJournalCopy.stallMeta(item, calendar: calendar),
             question: WatchmanJournalCopy.stallTitle(item), badge: nil,
             reason: WatchmanJournalCopy.stallReason(item), choice: nil, rationale: nil, precedents: [],
             meta: "", outcome: nil, handed: false, stall: true,
             canOpen: item.sessionID > 0 && item.sessionExists, canMarkDone: true)
    }

    func decidedCard(_ item: WatchmanItem) -> Card {
        Card(id: item.id, place: WatchmanJournalCopy.place(item, calendar: calendar),
             question: WatchmanJournalCopy.question(item), badge: item.unsure ? WatchmanJournalCopy.unsureBadge : nil, reason: nil,
             choice: item.choice.isEmpty || item.isAutofinish ? nil : item.choice,
             rationale: item.rationale.isEmpty ? nil : item.rationale,
             precedents: item.precedentIDs.compactMap { snapshot.precedents[$0] },
             meta: WatchmanJournalCopy.meta(item), outcome: WatchmanJournalCopy.outcome(item), handed: false,
             canJudge: item.feedback.isEmpty && !item.isAutofinish && !okPressed.contains(item.id),
             feedbackLine: feedbackLine(item), sendLine: sendLine(item),
             sendFailed: sendState(item).map { if case .failed = $0 { true } else { false } } ?? false,
             canOpen: startedSessions[item.id] != nil || (item.sessionID > 0 && item.sessionExists),
             canUndo: item.canUndo, undoing: undoing.contains(item.id))
    }

    private func feedbackLine(_ item: WatchmanItem) -> String? {
        if item.kind == "relevance", item.ownerDoneAt != nil { return WatchmanJournalCopy.undone }
        switch item.feedback {
        case "ok": return WatchmanJournalCopy.okGiven
        case "corrected": return WatchmanJournalCopy.corrected(item.feedbackText)
        default: return okPressed.contains(item.id) ? WatchmanJournalCopy.okGiven : nil
        }
    }

    private func sendLine(_ item: WatchmanItem) -> String? {
        switch sendState(item) {
        case .sending?: WatchmanJournalCopy.sending
        case let .done(text)?, let .failed(text)?: text
        case nil: nil
        }
    }
}

/// Corrections on their way, app-wide (#2731): every journal instance and
/// each session's Watchman view read and write this one store, so
/// a send outlives the screen that started it and Retry is offered only
/// once it failed.
@MainActor @Observable
final class WatchmanCorrectionSends {
    var states: [Int64: WatchmanJournalViewModel.Send] = [:]
    var startedSessions: [Int64: Int64] = [:]
}

/// Why a correction could not be sent, in words for `Not sent — <reason>`.
struct WatchmanCorrectionError: LocalizedError, Equatable {
    let reason: String
    var errorDescription: String? { reason }
}

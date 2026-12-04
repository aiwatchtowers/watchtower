import Foundation
import GRDB
import WatchtowerCore

/// One decisions list (board #2640): a session's, a target's or the whole
/// workbench's `session_decisions` rows, filtered by who decided and, on
/// the workbench page, by session. View-local (the list's `@StateObject`):
/// nothing here must outlive the screen.
///
/// Live two ways: a GRDB `ValueObservation` sees this process's writes,
/// and — since `record_decision` writes from the agent's
/// `watchtower mcp --workbench` process, which the observation cannot see
/// — a reread every `pollInterval` while the list is on screen (the asks'
/// and the board's pattern). Both publish only what changed.
@MainActor
final class SessionDecisionsViewModel: ObservableObject {
    /// What one read returns: the rows for the current filters, the counts
    /// for the chips and the session picker's entries.
    struct Snapshot: Equatable, Sendable {
        var rows: [SessionDecision]
        var counts: [SessionDecision.DecidedBy: Int]
        var sessions: [SessionDecisionSessionOption]
    }

    nonisolated static let pollInterval: Duration = .seconds(5)

    /// What the list reads; `show(_:)` moves it (the Session tab follows
    /// the selection, the panel the open target).
    @Published private(set) var scope: SessionDecisionScope
    @Published private(set) var rows: [SessionDecision] = []
    /// Per kind of decider, for the chips; under a session pick, that
    /// session's.
    @Published private(set) var counts: [SessionDecision.DecidedBy: Int] = [:]
    /// The workbench list's session picker; empty in the other scopes.
    @Published private(set) var sessions: [SessionDecisionSessionOption] = []
    /// A read succeeded; until then a failed read shows only its error.
    @Published private(set) var loaded = false
    /// The last read failed; the rows are from an earlier one.
    @Published private(set) var loadError: String?
    /// The chip on: nil = All.
    @Published var filter: SessionDecision.DecidedBy? {
        didSet { if filter != oldValue { restartIfRunning() } }
    }
    /// The workbench list's session pick: nil = All sessions.
    @Published var sessionFilter: Int64? {
        didSet { if sessionFilter != oldValue { restartIfRunning() } }
    }

    /// The decision whose Discuss chat this list's place shows instead of
    /// the list; nil = the list. In memory only: the chat itself stays in
    /// the app's chat center (`SessionDecisionDiscussCenter`).
    @Published var discussing: SessionDecision?

    /// The sessions waiting in the Undo window of a session delete
    /// (PROJ-17; `WorkbenchesViewModel.deletingSessionIDs`, set by the
    /// host): their `delete_requested_at` may not be written yet, so they
    /// leave the picker and their rows read as "session removed" from here.
    /// A change (a delete, its Undo) publishes the last read again, with no
    /// database read (a read error stays).
    ///
    /// A session that leaves the set because its delete was committed
    /// (`deletedSessions`) stays hidden until a read made after it shows the
    /// delete (`delete_requested_at` set, or the row gone): the last read
    /// predates it. One restored (a failed write, Undo) shows at once.
    var hiddenSessions: Set<Int64> = [] {
        didSet {
            guard hiddenSessions != oldValue else { return }
            let committed = oldValue.subtracting(hiddenSessions).intersection(deletedSessions)
            revealing = revealing.union(committed).subtracting(hiddenSessions)
            if let lastRead { publish(lastRead) }
            if !committed.isEmpty { readAfterDelete() }
        }
    }
    /// The sessions whose delete write succeeded
    /// (`WorkbenchesViewModel.committedDeletes`); set before
    /// `hiddenSessions` (`hide`).
    var deletedSessions: Set<Int64> = []
    /// Committed deletes still hidden until a read shows them.
    private var revealing: Set<Int64> = []
    /// A read for `revealing` failed or went stale: the next read clears it.
    private var revealOnNextRead = false
    // Cancelled by `show(_:)` and by deinit.
    nonisolated(unsafe) private var revealTask: Task<Void, Never>?

    private let dbPool: DatabasePool
    /// The last read, kept to apply again when `hiddenSessions` changes.
    private var lastRead: Snapshot?
    private let tick: @Sendable (Duration) async -> Void
    // Cancelled by `stop()` and by deinit (the list's view went away).
    nonisolated(unsafe) private var tasks: [Task<Void, Never>] = []

    var total: Int { counts.values.reduce(0, +) }
    var agentCount: Int { counts[.agent] ?? 0 }

    convenience init(dbManager: DatabaseManager, scope: SessionDecisionScope) {
        self.init(dbPool: dbManager.dbPool, scope: scope)
    }

    /// `tick` waits between rereads; tests pass a gate they open.
    init(
        dbPool: DatabasePool,
        scope: SessionDecisionScope,
        tick: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.dbPool = dbPool
        self.scope = scope
        self.tick = tick
    }

    deinit {
        tasks.forEach { $0.cancel() }
        revealTask?.cancel()
    }

    /// The host's hidden sessions: the committed deletes first, so a session
    /// that leaves `hiddenSessions` for a committed delete stays hidden.
    func hide(deleting: Set<Int64>, deleted: Set<Int64>) {
        deletedSessions = deleted
        hiddenSessions = deleting
    }

    /// Reads now and keeps reading while on screen; a second call is a no-op.
    func start() {
        guard tasks.isEmpty else { return }
        restart()
    }

    func stop() {
        tasks.forEach { $0.cancel() }
        tasks = []
    }

    /// Another session or target in the same place: its rows, from All.
    func show(_ scope: SessionDecisionScope) {
        guard scope != self.scope else { return }
        let running = !tasks.isEmpty
        stop()
        self.scope = scope
        revealTask?.cancel()
        revealing = []
        revealOnNextRead = false
        discussing = nil
        filter = nil
        sessionFilter = nil
        apply(Snapshot(rows: [], counts: [:], sessions: []))
        loaded = false
        if running { restart() }
    }

    private func restartIfRunning() {
        guard !tasks.isEmpty else { return }
        restart()
    }

    private func restart() {
        stop()
        let read = Self.reader(scope: scope, filter: filter, sessionFilter: sessionFilter)
        let pool = dbPool
        let tick = tick
        let observation = ValueObservation.tracking(read)
        tasks.append(Task { [weak self] in
            do {
                for try await snapshot in observation.values(in: pool) {
                    guard !Task.isCancelled else { return }
                    self?.apply(snapshot)
                }
            } catch {
                guard !Task.isCancelled else { return }
                self?.fail(error)
            }
        })
        tasks.append(Task { [weak self] in
            while !Task.isCancelled {
                await tick(Self.pollInterval)
                guard !Task.isCancelled else { return }
                do {
                    let snapshot = try await pool.read(read)
                    guard !Task.isCancelled else { return }
                    self?.apply(snapshot)
                } catch {
                    guard !Task.isCancelled else { return }
                    self?.fail(error)
                }
            }
        })
    }

    /// A read that succeeded: published, and the list is loaded with no error.
    private func apply(_ read: Snapshot) {
        lastRead = read
        if revealOnNextRead {
            revealOnNextRead = false
            revealing = []
        }
        guard publish(read) else { return }
        if loadError != nil { loadError = nil }
        if !loaded { loaded = true }
    }

    /// Shows `read` under the hidden sessions; false when a pick reset
    /// rereads instead. Never touches `loaded` or `loadError`: a change of
    /// the hidden sessions republishes the last read, which is no new read.
    @discardableResult
    private func publish(_ read: Snapshot) -> Bool {
        let snapshot = Self.hiding(hiddenSessions.union(revealing), in: read)
        // The picked session was deleted: back to All sessions (its rows
        // stay, as "session removed"); the reset rereads.
        if let picked = sessionFilter, !snapshot.sessions.contains(where: { $0.id == picked }) {
            sessionFilter = nil
            if !tasks.isEmpty { return false }
        }
        if rows != snapshot.rows { rows = snapshot.rows }
        if counts != snapshot.counts { counts = snapshot.counts }
        if sessions != snapshot.sessions { sessions = snapshot.sessions }
        return true
    }

    /// `snapshot` with `hidden` sessions gone: out of the picker, and their
    /// rows without a session title ("session removed").
    nonisolated private static func hiding(_ hidden: Set<Int64>, in snapshot: Snapshot) -> Snapshot {
        guard !hidden.isEmpty else { return snapshot }
        var out = snapshot
        out.sessions.removeAll { hidden.contains($0.id) }
        out.rows = snapshot.rows.map { row in
            guard let id = row.sessionID, hidden.contains(id) else { return row }
            return row.withSessionRemoved()
        }
        return out
    }

    /// A read made after a committed delete: it shows the delete, so the
    /// sessions held for it need no hiding any more. One that fails, or whose
    /// filters changed meanwhile, leaves that to the next read.
    private func readAfterDelete() {
        revealTask?.cancel()
        let key = (scope, filter, sessionFilter)
        let read = Self.reader(scope: scope, filter: filter, sessionFilter: sessionFilter)
        let pool = dbPool
        revealTask = Task { [weak self] in
            do {
                let snapshot = try await pool.read(read)
                guard !Task.isCancelled, let self else { return }
                guard key == (self.scope, self.filter, self.sessionFilter) else {
                    self.revealOnNextRead = true
                    return
                }
                self.revealing = []
                self.apply(snapshot)
            } catch {
                guard !Task.isCancelled, let self else { return }
                self.revealOnNextRead = true
                self.fail(error)
            }
        }
    }

    private func fail(_ error: Error) {
        NSLog("SessionDecisions: reading the decisions: %@", error.localizedDescription)
        loadError = "Could not read the decisions: \(error.localizedDescription)"
    }

    /// One read for the current filters. Under a session pick the counts
    /// are that session's, so the chips match the rows below them.
    nonisolated private static func reader(
        scope: SessionDecisionScope, filter: SessionDecision.DecidedBy?, sessionFilter: Int64?
    ) -> @Sendable (Database) throws -> Snapshot {
        { db in
            var sessions: [SessionDecisionSessionOption] = []
            var countScope = scope
            if case let .workbench(id) = scope {
                sessions = try SessionDecisionQueries.sessions(db, workbenchID: id)
                if let sessionFilter { countScope = .session(sessionFilter) }
            }
            let narrow: Int64? = if case .workbench = scope { sessionFilter } else { nil }
            return Snapshot(
                rows: try SessionDecisionQueries.fetch(db, scope: scope, decidedBy: filter, sessionID: narrow),
                counts: try SessionDecisionQueries.counts(db, scope: countScope),
                sessions: sessions
            )
        }
    }
}

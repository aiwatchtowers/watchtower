import Foundation
import GRDB
import WatchtowerCore

@MainActor
@Observable
final class SidebarCountsViewModel {
    /// The owner-gated track counts (OWNER-01's
    /// `testOwner01GoogleOnlyInstallCountsTracks`). No sidebar badge reads
    /// them since the Tracks tab moved into the Inbox (C1; the root's Track
    /// my threads entry since inbox builder B).
    var updatedTrackCount: Int = 0
    var totalTrackCount: Int = 0
    var unreadDigestCount: Int = 0
    /// Unread Gmail/Jira stream digests — the Digests tab's second feed source.
    var unreadStreamCount: Int = 0
    /// Unread decisions in the ledger (Digests → Decisions tab).
    var unreadDecisionCount: Int = 0
    var recommendationCount: Int = 0
    var activeTaskCount: Int = 0
    var overdueTaskCount: Int = 0
    /// The Inbox badge: Go's New count (`ActionStripViewModel.sidebarBadge`,
    /// the shown folders' `waiting − waitingOlder`) from the latest tower
    /// read that succeeded; before the tower first answers and whenever its
    /// latest read failed, the local count of everything waiting
    /// (`localInboxCount`, no age split) — never 0 for a failure (Home
    /// switches spec, "Inbox badge counts only New").
    var inboxStripCount: Int = 0
    /// The feature ids the owner turned off (AppState's feature
    /// visibility): the Inbox badge counts no Waiting for me while
    /// attention detection is off. A change re-counts — the switch is the
    /// CLI's config write, which no table observation sees.
    var disabledFeatures: Set<String> = [] {
        didSet { if disabledFeatures != oldValue { Task { await refresh() } } }
    }

    /// Pending memory dispute flags — beliefs waiting for the owner's verdict.
    var memoryDisputedCount: Int = 0

    /// 1 while a finished absence recap is still waiting for "I'm caught up",
    /// 0 otherwise — one recap waiting is the whole signal, so this never counts
    /// higher.
    var unacknowledgedRecapCount: Int = 0

    /// The Catch-Up badge. Deliberately NOT an unread-source sum: catch-up is an
    /// on-demand document, and the only thing the tab has to announce is that a
    /// recap is ready to read.
    var catchUpTotalCount: Int { unacknowledgedRecapCount }

    /// The Digests sidebar badge — matches the Digests screen's own tab-header
    /// sum (`DigestListView.tabLabel`): Slack digests + Gmail/Jira stream
    /// digests + unread ledger decisions.
    var digestsBadgeCount: Int {
        unreadDigestCount + unreadStreamCount + unreadDecisionCount
    }

    /// The tables' change signals, one stream per (re)start; seamed so a
    /// test can fail one.
    typealias Changes = @Sendable (DatabasePool) -> AsyncThrowingStream<Void, Error>

    private let dbPool: DatabasePool
    private let changes: Changes
    private let backoff: RestartBackoff
    /// The wait before a restart; seamed so a test reads the pauses.
    private let pause: @Sendable (Duration) async -> Void
    private var observationTask: Task<Void, Never>?
    private var towerBadgeTickTask: Task<Void, Never>?

    /// How often the tower's badge is read with no other trigger, so a row
    /// that ages past 7 days with no write leaves the New count in time.
    static let towerBadgeTick: Duration = .seconds(300)
    /// The wait between two tick reads; seamed so a test drives the ticks.
    @ObservationIgnored var towerBadgeTickSleep: @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }

    init(
        dbPool: DatabasePool,
        changes: @escaping Changes = SidebarCountsViewModel.tableChanges,
        backoff: RestartBackoff = RestartBackoff(),
        pause: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.dbPool = dbPool
        self.changes = changes
        self.backoff = backoff
        self.pause = pause
    }

    /// A view model with its counts loaded and its observation started;
    /// nil when the calling task is cancelled meanwhile (a test's database
    /// going away, board #526).
    static func started(
        dbPool: DatabasePool,
        disabledFeatures: Set<String> = [],
        towerInboxBadge: (@MainActor () async -> Int?)? = nil
    ) async -> SidebarCountsViewModel? {
        guard !Task.isCancelled else { return nil }
        let countsVM = SidebarCountsViewModel(dbPool: dbPool)
        countsVM.disabledFeatures = disabledFeatures
        countsVM.towerInboxBadge = towerInboxBadge
        await countsVM.loadInitial()
        guard !Task.isCancelled else { return nil }
        countsVM.startObserving()
        return countsVM
    }

    /// Loads the counts once and updates the published properties.
    /// Awaiting this guarantees the sidebar badges reflect real DB state before the splash screen hides.
    /// The Inbox badge's first tower read is awaited too, so it is right
    /// before the splash hides when the daemon answers; a link that fails
    /// ends that wait with the failure (the badge shows the local count).
    /// Only this first load waits: `refresh()`, the observation loop and
    /// the tick never await the tower.
    func loadInitial() async {
        apply(await fetch())
        await requestTowerBadge()?.value
    }

    /// Reads the tower's Inbox badge in its own task; the latest request
    /// wins, so an older read that answers late never overwrites a newer
    /// one. A read without an answer (the link failed, the tower is down)
    /// puts the local count back: failed ≠ all-clear, and a stale New count
    /// would hide what aged or arrived meanwhile. Nil without a tower.
    @discardableResult
    func requestTowerBadge() -> Task<Void, Never>? {
        guard let towerInboxBadge else { return nil }
        towerBadgeGeneration += 1
        let generation = towerBadgeGeneration
        let read = Task { [weak self] in
            let badge = await towerInboxBadge()
            guard let self, generation == self.towerBadgeGeneration else { return }
            self.towerBadgeKnown = badge != nil
            self.inboxStripCount = badge ?? self.localInboxCount
        }
        towerBadgeRead = read
        return read
    }

    /// The tower badge read last started (tests await it).
    private(set) var towerBadgeRead: Task<Void, Never>?
    private var towerBadgeGeneration = 0

    /// The Inbox badge from the tower (Go's New count,
    /// `ActionStripViewModel.sidebarBadge`); nil when it did not answer,
    /// which shows the local count until a read succeeds.
    var towerInboxBadge: (@MainActor () async -> Int?)?
    /// While the latest tower read succeeded, the local count never
    /// replaces its badge.
    private var towerBadgeKnown = false
    /// The last local count of everything waiting (`apply`): the badge's
    /// fallback before the tower answers and after a failed read.
    private var localInboxCount = 0

    /// Reloads the counts on demand. The observation below only sees writes made
    /// by THIS process, so a feature that shells out to the CLI (Catch-Up's
    /// `catchup run`) asks for a refresh once its child process is done —
    /// otherwise its badge keeps a stale count until the next in-process write.
    /// The daemon's automation inbox outputs arrive the same way: the
    /// Automations poll asks for a refresh when their unread count moves.
    func refresh() async {
        apply(await fetch())
        // Off this path: a tower that is down or restarting answers only
        // when it comes back or fails (up to 15 s), and must hold back
        // neither the other badges nor whoever awaits this.
        requestTowerBadge()
    }

    /// Begins observing the source tables and refreshes counts on each change.
    /// Idempotent — safe to call after `loadInitial()`. Every value reloads
    /// the counts, the first one too: a write landing between `loadInitial()`
    /// and the observation's start would otherwise be in the skipped first
    /// value and never show. A failed observation (a read error) starts again
    /// after a pause (`RestartBackoff`, board #526), and its first value
    /// reloads what changed meanwhile; before, one error froze the badges
    /// until a relaunch. The pause is back to its first length only after a
    /// change was delivered (a second value of one run): every start
    /// delivers one, so an error right after each start keeps doubling.
    /// The tower's badge is also read every `towerBadgeTick`.
    func startObserving() {
        guard observationTask == nil else { return }
        let tickSleep = towerBadgeTickSleep
        towerBadgeTickTask = Task { [weak self] in
            while !Task.isCancelled {
                await tickSleep(Self.towerBadgeTick)
                guard !Task.isCancelled, let self else { return }
                self.requestTowerBadge()
            }
        }
        let pool = dbPool
        let changes = changes
        let pause = pause
        let initialBackoff = backoff
        observationTask = Task { [weak self] in
            var backoff = initialBackoff
            while !Task.isCancelled {
                do {
                    var values = 0
                    for try await _ in changes(pool) {
                        values += 1
                        if values == 2 { backoff.succeeded() }
                        guard !Task.isCancelled, let self else { return }
                        let counts = await self.fetch()
                        guard !Task.isCancelled else { return }
                        self.apply(counts)
                        // A write here can change what the tower lists (Waiting
                        // for me turned off): its badge is read again too, in
                        // its own task, never holding back the next change.
                        self.requestTowerBadge()
                    }
                    return
                } catch {
                    // Stopped, or the view model is gone: nothing to restart for.
                    guard !Task.isCancelled, self != nil else { return }
                    let wait = backoff.failed()
                    print("SidebarCounts observation error, restarting in \(wait): \(error)")
                    await pause(wait)
                }
            }
        }
    }

    func stopObserving() {
        observationTask?.cancel()
        observationTask = nil
        towerBadgeTickTask?.cancel()
        towerBadgeTickTask = nil
    }

    /// Observe row counts of every source table so any write (including
    /// read_at changes from Catch-Up mark-read on digests) signals a
    /// refresh, starting with one for the start itself.
    nonisolated static func tableChanges(_ pool: DatabasePool) -> AsyncThrowingStream<Void, Error> {
        let observation = ValueObservation.tracking { db -> [Int] in
            // agent_actions, reminders and automation_outputs are the
            // Inbox badge's own sources (inboxStripCount) — before the
            // inbox demolition the badge only ever re-fired because
            // inbox_items/situations happened to be in this list. An
            // output's Done/Dismiss changes no count, but GRDB re-fetches
            // on any write to a tracked table and nothing drops
            // duplicates, so it still refreshes the badge.
            // inbox_items is the badge's Messages term (C1, a message's
            // read_at re-fires it); day_plans is the Day cards' other half;
            // builtin_migrations is the built-in upgrade notices' term (C2);
            // automations is Waiting for me / Needs approval turned on or off.
            let tables = ["tracks", "briefings", "targets", "digests",
                          "stream_digests", "catchup_recaps",
                          "memory_dispute_flags", "ideas",
                          "agent_actions", "reminders", "automation_outputs",
                          "inbox_items", "day_plans", "builtin_migrations", "automations"]
            return tables.map { (try? Int.fetchOne(db, sql: "SELECT COUNT(*) FROM \($0)")) ?? 0 }
        }
        return AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    for try await _ in observation.values(in: pool) {
                        continuation.yield()
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    private struct Counts {
        let updatedTrackCount: Int
        let totalTrackCount: Int
        let unreadDigestCount: Int
        // var (not let): user-independent, so the zero path (no workspace user
        // yet) still surfaces them, like inboxStripCount below.
        var unreadStreamCount: Int
        var unreadDecisionCount: Int
        let recommendationCount: Int
        let activeTaskCount: Int
        let overdueTaskCount: Int
        var inboxStripCount: Int
        var memoryDisputedCount: Int
        var unacknowledgedRecapCount: Int

        static let zero = Self(
            updatedTrackCount: 0,
            totalTrackCount: 0,
            unreadDigestCount: 0,
            unreadStreamCount: 0,
            unreadDecisionCount: 0,
            recommendationCount: 0,
            activeTaskCount: 0,
            overdueTaskCount: 0,
            inboxStripCount: 0,
            memoryDisputedCount: 0,
            unacknowledgedRecapCount: 0
        )
    }

    private func fetch() async -> Counts {
        let disabledFeatures = disabledFeatures
        do {
            return try await dbPool.read { db -> Counts in
                // A ready recap still waiting for "I'm caught up". Computed
                // independently of the current user so the badge works even
                // before a workspace user is resolved, and tolerant of a
                // pre-catchup_recaps schema like the reads below it.
                let hasWaitingRecap = (try? CatchUpQueries.hasUnacknowledgedReady(db)) ?? false
                let waitingRecap = hasWaitingRecap ? 1 : 0
                // The Inbox badge is the tower's (`towerInboxBadge`, after
                // this read). This local count of everything waiting —
                // proposals awaiting the owner and due reminders, no age
                // split — is only its fallback until a tower read succeeds
                // (Home switches spec, "Inbox badge counts only New"),
                // tolerant of a schema predating either table.
                let nowUTC = ISO8601DateFormatter().string(from: Date())
                let stripCount = ((try? AgentActionQueries.awaitingOwnerCount(db)) ?? 0)
                    + ((try? ReminderQueries.dueCount(db, nowUTC: nowUTC)) ?? 0)
                // Memory disputes, tolerant of a pre-memory schema.
                let disputed = (try? MemoryQueries.fetchDisputedCount(db)) ?? 0
                // Digests-tab feed counts, tolerant of a pre-stream/ideas schema.
                // User-independent, so surfaced even before a workspace user.
                let unreadStream = (try? StreamDigestQueries.unreadCount(db)) ?? 0
                let unreadDecision = (try? IdeaQueries.unreadDecisionCount(db)) ?? 0

                let owner = try OwnerQueries.resolve(db)
                guard owner.isKnown else {
                    var zero = Counts.zero
                    zero.unacknowledgedRecapCount = waitingRecap
                    zero.inboxStripCount = stripCount
                    zero.memoryDisputedCount = disputed
                    zero.unreadStreamCount = unreadStream
                    zero.unreadDecisionCount = unreadDecision
                    return zero
                }
                let trackCounts = try TrackQueries.fetchCounts(db)
                let taskCounts = try TargetQueries.fetchCounts(db)

                let recCount: Int
                do {
                    // Channel stats match messages.user_id — only a Slack
                    // owner has any; a Google/Jira-keyed owner gets none.
                    if !owner.slackUserID.isEmpty {
                        let allStats = try ChannelStatsQueries.fetchAll(db, currentUserID: owner.slackUserID)
                        // The same signals as the Statistics screen, so the
                        // badge counts what the screen shows.
                        let signals = try ChannelStatsQueries.fetchValueSignals(db)
                        recCount = ChannelStatsQueries.computeRecommendations(from: allStats, signals: signals).count
                    } else {
                        recCount = 0
                    }
                } catch {
                    print("SidebarCounts recommendations count failed: \(error)")
                    recCount = 0
                }

                return Counts(
                    updatedTrackCount: trackCounts.updated,
                    totalTrackCount: trackCounts.total,
                    unreadDigestCount: try DigestQueries.unreadDigestCount(db),
                    unreadStreamCount: unreadStream,
                    unreadDecisionCount: unreadDecision,
                    recommendationCount: recCount,
                    activeTaskCount: taskCounts.active,
                    overdueTaskCount: taskCounts.overdue,
                    inboxStripCount: stripCount,
                    memoryDisputedCount: disputed,
                    unacknowledgedRecapCount: waitingRecap
                )
            }
        } catch {
            print("SidebarCounts fetch failed: \(error)")
            return .zero
        }
    }

    private func apply(_ c: Counts) {
        updatedTrackCount = c.updatedTrackCount
        totalTrackCount = c.totalTrackCount
        unreadDigestCount = c.unreadDigestCount
        unreadStreamCount = c.unreadStreamCount
        unreadDecisionCount = c.unreadDecisionCount
        recommendationCount = c.recommendationCount
        activeTaskCount = c.activeTaskCount
        overdueTaskCount = c.overdueTaskCount
        localInboxCount = c.inboxStripCount
        if !towerBadgeKnown { inboxStripCount = c.inboxStripCount }
        memoryDisputedCount = c.memoryDisputedCount
        unacknowledgedRecapCount = c.unacknowledgedRecapCount
    }
}

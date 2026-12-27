import AppKit
import Foundation
import GRDB
import Observation
import WatchtowerCore

/// Native-push seam for the session notices (the `WorkbenchNotifying`
/// shape), so the center is testable without `UNUserNotificationCenter`.
protocol SessionAgentNotifying {
    func sendSessionAgentNotice(_ notice: SessionAgentNoticePolicy.Notice)
    func withdrawSessionAgentNotice(identifier: String)
    func withdrawAllSessionAgentNotices()
}

extension NotificationService: SessionAgentNotifying {}

/// What each workbench agent session (Claude Code or Codex) is doing — working,
/// stopped, needing approval, finished, waiting on an ask — as its workbench
/// hooks and tools write it to `terminal_sessions` (board #312, spec
/// 2026-10-03-session-agent-state decision 10; the states of spec
/// 2026-10-03-workbench-session-report §4b). Every workbench agent row is
/// read, live or not, plus the live standalone ones. The writes come from
/// another process, so GRDB observation never fires: a 1 s poll, only while
/// at least one agent session runs here (it follows
/// `TerminalCenter.liveAgentIDs`), and one read on app activation, when the
/// Workbench tab appears and right after an ask is answered — a session that
/// is not live changes in no other way. Owned by `AppState`, so it keeps
/// going with the Workbench tab or the window closed. Never writes: Go is the
/// only writer of those columns. Each change feeds `SessionAgentNoticePolicy`:
/// a session turning to the owner is announced while the app is in the
/// background (decision 12). Its `SessionBackgroundProber` runs the
/// staleness probe of a silent background agent count (#411) — the probe's
/// CLI writes, the center only reads again.
@MainActor
@Observable
final class SessionAgentStateCenter {
    nonisolated static let pollInterval: Duration = .seconds(1)

    /// Keyed by `terminal_sessions.id`: every workbench agent session,
    /// live or not, and the live standalone agent terminals.
    private(set) var statuses: [Int64: SessionAgentStatus] = [:]

    /// Card and banner state, including what the hosted Codex terminal displays.
    /// Input continues to hold on either a hook approval or a visible dialog.
    private(set) var displayStatuses: [Int64: SessionAgentStatus] = [:]
    /// A read has been applied: a session with no status since is not an agent's turn (#3459). False until then, and
    /// while every read failed.
    private(set) var hasRead = false
    @ObservationIgnored private var codexScreens: [SessionHostSessionInfo] = []
    @ObservationIgnored private var screensRead = 0

    /// The DB read, given the live `claude` ids; seamed so a test can count
    /// or fail it.
    typealias Reader = @Sendable ([Int64]) async throws -> [SessionAgentStateRow]

    @ObservationIgnored private let terminalCenter: TerminalCenter
    @ObservationIgnored private let read: Reader
    @ObservationIgnored private let notifier: SessionAgentNotifying
    @ObservationIgnored private let routes: NotificationRouting
    @ObservationIgnored private let notificationCenter: NotificationCenter
    /// The time a resolve judges the background count at; every poll
    /// re-resolves, so a count that ages out shows within a tick, with no
    /// write.
    @ObservationIgnored private let clock: @Sendable () -> Date
    @ObservationIgnored private var notices = SessionAgentNoticePolicy()
    /// nil without a CLI runner: no count is probed, and none shows over.
    @ObservationIgnored private let prober: SessionBackgroundProber?
    /// Whether the app is frontmost, when a banner is not needed. Without an
    /// application object (a test host) nothing is posted.
    @ObservationIgnored var isAppActive: () -> Bool = { NSApp?.isActive ?? true }
    /// Every change of `statuses`, after it is assigned (held ask answers
    /// go once their session leaves a permission prompt). One subscriber.
    @ObservationIgnored var onChange: (() -> Void)?
    /// Every read that succeeded, after its result is published, changed
    /// or not (an answer held because a read failed goes on the next one
    /// that succeeds). One subscriber.
    @ObservationIgnored var onRead: (() -> Void)?
    /// Every resolve of the stored rows — each read, failed or not, and each
    /// change of the live sessions — after `statuses` is published. One
    /// subscriber: `AppState.wireChatQuestionEscalation` hands it to the
    /// `ChatQuestionEscalator`.
    @ObservationIgnored var onResolved: (() -> Void)?
    @ObservationIgnored private let interval: Duration
    @ObservationIgnored private var pollTask: Task<Void, Never>?
    @ObservationIgnored private var activationObserver: NSObjectProtocol?
    @ObservationIgnored private var following = false
    /// The last good read, resolved again whenever liveness changes.
    @ObservationIgnored private(set) var rows: [SessionAgentStateRow] = []
    /// The sessions whose background count the last resolve showed as over
    /// after two failed staleness probes (#411), each with the run and the
    /// report stamp it was judged for; set before `onChange`, so the mobile
    /// hub's fast lane copies it with the statuses. Empty once stopped.
    @ObservationIgnored private(set) var displayOver: [Int64: ShownOverCount] = [:] {
        didSet { if displayOver != oldValue { onDisplayOverChange?(displayOver) } }
    }
    /// Every change of `displayOver` (the Go hub's `desktop_view`,
    /// `HubCenter.follow`). One subscriber.
    @ObservationIgnored var onDisplayOverChange: (([Int64: ShownOverCount]) -> Void)?
    /// Reads overlap (the poll, a refresh): only one started after the last
    /// applied read is applied, so a slow older read never undoes a newer one.
    @ObservationIgnored private var readsStarted = 0
    @ObservationIgnored private var readApplied = 0
    /// A read error is logged once per streak of failures.
    @ObservationIgnored private var failing = false
    /// Every `refresh` read not yet ended (a test seam: `settled`).
    @ObservationIgnored private var refreshes: [Int: Task<Void, Never>] = [:]
    @ObservationIgnored private var refreshesStarted = 0
    /// How the loop waits between reads (tests: a clock they tick by hand;
    /// settable for a center `AppState.initWorkbenches` builds). Read when
    /// the loop starts.
    @ObservationIgnored var sleep: @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }

    init(
        dbPool: DatabasePool,
        terminalCenter: TerminalCenter,
        interval: Duration = SessionAgentStateCenter.pollInterval,
        notifier: SessionAgentNotifying = NotificationService.shared,
        routes: NotificationRouting = NotificationRoutesStore.shared,
        notificationCenter: NotificationCenter = .default,
        read: Reader? = nil,
        clock: @escaping @Sendable () -> Date = { Date() },
        probeRunner: (any CLIRunnerProtocol)? = nil
    ) {
        self.terminalCenter = terminalCenter
        self.interval = interval
        self.notifier = notifier
        self.routes = routes
        self.notificationCenter = notificationCenter
        self.clock = clock
        self.read = read ?? { ids in
            let now = clock()
            return try await Self.rowsWithKeptChanges(unrecorded: {
                await KeptToolChanges.unrecorded(databasePath: dbPool.path, sessionIDs: ids)
            }, rows: {
                try await dbPool.read { try TerminalSessionQueries.fetchAgentStates($0, liveIDs: ids, now: now) }
            })
        }
        prober = probeRunner.map { SessionBackgroundProber(runner: $0) }
        prober?.onSettled = { [weak self] in self?.refresh() }
    }

    /// `rows` with the newest tool change each session's own agent kept (another agent's says nothing of it). Looked for before the read
    /// (a kept change's file goes only after its commit) and after it (a hook
    /// may have kept one meanwhile): the newer counts, as Go's `sessionstate.Load`.
    static func rowsWithKeptChanges(
        unrecorded: () async -> [Int64: [String: Date]], rows read: () async throws -> [SessionAgentStateRow]
    ) async rethrows -> [SessionAgentStateRow] {
        let before = await unrecorded()
        var rows = try await read()
        let after = await unrecorded()
        for index in rows.indices {
            guard let kind = rows[index].kind else { continue }
            rows[index].toolsUnrecordedAt = [before, after].compactMap { $0[rows[index].id]?[kind] }.max()
        }
        return rows
    }

    /// Whether the 1 s loop is running (a test seam).
    var isPolling: Bool { pollTask != nil }

    /// Returns once no `refresh` read and no staleness probe is left, those
    /// a settled probe starts included (a test seam).
    func settled() async {
        while true {
            if let read = refreshes.values.first {
                await read.value
            } else if let probe = prober?.anyInFlight {
                await probe.value
            } else {
                return
            }
        }
    }

    /// Follows the terminal center's live `claude` sessions and app
    /// activation from now on. Banners a previous process left are removed:
    /// no session runs yet.
    func start() {
        guard !following else { return }
        following = true
        notifier.withdrawAllSessionAgentNotices()
        activationObserver = notificationCenter.addObserver(
            forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.refresh() }
        }
        followLiveness()
    }

    /// The app quits: every session stops with it, and so do their banners.
    func withdrawAllNotices() {
        notifier.withdrawAllSessionAgentNotices()
    }

    /// Stops following and cancels every staleness probe in flight (its
    /// child gets SIGTERM).
    func stop() {
        following = false
        pollTask?.cancel()
        pollTask = nil
        prober?.stop()
        displayOver = [:]
        if let activationObserver { notificationCenter.removeObserver(activationObserver) }
        activationObserver = nil
    }

    /// One read now, live session or not: the Workbench tab appeared, or an
    /// ask was answered.
    func refresh() {
        refreshesStarted += 1
        let id = refreshesStarted
        refreshes[id] = Task {
            await poll()
            refreshes[id] = nil
        }
    }

    /// One read of the stored states. Returns whether it succeeded — then
    /// `statuses` is at least as new as this read (a newer read may have
    /// been applied first); after a failure they are the last good read's,
    /// which a caller deciding on a Return must not trust (PROJ-12).
    @discardableResult
    func poll() async -> Bool {
        readsStarted += 1
        let token = readsStarted
        do {
            let screens = await terminalCenter.codexScreenReports()
            let next = try await read(terminalCenter.liveAgentIDs.sorted())
            failing = false
            guard token > readApplied else { return true }
            readApplied = token
            rows = next
            if !hasRead { hasRead = true }
            applyScreens(screens, token: token)
        } catch {
            guard token > readApplied else { return false }
            applyScreens([], token: token)
            if !failing {
                print("[SessionAgentState] read error: \(error.localizedDescription)")
                failing = true
            }
            // The last good read stays, resolved for the sessions live now.
            publishResolved()
            return false
        }
        publishResolved()
        onRead?()
        return true
    }

    /// A failed read expires its screen snapshot. A slower success can still
    /// supply rows but cannot revive a display signal the failure invalidated.
    private func applyScreens(_ screens: [SessionHostSessionInfo], token: Int) {
        guard token > screensRead else { return }
        screensRead = token
        codexScreens = screens
    }

    /// The last good read under the current liveness and run starts: a
    /// session that stopped or started again loses its previous run's hook
    /// state at once, not a read later. Then the counts silent long enough
    /// are probed.
    private func publishResolved() {
        let now = clock()
        let live = terminalCenter.liveAgentIDs
        let startedAt = terminalCenter.startedAt
        let over = prober?.displayOver(rows, liveIDs: live, startedAt: startedAt) ?? []
        displayOver = ShownOverCount.of(over, rows: rows, startedAt: startedAt)
        let next = SessionAgentStatus.resolve(rows, liveIDs: live, startedAt: startedAt, now: now, displayOver: over)
        publish(next, prompts: terminalCenter.codexPermissionPrompts(in: codexScreens))
        prober?.probeDue(rows, statuses: next, startedAt: startedAt, now: now, hostWatched: terminalCenter.hostWatchedIDs)
        onResolved?()
    }

    /// Assigned only on a change, so an unchanged read re-renders nothing;
    /// the change is what the notice policy decides on.
    private func publish(_ next: [Int64: SessionAgentStatus], prompts: [Int64: Bool]) {
        var shown = next
        var controls = next
        for (id, open) in prompts {
            guard let status = next[id] else { continue }
            shown[id] = status.showingCodexPrompt(open)
            if open { controls[id] = shown[id] }
        }
        guard shown != displayStatuses || controls != statuses else { return }
        displayStatuses = shown
        statuses = controls
        onChange?()
        // PROJ-11 on top of the routes: only while the app is inactive. A
        // notice either refuses is consumed (its kinds are the hub's own, so
        // there is nothing to emit).
        let canPost = !isAppActive()
        for action in notices.update(shown, canPost: canPost) {
            switch action {
            case let .post(notice):
                if routes.decision(notice.kind, .mac, now: clock()).deliver { notifier.sendSessionAgentNotice(notice) }
            case let .withdraw(identifier): notifier.withdrawSessionAgentNotice(identifier: identifier)
            }
        }
    }

    /// Starts the loop while an agent session is live and ends it when the
    /// last one stops, re-armed on every change of the live set.
    private func followLiveness() {
        guard following else { return }
        let live = withObservationTracking {
            terminalCenter.liveAgentIDs
        } onChange: { [weak self] in
            Task { @MainActor in self?.followLiveness() }
        }
        // A Restart never shows the previous run's state while other
        // sessions keep the loop going, and an exit turns the dot into a
        // ring without waiting for a read.
        publishResolved()
        if live.isEmpty {
            pollTask?.cancel()
            pollTask = nil
            return
        }
        if pollTask == nil {
            pollTask = Task { [weak self, interval, sleep] in
                while !Task.isCancelled {
                    guard let self else { return }
                    await self.poll()
                    await sleep(interval)
                }
            }
        }
    }
}

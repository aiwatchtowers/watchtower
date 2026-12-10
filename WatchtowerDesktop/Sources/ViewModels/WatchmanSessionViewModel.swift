import Foundation
import Observation
import WatchtowerCore

/// A session's Watchman view (spec 2026-12-09-watchman-mode §4, D6/D7/D12):
/// the goal's side panel and its drill-ins, Progress in the main area, and
/// the decisions the chat and the panel offer OK and Correct… on. It reads;
/// OK and Correct… go through the app's journal (`WatchmanFeedbackQueries`,
/// first write wins), the goal's edits through `WatchmanCenter` (CAS on its
/// revision).
@MainActor
@Observable
final class WatchmanSessionViewModel {
    enum Phase: Equatable {
        case loading
        /// No goal: a phase-2 hand-over, or the target is gone.
        case legacy
        case failed(String)
        case ready
    }

    /// The side panel: the status, or one row's drill-in.
    enum Route: Equatable {
        case status
        case criterion(Int64)
        case decision(Int64)
        case task(Int64)
    }

    /// What the view reaches outside itself; tests pass their own.
    struct Deps {
        var read: @Sendable (_ session: Int64) async throws -> WatchmanSessionSnapshot?
        var progress: @MainActor (_ workbench: Int64, _ session: Int64) async -> Result<WatchmanProgress, WatchmanCenter.EditProblem>
        /// OK on a decision; nil once stored, else the line to show.
        var ok: @MainActor (_ item: WatchmanItem) async -> String?
        var correct: @MainActor (_ item: WatchmanItem) -> Void
        var tick: @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
        var now: () -> Date = Date.init
        var calendar: Calendar = .current
    }

    /// The panel is reread this often: the judge, the daemon and the phone write it.
    nonisolated static let interval: Duration = .seconds(2)
    /// Progress runs the CLI: at most this often unless the goal moved.
    nonisolated static let progressEvery = 15

    let sessionID: Int64
    private(set) var phase: Phase = .loading
    private(set) var snapshot: WatchmanSessionSnapshot?
    /// A reread failed while the goal was on screen.
    private(set) var stale = false
    private(set) var route: Route = .status
    private(set) var showsProgress = false
    private(set) var progress: WatchmanProgress?
    private(set) var progressError: String?
    private(set) var progressLoading = false
    /// The chat message "In chat ›" scrolls to.
    var focusMessage: Int64?
    /// A decision's OK refused or not saved, by item.
    private(set) var feedbackLines: [Int64: String] = [:]
    private(set) var savingOK: Set<Int64> = []

    /// Looks at the goal's chat again (the daemon's notes, the phone's turns): after a change of the goal, and every
    /// `followEvery` ticks. Set by the view once the chat is open.
    @ObservationIgnored var follow: (@MainActor () async -> Void)?
    nonisolated static let followEvery = 5

    @ObservationIgnored private let deps: Deps
    @ObservationIgnored private var reads = 0
    @ObservationIgnored private var ticks = 0
    @ObservationIgnored private var progressInFlight = false

    init(sessionID: Int64, deps: Deps) {
        self.sessionID = sessionID
        self.deps = deps
    }

    var calendar: Calendar { deps.calendar }
    var now: Date { deps.now() }
    var panel: WatchmanGoalPanel? { snapshot?.panel }
    var isReached: Bool { panel?.reachedAt != nil }
    var judgeTrouble: WatchmanGoalPanel.JudgeTrouble? { panel?.judgeTrouble(now: deps.now(), calendar: deps.calendar) }

    // MARK: - Reads

    /// Reads the goal; the first read decides the look.
    func load() async {
        reads += 1
        let number = reads
        let session = sessionID
        do {
            let read = try await deps.read(session)
            guard number == reads else { return }
            stale = false
            apply(read)
        } catch {
            guard number == reads else { return }
            NSLog("WatchmanSessionViewModel: reading session %lld: %@", session, error.localizedDescription)
            if phase == .ready { stale = true } else { phase = .failed(WatchmanSessionCopy.readFailed) }
        }
    }

    /// Follows the goal while the view is on screen: the panel every
    /// `interval`, Progress when the goal moved or every `progressEvery` ticks.
    func watch() async {
        await load()
        await readProgress()
        while !Task.isCancelled {
            do { try await deps.tick(Self.interval) } catch { return }
            guard !Task.isCancelled else { return }
            let before = snapshot
            await load()
            ticks += 1
            let moved = snapshot != before
            if moved || ticks.isMultiple(of: Self.progressEvery) { await readProgress() }
            if moved || ticks.isMultiple(of: Self.followEvery) { await follow?() }
        }
    }

    /// One Progress read at a time; a failure keeps the last good one.
    func readProgress() async {
        guard let panel, let workbench = panel.workbenchID, !progressInFlight else { return }
        progressInFlight = true
        progressLoading = progress == nil
        defer {
            progressInFlight = false
            progressLoading = false
        }
        switch await deps.progress(workbench, sessionID) {
        case let .success(read):
            progress = read
            progressError = nil
        case let .failure(problem):
            progressError = problem.line
        }
    }

    private func apply(_ read: WatchmanSessionSnapshot?) {
        guard let read else {
            snapshot = nil
            route = .status
            showsProgress = false
            phase = .legacy
            return
        }
        if read != snapshot { snapshot = read }
        phase = .ready
        // A row gone under an open drill-in (the goal edited elsewhere, the decision out of the list): back to status.
        if !routeExists(route) { route = .status }
    }

    private func routeExists(_ route: Route) -> Bool {
        switch route {
        case .status: true
        case let .criterion(id): criterion(id) != nil
        case let .decision(id): decision(id) != nil
        case let .task(id): task(id) != nil
        }
    }

    // MARK: - Rows

    func criterion(_ id: Int64) -> WatchmanGoalPanel.Criterion? { panel?.criteria.first { $0.id == id } }
    func decision(_ id: Int64) -> WatchmanItem? { snapshot?.decisions.items.first { $0.id == id } }
    func task(_ id: Int64) -> WatchmanProgress.Item? { progress?.items.first { $0.targetID == id } }

    /// The tasks the panel lists: Progress's, once read.
    var tasks: [WatchmanProgress.Item] { progress?.items ?? [] }

    /// "Agent: running tests · …" over the composer: this session's task, when Go knows what it does.
    var liveLine: String? {
        progress?.items.first { $0.sessionID == sessionID }.flatMap { WatchmanSessionCopy.liveLine($0.now) }
    }

    /// A decision OK and Correct… are offered on: a real choice, not yet answered.
    func offersFeedback(_ item: WatchmanItem) -> Bool {
        item.isJudgeable && item.feedback.isEmpty && !item.isAutofinish
    }

    /// Decisions handed to the owner and not settled: the report's "Left for you".
    var leftForOwner: [WatchmanItem] {
        (snapshot?.decisions.items ?? []).filter {
            ["parked", "handed", "owner_first"].contains($0.outcome) && $0.ownerDoneAt == nil
        }
    }

    // MARK: - Navigation

    func open(_ route: Route) {
        guard routeExists(route) else { return }
        self.route = route
    }

    func back() { route = .status }

    func openProgress() {
        showsProgress = true
        Task { await readProgress() }
    }

    func closeProgress() { showsProgress = false }

    // MARK: - Feedback

    func ok(_ item: WatchmanItem) async {
        guard offersFeedback(item), savingOK.insert(item.id).inserted else { return }
        defer { savingOK.remove(item.id) }
        if let line = await deps.ok(item) {
            feedbackLines[item.id] = line
        } else {
            feedbackLines[item.id] = nil
            await load()
        }
    }

    func correct(_ item: WatchmanItem) {
        guard offersFeedback(item) else { return }
        feedbackLines[item.id] = nil
        deps.correct(item)
    }
}

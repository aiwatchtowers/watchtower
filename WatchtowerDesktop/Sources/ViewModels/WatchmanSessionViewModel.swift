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
        /// One the owner said in the chat (`session_decisions`).
        case ownerDecision(Int64)
        case task(Int64)
    }

    /// What the view reaches outside itself; tests pass their own.
    struct Deps {
        var read: @Sendable (_ session: Int64) async throws -> WatchmanSessionSnapshot?
        /// Progress of the goal on `target`: the session's own, or an ancestor's it inherits.
        var progress: @MainActor (_ workbench: Int64, _ session: Int64, _ target: Int64)
            async -> Result<WatchmanProgress, WatchmanCenter.EditProblem>
        /// OK on a decision; nil once stored, else the line to show.
        var ok: @MainActor (_ item: WatchmanItem) async -> String?
        var correct: @MainActor (_ item: WatchmanItem) -> Void
        /// Writes the merge rule of the goal on a target.
        var setMergeCap: @MainActor (_ target: Int64, _ cap: WatchmanMergeCap) async -> WatchmanCenter.MergeSave
            = { _, _ in .notSaved }
        /// Whether any view is saving the merge rule of the goal on a target.
        var isSavingMerge: @MainActor (_ target: Int64) -> Bool = { _ in false }
        /// One item by id: a decision clicked in the chat can be older than the panel's list.
        var item: @Sendable (_ id: Int64) async throws -> WatchmanItem? = { _ in nil }
        var tick: @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
        var now: () -> Date = Date.init
        var calendar: Calendar = .current
    }

    /// The panel is reread this often: the judge, the daemon and the phone write it.
    nonisolated static let interval: Duration = .seconds(2)
    /// Progress runs the CLI: at most this often unless the goal moved.
    nonisolated static let progressEvery = 15

    /// Another one once the goal's view moves there (`move`).
    private(set) var sessionID: Int64
    private(set) var phase: Phase = .loading
    private(set) var snapshot: WatchmanSessionSnapshot?
    /// A reread failed while the goal was on screen.
    private(set) var stale = false
    private(set) var route: Route = .status
    private(set) var showsProgress = false
    private(set) var progress: WatchmanProgress?
    private(set) var progressError: String?
    private(set) var progressLoading = false
    /// The panel's long lists: kept here, so a drill-in and back, or a move, leaves them as they were.
    var folds = WatchmanPanelFolds()
    /// The chat message "In chat ›" scrolls to.
    var focusMessage: Int64?
    /// A decision's OK refused or not saved, by item.
    private(set) var feedbackLines: [Int64: String] = [:]
    /// The merging menu, open for the goal with this target.
    struct MergeMenu: Identifiable, Equatable { let id: Int64 }

    /// Closed when the panel moves to another goal: a choice is only for the goal the menu was opened for.
    var mergeMenu: MergeMenu?
    /// The last choice in the merging menu, not saved, on the goal shown.
    private var unsavedMerge: WatchmanMergeCap?
    var mergeError: String? { unsavedMerge == nil ? nil : WatchmanSessionCopy.mergingNotSaved }
    /// Goals whose choice made here is not read back yet.
    private var savedHere: Set<Int64> = []
    /// A choice for the goal shown is being saved, by this view or another one: the menu takes no other.
    var isSavingMerge: Bool {
        guard let target = panel?.targetID else { return false }
        return savedHere.contains(target) || deps.isSavingMerge(target)
    }
    /// Decisions OK'd in this view, from the press on: the chat and the panel hold their own copies of a decision,
    /// and a copy not reread yet must not offer OK again. A refused or failed save takes the id out; a stored OK is
    /// never taken back, so it stays.
    private var okPressed: Set<Int64> = []
    /// A decision opened by id that neither list holds (an older line of
    /// the chat), reread with the panel while its drill-in is open.
    private(set) var opened: WatchmanItem?

    /// Looks at the goal's chat again (the daemon's notes, the phone's turns): after a change of the goal, and every
    /// `followEvery` ticks. Each view over the model (two windows on one session share it) has its own, by its token.
    private struct Follow {
        weak var chat: AnyObject?
        let look: @MainActor () async -> Void
    }

    @ObservationIgnored private var follows: [UUID: Follow] = [:]
    /// Some view over the model has its chat open.
    var isFollowed: Bool { !follows.isEmpty }
    nonisolated static let followEvery = 5

    @ObservationIgnored private var deps: Deps
    @ObservationIgnored private var reads = 0
    @ObservationIgnored private var ticks = 0
    @ObservationIgnored private var progressInFlight = false
    @ObservationIgnored private var progressWaiters: [CheckedContinuation<Void, Never>] = []
    /// Moves on every navigation: a decision read that comes back after the owner opened another one, or went back,
    /// is dropped.
    @ObservationIgnored private var selection = 0

    init(sessionID: Int64, deps: Deps) {
        self.sessionID = sessionID
        self.deps = deps
    }

    /// The goal's view goes on in `session`: everything on screen belongs to the goal and stays. A read of the
    /// session before it is dropped.
    func move(to session: Int64, deps: Deps) {
        sessionID = session
        self.deps = deps
        reads += 1
    }

    /// The view `view` has `chat` open; `look` looks at it again. It takes the place of the view's earlier one.
    func follow(_ chat: AnyObject, by view: UUID, look: @escaping @MainActor () async -> Void) {
        follows[view] = Follow(chat: chat, look: look)
    }

    /// The view closed its chat; the other views' stay.
    func unfollow(by view: UUID) { follows[view] = nil }

    /// One look at each open chat, once however many views show it.
    private func lookAtChats() async {
        var seen: Set<ObjectIdentifier> = []
        let open = follows.values.compactMap { follow in follow.chat.map { (chat: $0, look: follow.look) } }
        for follow in open where seen.insert(ObjectIdentifier(follow.chat)).inserted { await follow.look() }
    }

    var calendar: Calendar { deps.calendar }
    var now: Date { deps.now() }
    var panel: WatchmanGoalPanel? { snapshot?.panel }
    var isReached: Bool { panel?.reachedAt != nil }
    var judgeFailing: Bool { panel?.judgeFailing ?? false }

    // MARK: - Reads

    /// Reads the goal; the first read decides the look.
    func load() async {
        reads += 1
        let number = reads
        let session = sessionID
        do {
            let read = try await deps.read(session)
            // Taken together right before the reread: which decision it rereads and the navigation it belongs to.
            let (held, chosen) = (opened, selection)
            let older = try await reread(held)
            guard number == reads else { return }
            stale = false
            // The owner opened another decision, or went back, while it was reread — or a read of another one
            // landed meanwhile: theirs stands.
            if chosen == selection, opened?.id == held?.id { opened = older }
            apply(read)
        } catch {
            guard number == reads, !Task.isCancelled else { return }
            NSLog("WatchmanSessionViewModel: reading session %lld: %@", session, error.localizedDescription)
            if phase == .ready { stale = true } else { phase = .failed(WatchmanSessionCopy.readFailed) }
        }
    }

    /// Follows the goal while the view is on screen: the panel every
    /// `interval`, Progress when the goal moved or every `progressEvery` ticks.
    func watch() async {
        await load()
        // After a move the view that left may still be in a read of its own, which it drops.
        _ = await rereadProgress()
        while !Task.isCancelled {
            do { try await deps.tick(Self.interval) } catch { return }
            guard !Task.isCancelled else { return }
            let before = snapshot
            await load()
            ticks += 1
            let moved = snapshot != before
            // The chat first: Progress runs the CLI, and a decision judged meanwhile would keep its buttons until then.
            if moved || ticks.isMultiple(of: Self.followEvery) { await lookAtChats() }
            if moved || ticks.isMultiple(of: Self.progressEvery) { await readProgress() }
        }
    }

    /// One Progress read at a time, of the goal the panel shows; a failure
    /// keeps the last good one. A read that comes back after the panel moved
    /// to another goal — another target, workbench or goal revision — is
    /// dropped, and the shown goal read instead.
    func readProgress() async {
        guard !progressInFlight else { return }
        progressInFlight = true
        defer {
            progressInFlight = false
            progressLoading = false
            let waiters = progressWaiters
            progressWaiters = []
            waiters.forEach { $0.resume() }
        }
        while let panel, let workbench = panel.workbenchID {
            let target = panel.targetID
            let revision = panel.revision
            progressLoading = progress == nil
            let result = await deps.progress(workbench, sessionID, target)
            // The view left the screen and the CLI was stopped: no answer about the goal, which another view may show.
            guard !Task.isCancelled else { return }
            guard let now = self.panel, now.targetID == target, now.workbenchID == workbench, now.revision == revision
            else { continue }
            switch result {
            case let .success(read):
                progress = read
                progressError = nil
            case let .failure(problem):
                progressError = problem.line
            }
            return
        }
    }

    /// Reads Progress after a press on a blocked task: a read already under way may hold the state from before it, so
    /// that one ends first. The line of a failed read; nil once read.
    func rereadProgress() async -> String? {
        while progressInFlight { await withCheckedContinuation { progressWaiters.append($0) } }
        await readProgress()
        return progressError
    }

    /// The item `held` as it is now; nil when it is gone (or none was held).
    private func reread(_ held: WatchmanItem?) async throws -> WatchmanItem? {
        guard let held else { return nil }
        return try await deps.item(held.id)
    }

    private func apply(_ read: WatchmanSessionSnapshot?) {
        guard let read else {
            snapshot = nil
            unsavedMerge = nil
            mergeMenu = nil
            route = .status
            showsProgress = false
            phase = .legacy
            return
        }
        if read.panel.targetID != snapshot?.panel.targetID {
            // Another goal on screen (an ancestor's reached, the session moved): the old one's tasks are not its.
            progress = nil
            progressError = nil
            unsavedMerge = nil
            mergeMenu = nil
            folds = WatchmanPanelFolds()
        }
        // Its reply was lost, but the rule was stored.
        if read.panel.mergeCap == unsavedMerge { unsavedMerge = nil }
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
        case let .ownerDecision(id): ownerDecision(id) != nil
        // The goal's own row stays open once it is held no more: its detail says how the press ended.
        case let .task(id): task(id) != nil || id == panel?.targetID
        }
    }

    // MARK: - Rows

    func criterion(_ id: Int64) -> WatchmanGoalPanel.Criterion? { panel?.criteria.first { $0.id == id } }
    func decision(_ id: Int64) -> WatchmanItem? {
        snapshot?.decisions.items.first { $0.id == id } ?? snapshot?.waiting.first { $0.id == id }
            ?? opened.flatMap { $0.id == id ? $0 : nil }
    }
    func ownerDecision(_ id: Int64) -> SessionDecision? { snapshot?.decisions.owner.first { $0.id == id } }
    func task(_ id: Int64) -> WatchmanProgress.Item? {
        progress?.items.first { $0.targetID == id } ?? heldGoal.flatMap { $0.targetID == id ? $0 : nil }
    }

    /// The goal's own target as a row in work, when it is held and has no tasks.
    var heldGoal: WatchmanProgress.Item? {
        guard let progress, let block = progress.block else { return nil }
        return .init(goal: progress.targetID, title: panel?.goal ?? "", block: block)
    }

    /// What the panel lists of Progress; nil until it was read.
    var plan: WatchmanPanelPlan? { progress.map { WatchmanPanelPlan($0, goal: heldGoal, now: now, calendar: calendar) } }

    /// The tasks the panel lists: Progress's, once read.
    var tasks: [WatchmanProgress.Item] { progress?.items ?? [] }

    /// "Agent: running tests · …" over the composer: this session's task, or the goal's target itself
    /// when the session works there (no task, in no total), when Go knows what it does.
    var liveLine: String? {
        guard let progress else { return nil }
        let now = progress.items.first { $0.sessionID == sessionID }?.now
            ?? (progress.rootSessionID == sessionID ? progress.rootNow : nil)
        return now.flatMap(WatchmanSessionCopy.liveLine)
    }

    /// A decision OK and Correct… are offered on: a real choice, not yet answered.
    func offersFeedback(_ item: WatchmanItem) -> Bool {
        item.isJudgeable && item.feedback.isEmpty && !item.isAutofinish && !isOKd(item)
    }

    /// The owner's OK stands on it, from the press on: a refused or failed save takes it back.
    func isOKd(_ item: WatchmanItem) -> Bool {
        item.feedback == "ok" || (item.feedback.isEmpty && okPressed.contains(item.id))
    }

    /// What waits for the owner under the goal (parked, handed back, a failed step): the report's "Left for you".
    var leftForOwner: [WatchmanItem] { snapshot?.waiting ?? [] }

    // MARK: - Navigation

    /// Returns the read of a decision neither list holds, so a test can wait for it; nil when nothing is read.
    @discardableResult
    func open(_ route: Route) -> Task<Void, Never>? {
        selection += 1
        if case let .decision(id) = route, decision(id) == nil {
            let chosen = selection
            let goal = panel?.targetID
            return Task { await openDecision(id, chosen: chosen, goal: goal) }
        }
        guard routeExists(route) else { return nil }
        if route != .decision(opened?.id ?? 0) { opened = nil }
        self.route = route
        return nil
    }

    /// Opens decision `id` that neither list holds, read by its id; one gone
    /// (or not read) opens nothing, and so does a read that comes back after
    /// another navigation (`chosen`) or on another goal.
    private func openDecision(_ id: Int64, chosen: Int, goal: Int64?) async {
        do {
            let read = try await deps.item(id)
            guard chosen == selection, goal == panel?.targetID, let item = read else { return }
            opened = item
            route = .decision(id)
        } catch {
            NSLog("WatchmanSessionViewModel: reading decision %lld: %@", id, error.localizedDescription)
        }
    }

    /// A notice's press (#1397): the task's detail, with its block read again. The task may be newer than the Progress
    /// on screen, so it opens after that read at the latest; not when the owner went elsewhere meanwhile. False: it is
    /// not here, or that read failed and the old Progress does not say what holds it, so the Board is to show it.
    func reveal(task id: Int64) async -> Bool {
        open(.task(id))
        let chosen = selection
        let failed = await rereadProgress() != nil
        guard chosen == selection else { return true }
        if failed, progress?.items.first(where: { $0.targetID == id })?.block == nil { return false }
        open(.task(id))
        return routeExists(.task(id))
    }

    func back() {
        selection += 1
        route = .status
        opened = nil
    }

    func openProgress() {
        showsProgress = true
        Task { await readProgress() }
    }

    func closeProgress() { showsProgress = false }

    // MARK: - Merging

    func openMergeMenu(on target: Int64) {
        guard panel?.targetID == target else { return }
        mergeMenu = MergeMenu(id: target)
    }

    /// Saves the owner's choice for the goal on `target`, the one the menu was opened for, whatever the panel shows by
    /// now. The row says only what the database holds, never the choice before it: Watchman may have narrowed the rule
    /// meanwhile.
    func setMergeCap(_ cap: WatchmanMergeCap, on target: Int64) async {
        guard savedHere.insert(target).inserted else { return }
        defer { savedHere.remove(target) }
        if panel?.targetID == target { unsavedMerge = nil }
        let result = await deps.setMergeCap(target, cap)
        await load()
        // A lost reply of a rule that was stored is no failure; another goal on screen has none to show.
        if result == .notSaved, let panel, panel.targetID == target, panel.mergeCap != cap { unsavedMerge = cap }
    }

    func dismissMergeError() { unsavedMerge = nil }

    // MARK: - Feedback

    func ok(_ item: WatchmanItem) async {
        guard offersFeedback(item) else { return }
        okPressed.insert(item.id)
        feedbackLines[item.id] = nil
        let line = await deps.ok(item)
        feedbackLines[item.id] = line
        if line == nil {
            await load()
        } else {
            okPressed.remove(item.id)
        }
        // The chat has its own copy of the decision, and `watch` sees no move after the reread above.
        await lookAtChats()
    }

    func correct(_ item: WatchmanItem) {
        guard offersFeedback(item) else { return }
        feedbackLines[item.id] = nil
        deps.correct(item)
    }
}

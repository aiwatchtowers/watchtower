import Foundation
import GRDB
import Network
import Observation
import OSLog
import WatchtowerCore

private let log = Logger(subsystem: Constants.bundleID, category: "automation-push")

/// Starts the owner-only verb that brings approved recipes to the default
/// branch (`automations push`) and reads what became of each
/// (`automations git-status`). It never runs git and never writes the
/// database: Go does, and the daemon starts neither verb.
///
/// `automation_pushes` is the only truth. Nothing here is on disk, so a next
/// launch works from the rows alone: its first run retries everything that
/// can be retried.
///
/// One lane: no two pushes go at the same time, nor do two status reads. Only
/// a choice is recorded beside a push. Another process (a terminal) may hold
/// the queue all the same; Go then answers `busy`, which is no error.
@MainActor
@Observable
final class AutomationPushCenter {
    static let pollInterval: Duration = .seconds(3)
    /// How often a visible Automations page reads the statuses: a pull or a
    /// checkout in a terminal changes neither the queue nor the index.
    static let pageInterval: Duration = .seconds(15)
    /// What the next automatic run waits after one that failed, found the
    /// queue busy, or left a due row due; the last step repeats.
    static let brakeSteps: [TimeInterval] = [30, 120, 600, 1800]
    static let choiceNotSaved = "Watchtower is stopping or starting, so your choice may not be saved. Check the recipe, then try again."
    static let confirmNotServed = "Watchtower could not set up its confirmation window, so recipes are not pushed until you quit and reopen it."
    static let stillAtWork = "Watchtower is still working on this recipe. Try again when it is done."

    /// The last statuses read, by recipe path.
    private(set) var statuses: [String: RecipeGitStatus] = [:]
    /// The statuses were read once, so a path without one has none.
    private(set) var hasRead = false
    /// The last read of the statuses failed, so what they say may be over.
    private(set) var statusReadFailed = false
    /// Paths with a press under way.
    private(set) var acting: Set<String> = []
    /// The refusal or failure of the owner's last press first: a later read
    /// that works must not hide it before he saw it.
    var lastError: String? { cannotStart ?? pressedAgainError ?? pressFailure?.message ?? runError ?? queueError ?? readError }
    /// What to say above the list: what belongs to no recipe, and a press
    /// whose recipe has no banner to say it under.
    var pageError: String? {
        let homeless = pressFailure.flatMap { statuses[$0.path]?.banner == nil ? $0.message : nil }
        return cannotStart ?? homeless ?? runError ?? queueError ?? readError
    }

    /// Why the app does not start the center, for the owner; nil when it may.
    var cannotStart: String?
    private var pressFailure: PressFailure?
    /// The recipe pressed again during its own press; it is said only while
    /// that press lasts.
    private var pressedAgain: String?
    private var pressedAgainError: String? { pressedAgain.map(acting.contains) == true ? Self.stillAtWork : nil }
    private var runError: String?
    private var queueError: String?
    private var readError: String?
    /// The lane: an automatic run or a press's push.
    private var lane: Task<Void, Never>?
    private var reading: Task<Void, Never>?

    var isPushing: Bool { lane != nil }
    var isReading: Bool { reading != nil }
    var isStarted: Bool { active }
    /// The visible page's own reads are on.
    var readsForThePage: Bool { pageVisible && onScreen }

    /// A press that failed, until its recipe moves on: saved again or pushed.
    private struct PressFailure {
        let path: String
        let message: String
        var generation: Int64?
    }

    private enum Run: Equatable {
        case due, retryNow
        /// A press Go answered `busy`: it did nothing, so the press is still owed.
        case path(String)
    }

    @ObservationIgnored private let dbPool: DatabasePool
    @ObservationIgnored private let cli: AutomationsCLI
    @ObservationIgnored private let notifier: AutomationPushNotifier
    @ObservationIgnored private let network: @MainActor () -> AsyncStream<Bool>
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let sleep: (Duration) async -> Void

    @ObservationIgnored private var active = false
    /// Started, and the children of an earlier start are gone.
    @ObservationIgnored private var ready = false
    @ObservationIgnored private var quitting = false
    /// Changes with every start and stop: work of an earlier one that comes
    /// back touches nothing.
    @ObservationIgnored private var epoch = 0
    @ObservationIgnored private var loop: Task<Void, Never>?
    @ObservationIgnored private var networkWatch: Task<Void, Never>?
    @ObservationIgnored private var pageLoop: Task<Void, Never>?
    /// What a stop left finishing.
    @ObservationIgnored private var ending: Task<Void, Never>?

    @ObservationIgnored private var queue: AutomationPushQueries.Snapshot?
    @ObservationIgnored private var wantsRetryNow = false
    /// Choices being recorded, by path; outside the lane.
    @ObservationIgnored private var choices: [String: Task<String?, Never>] = [:]
    @ObservationIgnored private var postponed: [String] = []
    @ObservationIgnored private var skipsBrake = false
    @ObservationIgnored private var brakeUntil: Date?
    @ObservationIgnored private var brakeLevel = 0
    /// A refusal from the last session is announced only when the launch run
    /// did not settle it.
    @ObservationIgnored private var launchRunEnded = false
    @ObservationIgnored private var wasOffline = false
    @ObservationIgnored private var pageVisible = false
    /// A window of the app is on screen: a page behind a hidden or minimised
    /// one stays mounted.
    @ObservationIgnored private var onScreen = true
    @ObservationIgnored private var readAgain = false

    init(
        dbPool: DatabasePool,
        cli: AutomationsCLI,
        notifier: AutomationPushNotifier,
        network: @escaping @MainActor () -> AsyncStream<Bool> = AutomationPushCenter.networkSignal,
        now: @escaping () -> Date = Date.init,
        sleep: @escaping (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.dbPool = dbPool
        self.cli = cli
        self.notifier = notifier
        self.network = network
        self.now = now
        self.sleep = sleep
    }

    // MARK: - Life

    /// A no-op while started, and once the app quits (`quitGivenUp`).
    func start() {
        guard !active, !quitting else { return }
        active = true
        epoch += 1
        let epoch = epoch, ending = ending, sleep = sleep
        queue = nil
        wantsRetryNow = true
        skipsBrake = false
        brakeUntil = nil
        brakeLevel = 0
        launchRunEnded = false
        wasOffline = false
        loop = Task { [weak self] in
            await ending?.value
            self?.becomeReady(epoch)
            while !Task.isCancelled {
                await self?.tick(epoch)
                await sleep(Self.pollInterval)
            }
        }
    }

    /// Ends the loop and asks a running child to stop; `stopForQuit` also
    /// waits for it.
    func stop() {
        guard active else { return }
        active = false
        ready = false
        epoch += 1
        let left = [lane, reading].compactMap { $0 }, choosing = Array(choices.values)
        ([loop, networkWatch, pageLoop].compactMap { $0 } + left).forEach { $0.cancel() }
        choosing.forEach { $0.cancel() }
        choices = [:]
        (loop, networkWatch, pageLoop, lane, reading) = (nil, nil, nil, nil, nil)
        readAgain = false
        acting = []
        postponed = []
        let earlier = ending
        ending = Task {
            await earlier?.value
            for task in left { await task.value }
            for task in choosing { _ = await task.value }
        }
    }

    /// The quit, an update's relaunch and the full reset: nothing starts any more, and it
    /// returns once the child is gone. A push must not be cut off while it
    /// writes into the owner's folder; `GracefulCLIRunner` bounds the wait.
    func stopForQuit() async {
        quitting = true
        stop()
        await ending?.value
    }

    /// The app goes on after all: `start()` works again.
    func quitGivenUp() { quitting = false }

    private func becomeReady(_ epoch: Int) {
        guard epoch == self.epoch else { return }
        ending = nil
        ready = true
        startRead()
        syncPageLoop()
        let signal = network()
        networkWatch = Task { [weak self] in
            for await online in signal { self?.networkChanged(online) }
        }
    }

    // MARK: - The queue

    private func tick(_ epoch: Int) async {
        let changed = await readQueue(epoch)
        guard epoch == self.epoch else { return }
        if changed { startRead() }
        pump()
    }

    /// Reads the queue and the recipes' hashes; true when the statuses may
    /// have changed with them.
    private func readQueue(_ epoch: Int) async -> Bool {
        do {
            let fresh = try await dbPool.read { try AutomationPushQueries.fetchSnapshot($0) }
            guard epoch == self.epoch else { return false }
            queueError = nil
            return absorb(fresh)
        } catch {
            guard epoch == self.epoch else { return false }
            log.error("reading the push queue: \(error.localizedDescription, privacy: .public)")
            queueError = error.localizedDescription
            return false
        }
    }

    private func absorb(_ fresh: AutomationPushQueries.Snapshot) -> Bool {
        // The start reads the statuses by itself.
        guard let old = queue else {
            queue = fresh
            return false
        }
        queue = fresh
        let saved = Dictionary(uniqueKeysWithValues: old.rows.map { ($0.path, $0.generation) })
        let moment = now()
        if fresh.rows.contains(where: { $0.isDue(at: moment) && $0.generation > saved[$0.path] ?? -1 }) {
            // A new save does not wait for an older one's brake.
            skipsBrake = true
            brakeLevel = 0
        }
        return !fresh.shows(sameAs: old)
    }

    private var hasDueRow: Bool {
        let moment = now()
        return queue?.rows.contains { $0.isDue(at: moment) } ?? false
    }

    // MARK: - Runs

    /// Starts the next run when the lane is free and the brake allows it.
    private func pump() {
        guard ready, lane == nil, acting.isEmpty else { return }
        guard skipsBrake || brakeUntil.map({ now() >= $0 }) ?? true else { return }
        let next: Run
        if let path = postponed.first {
            next = .path(path)
        } else if wantsRetryNow {
            next = .retryNow
        } else if hasDueRow {
            next = .due
        } else {
            return
        }
        skipsBrake = false
        // Cleared now: the network returning during the run asks for another.
        if next == .retryNow { wantsRetryNow = false }
        let epoch = epoch
        lane = Task { await self.perform(next, epoch) }
    }

    private func perform(_ run: Run, _ epoch: Int) async {
        var done = false
        do {
            let report = switch run {
            case .due: try await cli.push(retryNow: false)
            case .retryNow: try await cli.push(retryNow: true)
            case let .path(path): try await cli.push(path: path)
            }
            guard epoch == self.epoch else { return }
            done = !report.busy
            if done { runError = nil }
            if done, case let .path(path) = run { postponed.removeAll { $0 == path } }
        } catch {
            guard epoch == self.epoch else { return }
            let message = Self.message(error)
            log.error("pushing recipes: \(message, privacy: .public)")
            if case let .path(path) = run {
                postponed.removeAll { $0 == path }
                failPress(path, message)
            } else {
                runError = message
            }
        }
        if !done, run == .retryNow { wantsRetryNow = true }
        _ = await readQueue(epoch)
        guard epoch == self.epoch else { return }
        if !done || hasDueRow {
            brake()
        } else {
            brakeUntil = nil
            brakeLevel = 0
        }
        launchRunEnded = true
        lane = nil
        startRead()
        pump()
    }

    private func brake() {
        brakeUntil = now().addingTimeInterval(Self.brakeSteps[min(brakeLevel, Self.brakeSteps.count - 1)])
        brakeLevel += 1
    }

    // MARK: - Network

    /// The monitor's word. Only a return counts: its first word, or the same
    /// one again, says nothing new.
    func networkChanged(_ online: Bool) {
        let returned = online && wasOffline
        wasOffline = !online
        guard ready, returned else { return }
        wantsRetryNow = true
        skipsBrake = true
        brakeLevel = 0
        pump()
    }

    /// Whether the Mac has a network path, now and at each change.
    static func networkSignal() -> AsyncStream<Bool> {
        AsyncStream { continuation in
            let monitor = NWPathMonitor()
            monitor.pathUpdateHandler = { continuation.yield($0.status == .satisfied) }
            continuation.onTermination = { _ in monitor.cancel() }
            monitor.start(queue: .global(qos: .utility))
        }
    }

    // MARK: - Statuses

    /// The Automations page is up: while its window is on screen too, its
    /// statuses are read now and every 15 seconds. Otherwise nothing is read
    /// for it.
    func setPageVisible(_ visible: Bool) {
        pageVisible = visible
        syncPageLoop()
    }

    /// Told by `applyUIVisibility`.
    func setOnScreen(_ onScreen: Bool) {
        self.onScreen = onScreen
        syncPageLoop()
    }

    private func syncPageLoop() {
        guard readsForThePage, ready else {
            pageLoop?.cancel()
            pageLoop = nil
            return
        }
        guard pageLoop == nil else { return }
        let sleep = sleep
        pageLoop = Task { [weak self] in
            while !Task.isCancelled {
                await self?.joinRead()
                await sleep(Self.pageInterval)
            }
        }
    }

    /// Reads the statuses; returns once a read that began after the call ended.
    func refresh() async {
        guard ready else { return }
        startRead()
        await reading?.value
    }

    /// The page's own read: one under way is as good as another.
    private func joinRead() async {
        guard ready else { return }
        if reading == nil { startRead() }
        await reading?.value
    }

    /// One read at a time (about 15 git calls per folder); a request during
    /// one reads once more after it.
    private func startRead() {
        guard ready else { return }
        guard reading == nil else {
            readAgain = true
            return
        }
        let epoch = epoch
        reading = Task {
            repeat {
                readAgain = false
                await readStatuses(epoch)
            } while epoch == self.epoch && readAgain
            if epoch == self.epoch { reading = nil }
        }
    }

    /// A failed read keeps the last statuses. It is not repeated on the next
    /// poll: the next of the moments that read them does.
    private func readStatuses(_ epoch: Int) async {
        let announces = launchRunEnded
        do {
            let all = try await fetchStatuses(epoch)
            guard epoch == self.epoch else { return }
            show(all)
            if announces { try await announce(all, epoch) }
        } catch {
            guard epoch == self.epoch else { return }
            readError = Self.message(error)
            log.error("reading the recipes' git status: \(Self.message(error), privacy: .public)")
        }
    }

    private func fetchStatuses(_ epoch: Int) async throws -> [RecipeGitStatus] {
        do {
            return try await cli.gitStatus()
        } catch {
            if epoch == self.epoch { statusReadFailed = true }
            throw error
        }
    }

    /// What the page says about a live recipe.
    func shown(_ path: String) -> RecipeGitStatus? {
        RecipeGitPresentation.shown(statuses[path], readFailed: statusReadFailed)
    }

    /// Something about this recipe is still to come: the first read, or the
    /// end of a press on it.
    func awaitsRecipe(_ path: String) -> Bool {
        acting.contains(path) || (!hasRead && pageError == nil)
    }

    private func show(_ all: [RecipeGitStatus]) {
        statusReadFailed = false
        statuses = Dictionary(all.map { ($0.path, $0) }) { _, last in last }
        readError = nil
        hasRead = true
        settlePressFailure()
    }

    // MARK: - Notices

    /// Tells the owner about what only he can settle. A row saved again since
    /// the read is read once more; one that still moves waits for the next
    /// read. That goes for a row he was told about as well: it would keep its
    /// folder quiet for a refusal that is over.
    private func announce(_ read: [RecipeGitStatus], _ epoch: Int) async throws {
        var all = read
        guard all.contains(where: \.needsNotice) else { return }
        var rows = try await queueRows()
        guard epoch == self.epoch else { return }
        let isCurrent = { (status: RecipeGitStatus) in rows[status.path]?.generation == status.generation }
        if !all.filter(AutomationPushNotifier.concerns).allSatisfy(isCurrent) {
            all = try await fetchStatuses(epoch)
            guard epoch == self.epoch else { return }
            show(all)
            rows = try await queueRows()
            guard epoch == self.epoch else { return }
        }
        await notifier.notify(all.filter(isCurrent), queuedAt: rows.mapValues(\.queuedAt)) {
            try await self.cli.markNotified(path: $0, generation: $1)
        }
    }

    private func queueRows() async throws -> [String: AutomationPushRow] {
        let rows = try await dbPool.read { try AutomationPushQueries.fetchSnapshot($0).rows }
        return Dictionary(uniqueKeysWithValues: rows.map { ($0.path, $0) })
    }

    // MARK: - Presses

    /// **Try Again**: sends this recipe now, whatever the brake says.
    func tryAgain(_ path: String) async {
        guard canPress(path) else { return }
        let epoch = epoch
        beginPress(path)
        await pushInLane(path, epoch)
        await endPress(path, epoch)
    }

    /// Both versions of a recipe in conflict, for **Compare…**; a read, so it
    /// takes no press and no lane.
    func comparison(_ path: String) async throws -> RecipeComparison {
        try await cli.comparison(path: path)
    }

    /// Records the owner's choice; true when Go took it. It never waits for a
    /// run: Go records it beside one, and the row's new generation ends a push
    /// of the old one. After **Keep Mine** the recipe is sent as soon as the
    /// lane is free; a push that fails leaves it queued, and the choice stays
    /// made. false: `lastError` says why.
    @discardableResult
    func resolve(_ path: String, _ choice: PushChoice) async -> Bool {
        guard canPress(path) else { return false }
        let epoch = epoch, cli = cli
        beginPress(path)
        let recording = Task { () -> String? in
            do {
                try await cli.resolve(path: path, choice)
                return nil
            } catch {
                return Task.isCancelled ? Self.choiceNotSaved : Self.message(error)
            }
        }
        choices[path] = recording
        let failure = await recording.value
        // Said also after a stop: the choice must not look accepted.
        if let failure { failPress(path, failure) }
        guard epoch == self.epoch else { return failure == nil }
        choices[path] = nil
        if failure == nil, case .keepMine = choice {
            await pushInLane(path, epoch)
        } else {
            _ = await readQueue(epoch)
        }
        await endPress(path, epoch)
        return failure == nil
    }

    /// Why the owner's last press on this recipe came to nothing, for the
    /// line under its banner; never a run's or a read's error.
    func pressError(for path: String) -> String? {
        if pressedAgain == path, let pressedAgainError { return pressedAgainError }
        return pressFailure.flatMap { $0.path == path ? $0.message : nil }
    }

    private func canPress(_ path: String) -> Bool {
        guard ready else {
            failPress(path, cannotStart ?? Self.choiceNotSaved)
            return false
        }
        guard !acting.contains(path) else {
            pressedAgain = path
            return false
        }
        return true
    }

    private func failPress(_ path: String, _ message: String) {
        pressFailure = PressFailure(path: path, message: message, generation: statuses[path]?.generation)
    }

    private func pushPressed(_ path: String, _ epoch: Int) async {
        do {
            let report = try await cli.push(path: path)
            guard epoch == self.epoch, report.busy else { return }
            postponed.append(path)
            // The owner waits: the automatic runs' steps are not his.
            brakeLevel = 0
            brake()
        } catch {
            guard epoch == self.epoch else { return }
            failPress(path, Self.message(error))
        }
    }

    /// Sends one recipe after the run under way.
    private func pushInLane(_ path: String, _ epoch: Int) async {
        while let lane {
            await lane.value
            guard epoch == self.epoch else { return }
        }
        let mine = Task {
            await pushPressed(path, epoch)
            _ = await readQueue(epoch)
            if epoch == self.epoch { lane = nil }
        }
        lane = mine
        await mine.value
    }

    private func beginPress(_ path: String) {
        acting.insert(path)
        pressFailure = nil
        pressedAgain = nil
        postponed.removeAll { $0 == path }
    }

    /// The statuses are read again, whatever came of the press.
    private func endPress(_ path: String, _ epoch: Int) async {
        guard epoch == self.epoch else { return }
        await refresh()
        guard epoch == self.epoch else { return }
        acting.remove(path)
        // The press itself may have given the row a new generation.
        if pressFailure?.path == path { pressFailure?.generation = statuses[path]?.generation }
        settlePressFailure()
        pump()
    }

    private func settlePressFailure() {
        guard let failure = pressFailure, !acting.contains(failure.path) else { return }
        let status = statuses[failure.path]
        if status?.state == .pushed || status?.generation != failure.generation { pressFailure = nil }
    }

    private static func message(_ error: Error) -> String {
        AutomationsViewModel.message(for: error)
    }
}

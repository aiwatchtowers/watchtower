import Foundation
import Observation
import WatchtowerCore

/// Runs a `watchtower` command with the child's whole environment given —
/// what `SessionCleanupCenter` needs to keep `WATCHTOWER_TERMINAL_SESSION_ID`
/// away from its cleanup calls.
protocol SessionCleanupRunning {
    func runCleanupCommand(args: [String], environment: [String: String]) async throws -> Data
}

extension ProcessCLIRunner: SessionCleanupRunning {
    func runCleanupCommand(args: [String], environment: [String: String]) async throws -> Data {
        try await run(args: args, environment: environment)
    }
}

/// Starts `watchtower workbench cleanup … --json --stream` and hands its
/// stdout as lines (spec 2026-10-26-worktree-cleanup-screen §6). The
/// production conformer is `ProcessCLIRunner` over `CodeCLIProcess`.
protocol SessionCleanupStreaming {
    func streamCleanup(args: [String], environment: [String: String]) throws -> SessionCleanupStream
}

/// One streamed cleanup child: its stdout lines (ending at EOF), its exit
/// once reaped, and a stop (SIGTERM to its group, idempotent).
/// `stopWithin` is the stop with its own SIGKILL grace (the background
/// cleanup's 5 s, board #1716); nil = `stop`.
struct SessionCleanupStream: Sendable {
    struct Exit: Equatable, Sendable {
        let status: Int32
        /// The failure text as a non-streamed run words it.
        let message: String
    }

    let lines: AsyncStream<String>
    let exit: @Sendable () async -> Exit
    let stop: @Sendable () -> Void
    var stopWithin: (@Sendable (Duration) -> Void)?
}

extension ProcessCLIRunner: SessionCleanupStreaming {
    func streamCleanup(args: [String], environment: [String: String]) throws -> SessionCleanupStream {
        let process = try CodeCLIProcess.launch(executable: binaryPath, arguments: args, environment: environment)
        let output = process.output
        let lines = AsyncStream<String> { continuation in
            let reader = Task.detached {
                var splitter = NDJSONLineSplitter()
                for await chunk in output {
                    for line in splitter.append(chunk) { continuation.yield(line) }
                }
                if let tail = splitter.finish() { continuation.yield(tail) }
                continuation.finish()
            }
            continuation.onTermination = { _ in reader.cancel() }
        }
        return SessionCleanupStream(
            lines: lines,
            exit: {
                let exit = await process.exitStatus
                let stderr = exit.stderr.trimmingCharacters(in: .whitespacesAndNewlines)
                let message = CLIRunnerError.nonZeroExit(code: exit.status, stderr: stderr).localizedDescription
                return SessionCleanupStream.Exit(status: exit.status, message: message)
            },
            stop: { process.terminateGroup() },
            stopWithin: { process.terminateGroup(grace: $0) }
        )
    }
}

/// A streamed run's rows so far (spec §7): what `listed`, `checked`,
/// `sized` and the apply's `removing`/`removed` said, until `done.plan`
/// replaces them. `runID` is the scope's run serial it belongs to.
struct SessionCleanupProgress: Equatable {
    var runID: Int
    var items: [SessionCleanupItem] = []
    /// Keys still waiting for their `checked` event.
    var checking: Set<String> = []
    /// Removable worktrees and leftovers checked and waiting for their size.
    var sizing: Set<String> = []
    /// Keys the running apply is removing now.
    var removing: Set<String> = []
    var stage: CleanupStage = .listing
    /// The ended run's notes (`done.plan.notes`): what it could not read.
    var notes: [String] = []

    /// A plan's event. `checked` of a key `listed` never named (a stale
    /// LaunchServices entry, a sweep's branch) is a new row.
    mutating func absorbPlan(_ event: SessionCleanupEvent, now: Date) {
        switch event {
        case let .listed(listed):
            items = listed
            checking = Set(listed.map(\.key))
            sizing = []
            notes = []
        case let .checked(item):
            upsert(item)
            checking.remove(item.key)
            if item.kind.isSized, item.action == .remove, !item.bytesKnown { sizing.insert(item.key) }
        case let .sized(key, bytes, known):
            if let index = items.firstIndex(where: { $0.key == key }) {
                items[index].bytes = bytes
                items[index].bytesKnown = known
            }
            sizing.remove(key)
        case let .done(plan):
            items = plan.items
            notes = plan.notes
            checking = []
            sizing = []
            stage = .ready(at: now)
            return
        case .removing, .removed:
            return
        }
        stage = planStage
    }

    /// An apply's event: a removed row leaves, a kept or failed one takes
    /// its new state; rows not in `applied` stay as they are. The apply's
    /// own re-plan lines never reset the rows.
    mutating func absorbApply(_ event: SessionCleanupEvent, applied: Set<String>) {
        switch event {
        case let .removing(key):
            removing.insert(key)
        case let .removed(item):
            removing.remove(item.key)
            settle(item)
        case let .done(result):
            for item in result.items where item.done || applied.contains(item.key) { settle(item) }
            notes = result.notes
            removing = []
            stage = .done(result)
        case .listed, .checked, .sized:
            break
        }
    }

    private mutating func settle(_ item: SessionCleanupItem) {
        if item.done {
            items.removeAll { $0.key == item.key }
        } else if let index = items.firstIndex(where: { $0.key == item.key }) {
            items[index] = item.settled(over: items[index])
        } else {
            items.append(item)
        }
    }

    private mutating func upsert(_ item: SessionCleanupItem) {
        if let index = items.firstIndex(where: { $0.key == item.key }) {
            items[index] = item
        } else {
            items.append(item)
        }
    }

    /// Checking N of M worktrees until every worktree is checked, then
    /// sizing N of M removable worktrees and leftovers.
    private var planStage: CleanupStage {
        let worktrees = items.filter { $0.kind == .worktree }
        let unchecked = worktrees.filter { checking.contains($0.key) }.count
        let toSize = items.filter { $0.kind.isSized && $0.action == .remove && !checking.contains($0.key) }.count
        if unchecked == 0, !sizing.isEmpty {
            return .sizing(done: toSize - sizing.count, of: toSize)
        }
        return .checking(done: worktrees.count - unchecked, of: worktrees.count)
    }
}

/// What a cleanup state is kept for: one session (the Delete dialog, the
/// Clean Up screen in a session's scope) or one workbench (the sweep).
enum SessionCleanupScope: Hashable {
    case session(Int64)
    case workbench(Int64)
}

/// Where a scope's cleanup is (spec 2026-10-12-session-cleanup §12).
enum SessionCleanupPhase: Equatable {
    case idle
    case planning
    case ready(SessionCleanupPlan)
    case applying
    /// The apply's result: what was removed, kept and failed.
    case done(SessionCleanupPlan)
    case failed(String)
}

/// Session cleanup from the Desktop (board #535, spec
/// 2026-10-12-session-cleanup §12): runs `watchtower workbench cleanup
/// --json` — a plan, an apply of exactly the keys the owner saw, or a
/// deleted session's background apply of everything removable (board
/// #1716) — and keeps each scope's phase. Held by the AppState-owned
/// `WorkbenchesViewModel`, so a plan or an apply in flight survives
/// navigating away. It never runs git, `lsof` or
/// `lsregister` and never writes the database: Go is the only writer.
///
/// Every call runs without `WATCHTOWER_TERMINAL_SESSION_ID` in the child's
/// environment (spec §4): inside a terminal session the CLI confines the
/// caller to that one session, and an app started from a workbench terminal
/// (a dev build) would hand the variable on to every child.
@MainActor
@Observable
final class SessionCleanupCenter {
    nonisolated static let terminalSessionVariable = "WATCHTOWER_TERMINAL_SESSION_ID"

    /// Marks a session cleanup no owner asked for (#2987 §3.1): Go then
    /// keeps what the workbench's worktree cleanup mode keeps. Only the
    /// placed session's exit cleanup passes it.
    nonisolated static let automaticFlag = "--automatic"

    private(set) var phases: [SessionCleanupScope: SessionCleanupPhase] = [:]
    /// Per scope, the streamed run's rows and stage (spec §7).
    private(set) var progresses: [SessionCleanupScope: SessionCleanupProgress] = [:]
    /// Per scope, the apply running and its workbench: one cleanup apply
    /// per workbench at a time (spec §3.2); a background cleanup holds the
    /// workbench's slot instead (board #1716).
    private var applyRuns: [SessionCleanupScope: (serial: Int, workbenchID: Int64)] = [:]

    /// The Desktop's live terminals, passed as `--live-session` (Go keeps a
    /// worktree a live session works in). AppState wires it to
    /// `TerminalCenter.liveIDs`.
    @ObservationIgnored var liveSessionIDs: () -> Set<Int64> = { [] }
    /// The environment the cleanup child starts from, before the terminal
    /// session variable is dropped. A seam for tests.
    @ObservationIgnored var baseEnvironment: () async -> [String: String] = { await Constants.resolvedEnvironmentAsync() }

    /// nil: the watchtower binary was not found; every run fails with that.
    @ObservationIgnored private let runner: (any SessionCleanupRunning)?
    /// nil: the watchtower binary was not found; every streamed run fails.
    @ObservationIgnored private let streamer: (any SessionCleanupStreaming)?
    /// Per scope, the newest run started: an older run's answer is dropped.
    @ObservationIgnored private var runSerials: [SessionCleanupScope: Int] = [:]
    /// Per scope, the plan last started by `startPlan`: owned here, never by
    /// a view, so a sheet torn down when the owner leaves the page neither
    /// stops the CLI nor fails the plan.
    @ObservationIgnored private var planRuns: [SessionCleanupScope: (token: UUID, task: Task<Void, Never>)] = [:]
    /// Per scope, the time limit its running plan was stopped at; that
    /// plan's cancellation then reads as a failure, not as nothing to show.
    @ObservationIgnored private var stoppedAtLimit: [SessionCleanupScope: Duration] = [:]
    /// Per scope, when its ready plan landed.
    @ObservationIgnored private var readyAt: [SessionCleanupScope: Date] = [:]
    /// A seam for tests.
    @ObservationIgnored var now: () -> Date = { Date() }
    /// The wait for a plan's time limit; throws once the plan ended first.
    /// A seam for tests.
    @ObservationIgnored var timeLimitSleep: @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) }
    /// How often streamed events reach the view at most (spec §7). A seam
    /// for tests.
    @ObservationIgnored var eventBatchInterval: Duration = .milliseconds(100)
    /// How long a child that said `done` gets to exit before its group is
    /// stopped: a child that never exits cannot hold the run. A seam for
    /// tests.
    @ObservationIgnored var exitAfterDoneLimit: Duration = .seconds(10)
    /// The workbenches whose slot is taken, and who waits for each, in
    /// request order (board #1716).
    @ObservationIgnored private var slotHeld: Set<Int64> = []
    @ObservationIgnored private var slotWaiters: [Int64: [CheckedContinuation<Void, Never>]] = [:]
    /// Called with the workbench id when a caller starts waiting for a taken
    /// slot. A seam for tests (they wait for the event, not the clock).
    @ObservationIgnored var onSlotWait: ((Int64) -> Void)?
    /// The background applies running, per session: the quit stops them.
    @ObservationIgnored private var backgroundChildren: [Int64: SessionCleanupStream] = [:]
    /// The `--processes` listings running (`sessionHolders`), apart from the
    /// applies: a listing is no cleanup (`isApplyingInBackground`), but the
    /// quit stops it too.
    @ObservationIgnored private var holderChildren: [UUID: SessionCleanupStream] = [:]
    /// A listing's time limit (spec 2026-12-22-stop-and-clean-up). A seam for tests.
    @ObservationIgnored var holdersTimeLimit: Duration = .seconds(60)
    /// Set by the quit: no background apply and no listing starts after it.
    @ObservationIgnored private(set) var backgroundStopped = false
    /// A background apply's time limit (spec 2026-11-10 §1). A seam for tests.
    @ObservationIgnored var backgroundTimeLimit: Duration = .seconds(600)
    /// The SIGTERM → SIGKILL grace of a stopped background apply.
    @ObservationIgnored var backgroundStopGrace: Duration = .seconds(5)
    /// The wait of the background and listing limits and of a stop's bound.
    /// A seam for tests (a fake clock).
    @ObservationIgnored var backgroundSleep: @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }

    init(runner: (any SessionCleanupRunning)?, streamer: (any SessionCleanupStreaming)? = nil) {
        self.runner = runner
        self.streamer = streamer
    }

    /// The Workbench page's center: the app's process runner (a runner of
    /// another kind cannot take an environment, so runs then fail as
    /// "binary not found") and `terminals`' live sessions.
    static func forWorkbenches(runner: (any CLIRunnerProtocol)?, terminals: TerminalCenter) -> SessionCleanupCenter {
        let process = runner as? ProcessCLIRunner
        let center = SessionCleanupCenter(runner: process, streamer: process)
        center.liveSessionIDs = { [weak terminals] in terminals?.liveIDs ?? [] }
        return center
    }

    func cleanupPhase(for scope: SessionCleanupScope) -> SessionCleanupPhase {
        phases[scope] ?? .idle
    }

    /// Starts planning session `sessionID`'s cleanup in a task the center
    /// owns (see `planCleanup`) and returns it. A caller awaiting its value
    /// may be cancelled — a sheet's `.task` when the page is left — without
    /// cancelling the plan: it runs on and its phase stays readable. A
    /// plan this started earlier for the scope and still running is
    /// stopped (its answer would be dropped anyway); a finished one is not
    /// kept.
    @discardableResult
    func startPlan(sessionID: Int64, workbenchID: Int64, closingSession: Bool = false) -> Task<Void, Never> {
        startOwnedPlan(.session(sessionID)) { center in
            await center.planCleanup(sessionID: sessionID, workbenchID: workbenchID, closingSession: closingSession)
        }
    }

    /// The plan `startPlan`/`startStreamedPlan` still runs for the scope.
    func runningPlan(for scope: SessionCleanupScope) -> Task<Void, Never>? {
        planRuns[scope]?.task
    }

    /// How long ago the scope's ready plan landed; nil when it has none.
    func readyPlanAge(for scope: SessionCleanupScope) -> TimeInterval? {
        guard case .ready = cleanupPhase(for: scope), let at = readyAt[scope] else { return nil }
        return now().timeIntervalSince(at)
    }

    private func startOwnedPlan(
        _ scope: SessionCleanupScope,
        timeLimit: Duration? = nil,
        _ body: @escaping @MainActor (SessionCleanupCenter) async -> Void
    ) -> Task<Void, Never> {
        let token = UUID()
        let sleep = timeLimitSleep
        let run = Task<Void, Never> { [weak self] in
            guard let self else { return }
            let watchdog = timeLimit.map { limit in
                Task { [weak self] in
                    try? await sleep(limit)
                    guard !Task.isCancelled, let self, let run = planRuns[scope], run.token == token else { return }
                    stoppedAtLimit[scope] = limit
                    run.task.cancel()
                }
            }
            await body(self)
            watchdog?.cancel()
            if planRuns[scope]?.token == token { planRuns[scope] = nil }
        }
        planRuns.updateValue((token, run), forKey: scope)?.task.cancel()
        return run
    }

    /// Plans session `sessionID`'s cleanup (writes nothing). `closingSession`:
    /// the plan is for the Delete dialog, which closes the session's
    /// terminal before it applies — the session's own id is then not passed
    /// as live, or Go would keep its worktree for "a session works in it".
    /// Ignored while the scope applies. Returns the run's serial when its
    /// outcome became the scope's phase (compare `latestRun(for:)` to tell
    /// it from a later run's); nil when it was ignored, superseded or
    /// cancelled. `automatic`: the plan obeys the workbench's cleanup mode
    /// (`automaticFlag`).
    @discardableResult
    func planCleanup(
        sessionID: Int64, workbenchID: Int64, closingSession: Bool = false, automatic: Bool = false
    ) async -> Int? {
        var live = liveSessionIDs()
        if closingSession { live.remove(sessionID) }
        let args = Self.cleanupArguments(sessionID: sessionID, workbenchID: workbenchID, live: live, automatic: automatic)
        return await runPlan(.session(sessionID), args: args)
    }

    /// The serial of the scope's newest run (a plan, an apply, or a
    /// `forgetCleanup`): a run a caller started is still the scope's while
    /// this equals the serial it got.
    func latestRun(for scope: SessionCleanupScope) -> Int {
        runSerials[scope, default: 0]
    }

    /// The run's serial once its outcome is the scope's phase; nil otherwise.
    @discardableResult
    private func runPlan(_ scope: SessionCleanupScope, args: [String]) async -> Int? {
        guard cleanupPhase(for: scope) != .applying else { return nil }
        let serial = beginRun(scope, phase: .planning)
        let outcome = await runCleanup(args)
        guard runSerials[scope] == serial else { return nil }
        // A cancelled caller is not a failed plan: nothing to show — unless
        // its time limit stopped it.
        guard !Task.isCancelled else {
            if let limit = stoppedAtLimit.removeValue(forKey: scope) {
                phases[scope] = .failed(Self.overLimitText(limit))
                return serial
            }
            phases[scope] = nil
            return nil
        }
        switch outcome {
        case let .success(plan):
            phases[scope] = .ready(plan)
            readyAt[scope] = now()
        case let .failure(message): phases[scope] = .failed(message)
        }
        return serial
    }

    /// Applies exactly `items` (the planned `remove` keys the owner saw) to
    /// session `sessionID`. Go re-plans and acts only on items eligible at
    /// that moment and among `items`. With no item nothing runs — an apply
    /// without `--item` would remove everything eligible — and that counts
    /// as success. True when the CLI ran and no item reported an error
    /// (`failureText(for:)` says what failed otherwise); a kept item is not
    /// a failure.
    ///
    /// `onSlot` is called once the workbench's slot is this apply's, right
    /// before the CLI starts, with no suspension between: false gives the
    /// slot back and runs nothing (false returned, the scope's phase
    /// cleared). The placed cleanup marks its row busy there, not while it
    /// waits behind a background cleanup (board #1716). `automatic`: Go
    /// re-reads the workbench's cleanup mode and keeps what it keeps
    /// (`automaticFlag`).
    func applyCleanup(
        sessionID: Int64, workbenchID: Int64, items: [String], automatic: Bool = false, onSlot: () -> Bool = { true }
    ) async -> Bool {
        guard !items.isEmpty else { return true }
        return await runApply(.session(sessionID), workbenchID: workbenchID, onSlot: onSlot) { [self] in
            Self.cleanupArguments(
                sessionID: sessionID, workbenchID: workbenchID, live: liveSessionIDs(), applying: items, automatic: automatic
            )
        }
    }

    /// Refused (false, nothing launched, no phase change) while another
    /// cleanup apply of the workbench runs here: its serial bump would
    /// otherwise supersede that apply (spec §3.2). A background cleanup
    /// holding the workbench's slot is waited for (board #1716); the
    /// arguments are built once the slot is this apply's, so its live
    /// sessions are current.
    private func runApply(
        _ scope: SessionCleanupScope, workbenchID: Int64, onSlot: () -> Bool, args: () -> [String]
    ) async -> Bool {
        guard !isApplying(workbenchID: workbenchID) else { return false }
        let serial = beginRun(scope, phase: .applying)
        applyRuns[scope] = (serial, workbenchID)
        await acquireSlot(workbenchID: workbenchID)
        guard onSlot() else {
            releaseSlot(workbenchID: workbenchID)
            if applyRuns[scope]?.serial == serial { applyRuns[scope] = nil }
            if runSerials[scope] == serial { phases[scope] = nil }
            return false
        }
        let outcome = await runCleanup(args())
        releaseSlot(workbenchID: workbenchID)
        if applyRuns[scope]?.serial == serial { applyRuns[scope] = nil }
        // A plan never supersedes an apply (it does not start while one
        // runs); only a second apply would.
        if runSerials[scope] == serial {
            switch outcome {
            case let .success(result): phases[scope] = .done(result)
            case let .failure(message): phases[scope] = .failed(message)
            }
        }
        if case let .success(result) = outcome { return Self.itemFailures(result) == nil }
        return false
    }

    /// Why the scope's last run failed: the CLI's error, or the items an
    /// apply could not remove; nil when nothing failed.
    func failureText(for scope: SessionCleanupScope) -> String? {
        switch cleanupPhase(for: scope) {
        case let .failed(message): message
        case let .done(result): Self.itemFailures(result)
        default: nil
        }
    }

    /// Forgets the scope's phase (a dialog closed, a delete finished) and
    /// stops a plan `startPlan` still runs for it. An apply in flight is
    /// kept.
    func forgetCleanup(_ scope: SessionCleanupScope) {
        guard cleanupPhase(for: scope) != .applying else { return }
        runSerials[scope, default: 0] += 1
        phases[scope] = nil
        progresses[scope] = nil
        planRuns.removeValue(forKey: scope)?.task.cancel()
    }

    // MARK: Streamed runs (board #1107, spec 2026-10-26 §6/§7)

    func progress(for scope: SessionCleanupScope) -> SessionCleanupProgress? {
        progresses[scope]
    }

    /// True while any cleanup apply of the workbench runs: the screen's, of
    /// either scope, or a placed session's; not a background cleanup.
    func isApplying(workbenchID: Int64) -> Bool {
        applyRuns.values.contains { $0.workbenchID == workbenchID }
    }

    /// Starts the scope's streamed plan in a task the center owns, as
    /// `startPlan` does; a plan of the scope still running is stopped first
    /// and its later lines are dropped (spec §6 "Events never cross runs").
    /// The rows already shown stay until this run's `listed` replaces them.
    /// `workbenchID` is the session's workbench (a sweep's is its scope's).
    /// With `timeLimit` a plan still running after it is stopped and fails.
    /// Ignored while the scope applies.
    @discardableResult
    func startStreamedPlan(
        _ scope: SessionCleanupScope, workbenchID: Int64, timeLimit: Duration? = nil
    ) -> Task<Void, Never> {
        guard cleanupPhase(for: scope) != .applying else { return Task {} }
        let args = streamArguments(scope, workbenchID: workbenchID)
        let serial = beginStreamedRun(scope, phase: .planning, stage: .listing)
        return startOwnedPlan(scope, timeLimit: timeLimit) { center in
            await center.runStreamedPlan(scope, serial: serial, args: args)
        }
    }

    /// Applies exactly `items` to the scope, streamed. Waits for the
    /// workbench's slot while a background cleanup holds it (board #1716).
    /// Refused while another
    /// cleanup apply of the workbench runs here: false, nothing launched, no
    /// phase or progress change — callers check `isApplying(workbenchID:)`
    /// first to tell a refusal from a failed apply. With no item nothing
    /// runs and that counts as success. A plan of the
    /// scope still running is stopped. The apply itself is never stopped:
    /// cancelling the returned task leaves the CLI running. True when the
    /// CLI ran and no item reported an error.
    @discardableResult
    func startStreamedApply(_ scope: SessionCleanupScope, workbenchID: Int64, items: [String]) -> Task<Bool, Never> {
        guard !items.isEmpty else { return Task { true } }
        guard !isApplying(workbenchID: workbenchID) else { return Task { false } }
        planRuns.removeValue(forKey: scope)?.task.cancel()
        let serial = beginStreamedRun(scope, phase: .applying, stage: .applying)
        // The apply re-checks every item; no row waits for the plan's checks.
        progresses[scope]?.checking = []
        progresses[scope]?.sizing = []
        applyRuns[scope] = (serial, workbenchID)
        let applied = Set(items)
        let run = Task { [weak self] () -> Bool in
            guard let self else { return false }
            // A background cleanup holding the slot is waited for (board #1716).
            await acquireSlot(workbenchID: workbenchID)
            let args = streamArguments(scope, workbenchID: workbenchID, applying: items)
            let outcome = await stream(scope, serial: serial, args: args, stoppable: false) {
                $0.absorbApply($1, applied: applied)
            }
            releaseSlot(workbenchID: workbenchID)
            if applyRuns[scope]?.serial == serial { applyRuns[scope] = nil }
            switch outcome {
            case let .success(result):
                if runSerials[scope] == serial { phases[scope] = .done(result) }
                return Self.itemFailures(result) == nil
            case let .failure(message):
                if runSerials[scope] == serial { fail(scope, message) }
                return false
            }
        }
        // A separate task: the caller cancelling its own never reaches the apply.
        return Task { await run.value }
    }

    private func runStreamedPlan(_ scope: SessionCleanupScope, serial: Int, args: [String]) async {
        let outcome = await stream(scope, serial: serial, args: args, stoppable: true) { [now = self.now] in $0.absorbPlan($1, now: now()) }
        guard runSerials[scope] == serial else { return }
        guard !Task.isCancelled else {
            if let limit = stoppedAtLimit.removeValue(forKey: scope) {
                fail(scope, Self.overLimitText(limit))
            } else {
                phases[scope] = nil
                progresses[scope] = nil
            }
            return
        }
        switch outcome {
        case let .success(plan):
            phases[scope] = .ready(plan)
            readyAt[scope] = now()
        case let .failure(message):
            fail(scope, message)
        }
    }

    private func beginStreamedRun(_ scope: SessionCleanupScope, phase: SessionCleanupPhase, stage: CleanupStage) -> Int {
        let serial = beginRun(scope, phase: phase)
        var progress = progresses[scope] ?? SessionCleanupProgress(runID: serial)
        progress.runID = serial
        progress.removing = []
        progress.stage = stage
        progresses[scope] = progress
        return serial
    }

    private func fail(_ scope: SessionCleanupScope, _ message: String) {
        phases[scope] = .failed(message)
        progresses[scope]?.stage = .failed(message)
    }

    /// Runs one streamed child for the scope's run `serial`: each decoded
    /// line is applied to the scope's progress through `absorb` — in
    /// batches, at most every 100 ms — only while `serial` is the scope's
    /// current run; a bad line or an unknown event is skipped. Cancelling
    /// the calling task stops a `stoppable` child (a plan); an apply's is
    /// never stopped — a superseded apply's lines are read and dropped. A
    /// stream without `done` is a failure with the CLI's words; reading
    /// stops at `done`, then the child's exit is awaited (reaped) for at most
    /// `exitAfterDoneLimit` — then its group is stopped — and `done` stands.
    /// Superseded or cancelled: the outcome is meaningless and callers drop
    /// it.
    private func stream(
        _ scope: SessionCleanupScope,
        serial: Int,
        args: [String],
        stoppable: Bool,
        absorb: @escaping @MainActor (inout SessionCleanupProgress, SessionCleanupEvent) -> Void
    ) async -> Outcome {
        guard let streamer else { return .failure(CLIRunnerError.binaryNotFound.localizedDescription) }
        let environment = Self.cleanupEnvironment(await baseEnvironment())
        guard runSerials[scope] == serial, !Task.isCancelled else { return .failure("superseded") }
        let child: SessionCleanupStream
        do {
            child = try streamer.streamCleanup(args: args, environment: environment)
        } catch {
            return .failure(error.localizedDescription)
        }
        let isCurrent = { [weak self] in self?.runSerials[scope] == serial }
        let batches = SessionCleanupEventBatches(interval: eventBatchInterval) { [weak self] events in
            guard let self, isCurrent(), var progress = progresses[scope] else { return }
            events.forEach { absorb(&progress, $0) }
            progresses[scope] = progress
        }
        let done: SessionCleanupPlan? = await withTaskCancellationHandler {
            var done: SessionCleanupPlan?
            for await line in child.lines {
                guard isCurrent(), !Task.isCancelled else {
                    guard stoppable else { continue }
                    child.stop()
                    break
                }
                guard let event = SessionCleanupEvent.decode(line: line) else { continue }
                batches.add(event)
                if case let .done(plan) = event {
                    done = plan
                    batches.flush()
                    // `done` is the last line: stop reading here, so a child
                    // (or a grandchild) holding stdout open cannot hold the
                    // run; its exit is awaited, bounded, below.
                    break
                }
            }
            batches.flush()
            return done
        } onCancel: {
            if stoppable { child.stop() }
        }
        guard isCurrent(), !Task.isCancelled else { return .failure("superseded") }
        if let done {
            await Self.awaitExit(of: child, within: exitAfterDoneLimit)
            return .success(done)
        }
        let exit = await child.exit()
        return .failure(exit.status == 0 ? Self.endedWithoutResultText : exit.message)
    }

    /// Waits for `child` to exit, at most `limit`; past it the child's group
    /// is stopped and the wait ends without its exit.
    private static func awaitExit(of child: SessionCleanupStream, within limit: Duration) async {
        await withCheckedContinuation { (waiter: CheckedContinuation<Void, Never>) in
            let once = ResumeOnce(waiter)
            let timer = Task {
                try? await Task.sleep(for: limit)
                guard !Task.isCancelled, once.resume() else { return }
                child.stop()
            }
            Task {
                _ = await child.exit()
                if once.resume() { timer.cancel() }
            }
        }
    }

    /// A stream that ended cleanly but never said `done`.
    nonisolated static let endedWithoutResultText = "The cleanup check ended without a result."

    private func streamArguments(_ scope: SessionCleanupScope, workbenchID: Int64, applying items: [String]? = nil) -> [String] {
        switch scope {
        case let .session(sessionID):
            Self.cleanupArguments(
                sessionID: sessionID, workbenchID: workbenchID, live: liveSessionIDs(), applying: items, stream: true
            )
        case let .workbench(id):
            Self.sweepArguments(workbenchID: id, live: liveSessionIDs(), applying: items)
        }
    }

    // MARK: The workbench slot and the background cleanup (board #1716)

    /// Takes workbench `workbenchID`'s slot: one cleanup apply per workbench
    /// at a time (spec 2026-10-26 §3.2), waited for in request order
    /// (2026-11-10 §1) — never refused. Paired with `releaseSlot`.
    func acquireSlot(workbenchID: Int64) async {
        guard slotHeld.contains(workbenchID) else {
            slotHeld.insert(workbenchID)
            return
        }
        await withCheckedContinuation {
            slotWaiters[workbenchID, default: []].append($0)
            onSlotWait?(workbenchID)
        }
    }

    /// Hands the slot to the next waiter, else frees it.
    func releaseSlot(workbenchID: Int64) {
        if var waiters = slotWaiters[workbenchID], !waiters.isEmpty {
            let next = waiters.removeFirst()
            slotWaiters[workbenchID] = waiters.isEmpty ? nil : waiters
            next.resume()
        } else {
            slotHeld.remove(workbenchID)
        }
    }

    /// What one background apply ended with: the apply's result (nil when it
    /// printed none) and why the run failed as a whole (nil when it did not)
    /// — `SessionAutoCleanupOutcome.evaluate`'s inputs.
    struct BackgroundApply: Equatable {
        var result: SessionCleanupPlan?
        var runError: String?
    }

    /// The background cleanup of deleted session `sessionID` (board #1716,
    /// spec 2026-11-10 §1): waits for the workbench's slot, then runs
    /// `workbench cleanup --session N --workbench W --live-session … --apply
    /// --json --stream` with no `--item` — Go re-plans and removes everything
    /// removable now. The session's own terminal is closed, so it is never
    /// passed as live. A run still going after `backgroundTimeLimit` gets
    /// SIGTERM to its process group and SIGKILL `backgroundStopGrace` later;
    /// the slot is freed once it was reaped, and the outcome is
    /// `SessionAutoCleanupOutcome.timeoutRunError`. Leaves no phase: nothing
    /// shows it but the deleted row's outcome.
    ///
    /// `stopping`: asked last, with the slot held (the wait for it can take
    /// minutes): the processes the owner confirmed in the Stop and Clean Up
    /// sheet, which this run stops first, or nil when the row is no longer
    /// the caller's to clean; then nothing is spawned.
    func applyInBackground(
        sessionID: Int64,
        workbenchID: Int64,
        stopping: @MainActor () async -> [String]? = { [] }
    ) async -> BackgroundApply {
        await acquireSlot(workbenchID: workbenchID)
        defer { releaseSlot(workbenchID: workbenchID) }
        guard !backgroundStopped else { return BackgroundApply(runError: Self.quitRunError) }
        guard let streamer else { return BackgroundApply(runError: CLIRunnerError.binaryNotFound.localizedDescription) }
        let environment = Self.cleanupEnvironment(await baseEnvironment())
        guard let keys = await stopping() else { return BackgroundApply(runError: Self.refusedRunError) }
        // The quit may have stopped the background applies during those
        // waits: nothing is spawned after it. From here to the child's
        // registration nothing suspends, so the quit always sees it.
        guard !backgroundStopped else { return BackgroundApply(runError: Self.quitRunError) }
        var live = liveSessionIDs()
        live.remove(sessionID)
        let args = Self.cleanupArguments(
            sessionID: sessionID, workbenchID: workbenchID, live: live, applying: [], stopping: keys, stream: true
        )
        let child: SessionCleanupStream
        do {
            child = try streamer.streamCleanup(args: args, environment: environment)
        } catch {
            return BackgroundApply(runError: error.localizedDescription)
        }
        backgroundChildren[sessionID] = child
        defer { backgroundChildren[sessionID] = nil }
        let grace = backgroundStopGrace
        let timedOut = TimedOutFlag()
        let watchdog = Task { [sleep = backgroundSleep, limit = backgroundTimeLimit] in
            await sleep(limit)
            guard !Task.isCancelled else { return }
            timedOut.set()
            Self.stop(child, within: grace)
        }
        var done: SessionCleanupPlan?
        for await line in child.lines {
            if case let .done(plan)? = SessionCleanupEvent.decode(line: line) {
                done = plan
                break
            }
        }
        // A child that said `done` but does not exit is stopped after
        // `exitAfterDoneLimit`; either way its exit is awaited until it was
        // reaped, so the slot is freed only then.
        let lingering = done == nil ? nil : Task { [sleep = backgroundSleep, limit = exitAfterDoneLimit] in
            await sleep(limit)
            guard !Task.isCancelled else { return }
            Self.stop(child, within: grace)
        }
        let exit = await child.exit()
        lingering?.cancel()
        watchdog.cancel()
        if timedOut.isSet { return BackgroundApply(result: done, runError: SessionAutoCleanupOutcome.timeoutRunError) }
        if backgroundStopped { return BackgroundApply(runError: Self.quitRunError) }
        // A non-zero exit — after `done` too, a child stopped for not
        // exiting included — is a run that failed as a whole: never clean.
        guard exit.status == 0 else { return BackgroundApply(result: done, runError: exit.message) }
        guard let done else { return BackgroundApply(runError: Self.endedWithoutResultText) }
        return BackgroundApply(result: done)
    }

    /// Why a listing gave no list.
    enum HoldersError: LocalizedError, Equatable {
        case timedOut
        case quit
        case failed(String)

        var errorDescription: String? {
            switch self {
            case .timedOut: "listing the processes took too long and was stopped"
            case .quit: "the app quit while the processes were listed"
            case let .failed(message): message
            }
        }
    }

    /// The processes that hold session `sessionID`'s worktrees, for the Stop
    /// and Clean Up sheet (spec 2026-12-22-stop-and-clean-up): `workbench
    /// cleanup --session N --workbench W --live-session … --processes
    /// --json`, which stops nothing and takes no workbench slot. A listing
    /// still going after `holdersTimeLimit` gets SIGTERM to its process
    /// group and SIGKILL `backgroundStopGrace` later, and throws within
    /// another second even when its exit is never seen. Any failure throws:
    /// it is never read as an empty list.
    func sessionHolders(sessionID: Int64, workbenchID: Int64) async throws -> SessionHolderList {
        guard !backgroundStopped else { throw HoldersError.quit }
        guard let streamer else { throw CLIRunnerError.binaryNotFound }
        let environment = Self.cleanupEnvironment(await baseEnvironment())
        // As in `applyInBackground`: nothing is spawned after the quit, and
        // nothing suspends between this check and the child's registration.
        guard !backgroundStopped else { throw HoldersError.quit }
        var live = liveSessionIDs()
        live.remove(sessionID)
        let child = try streamer.streamCleanup(
            args: Self.holdersArguments(sessionID: sessionID, workbenchID: workbenchID, live: live),
            environment: environment
        )
        let run = UUID()
        holderChildren[run] = child
        defer { holderChildren[run] = nil }
        let ended = await Self.output(
            of: child, within: holdersTimeLimit, grace: backgroundStopGrace, sleep: backgroundSleep
        )
        guard !backgroundStopped else { throw HoldersError.quit }
        guard let ended else { throw HoldersError.timedOut }
        guard ended.exit.status == 0 else { throw HoldersError.failed(ended.exit.message) }
        return try JSONDecoder().decode(SessionHolderList.self, from: Data(ended.lines.joined(separator: "\n").utf8))
    }

    /// Everything `child` printed and its exit; nil once `limit` stopped it,
    /// at most `grace` and a second after the stop.
    nonisolated private static func output(
        of child: SessionCleanupStream,
        within limit: Duration,
        grace: Duration,
        sleep: @escaping @Sendable (Duration) async -> Void
    ) async -> (lines: [String], exit: SessionCleanupStream.Exit)? {
        let timedOut = TimedOutFlag()
        let ended: (lines: [String], exit: SessionCleanupStream.Exit)? = await withCheckedContinuation { waiter in
            let once = ResumeOnce(waiter)
            let watchdog = Task {
                await sleep(limit)
                guard !Task.isCancelled else { return }
                timedOut.set()
                stop(child, within: grace)
                await awaitExitOnly(of: child, within: grace + .seconds(1), sleep: sleep)
                _ = once.resume(returning: nil)
            }
            Task {
                var lines: [String] = []
                for await line in child.lines { lines.append(line) }
                let exit = await child.exit()
                if once.resume(returning: (lines, exit)) { watchdog.cancel() }
            }
        }
        return timedOut.isSet ? nil : ended
    }

    /// The quit (board #1716): every background apply and every listing
    /// running gets SIGTERM to its process group and SIGKILL
    /// `backgroundStopGrace` later; returns
    /// once each was reaped (bounded by the grace and a second), so no old
    /// cleanup outlives the app to race the next launch's. No background
    /// apply and no listing starts after it. The deleted rows keep `delete_requested_at`:
    /// the next launch queues them again.
    func stopBackgroundApplies() async {
        backgroundStopped = true
        let children = Array(backgroundChildren.values) + Array(holderChildren.values)
        let grace = backgroundStopGrace
        let sleep = backgroundSleep
        await withTaskGroup(of: Void.self) { group in
            for child in children {
                Self.stop(child, within: grace)
                group.addTask { await Self.awaitExitOnly(of: child, within: grace + .seconds(1), sleep: sleep) }
            }
        }
    }

    /// Whether a background apply runs for session `sessionID`.
    func isApplyingInBackground(sessionID: Int64) -> Bool {
        backgroundChildren[sessionID] != nil
    }

    nonisolated static let quitRunError = "the app quit during the cleanup"
    nonisolated static let refusedRunError = "the cleanup was not started"

    nonisolated private static func stop(_ child: SessionCleanupStream, within grace: Duration) {
        if let stopWithin = child.stopWithin { stopWithin(grace) } else { child.stop() }
    }

    /// Waits for `child` to exit, at most `limit`; it is never stopped here.
    nonisolated private static func awaitExitOnly(
        of child: SessionCleanupStream, within limit: Duration, sleep: @escaping @Sendable (Duration) async -> Void
    ) async {
        await withCheckedContinuation { (waiter: CheckedContinuation<Void, Never>) in
            let once = ResumeOnce(waiter)
            let timer = Task {
                await sleep(limit)
                _ = once.resume()
            }
            Task {
                _ = await child.exit()
                if once.resume() { timer.cancel() }
            }
        }
    }

    // MARK: Running

    private func beginRun(_ scope: SessionCleanupScope, phase: SessionCleanupPhase) -> Int {
        let serial = runSerials[scope, default: 0] + 1
        runSerials[scope] = serial
        stoppedAtLimit[scope] = nil
        phases[scope] = phase
        return serial
    }

    private enum Outcome {
        case success(SessionCleanupPlan)
        case failure(String)
    }

    private func runCleanup(_ args: [String]) async -> Outcome {
        guard let runner else { return .failure(CLIRunnerError.binaryNotFound.localizedDescription) }
        let environment = Self.cleanupEnvironment(await baseEnvironment())
        do {
            let data = try await runner.runCleanupCommand(args: args, environment: environment)
            return .success(try JSONDecoder().decode(SessionCleanupPlan.self, from: data))
        } catch {
            return .failure(error.localizedDescription)
        }
    }

    /// The failure of a plan its time limit stopped.
    nonisolated static func overLimitText(_ limit: Duration) -> String {
        let minutes = max(1, Int(limit.components.seconds / 60))
        return "Checking took longer than \(minutes) min and was stopped (a worktree may be unreadable)."
    }

    /// `base` without `WATCHTOWER_TERMINAL_SESSION_ID` (spec §4).
    nonisolated static func cleanupEnvironment(_ base: [String: String]) -> [String: String] {
        var environment = base
        environment[terminalSessionVariable] = nil
        return environment
    }

    /// `workbench cleanup --session S --workbench W [--live-session L]…
    /// [--apply --item K… --stop-process P…] [--automatic] --json
    /// [--stream]`. Values travel as `--flag=value`, so a key is never read
    /// as a flag. `keys` (`--stop-process`) go with an apply only.
    nonisolated static func cleanupArguments(
        sessionID: Int64,
        workbenchID: Int64,
        live: Set<Int64>,
        applying items: [String]? = nil,
        stopping keys: [String] = [],
        automatic: Bool = false,
        stream: Bool = false
    ) -> [String] {
        var args = ["workbench", "cleanup", "--session=\(sessionID)", "--workbench=\(workbenchID)"]
        args += live.sorted().map { "--live-session=\($0)" }
        if let items {
            args += ["--apply"] + items.map { "--item=\($0)" } + keys.map { "--stop-process=\($0)" }
        }
        if automatic { args.append(automaticFlag) }
        return args + ["--json"] + (stream ? ["--stream"] : [])
    }

    /// `workbench cleanup --session S --workbench W [--live-session L]…
    /// --processes --json`: read-only, it signals nothing.
    nonisolated static func holdersArguments(sessionID: Int64, workbenchID: Int64, live: Set<Int64>) -> [String] {
        ["workbench", "cleanup", "--session=\(sessionID)", "--workbench=\(workbenchID)"]
            + live.sorted().map { "--live-session=\($0)" } + ["--processes", "--json"]
    }

    /// `workbench cleanup --workbench W --sweep [--live-session L]…
    /// [--apply --item K…] --json --stream` (spec §4: a sweep names no
    /// session). Only the Clean Up screen sweeps, and it always streams.
    nonisolated static func sweepArguments(
        workbenchID: Int64, live: Set<Int64>, applying items: [String]? = nil
    ) -> [String] {
        var args = ["workbench", "cleanup", "--workbench=\(workbenchID)", "--sweep"]
        args += live.sorted().map { "--live-session=\($0)" }
        if let items { args += ["--apply"] + items.map { "--item=\($0)" } }
        return args + ["--json", "--stream"]
    }

    /// "x: git refused …; feat/x: …" over the items whose removal failed;
    /// nil when none did.
    nonisolated static func itemFailures(_ result: SessionCleanupPlan) -> String? {
        let failed = result.items.filter { !$0.error.isEmpty }
        guard !failed.isEmpty else { return nil }
        return failed.map { "\($0.name.isEmpty ? $0.key : $0.name): \($0.error)" }.joined(separator: "; ")
    }
}

/// Set once by a background apply's watchdog when its time limit stopped it.
private final class TimedOutFlag: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false

    var isSet: Bool { lock.withLock { value } }

    func set() {
        lock.withLock { value = true }
    }
}

/// Resumes a continuation once, whichever caller comes first.
private final class ResumeOnce<Value: Sendable>: @unchecked Sendable {
    private let lock = NSLock()
    private var waiter: CheckedContinuation<Value, Never>?

    init(_ waiter: CheckedContinuation<Value, Never>) {
        self.waiter = waiter
    }

    /// True for the caller that resumed it.
    func resume(returning value: Value) -> Bool {
        let taken: CheckedContinuation<Value, Never>? = lock.withLock {
            defer { waiter = nil }
            return waiter
        }
        taken?.resume(returning: value)
        return taken != nil
    }
}

private extension ResumeOnce where Value == Void {
    func resume() -> Bool { resume(returning: ()) }
}

/// Coalesces a streamed run's events (spec §7): the first event goes at
/// once, later ones wait until `interval` has passed since the last batch.
@MainActor
private final class SessionCleanupEventBatches {
    private let interval: Duration
    private let deliver: @MainActor ([SessionCleanupEvent]) -> Void
    private var pending: [SessionCleanupEvent] = []
    private var lastBatch: ContinuousClock.Instant?
    private var timer: Task<Void, Never>?

    init(interval: Duration, deliver: @escaping @MainActor ([SessionCleanupEvent]) -> Void) {
        self.interval = interval
        self.deliver = deliver
    }

    func add(_ event: SessionCleanupEvent) {
        pending.append(event)
        guard timer == nil else { return }
        guard let lastBatch, ContinuousClock.now - lastBatch < interval else { return flush() }
        let due = lastBatch + interval
        timer = Task { [weak self] in
            try? await Task.sleep(until: due)
            guard !Task.isCancelled else { return }
            self?.flush()
        }
    }

    func flush() {
        timer?.cancel()
        timer = nil
        guard !pending.isEmpty else { return }
        let batch = pending
        pending = []
        lastBatch = .now
        deliver(batch)
    }
}

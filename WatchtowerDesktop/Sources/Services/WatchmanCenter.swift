import Foundation
import GRDB
import Observation
import WatchtowerCore

/// The Watchman section of Project setup (#1823, #2730) over `watchtower watchman …`:
/// `status --json` for the screen, `learn --workbench N --start --json`
/// (Start learning, after the owner has seen the estimate) and
/// `backtest --workbench N --json` (Run backtest / Retry). App-wide on
/// `AppState`, so a learning pass or a backtest the owner started keeps its
/// busy line when the section closes and opens again.
///
/// Both owner verbs block until the CLI finishes (a backtest takes minutes);
/// meanwhile `watch()` rereads the status every `pollInterval` for the
/// progress line. `editing` holds each learned workbench's `profile --json`,
/// with `profile set|unpin` for its rules, and each workbench's goal.
/// `setup(workbench:)` is a project's merge choice, goal and limits.
///
/// Phase 2 (#1823, D47): the arming controls — Watchman / Take back
/// on the session strip and the target panel, the tray's Hand all running
/// sessions — go through `watchman arm|disarm --json` (one implementation of
/// arming, its sidecar and git hooks) and read the arming from the status.
///
/// Watchman mode (spec 2026-12-09-watchman-mode §4): which sessions Watchman
/// has comes from the database itself (`observeArming`), so a session armed
/// or taken back from the CLI, the phone or the daemon flips its pane here
/// within a second.
@MainActor
@Observable
final class WatchmanCenter {
    nonisolated static let pollInterval: Duration = .seconds(3)
    /// How often a session strip on screen rereads while its workbench still
    /// learns: its chip's percent follows the learner (tuning spec §3).
    nonisolated static let learningPollInterval: Duration = .seconds(30)
    /// A whole backtest: up to 8 × 30 model calls plus the judge.
    nonisolated static let backtestTimeout: TimeInterval = 6 * 3600
    /// The first learning pass runs under its own budget in the CLI.
    nonisolated static let learnTimeout: TimeInterval = 2 * 3600
    /// `profile set|unpin`: one row write each.
    nonisolated static let editTimeout: TimeInterval = 60

    private(set) var state: WatchmanSettingsState = .loading
    /// Workbenches whose `learn --start` this app runs now.
    private(set) var learningHere: Set<Int64> = []
    /// Workbenches whose `backtest` this app runs now.
    private(set) var backtestHere: Set<Int64> = []
    /// One line per workbench under its controls: busy, refused, failed.
    private(set) var notices: [Int64: String] = [:]
    /// A reread that failed while a status is on screen: the screen keeps
    /// the last status and shows this line.
    private(set) var readError: String?
    /// Profiles, goals and the lines of their failed reads and edits.
    private(set) var editing = WatchmanEditingData()

    /// The last status read: the arming the controls show; nil before one.
    private(set) var lastStatus: WatchmanStatus?
    /// Arming scopes whose `arm`/`disarm` (or its check) this app runs now.
    private(set) var armingHere: Set<WatchmanArmScope> = []
    /// Targets whose goal's merge rule is being saved. Here, not in the panel's model: a save outlives its view.
    private(set) var savingMergeCaps: Set<Int64> = []
    /// What the last command of a scope said: a failed arm or take back, a
    /// warning. The control shows `armNotice`.
    private(set) var armNotices: [WatchmanArmScope: String] = [:]
    /// The unprotected main branch a scope's notice warns of. Read through
    /// `protectionRisk`: a newer notice without that line leaves it stale.
    private var armRisks: [WatchmanArmScope: WatchmanProtectionRisk] = [:]
    /// Scopes whose `accept-unprotected` runs, and what the last one said
    /// when it failed.
    private(set) var acceptingRisk: Set<WatchmanArmScope> = []
    private(set) var acceptErrors: [WatchmanArmScope: String] = [:]
    /// Sessions taken back here while finished, with the armed targets still
    /// over each, from the database; empty until the first read after the
    /// Take back. A session leaves once no target is left. In memory only.
    private var takenBackUnder: [Int64: [Int64]] = [:]
    /// Every session Watchman has, from the database; nil until its first
    /// read. A failed reread keeps the last one.
    private(set) var armings: [Int64: WatchmanArmedState]?
    /// The sessions under another one's Watchman view that wait for the owner (`WatchmanArmingQueries.sessionsWaiting`),
    /// of the same read as `armings`.
    private(set) var sessionsWaiting: Set<Int64> = []
    /// Live sessions whose goal Watchman reached; their Watchman view stays
    /// on screen with the report (spec D12).
    private(set) var reachedSessions: Set<Int64> = []
    /// The ones of `reachedSessions` that Watchman had: only their button says "Goal reached". A session never handed
    /// over can work under a reached goal too.
    private(set) var reachedByWatchman: Set<Int64> = []
    /// Called after a read changed who Watchman has or whose goal it reached: the workbench layouts save the
    /// Watchman views this gives (`WorkbenchesViewModel.keepWatchmanPanes`). It gets the `armings` from before that read,
    /// nil at the first one.
    @ObservationIgnored var armingChanged: (@MainActor (_ before: [Int64: WatchmanArmedState]?) -> Void)?
    /// The time the strip's "6 h" counts to, moved on once a minute.
    private(set) var now: Date
    /// The bar after a Take back: one at a time, the newest. In memory only:
    /// after a restart the session stays the owner's, with no Undo.
    private(set) var takeBackToast: WatchmanTakeBackToast?
    /// The arm or instruction sheet on screen. Setting it (or nil, Cancel)
    /// drops the last confirm's failure line.
    var sheet: WatchmanArmSheetRequest? {
        didSet {
            sheetGeneration += 1
            guard sheet?.token != oldValue?.token else { return }
            sheetError = nil
            oldValue?.goal?.close()
        }
    }
    /// Bumped by every sheet change (opened, replaced, cancelled): a sheet
    /// whose read started before one is not opened.
    @ObservationIgnored private var sheetGeneration = 0
    /// Scopes whose sheet is being opened (the check, the read), with the
    /// sheet generation each open started in. An open that another sheet
    /// made stale (the generation moved on) no longer blocks a fresh one.
    @ObservationIgnored private var opening: [WatchmanArmScope: Int] = [:]

    /// Starts opening `scope`'s sheet; nil while a current open of it runs.
    private func beginOpening(_ scope: WatchmanArmScope) -> Int? {
        if let started = opening[scope], started == sheetGeneration { return nil }
        opening[scope] = sheetGeneration
        return sheetGeneration
    }

    /// Ends an open: only its own entry (a fresh open may have replaced it).
    private func endOpening(_ scope: WatchmanArmScope, _ generation: Int) {
        if opening[scope] == generation { opening[scope] = nil }
    }
    /// The sheet's confirm runs now (the check again, the arm or the save):
    /// its buttons wait.
    private(set) var confirming = false
    /// The sheet's last confirm failed: `Could not save: …` with Retry; the
    /// sheet and its text stay.
    private(set) var sheetError: String?
    /// The last instruction the app saw per session or target (the
    /// database read before a sheet, a status read, a hand-over, a save):
    /// the chip's tooltip, and the sheet's pre-fill when the read fails.
    private(set) var instructions: [WatchmanArmScope: String] = [:]
    /// A session's title for the arm sheet's list; AppState wires the
    /// workbench sessions. nil: "Session N".
    @ObservationIgnored var sessionTitle: (Int64) -> String? = { _ in nil }
    /// Reads a scope's stored instruction from `watchman_instructions`
    /// (`WatchmanInstructionQueries`) right before a sheet opens, so a text
    /// kept over Take back or a restart pre-fills it (D7). AppState wires
    /// the database; nil: only what this app saw.
    @ObservationIgnored var readInstruction: (@Sendable (WatchmanArmScope) async throws -> String)?
    /// Reads a workbench's project goal from `watchman_instructions`
    /// (`WatchmanInstructionQueries.workbenchText`) on each `refresh()`, for
    /// the section's goal. AppState wires the database; nil: no read.
    @ObservationIgnored var readGoal: (@Sendable (Int64) async throws -> String)?
    /// The section's goal Save (#2727 §6): a compare-and-set of the goal on
    /// the text the field loaded, in one database write
    /// (`WatchmanInstructionQueries.saveWorkbenchText`). AppState wires the
    /// database; nil: Save reports it cannot write.
    @ObservationIgnored var writeGoal: (@Sendable (WatchmanGoalSave) async throws -> WatchmanGoalSaveOutcome)?
    /// Reads a project's setup rows (`WatchmanProjectSettingsQueries`) for
    /// `setup(workbench:)`. AppState wires the database; nil: the read fails
    /// with its line.
    @ObservationIgnored var readProjectRows: (@Sendable (Int64) async throws -> WatchmanProjectRows?)?
    /// One per workbench, so a running save outlives the view.
    @ObservationIgnored private var setups: [Int64: WatchmanProjectSetupModel] = [:]

    /// The strip menu's Journal and a goal-less session's Journal ›: the
    /// Inbox's journal narrowed to that session
    /// (`AppState.openWatchmanJournal(session:)`). nil: the item is off.
    @ObservationIgnored var openJournal: ((_ session: Int64) -> Void)?
    /// Reads the goal a session's or a target's sheet opens with (`WatchmanGoalQueries`;
    /// `shown`: the one its Watchman view shows). AppState wires the
    /// database; nil: the sheet does not open and says why.
    @ObservationIgnored var readGoalSnapshot:
        (@Sendable (_ scope: WatchmanArmScope, _ shown: Bool) async throws -> WatchmanGoalSnapshot?)?
    /// How each session stands with the tray (`WatchmanGoalQueries`), which
    /// hands over the ready ones only. AppState wires the database; nil: the
    /// tray's sheet does not open and says why.
    /// Sheets whose check after a workbench merge failed: their next Reload
    /// checks again.
    @ObservationIgnored var readTrayStandings: (@Sendable () async throws -> [Int64: WatchmanTrayStanding])?
    /// The sheet's Project settings: the workbench's Project setup at Watchman. nil: no link.
    @ObservationIgnored var openProjectSettings: ((_ workbench: Int64) -> Void)?
    /// Reads what a session's Watchman view shows (`WatchmanSessionSnapshot`);
    /// nil from it: the session has no goal (the phase-2 look). AppState
    /// wires the database; nil: the view says it cannot read.
    @ObservationIgnored var readPanel: (@Sendable (_ session: Int64) async throws -> WatchmanSessionSnapshot?)?
    /// Reads one decision by its id: a line the panel's capped list no
    /// longer holds (the chat, Left for you) still opens. nil: not wired.
    @ObservationIgnored var readItem: (@Sendable (_ id: Int64) async throws -> WatchmanItem?)?
    /// The app's journal, whose OK and Correct… the session view shares.
    @ObservationIgnored var journal: (() -> WatchmanJournalViewModel?)?
    /// The presses on blocked tasks, shared by every session's panel and the journal, so leaving a detail loses none.
    @ObservationIgnored private(set) lazy var blocks = WatchmanBlockDesk { [weak self] action in
        await self?.settle(action) ?? .failed(WatchmanSessionCopy.replyUnreadable)
    }
    /// Opens the journal at one item (`AppState.openWatchmanJournal(item:)`): a blocked task's Decide.
    @ObservationIgnored var openJournalItem: ((_ item: Int64) -> Void)?
    /// The open goal chats, one per goal; nil: the view shows no chat.
    @ObservationIgnored var chats: WatchmanChats?
    /// The models of the Watchman views on screen.
    let openViews = WatchmanOpenViews()
    /// The goal's fields as the owner left a sheet for Project settings; the
    /// scope's next sheet takes them. In memory only.
    @ObservationIgnored private var leftGoals: [WatchmanArmScope: WatchmanArmSheetModel] = [:]
    /// The same for an instruction he changed, with the text it was typed
    /// over: for the scope's next hand-over sheet.
    @ObservationIgnored private var leftInstructions: [WatchmanArmScope: (text: String, over: String)] = [:]

    @ObservationIgnored private let runner: any CLIRunnerProtocol
    @ObservationIgnored private let sleep: @Sendable (Duration) async throws -> Void
    @ObservationIgnored private let clock: () -> Date
    @ObservationIgnored private var armingPool: DatabasePool?
    @ObservationIgnored private var armingTasks: [Task<Void, Never>] = []
    /// Arming reads are numbered as they start; one that a later read
    /// overtook publishes nothing.
    @ObservationIgnored private var armingReads = 0
    @ObservationIgnored private var armingApplied = 0
    @ObservationIgnored private(set) var armingReadFailed = false
    @ObservationIgnored private var toastTimer: Task<Void, Never>?
    /// The status read the controls started and that runs now: controls
    /// appearing together share it.
    @ObservationIgnored private var inFlightRead: Task<Void, Never>?
    /// Bumped by every read: an older reply never overwrites a newer one.
    @ObservationIgnored private var readToken = 0
    /// Per workbench, bumped by every profile read.
    @ObservationIgnored private var profileTokens: [Int64: Int] = [:]
    /// Per workbench, bumped by every goal read and every saved goal: a read
    /// that a newer read or a save overtook publishes nothing.
    @ObservationIgnored private var goalTokens: [Int64: Int] = [:]
    /// Learned workbenches whose profile read ended (read or failed) since
    /// the last `refresh()`; a cancelled read leaves its workbench out, so
    /// the next read retries it.
    @ObservationIgnored private var profilesAsked: Set<Int64> = []
    /// Bumped by `refresh()`: a profile read started before it never marks
    /// its workbench read for the new round.
    @ObservationIgnored private var profileGeneration = 0

    /// `status`, `armings`, `waiting`, `reached`: ones already read (a design shot draws the
    /// controls on them); the app reads its own.
    init(
        runner: any CLIRunnerProtocol,
        sleep: @escaping @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        clock: @escaping () -> Date = { Date() },
        status: WatchmanStatus? = nil,
        armings: [Int64: WatchmanArmedState]? = nil,
        waiting: Set<Int64> = [],
        reached: Set<Int64> = []
    ) {
        self.runner = runner
        self.sleep = sleep
        self.clock = clock
        now = clock()
        self.armings = armings
        sessionsWaiting = waiting
        reachedSessions = reached
        reachedByWatchman = reached
        lastStatus = status
        daemon = status?.daemon ?? .unknown
        if let status { remember(status) }
    }

    /// Each armed session's own instruction, as the status printed it.
    private func remember(_ status: WatchmanStatus) {
        for session in status.armedSessions.values {
            instructions[.session(session.id)] = session.instructions
        }
    }

    /// `daemon_running` of the last status read; unknown before one, or
    /// from a CLI that does not print it (the journal's daemon line).
    private(set) var daemon: WatchmanDaemonState = .unknown

    /// A learning pass or a backtest is under way here or in the daemon.
    var needsPolling: Bool {
        if !learningHere.isEmpty || !backtestHere.isEmpty { return true }
        return lastStatus?.workbenches.contains { row in
            // A relabel pass runs in the daemon: keep reading until it is done.
            if row.isRelabelling { return true }
            switch WatchmanWorkbenchPhase.of(row) {
            case .learning, .running: return true
            default: return false
            }
        } ?? false
    }

    func phase(of row: WatchmanWorkbenchStatus) -> WatchmanWorkbenchPhase {
        WatchmanWorkbenchPhase.of(
            row, learningHere: learningHere.contains(row.workbench), backtestHere: backtestHere.contains(row.workbench)
        )
    }

    // MARK: - Reads

    func load() async {
        readToken += 1
        let token = readToken
        do {
            let data = try await runner.run(args: ["watchman", "status", "--json"])
            let status = try JSONDecoder().decode(WatchmanStatus.self, from: data)
            guard token == readToken else { return }
            if status.ok {
                lastStatus = status
                daemon = status.daemon
                readError = nil
                remember(status)
                apply()
            } else {
                readFailed(Self.replyError(data) ?? "the status reply was not ok")
            }
        } catch {
            guard token == readToken, !(error is CancellationError) else { return }
            readFailed(CLIRunnerError.line(error))
        }
        // Also after a failed read: the workbenches of the last status read.
        await loadNewProfiles()
    }

    /// Reads everything again: the status, each learned workbench's
    /// profile and the goals. Opening the section and **Retry** run it.
    func refresh() async {
        profilesAsked.removeAll()
        profileGeneration += 1
        await load()
        await loadGoals()
    }

    /// Replaces the section only when no status was read yet.
    private func readFailed(_ message: String) {
        if lastStatus == nil {
            state = .readFailed(message)
        } else {
            readError = message
        }
    }

    /// Reads once, then again every `pollInterval` while something runs.
    /// The view restarts it whenever `needsPolling` changes.
    func watch() async {
        await refresh()
        while needsPolling, !Task.isCancelled {
            do { try await sleep(Self.pollInterval) } catch { return }
            guard !Task.isCancelled else { return }
            await load()
        }
    }

    // MARK: - Owner verbs

    func startLearning(workbench: Int64) async {
        guard learningHere.insert(workbench).inserted else { return }
        notices[workbench] = nil
        apply()
        let args = ["watchman", "learn", "--workbench", String(workbench), "--start", "--json"]
        let failure = await call(args, origin: .owner, timeout: Self.learnTimeout).failure
        learningHere.remove(workbench)
        if let failure { notices[workbench] = WatchmanSettingsCopy.learnFailed(failure) }
        await load()
    }

    func runBacktest(workbench: Int64) async {
        // Reads the last polled status; the CLI's own refusal while the relabel pass is unfinished is the backstop.
        guard lastStatus?.workbench(workbench)?.isRelabelling != true else { return }
        guard backtestHere.insert(workbench).inserted else { return }
        notices[workbench] = nil
        apply()
        let args = ["watchman", "backtest", "--workbench", String(workbench), "--json"]
        let outcome = await call(args, origin: .owner, timeout: Self.backtestTimeout)
        backtestHere.remove(workbench)
        // A run that started and failed is a `failed` row the status shows
        // with its error; the notice is only for a call that never got that far.
        if let failure = outcome.failure, !Self.hasBacktestRow(outcome.stdout) {
            notices[workbench] = failure == "busy" ? WatchmanSettingsCopy.busy : failure
        }
        await load()
    }

    // MARK: - Arming

    /// `arm` and `disarm` print their reply at once, after the branch
    /// protection check (15 s budget) at most.
    nonisolated static let armTimeout: TimeInterval = 120
    /// One model call, which the CLI ends after 90 s.
    nonisolated static let draftTimeout: TimeInterval = 120

    /// Why the controls have no fresh arming to show: the last read failed
    /// (with or without an older status on screen); nil otherwise.
    var armingReadError: String? {
        if let readError { return readError }
        if case let .readFailed(message) = state { return message }
        return nil
    }

    /// Rereads the status for a control, the panel or the tray that became
    /// visible (an arm made elsewhere shows then). No timer: only appearing
    /// rereads. Reads already running are shared, not repeated.
    func reread() async {
        if let inFlightRead { return await inFlightRead.value }
        let read = Task { await load() }
        inFlightRead = read
        await read.value
        inFlightRead = nil
    }

    /// `reread`, then again every `learningPollInterval` while `workbench`
    /// is still learning (nil: once), until the calling task ends — the
    /// session strip, whose chip reads `Watchman · learning <p>%` meanwhile.
    func reread(followingLearning workbench: Int64?) async {
        await reread()
        guard let workbench else { return }
        while lastStatus?.workbench(workbench)?.isStillLearning == true, !Task.isCancelled {
            do { try await sleep(Self.learningPollInterval) } catch { return }
            guard !Task.isCancelled else { return }
            await reread()
        }
    }

    /// Hand to Watchman: `arm --check` first, then always the sheet — the
    /// moment to give the session an instruction (tuning spec §2): the
    /// first-time one on a first time or a warning, the short one
    /// otherwise, the tray's for every running session. `workbench` names
    /// the first-time sheet; `title` the session or target the short one
    /// names (nil: the session's own title, else its id). The field is
    /// pre-filled with the scope's stored instruction (`storedInstruction`);
    /// the tray's starts empty. True when the sheet opened — the tray then
    /// brings the main window up for it.
    /// One sheet at a time: while one is open nothing replaces it (the tray
    /// only brings it up, so a draft is never lost), and a press while the
    /// same scope's sheet is being opened does nothing.
    @discardableResult
    func handTo(_ scope: WatchmanArmScope, workbench: String?, title: String? = nil) async -> Bool {
        if sheet != nil { return true }
        if let started = opening[scope], started == sheetGeneration { return false }
        guard armingHere.insert(scope).inserted, let generation = beginOpening(scope) else { return false }
        defer { endOpening(scope, generation) }
        armNotices[scope] = nil
        acceptErrors[scope] = nil
        var goal: WatchmanArmSheetModel?
        if scope != .allRunning {
            switch await goalSnapshot(scope, shown: false) {
            case let .failure(problem):
                armingHere.remove(scope)
                armNotices[scope] = problem.line
                return false
            case let .success(snapshot):
                goal = await goalModel(snapshot, editing: false)
            }
        }
        let tray = scope == .allRunning ? await checkAllRunning() : TrayCheck(check: await check(scope))
        armingHere.remove(scope)
        switch tray.check {
        case let .failed(message):
            armNotices[scope] = WatchmanArmingCopy.armFailed(message)
            return false
        case let .reply(reply):
            if let refusal = Self.allRunningRefusal(scope, reply, tray) {
                armNotices[scope] = refusal
                return false
            }
            // The tray's field starts empty and never clears: no read.
            let stored = scope == .allRunning ? StoredInstruction(field: "", known: "") : await storedInstruction(scope)
            // Another sheet opened (or one was opened and cancelled) meanwhile: it wins.
            guard sheet == nil, sheetGeneration == generation else { return sheet != nil }
            remember(stored, scope)
            let (instruction, notice) = takeLeftInstruction(scope, stored)
            var request = makeSheet(scope, workbench: workbench, title: title, reply: reply, instruction: instruction,
                                    stored: stored.known, notice: notice, tray: tray, goal: goal)
            request.filled = stored.field
            present(request)
            return true
        }
    }

    /// What a sheet opens with: the field's text, and the stored text when
    /// a fresh database read says what it is (nil otherwise: an empty field
    /// then never clears it).
    struct StoredInstruction {
        let field: String
        let known: String?
    }

    /// The scope's stored instruction. Only a successful database read makes
    /// it known; when the read fails the last text this app saw only fills
    /// the field, since another writer may have changed it since. Nothing is
    /// remembered here: the caller does (`remember`) once its read is still
    /// current, so a stale read never puts old text in the chip's tooltip.
    private func storedInstruction(_ scope: WatchmanArmScope) async -> StoredInstruction {
        if let readInstruction, let text = try? await readInstruction(scope) {
            return StoredInstruction(field: text, known: text)
        }
        return StoredInstruction(field: instructions[scope] ?? "", known: nil)
    }

    /// Keeps a fresh read's text as the last one this app saw.
    private func remember(_ stored: StoredInstruction, _ scope: WatchmanArmScope) {
        if let known = stored.known { instructions[scope] = known }
    }

    /// The tray's Hand all running sessions to Watchman: the same check and
    /// sheet as a control's. True when the sheet opened.
    func handAllRunning() async -> Bool {
        await handTo(.allRunning, workbench: nil)
    }

    /// Instruction… on an armed chip or panel: the edit sheet, pre-filled
    /// with the scope's stored instruction (`storedInstruction`).
    /// The same one-sheet rule as `handTo`.
    func editInstruction(_ scope: WatchmanArmScope, title: String? = nil) async {
        guard scope != .allRunning, sheet == nil, let generation = beginOpening(scope) else { return }
        defer { endOpening(scope, generation) }
        let stored = await storedInstruction(scope)
        guard sheet == nil, sheetGeneration == generation else { return }
        remember(stored, scope)
        sheet = WatchmanArmSheetRequest(
            scope: scope, sessions: [], instruction: stored.field, stored: stored.known,
            content: .edit(subject: subject(scope, title)))
    }

    /// The sheet's Hand over or Save with the field's text: arms its scope
    /// (or saves the instruction) and closes it. A failure keeps the sheet
    /// and its text with `Could not save: …`; Retry calls this again.
    /// Every running session (the tray) is checked again first: when the
    /// running set changed since the sheet opened, the sheet shows the new
    /// set and asks again; otherwise exactly the confirmed sessions are armed
    /// (`--only`; those without a goal are left out, `checkAllRunning`),
    /// so a session started meanwhile is never armed unseen. One
    /// confirm at a time; a sheet dismissed during the check arms nothing.
    /// `token` is the sheet the button was pressed on: a sheet replaced
    /// before this runs is not confirmed.
    func confirmSheet(token: UUID, instruction: String) async {
        guard !confirming, let request = sheet, request.token == token, request.content.canConfirm,
              request.goal?.canSave != false else { return }
        confirming = true
        sheetError = nil
        defer { confirming = false }
        if let goal = request.goal {
            goal.beginSave()
            if await mergingStops(request, goal) { return }
        }
        switch request.content.mode {
        case .edit:
            await saveInstruction(request, text: instruction)
        case .firstTime, .short:
            let flag = Self.instructionFlag(instruction, stored: request.stored, tray: false)
            guard let goal = request.goal else { return }
            if goal.save == .goalThenArm {
                await handOverTarget(request, goal, instruction: flag)
            } else {
                await handOver(request, goal, instruction: flag)
            }
        case .goal:
            guard let goal = request.goal else { return }
            switch goal.save {
            case .handOver: await handOver(request, goal, instruction: nil)
            case .goalOnly: await saveGoalOnly(request, goal)
            case .goalThenArm: break // a target has no Goal and criteria…
            }
        case .tray:
            await confirmAllRunning(request, instruction: instruction)
        }
    }

    /// A hand-over's check; the rest is the tray's.
    private struct TrayCheck {
        /// Its reply lists the sessions to hand over.
        var check: WatchmanArmCheck
        var leftOut = WatchmanLeftOut()
        /// Watchman merges into main for at least one of them.
        var mergesMain = false
        /// Sessions run and Watchman has each of them.
        var allHeld = false
    }

    /// The tray's check: every running session, then, when some are not
    /// ready, only the ready ones, so the sheet never shows what a left-out
    /// session's workbench would turn on.
    private func checkAllRunning() async -> TrayCheck {
        let all = await check(.allRunning)
        guard case let .reply(reply) = all, let running = reply.sessions, !running.isEmpty else { return TrayCheck(check: all) }
        let standings: [Int64: WatchmanTrayStanding]
        do {
            guard let readTrayStandings else { throw EditProblem(line: Self.goalStoreMissing) }
            standings = try await readTrayStandings()
        } catch {
            let line = (error as? EditProblem)?.line ?? CLIRunnerError.line(error)
            return TrayCheck(check: .failed(WatchmanArmingCopy.goalReadFailed(line)))
        }
        var tray = TrayCheck(check: all)
        var ready: [Int64] = []
        for id in running {
            switch standings[id] ?? .noGoal {
            case let .ready(mergesMain):
                ready.append(id)
                tray.mergesMain = tray.mergesMain || mergesMain
            case .noGoal: tray.leftOut.noGoal += 1
            case .mergingUnset: tray.leftOut.mergingUnset += 1
            case .reviewsUnset: tray.leftOut.reviewsUnset += 1
            case .held: break
            }
        }
        if ready.isEmpty {
            tray.check = .reply(WatchmanArmReply(sessions: []))
            tray.allHeld = tray.leftOut.isEmpty
        } else if ready.count < running.count {
            tray.check = await check(.allRunning, only: ready)
        }
        return tray
    }

    /// The tray's confirm: the running set, its goals and its projects'
    /// merging choices checked again, then exactly that set. A goal removed
    /// after this is refused by Go, and nothing is armed; a choice reset after
    /// this is not seen.
    private func confirmAllRunning(_ request: WatchmanArmSheetRequest, instruction: String) async {
        let tray = await checkAllRunning()
        // Another sheet (or none) since the press: this confirm is void.
        guard sheet?.token == request.token else { return }
        switch tray.check {
        case let .failed(message):
            sheetError = WatchmanArmingCopy.saveFailed(message)
        case let .reply(reply):
            if let refusal = Self.allRunningRefusal(.allRunning, reply, tray) {
                // Nothing runs any more: the sheet and the typed text stay.
                sheetError = refusal
            } else if Set(reply.sessions ?? []) != Set(request.sessions) || tray.mergesMain != request.content.mergesMain {
                let changed = Set(reply.sessions ?? []) != Set(request.sessions)
                sheet = makeSheet(.allRunning, workbench: nil, title: nil, reply: reply, instruction: instruction,
                                  stored: "",
                                  notice: reply.sessions?.isEmpty == false
                                      ? (changed ? WatchmanArmingCopy.sessionsChanged : WatchmanArmingCopy.mergingChanged) : nil,
                                  tray: tray)
            } else {
                await armAllRunning(request, instruction: Self.instructionFlag(instruction, stored: "", tray: true))
            }
        }
    }

    /// The `--instructions-file -` text a hand-over passes; nil passes no
    /// flag, so the stored text stays. The tray's empty field keeps each
    /// session's text; a single scope's empty field clears only a text the
    /// sheet was pre-filled with (the owner emptied it); an unknown stored
    /// text (nil) is never cleared.
    nonisolated static func instructionFlag(_ typed: String, stored: String?, tray: Bool) -> String? {
        if !blank(typed) { return typed }
        guard !tray, let stored, !blank(stored) else { return nil }
        return ""
    }

    /// Blank as Go sees it (`strings.TrimSpace`): a text of only U+200B is
    /// a goal there, so it is sent, never taken for an empty field.
    nonisolated private static func blank(_ text: String) -> Bool {
        WatchmanArmingCopy.goTrimmed(text).isEmpty
    }

    /// The arm behind the tray's sheet: on success it closes and remembers
    /// the text; on failure the sheet stays with the line.
    private func armAllRunning(_ request: WatchmanArmSheetRequest, instruction: String?) async {
        let scope = WatchmanArmScope.allRunning
        guard let outcome = await runArm(scope, only: request.sessions, instruction: instruction) else {
            // Nothing was sent: no set, or every session's arm or Take back runs.
            if sheet?.token == request.token {
                sheetError = request.sessions.isEmpty ? WatchmanArmingCopy.nothingToHandOver : WatchmanArmingCopy.armInProgress
            }
            return
        }
        let onScreen = sheet?.token == request.token
        if let failure = outcome.failure {
            if onScreen {
                sheetError = WatchmanArmingCopy.saveFailed(failure)
            } else {
                armNotices[scope] = WatchmanArmingCopy.armFailed(failure)
            }
        } else {
            if onScreen { sheet = nil }
            if let instruction {
                // Only the sessions the CLI armed: one dropped meanwhile kept its own text.
                let dropped = outcome.reply?.dropped ?? []
                let stored = Self.stored(instruction)
                for id in outcome.reply?.sessions ?? request.sessions where !dropped.contains(id) {
                    instructions[.session(id)] = stored
                }
            }
            showNotice(scope, outcome)
        }
        await load()
    }

    /// Edit mode's Save: `watchman instruct … --text-file -`, the text on
    /// stdin; the stored text as Go kept it (trimmed, clipped). An empty
    /// field over a stored text the sheet could not read reads it again
    /// first (Retry does too): none stored saves; a stored one replaces the
    /// sheet pre-filled with it, so it is cleared only once seen; a failed
    /// read refuses.
    private func saveInstruction(_ request: WatchmanArmSheetRequest, text: String) async {
        // An empty file clears: never over a stored text the owner did not see.
        if Self.blank(text), request.stored == nil {
            let stored = await storedInstruction(request.scope)
            guard sheet?.token == request.token else { return }
            guard let known = stored.known else {
                sheetError = WatchmanArmingCopy.instructionUnread
                return
            }
            remember(stored, request.scope)
            if !Self.blank(known) {
                sheet = WatchmanArmSheetRequest(
                    scope: request.scope, sessions: [], instruction: known, stored: known,
                    content: .edit(subject: request.content.subject ?? "", notice: WatchmanArmingCopy.instructionShown))
                return
            }
        }
        let args = ["watchman", "instruct"] + request.scope.flags() + ["--text-file", "-", "--json"]
        let outcome = await call(args, stdin: Data(text.utf8), timeout: Self.editTimeout)
        if let failure = outcome.failure {
            if sheet?.token == request.token { sheetError = WatchmanArmingCopy.saveFailed(failure) }
            return
        }
        let reply = try? JSONDecoder().decode(WatchmanInstructReply.self, from: outcome.stdout)
        instructions[request.scope] = reply?.instructions ?? Self.stored(text)
        if sheet?.token == request.token { sheet = nil }
        await load()
    }

    /// The text as Go stores it: trimmed and clipped.
    nonisolated private static func stored(_ text: String) -> String {
        WatchmanInstructionQueries.storedText(text)
    }

    /// Every running session is armed only as an explicit set: a check that
    /// lists none (nothing runs) or cannot list them (an older CLI) stops here.
    /// With sessions left out the sheet itself says why it lists none.
    private static func allRunningRefusal(_ scope: WatchmanArmScope, _ reply: WatchmanArmReply, _ tray: TrayCheck) -> String? {
        guard scope == .allRunning else { return nil }
        guard let sessions = reply.sessions else { return WatchmanArmingCopy.updateCLI }
        guard sessions.isEmpty, tray.leftOut.isEmpty else { return nil }
        return tray.allHeld ? WatchmanArmingCopy.allHeld : WatchmanArmingCopy.nothingToHandOver
    }

    private func makeSheet(
        _ scope: WatchmanArmScope,
        workbench: String?,
        title: String?,
        reply: WatchmanArmReply,
        instruction: String,
        stored: String?,
        notice: String? = nil,
        tray: TrayCheck,
        goal: WatchmanArmSheetModel? = nil
    ) -> WatchmanArmSheetRequest {
        let sessions = reply.sessions ?? []
        let names = sessions.map { id in sessionTitle(id).map { "#\(id) \($0)" } ?? WatchmanArmingCopy.sessionFallback(id) }
        let content = WatchmanArmSheetContent.handOver(
            scope, workbench: workbench, reply: reply, subject: subject(scope, title), sessions: names,
            leftOut: tray.leftOut, mergesMain: tray.mergesMain, notice: notice)
        return WatchmanArmSheetRequest(scope: scope, sessions: sessions, instruction: instruction, stored: stored,
                                       content: content, goal: goal)
    }

    /// "#41 Ship task 3": the given title, else the session's own.
    private func subject(_ scope: WatchmanArmScope, _ title: String?) -> String {
        var own = title
        if own == nil, case let .session(id) = scope { own = sessionTitle(id) }
        return WatchmanArmingCopy.subject(scope, title: own)
    }

    /// `watchman arm --check`: writes nothing.
    func check(_ scope: WatchmanArmScope, only: [Int64] = []) async -> WatchmanArmCheck {
        let outcome = await call(["watchman", "arm"] + scope.flags() + Self.onlyFlags(only) + ["--check", "--json"],
                                 timeout: Self.armTimeout)
        if let failure = outcome.failure { return .failed(failure) }
        guard let reply = try? JSONDecoder().decode(WatchmanArmReply.self, from: outcome.stdout) else {
            return .failed(WatchmanArmingCopy.replyUnreadable)
        }
        return .reply(reply)
    }

    /// `watchman arm`, then the status again. The scope's notice is the
    /// failure, or what the reply has to say (warnings, the D21 line, the
    /// sidecar note); an unreadable reply after exit 0 lets the status say.
    /// A press while the scope's arm or Take back runs does nothing (nil).
    /// `instruction` goes on stdin with `--instructions-file -` (nil: no
    /// flag, the stored text stays).
    @discardableResult
    func arm(_ scope: WatchmanArmScope, only: [Int64] = [], instruction: String? = nil) async -> WatchmanArmReply? {
        guard let outcome = await runArm(scope, only: only, instruction: instruction) else { return nil }
        if let failure = outcome.failure {
            armNotices[scope] = WatchmanArmingCopy.armFailed(failure)
        } else {
            showNotice(scope, outcome)
        }
        await load()
        return outcome.failure == nil ? outcome.reply : nil
    }

    /// One `watchman arm` call: its failure line, or its reply and the
    /// notice that stays under the control.
    struct ArmOutcome {
        let failure: String?
        let reply: WatchmanArmReply?

        /// After a success: what the reply has to say, or that the state is
        /// reread when the reply could not be read.
        var notice: String? {
            reply.map(WatchmanArmingCopy.armedNotice) ?? WatchmanArmingCopy.rereading
        }
    }

    /// What a successful arm leaves under the scope's control.
    private func showNotice(_ scope: WatchmanArmScope, _ outcome: ArmOutcome) {
        armNotices[scope] = outcome.notice
        armRisks[scope] = outcome.reply?.protectionRisk
        acceptErrors[scope] = nil
    }

    // MARK: - An unprotected main branch (#1490)

    /// The unprotected main branch the scope's notice warns of now.
    func protectionRisk(_ scope: WatchmanArmScope) -> WatchmanProtectionRisk? {
        guard let risk = armRisks[scope], armNotices[scope]?.contains(risk.warning) == true else { return nil }
        return risk
    }

    /// Accept for this repository: `watchman accept-unprotected`, then the
    /// warning goes from the open sheet and from every control whose own is
    /// only about repositories accepted here. A failure stays beside the button.
    func acceptRisk(_ risk: WatchmanProtectionRisk, scope: WatchmanArmScope) async {
        guard acceptingRisk.insert(scope).inserted else { return }
        defer { acceptingRisk.remove(scope) }
        acceptErrors[scope] = nil
        let outcome = await call(["watchman", "accept-unprotected"] + risk.repos.flatMap { ["--repo", $0] } + ["--json"],
                                 timeout: Self.editTimeout)
        if let failure = outcome.failure {
            acceptErrors[scope] = WatchmanArmingCopy.acceptFailed(failure)
            return
        }
        let accepted = Set(risk.repos)
        if let content = sheet?.content, let shown = content.protection, accepted.isSuperset(of: shown.repos) {
            sheet?.content = content.acceptingProtection()
        }
        for (other, shown) in armRisks where accepted.isSuperset(of: shown.repos) {
            let rest = armNotices[other]?.replacingOccurrences(of: shown.warning, with: "") ?? ""
            let left = rest.split(whereSeparator: \.isNewline).joined(separator: "\n")
            armNotices[other] = left.isEmpty ? nil : left
            armRisks[other] = nil
        }
    }

    // MARK: - The goal on the sheet (spec 2026-12-09-watchman-mode §3)

    /// Goal and criteria… on an armed session: the sheet on the goal its
    /// Watchman view shows, by the one-sheet rule of `handTo`. Its Save
    /// (`WatchmanArmSheetModel.save(_:editing:)`) never arms a session.
    /// `goal`: the goal target the view has on screen — a sheet on another
    /// one (the arming moved since) is refused, the view rereads.
    func editGoal(sessionID id: Int64, title: String? = nil, goal shownGoal: Int64? = nil) async {
        let scope = WatchmanArmScope.session(id)
        guard sheet == nil, let generation = beginOpening(scope) else { return }
        defer { endOpening(scope, generation) }
        armNotices[scope] = nil
        switch await goalSnapshot(scope, shown: true) {
        case let .failure(problem):
            armNotices[scope] = problem.line
        case let .success(snapshot):
            if let shownGoal, snapshot.goalTarget != shownGoal {
                armNotices[scope] = WatchmanArmingCopy.changedElsewhere
                return
            }
            guard let goal = await goalModel(snapshot, editing: true) else {
                armNotices[scope] = WatchmanArmingCopy.goalTakenBackNoTarget
                return
            }
            guard sheet == nil, sheetGeneration == generation else { return }
            present(WatchmanArmSheetRequest(scope: scope, sessions: [id], instruction: "", stored: nil,
                                            content: .goal(subject: subject(scope, title)), goal: goal))
        }
    }

    /// Puts the sheet on screen with the goal its scope's last one left, else
    /// with a draft when it needs one.
    private func present(_ request: WatchmanArmSheetRequest) {
        let goal = request.goal
        if let goal, let left = leftGoals.removeValue(forKey: request.scope) { goal.restore(left) }
        sheet = request
        if goal?.isStale == true {
            sheetError = WatchmanArmingCopy.changedElsewhere
        } else if let goal {
            draftIfNeeded(goal)
        }
    }

    /// The stored goal, or the line that says why it was not read: a failed
    /// read is never taken for "no goal".
    private func goalSnapshot(_ scope: WatchmanArmScope, shown: Bool) async -> Result<WatchmanGoalSnapshot, EditProblem> {
        do {
            guard let readGoalSnapshot else { throw EditProblem(line: Self.goalStoreMissing) }
            guard let snapshot = try await readGoalSnapshot(scope, shown) else {
                if case .target = scope { throw EditProblem(line: WatchmanArmingCopy.targetGone) }
                throw EditProblem(line: WatchmanArmingCopy.sessionGone)
            }
            return .success(snapshot)
        } catch {
            let line = (error as? EditProblem)?.line ?? CLIRunnerError.line(error)
            return .failure(EditProblem(line: WatchmanArmingCopy.goalReadFailed(line)))
        }
    }

    /// nil when the sheet could save nothing (`save(_:editing:)`).
    private func goalModel(_ snapshot: WatchmanGoalSnapshot, editing: Bool) async -> WatchmanArmSheetModel? {
        guard let save = WatchmanArmSheetModel.save(snapshot, editing: editing) else { return nil }
        let read = await readProject(snapshot, save, editing: editing)
        return WatchmanArmSheetModel(snapshot: snapshot, save: save, merging: read.merging, mergePick: read.pick,
                                     reviews: read.reviews, reviewPreFill: read.reviewPreFill, editing: editing)
    }

    /// What one `watchman settings get` says about the sheet's project.
    struct ProjectRead {
        var merging: WatchmanArmSheetModel.Merging
        var pick: WatchmanMergeChoice
        var reviews: WatchmanArmSheetModel.Reviews
        var reviewPreFill: [WatchmanReviewDoc: WatchmanReviewer]
    }

    /// Who merges and who approves on the snapshot's project, and what the
    /// questions start on. Merging is asked only by a hand-over on a project
    /// that never set it; who approves by a new hand-over (a goal edit of an
    /// armed session sets none, as Go skips them), for the documents the
    /// project has not stored.
    private func readProject(
        _ snapshot: WatchmanGoalSnapshot, _ save: WatchmanArmSheetModel.Save, editing: Bool
    ) async -> ProjectRead {
        guard let workbench = snapshot.workbenchID else { return ProjectRead(merging: .none, pick: .off, reviews: .none, reviewPreFill: [:]) }
        switch await effectiveAutoMerge(workbench: workbench) {
        case let .failure(problem):
            return ProjectRead(merging: .unread(problem.line), pick: .off,
                               reviews: editing ? .none : .unread(problem.line), reviewPreFill: [:])
        case let .success(settings):
            let asks = save != .goalOnly && settings.sources.autoMerge != "project"
            return ProjectRead(
                merging: asks ? .ask : .fixed(WatchmanMergeChoice(rawValue: settings.autoMerge) ?? .off),
                pick: WatchmanMergeChoice(rawValue: settings.preFill.autoMerge) ?? .off,
                reviews: editing ? .none : Self.reviews(settings),
                reviewPreFill: Self.reviewPreFill(settings))
        }
    }

    private static func reviewPreFill(_ settings: WatchmanProjectSettings) -> [WatchmanReviewDoc: WatchmanReviewer] {
        Dictionary(uniqueKeysWithValues: WatchmanReviewDoc.allCases.map { ($0, settings.reviewPreFill($0)) })
    }

    private static func reviews(_ settings: WatchmanProjectSettings) -> WatchmanArmSheetModel.Reviews {
        let missing = settings.missingReviews
        return missing.isEmpty ? .fixed(settings.storedReviews) : .ask(missing: missing, hint: settings.reviewHint)
    }

    /// The sheet's Retry under an unread "who approves": reads the project's
    /// settings again.
    func retryReviews(token: UUID) async {
        guard !confirming, let goal = sheet?.goal, sheet?.token == token else { return }
        confirming = true
        defer { confirming = false }
        let read = await readProject(goal.snapshot, goal.save, editing: goal.editing)
        guard sheet?.token == token else { return }
        // The same read failed for who merges: it is shown again too.
        if case .unread = goal.merging { goal.setMerging(read.merging, pick: read.pick) }
        goal.setReviews(read.reviews, preFill: read.reviewPreFill)
    }

    /// Before a hand-over writes anything: a choice still asked for, or not
    /// read, is read again. True when the confirm stops here, with the line
    /// that says why: the project has another choice than the one picked, has
    /// none and was not asked for one, or still could not be read. (A failed
    /// read on a new hand-over also leaves who approves unread, which keeps
    /// Hand over off until the sheet's Retry.)
    private func mergingStops(_ request: WatchmanArmSheetRequest, _ goal: WatchmanArmSheetModel) async -> Bool {
        let asked = goal.merging == .ask
        if goal.save == .goalOnly || goal.merging == .none { return false }
        if case .fixed = goal.merging { return false }
        let read = await readProject(goal.snapshot, goal.save, editing: goal.editing)
        let (now, pick) = (read.merging, read.pick)
        guard sheet?.token == request.token else { return true }
        switch now {
        case let .unread(line):
            sheetError = WatchmanArmingCopy.mergingUnread(line)
            return true
        case .ask:
            goal.setMerging(now, pick: pick)
            if !asked { sheetError = WatchmanArmingCopy.mergingToChoose }
            return !asked
        case let .fixed(choice):
            goal.setMerging(now, pick: pick)
            guard asked, choice != goal.mergePick else { return false }
            sheetError = WatchmanArmingCopy.mergingSetElsewhere
            return true
        case .none:
            return false
        }
    }

    /// `watchman settings get`: the `auto_merge` in force and whose it is.
    func effectiveAutoMerge(workbench: Int64) async -> Result<WatchmanProjectSettings, EditProblem> {
        let outcome = await call(["watchman", "settings", "get", "--workbench", String(workbench), "--json"],
                                 timeout: Self.editTimeout)
        if let failure = outcome.failure { return .failure(EditProblem(line: failure)) }
        guard let settings = try? JSONDecoder().decode(WatchmanProjectSettings.self, from: outcome.stdout) else {
            return .failure(EditProblem(line: WatchmanArmingCopy.replyUnreadable))
        }
        return .success(settings)
    }

    /// Only a goal nobody wrote yet, with no criteria on the sheet.
    private func draftIfNeeded(_ goal: WatchmanArmSheetModel) {
        if goal.snapshot.goal == nil, goal.trimmedCriteria.isEmpty { startDraft(goal) }
    }

    private func startDraft(_ goal: WatchmanArmSheetModel) {
        let snapshot = goal.snapshot
        goal.startDraft { [weak self] in await self?.draft(target: snapshot.goalTarget, scope: snapshot.scope) }
    }

    /// `watchman goal draft` from the session and its target (0: none),
    /// or from a target alone. It writes nothing; nil when it failed.
    func draft(target: Int64, scope: WatchmanArmScope) async -> WatchmanDraftedGoal? {
        let outcome = await call(["watchman", "goal", "draft"] + scope.draftFlags(goalTarget: target) + ["--json"],
                                 origin: .owner, timeout: Self.draftTimeout)
        guard outcome.failure == nil else { return nil }
        do {
            return try JSONDecoder().decode(WatchmanDraftedGoal.self, from: outcome.stdout)
        } catch {
            NSLog("WatchmanCenter: could not read the drafted goal: %@", error.localizedDescription)
            return nil
        }
    }

    /// Hand over: `arm --hand-over-file -` with the target and revision the
    /// sheet opened on — the goal, the arming and a first merging choice in
    /// one transaction of Go's. The database then flips the pane.
    private func handOver(_ request: WatchmanArmSheetRequest, _ goal: WatchmanArmSheetModel, instruction: String?) async {
        guard goal.canSave, let body = try? JSONEncoder().encode(goal.handOver(instruction: instruction)) else { return }
        let scope = request.scope
        guard armingHere.insert(scope).inserted else {
            sheetError = WatchmanArmingCopy.armInProgress
            return
        }
        armNotices[scope] = nil
        goal.beginSave()
        let outcome = await call(["watchman", "arm"] + scope.flags() + ["--hand-over-file", "-", "--json"],
                                 stdin: body, timeout: Self.armTimeout)
        let failure = await settled(outcome, goal)
        await settleArming()
        armingHere.remove(scope)
        if let failure {
            refuse(request, goal, failure)
        } else {
            if sheet?.token == request.token { sheet = nil }
            if let instruction { instructions[scope] = Self.stored(instruction) }
            showNotice(scope, ArmOutcome(
                failure: nil, reply: try? JSONDecoder().decode(WatchmanArmReply.self, from: outcome.stdout)))
        }
        if armingPool != nil { await load() }
    }

    /// A target's Hand over: the goal when it is not stored as shown, a first
    /// merging choice, then `arm --target`. Three writes: one that fails
    /// keeps the sheet with the line and runs none after it, what was written
    /// stays, and Retry goes on from there. The app quitting in between
    /// leaves a goal and no arming.
    private func handOverTarget(_ request: WatchmanArmSheetRequest, _ goal: WatchmanArmSheetModel, instruction: String?) async {
        guard goal.canSave else { return }
        let scope = request.scope
        guard armingHere.insert(scope).inserted else {
            sheetError = WatchmanArmingCopy.armInProgress
            return
        }
        defer { armingHere.remove(scope) }
        armNotices[scope] = nil
        goal.beginSave()
        if let failure = await storeGoal(goal) {
            refuse(request, goal, failure)
            return
        }
        // A sheet gone meanwhile arms nothing.
        guard sheet?.token == request.token else { return }
        if let line = await storeChoices(goal) {
            if sheet?.token == request.token { sheetError = line }
            return
        }
        guard sheet?.token == request.token else { return }
        let textFlags = instruction == nil ? [] : ["--instructions-file", "-"]
        let outcome = await call(["watchman", "arm"] + scope.flags() + textFlags + ["--json"],
                                 stdin: instruction.map { Data($0.utf8) }, timeout: Self.armTimeout)
        var failure = outcome.failure
        // A lost reply: the row says whether it was armed.
        if failure != nil, !outcome.refused, !goal.snapshot.ownRow,
           case let .success(now) = await goalSnapshot(scope, shown: false), now.ownRow { failure = nil }
        if let failure {
            refuse(request, goal, failure)
        } else {
            if sheet?.token == request.token { sheet = nil }
            if let instruction { instructions[scope] = Self.stored(instruction) }
            showNotice(scope, ArmOutcome(
                failure: nil, reply: try? JSONDecoder().decode(WatchmanArmReply.self, from: outcome.stdout)))
        }
        await load()
    }

    /// `goal set` with the revision the sheet knows; with nothing to write,
    /// whether that revision is still the stored one, since `arm --target`
    /// takes none. The failure, nil when the goal is stored as shown.
    private func storeGoal(_ goal: WatchmanArmSheetModel) async -> String? {
        let known = goal.snapshot
        if goal.isStored {
            switch await goalSnapshot(known.scope, shown: false) {
            case let .failure(problem): return problem.line
            case let .success(now): return now.revision == known.revision ? nil : WatchmanArmingCopy.changedElsewhere
            }
        }
        let text = goal.goalText
        guard let body = try? JSONEncoder().encode(text) else { return WatchmanArmingCopy.replyUnreadable }
        let outcome = await setGoal(known, body)
        if let failure = await settled(outcome, goal) { return failure }
        goal.goalSaved(text)
        return nil
    }

    /// The project's first merging choice and its first approvers, in one
    /// `settings set --if-unset`: each stored only while the project has none
    /// of its own. What is in force is read back, which also settles a lost
    /// reply: a choice made elsewhere since the sheet opened wins, and unless
    /// it is the one picked here the sheet shows it and asks again. Once
    /// read back as stored, a Retry writes neither again. The line to show,
    /// nil when the arm may run.
    private func storeChoices(_ goal: WatchmanArmSheetModel) async -> String? {
        guard let workbench = goal.snapshot.workbenchID else { return nil }
        let askedMerging = goal.merging == .ask
        let picks = goal.reviewPicks
        let sets = (askedMerging ? ["auto_merge=\(goal.mergePick.rawValue)"] : [])
            + WatchmanReviewDoc.allCases.compactMap { doc in picks[doc].map { "\(doc.key)=\($0.rawValue)" } }
        if sets.isEmpty { return nil }
        let outcome = await call(["watchman", "settings", "set", "--workbench", String(workbench)]
            + sets.flatMap { ["--set", $0] } + ["--if-unset", "--json"], timeout: Self.editTimeout)
        // nil: `settings set` ran but its reply could not be read, so what it kept is not known.
        var kept: [String: String]? = [:]
        if outcome.failure == nil {
            do {
                kept = try JSONDecoder().decode(WatchmanSettingsSetReply.self, from: outcome.stdout).kept ?? [:]
            } catch {
                NSLog("WatchmanCenter: could not read the settings set reply: %@", error.localizedDescription)
                kept = nil
            }
        }
        let now = await effectiveAutoMerge(workbench: workbench)
        let mergingLine = askedMerging ? Self.mergingStored(goal, now, outcome.failure) : nil
        let reviewsLine = picks.isEmpty ? nil : Self.reviewsStored(goal, picks, kept: kept, now, outcome.failure)
        return mergingLine ?? reviewsLine
    }

    private static func mergingStored(
        _ goal: WatchmanArmSheetModel, _ now: Result<WatchmanProjectSettings, EditProblem>, _ failure: String?
    ) -> String? {
        if case let .success(settings) = now, settings.sources.autoMerge == "project" {
            let stored = WatchmanMergeChoice(rawValue: settings.autoMerge) ?? .off
            let picked = goal.mergePick
            goal.setMerging(.fixed(stored), pick: stored)
            return stored == picked ? nil : WatchmanArmingCopy.mergingSetElsewhere
        }
        if let failure { return WatchmanArmingCopy.saveFailed(failure) }
        if case let .failure(problem) = now { return WatchmanArmingCopy.mergingUnread(problem.line) }
        // Stored, then reset to the default elsewhere: asked again.
        return WatchmanArmingCopy.mergingUnset
    }

    /// The approvers picked here, read back: another stored (or kept) one
    /// stops the arm, and the sheet shows what is stored now. `kept` nil:
    /// the reply could not be read, so the arm stops on that too.
    private static func reviewsStored(
        _ goal: WatchmanArmSheetModel,
        _ picks: [WatchmanReviewDoc: WatchmanReviewer],
        kept: [String: String]?,
        _ now: Result<WatchmanProjectSettings, EditProblem>,
        _ failure: String?
    ) -> String? {
        let keptOther = picks.contains { doc, pick in kept?[doc.key].map { WatchmanReviewer(stored: $0) != pick } ?? false }
        if case let .success(settings) = now, settings.missingReviews.isEmpty {
            let stored = settings.storedReviews
            goal.setReviews(.fixed(stored), preFill: reviewPreFill(settings))
            let differs = keptOther || picks.contains { stored[$0.key] != $0.value }
            if differs { return WatchmanArmingCopy.reviewsSetElsewhere }
            return kept == nil ? WatchmanArmingCopy.saveFailed(WatchmanArmingCopy.replyUnreadable) : nil
        }
        if let failure { return WatchmanArmingCopy.saveFailed(failure) }
        if case let .failure(problem) = now { return WatchmanArmingCopy.reviewsUnread(problem.line) }
        // The rows, the pre-fill and the hint all from this read; the owner's
        // own picks stay for rows still asked.
        if case let .success(settings) = now { goal.setReviews(reviews(settings), preFill: reviewPreFill(settings)) }
        return WatchmanArmingCopy.reviewsToChoose
    }

    private func setGoal(_ snapshot: WatchmanGoalSnapshot, _ body: Data) async -> (failure: String?, refused: Bool, stdout: Data) {
        await call(["watchman", "goal", "set", "--target", String(snapshot.goalTarget), "--file", "-",
                    "--revision", String(snapshot.revision), "--json"], stdin: body, timeout: Self.editTimeout)
    }

    /// `goal set` on the target whose goal the sheet shows. Its revision
    /// guards that goal only, so whether the session still shows it is read
    /// first.
    private func saveGoalOnly(_ request: WatchmanArmSheetRequest, _ goal: WatchmanArmSheetModel) async {
        guard goal.canSave, let body = try? JSONEncoder().encode(goal.goalText) else { return }
        let opened = goal.snapshot
        goal.beginSave()
        switch await goalSnapshot(opened.scope, shown: true) {
        case let .failure(problem):
            if sheet?.token == request.token { sheetError = problem.line }
            return
        case let .success(now):
            guard sheet?.token == request.token else { return }
            if now.sessionTarget != opened.sessionTarget || now.goalTarget != opened.goalTarget {
                refuse(request, goal, WatchmanArmingCopy.changedElsewhere)
                return
            }
        }
        let outcome = await setGoal(opened, body)
        let failure = await settled(outcome, goal)
        await settleArming()
        if let failure {
            refuse(request, goal, failure)
        } else if sheet?.token == request.token {
            sheet = nil
        }
    }

    /// The failure of a save; nil when it landed although its reply was
    /// lost: the database has what the sheet sent.
    private func settled(
        _ outcome: (failure: String?, refused: Bool, stdout: Data), _ goal: WatchmanArmSheetModel
    ) async -> String? {
        guard let failure = outcome.failure, !outcome.refused else { return outcome.failure }
        if case let .success(now) = await goalSnapshot(goal.snapshot.scope, shown: goal.save == .goalOnly),
           goal.landed(in: now) { return nil }
        return failure
    }

    /// The sheet stays with its text and the line; one no longer on screen
    /// leaves the line under the control.
    private func refuse(_ request: WatchmanArmSheetRequest, _ goal: WatchmanArmSheetModel, _ failure: String) {
        guard sheet?.token == request.token else {
            armNotices[request.scope] = goal.save == .goalOnly
                ? WatchmanArmingCopy.saveFailed(failure) : WatchmanArmingCopy.armFailed(failure)
            return
        }
        if failure.contains(WatchmanArmingCopy.changedElsewhere) {
            goal.markStale()
            sheetError = WatchmanArmingCopy.changedElsewhere
        } else if failure.contains(Self.mergeUnsetRefusal) {
            // The choice shown was removed meanwhile: the sheet asks, the
            // shown one picked, and the next confirm sends it.
            if case let .fixed(choice) = goal.merging { goal.setMerging(.ask, pick: choice) }
            sheetError = WatchmanArmingCopy.mergingToChoose
        } else if failure.contains(Self.reviewsChangedRefusal) {
            goal.markReviewsStale()
            sheetError = WatchmanArmingCopy.reviewsSetElsewhere
        } else if failure.contains(Self.reviewsUnsetRefusal) {
            goal.markReviewsStale()
            sheetError = WatchmanArmingCopy.reviewsToChoose
        } else if goal.editing, failure.contains(WatchmanArmingCopy.takenBackRefusal) {
            goal.markTakenBack()
            sheetError = Self.takenBackLine(goal)
        } else {
            sheetError = WatchmanArmingCopy.saveFailed(failure)
        }
    }

    /// Go's `ErrAutoMergeUnset`: the project's choice of who merges was removed before the arm.
    static let mergeUnsetRefusal = "Choose who merges first"
    /// How Go's `ErrReviewsChanged` and `ErrReviewsUnset` begin.
    static let reviewsChangedRefusal = "Who approves was set elsewhere"
    static let reviewsUnsetRefusal = "Choose who approves the design, the spec and the plan first"

    private static func takenBackLine(_ goal: WatchmanArmSheetModel) -> String {
        goal.canReload ? WatchmanArmingCopy.goalTakenBack : WatchmanArmingCopy.goalTakenBackNoTarget
    }

    /// The stale sheet's Reload: goes on from what is stored now, who merges
    /// and who approves included. When only who approves was refused, the
    /// typed goal and criteria stay.
    func reloadSheet(token: UUID) async {
        guard !confirming, let goal = sheet?.goal, sheet?.token == token else { return }
        confirming = true
        defer { confirming = false }
        let read = await goalSnapshot(goal.snapshot.scope, shown: goal.editing)
        guard sheet?.token == token else { return }
        switch read {
        case let .failure(problem):
            sheetError = problem.line
        case let .success(now):
            // Only who approves was refused, but the goal changed too: as on
            // any goal conflict, the typed text stays with the line, and the
            // next Reload goes on from the stored goal.
            let moved = now.workbenchID != goal.snapshot.workbenchID || goal.checkPending
            if !goal.isStale, !goal.rebase(now) {
                goal.markStale()
                sheetError = WatchmanArmingCopy.changedElsewhere
                return
            }
            let save = WatchmanArmSheetModel.save(now, editing: goal.editing)
            let read = if let save { await readProject(now, save, editing: goal.editing) } else { nil as ProjectRead? }
            guard sheet?.token == token else { return }
            goal.forgetPicks(movingTo: now)
            if let read {
                goal.setMerging(read.merging, pick: read.pick)
                goal.setReviews(read.reviews, preFill: read.reviewPreFill)
            }
            // The typed goal and criteria stay; on another project the sheet
            // shows that project's name and warnings first.
            if !goal.isStale {
                sheetError = moved ? await recheck(token, goal, now) : nil
                return
            }
            let drafts = goal.reload(now)
            sheetError = goal.isTakenBack ? Self.takenBackLine(goal) : nil
            if drafts { startDraft(goal) }
            if moved, !goal.isTakenBack, let line = await recheck(token, goal, now) { sheetError = line }
        }
    }

    /// The arm check again for a scope a workbench merge moved, unless its
    /// Save writes the goal alone: the sheet gets the new project's name and
    /// warnings (a goal editor keeps its title and fields). The line to
    /// show; a failed check keeps Hand over off until the next Reload.
    private func recheck(_ token: UUID, _ goal: WatchmanArmSheetModel, _ now: WatchmanGoalSnapshot) async -> String? {
        guard let request = sheet else { return nil }
        // A goal-only save does not touch the arming: nothing to check, no
        // pending check holds it, and an earlier check's lines go.
        if goal.save == .goalOnly {
            goal.setCheckPending(false)
            if request.content.mode == .goal {
                sheet?.content = .goal(subject: request.content.subject ?? subject(request.scope, nil),
                                       notice: request.content.notice)
            }
            return nil
        }
        let checked = await check(request.scope)
        guard sheet?.token == token else { return nil }
        switch checked {
        case let .failed(message):
            goal.setCheckPending(true)
            return WatchmanArmingCopy.armFailed(message)
        case let .reply(reply):
            let names = (reply.sessions ?? []).map { id in
                sessionTitle(id).map { "#\(id) \($0)" } ?? WatchmanArmingCopy.sessionFallback(id)
            }
            let named = request.content.subject ?? subject(request.scope, nil)
            // A goal editor whose Save hands over stays one, with the check's
            // disclosures and warnings above its fields.
            sheet?.content = request.content.mode == .goal
                ? .goal(subject: named, reply: reply, notice: request.content.notice)
                : .handOver(request.scope, workbench: now.workbenchName, reply: reply, subject: named,
                            sessions: names, notice: request.content.notice)
            goal.setCheckPending(false)
            return nil
        }
    }

    /// The sheet's Project settings: closes it and opens the project's
    /// Project setup at Watchman; what was typed waits for the scope's next sheet. An
    /// instruction the owner did not change is read afresh there.
    func leaveForProjectSettings(token: UUID, instruction: String) {
        guard !confirming, let request = sheet, request.token == token, let goal = request.goal,
              let workbench = goal.snapshot.workbenchID, let openProjectSettings else { return }
        leftGoals[request.scope] = goal
        if !goal.editing, instruction != WatchmanArmingCopy.clipped(request.filled) {
            leftInstructions[request.scope] = (instruction, over: request.filled)
        }
        sheet = nil
        openProjectSettings(workbench)
    }

    /// The instruction a hand-over sheet opens with: the one left, else the
    /// stored one; with a notice when both the owner and another writer
    /// changed it, or the stored one could not be read, so a confirm never
    /// replaces a text he did not see without saying so.
    private func takeLeftInstruction(_ scope: WatchmanArmScope, _ stored: StoredInstruction) -> (String, notice: String?) {
        guard let left = leftInstructions.removeValue(forKey: scope) else { return (stored.field, nil) }
        if stored.known == nil { return (left.text, WatchmanArmingCopy.instructionNotRead) }
        guard let now = stored.known, now != left.over, now != Self.stored(left.text) else { return (left.text, nil) }
        return (left.text, WatchmanArmingCopy.instructionChanged(now))
    }

    private static func onlyFlags(_ only: [Int64]) -> [String] {
        only.isEmpty ? [] : ["--only", only.map(String.init).joined(separator: ",")]
    }

    /// Runs `watchman arm`; nil when it did not run (the scope's arm or Take
    /// back runs, or every running session without an explicit set).
    private func runArm(_ scope: WatchmanArmScope, only: [Int64], instruction: String?) async -> ArmOutcome? {
        // Every running session only ever as an explicit set.
        if scope == .allRunning, only.isEmpty {
            armNotices[scope] = WatchmanArmingCopy.nothingToHandOver
            return nil
        }
        // One arm of a scope at a time, as one Take back.
        guard armingHere.insert(scope).inserted else { return nil }
        armNotices[scope] = nil
        // `--only` goes with every running session only (the CLI refuses it
        // with --session or --target).
        let onlyFlags = scope == .allRunning ? Self.onlyFlags(only) : []
        let textFlags = instruction == nil ? [] : ["--instructions-file", "-"]
        let outcome = await call(["watchman", "arm"] + scope.flags() + onlyFlags + textFlags + ["--json"],
                                 stdin: instruction.map { Data($0.utf8) }, timeout: Self.armTimeout)
        armingHere.remove(scope)
        return ArmOutcome(failure: outcome.failure,
                          reply: try? JSONDecoder().decode(WatchmanArmReply.self, from: outcome.stdout))
    }

    /// Take back: `watchman disarm`, then the status again.
    func disarm(_ scope: WatchmanArmScope) async {
        guard armingHere.insert(scope).inserted else { return }
        armNotices[scope] = nil
        let outcome = await call(["watchman", "disarm"] + scope.flags(disarm: true) + ["--json"], timeout: Self.armTimeout)
        armingHere.remove(scope)
        if let failure = outcome.failure {
            armNotices[scope] = WatchmanArmingCopy.takeBackFailed(failure)
        } else {
            armNotices[scope] = (try? JSONDecoder().decode(WatchmanDisarmReply.self, from: outcome.stdout))?.notice
        }
        await load()
    }

    // MARK: - Watchman mode (spec 2026-12-09-watchman-mode §4)

    /// The database is reread this often: an observation sees only this
    /// process's writes, and arming is written by others.
    nonisolated static let armingInterval: Duration = .seconds(1)
    /// How long the Take back bar offers Undo, or shows why Undo did not run.
    nonisolated static let toastDuration: Duration = .seconds(8)

    /// How session `id` stands: the database's answer, or the last status's
    /// while the database was not read yet.
    func armedState(sessionID id: Int64) -> WatchmanArmedState {
        guard let armings else { return WatchmanArmedState(session: id, in: lastStatus) }
        return armings[id] ?? .unarmed
    }

    /// The sessions that show their Watchman view: handed over, one for each
    /// goal of a workbench. The goal's other sessions, and one without a goal,
    /// keep their terminal and Workchat. nil: not read yet.
    var heldSessions: Set<Int64>? {
        armings.map { Set($0.filter(\.value.showsWatchmanView).keys) }
    }

    /// How Watchman has the session; nil unless it shows its Watchman view.
    func heldState(sessionID id: Int64) -> WatchmanArmedState? {
        guard let state = armings?[id], state.showsWatchmanView else { return nil }
        return state
    }

    /// The line under a control: the targets that still let Watchman act for
    /// a finished session taken back here, as armed now, then what the last
    /// command said.
    func armNotice(_ scope: WatchmanArmScope) -> String? {
        var lines: [String] = []
        if case let .session(id) = scope, let targets = takenBackUnder[id], !targets.isEmpty,
           !armedState(sessionID: id).isArmed {
            lines.append(WatchmanArmingCopy.targetsStillArmed(targets))
        }
        if let notice = armNotices[scope] { lines.append(notice) }
        return lines.isEmpty ? nil : lines.joined(separator: "\n")
    }

    /// Follows the arming in `pool` for the app's life; a second call
    /// replaces the first.
    func observeArming(pool: DatabasePool) {
        armingTasks.forEach { $0.cancel() }
        armingPool = pool
        let sleep = sleep
        let observation = ValueObservation.tracking(WatchmanArmingQueries.armedSessions)
        armingTasks = [
            // This process's writes (a session finished, a target moved) at once.
            Task { [weak self] in
                do {
                    for try await _ in observation.values(in: pool) {
                        guard !Task.isCancelled else { return }
                        await self?.readArming()
                    }
                } catch {
                    guard !Task.isCancelled else { return }
                    NSLog("WatchmanCenter: the arming observation ended: %@", error.localizedDescription)
                }
            },
            Task { [weak self] in
                while !Task.isCancelled {
                    do { try await sleep(Self.armingInterval) } catch { return }
                    guard !Task.isCancelled, let self else { return }
                    await readArming()
                    advanceMinute()
                }
            }
        ]
    }

    private func advanceMinute() {
        let time = clock()
        if Int(time.timeIntervalSince1970 / 60) != Int(now.timeIntervalSince1970 / 60) { now = time }
    }

    /// Reads the arming now and publishes it when it changed; the status
    /// (the target panel, the tray) then follows.
    private func readArming() async {
        guard let armingPool else { return }
        armingReads += 1
        let number = armingReads
        let takenBack = Set(takenBackUnder.keys)
        do {
            let (read, waiting, targets, reached, had) = try await armingPool.read { db in
                let reached = try WatchmanGoalQueries.reachedSessions(db)
                let armed = try WatchmanArmingQueries.armedSessions(db)
                let folded = Set(armed.filter { $0.value.umbrella != nil }.keys)
                return try (armed, WatchmanArmingQueries.sessionsWaiting(db, sessions: folded),
                     WatchmanArmingQueries.armedTargets(db, overFinished: takenBack),
                     reached, WatchmanGoalQueries.hadWatchman(db, among: reached))
            }
            guard number > armingApplied else { return }
            armingApplied = number
            armingReadFailed = false
            for id in takenBack where takenBackUnder[id] != nil && takenBackUnder[id] != targets[id] {
                takenBackUnder[id] = targets[id]
            }
            let reachedMoved = reached != reachedSessions
            if reachedMoved { reachedSessions = reached }
            if had != reachedByWatchman { reachedByWatchman = had }
            let before = armings
            if read != before { armings = read }
            // The line to the session that showed the goal is gone: what stood beside it is old news.
            for (id, state) in before ?? [:] where state.umbrella != nil && !state.ownRow && read[id]?.umbrella == nil {
                armNotices[.session(id)] = nil
            }
            if waiting != sessionsWaiting { sessionsWaiting = waiting }
            // A merged task or a met criterion moves only the button's count: the panes and the status stay as they are.
            let isMoved = before?.mapValues(\.withoutCounts) != read.mapValues(\.withoutCounts)
            if isMoved || reachedMoved { armingChanged?(before) }
            if isMoved, before != nil { Task { await load() } }
        } catch {
            // Once per outage: the next read is a second away.
            if !armingReadFailed { NSLog("WatchmanCenter: could not read the arming: %@", error.localizedDescription) }
            armingReadFailed = true
        }
    }

    /// The truth after a command: the database, or the status without one.
    private func settleArming() async {
        if armingPool == nil { await load() } else { await readArming() }
    }

    /// Take back of one session: `watchman disarm`, then the database says
    /// who has it. Whoever deletes the row first wins: when the phone or the
    /// daemon did, this one's refusal is no error, and no Undo is offered. A
    /// lost reply with the row gone counts as done, but names no Take back
    /// that Undo could put back, so none is offered. Any other failure leaves
    /// the pane, shows its line and throws. A finished session is not listed
    /// without its row, so `takenBackUnder` follows the targets still over it.
    func takeBack(sessionID id: Int64) async throws {
        let scope = WatchmanArmScope.session(id)
        guard armingHere.insert(scope).inserted else { return }
        armNotices[scope] = nil
        // Go never hands a finished session over again: no Undo for it.
        let before = armedState(sessionID: id)
        let outcome = await call(["watchman", "disarm"] + scope.flags(disarm: true) + ["--json"], timeout: Self.armTimeout)
        takenBackUnder[id] = []
        await settleArming()
        armingHere.remove(scope)
        if let failure = outcome.failure {
            guard let armings, armings[id]?.ownRow != true else {
                takenBackUnder[id] = nil
                let line = WatchmanArmingCopy.takeBackFailed(failure)
                armNotices[scope] = line
                throw WatchmanCallError(line: line)
            }
        }
        let reply = outcome.failure == nil ? try? JSONDecoder().decode(WatchmanDisarmReply.self, from: outcome.stdout) : nil
        if let notice = reply?.notice { armNotices[scope] = notice }
        if outcome.refused { return }
        // Its target still has it, or its merge when it finished meanwhile:
        // it is not the owner's yet.
        guard !before.isFinished, !armedState(sessionID: id).isArmed, takenBackUnder[id]?.isEmpty != false else { return }
        show(WatchmanTakeBackToast(sessionID: id, phase: .offered, takenAt: reply?.takenAt))
    }

    /// Undo of the Take back in the bar: `watchman arm --undo-take-back
    /// --taken-at`, which restores the row that very Take back deleted, never
    /// one another client took since. A refusal shows in the bar and throws, also
    /// when another client handed the session over meanwhile; only a lost
    /// reply is settled by the row. What a success warns of (the git guard
    /// is missing) shows as after any hand-over.
    func undoTakeBack(sessionID id: Int64) async throws {
        let scope = WatchmanArmScope.session(id)
        guard let toast = takeBackToast, toast.sessionID == id, let takenAt = toast.takenAt,
              armingHere.insert(scope).inserted else { return }
        armNotices[scope] = nil
        let undoing = WatchmanTakeBackToast(sessionID: id, phase: .undoing, takenAt: takenAt)
        toastTimer?.cancel()
        takeBackToast = undoing
        let outcome = await call(["watchman", "arm", "--undo-take-back", "--taken-at", takenAt,
                                  "--session", String(id), "--json"],
                                 timeout: Self.armTimeout)
        await settleArming()
        armingHere.remove(scope)
        // Another session taken back meanwhile has the bar now.
        let ownsBar = takeBackToast == undoing
        if let failure = outcome.failure, outcome.refused || armings?[id]?.ownRow != true {
            let line = WatchmanArmingCopy.undoFailed(failure)
            if ownsBar {
                show(WatchmanTakeBackToast(sessionID: id, phase: .refused(line)))
            } else {
                armNotices[scope] = line
            }
            throw WatchmanCallError(line: line)
        }
        if ownsBar { takeBackToast = nil }
        if outcome.failure == nil {
            let reply = try? JSONDecoder().decode(WatchmanArmReply.self, from: outcome.stdout)
            showNotice(scope, ArmOutcome(failure: nil, reply: reply))
        }
    }

    private func show(_ toast: WatchmanTakeBackToast) {
        toastTimer?.cancel()
        takeBackToast = toast
        let sleep = sleep
        toastTimer = Task { [weak self] in
            do { try await sleep(Self.toastDuration) } catch { return }
            guard !Task.isCancelled else { return }
            self?.takeBackToast = nil
        }
    }

    /// `watchman progress` of one session's goal: the tasks, their stages and
    /// today's timeline. `target` is the goal's target when the session
    /// inherits it from an ancestor (nil: the session's own). A failure is
    /// its line; the CLI's own `error` too.
    func progress(workbench: Int64, session: Int64, target: Int64? = nil) async -> Result<WatchmanProgress, EditProblem> {
        var args = ["watchman", "progress", "--workbench", String(workbench), "--session", String(session)]
        if let target { args += ["--target", String(target)] }
        args.append("--json")
        let (failure, _, stdout) = await call(args, timeout: Self.editTimeout)
        if let failure { return .failure(EditProblem(line: failure)) }
        do {
            let reply = try JSONDecoder().decode(WatchmanProgressReply.self, from: stdout)
            guard let progress = reply.progress else {
                return .failure(EditProblem(line: reply.error ?? WatchmanSessionCopy.progressUnreadable))
            }
            return .success(progress)
        } catch {
            // A reply cut off half-way reads as no reply.
            return .failure(EditProblem(line: WatchmanSessionCopy.progressUnreadable))
        }
    }

    enum MergeSave { case saved, notSaved, busy }

    /// Writes the owner's merge rule of the goal on `target`, one at a time for each goal, so of two choices the later
    /// is never overwritten by the earlier (`busy`: refused, nothing ran). `notSaved`: not known to be saved, logged.
    /// The panel reads the rule from the database after it either way.
    func setMergeCap(target: Int64, _ cap: WatchmanMergeCap) async -> MergeSave {
        guard savingMergeCaps.insert(target).inserted else { return .busy }
        defer { savingMergeCaps.remove(target) }
        let (failure, _, _) = await call(WatchmanGoalMerge.arguments(target: target, cap: cap), timeout: Self.editTimeout)
        if let failure { NSLog("WatchmanCenter: the merge rule of target %lld was not saved: %@", target, failure) }
        return failure == nil ? .saved : .notSaved
    }

    // MARK: - Blocked tasks (spec 2026-12-25-watchman-fewer-handoffs, part 3)

    /// Runs one button of a blocked task or a stopped command. The runner registers the command as the owner's own
    /// (`OwnerConfirmGrants`), so the CLI asks for no second confirmation.
    func settle(_ action: WatchmanBlockAction) async -> WatchmanSettleResult {
        let (failure, _, stdout) = await call(action.arguments, timeout: Self.editTimeout)
        if WatchmanSettleResult.isMoved(stdout) { return .moved }
        if let failure { return .failed(failure) }
        return WatchmanSettleResult(reply: stdout)
    }

    /// The most items one `watchman guard show` takes.
    private static let guardShowLimit = 50

    /// Go's question for each stopped command of the journal (`watchman guard show`, read-only). nil: it could not be
    /// read, logged; the rows keep what they show.
    func stopQuestions(_ items: [Int64]) async -> [Int64: WatchmanBlock]? {
        var found: [Int64: WatchmanBlock] = [:]
        for start in stride(from: 0, to: items.count, by: Self.guardShowLimit) {
            let ids = items[start..<min(start + Self.guardShowLimit, items.count)].map(String.init)
            let (failure, _, stdout) = await call(["watchman", "guard", "show"] + ids + ["--json"], timeout: Self.editTimeout)
            guard failure == nil, let shown = try? WatchmanBlock.shown(stdout) else {
                if !Task.isCancelled { NSLog("WatchmanCenter: reading stopped commands: %@", failure ?? "unreadable reply") }
                return nil
            }
            found.merge(shown) { $1 }
        }
        return found
    }

    /// What holds `target` now (`watchman block show`, read-only); nil: nothing does.
    func taskBlock(_ target: Int64) async -> Result<WatchmanBlock?, EditProblem> {
        let (failure, _, stdout) = await call(["watchman", "block", "show", String(target), "--json"], timeout: Self.editTimeout)
        if let failure { return .failure(EditProblem(line: failure)) }
        do {
            return .success(try WatchmanBlock.held(stdout, target: target))
        } catch {
            NSLog("WatchmanCenter: the block of target %lld does not read: %@", target, String(describing: error))
            return .failure(EditProblem(line: WatchmanSessionCopy.blockUnreadable))
        }
    }

    // MARK: - Project setup

    /// The setup of one workbench: the same model on every call.
    func setup(workbench: Int64) -> WatchmanProjectSetupModel {
        if let model = setups[workbench] { return model }
        let model = WatchmanProjectSetupModel(workbenchID: workbench, runner: runner) { [weak self] id in
            // Looked up per read: a view may ask before the database is wired.
            guard let read = await self?.readProjectRows else { throw EditProblem(line: Self.goalStoreMissing) }
            return try await read(id)
        }
        setups[workbench] = model
        return model
    }

    // MARK: - Editing (phase 2)

    /// Reads the profile of each workbench the last status shows learned
    /// and whose read has not ended since `refresh()`, also while polling
    /// goes on for another. A failed read keeps what was read before and
    /// shows its line.
    private func loadNewProfiles() async {
        for row in lastStatus?.workbenches ?? [] where row.isLearned && !profilesAsked.contains(row.workbench) {
            let generation = profileGeneration
            if await loadProfile(workbench: row.workbench), generation == profileGeneration {
                profilesAsked.insert(row.workbench)
            }
        }
    }

    /// Reads the goal of each workbench of the last status read.
    private func loadGoals() async {
        for row in lastStatus?.workbenches ?? [] { await loadGoal(workbench: row.workbench) }
    }

    /// Reads one goal; the section runs it when it opens. A failed read drops
    /// what was read before: its field hides behind the line, so an empty
    /// field never clears a goal the owner did not see. A read that a save or
    /// a newer read overtook publishes nothing. A cancelled one (the view's
    /// task restarted) starts no read and publishes nothing, leaving the
    /// generation as it found it, so its replacement's read still counts.
    func loadGoal(workbench: Int64) async {
        guard let readGoal, !Task.isCancelled else { return }
        let previous = goalTokens[workbench]
        let token = (previous ?? 0) + 1
        goalTokens[workbench] = token
        let result: Result<String, Error>
        do {
            result = try .success(await readGoal(workbench))
        } catch {
            result = .failure(error)
        }
        var cancelled = Task.isCancelled
        if case let .failure(error) = result, error is CancellationError { cancelled = true }
        guard goalTokens[workbench] == token else { return }
        if cancelled {
            goalTokens[workbench] = previous
            return
        }
        switch result {
        case let .success(text):
            editing.goals[workbench] = text
            editing.goalReadErrors[workbench] = nil
        case let .failure(error):
            editing.goals[workbench] = nil
            editing.goalReadErrors[workbench] = CLIRunnerError.line(error)
        }
    }

    /// Saves a workbench's project goal (#2727 §6): a compare-and-set on the
    /// text the field loaded, for the workbench the field was opened for;
    /// the goal as stored (trimmed, clipped; empty clears it). A Save that
    /// wrote nothing — the goal changed since the load, the workbench was
    /// merged or deleted, or the text is one Go refuses — comes back as
    /// `.refused`, whose banner the field shows (it lives with the field's
    /// draft, so a fresh field never shows an old one); a failed write shows
    /// the goal's line. Either way the field keeps its text.
    func saveGoal(_ request: WatchmanGoalSave) async -> WatchmanGoalSaveResult {
        let workbench = request.workbench
        let slot = WatchmanEditSlot.goal(workbench: workbench)
        guard editing.saving.insert(slot).inserted else { return .failed }
        defer { editing.saving.remove(slot) }
        editing.errors[slot] = nil
        guard let writeGoal else {
            editing.errors[slot] = WatchmanSettingsCopy.saveFailed(Self.goalStoreMissing)
            return .failed
        }
        let outcome: WatchmanGoalSaveOutcome
        do {
            outcome = try await writeGoal(request)
        } catch {
            print("[WatchmanCenter] saving the goal of workbench \(workbench) failed: \(error)")
            editing.errors[slot] = WatchmanSettingsCopy.saveFailed(CLIRunnerError.line(error))
            return .failed
        }
        switch outcome {
        case let .saved(text):
            goalTokens[workbench, default: 0] += 1
            editing.goals[workbench] = text
            editing.goalReadErrors[workbench] = nil
            editing.goalSavedAt[workbench] = Date()
            return .saved
        case .changed: return .refused(.changed)
        case .benchGone: return .refused(.benchGone)
        case .tooLarge: return .refused(.tooLarge)
        case .containsNUL: return .refused(.containsNUL)
        }
    }

    /// Reload on the "changed since you opened it" banner, and Retry of a
    /// failed goal read: reads the saved
    /// goal into the field's stored text. True once read (the field then
    /// drops its draft and banner); a failed read shows the goal's read line
    /// and keeps the banner and the typed text. The goal's controls are
    /// disabled while it reads, so nothing is typed that the reset would
    /// drop; a Reload while a Save or Reload of that goal runs does nothing.
    func reloadGoal(workbench: Int64) async -> Bool {
        guard let readGoal else { return false }
        let slot = WatchmanEditSlot.goal(workbench: workbench)
        guard editing.saving.insert(slot).inserted else { return false }
        defer { editing.saving.remove(slot) }
        let token = (goalTokens[workbench] ?? 0) + 1
        goalTokens[workbench] = token
        do {
            let text = try await readGoal(workbench)
            guard goalTokens[workbench] == token else { return false }
            editing.goals[workbench] = text
            editing.goalReadErrors[workbench] = nil
            return true
        } catch {
            guard goalTokens[workbench] == token, !(error is CancellationError) else { return false }
            print("[WatchmanCenter] reloading the goal of workbench \(workbench) failed: \(error)")
            editing.goalReadErrors[workbench] = CLIRunnerError.line(error)
            return false
        }
    }

    nonisolated static let goalStoreMissing = "the database is not open"

    /// True only when this read published its profile or its error; false
    /// when it was cancelled or a newer read overtook it.
    @discardableResult
    private func loadProfile(workbench: Int64) async -> Bool {
        let token = (profileTokens[workbench] ?? 0) + 1
        profileTokens[workbench] = token
        do {
            let data = try await runner.run(args: ["watchman", "profile", "--workbench", String(workbench), "--json"])
            let profile = try JSONDecoder().decode(WatchmanProfile.self, from: data)
            guard profileTokens[workbench] == token else { return false }
            editing.profiles[workbench] = profile
            editing.profileReadErrors[workbench] = nil
        } catch {
            if error is CancellationError { return false }
            guard profileTokens[workbench] == token else { return false }
            editing.profileReadErrors[workbench] = CLIRunnerError.line(error)
        }
        return true
    }

    /// Saves and pins a category's text: checked here first (1–20 lines),
    /// then written to a temporary file for `profile set --text-file`. True
    /// once saved, so the editor closes; otherwise the entry's line says why.
    @discardableResult
    func saveProfile(workbench: Int64, key: String, text: String) async -> Bool {
        let slot = WatchmanEditSlot.profile(workbench: workbench, key: key)
        let value: String
        switch Self.profileText(text) {
        case let .success(text): value = text
        case let .failure(problem):
            editing.errors[slot] = problem.line
            return false
        }
        guard editing.saving.insert(slot).inserted else { return false }
        defer { editing.saving.remove(slot) }
        editing.errors[slot] = nil
        let file = FileManager.default.temporaryDirectory
            .appendingPathComponent("watchman-profile-\(UUID().uuidString).txt")
        do {
            try Data(value.utf8).write(to: file, options: .atomic)
        } catch {
            editing.errors[slot] = WatchmanSettingsCopy.saveFailed(SessionReportCenter.errorLine(error))
            return false
        }
        // The CLI has read it by the time it exits; a leftover file in the temporary directory is harmless.
        defer { try? FileManager.default.removeItem(at: file) }
        let args = ["watchman", "profile", "set", "--workbench", String(workbench), "--key", key,
                    "--text-file", file.path]
        if let failure = await call(args, timeout: Self.editTimeout).failure {
            editing.errors[slot] = WatchmanSettingsCopy.saveFailed(failure)
            return false
        }
        await loadProfile(workbench: workbench)
        return true
    }

    /// Unpins an entry: the next weekly rebuild replaces it.
    func unpin(workbench: Int64, key: String) async {
        let slot = WatchmanEditSlot.profile(workbench: workbench, key: key)
        guard editing.saving.insert(slot).inserted else { return }
        defer { editing.saving.remove(slot) }
        editing.errors[slot] = nil
        let args = ["watchman", "profile", "unpin", "--workbench", String(workbench), "--key", key]
        if let failure = await call(args, timeout: Self.editTimeout).failure {
            editing.errors[slot] = WatchmanSettingsCopy.unpinFailed(failure)
            return
        }
        await loadProfile(workbench: workbench)
    }

    /// Drops an edit's line (the owner cancelled or opened the editor again).
    func clearError(_ slot: WatchmanEditSlot) {
        editing.errors[slot] = nil
    }

    struct EditProblem: LocalizedError, Equatable {
        let line: String
        var errorDescription: String? { line }
    }

    /// A category text: its non-blank lines, 1 to 20 of them.
    static func profileText(_ text: String) -> Result<String, EditProblem> {
        let lines = WatchmanProfileEntry(key: "", text: text, pinned: false, updatedAt: "").lines
        if lines.isEmpty { return .failure(EditProblem(line: WatchmanSettingsCopy.profileEmptyText)) }
        if lines.count > WatchmanProfileEntry.maxLines {
            return .failure(EditProblem(line: WatchmanSettingsCopy.profileTooLong(lines: lines.count)))
        }
        return .success(lines.joined(separator: "\n"))
    }

    // MARK: - Private

    private func apply() {
        guard let status = lastStatus else { return }
        state = .of(status, learningHere: learningHere, backtestHere: backtestHere)
    }

    /// Runs an owner verb: its stdout and, unless it succeeded, its error
    /// line (`"busy"` when the Watchman lock is held). A verb that calls a
    /// model (`learn`, `backtest`: `ModelCommands`) names its origin;
    /// `stdin` is an owner's text read from `-`. `refused`: the CLI itself
    /// answered no; any other failure (a timeout, a lost reply) does not say
    /// whether the verb ran.
    private func call(
        _ args: [String], origin: CLIOrigin? = nil, stdin: Data? = nil, timeout: TimeInterval
    ) async -> (failure: String?, refused: Bool, stdout: Data) {
        do {
            let result = if let origin {
                try await runner.captureModel(args: args, origin: origin, timeout: timeout)
            } else if let stdin {
                try await runner.capture(args: args, stdin: stdin, timeout: timeout)
            } else {
                try await runner.capture(args: args, timeout: timeout)
            }
            if let error = Self.replyError(result.stdout) { return (error, true, result.stdout) }
            guard result.exitCode != 0 else { return (nil, false, result.stdout) }
            let line = result.stderr.split(whereSeparator: \.isNewline).first.map(String.init)
            return (line ?? (result.exitCode == -1 ? "timed out" : "exit code \(result.exitCode)"), false, result.stdout)
        } catch {
            return (CLIRunnerError.line(error), false, Data())
        }
    }

    /// The backtest reply names its row (`backtest_id`/`status`): the run
    /// started, so its outcome is the row's.
    private static func hasBacktestRow(_ data: Data) -> Bool {
        struct Reply: Decodable {
            let backtestID: Int64?
            let status: String?

            enum CodingKeys: String, CodingKey {
                case status
                case backtestID = "backtest_id"
            }
        }
        guard let reply = try? JSONDecoder().decode(Reply.self, from: data) else { return false }
        return (reply.backtestID ?? 0) > 0 || !(reply.status ?? "").isEmpty
    }

    /// The `error` of a `{"ok":false,"error":…}` reply; nil for any other.
    private static func replyError(_ data: Data) -> String? {
        struct Reply: Decodable {
            let ok: Bool
            let error: String?
        }
        guard let reply = try? JSONDecoder().decode(Reply.self, from: data), !reply.ok else { return nil }
        return reply.error.flatMap { $0.isEmpty ? nil : $0 } ?? "failed"
    }
}

/// The arm or instruction sheet of one control: the scope it arms (or
/// whose instruction it edits) and what it shows.
struct WatchmanArmSheetRequest: Identifiable, Equatable {
    let scope: WatchmanArmScope
    /// The sessions the check covered: the set the owner confirms.
    let sessions: [Int64]
    /// The field's text when the sheet opens: the scope's stored
    /// instruction ("" for the tray, or none known), or the tray's typed
    /// text when the running set changed.
    let instruction: String
    /// The scope's stored instruction as read when the sheet opened; nil
    /// when it could not be read and the app saw none: an empty field then
    /// never clears it.
    let stored: String?
    /// A Reload after a workbench merge shows the new project's.
    var content: WatchmanArmSheetContent
    /// The goal's fields: a session's hand-over and Goal and criteria….
    var goal: WatchmanArmSheetModel?
    /// The stored instruction a hand-over opened on, or the last one seen:
    /// any other text in the field is the owner's.
    var filled = ""
    /// Unique per presented sheet: a confirm acts only on the sheet it was
    /// pressed on.
    let token = UUID()
    var id: UUID { token }

    static func == (lhs: Self, rhs: Self) -> Bool { lhs.token == rhs.token }
}

/// The bar after a Take back (`WatchmanTakeBackBar`).
struct WatchmanTakeBackToast: Equatable {
    enum Phase: Equatable {
        /// "Session is yours · Undo"; without Undo when `takenAt` is nil.
        case offered
        case undoing
        /// Why Undo did not run; no second try.
        case refused(String)
    }

    let sessionID: Int64
    let phase: Phase
    /// The Take back this bar is of, as `watchman disarm` named it.
    var takenAt: String?
}

/// A Take back or its Undo that did not run: the line its control shows.
struct WatchmanCallError: LocalizedError, Equatable {
    let line: String
    var errorDescription: String? { line }
}

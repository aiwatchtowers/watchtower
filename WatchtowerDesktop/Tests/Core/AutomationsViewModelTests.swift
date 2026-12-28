import XCTest
import GRDB
import Observation
@testable import WatchtowerCore
import WatchtowerTestSupport

/// A CLI double answering by subcommand (`args[1]`), optionally held at a
/// gate until the test opens it.
private final class ScriptedRunner: CLIRunnerProtocol, @unchecked Sendable {
    typealias Handler = @Sendable ([String]) throws -> Data

    private let lock = NSLock()
    private var handlers: [String: Handler] = [:]
    private var recorded: [[String]] = []
    private var heldSubcommand: String?
    private var gate: CheckedContinuation<Void, Never>?
    private var gateOpened = false
    private var holdWaiters: [CheckedContinuation<Void, Never>] = []

    var invocations: [[String]] {
        lock.withLock { recorded }
    }

    /// True once a held call is waiting at the gate.
    var isHolding: Bool {
        lock.withLock { gate != nil }
    }

    /// Returns once a held call is waiting at the gate — the call's own
    /// signal, no clock.
    func untilHolding() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let holding = lock.withLock {
                if gate != nil { return true }
                holdWaiters.append(continuation)
                return false
            }
            if holding { continuation.resume() }
        }
    }

    func on(_ subcommand: String, _ handler: @escaping Handler) {
        lock.withLock { handlers[subcommand] = handler }
    }

    func hold(_ subcommand: String) {
        lock.withLock { heldSubcommand = subcommand }
    }

    func release() {
        let waiting: CheckedContinuation<Void, Never>? = lock.withLock {
            gateOpened = true
            defer { gate = nil }
            return gate
        }
        waiting?.resume()
    }

    /// The texts that ride stdin (`--text-file -`, `validate -`, #604 S6)
    /// change nothing here.
    func run(args: [String], stdin _: Data) async throws -> Data {
        try await run(args: args)
    }

    func run(args: [String]) async throws -> Data {
        let sub = args.count > 1 ? args[1] : ""
        let (handler, held) = lock.withLock {
            recorded.append(args)
            return (handlers[sub], heldSubcommand == sub)
        }
        if held {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                let (resumeNow, waiters) = lock.withLock {
                    if gateOpened { return (true, [CheckedContinuation<Void, Never>]()) }
                    gate = continuation
                    defer { holdWaiters = [] }
                    return (false, holdWaiters)
                }
                waiters.forEach { $0.resume() }
                if resumeNow { continuation.resume() }
            }
        }
        return try handler?(args) ?? Data()
    }
}

/// Holds the first read it sees until `release()`; later reads pass.
/// `untilHeld(unless:)` returns true once that read waits, false when
/// `task` ended first (the read never came) — signals, no clock.
@MainActor
private final class ReadGate {
    private var held: CheckedContinuation<Void, Never>?
    private var tookOne = false
    private var released = false
    private var gaveUp = false
    private var waiter: CheckedContinuation<Void, Never>?

    func holdFirst() async {
        guard !tookOne else { return }
        tookOne = true
        guard !released else { return }
        await withCheckedContinuation { continuation in
            held = continuation
            waiter?.resume()
            waiter = nil
        }
    }

    func untilHeld(unless task: Task<Void, Never>) async -> Bool {
        Task {
            await task.value
            self.gaveUp = true
            self.waiter?.resume()
            self.waiter = nil
        }
        if held == nil, !gaveUp { await withCheckedContinuation { waiter = $0 } }
        return held != nil
    }

    func release() {
        released = true
        held?.resume()
        held = nil
    }
}

/// An injected `sleep` that records each interval and waits until the test
/// lets the poll go on (or the poll task is cancelled). Observable, so a test
/// waits for the next interval with `untilObserved`.
@MainActor
@Observable
private final class SteppedSleep {
    private(set) var intervals: [Duration] = []
    @ObservationIgnored private var waiters: [Int: CheckedContinuation<Void, Never>] = [:]

    func sleep(_ interval: Duration) async {
        intervals.append(interval)
        let key = intervals.count
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled { continuation.resume() } else { waiters[key] = continuation }
            }
        } onCancel: {
            Task { @MainActor in self.resume(key) }
        }
    }

    /// Lets the newest sleep return.
    func wake() {
        resume(intervals.count)
    }

    private func resume(_ key: Int) {
        waiters.removeValue(forKey: key)?.resume()
    }
}

@MainActor
private final class CountingNotifier: AutomationRunNotifying {
    private(set) var runIDs: [Int64] = []

    func runFinished(
        name: String,
        status: AutomationRunStatus,
        summary: String,
        error: String,
        automationID: Int64,
        runID: Int64
    ) {
        runIDs.append(runID)
    }

    private(set) var disabledRunIDs: [Int64?] = []
    private(set) var failureCounts: [Int] = []

    func automationDisabled(name: String, reason: String, automationID: Int64, runID: Int64?) {
        disabledRunIDs.append(runID)
    }

    func automationsFailed(count: Int) {
        failureCounts.append(count)
    }

    func automationsDisabled(count: Int) {
        failureCounts.append(-count)
    }
}

@MainActor
final class AutomationsViewModelTests: XCTestCase {
    private var pool: DatabasePool!
    private var path = ""
    private var runner: ScriptedRunner!
    private var suiteName = ""
    private var defaults: UserDefaults!
    private let now = Date(timeIntervalSince1970: 1_792_152_000) // 2026-10-16T12:00:00Z

    override func setUp() async throws {
        try await super.setUp()
        (pool, path) = try TestDatabase.createPool()
        runner = ScriptedRunner()
        suiteName = "AutomationsViewModelTests-\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suiteName)
    }

    override func tearDown() async throws {
        runner.release()
        defaults.removePersistentDomain(forName: suiteName)
        defaults = nil
        pool = nil
        TestDatabase.cleanup(path: path)
        try await super.tearDown()
    }

    /// Tests that never call `start()` never sleep.
    private func makeViewModel(sleep: @escaping (Duration) async -> Void = { _ in }) -> AutomationsViewModel {
        let now = self.now
        return AutomationsViewModel(dbPool: pool, cli: AutomationsCLI(runner: runner), defaults: defaults,
                                    now: { now }, sleep: sleep)
    }

    nonisolated private static func json(_ text: String) -> Data { Data(text.utf8) }

    nonisolated private static let failure = CLIRunnerError.nonZeroExit(code: 1, stderr: "automation 7 is not runnable: disabled\n")

    // MARK: - Reads

    func testListAndBadgesFromDatabase() throws {
        try pool.write { db in
            try TestDatabase.insertAutomation(db, slug: "mail", name: "Mail triage", approvalHash: "h2",
                                              confirmedHash: "h1")
            try TestDatabase.insertAutomation(db, slug: "digest", name: "Digest", enabled: false)
            try TestDatabase.insertAutomation(db, slug: "gone", name: "Gone", removedAt: "2026-10-10T00:00:00Z")
        }
        let vm = makeViewModel()
        vm.refresh()
        XCTAssertEqual(vm.items.map(\.automation.name), ["Digest", "Mail triage"])
        XCTAssertEqual(vm.items.map(\.badges), [[.disabled], [.needsConfirmation]])
        XCTAssertNil(vm.lastError)
    }

    func testAttentionCountFeedsBadge() throws {
        try pool.write { db in
            try TestDatabase.insertAutomation(db, slug: "new", approvalHash: "h2", confirmedHash: "")
            let id = try TestDatabase.insertAutomation(db, slug: "ok")
            try TestDatabase.insertAutomationRun(db, automationID: id, status: "waiting", waitingReason: "approval")
            try TestDatabase.insertAutomationRun(db, automationID: id, status: "waiting", waitingReason: "session")
        }
        let vm = makeViewModel()
        vm.refresh()
        XCTAssertEqual(vm.attentionCount, 2)

        try pool.write { db in try db.execute(sql: "UPDATE automations SET confirmed_hash = approval_hash") }
        vm.refresh()
        XCTAssertEqual(vm.attentionCount, 1)
    }

    /// The daemon writes inbox outputs from another process; the poll is what
    /// tells the Inbox sidebar badge to re-read, and only when the count moved.
    func testInboxOutputCountChangeNotifiesTheInboxBadge() throws {
        let (automationID, runID) = try pool.write { db -> (Int64, Int64) in
            let id = try TestDatabase.insertAutomation(db)
            return (id, try TestDatabase.insertAutomationRun(db, automationID: id))
        }
        let vm = makeViewModel()
        var notified = 0
        vm.onInboxOutputCountChanged = { notified += 1 }

        vm.refresh()
        XCTAssertEqual(notified, 0, "no outputs, no change")

        try pool.write { db in
            try TestDatabase.insertAutomationOutput(db, automationID: automationID, runID: runID)
            try TestDatabase.insertAutomationOutput(db, automationID: automationID, runID: runID, kind: "report")
        }
        vm.refresh()
        XCTAssertEqual(vm.inboxOutputCount, 1)
        XCTAssertEqual(notified, 1)

        vm.refresh()
        XCTAssertEqual(notified, 1, "an unchanged count does not refresh the badge again")
    }

    // MARK: - Panel

    func testSelectShowsTheCard() {
        let vm = makeViewModel()
        XCTAssertEqual(vm.panel, .empty)
        vm.select(7)
        XCTAssertEqual(vm.panel, .card(7))
        XCTAssertEqual(vm.selectedID, 7)
        vm.select(nil)
        XCTAssertEqual(vm.panel, .empty)
        vm.showCard(8)
        XCTAssertEqual(vm.panel, .card(8))
        XCTAssertEqual(vm.selectedID, 8)
    }

    /// A built-in's card outlives its panel: the same model per automation.
    func testBuiltinCardIsKeptPerAutomation() {
        let vm = makeViewModel()
        let brief = Automation(id: 3, slug: "morning-brief", path: "builtin:morning-brief", origin: .builtin,
                               builtinID: "morning-brief")
        let other = Automation(id: 4, slug: "x", path: "builtin:x", origin: .builtin, builtinID: "x")
        let card = vm.builtinCard(brief)
        XCTAssertTrue(vm.builtinCard(brief) === card)
        XCTAssertFalse(vm.builtinCard(other) === card)
    }

    func testShowNewKeepsTheFixedScope() {
        let vm = makeViewModel()
        let scope = AutomationScopeChoice.workbench(id: 3, name: "acme", folder: "/tmp/acme")
        vm.select(7)
        vm.showNew(AutomationNewFlow(fixedScope: scope, composerPrefill: "Summarise the board"))
        XCTAssertEqual(vm.panel, .new(AutomationNewFlow(fixedScope: scope, composerPrefill: "Summarise the board")))
        XCTAssertNil(vm.selectedID, "the list has no selected row while New is open")
        XCTAssertEqual(scope.workbenchID, 3)
        XCTAssertEqual(scope.recipeDir(workspaceDir: "/tmp/ws"), "/tmp/acme/.watchtower/automations")
        XCTAssertNil(AutomationScopeChoice.personal.workbenchID)
        XCTAssertEqual(AutomationScopeChoice.personal.recipeDir(workspaceDir: "/tmp/ws"), "/tmp/ws/automations")
    }

    /// Quick run and header buttons leave an unconfirmed recipe here: its
    /// card opens (its banner leads to the editor), and the request is cleared.
    func testPendingConfirmOpensTheCard() {
        let vm = makeViewModel()
        vm.showNew(AutomationNewFlow())
        vm.pendingConfirmID = 7
        vm.consumePendingConfirm()
        XCTAssertEqual(vm.panel, .card(7))
        XCTAssertEqual(vm.selectedID, 7)
        XCTAssertNil(vm.pendingConfirmID)

        vm.showNew(AutomationNewFlow())
        vm.consumePendingConfirm()
        XCTAssertEqual(vm.panel, .new(AutomationNewFlow()), "nothing pending: the panel stays")
    }

    /// The list picks its first row only while the panel is empty (or shows
    /// a card that is gone): New, a template or the editor are never replaced.
    func testAutoSelectOnlyFromTheEmptyPanel() throws {
        let (first, second) = try pool.write { db in
            (try TestDatabase.insertAutomation(db, slug: "a", name: "A"),
             try TestDatabase.insertAutomation(db, slug: "b", name: "B"))
        }
        let vm = makeViewModel()
        vm.refresh()
        vm.autoSelect(first: first)
        XCTAssertEqual(vm.panel, .card(first))

        vm.autoSelect(first: second)
        XCTAssertEqual(vm.panel, .card(first), "an open card that exists stays")

        vm.showNew(AutomationNewFlow())
        vm.autoSelect(first: first)
        XCTAssertEqual(vm.panel, .new(AutomationNewFlow()), "a list change never bounces New back to a card")

        vm.showEditor(.existing(second))
        vm.autoSelect(first: first)
        XCTAssertEqual(vm.panel, .editor(.existing(second)))

        vm.showCard(99)
        vm.autoSelect(first: first)
        XCTAssertEqual(vm.panel, .card(first), "a card that is gone gives way to the first row")

        vm.select(nil)
        vm.autoSelect(first: nil)
        XCTAssertEqual(vm.panel, .empty)
    }

    // MARK: - A deleted recipe's card

    private static let restoredPath = "/tmp/acme/.watchtower/automations/1-digest.md"

    /// The recipe deleted here, and another automation with its slug and name.
    private func insertDeletedRecipe() throws -> (deleted: Int64, other: Int64) {
        try pool.write { db in
            _ = try TestDatabase.insertWorkbench(db)
            return (try TestDatabase.insertAutomation(db, removedAt: "2026-10-01T09:00:00Z", workbenchID: 1),
                    try TestDatabase.insertAutomation(db))
        }
    }

    private func bringBack(_ id: Int64) throws {
        try pool.write { try $0.execute(sql: "UPDATE automations SET removed_at = NULL WHERE id = ?", arguments: [id]) }
    }

    /// Restore ended and the list read the recipe before the statuses did
    /// (they still call it deleted, or its press lasts).
    func testARestoredRecipesCardOpensWhenTheListHasItFirst() throws {
        let (id, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        vm.showDeletedRecipe(path: Self.restoredPath, workbenchID: 1)
        vm.refresh()
        vm.autoSelect(first: other, deleted: [Self.restoredPath])
        XCTAssertEqual(vm.panel, .deletedRecipe(Self.restoredPath), "not back yet; the namesake is not it")
        try bringBack(id)
        vm.refresh()
        vm.autoSelect(first: other, deleted: [Self.restoredPath])
        XCTAssertEqual(vm.panel, .card(id))
        XCTAssertEqual(vm.selectedID, id)
    }

    /// The statuses are read first: the list on screen does not have the
    /// recipe yet, the database does.
    func testARestoredRecipesCardOpensWhenTheStatusesAreReadFirst() throws {
        let (id, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        vm.showDeletedRecipe(path: Self.restoredPath, workbenchID: 1)
        vm.refresh()
        try bringBack(id)
        vm.autoSelect(first: other, deleted: [])
        XCTAssertEqual(vm.panel, .card(id))
    }

    func testARecipeGoneFromBothReadsGivesWayToTheFirstRow() throws {
        let (_, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        vm.showDeletedRecipe(path: Self.restoredPath, workbenchID: 1)
        vm.autoSelect(first: other, deleted: [])
        XCTAssertEqual(vm.panel, .card(other))
    }

    func testARestoreDoesNotTakeTheOwnerBack() throws {
        let (id, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        let elsewhere: [(AutomationsPanel, () -> Void)] = [
            (.card(other), { vm.select(other) }), (.new(AutomationNewFlow()), { vm.showNew(AutomationNewFlow()) }),
            (.deletedRecipe("/w/other.md"), { vm.showDeletedRecipe(path: "/w/other.md", workbenchID: 1) })
        ]
        for (panel, open) in elsewhere {
            vm.showDeletedRecipe(path: Self.restoredPath, workbenchID: 1)
            open()
            try bringBack(id)
            vm.refresh()
            vm.autoSelect(first: id, deleted: ["/w/other.md"])
            XCTAssertEqual(vm.panel, panel)
            try pool.write { try $0.execute(sql: "UPDATE automations SET removed_at = 'x' WHERE id = ?", arguments: [id]) }
        }
    }

    /// A list that cannot be read proves nothing: the panel waits for the
    /// next read, whose success clears the error and asks again.
    func testAFailedListReadDoesNotJumpToTheFirstRow() throws {
        let (id, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        vm.showDeletedRecipe(path: Self.restoredPath, workbenchID: 1)
        try bringBack(id)
        try pool.write { try $0.execute(sql: "ALTER TABLE automation_runs RENAME TO automation_runs_away") }
        vm.autoSelect(first: other, deleted: [])
        XCTAssertEqual(vm.panel, .deletedRecipe(Self.restoredPath))
        XCTAssertNotNil(vm.lastError)
        try pool.write { try $0.execute(sql: "ALTER TABLE automation_runs_away RENAME TO automation_runs") }
        vm.refresh()
        XCTAssertNil(vm.lastError)
        vm.autoSelect(first: other, deleted: [])
        XCTAssertEqual(vm.panel, .card(id))
    }

    /// **Compare…** and a notice of a conflict open the panel, for a live
    /// recipe and a deleted one; a list change never replaces it.
    func testAConflictNoticeOpensTheComparePanel() throws {
        let (id, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        for automationID in [other, 0] {
            vm.select(other)
            vm.pendingPushRequest = AutomationPushRequest(
                path: Self.restoredPath, automationID: automationID, workbenchID: 1, place: .compare)
            vm.consumePendingPushRequest(first: other, deleted: [])
            XCTAssertEqual(vm.panel, .compare(path: Self.restoredPath, workbenchID: 1))
            XCTAssertNil(vm.selectedID)
            XCTAssertNil(vm.pendingPushRequest)
        }
        vm.refresh()
        vm.autoSelect(first: id, deleted: [])
        XCTAssertEqual(vm.panel, .compare(path: Self.restoredPath, workbenchID: 1))
    }

    /// Closing lands on what the recipe is now: the deleted card while it
    /// waits, the live card when it is back, else the first row.
    func testClosingTheComparePanelShowsTheRecipesCard() throws {
        let (id, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        func close(deleted: [String]) {
            vm.showCompare(path: Self.restoredPath, workbenchID: 1)
            vm.closeCompare(path: Self.restoredPath, first: other, deleted: deleted)
        }
        close(deleted: [Self.restoredPath])
        XCTAssertEqual(vm.panel, .deletedRecipe(Self.restoredPath))
        close(deleted: [])
        XCTAssertEqual(vm.panel, .card(other))
        try bringBack(id)
        close(deleted: [])
        XCTAssertEqual(vm.panel, .card(id))
    }

    /// The owner opened something else while the choice ran: it stays.
    func testALateCloseDoesNotReplaceWhatTheOwnerOpened() throws {
        let (_, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        vm.showCompare(path: Self.restoredPath, workbenchID: 1)
        vm.showNew(AutomationNewFlow())
        vm.closeCompare(path: Self.restoredPath, first: other, deleted: [])
        XCTAssertEqual(vm.panel, .new(AutomationNewFlow()))

        vm.showCompare(path: "/w/other.md", workbenchID: 1)
        vm.closeCompare(path: Self.restoredPath, first: other, deleted: [])
        XCTAssertEqual(vm.panel, .compare(path: "/w/other.md", workbenchID: 1))
    }

    /// An old notice of a deletion: the page's statuses are already read, so
    /// nothing changes after the click that would ask again.
    func testAnOldDeletionNoticeOpensWhatTheRecipeIsNow() throws {
        let (id, other) = try insertDeletedRecipe()
        let vm = makeViewModel()
        func click(deleted: [String]?) {
            vm.pendingPushRequest = AutomationPushRequest(path: Self.restoredPath, automationID: 0, workbenchID: 1, place: .card)
            vm.consumePendingPushRequest(first: other, deleted: deleted)
        }
        click(deleted: [Self.restoredPath])
        XCTAssertEqual(vm.panel, .deletedRecipe(Self.restoredPath), "still waits for the owner")
        click(deleted: [])
        XCTAssertEqual(vm.panel, .card(other), "settled and gone")

        click(deleted: nil)
        XCTAssertEqual(vm.panel, .deletedRecipe(Self.restoredPath), "the statuses were not read yet")
        vm.autoSelect(first: other, deleted: [])
        XCTAssertEqual(vm.panel, .card(other), "settled and gone, by the first read")

        try bringBack(id)
        for deleted in [nil, []] as [[String]?] {
            vm.showNew(AutomationNewFlow())
            click(deleted: deleted)
            XCTAssertEqual(vm.panel, .card(id), "it lives again")
        }
    }

    /// A finished template opens its first copy's card once, and only while
    /// that template's panel is shown.
    func testTemplateFinishedOpensTheCardOnlyFromItsPanel() {
        let vm = makeViewModel()
        vm.showTemplate(name: "jira-state-report", scope: .personal)
        vm.templateFinished(name: "jira-state-report", scope: .personal, firstID: 11)
        XCTAssertEqual(vm.panel, .card(11))

        vm.showNew(AutomationNewFlow())
        vm.templateFinished(name: "jira-state-report", scope: .personal, firstID: 11)
        XCTAssertEqual(vm.panel, .new(AutomationNewFlow()), "a panel no longer shown navigates nowhere")

        vm.showTemplate(name: "release-buttons", scope: .personal)
        vm.templateFinished(name: "jira-state-report", scope: .personal, firstID: 11)
        XCTAssertEqual(vm.panel, .template(name: "release-buttons", scope: .personal))
    }

    /// The New flow's composer text rides along to the editor once; any
    /// other panel drops it.
    func testShowEditorCarriesTheComposerPrefill() {
        let vm = makeViewModel()
        let target = AutomationEditorTarget.newDraft(contextID: "d1", scope: .personal, startText: nil)
        vm.showEditor(target, composerPrefill: "When I react with :eyes:, ")
        XCTAssertEqual(vm.panel, .editor(target))
        XCTAssertNil(vm.selectedID)
        XCTAssertEqual(vm.composerPrefill, "When I react with :eyes:, ")

        vm.showEditor(.existing(7))
        XCTAssertEqual(vm.selectedID, 7, "an edit keeps its row selected")
        XCTAssertNil(vm.composerPrefill)

        vm.showEditor(target, composerPrefill: "x")
        vm.showCard(7)
        XCTAssertNil(vm.composerPrefill)

        vm.showEditor(target, composerPrefill: "x")
        vm.showTemplate(name: "jira-state-report", scope: .personal)
        XCTAssertEqual(vm.panel, .template(name: "jira-state-report", scope: .personal))
        XCTAssertNil(vm.selectedID)
        XCTAssertNil(vm.composerPrefill)
    }

    // MARK: - Group collapse

    /// A row opened in a folded group (the Inbox, a notification,
    /// auto-select) opens that group, and the opened state is stored.
    func testSelectingInCollapsedSectionRevealsIt() throws {
        let (personalID, workbenchID) = try pool.write { db -> (Int64, Int64) in
            let workbench = try TestDatabase.insertWorkbench(db)
            let personal = try TestDatabase.insertAutomation(db, slug: "mail", name: "Mail")
            let inWorkbench = try TestDatabase.insertAutomation(db, slug: "ci", name: "CI", workbenchID: workbench)
            return (personal, inWorkbench)
        }
        let vm = makeViewModel()
        vm.refresh()
        let workbench = try XCTUnwrap(vm.sectionID(forAutomation: workbenchID))
        XCTAssertEqual(vm.sectionID(forAutomation: personalID), "personal")
        XCTAssertTrue(workbench.hasPrefix("workbench-"))
        XCTAssertNil(vm.sectionID(forAutomation: 999))

        vm.toggleSection("personal")
        vm.toggleSection(workbench)
        vm.toggleSection("builtin")
        XCTAssertEqual(vm.collapse.collapsed, ["personal", workbench, "builtin"])

        vm.select(personalID)
        XCTAssertEqual(vm.collapse.collapsed, [workbench, "builtin"])
        vm.open(automationID: workbenchID, runID: nil)
        XCTAssertEqual(vm.collapse.collapsed, ["builtin"])
        XCTAssertEqual(defaults.stringArray(forKey: AutomationsViewModel.collapsedSectionsKey), ["builtin"])

        // A new draft opens its scope's group.
        vm.toggleSection("personal")
        vm.showEditor(.newDraft(contextID: "d1", scope: .personal, startText: nil))
        XCTAssertEqual(vm.collapse.collapsed, ["builtin"])
        // Opening a row in an open group stores nothing new.
        vm.select(personalID)
        XCTAssertEqual(vm.collapse.collapsed, ["builtin"])
    }

    /// Selecting on a cold tab (the list not loaded yet) still opens the
    /// row's folded group once the first refresh brings it in.
    func testSelectOnColdTabRevealsAfterFirstRefresh() throws {
        let id = try pool.write { db in try TestDatabase.insertAutomation(db, slug: "mail", name: "Mail") }
        defaults.set(["personal"], forKey: AutomationsViewModel.collapsedSectionsKey)
        let vm = makeViewModel()
        XCTAssertEqual(vm.collapse.collapsed, ["personal"])
        vm.select(id)
        vm.refresh()
        XCTAssertEqual(vm.collapse.collapsed, [])
        XCTAssertEqual(defaults.stringArray(forKey: AutomationsViewModel.collapsedSectionsKey), [])
        // The owner folds it again: later polls do not reopen it.
        vm.toggleSection("personal")
        vm.refresh()
        XCTAssertEqual(vm.collapse.collapsed, ["personal"])
    }

    func testCollapsePersistsAcrossInit() {
        let first = makeViewModel()
        XCTAssertEqual(first.collapse.collapsed, [], "every group starts open")
        first.toggleSection("builtin")
        first.toggleSection("workbench-3")
        first.toggleSection("workbench-3")
        XCTAssertEqual(defaults.stringArray(forKey: AutomationsViewModel.collapsedSectionsKey), ["builtin"])

        let second = makeViewModel()
        XCTAssertEqual(second.collapse.collapsed, ["builtin"])
    }

    /// A search opens every group with a match on screen only: the stored
    /// set stays, so clearing the search restores it.
    func testSearchDoesNotWriteCollapse() throws {
        try pool.write { db in _ = try TestDatabase.insertAutomation(db, slug: "mail", name: "Mail") }
        let vm = makeViewModel()
        vm.refresh()
        vm.toggleSection("personal")
        let section = try XCTUnwrap(
            AutomationListSections.make(items: vm.items, drafts: [], workbenches: [], query: "mai").first
        )
        XCTAssertTrue(vm.isExpanded(section, query: "mai"))
        XCTAssertFalse(vm.isExpanded(section, query: "  "))
        XCTAssertEqual(vm.collapse.collapsed, ["personal"])
        XCTAssertEqual(defaults.stringArray(forKey: AutomationsViewModel.collapsedSectionsKey), ["personal"])
    }

    /// Draft rows come with the list read: workbench drafts only for
    /// workbenches that exist; Discard removes the cache file and its row.
    func testRefreshReadsDraftRowsAndDiscardRemovesOne() async throws {
        let (personal, gone) = try await pool.write { db -> (Int64, Int64) in
            _ = try TestDatabase.insertWorkbench(db)
            for context in ["d1", "d2-wb9"] {
                try db.execute(sql: """
                    INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
                    VALUES ('New automation', 'automation_draft', ?, 0, 0)
                    """, arguments: [context])
            }
            return (db.lastInsertedRowID - 1, db.lastInsertedRowID)
        }
        let line = #"{"recipe_text":"x","result":null,"error":"boom"}"# + "\n"
        try await pool.write { db in
            for id in [personal, gone] {
                try AutomationDraftCacheQueries.append(db, conversationID: id, entryJSON: line, at: Date())
            }
        }
        let vm = makeViewModel()
        vm.refresh()
        XCTAssertEqual(vm.draftRows.map(\.conversationID), [personal])

        vm.showEditor(.newDraft(contextID: "d1", scope: .personal, startText: nil))
        await vm.discardDraft(contextID: "d1")
        XCTAssertEqual(vm.draftRows, [])
        XCTAssertEqual(vm.panel, .empty)
        let left = try await pool.read { try AutomationDraftCacheQueries.entries($0, conversationID: personal) }
        XCTAssertEqual(left, [])
        vm.refresh()
        XCTAssertEqual(vm.draftRows, [])
    }

    /// A new draft open in the editor whose chat never drafted (Adjust in
    /// Chat, an Inbox proposal's Open Draft) has no cache file: it is a row
    /// while the editor holds it, so leaving the panel never loses it.
    func testOpenNewDraftWithoutACacheIsARow() async throws {
        let (open, closed) = try await pool.write { db -> (Int64, Int64) in
            for context in ["d1", "d2"] {
                try db.execute(sql: """
                    INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
                    VALUES ('New automation', 'automation_draft', ?, 0, 0)
                    """, arguments: [context])
            }
            return (db.lastInsertedRowID - 1, db.lastInsertedRowID)
        }
        let vm = makeViewModel()
        vm.refresh()
        XCTAssertEqual(vm.draftRows, [], "no cache, no open draft: no row")

        vm.openNewDrafts = { [open: "Morning digest"] }
        vm.refresh()
        XCTAssertEqual(vm.draftRows.map(\.conversationID), [open])
        XCTAssertEqual(vm.draftRows.first?.name, "Morning digest")
        XCTAssertEqual(vm.draftRows.first?.contextID, "d1")
        XCTAssertFalse(vm.draftRows.contains { $0.conversationID == closed })

        vm.openNewDrafts = { [open: ""] }
        vm.refresh()
        XCTAssertEqual(vm.draftRows.first?.name, AutomationDraftRows.untitled)

        await vm.discardDraft(contextID: "d1")
        XCTAssertEqual(vm.draftRows, [])
        XCTAssertNil(vm.lastError, "a draft with no file discards quietly")
    }

    func testSelectLoadsCardAndToggleRunLoadsSteps() throws {
        let (id, runID) = try pool.write { db -> (Int64, Int64) in
            let id = try TestDatabase.insertAutomation(db)
            let runID = try TestDatabase.insertAutomationRun(db, automationID: id)
            try TestDatabase.insertAutomationStep(db, runID: runID, seq: 1, kind: "tool", name: "list_jira_issues")
            try TestDatabase.insertAutomationOutput(db, automationID: id, runID: runID, kind: "report", title: "Weekly")
            try TestDatabase.insertAutomationGrant(db, automationID: id, tool: "create_jira_issue", grantHash: "h1")
            return (id, runID)
        }
        let vm = makeViewModel()
        vm.select(id)
        XCTAssertEqual(vm.runs[id]?.map(\.id), [runID])
        XCTAssertEqual(vm.reports[id]?.map(\.title), ["Weekly"])
        XCTAssertEqual(vm.grants[id]?.map(\.tool), ["create_jira_issue"])
        XCTAssertNil(vm.steps[runID])

        vm.toggleRun(runID)
        XCTAssertEqual(vm.expandedRuns, [runID])
        XCTAssertEqual(vm.steps[runID]?.map(\.name), ["list_jira_issues"])
        vm.toggleRun(runID)
        XCTAssertEqual(vm.expandedRuns, [])
    }

    func testOpenSelectsAndExpandsTheRun() throws {
        let (id, runID) = try pool.write { db -> (Int64, Int64) in
            let id = try TestDatabase.insertAutomation(db)
            let runID = try TestDatabase.insertAutomationRun(db, automationID: id)
            try TestDatabase.insertAutomationStep(db, runID: runID, seq: 1, kind: "state", status: "ok")
            return (id, runID)
        }
        let vm = makeViewModel()
        vm.open(automationID: id, runID: runID)
        XCTAssertEqual(vm.selectedID, id)
        XCTAssertEqual(vm.expandedRuns, [runID])
        XCTAssertEqual(vm.steps[runID]?.count, 1)
    }

    // MARK: - Run now

    func testRunNowPassesCLIArgsAndRefreshes() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let pool = try XCTUnwrap(self.pool)
        runner.on("run") { _ in
            // The daemon queues the run from another process.
            try pool.write { db in _ = try TestDatabase.insertAutomationRun(db, automationID: id, status: "queued") }
            return Self.json(#"{"run_id":9,"coalesced":false,"daemon_running":true}"#)
        }
        let vm = makeViewModel()
        vm.refresh()
        XCTAssertNil(vm.items.first?.activeRun)

        await vm.runNow(id)

        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"]])
        XCTAssertNil(vm.busy[id])
        XCTAssertEqual(vm.items.first?.activeRun?.status, .queued, "refreshed after the call")
        XCTAssertNil(vm.lastError)
    }

    func testRunNowFailureShowsErrorAndKeepsList() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("run") { _ in throw Self.failure }
        let vm = makeViewModel()
        vm.refresh()
        let before = vm.items

        await vm.runNow(id)

        XCTAssertEqual(vm.lastError, "automation 7 is not runnable: disabled")
        XCTAssertEqual(vm.items, before)
        XCTAssertNil(vm.busy[id])
    }

    func testRunNowMarksBusyWhileTheCallRuns() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("run") { _ in Self.json(#"{"run_id":9,"coalesced":false,"daemon_running":true}"#) }
        runner.hold("run")
        let vm = makeViewModel()
        let task = Task { await vm.runNow(id) }
        await runner.untilHolding()
        XCTAssertEqual(vm.busy[id], .running)
        await vm.runNow(id) // a second click while busy calls nothing
        XCTAssertEqual(runner.invocations.count, 1)
        runner.release()
        await task.value
        XCTAssertNil(vm.busy[id])
    }

    /// Lifecycle rule (J9): Run now started, the owner leaves the tab and the
    /// card closes, the call finishes in the AppState-owned view model, and
    /// coming back shows the queued run with nothing left busy.
    func testRunNowSurvivesNavigation() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let pool = try XCTUnwrap(self.pool)
        runner.on("run") { _ in
            try pool.write { db in _ = try TestDatabase.insertAutomationRun(db, automationID: id, status: "queued") }
            return Self.json(#"{"run_id":9,"coalesced":false,"daemon_running":true}"#)
        }
        runner.hold("run")
        let vm = makeViewModel()
        vm.setTabVisible(true)
        vm.select(id)

        let task = Task { await vm.runNow(id) }
        await runner.untilHolding()
        XCTAssertEqual(vm.busy[id], .running)

        vm.setTabVisible(false)
        vm.select(nil)
        runner.release()
        await task.value

        vm.setTabVisible(true)
        vm.select(id)
        XCTAssertNil(vm.busy[id])
        XCTAssertEqual(vm.items.first?.activeRun?.status, .queued)
        XCTAssertNil(vm.lastError)
    }

    /// J13: a failed read of the list is cleared by the next read that
    /// works; a CLI failure is not cleared by the refresh after it.
    func testReadErrorClearsOnTheNextGoodReadCLIErrorStays() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let vm = makeViewModel()
        try await pool.write { db in try db.execute(sql: "ALTER TABLE automations RENAME TO automations_away") }
        vm.refresh()
        XCTAssertTrue(vm.lastError?.hasPrefix("Could not read automations") ?? false, "\(String(describing: vm.lastError))")
        try await pool.write { db in try db.execute(sql: "ALTER TABLE automations_away RENAME TO automations") }
        vm.refresh()
        XCTAssertNil(vm.lastError, "the next good read clears a read error")

        runner.on("run") { _ in throw Self.failure }
        await vm.runNow(id)
        XCTAssertEqual(vm.lastError, "automation 7 is not runnable: disabled")
        vm.refresh()
        XCTAssertEqual(vm.lastError, "automation 7 is not runnable: disabled", "a CLI failure stays")
    }

    // MARK: - Dry run

    private func seedDryRun() throws -> Int64 {
        try pool.write { db in
            let id = try TestDatabase.insertAutomation(db, approvalHash: "h2", confirmedHash: "")
            // Pad run ids so the dry run is run 12.
            for _ in 0..<11 { try TestDatabase.insertAutomationRun(db, automationID: id) }
            let dry = try TestDatabase.insertAutomationRun(db, automationID: id, trigger: "dry_run")
            XCTAssertEqual(dry, 12)
            try TestDatabase.insertAutomationStep(db, runID: 12, seq: 1, kind: "tool", name: "list_jira_issues")
            try TestDatabase.insertAutomationStep(db, runID: 12, seq: 2, kind: "output", name: "inbox",
                                                  argsJSON: #"{"title":"Two tickets"}"#, status: "dry_run")
            try TestDatabase.insertAutomationStep(db, runID: 12, seq: 3, kind: "state", status: "dry_run")
            return id
        }
    }

    private func answerDryRun() {
        runner.on("dry-run") { _ in
            Self.json(#"{"run_id":12,"status":"succeeded","error":"","input_tokens":100,"output_tokens":20}"#)
        }
    }

    nonisolated private static let dryRunLines = ["Read list_jira_issues", "Would post to Inbox: Two tickets", "Would save state"]

    func testDryRunRendersLinesFromStepsOfReturnedRun() async throws {
        let id = try seedDryRun()
        answerDryRun()
        let vm = makeViewModel()

        await vm.dryRun(id)

        XCTAssertEqual(runner.invocations, [["automations", "dry-run", String(id), "--json"]])
        XCTAssertEqual(vm.dryRuns[id], .done(runID: 12, lines: Self.dryRunLines, tokens: 120, status: "succeeded"))
        XCTAssertNil(vm.busy[id])
    }

    func testDryRunFailureIsShownOnTheCard() async throws {
        let id = try seedDryRun()
        runner.on("dry-run") { _ in throw Self.failure }
        let vm = makeViewModel()

        await vm.dryRun(id)

        XCTAssertEqual(vm.dryRuns[id], .failed("automation 7 is not runnable: disabled"))
        XCTAssertNil(vm.busy[id])
    }

    /// J11: the dry run ran (and spent tokens) but its steps could not be
    /// read: the card says it finished, not that it failed.
    func testDryRunStepsReadFailureSaysTheRunFinished() async throws {
        let id = try seedDryRun()
        let pool = try XCTUnwrap(self.pool)
        runner.on("dry-run") { _ in
            try pool.write { db in try db.execute(sql: "ALTER TABLE automation_run_steps RENAME TO steps_away") }
            return Self.json(#"{"run_id":12,"status":"succeeded","error":"","input_tokens":100,"output_tokens":20}"#)
        }
        let vm = makeViewModel()

        await vm.dryRun(id)

        guard case let .failed(message) = vm.dryRuns[id] else {
            return XCTFail("got \(String(describing: vm.dryRuns[id]))")
        }
        XCTAssertTrue(message.hasPrefix("Dry run finished (succeeded, 120 tokens); could not load its steps: "), message)
        XCTAssertNil(vm.busy[id])
    }

    func testDryRunSurvivesNavigation() async throws {
        let id = try seedDryRun()
        answerDryRun()
        runner.hold("dry-run")
        let vm = makeViewModel()
        vm.setTabVisible(true)
        vm.select(id)

        let task = Task { await vm.dryRun(id) }
        await runner.untilHolding()
        XCTAssertEqual(vm.dryRuns[id], .running)
        XCTAssertEqual(vm.busy[id], .dryRunning)

        // The owner leaves the tab and the card closes.
        vm.setTabVisible(false)
        vm.select(nil)

        runner.release()
        await task.value

        vm.setTabVisible(true)
        vm.select(id)
        XCTAssertEqual(vm.dryRuns[id], .done(runID: 12, lines: Self.dryRunLines, tokens: 120, status: "succeeded"))
        XCTAssertNil(vm.busy[id])
    }

    // MARK: - Enable, delete, cancel

    func testRerunPassesRerunOf() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("run") { _ in Self.json(#"{"run_id":10,"coalesced":false,"daemon_running":true}"#) }
        let vm = makeViewModel()
        await vm.rerun(id, runID: 4)
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--rerun-of", "4", "--json"]])
        XCTAssertNil(vm.busy[id])
        XCTAssertNil(vm.lastError)
    }

    func testLoadDetailReadsShowJSONAndKeepsItOnFailure() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("show") { _ in
            Self.json(#"{"id":\#(id),"slug":"digest","scope":"personal","path":"/tmp/acme/digest.md","#
                + #""name":"Digest","description":"Reads **mail**.","enabled":true,"runnable":false,"#
                + #""needs_confirmation":true,"widening":["llm:light"],"#
                + #""changes":[{"field":"trigger","old":"a","new":"b"}],"changes_known":true}"#)
        }
        let vm = makeViewModel()
        await vm.loadDetail(id)
        XCTAssertEqual(runner.invocations, [["automations", "show", String(id), "--json"]])
        XCTAssertEqual(vm.details[id]?.description, "Reads **mail**.")
        XCTAssertEqual(vm.details[id]?.widening, ["llm:light"])
        XCTAssertEqual(vm.details[id]?.changes.map(\.field), ["trigger"])
        XCTAssertNil(vm.detailErrors[id])

        runner.on("show") { _ in throw Self.failure }
        await vm.loadDetail(id)
        XCTAssertEqual(vm.details[id]?.name, "Digest", "a failed read keeps the previous detail")
        XCTAssertEqual(vm.detailErrors[id], "automation 7 is not runnable: disabled")
    }

    /// Leaving the card (or switching rows fast) cancels the read: that is
    /// not an error to show on the card.
    func testLoadDetailIgnoresCancellation() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("show") { _ in throw CancellationError() }
        let vm = makeViewModel()
        await vm.loadDetail(id)
        XCTAssertNil(vm.detailErrors[id])
        XCTAssertNil(vm.details[id])
        XCTAssertNil(vm.lastError)
    }

    /// The newest run opens expanded once; a collapse by the owner sticks
    /// across card appearances until another run becomes the newest.
    func testNewestRunExpandsOnlyTheFirstTimeItIsNewest() throws {
        let (id, otherID, runID) = try pool.write { db -> (Int64, Int64, Int64) in
            let id = try TestDatabase.insertAutomation(db)
            let otherID = try TestDatabase.insertAutomation(db, slug: "other")
            let runID = try TestDatabase.insertAutomationRun(db, automationID: id)
            return (id, otherID, runID)
        }
        let vm = makeViewModel()
        vm.select(id)
        vm.expandNewestRun(id)
        XCTAssertEqual(vm.expandedRuns, [runID])

        vm.toggleRun(runID)
        vm.expandNewestRun(id)
        XCTAssertEqual(vm.expandedRuns, [], "the owner's collapse sticks")

        vm.select(otherID)
        vm.select(id)
        vm.expandNewestRun(id)
        XCTAssertEqual(vm.expandedRuns, [], "coming back to the card does not re-expand it")

        let newer = try pool.write { db in
            try TestDatabase.insertAutomationRun(db, automationID: id, queuedAt: "2026-10-16T13:00:00Z")
        }
        vm.refresh()
        XCTAssertEqual(vm.runs[id]?.first?.id, newer)
        vm.expandNewestRun(id)
        XCTAssertEqual(vm.expandedRuns, [newer], "a run that becomes the newest opens once")
    }

    func testSetEnabledArgs() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let vm = makeViewModel()
        await vm.setEnabled(id, false)
        await vm.setEnabled(id, true)
        XCTAssertEqual(runner.invocations, [["automations", "disable", String(id)], ["automations", "enable", String(id)]])
        XCTAssertNil(vm.busy[id])
    }

    func testDeleteRemovesAfterSuccessOnly() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("delete") { _ in throw Self.failure }
        let vm = makeViewModel()
        vm.select(id)

        await vm.delete(id, contentHash: "c1")

        XCTAssertEqual(vm.items.map(\.id), [id], "a failed delete keeps the row")
        XCTAssertEqual(vm.selectedID, id)
        XCTAssertEqual(vm.lastError, "automation 7 is not runnable: disabled")

        let pool = try XCTUnwrap(self.pool)
        runner.on("delete") { _ in
            try pool.write { db in try db.execute(sql: "DELETE FROM automations WHERE id = ?", arguments: [id]) }
            return Data()
        }
        await vm.delete(id, contentHash: "c1")

        XCTAssertEqual(runner.invocations.last, ["automations", "delete", String(id), "--content-hash", "c1"])
        XCTAssertEqual(vm.items, [])
        XCTAssertNil(vm.selectedID)
        XCTAssertNil(vm.runs[id])
        XCTAssertNil(vm.busy[id])
    }

    func testCancelMarksTheOwningAutomationBusy() async throws {
        let (id, runID) = try await pool.write { db -> (Int64, Int64) in
            let id = try TestDatabase.insertAutomation(db)
            return (id, try TestDatabase.insertAutomationRun(db, automationID: id, status: "running"))
        }
        runner.hold("cancel")
        let vm = makeViewModel()
        vm.refresh()
        let task = Task { await vm.cancel(runID: runID) }
        await runner.untilHolding()
        XCTAssertEqual(vm.busy[id], .cancelling)
        runner.release()
        await task.value
        XCTAssertEqual(runner.invocations, [["automations", "cancel", String(runID)]])
        XCTAssertNil(vm.busy[id])
    }

    // MARK: - Poll

    func testPollIntervalFollowsActiveRuns() async throws {
        let runID = try await pool.write { db in
            let id = try TestDatabase.insertAutomation(db)
            return try TestDatabase.insertAutomationRun(db, automationID: id, status: "running")
        }
        let sleeper = SteppedSleep()
        let vm = makeViewModel { await sleeper.sleep($0) }
        vm.start()
        defer { vm.stop() }

        await untilObserved { sleeper.intervals.count == 1 }
        XCTAssertEqual(sleeper.intervals, [.seconds(2)], "a running run polls fast")

        try await pool.write { db in
            try db.execute(sql: "UPDATE automation_runs SET status = 'succeeded' WHERE id = ?", arguments: [runID])
        }
        sleeper.wake()
        await untilObserved { sleeper.intervals.count == 2 }
        XCTAssertEqual(sleeper.intervals.last, .seconds(60), "the run ended and the tab is hidden: badge cadence")
        XCTAssertNil(vm.items.first?.activeRun)
    }

    func testTabVisibilityChangesTheCadenceAtOnce() async throws {
        try await pool.write { db in _ = try TestDatabase.insertAutomation(db) }
        let sleeper = SteppedSleep()
        let vm = makeViewModel { await sleeper.sleep($0) }
        vm.start()
        defer { vm.stop() }
        await untilObserved { sleeper.intervals.count == 1 }
        XCTAssertEqual(sleeper.intervals, [.seconds(60)])

        vm.setTabVisible(true)
        await untilObserved { sleeper.intervals.count == 2 }
        XCTAssertEqual(sleeper.intervals.last, .seconds(10))
    }

    /// Quick run's finish watch rides this poll: each tick checks the
    /// watched runs, the cadence is 2 s while one is watched, and once it
    /// ended (tab hidden) the badge cadence is back.
    func testPollChecksWatchedRuns() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db, name: "Notes") }
        let pool = try XCTUnwrap(self.pool)
        runner.on("run") { _ in
            // The daemon queues the run from another process.
            let runID = try pool.write { db in try TestDatabase.insertAutomationRun(db, automationID: id, status: "queued") }
            return Self.json(#"{"run_id":\#(runID),"coalesced":false,"daemon_running":true}"#)
        }
        let runID: Int64 = 1
        let sleeper = SteppedSleep()
        let vm = makeViewModel { await sleeper.sleep($0) }
        let notifier = CountingNotifier()
        let center = QuickRunCenter(dbPool: pool, viewModel: vm, notifier: notifier)
        center.reload()
        let row = try XCTUnwrap(center.rows.first { $0.id == id })
        let outcome = await center.activate(row, origin: .palette)
        XCTAssertEqual(outcome, .started(runID: runID))
        // The daemon finished the run before the poll looked at it: no
        // active run is left, only the watch keeps the cadence fast.
        try await pool.write { db in
            try db.execute(sql: "UPDATE automation_runs SET status = 'succeeded' WHERE id = ?", arguments: [runID])
        }
        vm.refresh()
        XCTAssertNil(vm.items.first?.activeRun)

        vm.start()
        defer { vm.stop() }
        await untilObserved { sleeper.intervals.count == 1 }
        XCTAssertEqual(sleeper.intervals, [.seconds(2)], "a watched run polls fast with the tab hidden")
        XCTAssertEqual(notifier.runIDs, [])

        sleeper.wake()
        await untilObserved { sleeper.intervals.count == 2 }
        XCTAssertEqual(notifier.runIDs, [runID], "the tick checked the watched run")
        XCTAssertFalse(center.hasWatchedRuns)
        XCTAssertEqual(sleeper.intervals.last, .seconds(60), "nothing watched, tab hidden: badge cadence")
    }

    // MARK: - Off-main poll read (#1233: the poll's disk read held the main thread)

    /// The poll's off-main read lands the same list, badges, card and draft
    /// rows as the synchronous `refresh`.
    func testOffMainReadMatchesRefresh() async throws {
        let id = try await pool.write { db -> Int64 in
            try TestDatabase.insertAutomation(db, slug: "mail", name: "Mail triage", approvalHash: "h2",
                                              confirmedHash: "h1")
            let id = try TestDatabase.insertAutomation(db, slug: "digest", name: "Digest")
            let runID = try TestDatabase.insertAutomationRun(db, automationID: id, status: "waiting",
                                                             waitingReason: "approval")
            try TestDatabase.insertAutomationOutput(db, automationID: id, runID: runID)
            try db.execute(sql: """
                INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
                VALUES ('New automation', 'automation_draft', 'd1', 0, 0)
                """)
            let line = #"{"recipe_text":"x","result":null,"error":"boom"}"# + "\n"
            try AutomationDraftCacheQueries.append(db, conversationID: db.lastInsertedRowID, entryJSON: line,
                                                   at: Date())
            return id
        }
        let sync = makeViewModel()
        sync.select(id)
        sync.refresh()
        let offMain = makeViewModel()
        offMain.selectedID = id
        await offMain.refreshOffMain(drafts: true)

        XCTAssertEqual(offMain.items, sync.items)
        XCTAssertEqual(offMain.items.map(\.automation.name), ["Digest", "Mail triage"])
        XCTAssertEqual(offMain.attentionCount, sync.attentionCount)
        XCTAssertEqual(offMain.attentionCount, 2)
        XCTAssertEqual(offMain.inboxOutputCount, 1)
        XCTAssertEqual(offMain.runs[id], sync.runs[id])
        XCTAssertEqual(offMain.runs[id]?.count, 1)
        XCTAssertEqual(offMain.draftRows, sync.draftRows)
        XCTAssertEqual(offMain.draftRows.count, 1)
        XCTAssertNil(offMain.lastError)
    }

    /// Degenerate: an empty database reads as an empty list with no error,
    /// and a hidden tab's tick (`drafts: false`) leaves the draft rows alone.
    func testOffMainReadOfAnEmptyDatabase() async {
        let vm = makeViewModel()
        await vm.refreshOffMain(drafts: false)
        XCTAssertEqual(vm.items, [])
        XCTAssertEqual(vm.attentionCount, 0)
        XCTAssertEqual(vm.inboxOutputCount, 0)
        XCTAssertEqual(vm.draftRows, [])
        XCTAssertNil(vm.lastError)
    }

    /// A failed off-main read says so like `refresh` does, and the next good
    /// read clears it.
    func testOffMainReadErrorIsShownAndCleared() async throws {
        try await pool.write { db in _ = try TestDatabase.insertAutomation(db) }
        try await pool.write { db in try db.execute(sql: "ALTER TABLE automations RENAME TO automations_away") }
        let vm = makeViewModel()
        await vm.refreshOffMain(drafts: false)
        XCTAssertTrue(vm.lastError?.hasPrefix("Could not read automations") ?? false, "\(String(describing: vm.lastError))")
        try await pool.write { db in try db.execute(sql: "ALTER TABLE automations_away RENAME TO automations") }
        await vm.refreshOffMain(drafts: false)
        XCTAssertNil(vm.lastError)
        XCTAssertEqual(vm.items.count, 1)
    }

    /// An off-main read that returns after a newer `refresh` landed is
    /// dropped: its older snapshot never overwrites the newer one.
    func testStaleOffMainReadDoesNotOverwriteANewerRead() async throws {
        try await pool.write { db in _ = try TestDatabase.insertAutomation(db, slug: "old", name: "Old") }
        let vm = makeViewModel()
        let gate = PollReadGate()
        vm.pollReadFinished = { await gate.hold() }
        let stale = Task { await vm.refreshOffMain(drafts: true) }
        await untilObserved { gate.isHolding }

        // The older read has its snapshot; a newer one lands meanwhile.
        try await pool.write { db in _ = try TestDatabase.insertAutomation(db, slug: "new", name: "New") }
        vm.refresh()
        XCTAssertEqual(vm.items.map(\.automation.name), ["New", "Old"])

        gate.release()
        await stale.value
        XCTAssertEqual(vm.items.map(\.automation.name), ["New", "Old"], "the stale read was dropped")
    }

    /// An off-main read that returns after `stop()` applies nothing.
    func testOffMainReadAfterStopIsDropped() async throws {
        try await pool.write { db in _ = try TestDatabase.insertAutomation(db) }
        let vm = makeViewModel()
        let gate = PollReadGate()
        vm.pollReadFinished = { await gate.hold() }
        let read = Task { await vm.refreshOffMain(drafts: true) }
        await untilObserved { gate.isHolding }
        vm.stop()
        gate.release()
        await read.value
        XCTAssertEqual(vm.items, [], "nothing lands after stop()")
    }

    /// A poll read in flight when a draft is discarded holds a snapshot
    /// with its row: it is dropped, so the row does not come back.
    func testAReadInFlightDoesNotBringADiscardedDraftBack() async throws {
        let conversation = try await pool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO chat_conversations (title, context_type, context_id, created_at, updated_at)
                VALUES ('New automation', 'automation_draft', 'd1', 0, 0)
                """)
            let id = db.lastInsertedRowID
            try AutomationDraftCacheQueries.append(
                db, conversationID: id, entryJSON: #"{"recipe_text":"x","result":null,"error":"boom"}"# + "\n", at: Date())
            return id
        }
        let vm = makeViewModel()
        vm.refresh()
        XCTAssertEqual(vm.draftRows.map(\.conversationID), [conversation])

        let gate = PollReadGate()
        vm.pollReadFinished = { await gate.hold() }
        let read = Task { await vm.refreshOffMain(drafts: true) }
        await untilObserved { gate.isHolding }

        await vm.discardDraft(contextID: "d1")
        XCTAssertEqual(vm.draftRows, [])
        gate.release()
        await read.value
        XCTAssertEqual(vm.draftRows, [], "the read that predates the discard was dropped")
        XCTAssertNil(vm.lastError)
    }

    /// The poll loop reads off the main actor, and a loop restarted while
    /// its read is in flight (a run just started) ends there: it never goes
    /// on to check the watched runs in its cancelled task, where the read
    /// would throw its own cancellation and show as a database error.
    func testPollRestartedMidReadReportsNoWatchedRunsError() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db, name: "Notes") }
        let pool = try XCTUnwrap(self.pool)
        runner.on("run") { _ in
            let runID = try pool.write { db in try TestDatabase.insertAutomationRun(db, automationID: id, status: "queued") }
            return Self.json(#"{"run_id":\#(runID),"coalesced":false,"daemon_running":true}"#)
        }
        let sleeper = SteppedSleep()
        let vm = makeViewModel { await sleeper.sleep($0) }
        let center = QuickRunCenter(dbPool: pool, viewModel: vm, notifier: CountingNotifier())
        center.reload()
        let row = try XCTUnwrap(center.rows.first { $0.id == id })
        _ = await center.activate(row, origin: .palette)
        XCTAssertTrue(center.hasWatchedRuns)

        let gate = PollReadGate()
        vm.pollReadFinished = { await gate.hold() }
        vm.start()
        defer {
            vm.stop()
            gate.release()
        }
        await untilObserved { sleeper.intervals.count == 1 }
        sleeper.wake()
        await untilObserved { gate.holdCount == 1 }

        // Another run starts while the tick's read is held: the loop restarts.
        vm.noteRunStarted()
        await untilObserved { sleeper.intervals.count == 2 }
        gate.release()

        // The restarted loop's next read is a whole database read later
        // than the cancelled loop's resume: by then that loop has ended.
        sleeper.wake()
        await untilObserved { gate.holdCount == 2 }
        XCTAssertNil(center.lastError)
        XCTAssertTrue(center.hasWatchedRuns, "the run is still watched")
    }

    /// Hiding the tab restarts the poll without reading, so a read that
    /// finished before it is still applied — the badge does not wait a
    /// hidden-cadence interval for it.
    func testReadFinishedBeforeTheTabIsHiddenIsApplied() async throws {
        let sleeper = SteppedSleep()
        let vm = makeViewModel { await sleeper.sleep($0) }
        let gate = PollReadGate()
        vm.pollReadFinished = { await gate.hold() }
        vm.setTabVisible(true)
        vm.start()
        defer {
            vm.stop()
            gate.release()
        }
        await untilObserved { sleeper.intervals.count == 1 }
        try await pool.write { db in _ = try TestDatabase.insertAutomation(db, name: "Notes") }
        sleeper.wake()
        await untilObserved { gate.holdCount == 1 }
        XCTAssertEqual(vm.items, [], "the read is held before its apply")

        vm.setTabVisible(false)
        await untilObserved { sleeper.intervals.count == 2 }
        gate.release()

        // A read bumps the generation when it STARTS, so the next loop's read
        // must not start before the released one is applied, or it would drop
        // it. Wait for the apply; then the woken loop's read is held at the
        // gate, unapplied, and the list can only be the first read's.
        await untilObserved { !vm.items.isEmpty }
        sleeper.wake()
        await untilObserved { gate.holdCount == 2 }
        XCTAssertEqual(vm.items.map(\.automation.name), ["Notes"])
        XCTAssertNil(vm.lastError)
    }

    /// A read the cancellation itself ended is no result: no error, nothing applied.
    func testOffMainReadCancelledBeforeItRanShowsNoError() async throws {
        try await pool.write { db in _ = try TestDatabase.insertAutomation(db) }
        let vm = makeViewModel()
        let read = Task {
            withUnsafeCurrentTask { $0?.cancel() }
            await vm.refreshOffMain(drafts: true)
        }
        await read.value
        XCTAssertNil(vm.lastError)
        XCTAssertEqual(vm.items, [])
    }
}

/// Holds the poll's read between its return and its apply until the test
/// releases it. Observable, so a test waits with `untilObserved`.
@MainActor
@Observable
private final class PollReadGate {
    private(set) var isHolding = false
    /// How many reads reached the gate so far.
    private(set) var holdCount = 0
    @ObservationIgnored private var continuation: CheckedContinuation<Void, Never>?

    func hold() async {
        await withCheckedContinuation { continuation in
            self.continuation = continuation
            isHolding = true
            holdCount += 1
        }
    }

    func release() {
        isHolding = false
        continuation?.resume()
        continuation = nil
    }
}

// MARK: - Call results (inbox builder B Task 14: the Inbox's artifact ⋯ shares these verbs)

extension AutomationsViewModelTests {
    func testRunNowFromSecondCallerWhileBusyReturnsBusy() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("run") { _ in Self.json(#"{"run_id":9,"coalesced":false,"daemon_running":true}"#) }
        runner.hold("run")
        let vm = makeViewModel()
        let first = Task { await vm.runNow(id) }
        await runner.untilHolding()
        let second = await vm.runNow(id)
        XCTAssertEqual(second, .busy)
        XCTAssertNil(vm.lastError, "busy is not a failure")
        runner.release()
        let firstResult = await first.value
        XCTAssertEqual(firstResult, .done)
        XCTAssertEqual(runner.invocations.count, 1)
    }

    func testDeleteWhileBusyReturnsBusyAndCallsOnce() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.hold("delete")
        let vm = makeViewModel()
        let first = Task { await vm.delete(id, contentHash: "c1") }
        await runner.untilHolding()
        let second = await vm.delete(id, contentHash: "c1")
        XCTAssertEqual(second, .busy)
        runner.release()
        _ = await first.value
        XCTAssertEqual(runner.invocations.filter { $0.count > 1 && $0[1] == "delete" }.count, 1)
    }

    func testDeleteDiscardsTheEditorDraft() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        let vm = makeViewModel()
        var discarded: [Int64] = []
        vm.discardEditorDraft = { discarded.append($0) }
        vm.showEditor(.existing(id))

        runner.on("delete") { _ in throw Self.failure }
        await vm.delete(id, contentHash: "c1")
        XCTAssertEqual(discarded, [], "a failed delete keeps the draft")
        XCTAssertEqual(vm.panel, .editor(.existing(id)))

        runner.on("delete") { _ in Data() }
        await vm.delete(id, contentHash: "c1")
        XCTAssertEqual(discarded, [id])
        XCTAssertEqual(vm.panel, .empty)
    }

    func testCallResultsCarryTheMessage() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("run") { _ in throw Self.failure }
        runner.on("disable") { _ in throw Self.failure }
        runner.on("delete") { _ in throw Self.failure }
        let vm = makeViewModel()
        let run = await vm.runNow(id)
        let disable = await vm.setEnabled(id, false)
        let delete = await vm.delete(id, contentHash: "c1")
        for result in [run, disable, delete] {
            XCTAssertEqual(result, .failed("automation 7 is not runnable: disabled"))
            XCTAssertEqual(result, vm.lastError.map(AutomationCallResult.failed), "the same text as the tab's line")
        }
        runner.on("enable") { _ in Data() }
        let enabled = await vm.setEnabled(id, true)
        XCTAssertEqual(enabled, .done)
    }

    // MARK: - Start form (spec §3.1)

    /// A view model whose runs go through a launcher with `presenter` as its panel.
    private func makeViewModel(presenter: StartFormPresenting) -> AutomationsViewModel {
        let vm = makeViewModel()
        vm.launcher = AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: presenter)
        return vm
    }

    private func setForm(_ id: Int64) throws {
        try pool.write { db in
            try db.execute(sql: "UPDATE automations SET inputs_json = ? WHERE id = ?",
                           arguments: [StartFormSample.inputsJSON, id])
        }
    }

    nonisolated private static let runJSON = #"{"run_id":9,"coalesced":false,"daemon_running":true}"#

    /// Card Run now, the workbench ⚡ menu and the Inbox's Run Now all call
    /// `runNow`: a recipe with a form opens it and sends its values.
    func testRunNowWithInputsGoesThroughLauncher() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db, name: "ACME report") }
        try setForm(id)
        runner.on("run") { _ in Self.json(Self.runJSON) }
        let presenter = RecordingStartFormPresenter()
        presenter.onPresent = { model, submit in
            model.setText("WT", for: "project")
            _ = await submit(model.payload())
        }
        let vm = makeViewModel(presenter: presenter)
        vm.refresh()

        let result = await vm.runNow(id)

        XCTAssertEqual(result, .done)
        XCTAssertEqual(presenter.presented.map(\.subject.name), ["ACME report"])
        XCTAssertNil(presenter.presented.first?.rerunOf, "a new form opens with the defaults")
        XCTAssertEqual(runner.invocations,
                       [["automations", "run", String(id), "--json", "--input", #"{"days":7,"project":"WT"}"#]])
        XCTAssertNil(vm.busy[id])
        XCTAssertNil(vm.lastError)
    }

    /// Cancel queues nothing and is not an error.
    func testRunNowFormCancelledIsNotAFailure() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        try setForm(id)
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)

        let result = await vm.runNow(id)

        XCTAssertEqual(result, .done)
        XCTAssertEqual(presenter.presented.count, 1)
        XCTAssertEqual(runner.invocations, [])
        XCTAssertNil(vm.lastError)
        XCTAssertNil(vm.busy[id])
    }

    /// Rerun opens the form prefilled from that run's values and sends both flags (D8).
    func testRerunPrefillsFromRun() async throws {
        let (id, runID) = try await pool.write { db in
            let id = try TestDatabase.insertAutomation(db)
            let runID = try TestDatabase.insertAutomationRun(db, automationID: id, status: "failed")
            try db.execute(sql: #"UPDATE automation_runs SET input_json = '{"days":30,"project":"OPS"}' WHERE id = ?"#,
                           arguments: [runID])
            return (id, runID)
        }
        try setForm(id)
        runner.on("run") { _ in Self.json(Self.runJSON) }
        let presenter = RecordingStartFormPresenter.submittingAsIs()
        let vm = makeViewModel(presenter: presenter)

        await vm.rerun(id, runID: runID)

        let model = try XCTUnwrap(presenter.presented.first)
        XCTAssertEqual(model.rerunOf, runID, "the panel says Rerun: values from run #\(runID)")
        XCTAssertEqual(model.values, ["days": .number(30), "project": .string("OPS")])
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--rerun-of", String(runID), "--json",
                                             "--input", #"{"days":30,"project":"OPS"}"#]])
        XCTAssertNil(vm.lastError)
    }

    func testDryRunWithInputsShowsForm() async throws {
        let id = try seedDryRun()
        try setForm(id)
        answerDryRun()
        let presenter = RecordingStartFormPresenter()
        presenter.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            _ = await submit(model.payload())
        }
        let vm = makeViewModel(presenter: presenter)

        await vm.dryRun(id)

        XCTAssertEqual(presenter.presented.count, 1)
        XCTAssertEqual(runner.invocations,
                       [["automations", "dry-run", String(id), "--json", "--input", #"{"days":7,"project":"OPS"}"#]])
        XCTAssertEqual(vm.dryRuns[id], .done(runID: 12, lines: Self.dryRunLines, tokens: 120, status: "succeeded"))
        XCTAssertNil(vm.busy[id])

        // Cancel leaves the card's last dry run as it was.
        presenter.onPresent = { _, _ in }
        await vm.dryRun(id)
        XCTAssertEqual(runner.invocations.count, 1)
        XCTAssertEqual(vm.dryRuns[id], .done(runID: 12, lines: Self.dryRunLines, tokens: 120, status: "succeeded"))
        XCTAssertNil(vm.busy[id])
    }

    /// A recipe without a form: no panel, today's args (the existing args tests stay as they are).
    func testRunNowWithoutInputsUnchanged() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        runner.on("run") { _ in Self.json(Self.runJSON) }
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)

        await vm.runNow(id)
        await vm.rerun(id, runID: 4)

        XCTAssertEqual(presenter.presented.count, 0)
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id), "--json"],
                                            ["automations", "run", String(id), "--rerun-of", "4", "--json"]])
    }

    /// D15: a second run while a form is up brings that form forward, even
    /// for the same automation (whose call is busy meanwhile).
    func testRunNowWhileFormIsOpenBringsItForward() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        try setForm(id)
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)
        presenter.onPresent = { model, _ in
            let second = await vm.runNow(id)
            XCTAssertEqual(second, .done)
            XCTAssertEqual(model.notice, StartFormModel.finishFirstNotice)
        }

        await vm.runNow(id)

        XCTAssertEqual(presenter.broughtForward, 1)
        XCTAssertEqual(presenter.presented.count, 1)
        XCTAssertEqual(runner.invocations, [])
    }

    /// The open-form gate is decided before any read: with the automations
    /// table out of reach, Run now, Rerun and Dry run still only bring the
    /// form forward (a read first would fail, or race the form closing).
    func testOpenFormGateReadsNothing() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        try setForm(id)
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)
        var second: AutomationCallResult?
        presenter.onPresent = { [pool] _, _ in
            try? await pool?.write { db in try db.execute(sql: "ALTER TABLE automations RENAME TO automations_away") }
            second = await vm.runNow(id + 1)
            await vm.rerun(id + 1, runID: 3)
            await vm.dryRun(id + 1)
            try? await pool?.write { db in try db.execute(sql: "ALTER TABLE automations_away RENAME TO automations") }
        }

        await vm.runNow(id)

        XCTAssertEqual(second, .done)
        XCTAssertEqual(presenter.broughtForward, 3)
        XCTAssertNil(vm.lastError)
        XCTAssertNil(vm.dryRuns[id + 1])
        XCTAssertEqual(runner.invocations, [])
    }

    /// F2: while only the form is up the card is not busy and its dry run
    /// is not running — its other actions stay on; Run marks both until the
    /// dry run's steps were read.
    func testCardBusyOnlyOnceRunIsPressed() async throws {
        let id = try seedDryRun()
        try setForm(id)
        answerDryRun()
        runner.on("disable") { _ in Data() }
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)
        var busyWhileUp: AutomationsViewModel.Operation?
        var dryWhileUp: AutomationsViewModel.DryRunState?
        var toggleWhileUp: AutomationCallResult?
        var busyAfterRun: AutomationsViewModel.Operation?
        var dryAfterRun: AutomationsViewModel.DryRunState?
        let scripted = try XCTUnwrap(self.runner)
        var busyAfterAnswer: AutomationsViewModel.Operation?
        presenter.onPresent = { model, submit in
            busyWhileUp = vm.busy[id]
            dryWhileUp = vm.dryRuns[id]
            toggleWhileUp = await vm.setEnabled(id, false)
            model.setText("WT", for: "project")
            scripted.hold("dry-run")
            let attempt = Task { await submit(model.payload()) }
            await scripted.untilHolding()
            busyAfterRun = vm.busy[id]
            dryAfterRun = vm.dryRuns[id]
            scripted.release()
            _ = await attempt.value
            busyAfterAnswer = vm.busy[id]
        }

        await vm.dryRun(id)

        XCTAssertNil(busyWhileUp)
        XCTAssertNil(dryWhileUp, "no running dry run behind the form")
        XCTAssertNotEqual(toggleWhileUp, .busy, "other actions stay on")
        XCTAssertEqual(busyAfterRun, .dryRunning, "busy while the CLI call is on its way")
        XCTAssertEqual(dryAfterRun, .running)
        XCTAssertEqual(busyAfterAnswer, .dryRunning, "still busy while the dry run's steps load")
        XCTAssertNil(vm.busy[id], "free once the steps were read")
    }

    /// A dry run refused by the CLI and then closed (`.cancelled`) leaves
    /// the card's dry run as it was, never stuck "running".
    func testDryRunClosedAfterARefusalLeavesTheCardAsItWas() async throws {
        let id = try seedDryRun()
        try setForm(id)
        runner.on("dry-run") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "the start form changed; run it again")
        }
        let presenter = RecordingStartFormPresenter()
        var refusal: String?
        presenter.onPresent = { model, submit in
            model.setText("WT", for: "project")
            refusal = await submit(model.payload())
        }
        let vm = makeViewModel(presenter: presenter)

        await vm.dryRun(id)

        XCTAssertNotNil(refusal, "the refusal stayed in the form")
        XCTAssertNil(vm.dryRuns[id], "closed after the refusal: the card as it was")
        XCTAssertNil(vm.busy[id])
    }

    /// Run while another change to the same automation is on its way sends
    /// nothing: the form stays up and says to wait, so the owner can retry.
    func testRunWhileAnotherChangeIsBusyWaitsInTheForm() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        try setForm(id)
        runner.on("run") { _ in Self.json(Self.runJSON) }
        runner.on("disable") { _ in Data() }
        let scripted = try XCTUnwrap(self.runner)
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)
        var answer: String?
        var submitting = true
        presenter.onPresent = { model, submit in
            scripted.hold("disable")
            let toggle = Task { await vm.setEnabled(id, false) }
            await scripted.untilHolding()
            model.setText("WT", for: "project")
            answer = await submit(model.payload())
            submitting = model.isSubmitting
            scripted.release()
            _ = await toggle.value
        }

        await vm.runNow(id)

        XCTAssertTrue(answer?.hasPrefix("Wait for") ?? false, "got \(String(describing: answer))")
        XCTAssertFalse(submitting, "Run works again")
        XCTAssertFalse(scripted.invocations.contains { $0[1] == "run" })
    }

    /// A second dry run pressed while the first's steps still load (its CLI
    /// call answered, its form gone) neither opens a form nor touches the
    /// card: the dry run is on its way until its steps were read, and the
    /// card ends on the first's result, never back on "Dry run…" or empty.
    func testDryRunPressedWhileStepsLoadLeavesTheFirstResult() async throws {
        let id = try seedDryRun()
        try setForm(id)
        answerDryRun()
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)
        let stepsRead = ReadGate()
        vm.beforeRead = { if $0 == .steps { await stepsRead.holdFirst() } }
        presenter.onPresent = { model, submit in
            guard presenter.presented.count == 1 else { return } // a second form: closed without Run
            model.setText("WT", for: "project")
            _ = await submit(model.payload())
        }
        let first = Task { await vm.dryRun(id) }
        guard await stepsRead.untilHeld(unless: first) else {
            return XCTFail("the first dry run should reach its steps read")
        }

        await vm.dryRun(id) // pressed while the steps load
        stepsRead.release()
        await first.value

        XCTAssertEqual(presenter.presented.count, 1, "no second form while the first dry run is on its way")
        XCTAssertEqual(vm.dryRuns[id], .done(runID: 12, lines: Self.dryRunLines, tokens: 120, status: "succeeded"))
        XCTAssertNil(vm.busy[id])
    }

    /// Two card presses (Dry run, then Run now) while the first one still
    /// reads its automation: the second finds the card taken and sends
    /// nothing — one CLI call each, never two (a dry run spends tokens).
    func testSecondCardPressDuringTheReadSendsNothing() async throws {
        let id = try seedDryRun()
        answerDryRun()
        runner.on("run") { _ in Self.json(#"{"run_id":9,"coalesced":false,"daemon_running":true}"#) }
        for verb in ["dry-run", "run"] {
            let vm = makeViewModel()
            let read = ReadGate()
            vm.beforeRead = { if $0 == .automation { await read.holdFirst() } }
            let press: @MainActor () async -> Void = {
                if verb == "dry-run" { await vm.dryRun(id) } else { await vm.runNow(id) }
            }
            let first = Task { await press() }
            guard await read.untilHeld(unless: first) else {
                return XCTFail("the first \(verb) should reach its read")
            }

            await press()
            read.release()
            await first.value

            XCTAssertEqual(runner.invocations.filter { $0.count > 1 && $0[1] == verb }.count, 1, verb)
            XCTAssertNil(vm.busy[id], verb)
        }
    }

    /// The card holds the automation only while one Run's CLI call is on its
    /// way: after a refusal the card is free, and the retry runs.
    func testRefusedFormRunFreesTheCardForTheRetry() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        try setForm(id)
        let scripted = try XCTUnwrap(self.runner)
        scripted.on("run") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "the start form changed") }
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)
        var busyAfterRefusal: AutomationsViewModel.Operation?
        var retry: String? = "not sent"
        presenter.onPresent = { model, submit in
            model.setText("WT", for: "project")
            _ = await submit(model.payload())
            busyAfterRefusal = vm.busy[id]
            scripted.on("run") { _ in Self.json(Self.runJSON) }
            retry = await submit(model.payload())
        }

        let result = await vm.runNow(id)

        XCTAssertNil(busyAfterRefusal, "a refused attempt frees the card")
        XCTAssertNil(retry)
        XCTAssertEqual(result, .done)
        XCTAssertNil(vm.busy[id])
    }

    /// D15 for a built-in (the card's and the Inbox's Run Now both use
    /// `builtinCard`): while a form is up it comes forward, nothing queued.
    func testBuiltinRunNowWhileFormIsUpBringsItForward() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db) }
        try setForm(id)
        let builtin = Automation(
            id: id + 1, slug: "morning-brief", path: "builtin:morning-brief", name: "Morning brief",
            triggerKind: "sync", triggerSpecJSON: #"{"sync":"morning_brief"}"#, recipeText: "",
            approvalHash: "h", confirmedHash: "h", enabled: true, origin: .builtin, builtinID: "morning-brief")
        runner.on("run") { _ in Self.json(Self.runJSON) }
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)
        var second: AutomationCallResult?
        presenter.onPresent = { _, _ in second = await vm.builtinCard(builtin).runNow() }

        await vm.runNow(id)

        XCTAssertEqual(second, .done)
        XCTAssertEqual(presenter.broughtForward, 1)
        XCTAssertEqual(runner.invocations, [], "the built-in queued nothing")
        XCTAssertFalse(vm.builtinCard(builtin).runQueued)

        await vm.builtinCard(builtin).runNow()
        XCTAssertEqual(runner.invocations, [["automations", "run", String(id + 1), "--json"]],
                       "with no form up it runs directly, as before")
    }

    /// The form's title is the slug when the automation has no name, as the
    /// palette lists it.
    func testFormSubjectNameFallsBackToSlug() async throws {
        let id = try await pool.write { db in try TestDatabase.insertAutomation(db, slug: "acme-report", name: "") }
        try setForm(id)
        let presenter = RecordingStartFormPresenter()
        let vm = makeViewModel(presenter: presenter)

        await vm.runNow(id)

        XCTAssertEqual(presenter.presented.map(\.subject.name), ["acme-report"])
    }
}

import GRDB
import Observation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// A CLI double answering by subcommand (`args[1]`), recording each call and
/// the recipe text it was sent on stdin, optionally held at a gate.
private final class EditorRunner: CLIRunnerProtocol, @unchecked Sendable {
    typealias Handler = @Sendable ([String]) throws -> Data

    private let lock = NSLock()
    private var handlers: [String: Handler] = [:]
    private var recorded: [[String]] = []
    private var files: [String: String] = [:]
    private var heldSubcommand: String?
    private var gate: CheckedContinuation<Void, Never>?
    private var gateOpened = false
    /// A subcommand that waits until its task is cancelled, then throws.
    private var cancelHeldSubcommand: String?
    private var cancelWaiter: CheckedContinuation<Void, Never>?
    private var cancelSeen = false
    private let signal = StateSignal()

    var invocations: [[String]] { lock.withLock { recorded } }
    /// Subcommand → the recipe text it was sent on stdin.
    var fileTexts: [String: String] { lock.withLock { files } }
    var isHolding: Bool { lock.withLock { gate != nil } }

    /// Returns once `condition` holds over this runner's state — its own
    /// signal (every change below calls `signal.changed()`), no clock.
    func until(_ condition: @escaping @Sendable (EditorRunner) -> Bool) async {
        await signal.until { [self] in condition(self) }
    }

    func on(_ subcommand: String, _ handler: @escaping Handler) {
        lock.withLock { handlers[subcommand] = handler }
    }

    func hold(_ subcommand: String) {
        lock.withLock { heldSubcommand = subcommand }
    }

    /// `subcommand` waits until its task is cancelled (the CLI terminated).
    func holdUntilCancelled(_ subcommand: String) {
        lock.withLock { cancelHeldSubcommand = subcommand }
    }

    /// Whether a `holdUntilCancelled` call saw its task cancelled.
    var sawCancel: Bool { lock.withLock { cancelSeen } }
    var isWaitingForCancel: Bool { lock.withLock { cancelWaiter != nil } }

    private func waitForCancel() async throws {
        await withTaskCancellationHandler {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                let resumeNow = lock.withLock {
                    if cancelSeen { return true }
                    cancelWaiter = continuation
                    return false
                }
                signal.changed()
                if resumeNow { continuation.resume() }
            }
        } onCancel: {
            let waiting: CheckedContinuation<Void, Never>? = lock.withLock {
                cancelSeen = true
                defer { cancelWaiter = nil }
                return cancelWaiter
            }
            signal.changed()
            waiting?.resume()
        }
        throw CancellationError()
    }

    func release() {
        let waiting: CheckedContinuation<Void, Never>? = lock.withLock {
            gateOpened = true
            defer { gate = nil }
            return gate
        }
        signal.changed()
        waiting?.resume()
    }

    func run(args: [String]) async throws -> Data {
        try await run(args: args, text: nil)
    }

    /// validate and save send the recipe on stdin (`validate -`, `--file -`).
    func run(args: [String], stdin: Data) async throws -> Data {
        try await run(args: args, text: String(bytes: stdin, encoding: .utf8))
    }

    private func run(args: [String], text: String?) async throws -> Data {
        let sub = args.count > 1 ? args[1] : ""
        let (handler, held, cancelHeld) = lock.withLock {
            recorded.append(args)
            if let text { files[sub] = text }
            return (handlers[sub], heldSubcommand == sub, cancelHeldSubcommand == sub)
        }
        signal.changed()
        if cancelHeld { try await waitForCancel() }
        if held {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                let resumeNow = lock.withLock {
                    if gateOpened { return true }
                    gate = continuation
                    return false
                }
                signal.changed()
                if resumeNow { continuation.resume() }
            }
        }
        return try handler?(args) ?? Data()
    }
}

/// The debounce's wait: suspends until the test fires it (or tears down).
/// Observable, so a test waits for a call with `untilObserved`.
@MainActor
@Observable
private final class TestSleeper {
    @ObservationIgnored private var waiting: [CheckedContinuation<Void, Never>] = []
    private(set) var calls = 0

    func sleep(_: Duration) async {
        calls += 1
        await withCheckedContinuation { waiting.append($0) }
    }

    func fire() {
        let all = waiting
        waiting = []
        all.forEach { $0.resume() }
    }
}

@MainActor
final class AutomationEditorCenterTests: XCTestCase {
    private typealias Fixtures = AutomationEditFixtures

    private var runner: EditorRunner!
    /// The system temp folder's recipe-draft entries when the test began.
    private var tempBefore: Set<String> = []
    private var grants: [AutomationToolGrant] = []
    private var refreshed: [Int64] = []
    private var sleeper: TestSleeper!

    override func setUp() async throws {
        try await super.setUp()
        sleeper = TestSleeper()
        runner = EditorRunner()
        tempBefore = try recipeTempEntries()
        grants = []
        refreshed = []
        runner.on("show") { _ in try Fixtures.showJSON() }
    }

    override func tearDown() async throws {
        runner.release()
        sleeper.fire()
        try await super.tearDown()
    }

    private func makeCenter(
        draftCache: (any DatabaseWriter)? = nil,
        presenter: StartFormPresenting? = nil,
        launcher: AutomationRunLauncher? = nil
    ) -> AutomationEditorCenter {
        let sleeper: TestSleeper = sleeper
        let sleep: (Duration) async -> Void = { await sleeper.sleep($0) }
        let cli = AutomationsCLI(runner: runner)
        return AutomationEditorCenter(
            cli: cli,
            grants: { [weak self] _ in self?.grants ?? [] },
            refresh: { [weak self] id in self?.refreshed.append(id) },
            draftCache: draftCache,
            sleep: sleep,
            launcher: launcher ?? AutomationRunLauncher(cli: cli, presenter: presenter)
        )
    }

    private var subcommands: [String] { runner.invocations.map { $0[1] } }

    /// The plan `check` put up, or a failure.
    private func checkedPlan(
        _ center: AutomationEditorCenter,
        _ key: Int64,
        file: StaticString = #filePath,
        line: UInt = #line
    ) async throws -> AutomationSavePlan {
        await center.check(key)
        guard case let .review(plan) = center.saving[key] else {
            XCTFail("expected a checked plan, got \(String(describing: center.saving[key]))", file: file, line: line)
            throw CancellationError()
        }
        return plan
    }

    nonisolated private static func saveJSON(approval: String) -> Data {
        Data(#"{"automation_id":7,"path":"/acme/automations/digest.md","approval_hash":"\#(approval)","confirmed":true}"#.utf8)
    }

    /// The `watchtower-automation-*` entries the editor wrote to the system
    /// temp folder before #604 S7, whatever else is there.
    private func recipeTempEntries() throws -> Set<String> {
        Set(try FileManager.default.contentsOfDirectory(atPath: FileManager.default.temporaryDirectory.path)
            .filter { $0.hasPrefix("watchtower-automation-") })
    }

    /// Entries this test added: none, since the recipe goes on stdin.
    private func tempEntries() throws -> [String] {
        try recipeTempEntries().subtracting(tempBefore).sorted()
    }

    // MARK: - Save

    /// Review Focus 1: the save confirms exactly the hash `validate` returned
    /// for the bytes it then writes, and names the loaded file's content hash.
    func testSaveConfirmsTheValidatedHashOnly() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hv") }
        runner.on("save") { _ in Self.saveJSON(approval: "hv") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let form = try XCTUnwrap(center.drafts[7])
        form.fields.trigger = .schedule("0 16 * * 1-5")
        let text = form.renderedText()

        await center.check(7)
        guard case let .review(plan) = center.saving[7] else {
            return XCTFail("a changed hash is shown for review, got \(String(describing: center.saving[7]))")
        }
        XCTAssertFalse(runner.invocations.contains { $0[1] == "save" }, "nothing is written before the owner's press")
        await center.commit(7, plan: plan, turnOn: false)

        let save = try XCTUnwrap(runner.invocations.first { $0[1] == "save" })
        let confirmFlag = try XCTUnwrap(save.firstIndex(of: "--confirm-hash"))
        XCTAssertEqual(Array(save[confirmFlag...].prefix(4)), ["--confirm-hash", "hv", "--expect-content-hash", "c1"])
        let pathFlag = try XCTUnwrap(save.firstIndex(of: "--path"))
        XCTAssertEqual(save[pathFlag + 1], "/acme/automations/digest.md")
        XCTAssertEqual(runner.invocations.first { $0[1] == "validate" }?.suffix(3), ["--against", "7", "--json"])
        XCTAssertEqual(runner.fileTexts["validate"], text)
        XCTAssertEqual(runner.fileTexts["save"], text, "the saved bytes are the validated bytes")
        XCTAssertEqual(center.saving[7], .done)
        XCTAssertNil(center.drafts[7])
        XCTAssertEqual(refreshed, [7])
        XCTAssertEqual(try tempEntries(), [])
        XCTAssertEqual(center.savedIDs[7], 7)
    }

    /// A built-in's Save (C2): its on/off is its feature keys, so the save
    /// never runs `enable`/`disable`, whichever way the press asked.
    func testBuiltinSaveNeverTogglesEnabled() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hv") }
        runner.on("save") { _ in Self.saveJSON(approval: "hv") }
        let center = makeCenter()
        for turnOn in [false, true] {
            await center.beginEdit(7, chatNewestText: nil)
            let form = try XCTUnwrap(center.drafts[7])
            form.fields.trigger = .schedule(turnOn ? "0 16 * * 1-5" : "0 17 * * 1-5")
            let plan = try await checkedPlan(center, 7)
            await center.commit(7, plan: plan, turnOn: turnOn, setsEnabled: false)
            XCTAssertEqual(center.saving[7], .done, "turnOn \(turnOn)")
            center.discard(7)
        }
        XCTAssertEqual(subcommands.filter { $0 == "save" }.count, 2)
        XCTAssertFalse(subcommands.contains("enable") || subcommands.contains("disable"), "\(subcommands)")
    }

    /// A new personal draft: validated with no `--against`, saved at a slug
    /// made from its name into the automations directory, only where no file
    /// exists yet, confirmed by the owner's press.
    func testNewRecipeSavesAtItsSlugWithAnEmptyExpectedHash() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hn", name: "Morning Mail digest!") }
        runner.on("save") { _ in Self.saveJSON(approval: "hn") }
        let center = makeCenter()
        let key = AutomationEditorCenter.newDraftKey(conversationID: 5)
        center.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations", startText: nil)
        let form = try XCTUnwrap(center.drafts[key])
        XCTAssertTrue(AutomationEditorCenter.isNewDraft(key))
        form.fields.name = "Morning Mail digest!"

        let plan = try await checkedPlan(center, key)
        await center.commit(key, plan: plan, turnOn: false)

        XCTAssertEqual(runner.invocations.first { $0[1] == "validate" }?.suffix(1), ["--json"])
        XCTAssertFalse(runner.invocations.first { $0[1] == "validate" }?.contains("--against") ?? true)
        XCTAssertFalse(runner.invocations.first { $0[1] == "validate" }?.contains("--workbench") ?? true)
        let save = try XCTUnwrap(runner.invocations.first { $0[1] == "save" })
        let pathFlag = try XCTUnwrap(save.firstIndex(of: "--path"))
        XCTAssertEqual(save[pathFlag + 1], "/acme/automations/morning-mail-digest.md")
        let hashFlag = try XCTUnwrap(save.firstIndex(of: "--expect-content-hash"))
        XCTAssertEqual(save[hashFlag + 1], "")
        let confirmFlag = try XCTUnwrap(save.firstIndex(of: "--confirm-hash"))
        XCTAssertEqual(save[confirmFlag + 1], "hn")
        XCTAssertEqual(center.saving[key], .done)
        XCTAssertEqual(refreshed, [7])
        XCTAssertFalse(runner.invocations.contains { $0[1] == "show" }, "a new recipe has nothing to load")
        XCTAssertFalse(runner.invocations.contains { $0[1] == "enable" }, "saved turned off")
    }

    func testNewRecipeNameClashSaysSo() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hn") }
        runner.on("save") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "the recipe changed on disk since you opened it")
        }
        let center = makeCenter()
        let key = AutomationEditorCenter.newDraftKey(conversationID: 5)
        center.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations", startText: nil)
        center.drafts[key]?.fields.name = "Digest"
        let plan = try await checkedPlan(center, key)
        await center.commit(key, plan: plan, turnOn: true)
        XCTAssertEqual(center.saving[key], .failed("A recipe named digest.md already exists — pick another name."))
        XCTAssertFalse(runner.invocations.contains { $0[1] == "enable" })
    }

    func testSlugForName() {
        XCTAssertEqual(AutomationEditorCenter.slug(forName: "Morning Mail digest!"), "morning-mail-digest")
        XCTAssertEqual(AutomationEditorCenter.slug(forName: "  --Q4 plan--  "), "q4-plan")
        XCTAssertEqual(AutomationEditorCenter.slug(forName: "Почта"), "automation")
        XCTAssertEqual(AutomationEditorCenter.slug(forName: String(repeating: "a", count: 80)).count, 64)
    }

    func testNameOnlyEditSavesOnPress() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("save") { _ in Self.saveJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Weekly digest"
        let plan = try await checkedPlan(center, 7)
        XCTAssertEqual(subcommands, ["show", "validate"], "nothing is saved before the press")
        await center.commit(7, plan: plan, turnOn: true)
        XCTAssertEqual(center.saving[7], .done)
        XCTAssertEqual(subcommands, ["show", "validate", "save", "enable"], "a turned-on save always enables")
    }

    /// Review Focus 4: no `auto … on` unless the owner checked a box, then one
    /// per checked box with the NEW hash.
    func testNoAutoOnWithoutACheckedBox() async throws {
        grants = [Fixtures.grant("create_jira_issue", hash: "h1"), Fixtures.grant("add_comment", hash: "h1")]
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h2") }
        runner.on("save") { _ in Self.saveJSON(approval: "h2") }
        let center = makeCenter()

        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.budgetTokens = 120_000
        await center.check(7)
        guard case let .review(plan) = center.saving[7] else { return XCTFail("no plan") }
        XCTAssertEqual(plan.pausedGrants, ["add_comment", "create_jira_issue"])
        await center.commit(7, plan: plan, turnOn: false)
        XCTAssertFalse(runner.invocations.contains { $0[1] == "auto" })

        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.budgetTokens = 120_000
        await center.check(7)
        guard case var .review(second) = center.saving[7] else { return XCTFail("no plan") }
        second.keepAuto = ["create_jira_issue"]
        await center.commit(7, plan: second, turnOn: false)
        XCTAssertEqual(runner.invocations.filter { $0[1] == "auto" },
                       [["automations", "auto", "7", "create_jira_issue", "on", "--hash", "h2", "--json"]])
    }

    /// Review Focus 7: the save finishes in the center after the form is gone.
    func testSaveSurvivesNavigation() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("save") { _ in Self.saveJSON(approval: "h1") }
        runner.hold("save")
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Weekly digest"
        let plan = try await checkedPlan(center, 7)

        let task = Task { await center.commit(7, plan: plan, turnOn: true) }
        await runner.until { $0.isHolding }
        XCTAssertEqual(center.saving[7], .saving)
        // The form view is gone: nothing holds the draft but the center.
        // Closing it (Discard on the way out) and reopening it mid-flight
        // drop neither the draft nor the save state.
        center.discard(7)
        XCTAssertNotNil(center.drafts[7], "a save in flight keeps its draft")
        XCTAssertEqual(center.saving[7], .saving)
        await center.beginEdit(7, chatNewestText: nil)
        XCTAssertEqual(center.saving[7], .saving, "reopening the form does not disturb a save in flight")
        runner.release()
        await task.value
        XCTAssertEqual(center.saving[7], .done)
        XCTAssertEqual(refreshed, [7])
    }

    /// Review Focus 1: the page's debounced last keystroke is pulled in before
    /// validate, so the validated and saved bytes are the ones on screen.
    func testSaveFlushesThePendingMonacoEdit() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("save") { _ in Self.saveJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let form = try XCTUnwrap(center.drafts[7])
        form.fields.name = "Weekly digest"
        let typed = form.renderedText().replacingOccurrences(of: "const a = 1;", with: "const a = 2;")
        form.buffer.flushPending = { [weak form] in
            guard let form else { return }
            form.buffer.pageSent(text: typed, base: form.buffer.revision)
        }
        let plan = try await checkedPlan(center, 7)
        await center.commit(7, plan: plan, turnOn: true)
        XCTAssertEqual(runner.fileTexts["validate"], typed)
        XCTAssertEqual(runner.fileTexts["save"], typed)
        XCTAssertEqual(center.saving[7], .done)
    }

    /// A save whose kept auto grant failed drops the draft but shows the
    /// failure (never an endless spinner) until the form is closed.
    func testAutoKeepFailureIsShownAfterTheDraftIsGone() async throws {
        grants = [Fixtures.grant("create_jira_issue", hash: "h1")]
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h2") }
        runner.on("save") { _ in Self.saveJSON(approval: "h2") }
        runner.on("auto") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: not admitted\n") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.budgetTokens = 120_000
        var plan = try await checkedPlan(center, 7)
        plan.keepAuto = ["create_jira_issue"]
        await center.commit(7, plan: plan, turnOn: true)

        XCTAssertNil(center.drafts[7], "the recipe was saved")
        XCTAssertEqual(center.saving[7],
                       .failed("Saved, but auto could not be kept for create_jira_issue: Error: not admitted"),
                       "the panel shows the outcome")
        XCTAssertEqual(center.savedIDs[7], 7)
        center.discard(7)
        XCTAssertNil(center.saving[7], "closed")
    }

    /// The recipe goes on stdin (#604 S7): a failed validate or save leaves
    /// no temp entry behind, because none is ever written.
    func testRecipeTravelsOnStdinAndFailuresLeaveNoTempEntry() async throws {
        runner.on("validate") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: boom\n") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        await center.check(7)
        XCTAssertEqual(center.saving[7], .failed("Error: boom"))
        XCTAssertNotNil(runner.fileTexts["validate"], "validate got the recipe on stdin")
        XCTAssertTrue(runner.invocations.contains { $0.starts(with: ["automations", "validate", "-"]) })
        XCTAssertEqual(try tempEntries(), [])

        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("save") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: disk full\n") }
        let plan = try await checkedPlan(center, 7)
        await center.commit(7, plan: plan, turnOn: true)
        XCTAssertEqual(center.saving[7], .failed("Error: disk full"))
        XCTAssertNotNil(runner.fileTexts["save"], "save got the recipe on stdin")
        XCTAssertTrue(runner.invocations.contains { $0.contains("--file") && $0.contains("-") && $0[1] == "save" })
        XCTAssertEqual(try tempEntries(), [])
    }

    func testInvalidRecipeIsNotSaved() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "", ok: false, errors: ["line 3: bad cron"]) }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        await center.check(7)
        XCTAssertEqual(center.saving[7], .failed("The recipe has errors:\nline 3: bad cron"))
        XCTAssertFalse(center.canSave(7))
        XCTAssertFalse(runner.invocations.contains { $0[1] == "save" })
    }

    func testCheckKeepsItsResultForTheColumn() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "", ok: false, errors: ["line 3: bad cron"]) }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        await center.check(7)
        // The column shows the errors of these bytes, not "Checking…".
        XCTAssertEqual(center.lastChecked[7]?.ok, false)
        XCTAssertEqual(center.lastChecked[7]?.errors, ["line 3: bad cron"])
        center.discard(7)
        XCTAssertNil(center.lastChecked[7])
    }

    func testChangedOnDiskSurfacesMessage() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("save") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: not saved: the recipe changed on disk since you "
                + "opened it (/acme/automations/digest.md) — reload it and review again\n")
        }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Weekly digest"
        let plan = try await checkedPlan(center, 7)
        await center.commit(7, plan: plan, turnOn: true)
        guard case let .failed(message) = center.saving[7] else { return XCTFail("not failed") }
        XCTAssertTrue(message.hasPrefix("The recipe changed on disk since you opened it"), message)
        XCTAssertTrue(center.drafts[7]?.renderedText().contains("Weekly digest") ?? false, "the draft is kept")
    }

    /// J7: after "changed on disk", Reload brings in the file as it is now
    /// and keeps the owner's text aside — a retry is no longer refused forever.
    func testReloadAfterChangedOnDiskKeepsTheOwnersTextAside() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("save") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: not saved: the recipe changed on disk since you "
                + "opened it (/acme/automations/digest.md) — reload it and review again\n")
        }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Weekly digest"
        let plan = try await checkedPlan(center, 7)
        await center.commit(7, plan: plan, turnOn: true)
        XCTAssertEqual(center.saving[7], .failed(AutomationEditorCenter.changedOnDisk))
        let typed = try XCTUnwrap(center.drafts[7]?.renderedText())

        runner.on("show") { _ in try Fixtures.showJSON(contentHash: "c9") }
        await center.reloadFromDisk(7)
        XCTAssertNil(center.saving[7])
        XCTAssertEqual(center.keptAside[7], typed, "the owner's text is kept aside")
        XCTAssertEqual(center.drafts[7]?.buffer.baseContentHash, "c9", "the file as it is now")
        XCTAssertFalse(center.drafts[7]?.buffer.isDirty ?? true)

        center.discard(7)
        XCTAssertNil(center.keptAside[7])
    }

    /// J10: `save --confirm-hash` refuses when the saved bytes no longer hash
    /// to the validated hash; the form shows it and keeps the draft.
    func testSaveHashMismatchIsRefusedAndKeepsTheDraft() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("save") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: not saved: the recipe's approval hash is h9, not "
                + "h1 — review it again: approval hash does not match\n")
        }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Weekly digest"
        let plan = try await checkedPlan(center, 7)
        await center.commit(7, plan: plan, turnOn: true)
        guard case let .failed(message) = center.saving[7] else {
            return XCTFail("got \(String(describing: center.saving[7]))")
        }
        XCTAssertTrue(message.contains("approval hash does not match"), message)
        XCTAssertNotNil(center.drafts[7], "the draft is kept")
        XCTAssertFalse(runner.invocations.contains { $0[1] == "confirm" || $0[1] == "auto" })
    }

    /// J10, made stronger: text typed after the check is never saved under
    /// the hash validated for the earlier text — the press checks it again
    /// and saves nothing.
    func testTextTypedWhileTheSheetIsUpIsNotSavedUnderTheValidatedHash() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hv") }
        runner.on("save") { _ in Self.saveJSON(approval: "hv") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let form = try XCTUnwrap(center.drafts[7])
        form.fields.trigger = .schedule("0 16 * * 1-5")
        let validated = form.renderedText()
        let plan = try await checkedPlan(center, 7)

        form.fields.name = "Typed after the check"
        XCTAssertNotEqual(form.renderedText(), validated)
        XCTAssertFalse(center.canSave(7))
        await center.commit(7, plan: plan, turnOn: false)

        XCTAssertFalse(runner.invocations.contains { $0[1] == "save" }, "the old bytes' hash never saves the new text")
        XCTAssertEqual(runner.fileTexts["validate"], form.renderedText(), "the new text is checked again")
        switch center.saving[7] {
        case .validating: break
        case let .review(again): XCTAssertEqual(again.validated.approvalHash, "hv")
        default: XCTFail("expected a re-check, got \(String(describing: center.saving[7]))")
        }
        XCTAssertNotNil(center.drafts[7], "the draft is kept")
    }

    func testBeginEditKeepsAnUnsavedDraft() async throws {
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Unsaved"
        runner.on("show") { _ in try Fixtures.showJSON(contentHash: "c9") }
        await center.beginEdit(7, chatNewestText: nil)
        XCTAssertTrue(center.drafts[7]?.renderedText().contains("Unsaved") ?? false)
        XCTAssertEqual(runner.invocations.filter { $0[1] == "show" }.count, 1, "the file is not read over the edits")

        center.discard(7)
        await center.beginEdit(7, chatNewestText: nil)
        XCTAssertEqual(center.drafts[7]?.buffer.baseContentHash, "c9")
    }

    func testAutoToggleUsesTheLoadedHash() async {
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Unsaved"
        await center.setAuto(7, tool: "create_jira_issue", on: true)
        await center.setAuto(7, tool: "create_jira_issue", on: false)
        XCTAssertEqual(runner.invocations.filter { $0[1] == "auto" }, [
            ["automations", "auto", "7", "create_jira_issue", "on", "--hash", "h1", "--json"],
            ["automations", "auto", "7", "create_jira_issue", "off", "--json"]
        ])
        XCTAssertEqual(refreshed, [7, 7])

        runner.on("auto") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: always asks\n") }
        await center.setAuto(7, tool: "send_slack_message", on: true)
        XCTAssertEqual(center.autoErrors[7], "Error: always asks")
    }

    // MARK: - Check and save in place

    func testAuto06_SavePressAfterAnUnflushedEditRechecksInsteadOfSaving() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h2") }
        runner.on("save") { _ in Self.saveJSON(approval: "h2") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let form = try XCTUnwrap(center.drafts[7])
        form.fields.budgetTokens = 120_000
        let plan = try await checkedPlan(center, 7)
        XCTAssertTrue(center.canSave(7))

        let typed = form.renderedText().replacingOccurrences(of: "const a = 1;", with: "const a = 3;")
        form.buffer.flushPending = { [weak form] in
            guard let form else { return }
            form.buffer.pageSent(text: typed, base: form.buffer.revision)
        }
        await center.commit(7, plan: plan, turnOn: false)

        XCTAssertEqual(runner.invocations.filter { $0[1] == "save" }.count, 0, "the unflushed keystroke is not saved")
        XCTAssertEqual(runner.invocations.filter { $0[1] == "validate" }.count, 2, "one more check")
        XCTAssertEqual(runner.fileTexts["validate"], typed)
        XCTAssertFalse(runner.invocations.contains { $0[1] == "disable" }, "nothing is written before the bytes are checked")
    }

    func testAuto06_SaveDisabledWhileChecking() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.hold("validate")
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Weekly digest"
        center.textChanged(7)
        await untilObserved { self.sleeper.calls >= 2 }
        sleeper.fire()
        await runner.until { $0.isHolding }
        XCTAssertEqual(center.saving[7], .validating)
        XCTAssertFalse(center.canSave(7))

        runner.release()
        await untilObserved {
            if case .review = center.saving[7] { return true }
            return false
        }
        XCTAssertTrue(center.canSave(7))

        center.drafts[7]?.fields.name = "Weekly digest, edited"
        XCTAssertFalse(center.canSave(7), "bytes changed since the check")
    }

    func testCheckIsDebounced() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.textChanged(7)
        center.textChanged(7)
        center.textChanged(7)
        await untilObserved { self.sleeper.calls >= 4 }
        sleeper.fire()
        await untilObserved {
            if case .review = center.saving[7] { return true }
            return false
        }
        // The superseded checks were queued on the main actor before the
        // one that ran: drain them, then nothing else can start a validate.
        await Task { @MainActor in }.value
        XCTAssertEqual(runner.invocations.filter { $0[1] == "validate" }.count, 1)
    }

    func testSaveAndTurnOnEnablesAfterTheConfirmedSave() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hn") }
        runner.on("save") { _ in Self.saveJSON(approval: "hn") }
        let cache = try TestDatabase.create()
        try await cache.write { db in
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (42, 'New automation', 'automation_draft', 'd', 0, 0)
                """)
            try AutomationDraftCacheQueries.append(db, conversationID: 42, entryJSON: "{}", at: Date())
        }
        let center = makeCenter(draftCache: cache)
        let key = AutomationEditorCenter.newDraftKey(conversationID: 42)
        XCTAssertEqual(key, -42)
        XCTAssertTrue(AutomationEditorCenter.isNewDraft(key))
        XCTAssertFalse(AutomationEditorCenter.isNewDraft(7))

        center.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations", startText: nil)
        let text = Fixtures.recipe.replacingOccurrences(of: "name: Digest", with: "name: Morning digest")
        center.adoptChatDraft(key, text: text, slug: "morning-digest")
        let plan = try await checkedPlan(center, key)
        await center.commit(key, plan: plan, turnOn: true)

        XCTAssertEqual(subcommands, ["validate", "save", "enable"])
        let save = try XCTUnwrap(runner.invocations.first { $0[1] == "save" })
        let pathFlag = try XCTUnwrap(save.firstIndex(of: "--path"))
        XCTAssertEqual(save[pathFlag + 1], "/acme/automations/morning-digest.md")
        let hashFlag = try XCTUnwrap(save.firstIndex(of: "--expect-content-hash"))
        XCTAssertEqual(save[hashFlag + 1], "")
        XCTAssertEqual(runner.fileTexts["save"], text)
        XCTAssertEqual(runner.invocations.last, ["automations", "enable", "7"])
        XCTAssertEqual(center.saving[key], .done)
        XCTAssertEqual(center.savedIDs[key], 7)
        let left = try await cache.read { try AutomationDraftCacheQueries.entries($0, conversationID: 42) }
        XCTAssertEqual(left, [], "the draft cache is removed")
    }

    func testNewWorkbenchDraftValidatesAndSavesInItsFolder() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hw", name: "Board sweep") }
        runner.on("save") { _ in Self.saveJSON(approval: "hw") }
        let center = makeCenter()
        let key = AutomationEditorCenter.newDraftKey(conversationID: 9)
        let scope = AutomationScopeChoice.workbench(id: 3, name: "acme", folder: "/acme")
        center.beginNew(key: key, scope: scope, recipeDir: scope.recipeDir(workspaceDir: "/workspace"),
                        startText: nil)
        let form = try XCTUnwrap(center.drafts[key])
        XCTAssertEqual(form.detail.scope, "workbench")
        XCTAssertEqual(form.detail.projectID, 3)
        form.fields.name = "Board sweep"

        let plan = try await checkedPlan(center, key)
        await center.commit(key, plan: plan, turnOn: false)

        let validate = try XCTUnwrap(runner.invocations.first { $0[1] == "validate" })
        XCTAssertEqual(validate.suffix(3), ["--workbench", "3", "--json"])
        XCTAssertFalse(validate.contains("--against"))
        let save = try XCTUnwrap(runner.invocations.first { $0[1] == "save" })
        let pathFlag = try XCTUnwrap(save.firstIndex(of: "--path"))
        XCTAssertEqual(save[pathFlag + 1], "/acme/.watchtower/automations/board-sweep.md")
    }

    func testEnableFailureAfterSaveSaysSoAndKeepsTheSave() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hn") }
        runner.on("save") { _ in Self.saveJSON(approval: "hn") }
        runner.on("enable") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: daemon busy\n") }
        let center = makeCenter()
        let key = AutomationEditorCenter.newDraftKey(conversationID: 42)
        center.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations", startText: nil)
        let plan = try await checkedPlan(center, key)
        await center.commit(key, plan: plan, turnOn: true)

        XCTAssertEqual(center.saving[key], .failed("Saved and confirmed, but not turned on: Error: daemon busy"))
        XCTAssertTrue(refreshed.contains(7))
        XCTAssertNil(center.drafts[key], "the save stands")
        XCTAssertEqual(center.savedIDs[key], 7)

        runner.on("enable") { _ in Data() }
        let before = runner.invocations.count
        await center.retryTurnOn(key)
        XCTAssertEqual(Array(runner.invocations.dropFirst(before)), [["automations", "enable", "7"]])
        XCTAssertEqual(center.saving[key], .done)
    }

    /// Runs `commit` with `enable` held: the state seen while the turn-on is
    /// in flight, and at each refresh, is never `.done` before it fails.
    private func commitWithHeldEnable(
        _ center: AutomationEditorCenter, _ key: Int64, plan: AutomationSavePlan
    ) async -> [AutomationEditorCenter.SaveState?] {
        var seen: [AutomationEditorCenter.SaveState?] = []
        runner.on("enable") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: daemon busy\n") }
        runner.hold("enable")
        let commit = Task { await center.commit(key, plan: plan, turnOn: true) }
        await runner.until { $0.isHolding }
        seen.append(center.saving[key])
        runner.release()
        await commit.value
        return seen
    }

    func testSaveAndTurnOnIsNotDoneBeforeAFailedTurnOn() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "hn") }
        runner.on("save") { _ in Self.saveJSON(approval: "hn") }
        let center = makeCenter()
        let key = AutomationEditorCenter.newDraftKey(conversationID: 42)
        center.beginNew(key: key, scope: .personal, recipeDir: "/acme/automations", startText: nil)
        let plan = try await checkedPlan(center, key)
        let seen = await commitWithHeldEnable(center, key, plan: plan)

        XCTAssertEqual(seen, [.saving], "a panel watching for .done must not close during the turn-on")
        XCTAssertEqual(center.saving[key], .failed(AutomationEditorCenter.notTurnedOn("Error: daemon busy")))
        XCTAssertEqual(center.savedIDs[key], 7)
        XCTAssertTrue(center.turnOnPending.contains(key))

        runner.on("enable") { _ in Data() }
        await center.retryTurnOn(key)
        XCTAssertEqual(center.saving[key], .done)
        XCTAssertFalse(center.turnOnPending.contains(key))
    }

    func testSaveAndConfirmOnADisabledAutomationIsNotDoneBeforeAFailedTurnOn() async throws {
        runner.on("show") { _ in
            var object = try XCTUnwrap(JSONSerialization.jsonObject(with: Fixtures.showJSON()) as? [String: Any])
            object["enabled"] = false
            return try JSONSerialization.data(withJSONObject: object)
        }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h2") }
        runner.on("save") { _ in Self.saveJSON(approval: "h2") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.name = "Weekly digest"
        let plan = try await checkedPlan(center, 7)
        let seen = await commitWithHeldEnable(center, 7, plan: plan)

        XCTAssertEqual(seen, [.saving])
        XCTAssertEqual(center.saving[7], .failed(AutomationEditorCenter.notTurnedOn("Error: daemon busy")))
        XCTAssertEqual(center.savedIDs[7], 7)
        XCTAssertTrue(center.turnOnPending.contains(7))
    }

    func testConfirmedButNotEnabledOffersTurnOn() async {
        runner.on("confirm") { _ in Data() }
        runner.on("enable") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: daemon busy\n") }
        let center = makeCenter()
        await center.confirmForeign(7, shownHash: "h2", contentHash: "screen", enable: true)
        XCTAssertEqual(center.confirmations[7], .failed(AutomationEditorCenter.confirmedNotEnabled("Error: daemon busy")))
        XCTAssertTrue(center.turnOnPending.contains(7))

        runner.on("enable") { _ in Data() }
        let before = runner.invocations.count
        await center.retryTurnOn(7)
        XCTAssertEqual(Array(runner.invocations.dropFirst(before)), [["automations", "enable", "7"]], "enable only")
        XCTAssertEqual(center.confirmations[7], .done)
        XCTAssertFalse(center.turnOnPending.contains(7))
    }

    func testReloadSchedulesACheck() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        await untilObserved { self.sleeper.calls >= 1 }
        sleeper.fire()
        await untilObserved {
            if case .review = center.saving[7] { return true }
            return false
        }
        await center.reloadFromDisk(7)
        XCTAssertNil(center.saving[7])
        // The reloaded text equals the old one: no edit would check it.
        await untilObserved { self.sleeper.calls >= 2 }
        sleeper.fire()
        await untilObserved {
            if case .review = center.saving[7] { return true }
            return false
        }
    }

    func testComposerPrefillIsClaimedOncePerDraft() {
        let center = makeCenter()
        XCTAssertTrue(center.claimComposerPrefill(-42))
        XCTAssertFalse(center.claimComposerPrefill(-42))
        center.discard(-42)
        XCTAssertTrue(center.claimComposerPrefill(-42), "a discarded draft starts over")
    }

    func testSaveTurnedOffOnAnEnabledAutomationDisablesBeforeSaving() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h2") }
        runner.on("save") { _ in Self.saveJSON(approval: "h2") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        XCTAssertEqual(center.drafts[7]?.detail.enabled, true)
        center.drafts[7]?.fields.budgetTokens = 120_000
        let plan = try await checkedPlan(center, 7)
        await center.commit(7, plan: plan, turnOn: false)

        XCTAssertEqual(subcommands, ["show", "validate", "disable", "save"])
        XCTAssertEqual(runner.invocations[2], ["automations", "disable", "7"])
        XCTAssertFalse(subcommands.contains("enable"))
        XCTAssertEqual(center.saving[7], .done)
    }

    /// The draft's loaded `enabled` may be stale (turned on or off from the
    /// card since the panel opened): **Save Turned Off** always disables a
    /// saved automation first, and a turned-on save always enables after —
    /// both idempotent in Go.
    func testSaveTurnsOnOrOffWhateverTheLoadedEnabledSays() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h2") }
        runner.on("save") { _ in Self.saveJSON(approval: "h2") }
        for (loadedEnabled, turnOn) in [(true, true), (false, false)] {
            var object = try XCTUnwrap(JSONSerialization.jsonObject(with: Fixtures.showJSON()) as? [String: Any])
            object["enabled"] = loadedEnabled
            let show = try JSONSerialization.data(withJSONObject: object)
            runner.on("show") { _ in show }
            let before = runner.invocations.count
            let center = makeCenter()
            await center.beginEdit(7, chatNewestText: nil)
            center.drafts[7]?.fields.budgetTokens = 120_000
            let plan = try await checkedPlan(center, 7)
            await center.commit(7, plan: plan, turnOn: turnOn)

            let calls = runner.invocations.dropFirst(before).map { $0[1] }
            let label = "loaded enabled=\(loadedEnabled), turnOn=\(turnOn)"
            if turnOn {
                XCTAssertEqual(calls, ["show", "validate", "save", "enable"], label)
            } else {
                XCTAssertEqual(calls, ["show", "validate", "disable", "save"], label)
            }
            XCTAssertEqual(center.saving[7], .done, label)
        }
    }

    /// A save that landed while its panel was away: settling drops its
    /// finished state, so the next Edit opens the editor, not the card.
    func testSettleUnwatchedDropsALandedSave() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h2") }
        runner.on("save") { _ in Self.saveJSON(approval: "h2") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.drafts[7]?.fields.budgetTokens = 120_000
        let plan = try await checkedPlan(center, 7)
        await center.commit(7, plan: plan, turnOn: false)
        XCTAssertEqual(center.saving[7], .done)
        XCTAssertEqual(center.savedIDs[7], 7)

        center.settleUnwatched(7)
        XCTAssertNil(center.saving[7])
        XCTAssertNil(center.savedIDs[7])

        // A confirm that landed unwatched is dropped too.
        runner.on("confirm") { _ in Data() }
        await center.beginEdit(7, chatNewestText: nil)
        await center.confirmForeign(7, shownHash: "h1", contentHash: "screen")
        XCTAssertEqual(center.confirmations[7], .done)
        center.settleUnwatched(7)
        XCTAssertNil(center.confirmations[7])
        XCTAssertNil(center.drafts[7])
    }

    // MARK: - Chat drafts

    func testChatDraftOverOwnerEditsKeepsThemAside() async throws {
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let form = try XCTUnwrap(center.drafts[7])
        let draftA = Fixtures.recipe.replacingOccurrences(of: "const a = 1;", with: "const a = 10;")
        let draftB = Fixtures.recipe.replacingOccurrences(of: "const a = 1;", with: "const a = 20;")

        center.adoptChatDraft(7, text: draftA, slug: nil)
        XCTAssertEqual(form.renderedText(), draftA)
        XCTAssertNil(center.keptAside[7], "nothing of the owner's was replaced")

        let owners = draftA.replacingOccurrences(of: "const a = 10;", with: "const a = 11;")
        form.buffer.pageSent(text: owners, base: form.buffer.revision)
        center.adoptChatDraft(7, text: draftB, slug: nil)
        XCTAssertEqual(form.renderedText(), draftB)
        XCTAssertEqual(center.keptAside[7], owners)
        XCTAssertEqual(center.asideReason[7], .assistantReplaced)

        center.restoreAside(7)
        XCTAssertEqual(form.renderedText(), owners)
        XCTAssertNil(center.keptAside[7])

        center.adoptChatDraft(7, text: draftB, slug: nil)
        XCTAssertEqual(form.renderedText(), owners, "the adopted text is not adopted again")
    }

    func testOpenDoesNotAdoptAnOldCachedDraft() async throws {
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: "old")
        let form = try XCTUnwrap(center.drafts[7])
        XCTAssertEqual(form.renderedText(), Fixtures.recipe, "the file as shown")
        center.adoptChatDraft(7, text: "old", slug: nil)
        XCTAssertEqual(form.renderedText(), Fixtures.recipe)
        XCTAssertFalse(form.buffer.isDirty)
        XCTAssertNil(center.keptAside[7])
    }

    /// An Inbox proposal's **Open Draft** on a saved automation: the file is
    /// loaded, then the proposed text replaces it — even when the chat's
    /// newest draft is that same text (it would otherwise count as adopted).
    func testOpenWithStartTextAdoptsItOverTheFile() async throws {
        let center = makeCenter()
        let proposed = Fixtures.recipe + "// proposed\n"
        await center.beginEdit(7, chatNewestText: proposed, startText: proposed)
        let form = try XCTUnwrap(center.drafts[7])
        XCTAssertEqual(form.renderedText(), proposed)
        XCTAssertNil(center.keptAside[7], "an unedited file is not kept aside")
    }

    /// The panel opens again (the tab came back) on the same Inbox
    /// proposal: the owner's edits since the first open are kept, never
    /// replaced by the proposal again.
    func testStartTextIsAdoptedOncePerDraft() async throws {
        let center = makeCenter()
        let proposed = Fixtures.recipe + "// proposed\n"
        await center.beginEdit(7, chatNewestText: nil, startText: proposed)
        let form = try XCTUnwrap(center.drafts[7])
        let owners = proposed + "// owner\n"
        form.buffer.pageSent(text: owners, base: form.buffer.revision)

        await center.beginEdit(7, chatNewestText: nil, startText: proposed)
        XCTAssertTrue(center.drafts[7] === form)
        XCTAssertEqual(form.renderedText(), owners)
        XCTAssertNil(center.keptAside[7])

        center.discard(7)
        await center.beginEdit(7, chatNewestText: nil, startText: proposed)
        XCTAssertEqual(center.drafts[7]?.renderedText(), proposed, "a discarded draft starts over")
    }

    /// A **Reload** aside (the owner's text before the reload) is not
    /// replaced by a later assistant aside.
    func testReloadAsideIsNotOverwrittenByTheAssistant() async throws {
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        var form = try XCTUnwrap(center.drafts[7])
        let owners = Fixtures.recipe + "// owner\n"
        form.buffer.pageSent(text: owners, base: form.buffer.revision)
        await center.reloadFromDisk(7)
        XCTAssertEqual(center.keptAside[7], owners)
        XCTAssertEqual(center.asideReason[7], .reloadedFromDisk)

        form = try XCTUnwrap(center.drafts[7])
        form.buffer.pageSent(text: Fixtures.recipe + "// again\n", base: form.buffer.revision)
        center.adoptChatDraft(7, text: Fixtures.recipe + "// assistant\n", slug: nil)
        XCTAssertEqual(form.renderedText(), Fixtures.recipe + "// assistant\n")
        XCTAssertEqual(center.keptAside[7], owners)
        XCTAssertEqual(center.asideReason[7], .reloadedFromDisk)
    }

    func testConfirmShownPassesTheValidatedHash() async throws {
        var object = try XCTUnwrap(JSONSerialization.jsonObject(with: Fixtures.showJSON(confirmed: "")) as? [String: Any])
        object["enabled"] = false
        let show = try JSONSerialization.data(withJSONObject: object)
        runner.on("show") { _ in show }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let plan = try await checkedPlan(center, 7)
        let shownText = try XCTUnwrap(center.drafts[7]).buffer.baseContentHash
        XCTAssertFalse(shownText.isEmpty)
        await center.confirmShown(7, plan: plan, switching: .enable)
        XCTAssertEqual(runner.invocations.suffix(2),
                       [["automations", "confirm", "7", "--hash", "h1", "--content-hash", shownText],
                        ["automations", "enable", "7"]])
        XCTAssertFalse(subcommands.contains("save"), "unchanged bytes are confirmed, not saved")
        XCTAssertEqual(center.confirmations[7], .done)
    }

    /// The draft was loaded again (another text, nothing unsaved) while the
    /// press took in the page's last edit: the approval on screen is of the
    /// old text, so the new one is checked, not confirmed.
    func testConfirmShownOfADraftReloadedDuringTheFlushIsCheckedAgain() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let plan = try await checkedPlan(center, 7)
        let form = try XCTUnwrap(center.drafts[7])
        form.buffer.flushPending = {
            form.buffer.flushPending = nil
            form.buffer.reset(text: Fixtures.recipe + "// pulled\n", contentHash: "c-pulled")
        }
        let checks = subcommands.filter { $0 == "validate" }.count
        await center.confirmShown(7, plan: plan, switching: .enable)
        XCTAssertFalse(subcommands.contains("confirm"))
        XCTAssertFalse(subcommands.contains("enable"))
        XCTAssertGreaterThan(subcommands.filter { $0 == "validate" }.count, checks, "checked again")
        XCTAssertNil(center.confirmations[7])

        // What the new check showed is confirmed with its own text's hash.
        guard case let .review(fresh) = center.saving[7] else { return XCTFail("checked") }
        await center.confirmShown(7, plan: fresh, switching: .keep)
        XCTAssertEqual(runner.invocations.last, ["automations", "confirm", "7", "--hash", "h1", "--content-hash", "c-pulled"])
    }

    // MARK: - A recipe that is not on main (#3778)

    /// The saved recipe, checked, as the panel's column shows it.
    private func unchangedColumn(_ center: AutomationEditorCenter, unhashed: Bool) throws -> AutomationDraftColumnModel {
        let form = try XCTUnwrap(center.drafts[7])
        return AutomationDraftColumnModel(
            text: form.renderedText(), validated: center.lastChecked[7], isChecking: false, newestChatEntry: nil,
            confirmedText: form.detail.recipeText, isNew: false, plan: nil,
            unhashedLines: unhashed ? AutomationChangePresentation.unhashedLines(form.detail) : []
        )
    }

    private func loadUnchanged(_ center: AutomationEditorCenter) async throws -> AutomationSavePlan {
        let hash = AutomationDraftColumnModel.contentHash(Fixtures.recipe)
        runner.on("validate") { _ in
            var object = try XCTUnwrap(JSONSerialization.jsonObject(
                with: Fixtures.validateJSON(approval: "h1", contentHash: hash)) as? [String: Any])
            object["changes"] = [String]()
            object["changes_known"] = true
            return try JSONSerialization.data(withJSONObject: object)
        }
        await center.beginEdit(7, chatNewestText: nil)
        return try await checkedPlan(center, 7)
    }

    /// What the approval hash leaves out is named with its value: Go keeps
    /// no earlier one to compare with.
    func testReviewOfAnUnhashedEditListsItsFields() async throws {
        var object = try XCTUnwrap(JSONSerialization.jsonObject(with: Fixtures.showJSON()) as? [String: Any])
        object["trigger_kind"] = "button"
        object["trigger_spec"] = #"{"button":{"label":"Sort mail"}}"#
        let detail = try JSONDecoder().decode(AutomationDetail.self, from: JSONSerialization.data(withJSONObject: object))
        XCTAssertEqual(AutomationChangePresentation.unhashedLines(detail),
                       ["Name: Digest", "Description: Summarises the week.", "Button label: Sort mail",
                        "Waits for you up to 72 h"])

        let center = makeCenter()
        _ = try await loadUnchanged(center)
        let lines = ["Name: Digest", "Description: Summarises the week.", "Waits for you up to 72 h"]
        let column = try unchangedColumn(center, unhashed: true)
        XCTAssertTrue(column.showsAllFields)
        XCTAssertEqual(column.changes, lines)
        // The pinned row carries them on the steps without the Changed box.
        for step in AutomationEditorStep.allCases {
            XCTAssertEqual(column.changeMarks(on: step), lines, "\(step)")
        }
        XCTAssertEqual(try unchangedColumn(center, unhashed: false).changes, [])
    }

    func testReviewButtonIsOnForAConfirmedHashNotOnMain() async throws {
        let center = makeCenter()
        let plan = try await loadUnchanged(center)
        let form = try XCTUnwrap(center.drafts[7])
        XCTAssertFalse(form.detail.needsConfirmation)
        XCTAssertFalse(form.buffer.isDirty)
        XCTAssertTrue(center.canSave(7))
        for enabled in [true, false] {
            let footer = AutomationDraftFooter.make(isNew: false, bytesChanged: false, enabled: enabled,
                                                    needsConfirmation: false, confirmPushes: true)
            XCTAssertEqual(footer.primary, .confirm, "the automation stays on or off as it is")
            XCTAssertTrue(footer.primaryEnabled)
            XCTAssertNil(footer.secondary)
            XCTAssertEqual(footer.hint, AutomationDraftFooter.confirmHint)
        }
        await center.confirmShown(7, plan: plan, switching: .keep)
        XCTAssertEqual(runner.invocations.last,
                       ["automations", "confirm", "7", "--hash", "h1", "--content-hash", form.buffer.baseContentHash])
        XCTAssertEqual(center.confirmations[7], .done)

        // AUTO-06: never on while a hashed field is not shown.
        let hidden = AutomationDraftFooter.make(isNew: false, bytesChanged: false, enabled: true,
                                                needsConfirmation: false, showsAllFields: false, confirmPushes: true)
        XCTAssertFalse(hidden.primaryEnabled)
        XCTAssertEqual(hidden.primary, .confirm)
    }

    /// Without git, and where nothing waits for a push, the rule is today's.
    func testEditorWithoutGitKeepsItsButtonRule() {
        for confirmPushes in [false, true] {
            let make = { (dirty: Bool, needs: Bool, enabled: Bool) in
                AutomationDraftFooter.make(isNew: false, bytesChanged: dirty, enabled: enabled, needsConfirmation: needs,
                                           confirmPushes: confirmPushes)
            }
            XCTAssertEqual(make(true, false, true).primary, .saveAndConfirm)
            XCTAssertEqual(make(true, false, false).primary, .saveAndTurnOn)
            XCTAssertEqual(make(false, true, true).primary, .confirm)
            XCTAssertEqual(make(false, true, false).primary, .confirmAndTurnOn)
        }
        let unchanged = AutomationDraftFooter.make(isNew: false, bytesChanged: false, enabled: true,
                                                   needsConfirmation: false)
        XCTAssertFalse(unchanged.primaryEnabled)
        XCTAssertEqual(unchanged.hint, AutomationDraftFooter.noChangesHint)
    }

    /// The recipe changed in the folder while its editor was open: Go
    /// refuses the shown text's hash, and the owner reads why.
    func testConfirmOfARecipeChangedMeanwhileIsRefused() async throws {
        let center = makeCenter()
        let plan = try await loadUnchanged(center)
        runner.on("confirm") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "the recipe changed since you looked")
        }
        await center.confirmShown(7, plan: plan, switching: .keep)
        guard case let .failed(message) = center.confirmations[7] else {
            return XCTFail("\(String(describing: center.confirmations[7]))")
        }
        XCTAssertTrue(message.contains("the recipe changed since you looked"), message)
    }

    /// A check whose flush is still under way when a save starts leaves the
    /// save's state alone: `.saving` is never turned back into `.validating`.
    func testACheckOvertakenByASaveDuringItsFlushLeavesTheSave() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("save") { _ in Self.saveJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let form = try XCTUnwrap(center.drafts[7])
        form.fields.name = "Weekly digest"
        let plan = try await checkedPlan(center, 7)
        let (entered, enteredNow) = AsyncStream<Void>.makeStream()
        let (open, opening) = AsyncStream<Void>.makeStream()
        var flushes = 0
        form.buffer.flushPending = {
            flushes += 1
            guard flushes == 1 else { return }
            enteredNow.yield()
            for await _ in open { break }
        }
        defer { opening.finish() }
        let check = Task { await center.check(7) }
        for await _ in entered { break }
        runner.hold("save")
        let save = Task { await center.commit(7, plan: plan, turnOn: false, setsEnabled: false) }
        await runner.until { $0.isHolding }
        XCTAssertEqual(center.saving[7], .saving)
        opening.yield()
        await check.value
        XCTAssertEqual(center.saving[7], .saving, "the check left the save's state alone")
        runner.release()
        _ = await save.value
        XCTAssertEqual(center.saving[7], .done)
    }

    // MARK: - Confirm

    func testAuto06_ConfirmSheetPassesTheShownHash() async {
        let center = makeCenter()
        await center.confirmForeign(7, shownHash: "abc123", contentHash: "screen")
        XCTAssertEqual(runner.invocations, [["automations", "confirm", "7", "--hash", "abc123", "--content-hash", "screen"]])
        XCTAssertEqual(center.confirmations[7], .done)
        XCTAssertEqual(refreshed, [7])

        await center.confirmForeign(8, shownHash: "def456", contentHash: "screen", enable: true)
        XCTAssertEqual(runner.invocations.suffix(2),
                       [["automations", "confirm", "8", "--hash", "def456", "--content-hash", "screen"], ["automations", "enable", "8"]])
    }

    func testStaleConfirmReloads() async {
        runner.on("confirm") { _ in
            throw CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: approval hash does not match the recipe — the "
                + "recipe changed since you reviewed it; check it again with `watchtower automations show 7`\n")
        }
        let center = makeCenter()
        await center.confirmForeign(7, shownHash: "old", contentHash: "screen", enable: true)
        XCTAssertEqual(center.confirmations[7], .stale("The recipe changed again — review it once more."))
        XCTAssertEqual(refreshed, [7], "the sheet's detail is read again")
        XCTAssertFalse(runner.invocations.contains { $0[1] == "enable" })
    }

    func testAuto06_ConfirmSheetShowsHashedFieldChanges() {
        let changes = [
            AutomationChange(field: "trigger", old: #"{"schedule":"0 16 * * 5"}"#, new: #"{"schedule":"0 16 * * 1-5"}"#),
            AutomationChange(field: "missed", old: "run_once", new: "skip"),
            AutomationChange(field: "budget_tokens", old: "50000", new: "120000"),
            AutomationChange(field: "budget_minutes", old: "5", new: "10"),
            AutomationChange(field: "concurrency", old: "1", new: "2"),
            AutomationChange(field: "outputs", old: #"["report"]"#, new: #"["inbox","report"]"#),
            AutomationChange(field: "script", old: "", new: "")
        ]
        XCTAssertEqual(AutomationChangePresentation.lines(changes, known: true, confirmedBefore: true), [
            "Schedule Fridays 16:00 → Weekdays 16:00",
            "Missed while asleep run once → skip",
            "Budget per run 50,000 tokens → 120,000 tokens",
            "Budget per run 5 minutes → 10 minutes",
            "Runs at a time 1 → 2",
            "Outputs report → inbox, report",
            "Script changed"
        ])
        XCTAssertEqual(
            AutomationChangePresentation.lines([AutomationChange(field: "trigger", old: #"{"button":{"confirm":false}}"#,
                                                                 new: #"{"button":{"confirm":true}}"#)],
                                               known: true, confirmedBefore: true),
            ["Runs Button → Button, asks before running"]
        )
    }

    /// `artifacts` is hashed (AUTO-06): a feed ↔ living switch reads in words.
    func testConfirmSheetNamesTheArtifactsChange() {
        XCTAssertEqual(
            AutomationChangePresentation.lines([AutomationChange(field: "artifacts", old: "feed", new: "living")],
                                               known: true, confirmedBefore: true),
            ["Cards new each run → kept current"])
    }

    /// `inputs` is hashed when the recipe has a start form (AUTO-06): adding,
    /// changing or removing the form reads in words ("[]" = no form).
    func testConfirmSheetNamesTheInputsChange() {
        let form = #"[{"key":"days","label":"Days back","type":"number","default":7}]"#
        let other = #"[{"key":"days","label":"Days back","type":"number","default":14}]"#
        let days7 = "Days back (key days; number; default 7)"
        XCTAssertEqual(
            AutomationChangePresentation.lines([AutomationChange(field: "inputs", old: form, new: other),
                                                AutomationChange(field: "inputs", old: "[]", new: form),
                                                AutomationChange(field: "inputs", old: form, new: "[]")],
                                               known: true, confirmedBefore: true),
            ["Start form \(days7) → Days back (key days; number; default 14)", "Start form none → \(days7)",
             "Start form \(days7) → none"])
        // A removed field: old → new shows it gone.
        let two = #"[{"key":"days","label":"Days back","type":"number","default":7},"#
            + #"{"key":"dry","label":"Dry","type":"toggle","default":true}]"#
        XCTAssertEqual(AutomationChangePresentation.line(AutomationChange(field: "inputs", old: two, new: form)),
                       "Start form \(days7) · Dry (key dry; toggle; default on) → \(days7)")
        // A form this build cannot read is shown as Go wrote it, never hidden.
        XCTAssertEqual(AutomationChangePresentation.line(AutomationChange(field: "inputs", old: "[]",
                                                                          new: #"[{"key":"x"}]"#)),
                       #"Start form none → [{"key":"x"}]"#)
    }

    func testConfirmSheetUnknownChangesSaysSo() {
        XCTAssertEqual(AutomationChangePresentation.lines([], known: false, confirmedBefore: true),
                       ["What changed is not known — review the whole recipe"])
        XCTAssertEqual(AutomationChangePresentation.lines([], known: false, confirmedBefore: false),
                       ["First confirmation"])
    }

    // MARK: - Look step (Inbox builder A, Task 11)

    nonisolated private static func previewJSON(title: String) -> Data {
        Data((#"{"ok":true,"errors":[],"manifest":{"name":"Digest","slug":"digest","trigger_kind":"manual","trigger":"manual","#
            + #""permissions":[],"outputs":["inbox"],"budget_tokens":5000,"budget_minutes":5},"widening":[],"#
            + #""dry_run":{"steps":[],"outputs":[{"kind":"inbox","title":"\#(title)","body":"b","priority":"normal","#
            + #""blocks":{"v":1,"blocks":[{"type":"heading","text":"Hi"}]},"key":"","content_hash":"h"}],"#
            + #""tokens":120,"status":"succeeded","error":""}}"#).utf8)
    }

    private func lookState(_ center: AutomationEditorCenter, _ key: Int64) -> AutomationLookPaneContent {
        let text = center.drafts[key]?.renderedText() ?? ""
        return AutomationLookPreviewModel.state(
            text: text,
            outputs: ["inbox"],
            chatEntry: AutomationDraftEntry.Newest.none,
            ownerResult: center.previewResults[key],
            running: center.isPreviewRunning(key)
        )
    }

    func testPreviewSendsTheTextOnStdinAndKeepsTheResult() async throws {
        runner.on("preview") { _ in Self.previewJSON(title: "Waiting") }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let text = try XCTUnwrap(center.drafts[7]).renderedText()

        center.runPreview(7)
        XCTAssertTrue(center.isPreviewRunning(7))
        await untilObserved { !center.isPreviewRunning(7) }

        XCTAssertEqual(runner.invocations.last, ["automations", "preview", "--stdin", "--json", "--slug", "digest"])
        XCTAssertEqual(runner.fileTexts["preview"], text, "the bytes on screen go on stdin")
        let result = try XCTUnwrap(center.previewResults[7])
        XCTAssertEqual(result.text, text)
        guard case let .preview(shown, tokens, _) = lookState(center, 7) else {
            return XCTFail("expected a preview, got \(lookState(center, 7))")
        }
        XCTAssertEqual(shown.cards.map(\.title), ["Waiting"])
        XCTAssertEqual(tokens, 120)
    }

    /// D9: the Look step's Dry run of a draft with a start form opens the
    /// form first and sends its values to `preview`. The form is the one
    /// `validate --json` read from the draft (`fields.inputs`); a draft
    /// without one previews as before.
    func testLookDryRunWithInputsShowsForm() async throws {
        let inputs = try JSONSerialization.jsonObject(with: Data(StartFormSample.inputsJSON.utf8))
        let validated = try JSONSerialization.data(withJSONObject: [
            "ok": true, "errors": [String](), "slug": "digest", "name": "Digest", "scope": "personal",
            "approval_hash": "h1", "content_hash": "c2", "permissions": [String](), "outputs": ["inbox"],
            "widening": [String](),
            "fields": ["trigger": "manual", "trigger_kind": "manual", "missed": "run_once", "concurrency": "1",
                       "budget": ["tokens": 50000, "minutes": 5], "inputs": inputs] as [String: Any]
        ] as [String: Any])
        runner.on("validate") { _ in validated }
        runner.on("preview") { _ in Self.previewJSON(title: "Report") }
        let presenter = RecordingStartFormPresenter()
        presenter.onPresent = { model, submit in
            model.setText("OPS", for: "project")
            _ = await submit(model.payload())
        }
        let center = makeCenter(presenter: presenter)
        await center.beginEdit(7, chatNewestText: nil)

        center.runPreview(7)
        await untilObserved { center.previewResults[7] != nil }

        XCTAssertEqual(presenter.presented.map(\.subject.name), ["Digest"])
        XCTAssertEqual(runner.invocations.last, ["automations", "preview", "--stdin", "--json", "--slug", "digest",
                                                 "--input", #"{"days":7,"project":"OPS"}"#])
        XCTAssertNotNil(center.previewResults[7])

        // Cancel: nothing runs, the pane keeps what it showed.
        let before = center.previewResults[7]
        let calls = runner.invocations.filter { $0[1] == "preview" }.count
        presenter.onPresent = { _, _ in }
        center.runPreview(7)
        await untilObserved { !center.isPreviewRunning(7) }
        XCTAssertEqual(runner.invocations.filter { $0[1] == "preview" }.count, calls)
        XCTAssertEqual(center.previewResults[7], before)
    }

    /// `validate --json` of the sample draft with the sample start form.
    private static func validatedWithForm() throws -> Data {
        let inputs = try JSONSerialization.jsonObject(with: Data(StartFormSample.inputsJSON.utf8))
        return try JSONSerialization.data(withJSONObject: [
            "ok": true, "errors": [String](), "slug": "digest", "name": "Digest", "scope": "personal",
            "approval_hash": "h1", "content_hash": "c2", "permissions": [String](), "outputs": ["inbox"],
            "widening": [String](),
            "fields": ["trigger": "manual", "trigger_kind": "manual", "missed": "run_once", "concurrency": "1",
                       "budget": ["tokens": 50000, "minutes": 5], "inputs": inputs] as [String: Any]
        ] as [String: Any])
    }

    /// Stop while only the form is up: the form closes, `preview` never
    /// runs. The pane is not "running" (no Stop) until Run is pressed.
    func testStopWhileTheFormIsUpClosesItAndRunsNothing() async throws {
        let validated = try Self.validatedWithForm()
        runner.on("validate") { _ in validated }
        runner.on("preview") { _ in Self.previewJSON(title: "Never") }
        let presenter = RecordingStartFormPresenter.holdingUntilDismissed()
        let center = makeCenter(presenter: presenter)
        await center.beginEdit(7, chatNewestText: nil)

        await withCheckedContinuation { (up: CheckedContinuation<Void, Never>) in
            presenter.onUp = { up.resume() }
            center.runPreview(7)
        }
        XCTAssertFalse(center.isPreviewRunning(7), "only the form is up: no running pane, no Stop")
        center.cancelPreview(7)

        XCTAssertEqual(presenter.dismissed, 1, "Stop closes the form")
        XCTAssertFalse(center.isPreviewRunning(7))
        XCTAssertNil(center.previewResults[7])
        XCTAssertFalse(runner.invocations.contains { $0[1] == "preview" })
    }

    /// A built-in's copy takes no start form, so its Dry run checks nothing
    /// first: no `validate` call.
    func testBuiltinDraftDryRunCallsNoValidate() async throws {
        var show = try XCTUnwrap(JSONSerialization.jsonObject(with: Fixtures.showJSON()) as? [String: Any])
        show["builtin"] = try JSONSerialization.jsonObject(with: BuiltinAutomationDetailDecodingTests.golden())
        let showData = try JSONSerialization.data(withJSONObject: show)
        runner.on("show") { _ in showData }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.on("preview") { _ in Self.previewJSON(title: "Brief") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        XCTAssertNotNil(center.drafts[7]?.detail.builtin, "a built-in's draft")
        let checks = runner.invocations.filter { $0[1] == "validate" }.count

        center.runPreview(7)
        await untilObserved { center.previewResults[7] != nil }

        XCTAssertEqual(runner.invocations.filter { $0[1] == "validate" }.count, checks)
        XCTAssertTrue(runner.invocations.contains { $0[1] == "preview" })
    }

    /// Stop while the draft is still being checked (no form yet): the
    /// stopped run never opens its form later, and nothing runs.
    func testStopBeforeTheFormOpensNothingLater() async throws {
        let validated = try Self.validatedWithForm()
        runner.on("validate") { _ in validated }
        runner.on("preview") { _ in Self.previewJSON(title: "Never") }
        let presenter = RecordingStartFormPresenter()
        let center = makeCenter(presenter: presenter)
        await center.beginEdit(7, chatNewestText: nil)
        runner.hold("validate")

        center.runPreview(7)
        await runner.until { $0.isHolding }
        center.cancelPreview(7)
        runner.release()
        await center.lastPreviewTask?.value

        XCTAssertEqual(presenter.presented.count, 0, "a stopped Dry run opens no form")
        XCTAssertFalse(runner.invocations.contains { $0[1] == "preview" })
        XCTAssertFalse(center.isPreviewRunning(7))
    }

    /// Dry run while another start form is up brings that form forward at
    /// once — no check, no run started behind it (D15).
    func testDryRunWhileAnotherFormIsUpBringsItForwardAtOnce() async throws {
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let presenter = RecordingStartFormPresenter.holdingUntilDismissed()
        let launcher = AutomationRunLauncher(cli: AutomationsCLI(runner: runner), presenter: presenter)
        let center = makeCenter(launcher: launcher)
        await center.beginEdit(7, chatNewestText: nil)
        let other = StartFormSubject(id: 99, name: "Other", lead: "",
                                     inputs: [StartFormField(key: "note", label: "Note", type: .text)], mode: .run)
        var open: Task<Void, Never>?
        await withCheckedContinuation { (up: CheckedContinuation<Void, Never>) in
            presenter.onUp = { up.resume() }
            open = Task { _ = try? await launcher.run(other) }
        }

        center.runPreview(7)

        XCTAssertEqual(presenter.broughtForward, 1, "at once, before any check")
        XCTAssertFalse(center.isPreviewRunning(7))
        presenter.dismiss()
        await open?.value
        XCTAssertFalse(runner.invocations.contains { $0[1] == "validate" })
    }

    /// Stop after Run: the form closes and the `preview` call in flight is
    /// cancelled (its CLI process terminated).
    func testStopAfterRunCancelsThePreview() async throws {
        let validated = try Self.validatedWithForm()
        runner.on("validate") { _ in validated }
        runner.on("preview") { _ in Self.previewJSON(title: "Never") }
        runner.holdUntilCancelled("preview")
        let presenter = RecordingStartFormPresenter.holdingUntilDismissed(submitting: ["project": "WT"])
        let center = makeCenter(presenter: presenter)
        await center.beginEdit(7, chatNewestText: nil)

        center.runPreview(7)
        await runner.until { $0.isWaitingForCancel }
        XCTAssertTrue(center.isPreviewRunning(7), "Run pressed: the pane runs")
        center.cancelPreview(7)

        await runner.until { $0.sawCancel }
        XCTAssertEqual(presenter.dismissed, 1)
        XCTAssertFalse(center.isPreviewRunning(7))
        XCTAssertNil(center.previewResults[7])
    }

    /// F8: a check held for the bytes on screen is reused — Dry run calls
    /// no second `validate`.
    func testDryRunReusesAFreshCheck() async throws {
        runner.on("preview") { _ in Self.previewJSON(title: "A") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        let hash = AutomationDraftColumnModel.contentHash(try XCTUnwrap(center.drafts[7]).renderedText())
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1", contentHash: hash) }
        await center.check(7)
        let checks = runner.invocations.filter { $0[1] == "validate" }.count
        XCTAssertGreaterThan(checks, 0)

        center.runPreview(7)
        await untilObserved { center.previewResults[7] != nil }

        XCTAssertEqual(runner.invocations.filter { $0[1] == "validate" }.count, checks, "the held check is fresh")
    }

    /// F8: a check held for other bytes is not trusted — Dry run checks again.
    func testDryRunRevalidatesAStaleCheck() async throws {
        runner.on("preview") { _ in Self.previewJSON(title: "A") }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1", contentHash: "other-bytes") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        await center.check(7)
        let checks = runner.invocations.filter { $0[1] == "validate" }.count

        center.runPreview(7)
        await untilObserved { center.previewResults[7] != nil }

        XCTAssertEqual(runner.invocations.filter { $0[1] == "validate" }.count, checks + 1)
    }

    func testPreviewFlagsForAWorkbenchRecipeAndANewWorkbenchDraft() async throws {
        runner.on("show") { _ in try Fixtures.showJSON(scope: "workbench") }
        runner.on("preview") { _ in Self.previewJSON(title: "A") }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.runPreview(7)
        await untilObserved { !center.isPreviewRunning(7) }
        XCTAssertEqual(runner.invocations.last?.suffix(4), ["--slug", "digest", "--workbench", "3"])

        let key = AutomationEditorCenter.newDraftKey(conversationID: 40)
        center.beginNew(key: key, scope: .workbench(id: 5, name: "Acme", folder: "/acme"),
                        recipeDir: "/acme/.watchtower/automations", startText: nil)
        center.runPreview(key)
        await untilObserved { !center.isPreviewRunning(key) }
        XCTAssertEqual(runner.invocations.last, ["automations", "preview", "--stdin", "--json", "--workbench", "5"])
    }

    /// Lifecycle rule: the run belongs to the center, so the panel that
    /// pressed Dry run going away loses neither the run nor its result. The
    /// panel is a stand-in owner dropped mid-run; every state after that is
    /// rebuilt from a fresh read of the center alone, as a reopened panel
    /// would.
    func testPreviewOutlivesThePressingView() async throws {
        runner.on("preview") { _ in Self.previewJSON(title: "Kept") }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.hold("preview")
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        var panel: LookPanelStandIn? = LookPanelStandIn(center: center)
        panel?.pressDryRun(7)
        await runner.until { $0.isHolding }
        panel = nil // the panel is gone while the CLI works

        guard case .running = lookState(center, 7) else {
            return XCTFail("a reopened panel sees the run, got \(lookState(center, 7))")
        }
        runner.release()
        await untilObserved { !center.isPreviewRunning(7) }
        guard case let .preview(shown, _, _) = lookState(center, 7) else {
            return XCTFail("a reopened panel sees the result, got \(lookState(center, 7))")
        }
        XCTAssertEqual(shown.cards.map(\.title), ["Kept"])
    }

    func testCancelPreviewTerminatesTheCLIAndKeepsThePreviousState() async throws {
        runner.on("preview") { _ in Self.previewJSON(title: "First") }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.runPreview(7)
        await untilObserved { !center.isPreviewRunning(7) }
        let before = lookState(center, 7)
        let firstResult = center.previewResults[7]

        runner.holdUntilCancelled("preview")
        center.runPreview(7)
        await runner.until { $0.isWaitingForCancel }
        guard case let .running(previous) = lookState(center, 7) else { return XCTFail("running") }
        XCTAssertEqual(previous?.cards.map(\.title), ["First"], "the last preview, dimmed")

        center.cancelPreview(7)
        XCTAssertFalse(center.isPreviewRunning(7))
        await runner.until { $0.sawCancel }
        XCTAssertEqual(lookState(center, 7), before)
        XCTAssertEqual(center.previewResults[7], firstResult, "a cancelled run records nothing")
    }

    func testPreviewCLIFailureIsFailedNeverEmpty() async throws {
        runner.on("preview") { _ in throw CLIRunnerError.nonZeroExit(code: 1, stderr: "refusing to dry-run a recipe preview") }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.runPreview(7)
        await untilObserved { !center.isPreviewRunning(7) }
        XCTAssertEqual(lookState(center, 7), .failed(message: "refusing to dry-run a recipe preview", steps: []))

        runner.on("preview") { _ in Data("not json".utf8) }
        center.runPreview(7)
        await untilObserved { !center.isPreviewRunning(7) }
        guard case let .failed(message, _) = lookState(center, 7) else {
            return XCTFail("undecodable output is a failure, got \(lookState(center, 7))")
        }
        XCTAssertFalse(message.isEmpty)
    }

    func testPreviewPressWhileRunningIsIgnored() async throws {
        runner.on("preview") { _ in Self.previewJSON(title: "A") }
        runner.on("validate") { _ in try Fixtures.validateJSON(approval: "h1") }
        runner.hold("preview")
        let center = makeCenter()
        await center.beginEdit(7, chatNewestText: nil)
        center.runPreview(7)
        center.runPreview(7)
        await runner.until { $0.isHolding }
        runner.release()
        await untilObserved { !center.isPreviewRunning(7) }
        XCTAssertEqual(runner.invocations.filter { $0[1] == "preview" }.count, 1)
    }

    func testStepIsKeptPerEditorKey() async throws {
        let center = makeCenter()
        XCTAssertEqual(center.step(for: 7), .collects)
        center.setStep(.look, for: 7)
        XCTAssertEqual(center.step(for: 7), .look)
        XCTAssertEqual(center.step(for: 8), .collects)
        await center.beginEdit(7, chatNewestText: nil)
        center.discard(7)
        XCTAssertEqual(center.step(for: 7), .look, "the step outlives closing the panel")
    }

    /// `openAutomationEditor(_:step: .look)`: a saved automation opens on
    /// Look at once; a new draft's step waits for its key (its chat opens
    /// first) and is claimed once.
    func testOpenAtStep() async throws {
        let center = makeCenter()
        center.setStep(.look, for: .existing(7))
        XCTAssertEqual(center.step(for: 7), .look)
        center.setStep(.schedule, for: .existing(7, startText: "RECIPE"))
        XCTAssertEqual(center.step(for: 7), .schedule)

        let draft = AutomationEditorTarget.newDraft(contextID: "automation-draft:acme", scope: .personal, startText: nil)
        center.setStep(.look, for: draft)
        let key = AutomationEditorCenter.newDraftKey(conversationID: 42)
        XCTAssertEqual(center.step(for: key), .collects, "not applied before the key is known")
        center.claimPendingStep(contextID: "automation-draft:other", key: key)
        XCTAssertEqual(center.step(for: key), .collects, "another draft's step is not taken")
        center.claimPendingStep(contextID: "automation-draft:acme", key: key)
        XCTAssertEqual(center.step(for: key), .look)
        center.setStep(.collects, for: key)
        center.claimPendingStep(contextID: "automation-draft:acme", key: key)
        XCTAssertEqual(center.step(for: key), .collects, "claimed once: the owner's later choice stays")
    }

    /// The Look step's card picker is kept per key across navigation, and
    /// starts over with a discarded draft.
    func testCardChoiceIsKeptPerKey() async throws {
        let center = makeCenter()
        XCTAssertEqual(center.selectedCard(for: 7), 0)
        center.selectCard(3, for: 7)
        XCTAssertEqual(center.selectedCard(for: 7), 3)
        XCTAssertEqual(center.selectedCard(for: 8), 0)
        await center.beginEdit(7, chatNewestText: nil)
        center.discard(7)
        XCTAssertEqual(center.selectedCard(for: 7), 0)
    }
}

/// A panel's only part in a Dry run: the press. Dropped by the test to
/// model navigating away.
@MainActor
private final class LookPanelStandIn {
    let center: AutomationEditorCenter

    init(center: AutomationEditorCenter) {
        self.center = center
    }

    func pressDryRun(_ key: Int64) {
        center.runPreview(key)
    }
}

import GRDB
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The project setup card and the Watchman section's model: what it reads,
/// the one `settings set` call, and each failure's line.
@MainActor
final class WatchmanProjectSetupModelTests: XCTestCase {
    private typealias Fixtures = WatchmanSetupFixtures

    /// The rows the model reads, changed by a test as the CLI's write would.
    private final class Store: @unchecked Sendable {
        private let lock = NSLock()
        private var value: Result<WatchmanProjectRows?, Error>
        init(_ rows: WatchmanProjectRows?) { value = .success(rows) }
        func set(_ rows: WatchmanProjectRows?) { lock.withLock { value = .success(rows) } }
        func fail(_ error: Error) { lock.withLock { value = .failure(error) } }
        func read() throws -> WatchmanProjectRows? { try lock.withLock { value }.get() }
    }

    private func make(
        _ rows: WatchmanProjectRows? = Fixtures.rows(), settings: String = Fixtures.settings(), workbench: Int64 = 1
    ) async -> (model: WatchmanProjectSetupModel, runner: ScriptedSetupRunner, store: Store) {
        let runner = ScriptedSetupRunner(settings: settings)
        let store = Store(rows)
        let model = WatchmanProjectSetupModel(workbenchID: workbench, runner: runner) { _ in try store.read() }
        await model.load()
        return (model, runner, store)
    }

    private let setUmbrella = ["watchman", "settings", "set", "--workbench", "1", "--key", "auto_merge", "--value", "umbrella"]

    // MARK: - Reads

    func testLoadAsksForItsWorkbench() async {
        let (model, runner, _) = await make(Fixtures.rows(goal: "Ship billing"))
        XCTAssertEqual(runner.invocations, [["watchman", "settings", "get", "--workbench", "1", "--json"]])
        XCTAssertEqual(model.rows?.name, "acme-web")
        XCTAssertEqual(model.goalText, "Ship billing")
        XCTAssertFalse(model.isLoading)
    }

    func testNeedsSetupFollowsSource() async {
        let fresh = await make().model
        XCTAssertTrue(fresh.needsSetup)
        let saved = await make(Fixtures.rows(autoMerge: "off"), settings: Fixtures.settings(autoMerge: "off", source: "project"))
        XCTAssertFalse(saved.model.needsSetup)
        XCTAssertEqual(saved.model.mergeChoice, .off)
        let unread = WatchmanProjectSetupModel(workbenchID: 1, runner: ScriptedSetupRunner(settings: "")) { _ in nil }
        XCTAssertFalse(unread.needsSetup, "nothing is asked before the rows are read")
    }

    /// A value this version does not know stands for off, as in Go.
    func testUnknownStoredValueReadsAsOff() async {
        let (model, _, _) = await make(Fixtures.rows(autoMerge: "someday"))
        XCTAssertFalse(model.needsSetup)
        XCTAssertEqual(model.mergeChoice, .off)
    }

    /// The default is the CLI's to name; unknown while it cannot be read.
    func testDefaultMergeComesFromTheCLI() async {
        let (model, runner, _) = await make()
        XCTAssertEqual(model.mergeChoice, .all)
        runner.fail("get", CLIRunnerError.binaryNotFound)
        let unread = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in Fixtures.rows() }
        await unread.load()
        XCTAssertNil(unread.mergeChoice)
    }

    func testLearningLineIsOptional() async {
        let without = await make().model
        XCTAssertNil(without.learningLine)
        let empty = await make(settings: Fixtures.settings(learningLine: "")).model
        XCTAssertNil(empty.learningLine)
        let with = await make(settings: Fixtures.settings(learningLine: "Learning… 340 of 1 850")).model
        XCTAssertEqual(with.learningLine, "Learning… 340 of 1 850")
    }

    /// No CLI when the card opens: it still shows, with the line and no
    /// choice made for the owner; a pick saves once the CLI is back.
    func testCLIMissingOnOpen() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        runner.fail("get", CLIRunnerError.binaryNotFound)
        let model = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in Fixtures.rows() }
        await model.load()
        XCTAssertTrue(model.needsSetup)
        XCTAssertNil(model.choice)
        XCTAssertNil(model.hint)
        XCTAssertFalse(model.canSave)
        XCTAssertNotNil(model.settingsError)
        let saved = await model.save()
        XCTAssertFalse(saved)
        XCTAssertTrue(runner.calls("set").isEmpty, "Save without a choice calls nothing")

        runner.succeed("get", stdout: Fixtures.settings())
        await model.load()
        XCTAssertNil(model.settingsError)
        XCTAssertEqual(model.choice, .umbrella)
    }

    func testCLIFailureAndUnreadableReplyShowALine() async {
        let (model, runner, _) = await make()
        runner.fail("get", stderr: "database is locked\nmore")
        await model.load()
        XCTAssertEqual(model.settingsError, "Couldn't read the Watchman settings: database is locked")
        XCTAssertEqual(model.choice, .umbrella, "the last reply stays")
        runner.succeed("get", stdout: "not json")
        await model.load()
        XCTAssertNotNil(model.settingsError)
    }

    func testRowsReadFailureKeepsTheLastRows() async {
        let (model, _, store) = await make()
        store.fail(CLIRunnerError.nonZeroExit(code: 1, stderr: "disk I/O error"))
        await model.load()
        XCTAssertEqual(model.readError, "Couldn't read the project's setup: disk I/O error")
        XCTAssertNotNil(model.rows)
        store.set(Fixtures.rows())
        await model.load()
        XCTAssertNil(model.readError)
    }

    func testCancelledReadShowsNoError() async {
        let (model, runner, store) = await make()
        store.fail(CancellationError())
        runner.fail("get", CancellationError())
        await model.load()
        XCTAssertNil(model.readError)
        XCTAssertNil(model.settingsError)
        XCTAssertFalse(model.isLoading)
    }

    /// The view that started the newest read went away: the older read's
    /// answer is dropped, so the newest one still has to land.
    func testReadOutlivesTheViewThatStartedIt() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        let model = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in Fixtures.rows() }
        runner.hold("get")
        let older = Task { await model.load() }
        await runner.untilCalled("get")
        let newer = Task { await model.load() }
        await runner.untilCalled("get", times: 2)
        newer.cancel()
        runner.release("get")
        await older.value
        await newer.value
        XCTAssertEqual(model.choice, .umbrella)
        XCTAssertFalse(model.isLoading)
    }

    func testWorkbenchGone() async {
        let (model, runner, store) = await make()
        store.set(nil)
        await model.load()
        XCTAssertTrue(model.isGone)
        XCTAssertFalse(model.needsSetup)
        XCTAssertEqual(runner.calls("get").count, 1, "no CLI call for a workbench that is gone")
    }

    // MARK: - Save

    func testSaveRunsOneSetCall() async {
        let (model, runner, store) = await make(Fixtures.rows(goal: "Ship billing"))
        XCTAssertEqual(model.goalText, "Ship billing")
        model.setGoal("Prefer small PRs")
        runner.succeed("set")
        store.set(Fixtures.rows(autoMerge: "umbrella", goal: "Prefer small PRs"))
        let saved = await model.save()
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [setUmbrella + ["--goal", "Prefer small PRs"]])
        XCTAssertFalse(model.needsSetup)
        XCTAssertEqual(runner.calls("get").count, 2, "read again after its own write")
    }

    func testSaveSendsThePickedChoice() async {
        let (model, runner, _) = await make()
        model.pick(.off)
        _ = await model.save()
        XCTAssertEqual(runner.calls("set"), [Array(setUmbrella.dropLast()) + ["off"]])
    }

    func testSaveKeepsUntouchedGoal() async {
        let (model, runner, store) = await make(Fixtures.rows(goal: "Ship billing"))
        // Typed and put back: still untouched.
        model.setGoal("Ship billing now")
        model.setGoal("Ship billing")
        // Changed elsewhere meanwhile: an untouched field shows it.
        store.set(Fixtures.rows(goal: "Ship invoices"))
        await model.load()
        XCTAssertEqual(model.goalText, "Ship invoices")
        _ = await model.save()
        XCTAssertEqual(runner.calls("set"), [setUmbrella])
    }

    func testClearedGoalIsSentEmpty() async {
        let (model, runner, _) = await make(Fixtures.rows(goal: "Ship billing"))
        model.setGoal("")
        _ = await model.save()
        XCTAssertEqual(runner.calls("set"), [setUmbrella + ["--goal", ""]])
    }

    /// A reread while the owner types changes neither the pick nor the text.
    func testReloadKeepsWhatTheOwnerTyped() async {
        let (model, _, store) = await make(Fixtures.rows(goal: "Ship billing"))
        model.pick(.off)
        model.setGoal("Prefer small PRs")
        store.set(Fixtures.rows(goal: "Ship invoices"))
        await model.load()
        XCTAssertEqual(model.choice, .off)
        XCTAssertEqual(model.goalText, "Prefer small PRs")
    }

    /// A goal stored while the owner typed is not overwritten unseen: the
    /// first Save says so, the next one replaces it.
    func testSaveStopsOnceOverAChangedGoal() async {
        let (model, runner, store) = await make(Fixtures.rows(goal: "Ship billing"))
        model.setGoal("Prefer small PRs")
        store.set(Fixtures.rows(goal: "Ship invoices"))
        let first = await model.save()
        XCTAssertFalse(first)
        XCTAssertTrue(runner.calls("set").isEmpty)
        XCTAssertEqual(model.saveError, WatchmanSetupCopy.goalChanged)
        XCTAssertEqual(model.goalText, "Prefer small PRs")
        XCTAssertFalse(model.isSaving)

        let second = await model.save()
        XCTAssertTrue(second)
        XCTAssertEqual(runner.calls("set"), [setUmbrella + ["--goal", "Prefer small PRs"]])
        XCTAssertNil(model.saveError)
    }

    /// The phone's card saved a choice and another goal while the owner typed
    /// his: the first Save is refused.
    private func refusedByThePhone(
        picking pick: WatchmanMergeChoice? = nil
    ) async -> (model: WatchmanProjectSetupModel, runner: ScriptedSetupRunner, store: Store) {
        let made = await make(Fixtures.rows(goal: "Ship billing"))
        if let pick { made.model.pick(pick) }
        made.model.setGoal("Prefer small PRs")
        made.store.set(Fixtures.rows(autoMerge: "all", goal: "Ship invoices"))
        let saved = await made.model.save()
        XCTAssertFalse(saved)
        XCTAssertTrue(made.runner.calls("set").isEmpty)
        return made
    }

    /// The refusal stays on screen with the project's own choice, and the
    /// second Save writes the goal alone.
    func testRefusedSaveKeepsTheCardAfterThePhoneSaved() async {
        let (model, runner, store) = await refusedByThePhone()
        XCTAssertFalse(model.needsSetup)
        XCTAssertTrue(model.showsCard)
        XCTAssertEqual(model.saveError, WatchmanSetupCopy.goalChanged)
        XCTAssertEqual(model.goalText, "Prefer small PRs")
        XCTAssertEqual(model.choice, .all, "the stored choice, not the pre-fill")
        XCTAssertNil(model.hint, "it is about the pre-fill")

        runner.hold("set")
        let second = Task { await model.save() }
        await runner.untilCalled("set")
        XCTAssertTrue(model.showsCard, "the card stays while its Save runs")
        store.set(Fixtures.rows(autoMerge: "all", goal: "Prefer small PRs"))
        runner.release("set")
        let saved = await second.value
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [["watchman", "settings", "set", "--workbench", "1", "--goal", "Prefer small PRs"]])
        XCTAssertFalse(model.showsCard)
    }

    func testSecondSaveSendsTheOwnersPick() async {
        let (model, runner, store) = await refusedByThePhone(picking: .off)
        XCTAssertTrue(model.showsCard)
        XCTAssertEqual(model.choice, .off)
        store.set(Fixtures.rows(autoMerge: "all", goal: "Ship invoices"))
        let saved = await model.save()
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [Array(setUmbrella.dropLast()) + ["off", "--goal", "Prefer small PRs"]])
        XCTAssertFalse(model.showsCard)
    }

    /// The reread after the refusal fails: the rows the refusal came from are
    /// known, so the pre-fill is still not saved over the phone's choice.
    func testRefusedSaveKnowsTheStoredChoiceWithoutAReread() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        let reads = Reads([
            Fixtures.rows(goal: "Ship billing"), Fixtures.rows(autoMerge: "all", goal: "Ship invoices")
        ])
        let model = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in try reads.next() }
        await model.load()
        model.setGoal("Prefer small PRs")
        _ = await model.save()
        XCTAssertNotNil(model.readError)
        XCTAssertEqual(model.choice, .all)
        XCTAssertTrue(model.showsCard)
    }

    /// One answer per read, then a failure.
    private final class Reads: @unchecked Sendable {
        private let lock = NSLock()
        private var left: [WatchmanProjectRows]
        init(_ rows: [WatchmanProjectRows]) { left = rows }
        func next() throws -> WatchmanProjectRows {
            try lock.withLock {
                if left.isEmpty { throw CLIRunnerError.nonZeroExit(code: 1, stderr: "disk I/O error") }
                return left.removeFirst()
            }
        }
    }

    /// A Save of a pick alone fails while another device stores `stored`.
    private func failedPick(
        _ pick: WatchmanMergeChoice, stored: String
    ) async -> (model: WatchmanProjectSetupModel, runner: ScriptedSetupRunner, store: Store) {
        let made = await make()
        made.model.pick(pick)
        made.runner.fail("set", stderr: "", code: -1)
        made.store.set(Fixtures.rows(autoMerge: stored))
        let saved = await made.model.save()
        XCTAssertFalse(saved)
        XCTAssertFalse(made.model.needsSetup)
        return made
    }

    /// Another choice is in force than the one he picked: the card says his
    /// was not saved, and the next Save sends it.
    func testFailedPickKeepsTheCardOverAnotherChoice() async {
        let (model, runner, store) = await failedPick(.off, stored: "all")
        XCTAssertTrue(model.showsCard)
        XCTAssertEqual(model.saveError, "Couldn't save: timed out")
        XCTAssertEqual(model.choice, .off)

        runner.succeed("set")
        store.set(Fixtures.rows(autoMerge: "off"))
        let saved = await model.save()
        XCTAssertTrue(saved)
        let setOff = Array(setUmbrella.dropLast()) + ["off"]
        XCTAssertEqual(runner.calls("set"), [setOff, setOff])
        XCTAssertFalse(model.showsCard)
    }

    func testLeavingDropsAFailedPick() async {
        let (model, _, _) = await failedPick(.off, stored: "all")
        model.leaveCard()
        XCTAssertFalse(model.showsCard)
        XCTAssertNil(model.saveError)
        XCTAssertEqual(model.choice, .all)
        await model.load()
        XCTAssertFalse(model.showsCard)
    }

    func testFailedPickThatLandedHidesTheCard() async {
        let (model, _, _) = await failedPick(.off, stored: "off")
        XCTAssertFalse(model.showsCard)
    }

    /// The section's menu answers instead: nothing of the card's is left.
    func testSetMergeReleasesAFailedPick() async {
        let (model, runner, _) = await failedPick(.off, stored: "all")
        runner.succeed("set")
        _ = await model.setMerge(.all)
        XCTAssertFalse(model.showsCard)
    }

    /// Leaving drops a refusal that alone kept the card, and it stays away.
    func testLeavingDropsARefusedSave() async {
        let (model, _, _) = await refusedByThePhone(picking: .off)
        model.leaveCard()
        XCTAssertFalse(model.showsCard)
        XCTAssertNil(model.saveError)
        XCTAssertEqual(model.goalText, "Ship invoices")
        XCTAssertEqual(model.choice, .all)
        await model.load()
        XCTAssertFalse(model.showsCard)
    }

    /// A card that still asks keeps its drafts for the next visit.
    func testLeavingACardThatAsksKeepsTheDrafts() async {
        let (model, runner, _) = await make()
        model.pick(.off)
        model.setGoal("Prefer small PRs")
        runner.fail("set", stderr: "database is locked")
        _ = await model.save()
        model.leaveCard()
        XCTAssertTrue(model.showsCard)
        XCTAssertNil(model.saveError)
        XCTAssertEqual(model.choice, .off)
        XCTAssertEqual(model.goalText, "Prefer small PRs")
    }

    /// Left while the Save runs: its drafts are still being written, and its
    /// failure is shown on the next visit, once.
    func testLeavingDuringASaveShowsItsFailureOnce() async {
        let (model, runner, store) = await refusedByThePhone()
        runner.hold("set")
        runner.fail("set", stderr: "database is locked")
        let save = Task { await model.save() }
        await runner.untilCalled("set")
        model.leaveCard()
        store.set(Fixtures.rows(autoMerge: "all", goal: "Ship invoices"))
        runner.release("set")
        _ = await save.value
        XCTAssertTrue(model.showsCard)
        XCTAssertEqual(model.saveError, "Couldn't save: database is locked")
        XCTAssertEqual(model.goalText, "Prefer small PRs")
        model.leaveCard()
        XCTAssertFalse(model.showsCard)
    }

    /// The first rows read failed, so the owner typed over a goal he never saw.
    func testSaveWithoutABaseReadsTheGoalFirst() async {
        let runner = ScriptedSetupRunner(settings: Fixtures.settings())
        let store = Store(nil)
        store.fail(CLIRunnerError.nonZeroExit(code: 1, stderr: "disk I/O error"))
        let model = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in try store.read() }
        await model.load()
        model.setGoal("Prefer small PRs")
        _ = await model.save()
        XCTAssertEqual(model.saveError, "Couldn't save: disk I/O error", "an unread goal is not overwritten")

        store.set(Fixtures.rows(goal: "Ship billing"))
        _ = await model.save()
        XCTAssertEqual(model.saveError, WatchmanSetupCopy.goalChanged)
        XCTAssertTrue(runner.calls("set").isEmpty)
        XCTAssertEqual(model.goalText, "Prefer small PRs")
    }

    /// Merged away while he typed: nothing is written, his text is kept.
    func testSaveOfAGoalOnAMergedWorkbench() async {
        let (model, runner, store) = await make()
        model.setGoal("Prefer small PRs")
        store.set(nil)
        let saved = await model.save()
        XCTAssertFalse(saved)
        XCTAssertTrue(runner.calls("set").isEmpty)
        XCTAssertEqual(model.saveError, WatchmanSettingsCopy.goalBenchGone)
        XCTAssertTrue(model.isGone)
        XCTAssertEqual(model.goalText, "Prefer small PRs")
        XCTAssertTrue(model.showsCard, "the line is still to be read")
        XCTAssertEqual(model.name, "acme-web")
        model.pick(.off)
        XCTAssertFalse(model.canSave)
        model.leaveCard()
        XCTAssertFalse(model.showsCard)
        XCTAssertNil(model.saveError)
    }

    /// A pre-fill that may be out of date is not saved for the owner; his
    /// own pick is.
    func testStalePreFillIsNotSaved() async {
        let (model, runner, _) = await make()
        runner.hold("get")
        let reload = Task { await model.load() }
        await runner.untilCalled("get", times: 2)
        XCTAssertFalse(model.canSave, "a reread runs")
        let during = await model.save()
        XCTAssertFalse(during)
        runner.release("get")
        await reload.value
        XCTAssertTrue(model.canSave)

        runner.fail("get", stderr: "database is locked")
        await model.load()
        XCTAssertFalse(model.canSave, "the reread failed")
        XCTAssertNotNil(model.settingsError)
        let after = await model.save()
        XCTAssertFalse(after)
        XCTAssertTrue(runner.calls("set").isEmpty)

        model.pick(.off)
        XCTAssertTrue(model.canSave)
        _ = await model.save()
        XCTAssertEqual(runner.calls("set"), [Array(setUmbrella.dropLast()) + ["off"]])
    }

    /// A call that timed out may have saved: the rows say. The line and what
    /// the owner typed stay, and his own goal is no change made elsewhere.
    func testFailedSaveReadsAgain() async {
        let (model, runner, store) = await make()
        model.pick(.off)
        model.setGoal("Prefer small PRs")
        runner.hold("set")
        runner.fail("set", stderr: "", code: -1)
        let save = Task { await model.save() }
        await runner.untilCalled("set")
        store.set(Fixtures.rows(autoMerge: "off", goal: "Prefer small PRs"))
        runner.release("set")
        _ = await save.value
        XCTAssertEqual(model.rows?.autoMerge, "off")
        XCTAssertEqual(model.saveError, "Couldn't save: timed out")
        XCTAssertFalse(model.showsCard, "it had saved")
        XCTAssertEqual(model.choice, .off)
        XCTAssertEqual(model.goalText, "Prefer small PRs")

        runner.succeed("set")
        let again = await model.save()
        XCTAssertTrue(again)
    }

    func testSaveFailureKeepsCard() async {
        let (model, runner, _) = await make()
        model.pick(.all)
        model.setGoal("Prefer small PRs")
        runner.fail("set", stderr: "database is locked\nmore")
        let saved = await model.save()
        XCTAssertFalse(saved)
        XCTAssertTrue(model.needsSetup)
        XCTAssertEqual(model.saveError, "Couldn't save: database is locked")
        XCTAssertEqual(model.choice, .all)
        XCTAssertEqual(model.goalText, "Prefer small PRs")
        XCTAssertFalse(model.isSaving)

        runner.fail("set", CLIRunnerError.binaryNotFound)
        _ = await model.save()
        XCTAssertTrue(model.saveError?.hasPrefix("Couldn't save: ") == true)
        runner.fail("set", stderr: "", code: -1)
        _ = await model.save()
        XCTAssertEqual(model.saveError, "Couldn't save: timed out")

        runner.succeed("set")
        let retried = await model.save()
        XCTAssertTrue(retried)
        XCTAssertNil(model.saveError)
    }

    /// Deleted while the card is open: Save says so and keeps the text.
    func testSaveOnAGoneWorkbench() async {
        let (model, runner, _) = await make()
        model.setGoal("Prefer small PRs")
        runner.fail("set", stderr: "there is no workbench 1")
        let saved = await model.save()
        XCTAssertFalse(saved)
        XCTAssertEqual(model.saveError, "Couldn't save: there is no workbench 1")
        XCTAssertEqual(model.goalText, "Prefer small PRs")
    }

    /// Text Go would refuse never reaches an argument.
    func testRefusedGoalIsNotSent() async {
        let (model, runner, _) = await make()
        model.setGoal("a\0b")
        _ = await model.save()
        XCTAssertEqual(model.saveError, WatchmanSettingsCopy.goalContainsNUL)
        model.setGoal(String(repeating: "a", count: WatchmanArmingCopy.instructionMaxBytes + 1))
        _ = await model.save()
        XCTAssertEqual(model.saveError, WatchmanSettingsCopy.goalTooLarge)
        XCTAssertTrue(runner.calls("set").isEmpty)
    }

    func testDoubleSaveRunsOnce() async {
        let (model, runner, _) = await make()
        runner.hold("set")
        let first = Task { await model.save() }
        await runner.untilCalled("set")
        XCTAssertTrue(model.isSaving)
        XCTAssertFalse(model.canSave)
        let second = await model.save()
        XCTAssertFalse(second)
        let merge = await model.setMerge(.off)
        XCTAssertFalse(merge)
        runner.release("set")
        let saved = await first.value
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set").count, 1)
    }

    /// A read that started before the Save returns after it: the card stays away.
    func testReadFromBeforeASaveIsDropped() async {
        let (model, runner, store) = await make()
        model.pick(.umbrella)
        runner.hold("get")
        let stale = Task { await model.load() }
        await runner.untilCalled("get", times: 2)
        store.set(Fixtures.rows(autoMerge: "umbrella"))
        runner.succeed("get", stdout: Fixtures.settings(autoMerge: "umbrella", source: "project"))
        let save = Task { await model.save() }
        await runner.untilCalled("get", times: 3)
        XCTAssertFalse(model.needsSetup)
        runner.release("get")
        await stale.value
        _ = await save.value
        XCTAssertFalse(model.needsSetup)
        XCTAssertEqual(model.mergeChoice, .umbrella)
        XCTAssertEqual(model.settings?.autoMerge, "umbrella")
    }

    /// The view moved to another workbench while the first one's call runs:
    /// each workbench has its own model, so the late answer stays there.
    func testLateAnswerStaysInItsWorkbench() async {
        let (first, runner, _) = await make()
        first.setGoal("Prefer small PRs")
        runner.hold("set")
        runner.fail("set", stderr: "database is locked")
        let save = Task { await first.save() }
        await runner.untilCalled("set")
        let (second, _, _) = await make(Fixtures.rows(name: "acme-api"), settings: Fixtures.settings(workbench: 2), workbench: 2)
        runner.release("set")
        _ = await save.value
        XCTAssertNotNil(first.saveError)
        XCTAssertNil(second.saveError)
        XCTAssertEqual(second.goalText, "")
        XCTAssertTrue(second.needsSetup)
    }

    // MARK: - The section

    func testSetMergeWritesOnlyTheKey() async {
        let (model, runner, store) = await make(Fixtures.rows(goal: "Ship billing"))
        // The default's own value is still written: the project now has one.
        store.set(Fixtures.rows(autoMerge: "all", goal: "Ship billing"))
        let saved = await model.setMerge(.all)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [Array(setUmbrella.dropLast()) + ["all"]])
        XCTAssertFalse(model.needsSetup)

        runner.fail("set", stderr: "database is locked")
        let failed = await model.setMerge(.off)
        XCTAssertFalse(failed)
        XCTAssertEqual(model.mergeChoice, .all)
        XCTAssertEqual(model.mergeError, "Couldn't save: database is locked")
        XCTAssertNil(model.saveError, "the card has its own line")
    }

    func testFailedSetMergeReadsAgain() async {
        let (model, runner, store) = await make(Fixtures.rows(autoMerge: "all"))
        runner.fail("set", stderr: "", code: -1)
        store.set(Fixtures.rows(autoMerge: "off"))
        _ = await model.setMerge(.off)
        XCTAssertEqual(model.mergeChoice, .off)
        XCTAssertEqual(model.mergeError, "Couldn't save: timed out")
    }

    /// The section answered the card's question: a card that returns later
    /// shows the CLI's pre-fill, with the goal typed before.
    func testSetMergeDropsTheCardsPick() async {
        let (model, runner, _) = await make()
        model.pick(.off)
        model.setGoal("Prefer small PRs")
        runner.fail("set", stderr: "database is locked")
        _ = await model.setMerge(.all)
        XCTAssertEqual(model.choice, .off, "nothing was saved")
        runner.succeed("set")
        _ = await model.setMerge(.all)
        XCTAssertEqual(model.choice, .umbrella)
        XCTAssertEqual(model.goalText, "Prefer small PRs")
    }

    func testRemoveLimit() async {
        let (model, runner, store) = await make()
        store.set(Fixtures.rows(limits: []))
        await model.removeLimit(id: 4)
        XCTAssertEqual(runner.calls("remove"), [["watchman", "limits", "remove", "--id", "4"]])
        XCTAssertEqual(model.rows?.limits, [])
        XCTAssertNil(model.limitNote)
    }

    /// The limit is gone, but hooks may still read the old file: say it.
    func testRemoveLimitShowsTheSidecarWarning() async {
        let (model, runner, store) = await make()
        let warning = "warning: the arm sidecar was not rewritten (the daemon rewrites it at its next cycle): disk full"
        runner.succeed("remove", stderr: "some log line\n\(warning)\n")
        store.set(Fixtures.rows(limits: []))
        await model.removeLimit(id: 4)
        XCTAssertEqual(model.rows?.limits, [])
        XCTAssertEqual(model.limitNote, .warning(warning))
    }

    func testRemoveLimitFailureKeepsTheRow() async {
        let (model, runner, _) = await make()
        runner.fail("remove", stderr: "database is locked")
        await model.removeLimit(id: 4)
        XCTAssertEqual(model.rows?.limits.map(\.id), [4])
        XCTAssertEqual(model.limitNote, .error("Couldn't remove the limit: database is locked"))
        XCTAssertTrue(model.removing.isEmpty)
    }

    func testDoubleRemoveRunsOnce() async {
        let (model, runner, _) = await make()
        runner.hold("remove")
        let first = Task { await model.removeLimit(id: 4) }
        await runner.untilCalled("remove")
        await model.removeLimit(id: 4)
        runner.release("remove")
        await first.value
        XCTAssertEqual(runner.calls("remove").count, 1)
    }

    // MARK: - I merged it

    func testMergedReturnsTheRefusal() async {
        let (model, runner, _) = await make()
        let done = await model.merged(item: 12)
        XCTAssertNil(done)
        runner.fail("merged", stderr: "item 12: not in feature/billing yet")
        let refused = await model.merged(item: 12, anyway: true)
        XCTAssertEqual(refused, "item 12: not in feature/billing yet")
        XCTAssertEqual(runner.calls("merged"), [
            ["watchman", "merged", "--item", "12"], ["watchman", "merged", "--item", "12", "--anyway"]
        ])
    }

    // MARK: - The database read

    func testRowsComeFromTheDatabase() throws {
        let queue = try TestDatabase.create()
        try queue.write { db in
            let id = try TestDatabase.insertWorkbench(db, name: "acme-web")
            let other = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
            XCTAssertEqual(try WatchmanProjectSettingsQueries.rows(db, workbenchID: id),
                           WatchmanProjectRows(name: "acme-web", autoMerge: nil, goal: "", limits: []))
            try db.execute(sql: """
                INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at)
                VALUES (?, 'auto_merge', 'umbrella', '2026-12-09T12:00:00Z')
                """, arguments: [id])
            try db.execute(sql: """
                INSERT INTO watchman_instructions (scope, ref_id, text, updated_at)
                VALUES ('workbench', ?, 'Ship billing', '2026-12-09T12:00:00Z')
                """, arguments: [id])
            try db.execute(sql: """
                INSERT INTO watchman_extra_limits (kind, pattern, created_at, added_via) VALUES
                ('command', 'terraform apply', '2026-12-09T12:00:00Z', 'chat'),
                ('tool', 'create_page', '2026-11-20T12:00:00Z', NULL)
                """)
            try db.execute(sql: """
                INSERT INTO watchman_project_settings (workbench_id, key, value, updated_at) VALUES
                (?, 'review_design', 'me', '2026-12-09T12:00:00Z'), (?, 'review_plan', 'watchman', '2026-12-09T12:00:00Z'),
                (?, 'review_spec', 'someday', '2026-12-09T12:00:00Z')
                """, arguments: [id, id, other])
            let rows = try XCTUnwrap(WatchmanProjectSettingsQueries.rows(db, workbenchID: id))
            XCTAssertEqual(rows.reviews, [.design: .me, .plan: .watchman], "an unset one is missing")
            XCTAssertEqual(rows.autoMerge, "umbrella")
            XCTAssertEqual(rows.goal, "Ship billing")
            XCTAssertEqual(rows.limits.map(\.pattern), ["terraform apply", "create_page"])
            XCTAssertEqual(rows.limits.map(\.addedVia), ["chat", nil])
            let otherRows = try XCTUnwrap(WatchmanProjectSettingsQueries.rows(db, workbenchID: other))
            XCTAssertNil(otherRows.autoMerge, "a setting belongs to its project")
            XCTAssertEqual(otherRows.reviews, [.spec: .me], "an unlisted value reads me, as in Go")
            XCTAssertEqual(otherRows.limits.count, 2, "limits are for all projects")
            XCTAssertNil(try WatchmanProjectSettingsQueries.rows(db, workbenchID: 999))
        }
    }

    // MARK: - Who approves

    private let noReviews = Fixtures.settings(reviews: [:])

    /// The card asks the three with the pre-fill and saves them with the
    /// merge choice and the goal in one call; a failed call keeps the picks.
    func testCardSavesReviews() async {
        let (model, runner, store) = await make(Fixtures.rows(reviews: [:]), settings: noReviews)
        XCTAssertEqual(model.cardReviewDocs, [.design, .spec, .plan])
        XCTAssertEqual(WatchmanReviewDoc.allCases.map { model.reviewChoice($0) }, [.me, .me, .watchman])
        XCTAssertEqual(model.reviewHint, Fixtures.reviewLastHint)
        model.pickReview(.plan, .me)
        model.setGoal("Prefer small PRs")
        runner.fail("set", stderr: "database is locked")
        let failed = await model.save()
        XCTAssertFalse(failed)
        let sent = ["watchman", "settings", "set", "--workbench", "1", "--set", "review_design=me", "--set", "review_spec=me",
                    "--set", "review_plan=me", "--set", "auto_merge=umbrella", "--goal", "Prefer small PRs"]
        XCTAssertEqual(runner.calls("set"), [sent])
        XCTAssertEqual(model.reviewChoice(.plan), .me, "the pick stays")
        XCTAssertEqual(model.goalText, "Prefer small PRs")

        runner.succeed("set")
        store.set(Fixtures.rows(autoMerge: "umbrella", goal: "Prefer small PRs", reviews: [.design: .me, .spec: .me, .plan: .me]))
        let saved = await model.save()
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [sent, sent])
        XCTAssertEqual(model.cardReviewDocs, [])
        XCTAssertNil(model.reviewHint)
    }

    /// Only the documents the project has not stored are asked and sent.
    func testCardAsksOnlyTheUnsetReviews() async {
        let (model, runner, _) = await make(Fixtures.rows(reviews: [.design: .watchman]),
                                            settings: Fixtures.settings(reviews: [.design: .watchman]))
        XCTAssertEqual(model.cardReviewDocs, [.spec, .plan])
        _ = await model.save()
        XCTAssertEqual(runner.calls("set"), [["watchman", "settings", "set", "--workbench", "1", "--set", "review_spec=me",
                                              "--set", "review_plan=watchman", "--set", "auto_merge=umbrella"]])
    }

    /// A pre-fill read during a reread is not saved: the card waits for it.
    func testCardWaitsForAReadReviewPreFill() async {
        let (model, runner, _) = await make(Fixtures.rows(reviews: [:]), settings: noReviews)
        runner.fail("get", stderr: "database is locked")
        await model.load()
        model.pick(.off)
        XCTAssertFalse(model.canSave, "the review pre-fill is not current")
        for doc in WatchmanReviewDoc.allCases { model.pickReview(doc, .watchman) }
        XCTAssertTrue(model.canSave)
    }

    /// The card shows while the merge choice is unset, whatever the reviews.
    func testCardFollowsTheMergeRule() async {
        let chosen = await make(Fixtures.rows(autoMerge: "off", reviews: [:]),
                                settings: Fixtures.settings(autoMerge: "off", source: "project", reviews: [:]))
        XCTAssertFalse(chosen.model.needsSetup)
        XCTAssertFalse(chosen.model.showsCard)
        let fresh = await make(Fixtures.rows(), settings: Fixtures.settings())
        XCTAssertTrue(fresh.model.showsCard)
        XCTAssertEqual(fresh.model.cardReviewDocs, [], "all three stored: none asked")
    }

    /// A Project setup control sends its own key alone; a failed save shows
    /// its line and the stored value.
    func testRowSavesOneKey() async {
        let (model, runner, store) = await make(Fixtures.rows(autoMerge: "off", reviews: Fixtures.mockupReviews),
                                                settings: Fixtures.settings(reviews: Fixtures.mockupReviews))
        XCTAssertEqual(model.reviewer(.spec), .me)
        store.set(Fixtures.rows(autoMerge: "off", reviews: [.design: .me, .spec: .watchman, .plan: .watchman]))
        let saved = await model.setReview(.spec, .watchman)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [["watchman", "settings", "set", "--workbench", "1", "--key", "review_spec",
                                              "--value", "watchman"]])
        XCTAssertEqual(model.reviewer(.spec), .watchman)

        runner.fail("set", stderr: "database is locked")
        let failed = await model.setReview(.design, .watchman)
        XCTAssertFalse(failed)
        XCTAssertEqual(model.reviewer(.design), .me, "the stored value")
        XCTAssertEqual(model.reviewError, "Couldn't save: database is locked")
        XCTAssertNil(model.mergeError)
    }

    /// Unset in the project: no segment is selected, and picking Watchman
    /// (the default Go reads) saves it.
    func testUnsetRowSavesTheDefault() async {
        let (model, runner, store) = await make(Fixtures.rows(reviews: [:]), settings: noReviews)
        XCTAssertNil(model.reviewer(.plan))
        store.set(Fixtures.rows(reviews: [.plan: .watchman]))
        let saved = await model.setReview(.plan, .watchman)
        XCTAssertTrue(saved)
        XCTAssertEqual(runner.calls("set"), [["watchman", "settings", "set", "--workbench", "1", "--key", "review_plan",
                                              "--value", "watchman"]])
        XCTAssertEqual(model.reviewer(.plan), .watchman)
        XCTAssertNil(model.reviewer(.spec))
    }
}

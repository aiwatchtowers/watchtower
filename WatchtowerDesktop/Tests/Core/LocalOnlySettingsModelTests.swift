import Foundation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// `watchtower ai local`, played over a saved state: `set` changes it, asks or
/// fails, `status` reads it. A verb can be held open.
private final class LocalCLI: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private let signal = StateSignal()
    private var recorded: [[String]] = []
    private var origins: [CLIOrigin] = []
    private var answers: [String: [Result<String, Error>]] = [:]
    private var held: Set<String> = []

    var calls: [[String]] { lock.withLock { recorded } }
    var modelOrigins: [CLIOrigin] { lock.withLock { origins } }
    var sets: [[String]] { calls.filter { $0[4] == "set" }.map { Array($0.dropFirst(6)) } }

    /// The next answers of `verb`; the last one repeats.
    func answer(_ verb: String, _ json: String...) {
        lock.withLock { answers[verb] = json.map { .success($0) } }
    }

    func fail(_ verb: String, stderr: String) {
        lock.withLock { answers[verb] = [.failure(CLIRunnerError.nonZeroExit(code: 1, stderr: stderr))] }
    }

    func hold(_ verb: String) { lock.withLock { _ = held.insert(verb) } }
    func release(_ verb: String) {
        lock.withLock { _ = held.remove(verb) }
        signal.changed()
    }

    func untilCalled(_ verb: String, times: Int = 1) async {
        await signal.until { [self] in calls.filter { $0[4] == verb }.count >= times }
    }

    func run(args: [String]) async throws -> Data {
        try CLIRunnerError.refuseModelCommand(Array(args.dropFirst(2)))
        return try await answered(args)
    }

    func runModel(args: [String], origin: CLIOrigin, timeout _: TimeInterval?, stdin _: Data?) async throws -> Data {
        lock.withLock { origins.append(origin) }
        return try await answered(args)
    }

    private func answered(_ args: [String]) async throws -> Data {
        let verb = args[4]
        let answer = lock.withLock { () -> Result<String, Error> in
            recorded.append(args)
            guard var list = answers[verb], let first = list.first else { return .success("{}") }
            if list.count > 1 { list.removeFirst() }
            answers[verb] = list
            return first
        }
        signal.changed()
        await signal.until { [self] in !lock.withLock { held.contains(verb) } }
        return Data(try answer.get().utf8)
    }
}

@MainActor
final class LocalOnlySettingsModelTests: XCTestCase {
    private let cli = LocalCLI()
    private var saves = 0

    private func status(
        _ state: String = "ready", _ text: String = "Ready", enabled: Bool = true, sources: [String] = ["slack"], skipped: Int = 0
    ) -> String {
        let list = sources.map { "\"\($0)\"" }.joined(separator: ",")
        return """
        {"state":"\(state)","text":"\(text)","waiting_since":"","held_images":0,"skipped_week":\(skipped),"models":["qwen:latest"],
         "enabled":\(enabled),"sources":[\(list)],"model":"qwen:latest","server":"http://localhost:11434","on_battery":false,
         "allowed":true,"work_error":""}
        """
    }

    private let saved = #"{"saved":true,"needs_confirmation":false,"waiting":0}"#
    private func asks(_ count: Int) -> String { #"{"saved":false,"needs_confirmation":true,"waiting":\#(count)}"# }

    private func makeModel() async -> LocalOnlySettingsModel {
        let cli = cli
        let model = LocalOnlySettingsModel(makeRunner: { cli }, configPath: { "/c.yaml" }, onSaved: { [weak self] in self?.saves += 1 })
        await model.refresh()
        return model
    }

    func testReadsTheStatusOfTheGivenConfig() async {
        cli.answer("status", status(skipped: 3))
        let model = await makeModel()
        XCTAssertEqual(cli.calls, [["--config", "/c.yaml", "ai", "local", "status", "--json"]])
        XCTAssertEqual(model.line.text, "Ready")
        XCTAssertTrue(model.line.isReady)
        XCTAssertEqual(model.status?.skippedLine, "3 items skipped this week")
    }

    func testEachChangeIsWrittenAtOnceAndReadBack() async {
        cli.answer("status", status(sources: []), status(sources: ["email"]))
        cli.answer("set", saved)
        let model = await makeModel()
        await model.change(.source("email", true))
        XCTAssertEqual(cli.sets, [["--add-source", "email"]])
        XCTAssertEqual(model.status?.sources, ["email"])
        XCTAssertEqual(saves, 1)
        await model.change(.source("email", false))
        await model.change(.enabled(false))
        await model.change(.model("m"))
        await model.change(.onBattery(true))
        XCTAssertEqual(cli.sets.dropFirst(), [["--remove-source", "email"], ["--enabled=false"], ["--model=m"], ["--on-battery=true"]])
        XCTAssertNil(model.confirmation)
    }

    func testAsksBeforeWaitingWorkGoesToTheCloudAndCancelChangesNothing() async throws {
        for change in [LocalOnlyChange.enabled(false), .source("slack", false)] {
            cli.answer("status", status())
            cli.answer("set", asks(2))
            let model = await makeModel()
            let before = cli.sets.count
            await model.change(change)
            let asked = try XCTUnwrap(model.confirmation)
            XCTAssertEqual(asked.waiting, 2)
            XCTAssertEqual(model.status?.enabled, true, "nothing was written")
            XCTAssertEqual(saves, 0)

            model.confirmation = nil // Cancel
            await model.refresh()
            XCTAssertEqual(cli.sets.count, before + 1, "Cancel writes nothing")
            XCTAssertEqual(model.status?.sources, ["slack"])
        }
    }

    func testTurnOffSaysHowMuchWasAskedAboutAndAsksAgainForMore() async throws {
        cli.answer("status", status())
        cli.answer("set", asks(1), asks(3), saved)
        let model = await makeModel()
        await model.change(.enabled(false))
        await model.confirm(try XCTUnwrap(model.confirmation))
        XCTAssertEqual(model.confirmation?.waiting, 3, "more waits than the owner was asked about")
        XCTAssertEqual(saves, 0)
        await model.confirm(try XCTUnwrap(model.confirmation))
        XCTAssertNil(model.confirmation)
        XCTAssertEqual(saves, 1)
        XCTAssertEqual(cli.sets, [["--enabled=false"], ["--enabled=false", "--confirm-waiting", "1"], ["--enabled=false", "--confirm-waiting", "3"]])
    }

    func testAFailedWriteShowsTheSavedStateAndTheReason() async {
        cli.answer("status", status(sources: ["slack"]))
        cli.fail("set", stderr: "note\nError: Choose a local model first\n")
        let model = await makeModel()
        await model.change(.source("email", true))
        XCTAssertEqual(model.status?.sources, ["slack"])
        XCTAssertEqual(model.errorLine, "Choose a local model first")
        XCTAssertEqual(saves, 0)
        cli.answer("set", saved)
        await model.change(.source("email", true))
        XCTAssertNil(model.errorLine)
    }

    func testAStatusThatCannotBeReadClaimsNothing() async {
        cli.answer("status", status())
        let model = await makeModel()
        cli.fail("status", stderr: "Error: no such file\n")
        await model.refresh()
        XCTAssertNil(model.status)
        XCTAssertEqual(model.errorLine, "no such file")
    }

    func testASecondClickDuringAWriteIsNotTaken() async {
        cli.answer("status", status())
        cli.answer("set", saved)
        let model = await makeModel()
        cli.hold("set")
        let first = Task { await model.change(.enabled(false)) }
        await cli.untilCalled("set")
        XCTAssertTrue(model.isSaving)
        await model.change(.enabled(true))
        cli.release("set")
        await first.value
        XCTAssertEqual(cli.sets, [["--enabled=false"]])
        XCTAssertFalse(model.isSaving)
    }

    func testAReadOvertakenByAWriteIsDropped() async {
        cli.answer("status", status(), status("server_down", "stale"), status("off", "", enabled: false))
        cli.answer("set", saved)
        let model = await makeModel()
        cli.hold("status")
        let slow = Task { await model.refresh() }
        await cli.untilCalled("status", times: 2)
        let write = Task { await model.change(.enabled(false)) }
        await cli.untilCalled("status", times: 3)
        cli.release("status")
        await slow.value
        await write.value
        XCTAssertEqual(model.status?.state, "off")
    }

    func testTheTypedServerIsSavedOnceAndGoesWithTheNextChange() async {
        cli.answer("status", status())
        cli.answer("set", saved)
        let model = await makeModel()
        model.serverDraft = "http://localhost:11434"
        await model.commitServer()
        XCTAssertEqual(cli.sets, [], "the saved address")
        XCTAssertNil(model.serverDraft)

        model.serverDraft = " http://127.0.0.1:1 "
        await model.commitServer()
        XCTAssertNil(model.serverDraft)
        model.serverDraft = "http://127.0.0.1:2"
        await model.change(.enabled(true))
        XCTAssertEqual(cli.sets, [["--server=http://127.0.0.1:1"], ["--enabled=true", "--server=http://127.0.0.1:2"]])
    }

    func testARefusedServerStaysTypedAndDoesNotHoldUpTurningOff() async {
        cli.answer("status", status())
        cli.fail("set", stderr: "Error: The server http://192.0.2.1:1 isn't on this Mac\n")
        let model = await makeModel()
        model.serverDraft = "http://192.0.2.1:1"
        await model.commitServer()
        XCTAssertEqual(model.serverDraft, "http://192.0.2.1:1")
        XCTAssertEqual(model.errorLine, "The server http://192.0.2.1:1 isn't on this Mac")
        cli.answer("set", saved)
        await model.change(.enabled(false))
        XCTAssertEqual(cli.sets.last, ["--enabled=false"])
    }

    func testATestIsTheOwnersAndItsFailureLastsAsLongAsTheState() async {
        cli.answer("status", status("server_down", "Local server isn't running · work has been waiting since 14:20"))
        cli.answer("test", #"{"ok":false,"text":"Local server isn't running","context_tokens":0}"#)
        let model = await makeModel()
        await model.test()
        XCTAssertEqual(cli.modelOrigins, [.owner])
        XCTAssertEqual(model.line.text, "Local server isn't running")
        cli.answer("status", status())
        await model.refresh()
        XCTAssertEqual(model.line.text, "Ready")
    }

    func testATestOfOlderSettingsIsDropped() async {
        cli.answer("status", status())
        cli.answer("set", saved)
        cli.answer("test", #"{"ok":false,"text":"Model isn't installed","context_tokens":0}"#)
        let model = await makeModel()
        cli.hold("test")
        let test = Task { await model.test() }
        await cli.untilCalled("test")
        XCTAssertTrue(model.isTesting)
        await model.change(.model("other"))
        cli.release("test")
        await test.value
        XCTAssertEqual(model.line.text, "Ready")
        XCTAssertFalse(model.isTesting)
    }

    // MARK: What may be changed

    func testTheSwitchCannotGoOnWithoutAModel() {
        var off = LocalOnlyStatus(state: "off", text: "", enabled: false)
        XCTAssertFalse(off.allows(.enabled(true)))
        XCTAssertTrue(off.allows(.model("m")))
        XCTAssertTrue(off.allows(.server("http://localhost:1")))
        XCTAssertFalse(off.allows(.source("slack", true)))
        off.model = "m"
        XCTAssertTrue(off.allows(.enabled(true)))
        XCTAssertEqual(off.modelChoices, ["m"], "a model that is not installed is still shown")
    }

    func testAForbiddingPolicyLeavesOnlyTurningOff() {
        let on = LocalOnlyStatus(state: "policy", text: "", sources: ["slack"], model: "m", allowed: false)
        XCTAssertFalse(on.isLocked)
        for change in [LocalOnlyChange.enabled(false), .source("slack", false), .onBattery(false)] { XCTAssertTrue(on.allows(change)) }
        for change in [LocalOnlyChange.enabled(true), .source("email", true), .onBattery(true), .model("x"), .server("")] {
            XCTAssertFalse(on.allows(change), "\(change)")
        }
        XCTAssertTrue(LocalOnlyStatus(state: "managed", text: "", enabled: false, model: "m", allowed: false).isLocked)
    }

    func testOneSkippedItem() {
        XCTAssertEqual(LocalOnlyStatus(state: "ready", text: "", skippedWeek: 1).skippedLine, "1 item skipped this week")
        XCTAssertNil(LocalOnlyStatus(state: "ready", text: "").skippedLine)
    }
}

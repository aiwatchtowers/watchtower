import Foundation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class LocalOnlySettingsModelTests: XCTestCase {
    private let cli = LocalOnlyCLI()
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
        await model.opened()
        return model
    }

    func testReadsTheStatusOfTheGivenConfig() async {
        cli.answer("status", status(skipped: 3))
        let model = await makeModel()
        XCTAssertEqual(cli.calls, [["--config", "/c.yaml", "ai", "local", "status", "--json"]])
        XCTAssertEqual(model.status?.text, "Ready")
        XCTAssertEqual(model.status?.isReady, true)
        XCTAssertEqual(model.status?.skippedLine, "3 items skipped this week")
    }

    /// Go sends `waiting_text` only with the state "ready", and `work_error`
    /// when the waiting work could not be read.
    func testShowsSinceWhenWorkWaitsAndWhyItCannotBeRead() async {
        cli.answer("status", status().replacingOccurrences(
            of: #""work_error":"""#, with: #""work_error":"disk I/O error","waiting_text":"work has been waiting since 14:20""#))
        let model = await makeModel()
        XCTAssertEqual(model.status?.line, "Ready · work has been waiting since 14:20")
        XCTAssertEqual(model.status?.workErrorLine, "Waiting work can't be read: disk I/O error")

        cli.answer("status", status())
        await model.refresh()
        XCTAssertEqual(model.status?.line, "Ready")
        XCTAssertNil(model.status?.workErrorLine)

        let off = LocalOnlyStatus(state: "off", text: "", enabled: false, workError: "disk I/O error")
        XCTAssertNil(off.workErrorLine, "nothing waits for the local model")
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

    func testTheTypedServerIsSavedOnceAndBeforeTheNextChange() async {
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
        XCTAssertEqual(cli.sets, [["--server=http://127.0.0.1:1"], ["--server=http://127.0.0.1:2"], ["--enabled=true"]])
        XCTAssertNil(model.serverDraft)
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

    func testARefusedServerDoesNotBlockOtherChanges() async {
        cli.answer("status", status())
        cli.answer("set", saved)
        cli.refuseServer("The server http://192.0.2.1:1 isn't on this Mac")
        let model = await makeModel()
        model.serverDraft = "http://192.0.2.1:1"
        await model.change(.source("email", true))
        XCTAssertEqual(cli.sets, [["--server=http://192.0.2.1:1"], ["--add-source", "email"]])
        XCTAssertEqual(saves, 1)
        XCTAssertEqual(model.errorLine, "The server http://192.0.2.1:1 isn't on this Mac")
        XCTAssertEqual(model.serverDraft, "http://192.0.2.1:1")
        XCTAssertFalse(model.isSaving)
    }

    /// A refused address in the field always has its reason under it.
    func testARefusedServersReasonStaysAsLongAsTheAddress() async {
        let reason = "The server http://192.0.2.1:1 isn't on this Mac"
        cli.answer("status", status())
        cli.answer("set", saved)
        cli.refuseServer(reason)
        let model = await makeModel()
        model.serverDraft = "http://192.0.2.1:1"
        await model.commitServer()
        await model.refresh()
        XCTAssertEqual(model.errorLine, reason, "the app became active")
        await model.change(.enabled(false))
        XCTAssertEqual(model.errorLine, reason, "another change was saved")

        cli.fail("status", stderr: "Error: no such file\n")
        await model.refresh()
        XCTAssertEqual(model.errorLine, "no such file")
        cli.answer("status", status())
        await model.refresh()
        XCTAssertEqual(model.errorLine, reason, "the state is read again")

        model.serverDraft = "http://localhost:11434"
        await model.commitServer()
        XCTAssertNil(model.serverDraft)
        XCTAssertNil(model.errorLine, "the saved address again")
    }

    func testARefusalIsNotShownForAnotherAddress() async {
        let reason = "The server http://192.0.2.1:1 isn't on this Mac"
        cli.answer("status", status())
        cli.refuseServer(reason)
        let model = await makeModel()
        model.serverDraft = "http://192.0.2.1:1 "
        await model.commitServer()
        model.serverDraft = "http://192.0.2.2:1"
        await model.refresh()
        XCTAssertNil(model.errorLine, "this one was not tried yet")
        model.serverDraft = "http://192.0.2.1:1"
        await model.refresh()
        XCTAssertEqual(model.errorLine, reason)
    }

    func testClosingDropsARefusedServerAndItsReason() async {
        cli.answer("status", status())
        cli.refuseServer("The server http://192.0.2.1:1 isn't on this Mac")
        let model = await makeModel()
        model.serverDraft = "http://192.0.2.1:1"
        await model.commitServer()
        model.closed()
        XCTAssertNil(model.serverDraft)
        XCTAssertNil(model.errorLine)
        await model.opened()
        XCTAssertNil(model.serverDraft)
        XCTAssertNil(model.errorLine)
    }

    // MARK: Test

    private let failed = #"{"ok":false,"text":"Local server isn't running","context_tokens":0}"#
    private let passed = #"{"ok":true,"text":"Ready","context_tokens":32768}"#

    func testATestIsTheOwnersAndHasALimit() async {
        cli.answer("status", status())
        cli.answer("test", passed)
        let model = await makeModel()
        await model.test()
        XCTAssertEqual(cli.modelOrigins, [.owner])
        XCTAssertEqual(cli.timeouts, [330], "a little over the CLI's own 5 minutes")
        XCTAssertNil(model.testFailure)
    }

    func testAFailedTestIsALineOfItsOwnUntilTheNextStatus() async {
        cli.answer("status", status())
        cli.answer("set", saved)
        cli.answer("test", failed)
        let model = await makeModel()
        await model.test()
        XCTAssertEqual(model.testFailure, "Local server isn't running")
        XCTAssertEqual(model.status?.text, "Ready")
        await model.refresh()
        XCTAssertNil(model.testFailure, "the same state, read again")

        await model.test()
        XCTAssertNotNil(model.testFailure)
        await model.change(.onBattery(true))
        XCTAssertNil(model.testFailure)

        await model.test()
        XCTAssertNotNil(model.testFailure)
        cli.answer("test", passed)
        await model.test()
        XCTAssertNil(model.testFailure)
    }

    func testAFailedTestNeverReplacesTheReasonAndTheWaitingTime() async {
        let line = "Local server isn't running · work has been waiting since 14:20"
        cli.answer("status", status("server_down", line))
        cli.answer("test", failed)
        let model = await makeModel()
        await model.test()
        XCTAssertEqual(model.status?.text, line)
        XCTAssertNil(model.testFailure, "the status says the same already")
    }

    func testATestUsesTheAddressTheFieldShows() async {
        cli.answer("status", status())
        cli.answer("set", saved)
        cli.answer("test", passed)
        let model = await makeModel()
        model.serverDraft = "http://127.0.0.1:2"
        await model.test()
        XCTAssertEqual(cli.calls.map { $0[4] }, ["status", "set", "status", "test", "status"])

        cli.refuseServer("The server http://192.0.2.1:1 isn't on this Mac")
        model.serverDraft = "http://192.0.2.1:1"
        await model.test()
        XCTAssertEqual(cli.modelOrigins.count, 1, "never an address the owner does not see")
        XCTAssertEqual(model.errorLine, "The server http://192.0.2.1:1 isn't on this Mac")
        XCTAssertFalse(model.isTesting)
    }

    func testClosingEndsATestAndASecondPressStartsNone() async {
        cli.answer("status", status())
        let model = await makeModel()
        cli.hold("test")
        let test = Task { await model.test() }
        await cli.untilCalled("test")
        await model.test()
        XCTAssertEqual(cli.modelOrigins.count, 1)
        model.closed()
        await test.value // the held call ends only by being cancelled
        XCTAssertFalse(model.isTesting)
        XCTAssertNil(model.testFailure)
        XCTAssertNil(model.errorLine)
    }

    /// With the real runner and a child that would never end by itself. That
    /// the CLI ends on this signal: `TestAILocalTest_ProcessEndsWhenTheSettingsClose`
    /// in Go.
    func testClosingEndsTheTestsRealProcess() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("local-only-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let started = directory.appendingPathComponent("started").path
        let never = directory.appendingPathComponent("never").path
        XCTAssertEqual(mkfifo(started, 0o600), 0)
        XCTAssertEqual(mkfifo(never, 0o600), 0)
        // $5 is the verb. Only shell builtins run, so the child has no children.
        let stub = directory.appendingPathComponent("watchtower").path
        let script = """
        #!/bin/sh
        if [ "$5" = test ]; then echo $$ > '\(started)'; read -r line < '\(never)'; exit; fi
        printf '%s' '\(status())'
        """
        XCTAssertTrue(FileManager.default.createFile(atPath: stub, contents: Data(script.utf8), attributes: [.posixPermissions: 0o700]))

        let model = LocalOnlySettingsModel(makeRunner: { ProcessCLIRunner(binaryPath: stub) }, configPath: { "/c.yaml" })
        await model.opened()
        XCTAssertEqual(model.status?.text, "Ready")
        // Open for both, so neither side waits for the other to open.
        let reader = open(started, O_RDWR | O_CLOEXEC)
        defer { close(reader) }
        let test = Task { await model.test() }
        let line = await ProcessPipes.offPool { () -> String in
            var ready = pollfd(fd: reader, events: Int16(POLLIN), revents: 0)
            var bytes = [UInt8](repeating: 0, count: 32)
            guard poll(&ready, 1, 30_000) == 1 else { return "" }
            let count = read(reader, &bytes, bytes.count)
            return String(bytes: bytes.prefix(max(0, count)), encoding: .utf8) ?? ""
        }
        let child = Int32(line.trimmingCharacters(in: .whitespacesAndNewlines)) ?? 0
        defer { if child > 0, kill(child, 0) == 0 { kill(child, SIGKILL) } }
        XCTAssertGreaterThan(child, 0, "the test's process did not start")
        XCTAssertTrue(model.isTesting)
        // Without it a child that is not ended would run until the test's limit.
        let overdue = Task { () -> Bool in
            try await Task.sleep(for: .seconds(10))
            if child > 0 { kill(child, SIGKILL) }
            return true
        }
        model.closed()
        await test.value
        overdue.cancel()
        let wasKilled = (try? await overdue.value) ?? false
        XCTAssertFalse(wasKilled, "closing did not end the process")
        XCTAssertFalse(model.isTesting)
        if child > 0 { XCTAssertEqual(kill(child, 0), -1, "the process is gone") }
    }

    // MARK: Closing with a question open

    func testClosingDropsTheQuestion() async {
        cli.answer("status", status())
        cli.answer("set", asks(2))
        let model = await makeModel()
        await model.change(.enabled(false))
        XCTAssertNotNil(model.confirmation)
        model.closed()
        XCTAssertNil(model.confirmation)
        await model.opened()
        XCTAssertNil(model.confirmation)
        XCTAssertEqual(cli.sets, [["--enabled=false"]], "nothing was confirmed")
        XCTAssertEqual(model.status?.enabled, true)
    }

    func testAQuestionThatComesAfterClosingIsDropped() async {
        cli.answer("status", status())
        cli.answer("set", asks(2))
        let model = await makeModel()
        cli.hold("set")
        let change = Task { await model.change(.enabled(false)) }
        await cli.untilCalled("set")
        model.closed()
        cli.release("set")
        await change.value
        XCTAssertNil(model.confirmation)
        XCTAssertEqual(saves, 0)
    }

    // MARK: Damaged settings

    /// The CLI takes only a call that says on or off, and the screen shows the
    /// switch on: every other change keeps it on.
    func testAChangeOfDamagedSettingsSaysTheSwitchIsOn() async {
        cli.answer("status", status("settings_unread", "Watchtower's settings can't be read."))
        cli.answer("set", saved)
        let model = await makeModel()
        for change in [LocalOnlyChange.model("m"), .source("email", false), .enabled(false)] { await model.change(change) }
        XCTAssertEqual(cli.sets, [["--enabled=true", "--model=m"], ["--enabled=true", "--remove-source", "email"], ["--enabled=false"]])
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
        XCTAssertNil(model.testFailure)
        XCTAssertFalse(model.isTesting)
    }

    /// Damaged settings take an address only once a model is chosen, so the
    /// chosen model goes first: no refusal is left on screen, and the typed
    /// address is saved too.
    func testTheFirstModelIsSavedBeforeATypedServer() async {
        cli.answer("status", status("settings_unread", "").replacingOccurrences(of: #""model":"qwen:latest""#, with: #""model":"""#))
        cli.fail("set", stderr: "Error: Choose a local model first\n")
        let model = await makeModel()
        model.serverDraft = "http://127.0.0.1:2"
        await model.commitServer()
        XCTAssertEqual(model.errorLine, "Choose a local model first")

        cli.answer("set", saved)
        await model.change(.model("m"))
        XCTAssertEqual(cli.sets.dropFirst(), [["--enabled=true", "--model=m"], ["--enabled=true", "--server=http://127.0.0.1:2"]])
        XCTAssertNil(model.errorLine)
        XCTAssertNil(model.serverDraft)
    }

    // MARK: What may be changed

    /// The status names these controls as the way to repair the settings.
    func testDamagedSettingsCanBeChangedUnlessForbidden() {
        var damaged = LocalOnlyStatus(state: "settings_unread", text: "", sources: ["slack"], model: "m")
        let changes: [LocalOnlyChange] = [
            .source("slack", false), .source("email", true), .model("x"), .server("http://127.0.0.1:1"), .onBattery(true), .onBattery(false)
        ]
        for change in changes { XCTAssertTrue(damaged.allows(change), "\(change)") }
        damaged.model = ""
        XCTAssertTrue(damaged.allows(.model("x")))
        XCTAssertTrue(damaged.allows(.enabled(false)))
        damaged.allowed = false
        for change in changes { XCTAssertFalse(damaged.allows(change), "the CLI takes only off: \(change)") }
        XCTAssertTrue(damaged.allows(.enabled(false)))
    }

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

    /// The model, the server and the battery can be set before the switch
    /// goes on; the sources wait for it (spec section 6).
    func testTheBatteryCanBeSetWithTheSwitchOff() async {
        for model in ["", "m"] {
            let off = LocalOnlyStatus(state: "off", text: "", enabled: false, model: model)
            for change in [LocalOnlyChange.onBattery(true), .onBattery(false), .model("x"), .server("http://localhost:1")] {
                XCTAssertTrue(off.allows(change), "\(change)")
            }
            XCTAssertFalse(off.allows(.source("slack", true)))
        }
        let managed = LocalOnlyStatus(state: "managed", text: "", enabled: false, model: "m", allowed: false)
        for change in [LocalOnlyChange.onBattery(true), .onBattery(false)] { XCTAssertFalse(managed.allows(change), "\(change)") }

        cli.answer("status", status("off", "", enabled: false, sources: []))
        cli.answer("set", saved)
        let model = await makeModel()
        await model.change(.onBattery(true))
        XCTAssertEqual(cli.sets, [["--on-battery=true"]], "the switch is not touched")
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

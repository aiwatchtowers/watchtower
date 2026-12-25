import Foundation
import Observation
import XCTest
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The download worker, played by hand.
@MainActor
@Observable
private final class FakePuller: LocalModelPulling {
    private(set) var started: [String] = []
    private(set) var stops = 0
    /// False: the process takes its time after a stop.
    @ObservationIgnored var endsAtOnce = true
    @ObservationIgnored private var output: AsyncThrowingStream<PullLine, Error>.Continuation?

    func start(model: String) -> AsyncThrowingStream<PullLine, Error> {
        let (stream, continuation) = AsyncThrowingStream<PullLine, Error>.makeStream()
        output = continuation
        started.append(model)
        return stream
    }

    func stop() {
        stops += 1
        if endsAtOnce { end("") }
    }

    func send(_ state: String, done: Int64 = 0, total: Int64 = 0, error: String = "", kind: String = "") {
        output?.yield(PullLine(
            id: "0123456789abcdef", model: started.last ?? "", state: state, done: done, total: total, error: error, errorKind: kind))
    }

    /// `text`: what the ended process said on stderr; nil for exit 0.
    func end(_ text: String? = nil) {
        output?.finish(throwing: text.map(LocalModelPullEnded.init))
    }

    func finish(_ state: String, error: String = "", kind: String = "") {
        send(state, error: error, kind: kind)
        end(state == "done" ? nil : "")
    }
}

@MainActor
@Observable
private final class FakeOllamaApp: OllamaAppProviding {
    var isInstalled = true
    var opens = true
    /// macOS keeps the call, as while it verifies a new app.
    var isHeld = false
    private(set) var openCount = 0
    private var held: [CheckedContinuation<Void, Never>] = []

    func open() async -> Bool {
        openCount += 1
        if isHeld { await withCheckedContinuation { held.append($0) } }
        return opens
    }

    func release() {
        isHeld = false
        held.forEach { $0.resume() }
        held = []
    }

    func openSite() {}
}

/// Every wait between two looks lasts until `tick`.
@MainActor
@Observable
private final class FakeSleep {
    private(set) var asked: [Duration] = []
    @ObservationIgnored private var wake: AsyncStream<Void>.Continuation?

    func sleep(_ duration: Duration) async throws {
        let (stream, continuation) = AsyncStream<Void>.makeStream()
        wake = continuation
        asked.append(duration)
        for await _ in stream { break }
        try Task.checkCancellation()
    }

    func tick() { wake?.yield() }
}

@MainActor
final class LocalModelSetupTests: XCTestCase {
    private let muse = "muse-glimmer-1.5:30b"
    private let qwen = "qwen4:35b-a3b-nvfp4"
    private let cli = LocalOnlyCLI()
    private let puller = FakePuller()
    private let ollama = FakeOllamaApp()
    private let naps = FakeSleep()
    private var clock = Date(timeIntervalSince1970: 1_800_000_000)
    private var saves = 0
    private var setup: LocalModelSetup! // swiftlint:disable:this implicitly_unwrapped_optional

    override func setUp() async throws {
        let cli = cli
        let naps = naps
        let countSave: () -> Void = { [weak self] in self?.saves += 1 }
        setup = LocalModelSetup(
            makeRunner: { cli }, configPath: { "/c.yaml" }, puller: puller, ollama: ollama,
            now: { [weak self] in self?.clock ?? .distantPast }, sleep: { try await naps.sleep($0) }, onSaved: countSave
        )
        cli.answer("status", status())
        cli.answer("models", models())
        cli.answer("test", passed)
        cli.answer("set", saved)
    }

    override func tearDown() async throws {
        setup.cancel()
        setup.sheetClosed()
        ollama.release()
    }

    // MARK: Answers

    private let passed = #"{"ok":true,"text":"Ready","context_tokens":32768,"reason":""}"#
    private let saved = #"{"saved":true,"needs_confirmation":false,"waiting":0}"#

    private func failedTest(_ reason: String, _ text: String) -> String {
        #"{"ok":false,"text":"\#(text)","context_tokens":0,"reason":"\#(reason)"}"#
    }

    private func status(
        _ state: String = "off", text: String = "", allowed: Bool = true, broken: Bool = false, installed: [String] = [], download: String = "null"
    ) -> String {
        let list = installed.map { "\"\($0)\"" }.joined(separator: ",")
        return """
        {"state":"\(state)","text":"\(text)","skipped_week":0,"models":[\(list)],"enabled":false,"sources":[],"model":"old:latest",
         "server":"","on_battery":false,"allowed":\(allowed),"file_broken":\(broken),"download":\(download)}
        """
    }

    private func download(_ state: String, kind: String = "", error: String = "") -> String {
        """
        {"id":"0123456789abcdef","model":"\(muse)","name":"Muse Glimmer 1.5","state":"\(state)","done":8200000000,"total":19000000000,
         "error":"\(error)","error_kind":"\(kind)"}
        """
    }

    private func models(
        _ answer: String = "ready",
        text: String = "",
        memory: Int = 64,
        disk: Bool = true,
        installed: Bool = false,
        old: Bool = false,
        allowed: Bool = true,
        other: Bool = false
    ) -> String {
        func model(_ name: String, _ tag: String, needs: Int, installed: Bool, old: Bool, first: Bool) -> String {
            """
            {"name":"\(name)","tag":"\(tag)","line":"","download_gb":19,"min_memory_gb":\(needs),"min_ollama":"0.40.25","needs_free_gb":29,
             "installed":\(installed),"fits_memory":\(memory >= needs),"fits_disk":\(disk),"needs_newer_ollama":\(old),
             "recommended":\(first && memory >= needs)}
            """
        }
        return """
        {"models":[\(model("Muse Glimmer 1.5", muse, needs: 48, installed: installed, old: old, first: true)),
         \(model("Qwen 4 35B", qwen, needs: 64, installed: false, old: false, first: false))],
         "ollama":"\(answer)","ollama_text":"\(text)","other_program":\(other),"version":"0.40.10","server":"http://127.0.0.1:11434","memory_gb":\(memory),
         "free_gb":100,"allowed":\(allowed)}
        """
    }

    // MARK: Helpers

    /// Every command so far without its fixed part.
    private var commands: [String] {
        cli.calls.map { ($0.dropFirst(4).filter { $0 != "--json" }).joined(separator: " ") }
    }

    /// A look asks for `status` and `models` at the same time, so their order
    /// within a row of the two does not count.
    private func assertCommands(_ expected: [String], _ message: String = "", file: StaticString = #filePath, line: UInt = #line) {
        func ordered(_ list: [String]) -> [String] {
            list.reduce(into: [[String]]()) { rows, command in
                let isRead = command == "status" || command == "models"
                if isRead, let last = rows.last?.last, last == "status" || last == "models" {
                    rows[rows.count - 1].append(command)
                } else {
                    rows.append([command])
                }
            }
            .flatMap { $0.sorted() }
        }
        XCTAssertEqual(ordered(commands), ordered(expected), message, file: file, line: line)
    }

    private func until(_ step: LocalModelSetup.Step?) async {
        await untilObserved { [setup] in setup?.step == step }
    }

    private func open(_ step: LocalModelSetup.Step) async {
        setup.open()
        await until(step)
    }

    /// The sheet with a download under way, its first line shown.
    private func openDownloading() async {
        await open(.choose)
        setup.startDownload()
        await untilObserved { [puller] in puller.started.count == 1 }
        puller.send("running", done: 8_200_000_000, total: 19_000_000_000)
        await untilObserved { [setup] in setup?.progress?.percent == 43 }
    }

    /// One more look, up to the next wait or to another step.
    private func tick() async {
        let before = naps.asked.count
        let step = setup.step
        naps.tick()
        await untilObserved { [naps, setup] in naps.asked.count > before || setup?.step != step }
    }

    private let look = ["status", "models"]

    // MARK: Steps

    /// One case per step that the first look can end at, with every command.
    func testEveryStepOfTheFirstLook() async {
        let unread = "Watchtower's settings can't be read. Open config.yaml and correct it."
        let cases: [(String, String, Bool, LocalModelSetup.Step)] = [
            (status(allowed: false), models(allowed: false), true, .forbidden),
            (status("settings_unread", text: unread), models(), true, .settingsUnread(unread)),
            (status(text: unread, broken: true), models(), true, .settingsUnread(unread)),
            (status(), models("refused", memory: 32), true, .tooLittleMemory),
            (status(), models("elsewhere"), true, .otherComputer),
            (status(), models("refused"), false, .notFound),
            (status(), models("refused"), true, .notRunning),
            (status(), models("slow", text: "Local server is slow to answer"), true, .noValidAnswer("Local server is slow to answer")),
            (status(), models("invalid", text: "Local server gives no valid answer"), true, .noValidAnswer("Local server gives no valid answer")),
            (status(), models(), true, .choose)
        ]
        for (status, models, isInstalled, step) in cases {
            cli.answer("status", status)
            cli.answer("models", models)
            ollama.isInstalled = isInstalled
            setup.open()
            await untilObserved { [setup] in setup?.step != nil }
            XCTAssertEqual(setup.step, step)
            XCTAssertNil(setup.row, "\(step)")
            let work = setup.work
            setup.sheetClosed()
            XCTAssertNil(setup.step, "\(step)")
            naps.tick() // ends a wait that the closing did not
            await work?.value
        }
        assertCommands(cases.flatMap { _ in look })
        XCTAssertEqual(puller.started, [])
    }

    /// What the settings say does not wait for a server that hangs.
    func testTheSettingsAnswerWhileTheModelsHang() async {
        for (status, step) in [
            (status(allowed: false), LocalModelSetup.Step.forbidden),
            (status("settings_unread", text: "unread"), .settingsUnread("unread")),
            (status(download: download("stopped")), .stopped)
        ] {
            cli.answer("status", status)
            cli.hold("models")
            var isLate = false
            let limit = Task { [cli] in
                try await Task.sleep(for: .seconds(5))
                isLate = true
                cli.release("models")
            }
            setup.open()
            await untilObserved { [setup] in setup?.step != nil }
            limit.cancel()
            XCTAssertFalse(isLate, "\(step) waited for the models")
            XCTAssertEqual(setup.step, step)
            let work = setup.work
            setup.cancel()
            await work?.value
            await setup.puttingAway?.value
        }
    }

    func testTheWholeWay() async {
        await open(.choose)
        XCTAssertEqual(setup.chosen, .init(tag: muse, name: "Muse Glimmer 1.5"))
        cli.hold("test")
        setup.startDownload()
        XCTAssertEqual(setup.step, .downloading, "at once, so a second press starts nothing")
        setup.startDownload()
        await untilObserved { [puller] in puller.started.count == 1 }
        puller.finish("done")
        await until(.testing)
        XCTAssertEqual(setup.row, .testing)
        await cli.untilCalled("test")
        cli.release("test")
        await until(.ready)
        XCTAssertNil(setup.row)
        assertCommands(look + ["status", "test --model=\(muse)", "status", "set --model=\(muse)"])
        XCTAssertEqual(cli.modelOrigins, [.owner])
        XCTAssertEqual(puller.started, [muse])
        XCTAssertEqual(saves, 1)
        setup.sheetClosed()
        XCTAssertNil(setup.step)
    }

    func testAnotherModelIsChosenOnlyIfItFits() async {
        cli.answer("models", models(memory: 48))
        await open(.choose)
        setup.choose(qwen)
        XCTAssertEqual(setup.chosen?.tag, muse)
        setup.sheetClosed()

        cli.answer("models", models())
        await open(.choose)
        setup.choose(qwen)
        XCTAssertEqual(setup.chosen?.tag, qwen)
        setup.startDownload()
        await untilObserved { [puller] in !puller.started.isEmpty }
        XCTAssertEqual(puller.started, [qwen])
    }

    func testTooLittleDiskStartsNothingUntilItIsCheckedAgain() async {
        cli.answer("models", models(disk: false))
        await open(.choose)
        setup.startDownload()
        XCTAssertEqual(setup.step, .choose)
        cli.answer("models", models())
        setup.retry()
        XCTAssertTrue(setup.isLooking)
        await untilObserved { [setup] in setup?.isLooking == false }
        XCTAssertEqual(setup.step, .choose)
        XCTAssertEqual(setup.list?.models.first?.fitsDisk, true)
        assertCommands(look + look)
    }

    func testAFailedLookSaysWhy() async {
        cli.fail("status", stderr: "Error: no such file\n")
        await open(.settingsUnread("no such file"))
        cli.answer("status", status())
        setup.retry()
        await until(.choose)
    }

    // MARK: Waiting for Ollama

    func testNotFoundLooksUntilTheServerRuns() async {
        ollama.isInstalled = false
        cli.answer("models", models("refused"))
        await open(.notFound)
        await untilObserved { [naps] in naps.asked.count == 1 }
        XCTAssertEqual(naps.asked, [.seconds(2)])
        ollama.isInstalled = true
        await tick()
        XCTAssertEqual(setup.step, .notFound, "installed, not opened yet: the screen says to open it")
        cli.answer("models", models())
        naps.tick()
        await until(.choose)
        assertCommands(look + ["models", "models"])
    }

    func testOpenOllamaDidNotStartAndIsStillLookedFor() async {
        cli.answer("models", models("refused"))
        await open(.notRunning)
        XCTAssertEqual(naps.asked, [], "nothing polls before the press")
        setup.openOllama()
        XCTAssertTrue(setup.isOpeningOllama)
        await untilObserved { [naps] in naps.asked.count == 1 }
        clock += 29
        cli.answer("models", models("invalid", text: "Local server gives no valid answer"))
        await tick()
        XCTAssertEqual(setup.step, .notRunning, "it may still be starting")
        clock += 1
        cli.answer("models", models("refused"))
        await tick()
        XCTAssertEqual(setup.step, .didNotStart)
        XCTAssertFalse(setup.isOpeningOllama)

        setup.retry()
        XCTAssertEqual(setup.step, .notRunning)
        await untilObserved { [ollama, naps] in naps.asked.count == 4 && ollama.openCount == 2 }
        cli.answer("models", models())
        naps.tick()
        await until(.choose)
    }

    func testOllamaThatCannotBeOpenedDidNotStart() async {
        cli.answer("models", models("refused"))
        ollama.opens = false
        await open(.notRunning)
        setup.openOllama()
        await until(.didNotStart)
    }

    func testAnOpeningThatMacOSHoldsDidNotStartAfter30Seconds() async {
        cli.answer("models", models("refused"))
        ollama.isHeld = true
        ollama.opens = false
        await open(.notRunning)
        setup.openOllama()
        // Without polling beside it, the released call ends in `didNotStart`.
        let limit = Task { [ollama] in
            try await Task.sleep(for: .seconds(5))
            ollama.release()
        }
        await untilObserved { [naps] in naps.asked.count == 1 }
        limit.cancel()
        XCTAssertEqual(setup.step, .notRunning)
        clock += 30
        await tick()
        XCTAssertEqual(setup.step, .didNotStart)

        ollama.isHeld = false
        ollama.opens = true
        let polls = naps.asked.count
        setup.retry()
        await untilObserved { [naps, ollama] in naps.asked.count > polls && ollama.openCount == 2 }
        ollama.opens = false
        ollama.release()
        await tick()
        XCTAssertEqual(setup.step, .notRunning, "the late answer is about the first press")
        XCTAssertTrue(setup.isOpeningOllama)
        cli.answer("models", models())
        naps.tick()
        await until(.choose)
    }

    /// Opened by hand after 'not found' or 'did not start': its first answers
    /// may be slow or unusable.
    func testAStartingOllamaMayAnswerBadlyFor30Seconds() async {
        ollama.isInstalled = false
        cli.answer("models", models("refused"))
        await open(.notFound)
        await untilObserved { [naps] in naps.asked.count == 1 }
        clock += 600
        cli.answer("models", models("slow", text: "slow"))
        await tick()
        guard setup.step == .notFound else { return XCTFail("the first slow answer counted") }
        clock += 29
        cli.answer("models", models("invalid", text: "invalid"))
        await tick()
        guard setup.step == .notFound else { return XCTFail("29 seconds were too many") }
        cli.answer("models", models("refused"))
        await tick()
        clock += 5
        cli.answer("models", models("invalid", text: "invalid"))
        await tick()
        guard setup.step == .notFound else { return XCTFail("it stopped in between, so the time begins again") }
        clock += 30
        naps.tick()
        await until(.noValidAnswer("invalid"))
    }

    /// No waiting makes another program Ollama.
    func testAnotherProgramAtTheAddress() async {
        cli.answer("models", models("invalid", text: "invalid", other: true))
        setup.open()
        await untilObserved { [setup] in setup?.step != nil }
        XCTAssertEqual(setup.step, .otherProgram(server: "http://127.0.0.1:11434"))
        XCTAssertNil(setup.row)
        cli.answer("models", models("refused"))
        setup.retry()
        XCTAssertTrue(setup.isLooking)
        await until(.notRunning)
        setup.openOllama()
        await untilObserved { [naps] in naps.asked.count == 1 }
        cli.answer("models", models("invalid", text: "invalid", other: true))
        await tick()
        XCTAssertEqual(setup.step, .otherProgram(server: "http://127.0.0.1:11434"))
        XCTAssertFalse(setup.isOpeningOllama)
        XCTAssertEqual(LocalOnlyCopy.otherProgram(at: "http://127.0.0.1:11434"), "Another program answers at http://127.0.0.1:11434.")
    }

    func testAnOldOllamaIsWaitedForAndThenTheDownloadGoesOn() async {
        cli.answer("models", models(old: true))
        await open(.choose)
        setup.startDownload()
        await until(.updateOllama)
        XCTAssertEqual(puller.started, [])
        await untilObserved { [naps] in naps.asked.count == 1 }
        cli.answer("models", models("refused"))
        await tick()
        XCTAssertEqual(setup.step, .updateOllama, "it restarts")
        XCTAssertEqual(setup.list?.isReady, true, "the screen names the version it saw")
        cli.answer("models", models())
        naps.tick()
        await until(.downloading)
        await untilObserved { [puller] in puller.started.count == 1 }
        XCTAssertEqual(puller.started, [muse])
    }

    func testNoPollingWhileClosed() async {
        ollama.isInstalled = false
        cli.answer("models", models("refused"))
        await open(.notFound)
        await untilObserved { [naps] in naps.asked.count == 1 }
        let polling = setup.work
        setup.sheetClosed()
        naps.tick() // ends a wait that the closing did not
        await polling?.value
        assertCommands(look)
        XCTAssertNil(setup.step)
        XCTAssertNil(setup.row)
    }

    func testUseThisMacSavesTheDefaultAddressAndLooksAgain() async {
        cli.answer("models", models("elsewhere"))
        await open(.otherComputer)
        cli.fail("set", stderr: "Error: Couldn't save this setting.\n")
        setup.useThisMac()
        await until(.saveFailed(""))
        cli.answer("set", saved)
        cli.answer("models", models())
        setup.retry()
        await until(.choose)
        XCTAssertEqual(cli.sets, [["--server="], ["--server="]])
        XCTAssertEqual(saves, 1)
    }

    // MARK: Download

    func testDownloadSurvivesClosingTheSheet() async {
        await openDownloading()
        setup.sheetClosed()
        XCTAssertEqual(setup.row, .downloading(percent: 43))
        XCTAssertEqual(puller.stops, 0)
        setup.open()
        XCTAssertEqual(setup.step, .downloading, "straight to the step")
        setup.sheetClosed()
        puller.finish("done")
        await until(.ready)
        XCTAssertNil(setup.row)
        setup.open()
        XCTAssertEqual(setup.step, .ready)
        XCTAssertEqual(cli.sets, [["--model=\(muse)"]])
        XCTAssertEqual(commands.count, 6, "opening again asked nothing")
    }

    func testTheTimeLeftIsAMeanOfTheLast30Seconds() async {
        await openDownloading()
        func line(after seconds: TimeInterval, _ gigabytes: Double) async {
            clock += seconds
            let done = Int64(gigabytes * 1e9)
            puller.send("running", done: done, total: 19_000_000_000)
            await untilObserved { [setup] in setup?.progress?.done == done }
        }
        await line(after: 9, 8.3)
        XCTAssertNil(setup.progress?.minutesLeft, "less than 10 seconds of data")
        await line(after: 1, 8.7) // 0.05 GB a second
        XCTAssertEqual(setup.progress?.minutesLeft, 4)
        await line(after: 25, 9.0) // the first line is too old by now: 0.7 GB in 26 s
        XCTAssertEqual(setup.progress?.minutesLeft, 7)
        await line(after: 3_600, 9.1)
        XCTAssertNil(setup.progress?.minutesLeft, "the Mac slept")
        await line(after: 1, 2)
        XCTAssertNil(setup.progress?.minutesLeft, "it started over")
    }

    func testEveryEndOfADownload() async {
        let refusal = "Muse Glimmer 1.5 is already downloading"
        // `kind` "": no last line, the worker was killed or refused to begin.
        let cases: [(kind: String, text: String, step: LocalModelSetup.Step, row: LocalModelSetup.Row?)] = [
            ("offline", "dial tcp: no such host", .offline, .stopped),
            ("other", "no space left on device", .failed("no space left on device", fromOllama: true), .failed),
            ("stalled", "The download isn't moving", .failed("The download isn't moving", fromOllama: false), .failed),
            ("server", "Local server isn't running", .failed("Local server isn't running", fromOllama: false), .failed),
            ("policy", "Local AI is turned off by your organization", .forbidden, nil),
            ("", "", .stopped, .stopped),
            ("", refusal, .failed(refusal, fromOllama: false), .failed)
        ]
        for (index, (kind, text, step, row)) in cases.enumerated() {
            await open(.choose)
            setup.startDownload()
            await untilObserved { [puller] in puller.started.count == index + 1 }
            if kind.isEmpty { puller.end(text) } else { puller.finish("failed", error: text, kind: kind) }
            await setup.work?.value
            XCTAssertEqual(setup.step, step)
            XCTAssertEqual(setup.row, row, kind)
            setup.cancel()
            XCTAssertNil(setup.step)
            XCTAssertNil(setup.row)
        }
        XCTAssertEqual(cli.modelOrigins, [], "no test")
        XCTAssertEqual(cli.sets, [])
    }

    func testTryAgainGoesOnWithTheSameModel() async {
        await openDownloading()
        puller.finish("failed", error: "dial tcp: no such host", kind: "offline")
        await until(.offline)
        XCTAssertEqual(setup.progress?.percent, 43)
        setup.retry()
        XCTAssertEqual(setup.step, .downloading)
        XCTAssertEqual(setup.progress?.percent, 43)
        await untilObserved { [puller] in puller.started.count == 2 }
        XCTAssertEqual(puller.started, [muse, muse])
        assertCommands(look + ["status", "status"], "the settings are looked at before each download")
    }

    func testDamagedSettingsStartNoDownload() async {
        await open(.choose)
        cli.answer("status", status("settings_unread", text: "unread"))
        setup.startDownload()
        await untilObserved { [setup, puller] in setup?.step == .settingsUnread("unread") || !puller.started.isEmpty }
        XCTAssertEqual(setup.step, .settingsUnread("unread"))
        XCTAssertEqual(puller.started, [])
        XCTAssertNil(setup.row)
    }

    func testCancelDownloadStopsItAndShowsTheList() async {
        await openDownloading()
        cli.hold("pull")
        setup.cancelDownload()
        setup.cancelDownload()
        await cli.untilCalled("pull")
        XCTAssertTrue(setup.isCancelling)
        XCTAssertEqual(setup.step, .downloading)
        cli.release("pull")
        await until(.choose)
        XCTAssertFalse(setup.isCancelling)
        assertCommands(look + ["status", "pull --cancel"] + look)
        XCTAssertEqual(puller.stops, 1)
        XCTAssertEqual(cli.modelOrigins, [])
    }

    /// A worker writes its state down some time after it began. A cancel that
    /// came before that would find nothing, and the download would go on.
    func testCancelBeforeTheFirstLineWaitsForTheWorkersEnd() async throws {
        // Go's TestCancel_NoWorker reads the same words.
        let words = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent()
            .appendingPathComponent("internal/localsetup/testdata/nothing_to_cancel.txt")
        let nothingToCancel = try String(contentsOf: words, encoding: .utf8)
        await open(.choose)
        setup.startDownload()
        await untilObserved { [puller] in puller.started.count == 1 }
        puller.endsAtOnce = false
        cli.fail("pull", stderr: "Error: \(nothingToCancel)")
        setup.cancelDownload()
        await untilObserved { [naps, setup] in naps.asked.count == 1 || setup?.isCancelling == false }
        XCTAssertEqual(puller.stops, 1)
        XCTAssertFalse(commands.contains("pull --cancel"), "the worker still runs")
        XCTAssertTrue(setup.isCancelling)
        puller.end("")
        await untilObserved { [setup] in setup?.isCancelling == false }
        XCTAssertEqual(setup.step, .choose, "nothing to cancel is as good as cancelled")
        assertCommands(look + ["status", "pull --cancel"] + look)
        XCTAssertEqual(puller.started, [muse])
    }

    func testAWorkerThatDoesNotEndIsNotWaitedForForever() async {
        await openDownloading()
        puller.endsAtOnce = false
        setup.cancelDownload()
        await untilObserved { [naps, setup] in naps.asked.count == 1 || setup?.isCancelling == false }
        XCTAssertEqual(naps.asked, [.seconds(5)])
        naps.tick()
        await until(.choose)
        XCTAssertTrue(commands.contains("pull --cancel"))
    }

    /// Try Again after a stop: until the settings are looked at nothing runs,
    /// but the stopped download would come back with the next look.
    func testCancelBeforeTheDownloadBeginsPutsTheStoppedOneAway() async {
        await openDownloading()
        puller.end("")
        await until(.stopped)
        cli.answer("status", status(download: download("stopped")))
        cli.hold("status")
        setup.retry()
        await cli.untilCalled("status", times: 3)
        setup.cancelDownload()
        cli.release("status")
        await until(.choose)
        assertCommands(look + ["status", "status", "status", "pull --cancel"] + look)
        XCTAssertEqual(puller.started, [muse])
    }

    func testCancelledElsewhereGoesToTheList() async {
        await openDownloading()
        puller.finish("cancelled")
        await setup.work?.value
        XCTAssertEqual(setup.step, .choose)
        assertCommands(look + ["status"] + look, "no test")
        XCTAssertEqual(cli.sets, [])
    }

    func testDoneAfterCancelStartsNoTest() async {
        await openDownloading()
        puller.endsAtOnce = false
        cli.answer("models", models(installed: true))
        setup.cancelDownload()
        puller.finish("done")
        await untilObserved { [setup] in setup?.step == .choose || setup?.step == .ready }
        XCTAssertEqual(setup.step, .choose)
        XCTAssertEqual(setup.list?.models.first?.installed, true)
        XCTAssertEqual(cli.modelOrigins, [])
        XCTAssertEqual(cli.sets, [])
    }

    func testACancelThatFailsSaysWhy() async {
        await openDownloading()
        cli.fail("pull", stderr: "Error: no\n")
        setup.cancelDownload()
        await untilObserved { [setup] in setup?.isCancelling == false }
        guard setup.step == .cancelFailed("no") else { return XCTFail("\(String(describing: setup.step))") }
        XCTAssertEqual(setup.row, .cancelFailed)
        XCTAssertEqual(cli.timeouts, [15], "a suspended worker never ends")

        // Try Again repeats the cancel, not the download.
        cli.answer("pull", "{}")
        setup.retry()
        XCTAssertEqual(setup.step, .downloading)
        XCTAssertTrue(setup.isCancelling)
        setup.retry()
        await untilObserved { [setup, puller] in setup?.isCancelling == false || puller.started.count > 1 }
        XCTAssertEqual(setup.step, .choose)
        XCTAssertEqual(puller.started, [muse])
        assertCommands(look + ["status", "pull --cancel", "pull --cancel"] + look)
    }

    /// The runner's timeout, and a CLI that ended without a word.
    func testACancelThatFailsWithoutAReason() async {
        await openDownloading()
        cli.fail("pull", stderr: "timed out after 15 s", code: -1)
        setup.cancelDownload()
        await untilObserved { [setup] in setup?.isCancelling == false }
        XCTAssertEqual(setup.step, .cancelFailed("The download couldn't be cancelled."))
        cli.fail("pull", stderr: "")
        setup.retry()
        await untilObserved { [setup] in setup?.isCancelling == false }
        XCTAssertEqual(setup.step, .cancelFailed("The download couldn't be cancelled."))
        XCTAssertEqual(cli.timeouts, [15, 15])
        setup.cancel()
        XCTAssertNil(setup.row)
    }

    func testCancelWithTheSheetClosedLeavesNothing() async {
        await openDownloading()
        cli.hold("pull")
        setup.cancelDownload()
        await cli.untilCalled("pull")
        setup.sheetClosed()
        cli.release("pull")
        await until(nil)
        XCTAssertNil(setup.row)
    }

    // MARK: What an earlier run left

    func testTheAppAtStartShowsALeftDownloadAndStartsNothing() async {
        let cases: [(String, LocalModelSetup.Step?, LocalModelSetup.Row?)] = [
            (download("stopped"), .stopped, .stopped),
            (download("failed", kind: "offline"), .offline, .stopped),
            (download("failed", kind: "other", error: "disk"), .failed("disk", fromOllama: true), .failed),
            (download("failed", kind: "policy"), nil, nil),
            (download("running"), nil, nil),
            ("null", nil, nil)
        ]
        for (left, step, row) in cases {
            cli.answer("status", status(download: left))
            setup.readAtStart()
            await setup.work?.value
            XCTAssertEqual(setup.step, step)
            XCTAssertEqual(setup.row, row)
            if step != nil {
                XCTAssertEqual(setup.chosen?.name, "Muse Glimmer 1.5")
                XCTAssertEqual(setup.progress?.percent, 43)
            }
            cli.answer("status", status())
            setup.cancel()
            await setup.puttingAway?.value
        }
        XCTAssertEqual(puller.started, [])
        XCTAssertFalse(commands.contains("models"))
    }

    /// The worker could not write `done` down: Ollama has the model.
    func testALeftDownloadOfAnInstalledModelIsNone() async {
        cli.answer("status", status(installed: [muse], download: download("stopped")))
        setup.readAtStart()
        await setup.work?.value
        XCTAssertNil(setup.row)
        await open(.choose)
    }

    func testADownloadOfAnotherCopyIsFollowed() async {
        cli.answer("status", status(download: download("running")))
        await open(.downloading)
        await untilObserved { [puller] in puller.started.count == 1 }
        XCTAssertEqual(setup.progress?.percent, 43)
    }

    func testAnotherModelPutsTheStoppedDownloadAway() async {
        cli.answer("status", status(download: download("stopped")))
        await open(.stopped)
        setup.chooseAnotherModel()
        await until(.choose)
        assertCommands(look + ["status", "pull --cancel"] + look)
    }

    /// The refusal names a download that another copy runs: not ours to end.
    func testCancelNeverEndsTheDownloadOfAnotherCopy() async {
        for (index, left) in [download("running"), download("stopped").replacingOccurrences(of: muse, with: qwen)].enumerated() {
            cli.answer("status", status())
            await open(.choose)
            setup.startDownload()
            await untilObserved { [puller] in puller.started.count == index + 1 }
            puller.end("Qwen 4 35B is already downloading")
            await until(.failed("Qwen 4 35B is already downloading", fromOllama: false))
            cli.answer("status", status(download: left))
            setup.cancel()
            await setup.puttingAway?.value
        }
        XCTAssertFalse(commands.contains("pull --cancel"))
    }

    // MARK: Test and save

    func testClosedBeforeTheTest() async {
        cli.answer("models", models(disk: false, installed: true))
        await open(.choose)
        setup.startDownload() // Use This Model
        await until(.ready)
        XCTAssertEqual(puller.started, [])
        assertCommands(look + ["test --model=\(muse)", "status", "set --model=\(muse)"])
    }

    func testTestCancelledOrTimedOutSavesNothing() async {
        cli.answer("models", models(installed: true))
        await open(.choose)
        cli.hold("test")
        setup.startDownload()
        await cli.untilCalled("test")
        let test = setup.work
        setup.cancel()
        await test?.value // the held call ends only by being cancelled
        XCTAssertNil(setup.step)
        XCTAssertNil(setup.row)

        cli.answer("test", failedTest("timed_out", "The test took too long and was stopped"))
        await open(.choose)
        setup.startDownload()
        await until(.testFailed(.timedOut, "The test took too long and was stopped"))
        XCTAssertEqual(setup.row, .testFailed)
        XCTAssertEqual(cli.sets, [])
        XCTAssertEqual(saves, 0)
    }

    func testEveryReasonOfAFailedTest() async {
        cli.answer("models", models(installed: true))
        let cases: [(String, LocalModelSetup.Step)] = [
            ("on_battery", .testFailed(.onBattery, "text")), ("context_too_small", .testFailed(.contextTooSmall, "text")),
            ("busy", .testFailed(.busy, "text")), ("server_down", .testFailed(.other, "text")), ("", .testFailed(.other, "text")),
            ("policy", .forbidden), ("settings_unread", .settingsUnread("text"))
        ]
        for (reason, step) in cases {
            cli.answer("test", failedTest(reason, "text"))
            await open(.choose)
            setup.startDownload()
            await setup.work?.value
            XCTAssertEqual(setup.step, step)
            setup.cancel()
        }
        cli.fail("test", stderr: "Error: boom\n")
        await open(.choose)
        setup.startDownload()
        await until(.testFailed(.other, "boom"))
        cli.answer("test", passed)
        setup.retry()
        await until(.ready)
    }

    func testSaveRefusedKeepsTheResult() async {
        cli.answer("models", models(installed: true))
        cli.fail("set", stderr: "Error: config.yaml changed in the meantime; nothing was written, try again\n")
        await open(.choose)
        setup.startDownload()
        await until(.saveFailed("config.yaml changed in the meantime; nothing was written, try again"))
        cli.answer("set", saved)
        setup.retry()
        await until(.ready)
        XCTAssertEqual(cli.modelOrigins.count, 1)
    }

    func testSaveRefusedWithTheSheetClosed() async {
        await openDownloading()
        setup.sheetClosed()
        cli.fail("set", stderr: "Error: refused\n")
        puller.finish("done")
        await until(.saveFailed("refused"))
        XCTAssertEqual(setup.row, .saveFailed)
        setup.open()
        XCTAssertEqual(setup.step, .saveFailed("refused"))

        let before = commands.count
        setup.retry()
        XCTAssertTrue(setup.isSaving)
        setup.retry()
        await setup.work?.value
        XCTAssertEqual(setup.step, .saveFailed("refused"))
        XCTAssertEqual(Array(commands.dropFirst(before)), ["status", "set --model=\(muse)"], "one look, one save, no test")

        setup.sheetClosed()
        cli.answer("set", saved)
        setup.open()
        setup.retry()
        await until(.ready)
        XCTAssertNil(setup.row)
        XCTAssertEqual(cli.modelOrigins.count, 1, "no second test")
    }

    func testCancelPutsARefusedSaveAway() async {
        cli.answer("models", models(installed: true))
        cli.fail("set", stderr: "Error: refused\n")
        await open(.choose)
        setup.startDownload()
        await until(.saveFailed("refused"))
        setup.cancel()
        XCTAssertNil(setup.row)
        await open(.choose)
    }

    func testPolicyBeforeTheSave() async {
        await openDownloading()
        cli.answer("status", status(allowed: false))
        puller.finish("done")
        await setup.work?.value
        XCTAssertEqual(setup.step, .forbidden)
        XCTAssertNil(setup.row)
        XCTAssertEqual(cli.sets, [])
        XCTAssertEqual(cli.modelOrigins.count, 1)
    }

    /// Saving could rewrite the damaged file, so it is looked at again first.
    func testDamagedSettingsBeforeTheSave() async {
        await openDownloading()
        cli.answer("status", status("settings_unread", text: "unread"))
        puller.finish("done")
        await setup.work?.value
        XCTAssertEqual(setup.step, .saveFailed("unread"))
        setup.retry()
        await setup.work?.value
        XCTAssertEqual(setup.step, .saveFailed("unread"))
        XCTAssertEqual(cli.sets, [])
        cli.answer("status", status())
        setup.retry()
        await until(.ready)
        XCTAssertEqual(cli.modelOrigins.count, 1)
    }

    /// A save is refused because config.yaml is being edited, and the edit
    /// leaves it damaged: `set` would repair it silently.
    func testDamageBetweenTwoSaves() async {
        await openDownloading()
        cli.fail("set", stderr: "Error: refused\n")
        puller.finish("done")
        await setup.work?.value
        XCTAssertEqual(setup.step, .saveFailed("refused"))
        cli.answer("set", saved)
        await assertDamageStopsTheNextSave(.ready)
        XCTAssertEqual(cli.modelOrigins.count, 1)
        setup.sheetClosed()

        cli.answer("models", models("elsewhere"))
        await open(.otherComputer)
        cli.fail("set", stderr: "Error: refused\n")
        setup.useThisMac()
        await setup.work?.value
        XCTAssertEqual(setup.step, .saveFailed("refused"))
        cli.answer("set", saved)
        cli.answer("models", models())
        await assertDamageStopsTheNextSave(.choose)
    }

    private func assertDamageStopsTheNextSave(_ after: LocalModelSetup.Step, line: UInt = #line) async {
        let sets = cli.sets.count
        cli.answer("status", status("settings_unread", text: "unread"))
        setup.retry()
        await setup.work?.value
        XCTAssertEqual(setup.step, .saveFailed("unread"), line: line)
        XCTAssertEqual(cli.sets.count, sets, line: line)
        cli.answer("status", status())
        setup.retry()
        await setup.work?.value
        XCTAssertEqual(setup.step, after, line: line)
        XCTAssertEqual(cli.sets.count, sets + 1, line: line)
    }

    func testDamagedSettingsBeforeTheDefaultAddressIsSaved() async {
        cli.answer("models", models("elsewhere"))
        await open(.otherComputer)
        cli.answer("status", status("settings_unread", text: "unread"))
        setup.useThisMac()
        await setup.work?.value
        XCTAssertEqual(setup.step, .saveFailed("unread"))
        XCTAssertEqual(cli.sets, [])
        XCTAssertFalse(setup.isSaving)
    }

    func testSettingUpNeverTurnsTheSwitchOn() async {
        await openDownloading()
        puller.finish("done")
        await until(.ready)
        setup.sheetClosed()
        cli.answer("models", models("elsewhere"))
        await open(.otherComputer)
        setup.useThisMac()
        await cli.untilCalled("set", times: 2)
        XCTAssertEqual(cli.sets, [["--model=\(muse)"], ["--server="]])
        for command in commands {
            for flag in ["--enabled", "source", "--when-unavailable", "--on-battery"] { XCTAssertFalse(command.contains(flag), command) }
        }
    }

    func testReplacingKeepsTheOldModelUntilTheSave() async {
        cli.answer("models", models(installed: true))
        await open(.choose)
        cli.hold("test")
        setup.startDownload()
        await cli.untilCalled("test")
        XCTAssertEqual(cli.sets, [])
        XCTAssertEqual(saves, 0)
        cli.release("test")
        await until(.ready)
        XCTAssertEqual(cli.sets, [["--model=\(muse)"]])
        XCTAssertEqual(saves, 1)
    }

    // MARK: Decoding

    func testStatusOfAnOlderCLIHasNoDownload() throws {
        let old = status().replacingOccurrences(of: #","download":null"#, with: "")
        XCTAssertNil(try JSONDecoder().decode(LocalOnlyStatus.self, from: Data(old.utf8)).download)
    }
}

import Foundation
import Observation
import WatchtowerCore

/// The download worker, played by hand.
@MainActor
@Observable
package final class FakePuller: LocalModelPulling {
    package private(set) var started: [String] = []
    package private(set) var stops = 0
    /// False: the process takes its time after a stop.
    @ObservationIgnored package var endsAtOnce = true
    @ObservationIgnored private var output: AsyncThrowingStream<PullLine, Error>.Continuation?

    package init() {}

    package func start(model: String) -> AsyncThrowingStream<PullLine, Error> {
        let (stream, continuation) = AsyncThrowingStream<PullLine, Error>.makeStream()
        output = continuation
        started.append(model)
        return stream
    }

    package func stop() {
        stops += 1
        if endsAtOnce { end("") }
    }

    package func send(_ state: String, done: Int64 = 0, total: Int64 = 0, error: String = "", kind: String = "") {
        output?.yield(PullLine(
            id: "0123456789abcdef", model: started.last ?? "", state: state, done: done, total: total, error: error, errorKind: kind))
    }

    /// `text`: what the ended process said on stderr; nil for exit 0.
    package func end(_ text: String? = nil) {
        output?.finish(throwing: text.map(LocalModelPullEnded.init))
    }

    package func finish(_ state: String, error: String = "", kind: String = "") {
        send(state, error: error, kind: kind)
        end(state == "done" ? nil : "")
    }
}

@MainActor
@Observable
package final class FakeServerApp: LocalServerAppProviding {
    package var isInstalled = true
    package var opens = true
    /// macOS keeps the call, as while it verifies a new app.
    package var isHeld = false
    package private(set) var openCount = 0
    package private(set) var siteCount = 0
    private var held: [CheckedContinuation<Void, Never>] = []

    package init() {}

    package func open() async -> Bool {
        openCount += 1
        if isHeld { await withCheckedContinuation { held.append($0) } }
        return opens
    }

    package func release() {
        isHeld = false
        held.forEach { $0.resume() }
        held = []
    }

    package func openSite() { siteCount += 1 }
}

/// Every wait between two looks lasts until `tick`.
@MainActor
@Observable
package final class FakeSleep {
    package private(set) var asked: [Duration] = []
    @ObservationIgnored private var wake: AsyncStream<Void>.Continuation?

    package init() {}

    package func sleep(_ duration: Duration) async throws {
        let (stream, continuation) = AsyncStream<Void>.makeStream()
        wake = continuation
        asked.append(duration)
        for await _ in stream { break }
        try Task.checkCancellation()
    }

    package func tick() { wake?.yield() }
}

/// A real `LocalModelSetup` over the fakes, brought to one state of the setup
/// window the way the owner gets there: for the tests of its words and
/// buttons, and for the design shots. Every wait is bounded, so a state that is
/// not reached fails the comparison and does not hang. Sample data only.
@MainActor
package final class LocalModelSetupStage {
    /// The shots of the mockup, by its groups, then the states it lacks.
    package enum State: String, CaseIterable, Sendable {
        case notFound, notRunning, didNotStart, otherComputer, otherProgram, serverSlow, serverInvalid, forbidden
        case choose, oneFits, tooLittleMemory, littleDisk, installed, updateServer
        case downloading, stopped, offline, failed, testing, timedOut, onBattery, contextTooSmall, testFailed, saveFailed, ready
        case first, settingsUnread, busy, lockFile, cancelFailed
        case opening, failedOwnWords, longMessage, sizeUnknown, checkingAgain, cancelling, serverNotSaved
        case lastMinute, saving, saveFailedNoReason, scrollingMessage
    }

    package static let muse = "muse-glimmer-1.5:30b"
    package static let qwen = "qwen4:35b-a3b-nvfp4"
    package static let names = #"{"muse-glimmer-1.5:30b":"Muse Glimmer 1.5","qwen4:35b-a3b-nvfp4":"Qwen 4 35B"}"#
    package static let saved = #"{"saved":true,"needs_confirmation":false,"waiting":0}"#
    package static let changed = "config.yaml changed in the meantime; nothing was written, try again"

    package let cli = LocalOnlyCLI()
    package let puller = FakePuller()
    package let ollama = FakeServerApp()
    package let naps = FakeSleep()
    package let setup: LocalModelSetup
    private let clock = Clock()

    @MainActor
    private final class Clock { var now = Date(timeIntervalSince1970: 1_800_000_000) }

    package init() {
        setup = LocalModelSetup(
            makeRunner: { [cli] in cli }, configPath: { "/c.yaml" }, puller: puller, serverApp: ollama,
            now: { [clock] in clock.now }, sleep: { [naps] in try await naps.sleep($0) }
        )
        cli.answer("status", Self.status())
        cli.answer("models", Self.models())
        cli.answer("test", #"{"ok":true,"text":"Ready","context_tokens":32768,"reason":""}"#)
        cli.answer("set", Self.saved)
    }

    /// Ends what still runs or is held.
    package func end() {
        setup.cancel()
        setup.sheetClosed()
        ollama.release()
        ["status", "models", "test", "set", "pull"].forEach(cli.release)
    }

    // MARK: Answers

    package static func status(_ state: String = "off", text: String = "", download: String = "null") -> String {
        """
        {"state":"\(state)","text":"\(text)","skipped_week":0,"models":[],"enabled":false,"sources":[],"model":"",
         "server":"","on_battery":false,"allowed":true,"file_broken":false,"download":\(download),"model_names":\(names)}
        """
    }

    private static func download(_ state: String, kind: String = "", error: String = "") -> String {
        """
        {"id":"0123456789abcdef","model":"\(muse)","name":"Muse Glimmer 1.5","state":"\(state)","done":8200000000,"total":19000000000,
         "error":"\(error)","error_kind":"\(kind)"}
        """
    }

    package static func models(
        _ answer: String = "ready",
        text: String = "",
        server: String = "http://127.0.0.1:11434",
        memory: Int = 64,
        qwenNeeds: Int = 64,
        free: Int = 412,
        installed: Bool = false,
        old: Bool = false,
        allowed: Bool = true,
        other: Bool = false
    ) -> String {
        """
        {"models":[
          {"name":"Muse Glimmer 1.5","tag":"\(muse)","line":"The most accurate in our tests. Slower.","download_gb":19,"min_memory_gb":64,
           "min_server":"0.40.25","needs_free_gb":29,"installed":\(installed),"fits_memory":\(memory >= 64),"fits_disk":\(installed || free >= 29),
           "needs_newer_server":\(old),"recommended":\(memory >= 64)},
          {"name":"Qwen 4 35B","tag":"\(qwen)","line":"The fastest in our tests. Sometimes puts Chinese characters into answers.",
           "download_gb":36,"min_memory_gb":\(qwenNeeds),"min_server":"0.40.25","needs_free_gb":46,"installed":false,
           "fits_memory":\(memory >= qwenNeeds),"fits_disk":\(free >= 46),"needs_newer_server":\(old),"recommended":false}],
         "server_state":"\(answer)","server_text":"\(text)","other_program":\(other),"version":"0.40.10","server":"\(server)",
         "memory_gb":\(memory),"free_gb":\(free),"allowed":\(allowed)}
        """
    }

    // MARK: Ways

    /// Opens the window and brings it to `state`.
    package func reach(_ state: State) async {
        switch state {
        case .notFound, .notRunning, .didNotStart, .opening, .otherComputer, .otherProgram, .serverSlow, .serverInvalid,
             .serverNotSaved, .checkingAgain:
            await reachServer(state)
        case .forbidden: await look(Self.models("", allowed: false))
        case .choose: await look(Self.models())
        case .oneFits: await look(Self.models(qwenNeeds: 128, free: 180))
        case .tooLittleMemory: await look(Self.models("", memory: 32))
        case .littleDisk: await look(Self.models(free: 12))
        case .installed: await look(Self.models(free: 393, installed: true))
        case .updateServer:
            await look(Self.models(old: true))
            setup.startDownload()
        case .first:
            cli.hold("models")
            setup.open()
        case .settingsUnread:
            cli.answer("status", Self.status(
                "settings_unread", text: "Watchtower's settings can't be read. Open config.yaml and correct it."))
            await look(Self.models())
        case .downloading, .sizeUnknown, .lastMinute, .cancelling, .cancelFailed, .stopped, .offline, .failed, .failedOwnWords, .longMessage,
             .scrollingMessage:
            await reachDownload(state)
        case .testing, .timedOut, .onBattery, .contextTooSmall, .busy, .lockFile, .testFailed, .saving, .saveFailed, .saveFailedNoReason,
             .ready:
            await reachTest(state)
        }
    }

    private func look(_ models: String) async {
        cli.answer("models", models)
        setup.open()
        await looked()
    }

    private func looked() async { _ = await settles { [setup] in setup.step != nil && !setup.isLooking } }

    private func reachServer(_ state: State) async {
        switch state {
        case .notFound:
            ollama.isInstalled = false
            await look(Self.models("refused"))
        case .notRunning: await look(Self.models("refused"))
        case .didNotStart:
            ollama.opens = false
            await look(Self.models("refused"))
            setup.openServer()
            _ = await settles { [setup] in setup.step == .didNotStart }
        case .opening:
            ollama.isHeld = true
            await look(Self.models("refused"))
            setup.openServer()
        case .otherComputer, .serverNotSaved:
            await look(Self.models("elsewhere", server: "http://192.0.2.10:11434"))
            guard state == .serverNotSaved else { return }
            cli.fail("set", stderr: "Error: \(Self.changed)")
            setup.useThisMac()
            _ = await settles { [setup] in setup.step != .otherComputer && !setup.isSaving }
        case .otherProgram: await look(Self.models("invalid", text: "Local server gives no valid answer", other: true))
        case .serverInvalid: await look(Self.models("invalid", text: "Local server gives no valid answer"))
        default:
            await look(Self.models("slow", text: "Local server is slow to answer"))
            guard state == .checkingAgain else { return }
            cli.hold("models")
            setup.retry()
        }
    }

    private func reachDownload(_ state: State) async {
        switch state {
        case .stopped: await left(Self.download("stopped"))
        case .offline: await left(Self.download("failed", kind: "offline"))
        case .failed: await left(Self.download("failed", kind: "other", error: "write error: no space left on device"))
        case .failedOwnWords: await left(Self.download("failed", kind: "stalled", error: "The download isn't moving"))
        case .longMessage:
            let path = "/models/" + String(repeating: "blobs-", count: 60)
            await left(Self.download("failed", kind: "other", error: "pull \(path): " + String(repeating: "max retries exceeded, ", count: 30)))
        case .scrollingMessage:
            await left(Self.download("failed", kind: "other", error: String(repeating: "max retries exceeded, ", count: 22)))
        default:
            await look(Self.models())
            setup.startDownload()
            _ = await settles { [puller] in puller.started.count == 1 }
            guard state != .sizeUnknown else { return }
            let done: Int64 = state == .lastMinute ? 18_900_000_000 : 8_200_000_000
            puller.send("running", done: done - 600_000_000, total: 19_000_000_000)
            _ = await settles { [setup] in setup.progress != nil }
            clock.now += 20
            puller.send("running", done: done, total: 19_000_000_000)
            _ = await settles { [setup] in setup.progress?.minutesLeft != nil }
            guard state != .downloading, state != .lastMinute else { return }
            if state == .cancelling { cli.hold("pull") } else { cli.fail("pull", stderr: "", code: -1) }
            setup.cancelDownload()
            guard state == .cancelFailed else { return }
            _ = await settles { [setup] in setup.step != .downloading }
        }
    }

    private func left(_ download: String) async {
        cli.answer("status", Self.status(download: download))
        await look(Self.models())
    }

    private func reachTest(_ state: State) async {
        switch state {
        case .timedOut: refuse("timed_out", "The test took too long and was stopped")
        case .onBattery: refuse("on_battery", "Waiting for power")
        case .contextTooSmall: refuse("context_too_small", "Local model's context is too small")
        case .busy: refuse("busy", "Local model is busy")
        case .lockFile: refuse("lock_file", "Watchtower can't open the local model's lock file")
        case .testFailed: refuse("server_down", "Local server isn't running")
        case .saveFailed: cli.fail("set", stderr: "Error: \(Self.changed)")
        case .saveFailedNoReason: cli.fail("set", stderr: "Error: Couldn't save this setting.")
        case .saving: cli.hold("set")
        case .testing: cli.hold("test")
        default: break
        }
        await look(Self.models(installed: true))
        setup.startDownload()
        guard state != .testing else { return }
        guard state != .saving else {
            _ = await settles { [setup] in setup.isSaving }
            return
        }
        _ = await settles { [setup] in setup.step != .testing && !setup.isSaving }
    }

    private func refuse(_ reason: String, _ text: String) {
        cli.answer("test", #"{"ok":false,"text":"\#(text)","context_tokens":0,"reason":"\#(reason)"}"#)
    }
}

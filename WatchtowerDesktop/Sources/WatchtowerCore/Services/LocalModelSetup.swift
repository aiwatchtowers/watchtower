import Foundation
import Observation

/// Setting up a tested local model: Ollama, the download, a test, the save.
/// The app owns it, so a download and what follows it outlive the sheet and
/// Settings. The CLI judges and does everything; this only orders the calls.
/// It never turns the switch on and never ticks a source.
@MainActor
@Observable
package final class LocalModelSetup {
    /// What the sheet shows.
    package enum Step: Equatable, Sendable {
        case tooLittleMemory
        case notFound
        /// Ollama's app is there; `isOpeningOllama` after the press.
        case notRunning
        case didNotStart
        case otherComputer
        /// What answers at the address is not Ollama. `LocalOnlyCopy.otherProgram`.
        case otherProgram(server: String)
        case noValidAnswer(String)
        case forbidden
        /// The settings are damaged, or the CLI could not say how they are:
        /// nothing starts. The CLI's words.
        case settingsUnread(String)
        case choose
        case updateOllama
        case downloading
        case stopped
        case offline
        /// `fromOllama`: the text is Ollama's own message.
        case failed(String, fromOllama: Bool)
        /// Cancel Download did not work, so the download may still go on. Try
        /// Again repeats the cancel. The reason.
        case cancelFailed(String)
        case testing
        case testFailed(TestReason, String)
        /// The CLI's reason, "" when it says no more than the title.
        case saveFailed(String)
        case ready
    }

    /// Why a test failed, as far as the screens differ. `busy`: the model was
    /// not asked, so it is not to blame.
    package enum TestReason: String, Sendable {
        case onBattery = "on_battery"
        case contextTooSmall = "context_too_small"
        case timedOut = "timed_out"
        case busy
        case other
    }

    /// The Local model row in Settings while setup has something to show there.
    package enum Row: Equatable, Sendable {
        case downloading(percent: Int)
        case stopped, failed, cancelFailed, testing, testFailed, saveFailed
    }

    package struct Chosen: Equatable, Sendable {
        package let tag: String
        package let name: String
    }

    package struct Progress: Equatable, Sendable {
        package let done: Int64
        package let total: Int64
        /// Rounded up; nil until there is enough to tell.
        package let minutesLeft: Int?

        package var percent: Int { total > 0 ? Int(Double(min(done, total)) / Double(total) * 100) : 0 }
    }

    /// The sheet is up, from `open` to `sheetClosed` or `cancel`.
    package private(set) var isOpen = false
    /// Nil while the sheet is closed and nothing is under way, and until the
    /// first answer after it opened: a server that hangs delays that by seconds.
    package private(set) var step: Step? {
        didSet { if step != oldValue { changedAt = now() } }
    }
    /// What the CLI last said about the models and Ollama.
    package private(set) var list: LocalModelList?
    /// The model picked in the list, or the one being set up.
    package private(set) var chosen: Chosen?
    /// Nil until the size is known.
    package private(set) var progress: Progress?
    /// A look that the owner waits for, such as Check Again.
    package private(set) var isLooking = false {
        // The same step can be back with other buttons.
        didSet { if oldValue, !isLooking { changedAt = now() } }
    }
    /// Cancel Download was pressed and its outcome is not in yet.
    package private(set) var isCancelling = false
    package private(set) var isSaving = false
    /// Open Ollama was pressed, up to 30 seconds ago.
    package var isOpeningOllama: Bool { openingSince != nil }

    package var chosenModel: LocalModelList.Model? { list?.models.first { $0.tag == chosen?.tag } }
    package var row: Row? { step.flatMap(row(for:)) }
    /// What `saveFailed` is about: the address, not the model.
    package var isServerRefused: Bool { refusedSave == .server }

    /// The screen changed less than `interval` ago, so a click now may be the
    /// second one of a double click on the screen before. Never true after the
    /// clock was set back.
    package func hasJustChanged(within interval: TimeInterval) -> Bool {
        (0..<interval).contains(now().timeIntervalSince(changedAt))
    }

    private enum Save { case model, server }

    private static let pollEvery = Duration.seconds(2)
    private static let startLimit: TimeInterval = 30
    /// The CLI stops a test after 5 minutes and says so; this one is for a CLI
    /// that does not.
    private static let testLimit: TimeInterval = 330
    /// A stopped worker is killed after a second.
    private static let stopLimit = Duration.seconds(5)
    private static let cancelLimit: TimeInterval = 15
    /// The CLI's words when the worker ended before it wrote anything down
    /// (`internal/localsetup/testdata/nothing_to_cancel.txt`).
    private static let nothingToCancel = "There is no download to cancel"

    private var openingSince: Date?
    /// Since when a server that was not there answers, but not usably yet.
    @ObservationIgnored private var answeringSince: Date?
    @ObservationIgnored private var opening: Task<Void, Never>?
    /// What runs now: a look with the polling after it, or a download with the
    /// test and the save after it.
    @ObservationIgnored private(set) var work: Task<Void, Never>?
    @ObservationIgnored private(set) var puttingAway: Task<Void, Never>?
    @ObservationIgnored private var isPulling = false
    @ObservationIgnored private var refusedSave = Save.model
    @ObservationIgnored private var changedAt = Date.distantPast
    @ObservationIgnored private var speed = DownloadSpeed()

    @ObservationIgnored private let makeRunner: @Sendable () -> any CLIRunnerProtocol
    @ObservationIgnored private let configPath: () -> String
    @ObservationIgnored private let puller: any LocalModelPulling
    @ObservationIgnored private let ollama: any OllamaAppProviding
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let sleep: @MainActor (Duration) async throws -> Void
    @ObservationIgnored private let onSaved: () -> Void

    package init(
        makeRunner: @escaping @Sendable () -> any CLIRunnerProtocol,
        configPath: @escaping () -> String,
        puller: any LocalModelPulling,
        ollama: any OllamaAppProviding,
        now: @escaping () -> Date = Date.init,
        sleep: @escaping @MainActor (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        onSaved: @escaping () -> Void = {}
    ) {
        self.makeRunner = makeRunner
        self.configPath = configPath
        self.puller = puller
        self.ollama = ollama
        self.now = now
        self.sleep = sleep
        self.onSaved = onSaved
    }

    // MARK: - The sheet

    /// Once at the app's start: a download that an earlier run left shows in
    /// Settings. Nothing starts by itself, and one that another copy runs is
    /// followed only once the sheet opens.
    package func readAtStart() {
        guard step == nil, !isOpen else { return }
        run {
            guard let status = try? await self.readStatus(), !Task.isCancelled, Self.blocked(status) == nil,
                  let left = Self.leftDownload(status), left.state != "running" else { return }
            self.adopt(left)
            self.show(Self.end(of: left))
        }
    }

    /// Goes to the step that Settings shows in its row, or looks anew.
    package func open() {
        isOpen = true
        guard row == nil, step != .ready, !isSaving else { return }
        step = nil
        run { await self.look() }
    }

    /// The sheet is gone: a look and the polling end, all else goes on.
    package func sheetClosed() {
        isOpen = false
        guard row == nil else { return }
        step = nil
        if !isSaving { stopWork() }
    }

    /// Cancel: ends a test, and puts away what the row would go on showing. A
    /// download that runs is ended by `cancelDownload` only, and a save under
    /// way is not cut off.
    package func cancel() {
        guard !isSaving, step != .downloading else { return sheetClosed() }
        isOpen = false
        let left = isLeftDownload ? chosen : nil
        stopWork()
        step = nil
        chosen = nil
        progress = nil
        if let left { puttingAway = Task { await self.putAway(left) } }
    }

    // MARK: - Step 1

    package func openOllama() {
        guard step == .notRunning || step == .didNotStart, !isOpeningOllama else { return }
        step = .notRunning
        run { await self.poll() }
        openingSince = now()
        // Beside the polling: macOS may keep the call, as while it verifies a
        // new app, and 30 seconds are over all the same.
        opening = Task {
            guard await !self.ollama.open(), !Task.isCancelled, self.isOpeningOllama else { return }
            self.openingSince = nil
            self.show(.didNotStart)
        }
    }

    package func openOllamaSite() { ollama.openSite() }

    /// Saves the default address.
    package func useThisMac() {
        guard step == .otherComputer, !isSaving else { return }
        run { await self.saveServer() }
        isSaving = true
    }

    // MARK: - Step 2

    /// Picks a model in the list.
    package func choose(_ tag: String) {
        guard step == .choose, let model = list?.models.first(where: { $0.tag == tag }), model.fitsMemory else { return }
        chosen = Chosen(tag: model.tag, name: model.name)
    }

    /// Download, or Use This Model for one that Ollama has.
    package func startDownload() {
        guard step == .choose, let model = chosenModel, model.fitsMemory, model.installed || model.fitsDisk else { return }
        step = Self.next(for: model)
        run { await self.goOn(with: model) }
    }

    /// Back to the list; a stopped or failed download is put away.
    package func chooseAnotherModel() {
        switch step {
        case .updateOllama, .stopped, .offline, .failed, .testFailed: break
        default: return
        }
        let left = isLeftDownload ? chosen : nil
        run {
            if let left { await self.putAway(left) }
            guard !Task.isCancelled else { return }
            await self.look(adopting: false)
        }
        isLooking = true
    }

    /// Ends the download, whoever runs it, and shows the list. First its own
    /// worker: one that has not written its state down yet would miss the
    /// cancel and go on. The step stays until all of it is over.
    package func cancelDownload() {
        guard step == .downloading, !isCancelling else { return }
        guard isPulling else {
            let left = chosen
            return backToList { if let left { await self.putAway(left) } }
        }
        isCancelling = true
        puller.stop()
        Task {
            await self.pullEnded()
            await self.finishCancel()
        }
    }

    /// The cancel itself, also when it is tried again.
    private func finishCancel() async {
        do {
            try await cancelPull()
        } catch {
            let reason = Self.cancelReason(error)
            if reason != Self.nothingToCancel {
                stopWork()
                return show(.cancelFailed(reason))
            }
        }
        backToList()
    }

    /// Bounded: the CLI waits for the worker's answer, and one suspended in a
    /// terminal gives none.
    private func cancelPull() async throws {
        _ = try await makeRunner().run(args: command("pull") + ["--cancel"], timeout: Self.cancelLimit)
    }

    /// The CLI's words, or ours when it had none, as after the limit.
    private static func cancelReason(_ error: Error) -> String {
        guard case let CLIRunnerError.nonZeroExit(code, stderr) = error, code != -1,
              !stderr.allSatisfy(\.isWhitespace) else { return LocalOnlyCopy.notCancelled }
        return LocalOnlySettingsModel.reason(error)
    }

    /// Waits for the end of the stopped worker, but not for one that hangs.
    private func pullEnded() async {
        let (waiting, over) = AsyncStream<Void>.makeStream()
        let pull = work
        Task {
            await pull?.value
            over.finish()
        }
        let limit = Task {
            try? await self.sleep(Self.stopLimit)
            over.finish()
        }
        for await _ in waiting {}
        limit.cancel()
    }

    private func backToList(after first: @escaping @MainActor () async -> Void = {}) {
        run {
            await first()
            guard !Task.isCancelled else { return }
            await self.look(adopting: false)
        }
        isCancelling = true
    }

    /// Try Again, Continue and Check Again.
    package func retry() {
        switch step {
        case .didNotStart:
            openOllama()
        case .choose, .otherProgram, .noValidAnswer, .settingsUnread:
            run { await self.look() }
            isLooking = true
        case .stopped, .offline, .failed:
            step = .downloading
            run { await self.download() }
        case .cancelFailed:
            step = .downloading
            isCancelling = true
            Task { await self.finishCancel() }
        case .testFailed:
            step = .testing
            run { await self.test() }
        case .saveFailed where !isSaving:
            let refused = refusedSave
            run { await refused == .model ? self.saveModel() : self.saveServer() }
            isSaving = true
        default:
            break
        }
    }

    // MARK: - Work

    private func run(_ body: @escaping @MainActor () async -> Void) {
        stopWork()
        work = Task { await body() }
    }

    private func stopWork() {
        work?.cancel()
        work = nil
        opening?.cancel()
        opening = nil
        openingSince = nil
        answeringSince = nil
        isLooking = false
        isCancelling = false
        isPulling = false
    }

    /// With the sheet closed only what Settings shows, and a success nobody
    /// has seen yet, is kept.
    private func show(_ next: Step) {
        step = isOpen || next == .ready || row(for: next) != nil ? next : nil
    }

    private func row(for step: Step) -> Row? {
        switch step {
        case .downloading: .downloading(percent: progress?.percent ?? 0)
        case .stopped, .offline: .stopped
        case .failed: .failed
        case .cancelFailed: .cancelFailed
        case .testing: .testing
        case .testFailed: .testFailed
        case .saveFailed: .saveFailed
        default: nil
        }
    }

    // MARK: Looking

    /// The settings and the models are asked for at the same time: with a
    /// server that hangs each answer takes seconds.
    private func look(adopting: Bool = true) async {
        isLooking = true
        await puttingAway?.value
        async let models = readModels()
        do {
            let status = try await readStatus()
            guard !Task.isCancelled else { return }
            if let blocked = Self.blocked(status) {
                show(blocked)
            } else if adopting, let left = Self.leftDownload(status) {
                adopt(left)
                if left.state == "running" {
                    show(.downloading)
                    looked()
                    return await download(isChecked: true)
                }
                show(Self.end(of: left))
            } else {
                let models = try await models
                guard !Task.isCancelled else { return }
                show(models)
            }
        } catch {
            guard !Task.isCancelled else { return }
            show(.settingsUnread(LocalOnlySettingsModel.reason(error)))
        }
        looked()
        await poll()
    }

    private func looked() {
        isLooking = false
        isCancelling = false
    }

    /// The first thing that is in the way, or the list.
    private func show(_ found: LocalModelList) {
        list = found
        if !found.allowed {
            show(.forbidden)
        } else if !found.models.contains(where: \.fitsMemory) {
            show(.tooLittleMemory)
        } else {
            switch found.ollama {
            case "elsewhere": show(.otherComputer)
            case "refused": show(ollama.isInstalled ? .notRunning : .notFound)
            case "ready":
                let model = chosenModel.flatMap { $0.fitsMemory ? $0 : nil } ?? found.models.first(where: \.recommended)
                chosen = model.map { Chosen(tag: $0.tag, name: $0.name) }
                progress = nil
                show(.choose)
            default: show(found.otherProgram ? .otherProgram(server: found.server) : .noValidAnswer(found.ollamaText))
            }
        }
    }

    /// The screens that say they look for Ollama, or wait for it.
    private var isWaitingForOllama: Bool {
        guard isOpen else { return false }
        switch step {
        case .notFound, .didNotStart, .updateOllama: return true
        default: return isOpeningOllama
        }
    }

    private func poll() async {
        while isWaitingForOllama, !Task.isCancelled {
            try? await sleep(Self.pollEvery)
            guard !Task.isCancelled else { return }
            let found = try? await readModels()
            guard !Task.isCancelled else { return }
            if let found, !found.allowed || found.ollama == "elsewhere" || found.otherProgram {
                openingSince = nil
                show(found)
            } else if step == .updateOllama {
                // It restarts for the update, so no answer changes nothing.
                guard let found, found.isReady else { continue }
                list = found
                guard let model = chosenModel, !model.needsNewerOllama else { continue }
                show(Self.next(for: model))
                return await goOn(with: model)
            } else {
                polled(found)
            }
        }
    }

    /// An Ollama that starts gets 30 seconds, from the press or from its first
    /// answer when it was opened by hand, before its bad answers count.
    private func polled(_ found: LocalModelList?) {
        let isAnswering = found.map { $0.ollama != "refused" } ?? false
        answeringSince = isAnswering ? answeringSince ?? now() : nil
        if found?.isReady != true, let start = openingSince ?? answeringSince,
           now().timeIntervalSince(start) < Self.startLimit { return }
        let wasOpening = isOpeningOllama
        openingSince = nil
        guard let found, isAnswering else {
            // An app installed meanwhile changes nothing: that screen says to open it.
            if wasOpening { show(.didNotStart) }
            return
        }
        show(found)
    }

    // MARK: Download

    private static func next(for model: LocalModelList.Model) -> Step {
        if model.needsNewerOllama { return .updateOllama }
        return model.installed ? .testing : .downloading
    }

    private func goOn(with model: LocalModelList.Model) async {
        switch Self.next(for: model) {
        case .updateOllama: await poll()
        case .testing: await test()
        default: await download()
        }
    }

    /// `isChecked`: the settings were looked at just now. Nothing is
    /// downloaded for settings that could not be saved afterwards.
    private func download(isChecked: Bool = false) async {
        guard let chosen else { return }
        speed = DownloadSpeed()
        if !isChecked, let blocked = await readBlocked() {
            if !Task.isCancelled { show(blocked) }
            return
        }
        guard !Task.isCancelled else { return }
        isPulling = true
        var last: PullLine?
        var words = ""
        do {
            for try await line in puller.start(model: chosen.tag) {
                last = line
                take(line)
            }
        } catch {
            words = (error as? LocalModelPullEnded)?.text ?? LocalOnlySettingsModel.reason(error)
        }
        guard !Task.isCancelled else { return }
        isPulling = false
        guard !isCancelling else { return } // `cancelDownload` goes on from here
        switch last?.state {
        case "done":
            show(.testing)
            await test()
        case "cancelled":
            await look(adopting: false)
        case "failed":
            if let last { show(Self.end(of: last)) }
        default:
            show(words.isEmpty ? .stopped : .failed(words, fromOllama: false))
        }
    }

    private func take(_ line: PullLine) {
        guard line.total > 0 else { return } // the size is not known yet
        progress = Progress(done: line.done, total: line.total, minutesLeft: speed.minutesLeft(line, at: now()))
    }

    /// The step of a download that is not done and that nobody works on.
    private static func end(of line: PullLine) -> Step {
        guard line.state == "failed" else { return .stopped }
        switch line.errorKind {
        case "offline": return .offline
        case "policy": return .forbidden
        default: return .failed(line.error, fromOllama: line.errorKind == "other")
        }
    }

    /// The download in the status, unless there is nothing left to do about it:
    /// Ollama has the model (`done` could not be written down), or the
    /// organization's ban that ended it is over.
    private static func leftDownload(_ status: LocalOnlyStatus) -> PullLine? {
        guard let left = status.download, !status.models.contains(left.model), left.errorKind != "policy" else { return nil }
        return left
    }

    private func adopt(_ left: PullLine) {
        chosen = Chosen(tag: left.model, name: left.name ?? left.model)
        progress = left.total > 0 ? Progress(done: left.done, total: left.total, minutesLeft: nil) : nil
    }

    private var isLeftDownload: Bool {
        switch step {
        case .stopped, .offline, .failed, .cancelFailed: true
        default: false
        }
    }

    /// Only the owner's own one that nobody works on: `pull --cancel` would end
    /// the download of another copy too.
    private func putAway(_ left: Chosen) async {
        guard let stored = try? await readStatus().download, stored.model == left.tag, stored.state != "running" else { return }
        try? await cancelPull()
    }

    // MARK: Test and save

    private struct TestAnswer: Decodable {
        let ok: Bool
        let text: String
        let reason: String
    }

    private func test() async {
        guard let chosen else { return }
        let answer: TestAnswer
        do {
            let args = command("test") + ["--model=\(chosen.tag)"]
            let data = try await makeRunner().runModel(args: args, origin: .owner, timeout: Self.testLimit, stdin: nil)
            answer = try JSONDecoder().decode(TestAnswer.self, from: data)
        } catch {
            answer = TestAnswer(ok: false, text: LocalOnlySettingsModel.reason(error), reason: "")
        }
        guard !Task.isCancelled else { return }
        if answer.ok { return await saveModel() }
        switch answer.reason {
        case "policy": show(.forbidden)
        case "settings_unread": show(.settingsUnread(answer.text))
        default: show(.testFailed(TestReason(rawValue: answer.reason) ?? .other, answer.text))
        }
    }

    private func saveModel() async {
        guard let chosen, await save(LocalOnlyChange.model(chosen.tag), as: .model) else { return }
        progress = nil
        show(.ready)
    }

    private func saveServer() async {
        guard await save(.server(""), as: .server) else { return }
        guard isOpen else {
            step = nil
            return
        }
        await look()
    }

    private struct SetAnswer: Decodable { let saved: Bool }

    /// Looks at the settings before every `set`, a repeated one too: `set`
    /// repairs a file that was damaged meanwhile, and nobody would hear of it.
    private func save(_ change: LocalOnlyChange, as kind: Save) async -> Bool {
        let blocked = await readBlocked()
        guard !Task.isCancelled else { return false }
        isSaving = true
        defer { isSaving = false }
        refusedSave = kind
        if case .settingsUnread(let text) = blocked {
            show(.saveFailed(text)) // a test's result stays for the next try
            return false
        } else if let blocked {
            show(blocked)
            return false
        }
        do {
            let answer = try JSONDecoder().decode(SetAnswer.self, from: try await call("set", change.args))
            if answer.saved {
                onSaved()
                return true
            }
            show(.saveFailed(""))
        } catch {
            let reason = LocalOnlySettingsModel.reason(error)
            show(.saveFailed(reason == LocalOnlyCopy.notSaved ? "" : reason))
        }
        return false
    }

    // MARK: The CLI

    /// Why nothing may start now: the organization, then damaged settings.
    private static func blocked(_ status: LocalOnlyStatus) -> Step? {
        if !status.allowed { return .forbidden }
        return status.isDamaged || status.fileBroken == true ? .settingsUnread(status.text) : nil
    }

    private func readBlocked() async -> Step? {
        do {
            return Self.blocked(try await readStatus())
        } catch {
            return .settingsUnread(LocalOnlySettingsModel.reason(error))
        }
    }

    private func readStatus() async throws -> LocalOnlyStatus {
        try JSONDecoder().decode(LocalOnlyStatus.self, from: try await call("status"))
    }

    private func readModels() async throws -> LocalModelList {
        try JSONDecoder().decode(LocalModelList.self, from: try await call("models"))
    }

    private func call(_ verb: String, _ args: [String] = []) async throws -> Data {
        try await makeRunner().run(args: command(verb) + args)
    }

    private func command(_ verb: String) -> [String] {
        ["--config", configPath(), "ai", "local", verb, "--json"]
    }
}

/// The time left by the mean speed of the last 30 seconds.
private struct DownloadSpeed {
    private static let window: TimeInterval = 30
    private static let enough: TimeInterval = 10

    private var lines: [(at: Date, done: Int64)] = []

    /// Minutes, rounded up; nil with too little to go by, as after a sleep or
    /// a new start.
    mutating func minutesLeft(_ line: PullLine, at now: Date) -> Int? {
        if let last = lines.last, line.done < last.done || now < last.at { lines = [] }
        lines.removeAll { now.timeIntervalSince($0.at) > Self.window }
        lines.append((now, line.done))
        let first = lines[0]
        let seconds = now.timeIntervalSince(first.at)
        guard seconds >= Self.enough, line.done > first.done else { return nil }
        let perSecond = Double(line.done - first.done) / seconds
        return max(1, Int((Double(line.total - line.done) / perSecond / 60).rounded(.up)))
    }
}

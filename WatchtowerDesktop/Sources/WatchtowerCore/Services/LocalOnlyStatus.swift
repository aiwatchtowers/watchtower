import Foundation
import Observation

/// `watchtower ai local status --json`: what stays on this Mac and whether the
/// local model can run. The CLI makes the checks and writes `text`, the whole
/// status line; the screen has no rules of its own.
package struct LocalOnlyStatus: Decodable, Equatable, Sendable {
    package var state: String
    package var text: String
    package var skippedWeek = 0
    /// Installed on this Mac; cloud models are left out.
    package var models: [String] = []
    package var enabled = true
    package var sources: [String] = []
    package var model = ""
    package var server = ""
    package var onBattery = false
    /// The organization allows local AI.
    package var allowed = true
    /// Since when work waits although the model is ready.
    package var waitingText: String?
    /// Why the waiting work could not be read.
    package var workError: String?
    /// Off, and the line says that config.yaml has to be corrected; an older
    /// CLI does not send it.
    package var fileBroken: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The model download that runs, stopped or failed; else nil.
    package var download: PullLine?
    /// The tested models' names by tag; an older CLI does not send it.
    package var modelNames: [String: String]?
    /// The saved choice, also while it can't come true. An older CLI sends
    /// none of these; then the work waits.
    package var whenUnavailable: LocalOnlyUnavailable?
    /// The organization lets ticked data go to a provider that would be called.
    package var cloudAllowed: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// The main AI provider is Claude or Codex.
    package var cloudCapable: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// This is an always-on host, where ticked data always waits.
    package var hostWaits: Bool? // swiftlint:disable:this discouraged_optional_boolean
    /// Calls sent to Claude or Codex in the last 7 days; nil when unreadable.
    package var sentWeek: Int?

    /// A tested model's name, else Ollama's tag.
    package func modelName(_ tag: String) -> String { modelNames?[tag] ?? tag }

    package var line: String {
        [text, waitingText ?? ""].filter { !$0.isEmpty }.joined(separator: " · ")
    }

    package var workErrorLine: String? {
        guard enabled, let workError, !workError.isEmpty else { return nil }
        return "Waiting work can't be read: \(workError)"
    }

    private enum CodingKeys: String, CodingKey {
        case state, text, models, enabled, sources, model, server, allowed, download
        case skippedWeek = "skipped_week"
        case onBattery = "on_battery"
        case waitingText = "waiting_text"
        case workError = "work_error"
        case fileBroken = "file_broken"
        case modelNames = "model_names"
        case whenUnavailable = "when_unavailable"
        case cloudAllowed = "cloud_allowed"
        case cloudCapable = "cloud_capable"
        case hostWaits = "host_waits"
        case sentWeek = "sent_week"
    }

    /// What the menu shows: Wait while sending can't come true, whatever is saved.
    package var unavailableChoice: LocalOnlyUnavailable {
        canSend ? whenUnavailable ?? .wait : .wait
    }

    private var canSend: Bool { cloudAllowed == true && cloudCapable == true && hostWaits == false }

    /// Why the menu is locked on Wait. An always-on host has no text for it.
    package enum SendingLock: Sendable { case organization, provider }
    package var sendingLock: SendingLock? {
        guard enabled, hostWaits != true else { return nil }
        if cloudAllowed == false { return .organization }
        return cloudCapable == false ? .provider : nil
    }

    /// While sending is allowed: which sources can leave.
    package var sendingLine: String? {
        guard enabled, unavailableChoice == .cloud, !sources.isEmpty else { return nil }
        return LocalOnlyCopy.sending(sourceNames)
    }

    /// What a saved `ai local set` lets out on top of this state, for when the
    /// new state can't be read. What it takes away is left to the next read:
    /// the line may say too much, never too little.
    mutating func addSending(saved args: [String]) {
        if args.contains("--when-unavailable=cloud") { whenUnavailable = .cloud }
        if args.contains("--enabled=true") { enabled = true }
        if args.contains("--add-source") { sources += args.suffix(1) }
    }

    /// Stays after the local model is back or the switch is off.
    package var sentLine: String? {
        guard let sentWeek, sentWeek > 0 else { return nil }
        return "\(sentWeek) \(sentWeek == 1 ? "item" : "items") sent to Claude or Codex this week"
    }

    /// The ticked sources in words: "Slack and Email".
    var sourceNames: String {
        LocalOnlySettings.names(sources.compactMap(LocalOnlySettings.Source.init))
    }

    package var isReady: Bool { state == "ready" }
    /// The file cannot be read as settings: the CLI takes only a change that
    /// says on or off.
    var isDamaged: Bool { state == "settings_unread" }
    /// Off, and the organization forbids turning it on: nothing can be changed.
    package var isLocked: Bool { !allowed && !enabled }

    package var skippedLine: String? {
        guard enabled, skippedWeek > 0 else { return nil }
        return skippedWeek == 1 ? "1 item skipped this week" : "\(skippedWeek) items skipped this week"
    }

    /// The model menu's choices: the installed ones, and the chosen one even
    /// when it is not among them.
    package var modelChoices: [String] {
        model.isEmpty || models.contains(model) ? models : [model] + models
    }

    /// Whether the owner may make this change now. Under a policy that forbids
    /// local AI only taking protection away is left; the CLI refuses the rest.
    package func allows(_ change: LocalOnlyChange) -> Bool {
        switch change {
        case .enabled(true): allowed && !model.isEmpty
        case .enabled(false): true
        case .source(_, false): enabled && (allowed || !isDamaged)
        case .source(_, true): enabled && allowed
        case .onBattery(false): allowed || (enabled && !isDamaged)
        case .model, .server, .onBattery(true): allowed
        case .whenUnavailable: canSend && enabled && !sources.isEmpty && (allowed || !isDamaged)
        }
    }
}

/// What happens to ticked data while the local model is unavailable
/// (`ai.local_only.when_unavailable`). An unknown word waits, as in Go.
package enum LocalOnlyUnavailable: String, CaseIterable, Decodable, Sendable {
    case wait, cloud

    package init(from decoder: any Decoder) throws {
        self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .wait
    }

    package var title: String {
        switch self {
        case .wait: "Wait"
        case .cloud: "Send to Claude or Codex"
        }
    }
}

/// One change on the screen, written at once by `watchtower ai local set`.
package enum LocalOnlyChange: Equatable, Sendable {
    case enabled(Bool)
    case source(String, Bool)
    case model(String)
    case server(String)
    case onBattery(Bool)
    case whenUnavailable(LocalOnlyUnavailable)

    /// Takes protection away, or stops the sending: never held up by an
    /// address still being typed.
    var turnsOff: Bool {
        switch self {
        case let .enabled(on), let .source(_, on), let .onBattery(on): !on
        case .whenUnavailable(let choice): choice == .wait
        case .model, .server: false
        }
    }

    var args: [String] {
        switch self {
        case .enabled(let on): ["--enabled=\(on)"]
        case let .source(id, on): [on ? "--add-source" : "--remove-source", id]
        case .model(let name): ["--model=\(name)"]
        case .server(let url): ["--server=\(url)"]
        case .onBattery(let on): ["--on-battery=\(on)"]
        case .whenUnavailable(let choice): ["--when-unavailable=\(choice.rawValue)"]
        }
    }
}

package enum LocalOnlyCopy {
    package static let title = "On This Mac Only"
    package static let mainSwitch = "Process selected data on this Mac only"
    package static let model = "Local model"
    package static let chooseModel = "Choose a model"
    package static let chooseModelFirst = "Choose a local model first"
    package static let server = "Local server"
    package static let onBattery = "Run on battery power"
    package static let whenUnavailable = "When the local model is unavailable"
    package static let otherProvider = "Sending needs Claude or Codex as your AI provider."
    package static func sending(_ sources: String) -> String {
        "Ticked data can leave this Mac: raw text from \(sources) goes to Claude or Codex when the local model has been missing for 30 minutes."
    }
    package static let sendingTitle = "Let ticked data leave this Mac?"
    package static func sendingQuestion(_ sources: String) -> String {
        "When the local server or model has been missing for 30 minutes, Watchtower will send raw text from \(sources) "
            + "to Claude or Codex. Work that is already waiting goes too."
    }
    package static let sendingIsFinal = "What was sent can't be taken back."
    package static let allowSending = "Allow Sending"
    package static let keepWaiting = "Keep Waiting"
    package static let sentTitle = "Sent to Claude or Codex"
    package static let sentKept = "Kept for 30 days. The text itself is not kept here."
    package static let sentUnreadable = "Couldn't read the list."
    package static let close = "Close"
    package static let tryAgain = "Try Again"
    package static let test = "Test"
    package static let confirmTitle = "Waiting work will go to Claude or Codex."
    package static let turnOff = "Turn Off"
    package static let cancel = "Cancel"
    /// The CLI's words for a save whose cause is only in its log.
    package static let notSaved = "Couldn't save this setting."
    package static let notCancelled = "The download couldn't be cancelled."
    /// The setup window, when what answers at the server's address is not Ollama.
    package static let otherProgramTitle = "Ollama doesn't answer"
    package static func otherProgram(at server: String) -> String { "Another program answers at \(server)." }
    package static let otherProgramFix = "Quit that program, or enter Ollama's address under Local server."
    package static let setUpFirst = "Set Up Local Model…"
    package static let setUp = "Set Up…"
    package static let show = "Show"
    /// The setup window's states that the mockup does not have. All its other
    /// words are in `LocalModelSetupScreen`.
    package static let settingsUnreadTitle = "Setup can't go on"
    package static let testBusyTitle = "The model wasn't tested"
    package static let testBusy = "The local model is busy with other work. Try again in a few minutes."
    package static let cancelFailedTitle = "The download may still be running"
    package static let cancelFailedRow = "Download not cancelled"
    /// Only VoiceOver says it: the spinner before the first answer.
    package static let checking = "Checking"
    /// Ollama's own cache (0.40.22 and later), outside our encrypted database.
    package static let cacheNote = "Ollama may keep working data from the texts it processes in its own cache on this Mac, "
        + "usually for 24 hours. To turn that off, set OLLAMA_KV_CACHE_DISK_SIZE=0 before Ollama starts."
    /// `ai.local_only.sources`, in display order.
    package static let sources = [("slack", "Slack"), ("email", "Email"), ("meetings", "Meetings")]
}

/// The On This Mac Only section. The app owns it, so a write under way
/// outlives the Settings window; a test ends with it. What it shows is what the CLI last read
/// from the file, also after a failed write.
@MainActor
@Observable
package final class LocalOnlySettingsModel {
    /// A change that would send waiting work to the cloud, not written yet.
    package struct Confirmation: Equatable, Sendable {
        let args: [String]
        /// How many kinds of waiting work and held images the owner is asked
        /// about. If another waits by the time of the answer, the CLI asks
        /// again; a longer backlog of the same kind does not.
        let waiting: Int
    }

    package private(set) var status: LocalOnlyStatus?
    /// The last known `sendingLine` while the state can't be read: the sending
    /// may go on.
    package private(set) var keptSendingLine: String?
    /// A change is being written and read back: the controls are off, so two
    /// quick clicks cannot be written in the wrong order.
    package private(set) var isSaving = false
    package private(set) var isTesting = false
    /// The last call's failure; a failed read or write.
    package private(set) var errorLine: String?
    /// The server field's text while it differs from the saved address.
    package var serverDraft: String?
    /// The last refused address and why: shown again after every read for as
    /// long as the field holds that address.
    @ObservationIgnored private var serverRefusal: (address: String, reason: String)?
    package var confirmation: Confirmation?
    /// Asked before **Send to Claude or Codex** is saved.
    package struct SendingQuestion: Identifiable, Equatable, Sendable {
        package let text: String
        /// One question at a time: a new text changes the open window.
        package var id: Bool { true }
    }
    package var sendingQuestion: SendingQuestion?
    /// The window with what was sent, while it is open.
    package var sentList: LocalSentList?
    /// Why the last test failed, until the next look at the state. A line of
    /// its own: the status line keeps its reason and waiting time. Nil when
    /// that line gives the same reason.
    package private(set) var testFailure: String?

    /// The section is on screen. A question that comes after it closed is
    /// dropped: nothing was changed, and nobody would answer it.
    @ObservationIgnored package private(set) var isOpen = false
    @ObservationIgnored private var testRun: Task<Void, Never>?
    /// Counts reads and writes: a read that a later one overtook is dropped.
    @ObservationIgnored private var generation = 0
    /// The file was saved elsewhere while a write reads back: that answer may
    /// be older.
    @ObservationIgnored private var isReadOld = false
    /// Counts saved changes: a test of the settings before one is dropped.
    @ObservationIgnored private var changes = 0
    @ObservationIgnored private let makeRunner: @Sendable () -> any CLIRunnerProtocol
    @ObservationIgnored private let configPath: () -> String
    @ObservationIgnored private let onSaved: () -> Void

    package init(
        makeRunner: @escaping @Sendable () -> any CLIRunnerProtocol, configPath: @escaping () -> String, onSaved: @escaping () -> Void = {}
    ) {
        self.makeRunner = makeRunner
        self.configPath = configPath
        self.onSaved = onSaved
    }

    package func opened() async {
        isOpen = true
        await refresh()
    }

    /// A write under way goes on; a test does not (its process ends). An
    /// address that was not saved goes with its reason.
    package func closed() {
        isOpen = false
        confirmation = nil
        sendingQuestion = nil
        sentList = nil
        dropServerDraft()
        testRun?.cancel()
    }

    private func dropServerDraft() {
        serverDraft = nil
        if errorLine == serverRefusal?.reason { errorLine = nil }
        serverRefusal = nil
    }

    package func refresh() async {
        guard !isSaving else {
            isReadOld = true // the write reads back itself
            return
        }
        await read(clearsError: true)
    }

    private func read(clearsError: Bool) async {
        generation += 1
        let mine = generation
        do {
            let data = try await makeRunner().run(args: command("status"))
            let read = try JSONDecoder().decode(LocalOnlyStatus.self, from: data)
            guard mine == generation else { return }
            status = read
            keptSendingLine = nil
            updateSendingQuestion()
            testFailure = nil
            if clearsError || errorLine == nil {
                errorLine = serverRefusal.flatMap { $0.address == unsavedServer ? $0.reason : nil }
            }
        } catch {
            // Cancelled: the section closed, and reads again when it opens.
            guard mine == generation, !Task.isCancelled else { return }
            testFailure = nil
            if let status { keptSendingLine = status.sendingLine }
            status = nil // what is saved is not known, so nothing else is claimed
            updateSendingQuestion()
            errorLine = Self.reason(error)
        }
    }

    /// The question names what is ticked now, and goes when nothing can be sent.
    private func updateSendingQuestion() {
        guard sendingQuestion != nil else { return }
        sendingQuestion = status.flatMap {
            $0.allows(.whenUnavailable(.cloud)) ? SendingQuestion(text: LocalOnlyCopy.sendingQuestion($0.sourceNames)) : nil
        }
    }

    /// Writes `change`, or asks first (`confirmation`) when the CLI answers
    /// that waiting work would go to the cloud. An address still being typed
    /// is saved first, on its own: a refused one stays in the field with its
    /// reason and holds up nothing. The first model goes before it: damaged
    /// settings take an address only with a model.
    package func change(_ change: LocalOnlyChange) async {
        var writes = [args(change)]
        if !change.turnsOff, let typed = unsavedServer, change != .server(typed) {
            var isFirstModel = false
            if case .model = change { isFirstModel = status?.model.isEmpty == true }
            writes.insert(args(.server(typed)), at: isFirstModel ? 1 : 0)
        }
        await write(writes)
    }

    /// The screen shows damaged settings on, so any other change than the
    /// switch keeps them on and repairs them.
    private func args(_ change: LocalOnlyChange) -> [String] {
        if case .enabled = change { return change.args }
        return (status?.isDamaged == true ? LocalOnlyChange.enabled(true).args : []) + change.args
    }

    /// Saves the typed address, if it is not the saved one.
    package func commitServer() async {
        guard let typed = unsavedServer else {
            dropServerDraft()
            return
        }
        await change(.server(typed))
    }

    /// Before anything that uses the address the field shows: saves it. False
    /// when it was not saved, or nobody waits any more.
    package func isServerSaved() async -> Bool {
        await commitServer()
        return unsavedServer == nil && isOpen
    }

    /// The menu's choice. Waiting is saved at once, sending only after the
    /// owner allowed it.
    package func choose(_ choice: LocalOnlyUnavailable) async {
        guard let status, status.allows(.whenUnavailable(choice)), choice != status.unavailableChoice else { return }
        switch choice {
        case .wait: await change(.whenUnavailable(.wait))
        case .cloud: if isOpen { sendingQuestion = SendingQuestion(text: LocalOnlyCopy.sendingQuestion(status.sourceNames)) }
        }
    }

    /// The answer to `sendingQuestion`. Nothing is saved when sending can't
    /// come true any more.
    package func allowSending() async {
        guard sendingQuestion != nil, !isSaving else { return }
        sendingQuestion = nil
        guard status?.allows(.whenUnavailable(.cloud)) == true else { return }
        await change(.whenUnavailable(.cloud))
    }

    package func keepWaiting() { sendingQuestion = nil }

    package func showSent() {
        sentList = LocalSentList { [self] in try await makeRunner().run(args: command("sent")) }
    }

    package func confirm(_ asked: Confirmation) async {
        confirmation = nil
        await write([asked.args], confirmed: asked.waiting)
    }

    private var unsavedServer: String? {
        guard let typed = serverDraft?.trimmingCharacters(in: .whitespacesAndNewlines), typed != status?.server else { return nil }
        return typed
    }

    private struct SetAnswer: Decodable {
        let saved: Bool
        let waiting: Int
    }

    /// Makes the `writes` one after another, then reads the state once.
    private func write(_ writes: [[String]], confirmed: Int? = nil) async {
        guard !isSaving else { return }
        isSaving = true
        defer { isSaving = false }
        errorLine = nil
        var known = status
        for args in writes {
            do {
                if try await set(args, confirmed: confirmed) { known?.addSending(saved: args) }
            } catch {
                let reason = Self.reason(error)
                if let address = Self.server(in: args) { serverRefusal = (address, reason) }
                errorLine = reason
            }
        }
        repeat {
            isReadOld = false
            await read(clearsError: false)
        } while isReadOld
        if status == nil, let known { keptSendingLine = known.sendingLine }
    }

    /// Whether it was saved; else the CLI asks first.
    private func set(_ args: [String], confirmed: Int?) async throws -> Bool {
        let allowed = confirmed.map { ["--confirm-waiting", String($0)] } ?? []
        let data = try await makeRunner().run(args: command("set") + args + allowed)
        let answer = try JSONDecoder().decode(SetAnswer.self, from: data)
        if answer.saved {
            changes += 1
            if Self.server(in: args) != nil { dropServerDraft() }
            onSaved()
        } else if isOpen {
            confirmation = Confirmation(args: args, waiting: answer.waiting)
        }
        return answer.saved
    }

    /// The address a `set` writes, if it writes one.
    private static func server(in args: [String]) -> String? {
        args.first { $0.hasPrefix("--server=") }.map { String($0.dropFirst("--server=".count)) }
    }

    private struct TestAnswer: Decodable {
        let ok: Bool
        let text: String
    }

    /// The CLI stops a test after 5 minutes and says so; this one is for a CLI
    /// that does not.
    private static let testLimit: TimeInterval = 330

    /// Runs one made-up prompt on the local model at the address the field
    /// shows, which is saved first; a refused one is not tested.
    package func test() async {
        guard !isTesting else { return }
        isTesting = true
        defer { isTesting = false }
        testFailure = nil
        errorLine = nil
        guard await isServerSaved() else { return }
        let run = Task { await runTest() }
        testRun = run
        await run.value
        testRun = nil
    }

    private func runTest() async {
        let before = changes
        var failure: String?
        do {
            let data = try await makeRunner().runModel(args: command("test"), origin: .owner, timeout: Self.testLimit, stdin: nil)
            let answer = try JSONDecoder().decode(TestAnswer.self, from: data)
            failure = answer.ok ? nil : answer.text
        } catch {
            failure = Self.reason(error)
        }
        guard before == changes, !isSaving, !Task.isCancelled else { return }
        await read(clearsError: true) // the model is loaded now, so its context is known
        guard let failure, before == changes, !Task.isCancelled else { return }
        if status?.text.hasPrefix(failure) != true { testFailure = failure }
    }

    private func command(_ verb: String) -> [String] {
        ["--config", configPath(), "ai", "local", verb, "--json"]
    }

    /// The CLI's own words: stderr's last line without cobra's "Error: ".
    nonisolated package static func reason(_ error: Error) -> String {
        guard case let CLIRunnerError.nonZeroExit(code, stderr) = error else { return error.localizedDescription }
        let text = InboxFoldersCLI.lastLine(stderr)
        if text.isEmpty { return "watchtower exited with code \(code)" }
        return text.hasPrefix("Error: ") ? String(text.dropFirst("Error: ".count)) : text
    }
}

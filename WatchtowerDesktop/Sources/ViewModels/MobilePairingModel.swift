import CoreGraphics
import Foundation
import WatchtowerCore

/// One `watchtower hub pair --json --stream` child: its stdout lines (ending
/// at EOF), a line to its stdin, its exit once reaped, and a stop (SIGTERM to
/// its group, idempotent).
struct HubPairSession: Sendable {
    let lines: AsyncStream<String>
    let send: @Sendable (String) -> Void
    /// The failure text when the child exited non-zero, else nil.
    let failure: @Sendable () async -> String?
    let stop: @Sendable () -> Void
}

/// Starts the pairing stream. Production: `HubPairCLIStreamer`.
@MainActor
protocol HubPairStreaming {
    func startPairing() async throws -> HubPairSession
}

/// The pairing sheet of Settings → Mobile over `hub pair --json --stream`
/// (go hub plan 3 Task 23, Plan 1a Task 15): the QR from the `qr` event and
/// its countdown, waiting, the four-digit code to check (`sas`) with the
/// phone's grants, Link and Refuse (`answerLine` on the child's stdin), then
/// linked or refused. An answer locks the code step until the hub's outcome.
/// A `sas` line with a new question replaces the code, the warning and the
/// grants and asks again, also after Link; a reprint keeps the owner's choice.
/// A code that reaches 0 ends the stream and says it expired; New code and
/// Show a new code start a new stream. Closing the sheet stops the child.
@MainActor
@Observable
final class MobilePairingModel: Identifiable {
    enum Step: Equatable {
        case starting
        case qr(URL, expires: Date)
        case waiting
        /// `typingRequested` is the hello's typing request; `linkedBefore`:
        /// the hub knows the phone, so its grants start from the saved ones.
        case sas( // swiftlint:disable:this enum_case_associated_values_count
            code: String, phone: String, deviceID: String, typingRequested: Bool, linkedBefore: Bool
        )
        case linked(phone: String, deviceID: String)
        case refused(String)
        case failed(String)
    }

    /// The owner's answer to the question on screen, its outcome not in yet.
    enum Sent: Equatable { case link, refuse }

    // MARK: Copy (mockups §11–§13, today's MobileLinkSheet strings)

    nonisolated static let title = "Use Watchtower on iPhone"
    nonisolated static let startingText = "Making a code…"
    nonisolated static let scanText = "Scan it with the iPhone camera or the Watchtower app."
    nonisolated static let waitingText = "Waiting for your phone…"
    nonisolated static let checkCodeText = "Check that your iPhone shows the same code"
    nonisolated static let linkedDetail = "It shows this Mac's board and sessions now."
    nonisolated static let newCodeTitle = "New code"
    nonisolated static let showNewCodeTitle = "Show a new code"
    nonisolated static let tryAgainTitle = "Try again"
    nonisolated static let doneTitle = "Done"
    nonisolated static let cancelTitle = "Cancel"
    nonisolated static let linkTitle = "Link"
    nonisolated static let refuseTitle = "Refuse"
    nonisolated static let qrAccessibilityLabel = "Link code"
    nonisolated static let unknownRefusal = "The phone could not be linked."
    /// A `sas` line without the phone's starting grants: that hub would ignore the owner's choice.
    nonisolated static let hubTooOldText = "The hub is out of date: restart Watchtower, then link again."

    nonisolated static func expiresText(_ seconds: Int) -> String {
        "Expires in \(String(format: "%d:%02d", seconds / 60, seconds % 60))"
    }

    /// Q6 (#2191): the warning under the code when Link moves the Mac from
    /// iCloud to Relay. A hub without a name reads "this Mac".
    nonisolated static func relayMoveWarning(_ mac: String) -> String {
        let name = mac.trimmingCharacters(in: .whitespacesAndNewlines)
        return "Linking this iPhone moves \(name.isEmpty ? "this Mac" : name) to Relay. "
            + "iPhones linked over iCloud without Relay lose their connection until they subscribe."
    }

    /// #2488 C: under the code when it is Relay-only (iCloud off with a relay,
    /// or a hub that already runs over Relay): only a subscribed iPhone links.
    nonisolated static func relayOnlyNoICloudWarning(_ account: String) -> String {
        if account == "no_account" {
            return "iCloud is off on this Mac, so this code links only an iPhone with a Relay subscription. "
                + "Turn on iCloud to link any iPhone for free."
        }
        return "iCloud can't be used on this Mac, so this code links only an iPhone with a Relay subscription."
    }
    nonisolated static let relayOnlyTransportWarning =
        "This Mac runs over Relay: only an iPhone with a Relay subscription can link it."

    nonisolated static func linkQuestion(_ phone: String) -> String { "Link \u{201C}\(phone)\u{201D}?" }
    nonisolated static func linkedTitle(_ phone: String) -> String { "Linked \(phone)" }
    /// The linked step's grants box (#2865, mockup frame 2).
    nonisolated static func grantsTitle(_ phone: String) -> String { "What \(phone) may do" }

    /// The sentence for a `refused` reason (`wire.Refused*`).
    nonisolated static func refusalText(_ reason: String) -> String {
        switch reason {
        case "used_code": "This code was already used."
        case "expired_code": "This code expired."
        case "unknown_code": "The phone sent a code this Mac does not know."
        case "not_confirmed": "Not linked: the code was not confirmed."
        case "too_many_requests": "Too many phones tried this code."
        default: unknownRefusal
        }
    }

    /// The one action after a refusal: a new code for a known reason, else Try again.
    nonisolated static func refusalAction(_ reason: String) -> String {
        refusalText(reason) == unknownRefusal ? tryAgainTitle : showNewCodeTitle
    }

    private(set) var step: Step = .starting
    /// The QR of the code on screen (kept while waiting), rendered once per code.
    private(set) var qrImage: CGImage?
    private(set) var remainingSeconds = 0
    /// Set on a `sas` line whose `moves_to_relay` is true (Task 4's hub
    /// decides it), also while the step is locked; cleared by `start()` and
    /// every step after the code.
    private(set) var relayMoveWarning: String?
    /// Set when the code this Mac issues is Relay-only; shown with a code on screen.
    /// Read from the hub status again at every `start()` (a code already on
    /// screen is not relabelled, the next one is).
    private(set) var relayOnlyWarning: String?
    @ObservationIgnored private let relayOnlyProvider: @MainActor () -> String?
    /// Settings → Mobile's count of started hub reads, taken on `linked`.
    @ObservationIgnored private let readMark: @MainActor () -> Int
    /// The phone's row from a Settings → Mobile read started after the given
    /// mark (nil before one succeeded); it reads the settings model, so the
    /// sheet follows its refreshes.
    @ObservationIgnored private let phoneLookup: @MainActor (String, Int) -> MobileSettingsModel.PhoneRow?
    @ObservationIgnored private var linkedMark = 0
    /// Runs once on `linked`: Settings → Mobile reads the phones again.
    @ObservationIgnored private let onLinked: @MainActor () async -> Void
    /// The read `onLinked` started (tests await it).
    @ObservationIgnored private(set) var linkedRefresh: Task<Void, Never>?

    /// What one `sas` line asks: the owner's answer names exactly these.
    struct Question: Equatable {
        let code: String
        /// False when the line has no key (an older CLI).
        let movesToRelay: Bool
        /// The waiting request's opaque id; empty from an older CLI or hub.
        let request: String
    }

    /// The question on screen (only in `.sas`). Link and Refuse capture it
    /// when the sheet is drawn and hand it back to `confirm`.
    private(set) var question: Question?
    /// The grants the switches show (only in `.sas`): the hub's starting
    /// values, then the owner's changes. Link sends them.
    private(set) var choice: PairingGrants?
    /// Set while the code step is locked: the answer is out, its outcome is awaited.
    private(set) var sent: Sent?
    var isLocked: Bool { sent != nil }

    var countdownText: String { Self.expiresText(remainingSeconds) }

    /// What the phone gets after Link, for the read-only box (only in `.sas`).
    var grantsPreview: PairingGrantsPreview? {
        guard case let .sas(_, _, _, typingRequested, linkedBefore) = step, let choice else { return nil }
        return PairingGrantsPreview(
            chat: choice.chat, typing: choice.typing, startSessions: choice.startSessions, permissions: choice.permissions,
            typingRequested: typingRequested, relink: linkedBefore
        )
    }

    /// The linked phone's row (only in `.linked`); nil until a read Settings
    /// started after the link has it ("Loading…"): an older row has the old grants.
    var linkedPhone: MobileSettingsModel.PhoneRow? {
        guard case let .linked(_, deviceID) = step else { return nil }
        return phoneLookup(deviceID, linkedMark)
    }
    /// The code is on screen: the QR shows, with its countdown.
    var showsCode: Bool {
        switch step {
        case .qr, .waiting: qrImage != nil
        default: false
        }
    }

    @ObservationIgnored private let streamer: (any HubPairStreaming)?
    @ObservationIgnored private let macName: String
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let sleep: @Sendable (Duration) async -> Void
    @ObservationIgnored private var session: HubPairSession?
    @ObservationIgnored private(set) var reader: Task<Void, Never>?
    @ObservationIgnored private var countdown: Task<Void, Never>?
    @ObservationIgnored private var expiresAt: Date?
    @ObservationIgnored private var phone = ""
    @ObservationIgnored private var deviceID = ""
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var closed = false

    init(
        streamer: (any HubPairStreaming)?,
        macName: String = "",
        relayOnlyWarning: @escaping @MainActor () -> String? = { nil },
        readMark: @escaping @MainActor () -> Int = { 0 },
        phoneLookup: @escaping @MainActor (String, Int) -> MobileSettingsModel.PhoneRow? = { _, _ in nil },
        onLinked: @escaping @MainActor () async -> Void = {},
        now: @escaping () -> Date = { Date() },
        sleep: @escaping @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.streamer = streamer
        self.macName = macName
        self.relayOnlyProvider = relayOnlyWarning
        self.relayOnlyWarning = relayOnlyWarning()
        self.readMark = readMark
        self.phoneLookup = phoneLookup
        self.onLinked = onLinked
        self.now = now
        self.sleep = sleep
    }

    /// Starts a pairing (the sheet appeared, New code, Show a new code, Try again).
    func start() async {
        stopSession()
        guard !closed else { return }
        generation += 1
        let run = generation
        relayOnlyWarning = relayOnlyProvider()
        step = .starting
        qrImage = nil
        phone = ""
        deviceID = ""
        linkedRefresh = nil
        clearQuestion()
        guard let streamer else {
            step = .failed(CLIRunnerError.binaryNotFound.localizedDescription)
            return
        }
        let started: HubPairSession
        do {
            started = try await streamer.startPairing()
        } catch {
            if run == generation { step = .failed(error.localizedDescription) }
            return
        }
        guard run == generation, !closed else {
            started.stop()
            return
        }
        session = started
        reader = Task { [weak self] in
            for await line in started.lines {
                guard let self, run == self.generation else { return }
                self.receive(line)
            }
            let failure = await started.failure()
            guard let self, run == self.generation else { return }
            self.streamEnded(failure)
        }
    }

    /// Turns one switch of the code step; does nothing once an answer is out or outside `.sas`.
    func setGrant(_ grant: PairingGrants.Kind, _ on: Bool) {
        guard !isLocked else { return }
        choice?.set(grant, on)
    }

    /// Link (true) or Refuse (false) for `shown`, the question the owner saw
    /// when the sheet was drawn; Link carries the chosen grants. Sends nothing
    /// unless `shown` is still the question on screen and not answered yet: a
    /// click queued behind a newer `sas` line, or a second click, answers
    /// nothing. The step stays, locked, until the outcome. If the phone's
    /// request changed after the answer, the hub answers `code_changed`, the
    /// CLI prints the current `sas` line and waits, and the sheet asks again
    /// (see `ask`).
    func confirm(_ ok: Bool, answering shown: Question) {
        guard case .sas = step, !isLocked, question == shown, let session else { return }
        session.send(Self.answerLine(confirm: ok, shown, grants: choice))
        markSent(ok ? .link : .refuse)
    }

    /// `{"code":…,"confirm":…,"grants":{…},"moves_to_relay":…,"request":…}` on
    /// the child's stdin (one line). `grants` is the owner's choice, on a yes
    /// only; every other key is copied from the `sas` line the owner answered,
    /// with a no as well. `request` is empty when the line had none or an
    /// empty one (an older CLI or hub); the CLI then decides whether the
    /// answer can stand.
    ///
    /// Built by hand, so it cannot fail: literal Bools and two strings quoted
    /// by `jsonString`, which escapes every character JSON requires.
    nonisolated static func answerLine(confirm: Bool, _ shown: Question, grants: PairingGrants?) -> String {
        let chosen = confirm ? grants.map { "\"grants\":\($0.json)," } ?? "" : ""
        return "{\"code\":\(jsonString(shown.code)),\"confirm\":\(confirm),\(chosen)"
            + "\"moves_to_relay\":\(shown.movesToRelay),\"request\":\(jsonString(shown.request))}"
    }

    /// A JSON string literal: quotes, backslash and control characters escaped.
    nonisolated static func jsonString(_ text: String) -> String {
        var out = "\""
        for scalar in text.unicodeScalars {
            switch scalar {
            case "\"": out += "\\\""
            case "\\": out += "\\\\"
            case _ where scalar.value < 0x20: out += String(format: "\\u%04x", scalar.value)
            default: out.unicodeScalars.append(scalar)
            }
        }
        return out + "\""
    }

    /// Locks the code step after an answer was sent (the design shots call it directly).
    func markSent(_ answer: Sent) {
        guard case .sas = step else { return }
        sent = answer
    }

    /// The sheet closed: the stream stops, nothing more is shown.
    func cancel() {
        closed = true
        generation += 1
        stopSession()
    }

    private func stopSession() {
        countdown?.cancel()
        countdown = nil
        reader?.cancel()
        reader = nil
        session?.stop()
        session = nil
    }

    // MARK: - The stream

    private struct Line: Decodable {
        let event: String
        let url: String?
        let expiresAt: String?
        let name: String?
        let code: String?
        let reason: String?
        /// Absent from an older CLI: no warning.
        let movesToRelay: Bool? // swiftlint:disable:this discouraged_optional_boolean
        /// The waiting request's opaque id (Task 4); a replacement has a new one.
        let request: String?
        let deviceID: String?
        /// The phone's hello asks to type (#2865); absent from an older CLI.
        let typingRequested: Bool? // swiftlint:disable:this discouraged_optional_boolean
        /// What the phone starts with; absent or unusable from an older hub.
        let grants: Grants?
        let linkedBefore: Bool? // swiftlint:disable:this discouraged_optional_boolean

        /// Never fails to decode, so bad grants do not lose the whole line.
        struct Grants: Decodable {
            /// Nil unless the hub said all four, each as a bool. Starting
            /// sessions counts only with typing: the hub refuses it alone.
            let usable: PairingGrants?

            enum CodingKeys: String, CodingKey {
                case chat, typing, permissions
                case startSessions = "start_sessions"
            }

            init(from decoder: any Decoder) {
                guard let keys = try? decoder.container(keyedBy: CodingKeys.self),
                      let chat = try? keys.decode(Bool.self, forKey: .chat),
                      let typing = try? keys.decode(Bool.self, forKey: .typing),
                      let startSessions = try? keys.decode(Bool.self, forKey: .startSessions),
                      let permissions = try? keys.decode(Bool.self, forKey: .permissions)
                else {
                    usable = nil
                    return
                }
                usable = PairingGrants(chat: chat, typing: typing, startSessions: startSessions && typing, permissions: permissions)
            }
        }

        enum CodingKeys: String, CodingKey {
            case event, url, name, code, reason, request, grants
            case expiresAt = "expires_at"
            case movesToRelay = "moves_to_relay"
            case deviceID = "device_id"
            case typingRequested = "typing_requested"
            case linkedBefore = "linked_before"
        }
    }

    /// One line of the stream (the design shots feed their own). A failed
    /// step is final: only `start()` leaves it.
    func receive(_ text: String) {
        if case .failed = step { return }
        guard let data = text.data(using: .utf8), let line = try? JSONDecoder().decode(Line.self, from: data) else { return }
        switch line.event {
        case "qr":
            guard let raw = line.url, let url = URL(string: raw) else { return }
            let expires = line.expiresAt.flatMap(MobileHubCLI.date) ?? now().addingTimeInterval(600)
            expiresAt = expires
            clearQuestion()
            qrImage = LinkQRCode.cgImage(for: raw)
            step = .qr(url, expires: expires)
            startCountdown()
        case "waiting":
            if case .qr = step { step = .waiting }
        case "sas":
            guard let starting = line.grants?.usable else {
                failOnOldHub()
                return
            }
            ask(line, starting: starting)
        case "linked":
            if let id = line.deviceID, !id.isEmpty { deviceID = id }
            if linkedRefresh == nil { linkedMark = readMark() }
            finish(.linked(phone: phone, deviceID: deviceID))
            guard linkedRefresh == nil else { return }
            linkedRefresh = Task { [onLinked] in await onLinked() }
        case "refused":
            finish(.refused(line.reason ?? ""))
        default:
            break
        }
    }

    /// The latest `sas` line is current. A new question replaces the code, the
    /// warning and the grants, and after an answer it asks again
    /// (`code_changed`, or a yes the CLI could not bind). A reprint of the
    /// question on screen (same phone, code, move and request) keeps the
    /// owner's choice, and stays locked while its answer is on its way; without
    /// a request id that cannot be told, so it unlocks.
    private func ask(_ line: Line, starting: PairingGrants) {
        let asked = Question(code: line.code ?? "", movesToRelay: line.movesToRelay == true, request: line.request ?? "")
        let id = line.deviceID ?? ""
        let reprint = asked == question && id == deviceID
        phone = line.name ?? ""
        deviceID = id
        if !reprint { choice = starting }
        if !reprint || asked.request.isEmpty { sent = nil }
        countdown?.cancel()
        question = asked
        relayMoveWarning = asked.movesToRelay ? Self.relayMoveWarning(macName) : nil
        step = .sas(
            code: asked.code, phone: phone, deviceID: id,
            typingRequested: line.typingRequested == true, linkedBefore: line.linkedBefore == true
        )
    }

    /// Ends the pairing without an answer. The new generation drops the lines
    /// the stream has queued already.
    private func failOnOldHub() {
        generation += 1
        stopSession()
        finish(.failed(Self.hubTooOldText))
    }

    /// The stream ended without linked or refused: the CLI's failure, or the
    /// generic refusal (the design shots end their own).
    func streamEnded(_ failure: String?) {
        switch step {
        case .linked, .refused, .failed: return
        default: finish(.failed(failure ?? Self.unknownRefusal))
        }
    }

    private func finish(_ last: Step) {
        step = last
        clearQuestion()
        countdown?.cancel()
        countdown = nil
        session = nil
    }

    /// No question on screen: nothing to choose, answer or warn about.
    private func clearQuestion() {
        question = nil
        choice = nil
        sent = nil
        relayMoveWarning = nil
    }

    private func startCountdown() {
        countdown?.cancel()
        let run = generation
        countdown = Task { [weak self, sleep] in
            while !Task.isCancelled {
                guard let self, run == self.generation, self.tick() else { return }
                await sleep(.seconds(1))
            }
        }
    }

    /// One countdown step; false once the code is gone. At 0 the stream
    /// stops and the code reads as expired.
    @discardableResult
    func tick() -> Bool {
        guard showsCode, let expiresAt else { return false }
        remainingSeconds = max(0, Int(expiresAt.timeIntervalSince(now()).rounded(.down)))
        guard remainingSeconds <= 0 else { return true }
        stopSession()
        finish(.refused("expired_code"))
        return false
    }
}

/// `hub pair --json --stream` through the app's `watchtower` binary, over
/// `CodeCLIProcess` (its own process group, reaped).
struct HubPairCLIStreamer: HubPairStreaming {
    nonisolated static let args = ["hub", "pair", "--json", "--stream"]
    let binaryPath: String

    func startPairing() async throws -> HubPairSession {
        try await Self.launch(binaryPath: binaryPath, args: Self.args)
    }

    /// One `watchtower … --json --stream` child as a session: its stdout
    /// lines, a line to its stdin, its failure once reaped, a stop to its
    /// group (`aoh accept`, `aoh signin`, `aoh unlink` use it too).
    static func launch(binaryPath: String, args: [String]) async throws -> HubPairSession {
        let environment = await Constants.resolvedEnvironmentAsync()
        let process = try CodeCLIProcess.launch(executable: binaryPath, arguments: args, environment: environment)
        let output = process.output
        let lines = AsyncStream<String> { continuation in
            let reader = Task.detached {
                var splitter = NDJSONLineSplitter()
                for await chunk in output {
                    for line in splitter.append(chunk) { continuation.yield(line) }
                }
                if let tail = splitter.finish() { continuation.yield(tail) }
                continuation.finish()
            }
            continuation.onTermination = { _ in reader.cancel() }
        }
        return HubPairSession(
            lines: lines,
            send: { process.sendLine($0) },
            failure: {
                let exit = await process.exitStatus
                guard !exit.succeeded else { return nil }
                return MobileHubCLI.reason(CLIRunnerError.nonZeroExit(code: exit.status, stderr: exit.stderr))
            },
            stop: { process.terminateGroup() }
        )
    }
}

import Foundation
import GRDB
import WatchtowerCore

/// Answers a Quick ask from an option pressed on the owner's Stream Deck (spec
/// 2026-12-25 Stream Deck answers §5, AGENT-07). The message comes over the
/// distributed notification bus, where any process of this user can post, so
/// it counts only with a valid MAC under the key in the login keychain, young,
/// not repeated, and with the screen unlocked. It then runs the function the
/// card's own button runs. A refusal writes and shows nothing.
///
/// Apart from `NotificationForwarding`, which stays navigation-only.
@MainActor
final class StreamDeckAnswerReceiver {
    nonisolated static let notificationName = Notification.Name("com.watchtower.desktop.deck-answer")
    /// Seconds a press may be old, or ahead of this Mac's clock.
    static let maxAge: TimeInterval = 4
    static let maxAhead: TimeInterval = 1
    /// How long a used nonce is remembered: longer than a press stays young,
    /// even when the wall clock is moved back a little.
    static let nonceMemory: Duration = .seconds(30)

    enum Refusal: String {
        case off, unreadable, otherKey, old, repeated, locked, notOpenYet
        case askClosed, notQuick, badOption, keyUnreadable, badMAC, readFailed
    }

    struct Environment {
        var now: () -> Date
        /// Monotonic, so moving the wall clock never brings a nonce back.
        var uptime: () -> Duration
        var isLocked: () -> Bool
        /// Nil until the workspace is open.
        var workbenches: () -> WorkbenchesViewModel?
        var log: (String) -> Void
    }

    /// A refusal with its error's code, when an error caused it.
    private struct Refused: Error {
        let refusal: Refusal
        var detail: String?

        init(_ refusal: Refusal, detail: String? = nil) {
            self.refusal = refusal
            self.detail = detail
        }
    }

    private let keys: StreamDeckKeyStore
    private let environment: Environment
    /// Used nonces and when (`uptime`) each was used.
    private var nonces: [String: Duration] = [:]

    init(keys: StreamDeckKeyStore, environment: Environment) {
        self.keys = keys
        self.environment = environment
    }

    /// The running app's receiver.
    static func live() -> StreamDeckAnswerReceiver {
        let log: (String) -> Void = { NSLog("%@", $0) }
        let start = ContinuousClock.now
        return StreamDeckAnswerReceiver(
            keys: StreamDeckKeyStore(defaults: .standard, keychain: LoginKeychain(), log: log),
            environment: Environment(
                now: { Date() },
                uptime: { ContinuousClock.now - start },
                isLocked: OwnerPresenceCenter.sessionScreenIsLocked,
                workbenches: { NotificationDelegate.sharedAppState?.workbenchesViewModel },
                log: log))
    }

    /// Hands each message to `receiver` for as long as the returned token is
    /// registered; the app keeps it for its whole life and drops the token.
    /// `name` is another one only in a test.
    @discardableResult
    static func observe(
        _ receiver: StreamDeckAnswerReceiver, name: Notification.Name = notificationName
    ) -> any NSObjectProtocol {
        DistributedNotificationCenter.default().addObserver(forName: name, object: nil, queue: .main) { notification in
            // No object is a message that does not parse: refused and logged.
            let raw = notification.object as? String ?? ""
            Task { @MainActor in await receiver.receive(raw) }
        }
    }

    /// Nil when the answer was handed to `answerQuick`, which reports its own
    /// failures on the Mac.
    @discardableResult
    func receive(_ raw: String) async -> Refusal? {
        let message = StreamDeckMessage.parse(raw)
        do {
            try await answer(message)
            return nil
        } catch {
            // The reason and the ask's number only: never a text of the ask.
            let press = message.map { "press on ask #\($0.ask) refused" } ?? "press refused"
            let detail = error.detail.map { " (\($0))" } ?? ""
            environment.log("StreamDeckAnswer: \(press): \(error.refusal.rawValue)\(detail)")
            return error.refusal
        }
    }

    /// The checks in the spec's order: what needs no ask first, then the ask
    /// as stored, then the MAC, which covers the stored label.
    private func answer(_ parsed: StreamDeckMessage?) async throws(Refused) {
        guard let keyID = keys.keyID else { throw Refused(.off) }
        guard let message = parsed, message.v == 1 else { throw Refused(.unreadable) }
        guard message.key == keyID else { throw Refused(.otherKey) }
        try checkAge(message)
        guard !isUsed(message.nonce) else { throw Refused(.repeated) }
        guard !environment.isLocked() else { throw Refused(.locked) }
        guard let workbenches = environment.workbenches() else { throw Refused(.notOpenYet) }

        guard let ask = try await storedAsk(message, in: workbenches.asks), ask.isOpen else { throw Refused(.askClosed) }
        guard let row = OwnerAskQuickRow(ask: ask), !row.choices.isEmpty,
              let question = ask.payload.questions.first else { throw Refused(.notQuick) }
        // The stored order; the row puts the recommended option first.
        guard question.options.indices.contains(message.option) else { throw Refused(.badOption) }
        let label = question.options[message.option].label

        guard message.hasValidMAC(key: try signingKey(), questionID: question.id, label: label) else { throw Refused(.badMAC) }
        // Again: a copy of this press may have passed during the read. Only a
        // valid press uses its nonce up, so a forged one cannot block it.
        guard !isUsed(message.nonce) else { throw Refused(.repeated) }
        nonces[message.nonce] = environment.uptime()
        // The read may have waited: the press can be too old by now, or the Mac locked.
        try checkAge(message)
        guard !environment.isLocked() else { throw Refused(.locked) }
        await workbenches.answerQuick(ask, with: row.answer(picking: label))
    }

    private func checkAge(_ message: StreamDeckMessage) throws(Refused) {
        // In Double: `at` is any Int64, and integer arithmetic could overflow.
        let age = environment.now().timeIntervalSince1970 - Double(message.at)
        guard age <= Self.maxAge, age >= -Self.maxAhead else { throw Refused(.old) }
    }

    private func isUsed(_ nonce: String) -> Bool {
        let now = environment.uptime()
        nonces = nonces.filter { now - $0.value <= Self.nonceMemory }
        return nonces[nonce] != nil
    }

    private func storedAsk(_ message: StreamDeckMessage, in asks: OwnerAsksViewModel) async throws(Refused) -> OwnerAsk? {
        do {
            return try await asks.storedAsk(askID: message.ask, projectID: message.project)
        } catch {
            // A row that does not decode may quote its text in the error.
            let code = (error as? DatabaseError).map { "SQLite \($0.extendedResultCode.rawValue)" }
            throw Refused(.readFailed, detail: code ?? "\(type(of: error))")
        }
    }

    private func signingKey() throws(Refused) -> Data {
        let key: Data?
        do {
            key = try keys.key()
        } catch {
            // `StreamDeckKeyError`: a status or a case, never the key.
            throw Refused(.keyUnreadable, detail: "\(error)")
        }
        // Turned off since the first check.
        guard let key else { throw Refused(.off) }
        return key
    }
}

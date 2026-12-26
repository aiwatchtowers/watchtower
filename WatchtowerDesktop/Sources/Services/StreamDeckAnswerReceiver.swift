import ChatUI
import Foundation
import GRDB
import WatchtowerCore

/// Answers a Quick ask from an option pressed on the owner's Stream Deck (spec
/// 2026-12-25 Stream Deck answers §5, AGENT-07), and approves a finished
/// document review from its **Approve** (spec 2026-12-25 Stream Deck reviews
/// §4). The message comes over the
/// distributed notification bus, where any process of this user can post, so
/// it counts only with a valid MAC under the key in the login keychain, young,
/// not repeated, and with the screen unlocked. It then runs the function the
/// card's own button runs. A refusal writes no answer and shows nothing, except
/// that a verified approval's refusal says why in the review's drawer.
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
        /// A review only: it is not ready for the deck, a comment on it is not
        /// finished, or a Fix comment could not be saved.
        case notApprovable, commentOpen, commentNotSaved
    }

    struct Environment {
        var now: () -> Date
        /// Monotonic, so moving the wall clock never brings a nonce back.
        var uptime: () -> Duration
        var isLocked: () -> Bool
        /// Nil until the workspace is open.
        var workbenches: () -> WorkbenchesViewModel?
        /// The app's one center: it holds the Fix texts the owner typed.
        var threadCenter: () -> SpecReviewThreadCenter?
        /// Makes the text macOS is still composing in a field ordinary text.
        var commitText: () -> Void
        /// Whether a field holds such text now.
        var isComposing: () -> Bool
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
                threadCenter: { NotificationDelegate.sharedAppState?.specReviewThreadCenter },
                commitText: { ComposedText.commit() },
                isComposing: { ComposedText.isComposing },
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
        let press = StreamDeckPress.parse(raw)
        do {
            try await handle(press)
            return nil
        } catch {
            // The reason and the ask's number only: never a text of the ask.
            // An answer of a version this app does not know still names its ask.
            let ask = press.flatMap { Envelope($0)?.ask } ?? StreamDeckMessage.parse(raw)?.ask
            let line = ask.map { "press on ask #\($0) refused" } ?? "press refused"
            let detail = error.detail.map { " (\($0))" } ?? ""
            environment.log("StreamDeckAnswer: \(line): \(error.refusal.rawValue)\(detail)")
            return error.refusal
        }
    }

    /// What both kinds of press carry and every check before the ask reads.
    private struct Envelope {
        let key: String
        let ask: Int64
        let project: Int64
        let nonce: String
        let at: Int64

        /// Nil for a permission press, which names no ask and is not handled yet.
        init?(_ press: StreamDeckPress) {
            switch press {
            case .answer(let message):
                (key, ask, project, nonce, at) = (message.key, message.ask, message.project, message.nonce, message.at)
            case .review(let message):
                (key, ask, project, nonce, at) = (message.key, message.ask, message.project, message.nonce, message.at)
            case .permission:
                return nil
            }
        }
    }

    /// The checks in the spec's order: what needs no ask first, then the ask
    /// as stored, then the MAC, which covers what the ask stores.
    private func handle(_ press: StreamDeckPress?) async throws(Refused) {
        guard let keyID = keys.keyID else { throw Refused(.off) }
        guard let press, let envelope = Envelope(press) else { throw Refused(.unreadable) }
        guard envelope.key == keyID else { throw Refused(.otherKey) }
        try checkAge(envelope)
        guard !isUsed(envelope.nonce) else { throw Refused(.repeated) }
        guard !environment.isLocked() else { throw Refused(.locked) }
        guard let workbenches = environment.workbenches() else { throw Refused(.notOpenYet) }
        switch press {
        case .answer(let message): try await answer(message, envelope, in: workbenches)
        case .review(let message): try await approve(message, envelope, in: workbenches)
        case .permission: throw Refused(.unreadable)
        }
    }

    private func answer(
        _ message: StreamDeckMessage, _ envelope: Envelope, in workbenches: WorkbenchesViewModel
    ) async throws(Refused) {
        let ask = try await openAsk(envelope, in: workbenches.asks, undecodable: .readFailed)
        // The rule the ask's card follows, so a press never answers more than a tap could.
        guard let row = OwnerAskQuickRow(ask: ask), !row.choices.isEmpty,
              let question = ask.payload.questions.first else { throw Refused(.notQuick) }
        // The stored order; the row puts the recommended option first.
        guard question.options.indices.contains(message.option) else { throw Refused(.badOption) }
        let label = question.options[message.option].label
        guard message.hasValidMAC(key: try signingKey(), questionID: question.id, label: label) else {
            throw Refused(.badMAC)
        }
        try use(envelope.nonce)
        // The read may have waited: the press can be too old by now, or the Mac locked.
        try checkAgeAndLock(envelope)
        await workbenches.answerQuick(ask, with: row.answer(picking: label))
    }

    private func approve(
        _ message: StreamDeckReviewMessage, _ envelope: Envelope, in workbenches: WorkbenchesViewModel
    ) async throws(Refused) {
        let ask = try await openAsk(envelope, in: workbenches.asks, undecodable: .notApprovable)
        guard ask.kind == .review, ask.payload.questions.isEmpty else { throw Refused(.notApprovable) }
        // Both as stored: the press counts only for the review the deck showed.
        guard message.hasValidMAC(key: try signingKey(), docType: ask.docType, title: ask.title) else {
            throw Refused(.badMAC)
        }
        try use(envelope.nonce)
        func recheck() -> Refusal? {
            // Turned off since, or off and on: that key signs nothing any more.
            guard keys.keyID == envelope.key else { return .off }
            do throws(Refused) {
                try checkAgeAndLock(envelope)
                return nil
            } catch {
                return error.refusal
            }
        }
        let refusal = await workbenches.approveFromDeck(
            ask,
            threadCenter: environment.threadCenter(),
            commitText: environment.commitText,
            isComposing: environment.isComposing,
            recheck: recheck)
        if let refusal { throw Refused(refusal) }
    }

    private func checkAge(_ press: Envelope) throws(Refused) {
        // In Double: `at` is any Int64, and integer arithmetic could overflow.
        let age = environment.now().timeIntervalSince1970 - Double(press.at)
        guard age <= Self.maxAge, age >= -Self.maxAhead else { throw Refused(.old) }
    }

    private func checkAgeAndLock(_ press: Envelope) throws(Refused) {
        try checkAge(press)
        guard !environment.isLocked() else { throw Refused(.locked) }
    }

    /// Checks the nonce again, because a copy of this press may have passed
    /// during the read, and uses it up. Only for a press with a valid MAC, so
    /// a forged one cannot block it.
    private func use(_ nonce: String) throws(Refused) {
        guard !isUsed(nonce) else { throw Refused(.repeated) }
        nonces[nonce] = environment.uptime()
    }

    private func isUsed(_ nonce: String) -> Bool {
        let now = environment.uptime()
        nonces = nonces.filter { now - $0.value <= Self.nonceMemory }
        return nonces[nonce] != nil
    }

    /// `undecodable` is the refusal of an ask whose row or payload does not decode.
    private func openAsk(
        _ press: Envelope, in asks: OwnerAsksViewModel, undecodable: Refusal
    ) async throws(Refused) -> OwnerAsk {
        let stored: OwnerAsk?
        do {
            stored = try await asks.storedAsk(askID: press.ask, projectID: press.project)
        } catch {
            // A row that does not decode may quote its text in the error.
            let code = (error as? DatabaseError).map { "SQLite \($0.extendedResultCode.rawValue)" }
            if error is DecodingError, undecodable != .readFailed { throw Refused(undecodable) }
            throw Refused(.readFailed, detail: code ?? "\(type(of: error))")
        }
        guard let stored, stored.isOpen else { throw Refused(.askClosed) }
        return stored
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

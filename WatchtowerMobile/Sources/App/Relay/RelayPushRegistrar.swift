import CryptoKit
import Foundation
import os
import WatchtowerHostedRelay

/// Tells the relay this phone's APNs token (`register_push`): the Mac's silent pushes and alerts reach the phone by it.
///
/// Sends when a token is known, this phone already holds a `relay_auth` key (`hasIdentity`, which never creates one:
/// the identity comes with the first use of the relay), the build names its APNs environment, the app has been active
/// in this process, and this process has not sent this token yet. So once per launch, and again on a token change. The
/// token lives in memory only: iOS gives it at each launch's `registerForRemoteNotifications`.
///
/// A launch into the background (a push) sends nothing until its first `foreground()`, as the account center's first
/// pass waits for it: a process iOS never brings forward leaves the relay with the token the last open sent. A failure
/// stays owed, for the next `reachable()` or `foreground()`, one that landed during the send included; there is no timer.
///
/// Nothing is sent while a relay account deletion is pending or its marker is unreadable (`registrationBlocked`);
/// after the relay session's reset, `forgetSent()` makes the token owed again, for the new identity.
///
/// Built only while the relay is available (`AppRoot.wireRelayPush`): with an empty origin nothing here exists.
@MainActor
final class RelayPushRegistrar {
    enum State: Equatable {
        case idle
        /// The relay took the token with this hash (`hash`). Never the token itself.
        case sent(tokenHash: String)
        case failed
    }

    private(set) var state = State.idle
    /// The send running; nil once it ended. A test awaits it.
    private(set) var sending: Task<Void, Never>?
    /// `ACCOUNT_DELETED` from the push registration: the deletion's wipe (`RelayAccountDeletion.accountWasDeleted`). Only
    /// for a send of the current identity: one that started before a wipe says nothing about the account after it.
    var onAccountDeleted: (@MainActor () async -> Void)?

    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "RelayPush")

    private let availability: RelayAvailability
    private let environment: RelayPushEnvironment?
    private let hasIdentity: () -> Bool
    private let registrationBlocked: () -> Bool
    private let send: (String, RelayPushEnvironment) async throws -> Void
    /// The token, as hex.
    private var token: String?
    private var sentToken: String?
    /// Bumped by `forgetSent()`: a send that started before it records nothing.
    private var generation = 0
    /// The app has been active in this process.
    private var foregrounded = false
    /// A `reachable()` or `foreground()` landed during the running send: if it fails, it retries once it ends.
    private var eventDuringSend = false

    init(
        availability: RelayAvailability,
        environment: RelayPushEnvironment?,
        hasIdentity: @escaping () -> Bool,
        registrationBlocked: @escaping () -> Bool = { false },
        send: @escaping (String, RelayPushEnvironment) async throws -> Void
    ) {
        self.availability = availability
        self.environment = environment
        self.hasIdentity = hasIdentity
        self.registrationBlocked = registrationBlocked
        self.send = send
    }

    /// The registrar on the process's one relay session. The session is built only by a send, which needs an identity.
    static func live(relay: SharedRelaySession, environment: RelayPushEnvironment?) -> RelayPushRegistrar {
        RelayPushRegistrar(
            availability: relay.availability,
            environment: environment,
            hasIdentity: { (try? relay.hasIdentity()) == true },
            registrationBlocked: { relay.registrationBlocked() },
            send: { token, environment in
                guard let account = try relay.account() else { throw HostedRelayPairing.Refusal.unreachable }
                try await account.registerPush(token: token, environment: environment)
            }
        )
    }

    func tokenArrived(_ token: Data) {
        self.token = token.map { String(format: "%02x", $0) }.joined()
        sendIfOwed()
    }

    /// The account center's first `accountID`, a finished relay link, an upgrade's first step.
    func identityMayExist() {
        sendIfOwed()
    }

    /// `.reachable(true)`, forwarded by the account center (the one reader of the session's events).
    func reachable() {
        eventDuringSend = sending != nil
        sendIfOwed()
    }

    func foreground() {
        foregrounded = true
        eventDuringSend = sending != nil
        sendIfOwed()
    }

    /// The relay session was reset (`SharedRelaySession.reset()`): the token the old identity sent is owed again, to
    /// go at the next event once nothing blocks it. A send running now records nothing.
    func forgetSent() {
        generation += 1
        sentToken = nil
        state = .idle
    }

    private func sendIfOwed() {
        guard case .available = availability, foregrounded, sending == nil, let token, token != sentToken,
              let environment, hasIdentity(), !registrationBlocked() else { return }
        let started = generation
        sending = Task {
            // Asked again as the send starts: a marker written, a wipe or a reset since it was queued sends nothing,
            // and an event that came meanwhile is retried below as after a send.
            if started == generation, hasIdentity(), !registrationBlocked() {
                do {
                    try await send(token, environment)
                    if started == generation {
                        sentToken = token
                        state = .sent(tokenHash: Self.hash(token))
                    }
                } catch {
                    if started == generation { state = .failed }
                    Self.logger.error("\(Self.failureLog(error), privacy: .public)")
                    // Only the identity that sent: a wipe since (`forgetSent`, the one way the identity changes) means
                    // this answer is about the deleted account, never the one a Restore made afterwards.
                    if started == generation, RelayAccountDeletion.meansDeleted(error) { await onAccountDeleted?() }
                }
            }
            sending = nil
            // A token that changed during the send, or an event that landed in it; else a failure waits for the next event.
            let retry = eventDuringSend || self.token != token
            eventDuringSend = false
            if retry { sendIfOwed() }
        }
    }

    nonisolated static func hash(_ token: String) -> String {
        SHA256.hash(data: Data(token.utf8)).map { String(format: "%02x", $0) }.joined()
    }

    /// The error's type only: never the token or the relay's message.
    nonisolated static func failureLog(_ error: any Error) -> String {
        "register_push failed: \(String(describing: type(of: error)))"
    }

    /// `didFailToRegisterForRemoteNotifications`: Desktop then shows the hub's "not set up" line from `no_token`.
    nonisolated static func registrationFailureLog(_ error: any Error) -> String {
        "APNs registration failed: code \((error as NSError).code)"
    }

    nonisolated static func logRegistrationFailure(_ error: any Error) {
        logger.error("\(registrationFailureLog(error), privacy: .public)")
    }
}

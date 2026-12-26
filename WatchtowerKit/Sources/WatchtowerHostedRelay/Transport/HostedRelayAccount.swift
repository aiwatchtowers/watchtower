import Foundation
import os
import WatchtowerRelayProto

/// The phone's relay account as the subscription screen reads it (`get_account_state`).
public struct RelayAccountState: Equatable, Sendable {
    public enum Entitlement: Equatable, Sendable { case none, active, grace, expired, revoked }

    public let entitlement: Entitlement
    public let until: Date?
    /// The subscription moved to another phone.
    public let moved: Bool
    /// The Macs in the account's slots.
    public let macs: [String]

    public init(entitlement: Entitlement, until: Date?, moved: Bool, macs: [String]) {
        self.entitlement = entitlement
        self.until = until
        self.moved = moved
        self.macs = macs
    }

    public var paying: Bool {
        entitlement == .active || entitlement == .grace
    }
}

/// The APNs environment a push token belongs to.
public enum RelayPushEnvironment: String, Sendable { case sandbox, production }

/// The answers of `submit` a subscription screen acts on. Carries no server text.
public enum RelaySubmitRefusal: Error, Equatable, Sendable {
    /// `INVALID_TRANSACTION`: stale, foreign or unreadable.
    case invalidTransaction
    /// `TRANSFER_LIMIT`: the subscription moved three times in 30 days.
    case transferLimit
    /// The relay has no App Store keys (or no APNs key, for `registerPush`).
    case notImplemented
    /// No answer, `UNAVAILABLE` past its retries, a 5xx.
    case unreachable
    /// `UNSUPPORTED_VERSION`, or App Attest asks for an app update.
    case updateRequired
    /// App Attest failed transiently: no relay call before `until`.
    case attestationBackoff(until: Date)
}

/// The phone's relay account over the process's `HostedRelaySession`: its id (the StoreKit
/// `appAccountToken`), its state, `submit_transaction`, `register_push` and `delete_account`. Relay
/// `proto/README.md` "Subscriptions" and "Deleting an account". Logs carry op names and codes only: never the JWS, the push token or the account id.
public struct HostedRelayAccount: Sendable {
    private static let logger = Logger(subsystem: "WatchtowerKit", category: "RelayAccount")

    let session: HostedRelaySession
    let identity: KeychainRelayIdentity

    public init(session: HostedRelaySession, identity: KeychainRelayIdentity) {
        self.session = session
        self.identity = identity
    }

    private var client: HostedRelayClient {
        session.client
    }

    /// The id stored for this relay's origin, else `HostedRelayClient.registerIfNeeded()` (the id this process's client already registered for,
    /// as a transport's `start()` does without storing it, else one register, joining one in flight); kept in
    /// `relay.account`. A locked Keychain throws before any call. An answer that is no UUID is
    /// `HostedRelayError.undecodable` and nothing is stored.
    public func accountID() async throws -> UUID {
        if let stored = try identity.accountID(origin: client.origin) { return stored }
        let text = try await refusing("register") { try await client.registerIfNeeded().accountID }
        guard let id = UUID(uuidString: text) else {
            Self.logger.error("relay register: the account id is no UUID")
            throw HostedRelayError.undecodable(status: 200)
        }
        return try identity.keepAccountID(id, origin: client.origin)
    }

    /// Registers a phone this relay does not know yet (#3357: the app moved to another relay, so the identity exists
    /// and the account does not); without it the call's login is refused. A bare id of an older build may be this
    /// relay's, but nothing says so: it registers once more too, and a failed register fails the call. An unreadable
    /// item stops nothing: the call goes out as it is.
    private func registerHere() async throws {
        do {
            guard try identity.accountID(origin: client.origin) == nil else { return }
        } catch {
            Self.logger.error("relay account id unreadable before a call: \(Self.code(error), privacy: .public)")
            return
        }
        _ = try await accountID()
    }

    public func state() async throws -> RelayAccountState {
        try await registerHere()
        let answer = try await refusing("getAccountState") { try await session.accountState() }
        return RelayAccountState(
            entitlement: Self.entitlement(answer.entitlement.state),
            until: answer.entitlement.untilMs > 0 ? Date(timeIntervalSince1970: TimeInterval(answer.entitlement.untilMs) / 1000) : nil,
            moved: answer.moved,
            macs: answer.macDeviceIds)
    }

    /// `submit_transaction` (the client retries `UNAVAILABLE`: a move waits for the old phone's
    /// revocation to land). The transaction must be freshly synced, never a cached JWS.
    public func submit(jws: String) async throws -> RelayAccountState.Entitlement {
        try await registerHere()
        var request = Relay_V1_SubmitTransaction()
        request.signedTransaction = jws
        let answer = try await refusing("submitTransaction") { try await client.submitTransaction(request) }
        return Self.entitlement(answer.state)
    }

    public func registerPush(token: String, environment: RelayPushEnvironment) async throws {
        try await registerHere()
        var request = Relay_V1_RegisterPushToken()
        request.token = token
        request.env = environment == .sandbox ? .sandbox : .production
        try await refusing("registerPush") { try await client.registerPush(request) }
    }

    /// `delete_account`; returns only on the relay's `Ok`. Any other end throws the client's own error, not a
    /// `RelaySubmitRefusal`, because the caller decides by the code what it means: `ACCOUNT_DELETED` deleted earlier,
    /// `FORBIDDEN` nothing deleted, the rest (offline, a lost answer) not confirmed. An expired session logs in again
    /// and repeats once, as for any op, so `UNAUTHENTICATED` here does not say who refused: `probe()` asks the login
    /// challenge alone. The caller blocks registering first (`registrationBlocked`), or the login could make an account just to delete it. Wipes nothing.
    public func deleteAccount() async throws {
        try await logged("deleteAccount") {
            guard case .ok = try await session.send(.deleteAccount(Relay_V1_DeleteAccount())).result else {
                throw HostedRelayError.undecodable(status: 200)
            }
        }
    }

    /// Whether the relay still has this phone's account: the login `get_challenge`, which needs no session and changes
    /// nothing. Returns when the account is alive; throws `ACCOUNT_DELETED`, `UNAUTHENTICATED` for a phone the relay
    /// does not know (never registered, or its deletion is older than 35 days), or what stopped the answer.
    public func probe() async throws {
        try await logged("probe") { _ = try await client.challenge(purpose: .login) }
    }

    // MARK: - Mapping

    /// Logs a failure by its code and lets it through as it is.
    private func logged(_ op: String, _ body: () async throws -> Void) async throws {
        do {
            try await body()
        } catch {
            Self.logger.error("relay \(op, privacy: .public) failed: \(Self.code(error), privacy: .public)")
            throw error
        }
    }

    static func entitlement(_ kind: Relay_V1_EntitlementKind) -> RelayAccountState.Entitlement {
        switch kind {
        case .active: .active
        case .grace: .grace
        case .expired: .expired
        case .revoked: .revoked
        default: .none
        }
    }

    private func refusing<T>(_ op: String, _ body: () async throws -> T) async throws -> T {
        do {
            return try await body()
        } catch {
            Self.logger.error("relay \(op, privacy: .public) failed: \(Self.code(error), privacy: .public)")
            throw refusal(for: error) ?? error
        }
    }

    private func refusal(for error: any Error) -> RelaySubmitRefusal? {
        if error is HostedRelayClient.NotImplemented { return .notImplemented }
        guard let error = error as? HostedRelayError else { return nil }
        switch error {
        case .server(let code, _):
            switch code {
            case .invalidTransaction: return .invalidTransaction
            case .transferLimit: return .transferLimit
            case .attestationRequired, .attestationFailed, .unsupportedVersion: return .updateRequired
            case .unavailable: return .unreachable
            default: return nil
            }
        case .unreachable:
            return .unreachable
        case .undecodable(let status):
            return (500..<600).contains(status) ? .unreachable : nil
        case .unsupportedVersion, .attestation(.updateRequired):
            return .updateRequired
        case .attestation(.retryLater(let after)):
            let parts = after.components
            return .attestationBackoff(
                until: client.clock.now().addingTimeInterval(TimeInterval(parts.seconds) + TimeInterval(parts.attoseconds) / 1e18))
        case .attestation(.notSupported):
            return nil
        }
    }

    /// An error's code for logs: the relay code or the case, never a message.
    private static func code(_ error: any Error) -> String {
        if error is HostedRelayClient.NotImplemented { return "notImplemented" }
        guard let error = error as? HostedRelayError else { return String(describing: type(of: error)) }
        if case .server(let code, _) = error { return String(describing: code) }
        return String(describing: error)
    }
}

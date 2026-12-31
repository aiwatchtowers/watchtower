import Foundation
import os
import SwiftProtobuf
import WatchtowerRelayProto

/// The account id a phone's earlier process kept for the client's relay (`KeychainRelayIdentity.storedAccountID`).
public struct RelayStoredAccountID: Sendable {
    /// nil: none is stored for this relay. Throws when it cannot be read, which is not "none".
    let read: @Sendable () throws -> String?
    /// Removes it: the relay no longer knows this phone.
    let forget: @Sendable () throws -> Void

    public init(read: @escaping @Sendable () throws -> String?, forget: @escaping @Sendable () throws -> Void) {
        self.read = read
        self.forget = forget
    }
}

/// A register the app refused before sending it (`HostedRelayClient` `registrationBlocked`): a deletion of this
/// phone's account is pending, or its identity was retired. Nothing went to the relay.
public struct RelayRegistrationBlocked: Error, Equatable {
    public init() {}
}

/// One device's view of the hosted relay over HTTPS: register and login with
/// App Attest, then ops on a session (the Go client `internal/hub/transport/relay/client`,
/// same retry numbers; relay `proto/README.md`). The session token lives in
/// this actor's memory only and is never logged or put in an error.
public actor HostedRelayClient {
    static let logger = Logger(subsystem: "WatchtowerKit", category: "HostedRelay")
    /// Called when a request is handed over for sending (its frame queued on the socket in order, or its HTTPS post
    /// begun): a pull sends one zone's first read before it starts the next zone's (live link R6).
    @TaskLocal static var submitted: (@Sendable () -> Void)?

    /// `UNAVAILABLE` retry (proto README "Errors"): 0.5 s doubling to 8 s, at most 30 s in total.
    static let unavailableFirstDelay = Duration.milliseconds(500)
    static let unavailableMaxDelay = Duration.seconds(8)
    static let unavailableBudget = Duration.seconds(30)

    nonisolated public let deviceID: String

    /// Also the transport's blob scheme rule (`HostedRelayTransport+Attachments.swift`).
    let origin: RelayOrigin
    private let opURL: URL
    /// `GET /v1/ws` on the origin, `wss`/`ws` for `https`/`http`.
    let socketURL: URL
    private let signer: any RelaySigner
    private let kind: Relay_V1_DeviceKind
    /// Asked before every register: true refuses it with `RelayRegistrationBlocked`, nothing sent.
    private let registrationBlocked: (@Sendable () -> Bool)?
    /// Also `vouchHub`'s (`HostedRelayClient+Ops.swift`).
    let attestor: RelayAttestor
    /// Also the transport's blob uploads and downloads (`HostedRelayTransport+Attachments.swift`).
    let http: any RelayHTTP
    // The WebSocket side (`connect`, HostedRelayConnection.swift).
    let sockets: any RelaySocketDialer
    let backoff: @Sendable (Int) -> Duration
    let onGoingAway: (@Sendable () -> Void)?
    let clock: any RelayClock

    /// The account id an earlier process kept for this origin (the phone's Keychain); see `registerIfNeeded`.
    private let storedAccountID: RelayStoredAccountID?
    /// Whether a login whose challenge is refused `UNAUTHENTICATED` may register: the relay may have lost a phone whose
    /// account id is stored, and no launch registers it any more. Until a register of this process succeeded.
    private var mayRegisterUnknown: Bool

    private var token: String?
    /// The login in flight, shared by every caller that needs a session meanwhile.
    private var loginTask: Task<String, any Error>?
    /// The register in flight, shared the same way; cleared on the actor when it ends.
    private var registerTask: Task<String, any Error>?
    /// Callers currently joined to the register in flight (observable in tests).
    var registerJoiners = 0 {
        didSet { onRegisterJoiners?(registerJoiners) }
    }
    /// Told every change of `registerJoiners` (tests await a join with it).
    private var onRegisterJoiners: (@Sendable (Int) -> Void)?
    public private(set) var accountID: String?

    public init(
        origin: RelayOrigin,
        signer: any RelaySigner,
        kind: Relay_V1_DeviceKind,
        attestor: RelayAttestor,
        http: any RelayHTTP,
        sockets: any RelaySocketDialer,
        clock: any RelayClock,
        backoff: @escaping @Sendable (Int) -> Duration = { HostedRelayClient.defaultBackoff($0) },
        registrationBlocked: (@Sendable () -> Bool)? = nil,
        storedAccountID: RelayStoredAccountID? = nil,
        onGoingAway: (@Sendable () -> Void)? = nil
    ) {
        self.registrationBlocked = registrationBlocked
        self.storedAccountID = storedAccountID
        mayRegisterUnknown = storedAccountID != nil
        self.origin = origin
        self.opURL = origin.url.appendingPathComponent("v1/op")
        self.socketURL = Self.socketURL(origin.url)
        self.signer = signer
        self.kind = kind
        self.attestor = attestor
        self.http = http
        self.sockets = sockets
        self.clock = clock
        self.backoff = backoff
        self.onGoingAway = onGoingAway
        self.deviceID = RelayAuthMessages.deviceID(publicKey: signer.publicKey)
    }

    /// The Go `DefaultBackoff`: 500 ms doubling per attempt up to 60 s, drawn
    /// uniformly from the upper half of that window.
    public static func defaultBackoff(_ attempt: Int) -> Duration {
        let ceilingMs = min(500 << min(max(attempt, 0), 8), 60_000)
        return .milliseconds(ceilingMs / 2 + Int.random(in: 0...(ceilingMs / 2)))
    }

    // MARK: - Register and login

    /// The phone's first use of the relay (#2488): the account id this client already registered for, else the one an
    /// earlier process stored (`storedAccountID`: a register at every launch would discard a working App Attest key and
    /// attest a new one, #3529; a locked Keychain throws and registers nothing), else one
    /// `register` (joining one in flight). The link flow's account read, an account press and a transport's start all
    /// come here, so App Attest attests once. A phone's id that is no UUID is never reused: the next call registers again
    /// (and the caller refuses the answer, `HostedRelayAccount.accountID()`). `contacted`: a register went out for this
    /// call (its own or the one it joined), so the answer says the relay was reached; a reused id contacts nothing.
    public func registerIfNeeded() async throws -> (accountID: String, contacted: Bool) {
        if let accountID, kind != .phone || UUID(uuidString: accountID) != nil { return (accountID, false) }
        if let storedAccountID {
            try refuseIfBlocked()
            if let stored = try storedAccountID.read() {
                accountID = stored
                return (stored, false)
            }
        }
        _ = try await register()
        guard let accountID else { throw HostedRelayError.undecodable(status: 200) }
        return (accountID, true)
    }

    /// Registers the device (idempotent; also a re-register): `challenge{REGISTER}`,
    /// a fresh App Attest attestation and an Ed25519 signature over the register
    /// `clientDataHash`, then `register`. Keeps the phone's account id. Concurrent callers share the register in
    /// flight (#2488).
    public func register() async throws -> String {
        try refuseIfBlocked()
        if let registerTask {
            registerJoiners += 1
            defer { registerJoiners -= 1 }
            return try await registerTask.value
        }
        let task = Task {
            defer { self.registerTask = nil }
            return try await self.registerOnce()
        }
        registerTask = task
        return try await task.value
    }

    private func registerOnce() async throws -> String {
        guard attestor.isSupported else { throw HostedRelayError.attestation(.notSupported) }
        // In the attestor's turn, as a login and a vouch: neither signs with the new key before Apple attested it and the
        // relay stored it, nor replaces it meanwhile (#3529).
        return try await attestor.withAssertionTurn { try await self.registerAttempt() }
    }

    private func registerAttempt() async throws -> String {
        let nonce = try await challengeNonce(purpose: .register)
        let hash = RelayAuthMessages.registerClientDataHash(nonce: nonce, authPub: signer.publicKey, origin: origin)

        var register = Relay_V1_RegisterDevice()
        register.deviceKind = kind
        register.authPub = signer.publicKey
        register.nonce = nonce
        register.attestation = try await attesting { try await self.attestor.registerAttestation(clientDataHash: hash) }
        register.signature = try signer.sign(hash)

        let response: Relay_V1_Response
        let op = Relay_V1_Request.OneOf_Op.register(register)
        do {
            // Asked again before every POST: a deletion that started during the challenge, the attestation or an
            // UNAVAILABLE wait sends no register.
            response = try await Self.retryingUnavailable(op, clock: clock) {
                try refuseIfBlocked()
                return try await performOnce(op)
            }
        } catch HostedRelayError.server(code: let code, _) where code == .attestationRequired || code == .attestationFailed {
            // A register always carries a fresh attestation: a refusal means "update the app".
            Self.logger.error("relay register: \(String(describing: code), privacy: .public)")
            throw HostedRelayError.attestation(.updateRequired)
        }
        guard case .registered(let registered) = response.result, registered.deviceID == deviceID else {
            Self.logger.error("relay register: unexpected answer")
            throw HostedRelayError.undecodable(status: 200)
        }
        accountID = registered.accountID
        mayRegisterUnknown = false
        return deviceID
    }

    /// Throws `RelayRegistrationBlocked` while the app blocks registration.
    private func refuseIfBlocked() throws {
        if registrationBlocked?() == true { throw RelayRegistrationBlocked() }
    }

    func observeRegisterJoiners(_ observer: @escaping @Sendable (Int) -> Void) { onRegisterJoiners = observer }

    /// Opens a new session (joining a login already in flight).
    public func login() async throws {
        _ = try await sharedLogin()
    }

    /// A session token: the current one unless it is `stale` (the token a
    /// request or a connection was refused with), else one login shared by
    /// concurrent callers.
    func sessionToken(stale: String?) async throws -> String {
        if let token, token != stale { return token }
        let fresh = try await sharedLogin()
        guard let stale, fresh == stale else { return fresh }
        // The login we joined issued the very token we were refused with: log in for real.
        return try await sharedLogin()
    }

    /// Joins the login in flight or starts one. `loginTask` is cleared on the
    /// actor by the login itself, in the same step that stores the token, so
    /// no caller can join a login that has already finished.
    private func sharedLogin() async throws -> String {
        if let loginTask { return try await loginTask.value }
        let task = Task {
            do {
                return try await self.loginOnce()
            } catch {
                self.loginTask = nil
                throw error
            }
        }
        loginTask = task
        return try await task.value
    }

    /// What one login request came back with: a response, `ATTESTATION_FAILED` and whether
    /// the login carried an assertion, or a challenge refused `UNAUTHENTICATED`: the relay does not know this device. The
    /// login's own `UNAUTHENTICATED` (an expired or used nonce) says nothing of the kind and is thrown.
    private enum LoginAttempt: Sendable {
        case answered(Relay_V1_Response)
        case attestationFailed(asserted: Bool)
        case unknownPhone(HostedRelayError)
    }

    /// Challenge-response login with App Attest (proto README "Login" and
    /// "Failure paths on the client"). `ATTESTATION_FAILED` on an assertion
    /// login gets one login with a fresh attestation; a refusal after that, or
    /// `ATTESTATION_REQUIRED`, is `.updateRequired`. A failed login keeps the
    /// session in hand. A phone the relay does not know is registered again and logs in once more
    /// (`registerUnknown`). Each attempt runs in the attestor's turn: its assertion
    /// never overlaps a `vouch_hub`'s.
    private func loginOnce() async throws -> String {
        guard attestor.isSupported else { throw HostedRelayError.attestation(.notSupported) }
        while true {
            let attempt: LoginAttempt
            do {
                attempt = try await attestor.withAssertionTurn { try await self.loginAttempt() }
            } catch HostedRelayError.server(code: .attestationRequired, _) {
                Self.logger.error("relay login: attestation_required")
                throw HostedRelayError.attestation(.updateRequired)
            }
            if case .unknownPhone(let refusal) = attempt {
                guard mayRegisterUnknown, registrationBlocked?() != true else { throw refusal }
                try await registerUnknown(refusal)
                continue
            }
            guard case .answered(let response) = attempt else {
                var again = false
                if case .attestationFailed(asserted: true) = attempt { again = await attestor.serverRefusedAssertion() }
                Self.logger.error("relay login: attestation_failed, attesting again \(again)")
                guard again else { throw HostedRelayError.attestation(.updateRequired) }
                continue
            }
            guard case .session(let session) = response.result, !session.token.isEmpty else {
                Self.logger.error("relay login: unexpected answer")
                throw HostedRelayError.undecodable(status: 200)
            }
            await attestor.loginSucceeded()
            token = session.token
            loginTask = nil
            return session.token
        }
    }

    /// Registers a phone the relay does not know. Outside the attestor's turn: the register takes it itself. The stored
    /// id goes first: a relay that lost the phone gives it another account, and a purchase made for the old one would
    /// be refused. So a failed register, or a process that ends here, leaves no id and the next use registers; an id
    /// that cannot be removed (a locked Keychain) registers nothing and the login stays refused.
    private func registerUnknown(_ refusal: HostedRelayError) async throws {
        do {
            try storedAccountID?.forget()
        } catch {
            Self.logger.error("relay login: unauthenticated, the stored account id not removed")
            throw refusal
        }
        accountID = nil
        Self.logger.info("relay login: unauthenticated, registering again")
        _ = try await register()
    }

    /// One login request: a `LOGIN` nonce, the attestor's assertion (or fresh attestation), `login`.
    private func loginAttempt() async throws -> LoginAttempt {
        // In the turn: the challenge's UNAVAILABLE retries (`perform`) hold it for up to ~30 s, and so
        // do the login's own.
        let nonce: Data
        do {
            nonce = try await challengeNonce(purpose: .login)
        } catch let refusal as HostedRelayError {
            guard case .server(code: .unauthenticated, _) = refusal else { throw refusal }
            return .unknownPhone(refusal)
        }
        let hash = RelayAuthMessages.loginClientDataHash(nonce: nonce, deviceID: deviceID, origin: origin)

        var login = Relay_V1_Login()
        login.deviceID = deviceID
        login.nonce = nonce
        login.signature = try signer.sign(RelayAuthMessages.loginMessage(nonce: nonce, deviceID: deviceID, origin: origin))
        login.attestation = try await attesting { try await self.attestor.loginAttestation(clientDataHash: hash) }
        do {
            return .answered(try await perform(.login(login)))
        } catch HostedRelayError.server(code: .attestationFailed, _) {
            if case .appAttestAssertion = login.attestation.kind { return .attestationFailed(asserted: true) }
            return .attestationFailed(asserted: false)
        }
    }

    func challengeNonce(purpose: Relay_V1_ChallengePurpose) async throws -> Data {
        var challenge = Relay_V1_GetChallenge()
        challenge.deviceID = deviceID
        challenge.purpose = purpose
        let response = try await perform(.challenge(challenge))
        guard case .challenge(let answer) = response.result else {
            Self.logger.error("relay challenge: unexpected answer")
            throw HostedRelayError.undecodable(status: 200)
        }
        return answer.nonce
    }

    /// Runs an attestor call, wrapping its `HostedRelayAttestError` as `.attestation`.
    func attesting(_ body: () async throws -> Relay_V1_Attestation) async throws -> Relay_V1_Attestation {
        do {
            return try await body()
        } catch let error as HostedRelayAttestError {
            throw HostedRelayError.attestation(error)
        }
    }

    // MARK: - Ops

    /// One op over HTTPS: session (single-flight login), UNAUTHENTICATED → one relogin and one retry,
    /// UNAVAILABLE → 0.5 s doubling to 8 s, ≤ 30 s total, then the error.
    public func perform(_ op: Relay_V1_Request.OneOf_Op) async throws -> Relay_V1_Response {
        try await Self.retryingUnavailable(op, clock: clock) { try await performOnce(op) }
    }

    /// Runs `attempt` again while it fails with `UNAVAILABLE`: 0.5 s doubling
    /// to 8 s, at most 30 s in total, then the error. Shared by HTTPS and the socket. Once `abandoned` fires,
    /// nobody waits for the op: no attempt follows the one under way, which ends with the relay's error.
    static func retryingUnavailable(
        _ op: Relay_V1_Request.OneOf_Op,
        clock: any RelayClock,
        abandoned: Latch? = nil,
        _ attempt: () async throws -> Relay_V1_Response
    ) async throws -> Relay_V1_Response {
        let start = clock.now()
        var delay = unavailableFirstDelay
        while true {
            do {
                return try await attempt()
            } catch HostedRelayError.server(code: .unavailable, let retryAfter) {
                let refusal = HostedRelayError.server(code: .unavailable, retryAfter: retryAfter)
                let left = unavailableBudget - duration(clock.now().timeIntervalSince(start))
                guard left > .zero, abandoned?.fired != true else { throw refusal }
                logger.info("relay \(name(op), privacy: .public): unavailable, retrying")
                try await clock.sleep(for: min(delay, left))
                guard abandoned?.fired != true else { throw refusal }
                delay = min(delay * 2, unavailableMaxDelay)
            }
        }
    }

    private func performOnce(_ op: Relay_V1_Request.OneOf_Op) async throws -> Relay_V1_Response {
        switch op {
        case .register, .challenge, .login:
            return try await post(op, token: nil)
        default:
            break
        }
        let current = try await sessionToken(stale: nil)
        do {
            return try await post(op, token: current)
        } catch HostedRelayError.server(code: .unauthenticated, _) {
            Self.logger.info("relay \(Self.name(op), privacy: .public): unauthenticated, logging in again")
            let fresh = try await sessionToken(stale: current)
            return try await post(op, token: fresh)
        }
    }

    func post(_ op: Relay_V1_Request.OneOf_Op, token: String?) async throws -> Relay_V1_Response {
        var request = Relay_V1_Request()
        request.op = op
        var headers = [
            "Content-Type": "application/x-protobuf",
            "Relay-Protocol-Version": String(HostedRelay.protocolVersion)
        ]
        if let token { headers["Authorization"] = "Bearer \(token)" }

        let status: Int
        let body: Data
        do {
            // The op itself, not the login it may need first.
            if token != nil { Self.submitted?() }
            (status, body) = try await http.post(opURL, body: try request.serializedData(), headers: headers)
        } catch {
            if Task.isCancelled || error is CancellationError || (error as? URLError)?.code == .cancelled {
                throw CancellationError()
            }
            Self.logger.error("relay \(Self.name(op), privacy: .public): no answer")
            throw HostedRelayError.unreachable
        }

        guard let response = try? Relay_V1_Response(serializedBytes: body) else {
            Self.logger.error("relay \(Self.name(op), privacy: .public): undecodable answer, HTTP \(status)")
            throw HostedRelayError.undecodable(status: status)
        }
        if case .error(let error) = response.result {
            // The relay's failed dispatch is HTTP 5xx with a readable UNSPECIFIED error: "retry with backoff".
            if (500..<600).contains(status), error.code == .unspecified {
                Self.logger.error("relay \(Self.name(op), privacy: .public): HTTP \(status), failed on the relay")
                throw HostedRelayError.undecodable(status: status)
            }
            if error.code == .unspecified, error.message == Self.notImplementedMessage {
                Self.logger.error("relay \(Self.name(op), privacy: .public): not implemented, HTTP \(status)")
                throw NotImplemented()
            }
            Self.logger.error("relay \(Self.name(op), privacy: .public): \(String(describing: error.code), privacy: .public), HTTP \(status)")
            throw Self.error(error)
        }
        guard (200..<300).contains(status) else {
            Self.logger.error("relay \(Self.name(op), privacy: .public): HTTP \(status) without an error")
            throw HostedRelayError.undecodable(status: status)
        }
        return response
    }

    private static func duration(_ interval: TimeInterval) -> Duration {
        .seconds(interval)
    }

    private static func socketURL(_ origin: URL) -> URL {
        let url = origin.appendingPathComponent("v1/ws")
        guard var parts = URLComponents(url: url, resolvingAgainstBaseURL: false) else { return url }
        parts.scheme = parts.scheme?.lowercased() == "http" ? "ws" : "wss"
        return parts.url ?? url
    }

    /// What a relay without the op's backing (no App Store keys, no APNs key) answers as `UNSPECIFIED`.
    static let notImplementedMessage = "not implemented"

    /// `UNSPECIFIED` with `notImplementedMessage` over HTTPS: the relay does not run this op. Carries
    /// nothing of the answer.
    public struct NotImplemented: Error, Equatable, Sendable {
        public init() {}
    }

    /// A relay `Response.error` as the error the client throws (`post`'s mapping).
    static func error(_ error: Relay_V1_Error) -> HostedRelayError {
        if error.code == .unsupportedVersion { return .unsupportedVersion }
        return .server(code: error.code, retryAfter: error.hasRetryAfterS ? error.retryAfterS : nil)
    }

    /// The op's case name (`removeSlot`), for logs: the label only, never its fields.
    static func name(_ op: Relay_V1_Request.OneOf_Op) -> String {
        Mirror(reflecting: op).children.first?.label ?? "unknown"
    }
}

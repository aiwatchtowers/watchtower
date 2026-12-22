import CryptoKit
import Foundation
import WatchtowerHostedRelay
import WatchtowerRelayProto
import WatchtowerSync
@testable import WatchtowerMobile

/// A hub's session as the account center sees it: counts what it was told.
@MainActor
final class FakeLapseTarget: RelayLapseTarget {
    var isOnRelay: Bool
    private(set) var lapses = 0
    private(set) var ended = 0
    /// `lapseEnded` waits until `releaseEnd()`: a slow iCloud call.
    var parksEnd = false
    private(set) var endParked = false
    private var parked: CheckedContinuation<Void, Never>?
    /// `lapseRelay` waits until `releaseLapse()`: the outbox step and the iCloud save.
    var parksLapse = false
    private(set) var lapseParked = false
    private var parkedLapse: CheckedContinuation<Void, Never>?

    /// The Mac's relay id (`relayMacDeviceID`); `slotLosses` counts `relaySlotLost()` (relay client Phase 5).
    var relayMacDeviceID: String?
    private(set) var slotLosses = 0

    init(isOnRelay: Bool, relayMacDeviceID: String? = nil) {
        self.isOnRelay = isOnRelay
        self.relayMacDeviceID = relayMacDeviceID
    }

    func relaySlotLost() async {
        slotLosses += 1
    }

    /// The lapses before each `relaySlotLostByDeletion` (#3349), and the reason each got.
    private(set) var deletionMoves: [Int] = []
    private(set) var deletionReasons: [String] = []
    /// Runs inside `lapseRelay`, after it counted: a test's step while the deletion awaits this target (C5).
    var onLapse: (@MainActor () -> Void)?

    func relaySlotLostByDeletion(by reason: String) async {
        deletionMoves.append(lapses)
        deletionReasons.append(reason)
    }

    /// Every answered account read the center told this target of (relay client Phase 5, Task 17).
    private(set) var answers: [(paying: Bool, macs: [String])] = []

    /// `relayAccountAnswered` waits until `releaseAnswer()`: a slow hub write while an answer is applied.
    var parksAnswer = false
    private(set) var answerParked = false
    private var parkedAnswer: CheckedContinuation<Void, Never>?

    func relayAccountAnswered(paying: Bool, macs: [String]) async {
        answers.append((paying, macs))
        if parksAnswer {
            answerParked = true
            await withCheckedContinuation { parkedAnswer = $0 }
        }
    }

    func releaseAnswer() {
        parksAnswer = false
        parkedAnswer?.resume()
        parkedAnswer = nil
    }

    func releaseEnd() {
        parksEnd = false
        parked?.resume()
        parked = nil
    }

    func releaseLapse() {
        parksLapse = false
        parkedLapse?.resume()
        parkedLapse = nil
    }

    func lapseRelay() async {
        lapses += 1
        onLapse?()
        if parksLapse {
            await withCheckedContinuation { parkedLapse = $0; lapseParked = true }
        }
    }

    func lapseEnded() async {
        if parksEnd {
            await withCheckedContinuation { parked = $0; endParked = true }
        }
        ended += 1
    }
}

/// The relay's HTTP with two faults the fake has no word for: a request for one JWS held until released (a submit
/// still in flight), and a scripted entitlement answer to the next `submit_transaction`s. An account read rides the
/// socket while one is live (live link R2): `sockets(_:)` holds it there the same way.
final class SubmitGateHTTP: RelayHTTP, @unchecked Sendable {
    private let inner: any RelayHTTP
    private let lock = NSLock()
    private var held: Set<String> = []
    private var waiting: [String: [CheckedContinuation<Void, Never>]] = [:]
    private var answers: [Relay_V1_EntitlementKind] = []
    /// Held reads are answered by the fake first and wait with the answer (`holdReadAnswers()`).
    private var readsAnswerFirst = false
    private var httpReads = 0
    private var socketReads = 0

    init(inner: any RelayHTTP) {
        self.inner = inner
    }

    /// Submits of `jws` wait until `release(jws)`.
    func hold(_ jws: String) {
        lock.withLock { _ = held.insert(jws) }
    }

    func isHolding(_ jws: String) -> Bool {
        lock.withLock { !(waiting[jws] ?? []).isEmpty }
    }

    func release(_ jws: String) {
        let waiters = lock.withLock {
            held.remove(jws)
            return waiting.removeValue(forKey: jws) ?? []
        }
        for waiter in waiters { waiter.resume() }
    }

    private static let readKey = "get_account_state"
    private static let registerKey = "register"

    /// Registers are answered by the fake at once and wait with that answer until `releaseRegisters()`: a register in
    /// flight whose answer lands late.
    func holdRegisterAnswers() {
        hold(Self.registerKey)
    }

    var isHoldingRegister: Bool {
        isHolding(Self.registerKey)
    }

    func releaseRegisters() {
        release(Self.registerKey)
    }

    /// Reads wait until `releaseReads()`.
    func holdReads() {
        hold(Self.readKey)
    }

    /// Reads are answered by the fake at once, on its state then, and wait with that answer until released: a read in
    /// flight that answers what the relay said when it was asked, however late it lands.
    func holdReadAnswers() {
        lock.withLock { readsAnswerFirst = true }
        hold(Self.readKey)
    }

    var isHoldingRead: Bool {
        isHolding(Self.readKey)
    }

    func releaseReads() {
        release(Self.readKey)
    }

    /// How many reads wait.
    var heldReads: Int {
        lock.withLock { waiting[Self.readKey]?.count ?? 0 }
    }

    /// Account reads asked over HTTPS, and over a socket of `sockets(_:)`.
    var readsOverHTTP: Int { lock.withLock { httpReads } }
    var readsOverSocket: Int { lock.withLock { socketReads } }

    /// The relay's sockets with the account reads written to them held as the HTTPS ones are.
    func sockets(_ inner: any RelaySocketDialer) -> any RelaySocketDialer {
        GatedDialer(inner: inner, gate: self)
    }

    /// An account read is about to be written to a socket: waits while reads are held before they are asked; true
    /// when its answer is the one to hold (`holdReadAnswers()`).
    fileprivate func socketReadStarts() async -> Bool {
        let answersFirst = lock.withLock {
            socketReads += 1
            return readsAnswerFirst
        }
        if !answersFirst { await waitIfHeld(Self.readKey) }
        return answersFirst
    }

    /// A socket read's answer came: waits while reads are held.
    fileprivate func socketReadAnswered() async {
        await waitIfHeld(Self.readKey)
    }

    /// The oldest waiting read goes on; the others and later ones still wait.
    func releaseFirstRead() {
        let waiter: CheckedContinuation<Void, Never>? = lock.withLock {
            guard var queue = waiting[Self.readKey], !queue.isEmpty else { return nil }
            let first = queue.removeFirst()
            waiting[Self.readKey] = queue
            return first
        }
        waiter?.resume()
    }

    /// The next submit answers `state` whatever the fake would.
    func answerNextSubmit(_ state: Relay_V1_EntitlementKind) {
        lock.withLock { answers.append(state) }
    }

    func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
        let request = try? Relay_V1_Request(serializedBytes: body)
        if case .getAccountState? = request?.op {
            let answersFirst = lock.withLock {
                httpReads += 1
                return readsAnswerFirst
            }
            guard answersFirst else {
                await waitIfHeld(Self.readKey)
                return try await inner.post(url, body: body, headers: headers)
            }
            let answer = try await inner.post(url, body: body, headers: headers)
            await waitIfHeld(Self.readKey)
            return answer
        }
        if case .register? = request?.op {
            let answer = try await inner.post(url, body: body, headers: headers)
            await waitIfHeld(Self.registerKey)
            return answer
        }
        if case .submitTransaction(let submit)? = request?.op {
            await waitIfHeld(submit.signedTransaction)
            let scripted = lock.withLock { answers.isEmpty ? nil : answers.removeFirst() }
            if let scripted {
                var response = Relay_V1_Response()
                response.entitlement.state = scripted
                return (200, try response.serializedData())
            }
        }
        return try await inner.post(url, body: body, headers: headers)
    }

    func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
        try await inner.put(url, file: file, headers: headers)
    }

    func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
        try await inner.get(url, to: file, maxBytes: maxBytes, headers: headers)
    }

    private func waitIfHeld(_ jws: String) async {
        await withCheckedContinuation { (waiter: CheckedContinuation<Void, Never>) in
            let parked = lock.withLock {
                guard held.contains(jws) else { return false }
                waiting[jws, default: []].append(waiter)
                return true
            }
            if !parked { waiter.resume() }
        }
    }
}

private struct GatedDialer: RelaySocketDialer {
    let inner: any RelaySocketDialer
    let gate: SubmitGateHTTP

    func dial(_ url: URL, headers: [String: String]) async throws -> any RelaySocket {
        GatedSocket(inner: try await inner.dial(url, headers: headers), gate: gate)
    }
}

/// A socket whose `get_account_state` requests the gate holds: before the write (`holdReads()`), or with the relay's
/// answer in hand (`holdReadAnswers()`). Every other frame passes at once, a held answer's later ones included: the
/// frames are read off the inner socket by a pump, so a held answer does not stop the reader.
private final class GatedSocket: RelaySocket, @unchecked Sendable {
    private let inner: any RelaySocket
    private let gate: SubmitGateHTTP
    private let lock = NSLock()
    /// The requests whose answers are held.
    private var heldIDs: Set<UInt64> = []
    private let frames: AsyncThrowingStream<RelaySocketMessage, any Error>

    init(inner: any RelaySocket, gate: SubmitGateHTTP) {
        self.inner = inner
        self.gate = gate
        let (frames, sink) = AsyncThrowingStream.makeStream(of: RelaySocketMessage.self)
        self.frames = frames
        Task { [weak self] in
            while true {
                let message: RelaySocketMessage
                do {
                    message = try await inner.receive()
                } catch {
                    return sink.finish(throwing: error)
                }
                if case .binary(let data) = message, self?.takeHeld(data) == true {
                    Task {
                        await gate.socketReadAnswered()
                        sink.yield(message)
                    }
                    continue
                }
                sink.yield(message)
                if case .closed = message { return sink.finish() }
            }
        }
    }

    /// Whether `data` answers a request whose answer is held (asked once per answer).
    private func takeHeld(_ data: Data) -> Bool {
        guard case .response(let response)? = (try? Relay_V1_Frame(serializedBytes: data))?.kind else { return false }
        return lock.withLock { heldIDs.remove(response.id) != nil }
    }

    func send(_ data: Data) async throws {
        if case .request(let request)? = (try? Relay_V1_Frame(serializedBytes: data))?.kind, case .getAccountState? = request.op,
           await gate.socketReadStarts() {
            lock.withLock { _ = heldIDs.insert(request.id) }
        }
        try await inner.send(data)
    }

    func receive() async throws -> RelaySocketMessage {
        var iterator = frames.makeAsyncIterator()
        guard let message = try await iterator.next() else { throw CancellationError() }
        return message
    }

    func ping() async throws {
        try await inner.ping()
    }

    func close(code: Int) async {
        await inner.close(code: code)
    }
}

/// One phone: `RelayAccountCenter`s over `FakeHostedRelay` and `FakeSubscriptionStore`, the socket's events scripted.
/// `AccountBed(sharing:)` is a second phone on the same relay and clock: its own identity, StoreKit and defaults.
@MainActor
final class AccountBed {
    let clock: ManualRelayClock
    let fake: FakeHostedRelay
    let http: SubmitGateHTTP
    let attest = FakeAppAttest()
    let relay: SharedRelaySession
    let store = FakeSubscriptionStore()
    let defaults: UserDefaults
    private let keychain: any KeychainBackend
    var targets: [FakeLapseTarget] = []
    private var sink: AsyncStream<HostedRelayEvent>.Continuation?
    /// Times the events stream was asked for.
    private(set) var eventStreams = 0
    /// `hasIdentity` throws, as on a locked Keychain at launch.
    var identityLocked = false
    /// The deletion marker's read throws, as on a locked Keychain.
    var markerLocked = false
    /// The center's flags belong to the relay (as in the app). Off, a test plants flags with no relay named.
    var boundToOrigin = false
    /// The deletion marker's write throws, as on a locked Keychain (#3349).
    var markerWriteFails = false
    /// The identity's wipe throws with nothing removed, as on a locked Keychain.
    var wipeFails = false

    private struct KeychainLocked: Error {}

    /// `movedFrom`: the same phone (Keychain, defaults) in a build that talks to another relay (#3357). `relaunching`:
    /// the same phone and relay in a new process; `reinstall` also starts its defaults empty, as iOS does (#3349).
    init(
        sharing other: AccountBed? = nil,
        movedFrom old: AccountBed? = nil,
        relaunching prior: AccountBed? = nil,
        reinstall: Bool = false
    ) {
        let clock = other?.clock ?? old?.clock ?? prior?.clock ?? ManualRelayClock(now: Date())
        self.clock = clock
        fake = other?.fake ?? prior?.fake ?? FakeHostedRelay(
            origin: old == nil ? "https://relay.example.com" : "https://production.example.com", attest: .off, clock: clock)
        let keychain = old?.keychain ?? prior?.keychain ?? InMemoryKeychainBackend()
        self.keychain = keychain
        let http = SubmitGateHTTP(inner: fake.http)
        self.http = http
        let parts = RelayParts(
            attest: attest, keychain: keychain, keychainGroup: nil, http: http, sockets: fake.sockets, clock: clock
        )
        let kept = reinstall ? nil : prior?.defaults
        let defaults = old?.defaults ?? kept ?? UserDefaults(suiteName: "relay-account-\(UUID().uuidString)") ?? .standard
        self.defaults = defaults
        relay = SharedRelaySession(
            config: RelayConfig.parse(fake.origin),
            deletedHere: { RelayAccountDeletion.wipedHere(defaults) },
            wipeOwedTo: { defaults.string(forKey: RelayAccountDeletion.wipeOwedKey) },
            parts: { parts }
        )
    }

    /// The account's deletion over this phone (#3349), on the relay's origin and the bed's clock.
    func makeDeletion(towers: any RelayDeletionTowers) -> RelayAccountDeletion {
        let live = RelayAccountLink.live(relay)
        let link = RelayAccountLink(
            origin: live.origin, hasIdentity: live.hasIdentity, account: live.account, events: { nil },
            deletionMarker: { [weak self] in
                if self?.markerLocked == true { throw KeychainLocked() }
                return try live.deletionMarker()
            },
            setDeletionMarker: { [weak self] marker in
                if marker != nil, self?.markerWriteFails == true { throw KeyStoreError.locked }
                try live.setDeletionMarker(marker)
            },
            wipe: { [weak self] in
                if self?.wipeFails == true { throw KeyStoreError.locked }
                try live.wipe()
            },
            reset: live.reset)
        let clock = clock
        return RelayAccountDeletion(link: link, towers: towers, defaults: defaults) { clock.now() }
    }

    /// Writes bytes that do not parse into the Keychain item `account` (`relay.auth`, `relay.account`).
    func corrupt(_ account: String) throws {
        try keychain.write(Data([1, 2, 3]), account: account, access: .afterFirstUnlock, group: nil, dataProtection: true)
    }

    /// Removes the Keychain item `account`, as a wipe killed part-way leaves it.
    func removeItem(_ account: String) throws {
        try keychain.delete(account: account, group: nil)
    }

    /// A center over this phone. A new one is a relaunch: its refused set and its state start empty.
    func makeCenter() -> RelayAccountCenter {
        let live = RelayAccountLink.live(relay)
        let (stream, sink) = AsyncStream.makeStream(of: HostedRelayEvent.self)
        self.sink = sink
        let hasIdentity: @MainActor () throws -> Bool = { [weak self] in
            if self?.identityLocked == true { throw KeychainLocked() }
            return try live.hasIdentity()
        }
        let link = RelayAccountLink(
            origin: boundToOrigin ? live.origin : nil, hasIdentity: hasIdentity, account: live.account,
            pressAccount: live.pressAccount,
            events: { [weak self] in
                self?.eventStreams += 1
                return stream
            },
            deletionMarker: { [weak self] in
                if self?.markerLocked == true { throw KeychainLocked() }
                return try live.deletionMarker()
            },
            setDeletionMarker: live.setDeletionMarker, wipe: live.wipe, reset: live.reset, speaker: live.speaker,
            owesWipe: live.owesWipe)
        let clock = clock
        return RelayAccountCenter(
            link: link, store: store, defaults: defaults, now: { clock.now() }, targets: { [weak self] in self?.targets ?? [] }
        )
    }

    func emit(_ event: HostedRelayEvent) {
        sink?.yield(event)
    }

    /// The Keychain item `account` of this phone (`relay.auth`, `relay.account`, …); nil when absent.
    func item(_ account: String) -> Data? {
        try? keychain.read(account: account, group: nil)
    }

    /// Gives this phone its identity and account id, as an earlier use of the relay did.
    @discardableResult
    func register() async throws -> UUID {
        // The owner's own hand (Buy, Restore): a new key even after the account was deleted here.
        guard let account = try relay.account(press: true) else { throw HostedRelayPairing.Refusal.unreachable }
        return try await account.accountID()
    }

    /// A current period's transaction for this phone's account, signed `signedAgo` seconds ago.
    func row(
        id: UInt64 = 1,
        original: String = "1000",
        token: UUID,
        signedAgo: TimeInterval = 0,
        renewal: Bool = false,
        expiresIn: TimeInterval = 30 * 86_400,
        revoked: Bool = false
    ) -> RelayTransaction {
        RelayTransaction(
            id: id, originalID: 1000, appAccountToken: token,
            jws: FakeHostedRelay.fakeJWS(
                originalTransactionID: original, appAccountToken: token.uuidString,
                signedDate: clock.now().addingTimeInterval(-signedAgo)),
            revoked: revoked, isRenewal: renewal, expiresAt: clock.now().addingTimeInterval(expiresIn)
        )
    }

    /// What StoreKit holds after a sale: the purchase's answer, and the row unfinished.
    func sell(_ row: RelayTransaction) {
        store.purchaseResult = .purchased(row)
        store.unfinishedResult = [row]
    }

    /// The JWS of every `submit_transaction` the relay took, in order.
    var submitted: [String] {
        fake.log.compactMap { if case .submitTransaction(let submit) = $0 { submit.signedTransaction } else { nil } }
    }

    /// Every op the relay took, by name, in order.
    var ops: [String] {
        fake.log.map(FakeHostedRelay.name)
    }

    /// `get_account_state` calls.
    var reads: Int {
        ops.filter { $0 == "getAccountState" }.count
    }

    /// Another phone on the same relay, registered.
    func otherPhone(seed: UInt8) async throws -> HostedRelayClient {
        let key = try Curve25519.Signing.PrivateKey(rawRepresentation: Data(repeating: seed, count: 32))
        let client = HostedRelayClient(
            origin: try RelayOrigin(fake.origin), signer: Ed25519RelaySigner(key), kind: .phone,
            attestor: RelayAttestor(attest: FakeAppAttest(), keys: InMemoryAppAttestKeyStore(), clock: clock),
            http: fake.http, sockets: fake.sockets, clock: clock
        )
        _ = try await client.register()
        try await client.login()
        return client
    }

    /// `until` becomes true within the bound, on the main actor.
    func until(_ what: String = "condition", _ condition: () -> Bool) async throws {
        let deadline = Date().addingTimeInterval(5)
        while !condition() {
            guard Date() < deadline else { throw AccountBedTimeout(what: what) }
            try await Task.sleep(for: .milliseconds(5))
        }
    }
}

struct AccountBedTimeout: Error {
    let what: String
}

extension RelayAccountDeletion {
    /// Delete Account as the owner sees it: the confirmation read now, then its Delete (a marker already set keeps its
    /// own Macs, as **Try Again** does).
    func start() async {
        await start(confirmed: await confirmationMacs().unlinkedIDs)
    }
}

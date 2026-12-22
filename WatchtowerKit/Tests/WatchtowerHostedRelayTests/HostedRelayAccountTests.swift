import CryptoKit
import Foundation
@testable import WatchtowerHostedRelay
import WatchtowerHostedRelayTesting
import WatchtowerRelayProto
import WatchtowerSync
import XCTest

/// `HostedRelayAccount` (relay client Phase 4, Task 2) on the fake: the stored account id,
/// the account state, `submit_transaction` (README "Subscriptions"), `register_push` and `delete_account`
/// (README "Deleting an account").
final class HostedRelayAccountTests: HostedRelayScenarioCase {
    private static let group = "TEAM.com.example.app"

    private struct Phone {
        let client: HostedRelayClient
        let keychain: AccountTestKeychain
        let account: HostedRelayAccount
    }

    private var relay: FakeHostedRelay {
        get throws { try requireFake("needs the fake's billing, clock and push log (fake only)") }
    }

    private var clock: ManualRelayClock {
        get throws { try XCTUnwrap(manualClock) }
    }

    /// A phone that has not registered; the account registers it on first use.
    private func phone(
        seed: UInt8, wrapHTTP: ((any RelayHTTP) -> any RelayHTTP)? = nil, keychain: AccountTestKeychain = AccountTestKeychain()
    ) async throws -> Phone {
        let client = try await makeClient(kind: .phone, seed: seed, register: false, wrapHTTP: wrapHTTP)
        let identity = KeychainRelayIdentity(backend: keychain, group: Self.group)
        return Phone(client: client, keychain: keychain, account: HostedRelayAccount(session: HostedRelaySession(client: client), identity: identity))
    }

    private func jws(_ id: UUID, original: String = "1000", signed: Date? = nil) throws -> String {
        FakeHostedRelay.fakeJWS(
            originalTransactionID: original, appAccountToken: id.uuidString, signedDate: try signed ?? clock.now())
    }

    private func registers() -> Int {
        backend.opLog.filter { if case .register = $0 { true } else { false } }.count
    }

    private func submitOps() -> Int {
        backend.opLog.filter { if case .submitTransaction = $0 { true } else { false } }.count
    }

    private func assertRefusal(
        _ expected: RelaySubmitRefusal, file: StaticString = #filePath, line: UInt = #line, _ body: () async throws -> Void
    ) async {
        do {
            try await body()
            XCTFail("no refusal, expected \(expected)", file: file, line: line)
        } catch {
            XCTAssertEqual(error as? RelaySubmitRefusal, expected, "\(error)", file: file, line: line)
        }
    }

    // MARK: - Account id

    func testAccountIDRegistersOnceAndIsKept() async throws {
        let phone = try await phone(seed: 40)
        let first = try await phone.account.accountID()
        let second = try await phone.account.accountID()
        let again = try await HostedRelayAccount(
            session: HostedRelaySession(client: phone.client),
            identity: KeychainRelayIdentity(backend: phone.keychain, group: Self.group)
        ).accountID()

        XCTAssertEqual([first, second, again], [first, first, first])
        XCTAssertEqual(registers(), 1, "one register while an id is stored")
        let stored = try await stand.accountID(ofPhone: phone.client.deviceID)
        XCTAssertEqual(first.uuidString.lowercased(), stored)
        XCTAssertEqual(phone.keychain.adds.map(\.account), ["relay.account"])
        let call = try XCTUnwrap(phone.keychain.adds.first)
        XCTAssertEqual(call.access, .afterFirstUnlock)
        XCTAssertEqual(call.group, Self.group)
        XCTAssertTrue(call.dataProtection)
    }

    /// #2488: the link flow's read, an account press and a transport's start can each be the first to register;
    /// overlapping callers share one register, so App Attest attests once.
    func testOverlappingFirstUsesShareOneRegister() async throws {
        let gate = RegisterGateHTTP()
        let phone = try await phone(seed: 46) { gate.wrapping($0) }
        let other = HostedRelayAccount(
            session: HostedRelaySession(client: phone.client),
            identity: KeychainRelayIdentity(backend: phone.keychain, group: Self.group)
        )
        // Every change of the client's joined count, finished once any caller ends: a caller that throws early, or
        // (single-flight broken) one whose own register passes the gate, ends the wait instead of hanging it.
        let (joins, joined) = AsyncStream<Int>.makeStream()
        await phone.client.observeRegisterJoiners { joined.yield($0) }
        // The first caller's register is held at the relay; the others start while it is. A first caller that ends
        // before its register reached the relay wakes the wait, so the test fails instead of hanging.
        let viaAccount = Task {
            defer {
                gate.wake()
                joined.finish()
            }
            return try await phone.account.accountID()
        }
        await gate.untilHeld()
        XCTAssertEqual(gate.registerRequests, 1, "the first register is held")
        let viaOther = Task {
            defer { joined.finish() }
            return try await other.accountID()
        }
        let viaTransport = Task {
            defer { joined.finish() }
            return try await phone.client.registerIfNeeded().accountID
        }
        var bothJoined = false
        for await count in joins where count >= 2 {
            bothJoined = true
            break
        }
        XCTAssertTrue(bothJoined, "the two later callers joined the register in flight")
        gate.release()

        let first = try await viaAccount.value
        let second = try await viaOther.value
        let third = try await viaTransport.value
        XCTAssertEqual([first, second], [first, first])
        XCTAssertEqual(third, first.uuidString.lowercased())
        XCTAssertEqual(registers(), 1, "one register for the three callers")
        XCTAssertEqual(gate.registerRequests, 1)
    }

    /// #2488: a phone's account id that is no UUID is never reused from the client: the next first use registers
    /// again and recovers.
    func testAMalformedAccountIDIsNotReusedAndTheNextUseRecovers() async throws {
        let phone = try await phone(seed: 48) { RewritingAccountHTTP(inner: $0, times: 1) }

        await assertRelayError(.undecodable(status: 200)) { _ = try await phone.account.accountID() }
        XCTAssertNil(phone.keychain.item("relay.account"))

        let id = try await phone.account.accountID()
        XCTAssertEqual(registers(), 2)
        let stored = try await stand.accountID(ofPhone: phone.client.deviceID)
        XCTAssertEqual(id.uuidString.lowercased(), stored)
    }

    /// #2488: an id the client already registered for (a transport's `start()`, which keeps no Keychain item) is
    /// stored without registering again.
    func testAnIDTheClientRegisteredIsStoredWithoutASecondRegister() async throws {
        let phone = try await phone(seed: 47)
        _ = try await phone.client.register()

        let id = try await phone.account.accountID()

        XCTAssertEqual(registers(), 1)
        let stored = try await stand.accountID(ofPhone: phone.client.deviceID)
        XCTAssertEqual(id.uuidString.lowercased(), stored)
        XCTAssertNotNil(phone.keychain.item("relay.account"))
    }

    func testALockedKeychainCreatesNoAccountItem() async throws {
        let phone = try await phone(seed: 41)
        phone.keychain.isLocked = true

        do {
            _ = try await phone.account.accountID()
            XCTFail("a locked Keychain must throw")
        } catch {
            XCTAssertEqual(error as? KeyStoreError, .locked)
        }
        phone.keychain.isLocked = false
        XCTAssertNil(phone.keychain.item("relay.account"), "nothing was created")
        XCTAssertEqual(registers(), 0, "no relay call before the Keychain answered")
    }

    func testAnAccountIDThatIsNoUUIDIsRefused() async throws {
        let phone = try await phone(seed: 42) { RewritingAccountHTTP(inner: $0) }

        await assertRelayError(.undecodable(status: 200)) { _ = try await phone.account.accountID() }
        XCTAssertNil(phone.keychain.item("relay.account"), "a refused id is never stored")
    }

    // MARK: - Another relay (#3357)

    /// This phone's keys and Keychain in a build that talks to another relay (TestFlight, then the App Store).
    private func moved(_ old: Phone, seed: UInt8, to relay: FakeHostedRelay, wrapHTTP: ((any RelayHTTP) -> any RelayHTTP)? = nil) throws -> Phone {
        let key = try Curve25519.Signing.PrivateKey(rawRepresentation: Data(repeating: seed, count: 32))
        let client = HostedRelayClient(
            origin: try RelayOrigin(relay.origin), signer: Ed25519RelaySigner(key), kind: .phone,
            attestor: RelayAttestor(attest: FakeAppAttest(), keys: InMemoryAppAttestKeyStore(), clock: try clock),
            http: wrapHTTP?(relay.http) ?? relay.http, sockets: relay.sockets, clock: try clock)
        let identity = KeychainRelayIdentity(backend: old.keychain, group: Self.group)
        return Phone(
            client: client, keychain: old.keychain,
            account: HostedRelayAccount(session: HostedRelaySession(client: client), identity: identity))
    }

    private func production() throws -> FakeHostedRelay {
        FakeHostedRelay(origin: "https://production.example.com", attest: .off, clock: try clock)
    }

    private func registers(at relay: FakeHostedRelay) -> Int {
        relay.log.filter { if case .register = $0 { true } else { false } }.count
    }

    func testAnotherRelayGetsItsOwnAccountID() async throws {
        let old = try await phone(seed: 60)
        let oldID = try await old.account.accountID()
        let production = try production()
        let phone = try moved(old, seed: 60, to: production)

        let id = try await phone.account.accountID()

        XCTAssertNotEqual(id, oldID, "the purchase never carries the old relay's token")
        let given = try await production.accountID(ofPhone: phone.client.deviceID)
        XCTAssertEqual(id.uuidString.lowercased(), given)
        // A relaunch reads the stored one.
        let again = try await moved(old, seed: 60, to: production).account.accountID()
        XCTAssertEqual(again, id)
        XCTAssertEqual(registers(at: production), 1)
    }

    /// An older build's bare id, on the relay that gave it: one more register, the same account.
    func testAnIDStoredWithoutItsRelayRegistersOnceMoreForTheSameAccount() async throws {
        let phone = try await phone(seed: 61)
        _ = try await phone.client.register()
        let stored = try await stand.accountID(ofPhone: phone.client.deviceID)
        try phone.keychain.write(
            Data(stored.utf8), account: "relay.account", access: .afterFirstUnlock, group: Self.group, dataProtection: true)
        let relaunched = try moved(phone, seed: 61, to: try relay)

        let id = try await relaunched.account.accountID()

        XCTAssertEqual(id.uuidString.lowercased(), stored)
        XCTAssertEqual(registers(), 2)
        XCTAssertEqual(phone.keychain.item("relay.account"), Data("\(stored) \(try relay.origin)".utf8))
    }

    /// The register did not go through: no id, the old record stays, and the next use recovers.
    func testAFailedRegisterAtAnotherRelayThrowsAndTheNextUseRecovers() async throws {
        let old = try await phone(seed: 62)
        let oldID = try await old.account.accountID()
        let before = old.keychain.item("relay.account")
        let production = try production()
        let phone = try moved(old, seed: 62, to: production) { RewritingAccountHTTP(inner: $0, times: 1) }

        await assertRelayError(.undecodable(status: 200)) { _ = try await phone.account.accountID() }
        XCTAssertEqual(old.keychain.item("relay.account"), before)

        // A relaunch after the relay registered the phone and before the id was saved: the same account.
        let id = try await moved(old, seed: 62, to: production).account.accountID()
        XCTAssertNotEqual(id, oldID)
        let given = try await production.accountID(ofPhone: phone.client.deviceID)
        XCTAssertEqual(id.uuidString.lowercased(), given)
    }

    /// Each call may be the first one at the new relay: it registers the phone instead of failing its login.
    func testTheFirstCallAtAnotherRelayRegistersFirst() async throws {
        let calls: [(String, (HostedRelayAccount) async throws -> Void)] = [
            ("state", { _ = try await $0.state() }),
            ("push", { try await $0.registerPush(token: "ab", environment: .production) }),
            // Another account's purchase: the relay knows the phone and refuses the transaction, not the login.
            ("submit", { account in
                await self.assertRefusal(.invalidTransaction) { _ = try await account.submit(jws: try self.jws(UUID())) }
            })
        ]
        for (index, (name, call)) in calls.enumerated() {
            let seed = UInt8(63 + index)
            let old = try await phone(seed: seed)
            _ = try await old.account.accountID()
            let production = try production()
            let phone = try moved(old, seed: seed, to: production)

            try await call(phone.account)

            XCTAssertEqual(registers(at: production), 1, name)
        }
    }

    /// An account item that cannot be read stops no call of a registered phone.
    func testACorruptAccountIDDoesNotStopTheState() async throws {
        let phone = try await phone(seed: 66)
        _ = try await phone.client.register()
        try phone.keychain.write(
            Data("junk".utf8), account: "relay.account", access: .afterFirstUnlock, group: Self.group, dataProtection: true)

        let state = try await phone.account.state()

        XCTAssertEqual(state.entitlement, .none)
        XCTAssertEqual(phone.keychain.item("relay.account"), Data("junk".utf8))
    }

    // MARK: - State

    func testStateReadsEntitlementMovedAndSlots() async throws {
        let phone = try await phone(seed: 43)
        let id = try await phone.account.accountID()
        let none = try await phone.account.state()
        XCTAssertEqual(none, RelayAccountState(entitlement: .none, until: nil, moved: false, macs: []))
        XCTAssertFalse(none.paying)

        let kinds: [(String, RelayAccountState.Entitlement, Bool)] = [
            ("active", .active, true), ("grace", .grace, true), ("expired", .expired, false), ("revoked", .revoked, false)
        ]
        for (name, kind, paying) in kinds {
            try await stand.setEntitlement(accountID: id.uuidString.lowercased(), state: name, for: .seconds(86_400))
            let state = try await phone.account.state()
            XCTAssertEqual(state.entitlement, kind, name)
            XCTAssertEqual(state.paying, paying, name)
            XCTAssertEqual(state.until, try clock.now().addingTimeInterval(86_400), name)
        }

        try await stand.setEntitlement(accountID: id.uuidString.lowercased(), state: "active", for: .seconds(86_400))
        let mac = try await makeClient(kind: .mac, seed: 44)
        try await stand.pair(mac: mac.deviceID, phones: [phone.client.deviceID])
        let slotted = try await phone.account.state()
        XCTAssertEqual(slotted.macs, [mac.deviceID])
        XCTAssertFalse(slotted.moved)
    }

    // MARK: - submit

    func testAPurchaseActivatesTheAccount() async throws {
        let phone = try await phone(seed: 45)
        let id = try await phone.account.accountID()

        let entitlement = try await phone.account.submit(jws: try jws(id))

        XCTAssertEqual(entitlement, .active)
        let state = try await phone.account.state()
        XCTAssertTrue(state.paying)
        XCTAssertNotNil(state.until)
    }

    func testARestoreOnANewPhoneMovesTheSubscription() async throws {
        let old = try await phone(seed: 46)
        let new = try await phone(seed: 47)
        let oldID = try await old.account.accountID()
        let newID = try await new.account.accountID()
        _ = try await old.account.submit(jws: try jws(oldID))
        _ = try relay.takeEvents(for: old.client.deviceID)
        try clock.advance(by: .seconds(60))

        // StoreKit keeps the first purchase's token on a restore.
        let entitlement = try await new.account.submit(jws: try jws(oldID))

        XCTAssertEqual(entitlement, .active)
        let moved = try relay.takeEvents(for: old.client.deviceID).compactMap { event -> Relay_V1_ControlKind? in
            if case .control(let control) = event.kind { return control.kind }
            return nil
        }
        XCTAssertEqual(moved, [.subscriptionMoved])
        let oldState = try await old.account.state()
        XCTAssertTrue(oldState.moved)
        XCTAssertEqual(oldState.entitlement, .none)
        let newState = try await new.account.state()
        XCTAssertTrue(newState.paying)
        XCTAssertNotEqual(newID, oldID)
    }

    func testAStaleRestoreIsRefused() async throws {
        let old = try await phone(seed: 48)
        let new = try await phone(seed: 49)
        let oldID = try await old.account.accountID()
        _ = try await new.account.accountID()
        _ = try await old.account.submit(jws: try jws(oldID))
        try clock.advance(by: .seconds(20 * 60))

        await assertRefusal(.invalidTransaction) {
            _ = try await new.account.submit(jws: try jws(oldID, signed: try clock.now().addingTimeInterval(-11 * 60)))
        }
        let state = try await old.account.state()
        XCTAssertTrue(state.paying, "nothing moved")
    }

    func testAFourthMoveInThirtyDaysIsRefused() async throws {
        let first = try await phone(seed: 50)
        let second = try await phone(seed: 51)
        let firstID = try await first.account.accountID()
        _ = try await second.account.accountID()
        _ = try await first.account.submit(jws: try jws(firstID))

        for holder in [second, first, second] {
            try clock.advance(by: .seconds(60))
            _ = try await holder.account.submit(jws: try jws(firstID))
        }
        try clock.advance(by: .seconds(60))
        await assertRefusal(.transferLimit) { _ = try await first.account.submit(jws: try jws(firstID)) }
        let state = try await second.account.state()
        XCTAssertTrue(state.paying, "the refused move changed nothing")
    }

    func testASubmitNeverDowngrades() async throws {
        let phone = try await phone(seed: 52)
        let id = try await phone.account.accountID()
        try await stand.setEntitlement(accountID: id.uuidString.lowercased(), state: "grace", for: .seconds(3 * 86_400))
        let before = try await phone.account.state()

        let entitlement = try await phone.account.submit(jws: try jws(id))

        XCTAssertEqual(entitlement, .grace, "a grace account stays in grace")
        let after = try await phone.account.state()
        XCTAssertEqual(after, before)
    }

    func testSubmitRetriesWhileTheRevocationIsDelivered() async throws {
        let relay = try relay
        let old = try await phone(seed: 53)
        let new = try await phone(seed: 54)
        let oldID = try await old.account.accountID()
        _ = try await new.account.accountID()
        _ = try await old.account.submit(jws: try jws(oldID))
        let mac = try await makeClient(kind: .mac, seed: 55)
        try await stand.pair(mac: mac.deviceID, phones: [old.client.deviceID])
        relay.holdRevocations = true
        try clock.advance(by: .seconds(60))
        let payload = try jws(oldID)
        let ops = submitOps()

        let call = Task { try await new.account.submit(jws: payload) }
        await (try clock).waitForSleepers(1)
        relay.markRevocationsDelivered()
        try clock.advance(by: .milliseconds(500))
        let entitlement = try await call.value

        XCTAssertEqual(entitlement, .active)
        XCTAssertEqual(submitOps() - ops, 2, "one answer UNAVAILABLE, one retry")
        let state = try await new.account.state()
        XCTAssertEqual(state.macs, [mac.deviceID], "the retry did not move it twice")
    }

    func testNoBillingIsNotImplemented() async throws {
        let relay = try relay
        let phone = try await phone(seed: 56)
        let id = try await phone.account.accountID()
        relay.billingConfigured = false

        await assertRefusal(.notImplemented) { _ = try await phone.account.submit(jws: try jws(id)) }
    }

    func testTheRelaysReadableFiveHundredIsUnreachable() async throws {
        let failing = FailingSubmitHTTP()
        let phone = try await phone(seed: 61, wrapHTTP: failing.wrapping)
        let id = try await phone.account.accountID()
        failing.isFailing = true

        // Worker `http/op.ts`: a failed dispatch is HTTP 500 with a readable UNSPECIFIED error.
        await assertRefusal(.unreachable) { _ = try await phone.account.submit(jws: try jws(id)) }
    }

    func testARestoreFromALapsedHolderActivatesTheCaller() async throws {
        let old = try await phone(seed: 62)
        let new = try await phone(seed: 63)
        let oldID = try await old.account.accountID()
        _ = try await new.account.accountID()
        _ = try await old.account.submit(jws: try jws(oldID))
        try await stand.setEntitlement(accountID: oldID.uuidString.lowercased(), state: "expired", for: .seconds(86_400))
        try clock.advance(by: .seconds(60))

        let entitlement = try await new.account.submit(jws: try jws(oldID))

        XCTAssertEqual(entitlement, .active, "a live transaction activates, whatever the old holder was")
        let state = try await new.account.state()
        XCTAssertTrue(state.paying)
    }

    func testARestoreNeverDowngradesAPayingCaller() async throws {
        let old = try await phone(seed: 64)
        let new = try await phone(seed: 65)
        let oldID = try await old.account.accountID()
        let newID = try await new.account.accountID()
        _ = try await old.account.submit(jws: try jws(oldID))
        try await stand.setEntitlement(accountID: oldID.uuidString.lowercased(), state: "expired", for: .seconds(86_400))
        try await stand.setEntitlement(accountID: newID.uuidString.lowercased(), state: "grace", for: .seconds(86_400))
        _ = try relay.takeEvents(for: new.client.deviceID)
        try clock.advance(by: .seconds(60))

        let entitlement = try await new.account.submit(jws: try jws(oldID))

        XCTAssertEqual(entitlement, .grace)
        let controls = try relay.takeEvents(for: new.client.deviceID).compactMap { event -> Relay_V1_ControlKind? in
            if case .control(let control) = event.kind { return control.kind }
            return nil
        }
        XCTAssertFalse(controls.contains(.entitlementExpired), "the caller never lapsed")
    }

    // MARK: - register_push

    func testRegisterPushIsSentWithItsEnvironment() async throws {
        let relay = try relay
        let phone = try await phone(seed: 57)
        _ = try await phone.account.accountID()

        try await phone.account.registerPush(token: "ab12cd34", environment: .sandbox)
        try await phone.account.registerPush(token: "ab12cd35", environment: .production)

        XCTAssertEqual(relay.pushRegistrations.map(\.token), ["ab12cd34", "ab12cd35"])
        XCTAssertEqual(relay.pushRegistrations.map(\.environment), [.sandbox, .production])
        XCTAssertEqual(Set(relay.pushRegistrations.map(\.phoneDeviceID)), [phone.client.deviceID])
    }

    func testARefusedTokenIsAnError() async throws {
        let relay = try relay
        let phone = try await phone(seed: 58)
        _ = try await phone.account.accountID()

        await assertRelayError(.server(code: .unspecified, retryAfter: nil)) {
            try await phone.account.registerPush(token: "not hex", environment: .sandbox)
        }
        XCTAssertEqual(relay.pushRegistrations, [])
    }

    // MARK: - delete_account

    private func deletes() -> Int {
        backend.opLog.filter { if case .deleteAccount = $0 { true } else { false } }.count
    }

    /// A phone registered at the relay.
    private func registered(seed: UInt8) async throws -> Phone {
        let phone = try await phone(seed: seed)
        _ = try await phone.account.accountID()
        return phone
    }

    /// The same phone after a restart: a new client (no session token) over the same key.
    private func restarted(_ phone: Phone, seed: UInt8) async throws -> Phone {
        try await self.phone(seed: seed, keychain: phone.keychain)
    }

    private func openSocket(_ phone: Phone) async {
        await phone.account.session.attach(owner: ObjectIdentifier(phone.keychain), zones: []) { _ in }
        await waitUntilLive(phone.account.session)
    }

    func testDeleteAccountOk() async throws {
        let phone = try await registered(seed: 70)

        try await phone.account.deleteAccount()

        XCTAssertEqual(deletes(), 1)
        await assertRelayError(.server(code: .accountDeleted, retryAfter: nil)) { try await phone.account.probe() }
        XCTAssertNotNil(phone.keychain.item("relay.account"), "the call wipes nothing: the caller does")
    }

    /// Over the socket the Ok comes first, then the relay closes it (4403).
    func testDeleteAccountOkOverTheSocket() async throws {
        let phone = try await registered(seed: 71)
        await openSocket(phone)

        try await phone.account.deleteAccount()

        XCTAssertEqual(deletes(), 1)
    }

    func testDeleteAccountUnavailableThenOk() async throws {
        let phone = try await registered(seed: 72)
        try relay.failNext("deleteAccount", with: .unavailable)

        let call = Task { try await phone.account.deleteAccount() }
        await (try clock).waitForSleepers(1)
        try clock.advance(by: .milliseconds(500))
        try await call.value

        XCTAssertEqual(deletes(), 2, "one answer UNAVAILABLE, one retry")
    }

    /// `FORBIDDEN`: nothing is deleted, and it is not told as a success.
    func testDeleteAccountForbidden() async throws {
        let phone = try await registered(seed: 73)
        try relay.failNext("deleteAccount", with: .forbidden)

        await assertRelayError(.server(code: .forbidden, retryAfter: nil)) { try await phone.account.deleteAccount() }

        XCTAssertEqual(deletes(), 1)
        try await phone.account.probe()
        let state = try await phone.account.state()
        XCTAssertEqual(state.entitlement, .none, "the account still answers")
    }

    /// The account is gone already (an earlier delete whose answer was lost, the app restarted): the login says so.
    func testDeleteAccountAccountDeleted() async throws {
        let phone = try await registered(seed: 74)
        try await phone.account.deleteAccount()
        let again = try await restarted(phone, seed: 74)

        await assertRelayError(.server(code: .accountDeleted, retryAfter: nil)) { try await again.account.deleteAccount() }

        XCTAssertEqual(deletes(), 1, "refused at the login challenge")
    }

    /// The relay ran the op and the socket broke before the answer: nothing says which, so the call fails and is
    /// not resent. The next try learns the truth.
    func testDeleteAccountLostSocketIsNotResent() async throws {
        let phone = try await registered(seed: 75)
        await openSocket(phone)
        try relay.cutSocketAfterNext("deleteAccount")

        await assertRelayError(.unreachable) { try await phone.account.deleteAccount() }

        XCTAssertEqual(deletes(), 1, "not resent over HTTPS")
        let again = try await restarted(phone, seed: 75)
        await assertRelayError(.server(code: .accountDeleted, retryAfter: nil)) { try await again.account.deleteAccount() }
    }

    /// The account committed but the phone's own flag failed: the error is not a success, the repeat is `Ok`, and a
    /// call after that is `ACCOUNT_DELETED`.
    func testDeleteAccountErrorThenOkThenAccountDeleted() async throws {
        let phone = try await registered(seed: 82)
        try relay.failDeletionFlag()

        await assertRelayError(.server(code: .unspecified, retryAfter: nil)) { try await phone.account.deleteAccount() }
        try await phone.account.deleteAccount()
        await assertRelayError(.server(code: .accountDeleted, retryAfter: nil)) { try await phone.account.deleteAccount() }

        XCTAssertEqual(deletes(), 3)
    }

    func testDeleteAccountOfflineFails() async throws {
        let phone = try await registered(seed: 76)
        try relay.crash()

        await assertRelayError(.unreachable) { try await phone.account.deleteAccount() }

        try relay.restart()
        let state = try await phone.account.state()
        XCTAssertEqual(state.entitlement, .none, "nothing was deleted")
    }

    /// `UNAUTHENTICATED` from the op may be only an expired session: one login, one repeat, as for any op.
    func testDeleteAccountLogsInAgainWhenTheSessionExpired() async throws {
        let phone = try await registered(seed: 77)
        _ = try await phone.account.state()
        try relay.expireSessions(of: phone.client.deviceID)

        try await phone.account.deleteAccount()

        XCTAssertEqual(deletes(), 2, "the expired session's, then the new one's")
    }

    /// The same on the socket: the op did not run there, so it goes over HTTPS.
    func testDeleteAccountUnauthenticatedOnTheSocketGoesOverHTTPS() async throws {
        let phone = try await registered(seed: 78)
        await openSocket(phone)
        try relay.failNext("deleteAccount", with: .unauthenticated)

        try await phone.account.deleteAccount()

        XCTAssertEqual(deletes(), 2)
    }

    /// Refused again after the new login: the error stays an error, and `probe` shows the account is alive.
    func testDeleteAccountUnauthenticatedTwiceIsNotASuccess() async throws {
        let phone = try await registered(seed: 79)
        try relay.failNext("deleteAccount", with: .unauthenticated, times: 2)

        await assertRelayError(.server(code: .unauthenticated, retryAfter: nil)) { try await phone.account.deleteAccount() }

        try await phone.account.probe()
    }

    /// A phone this relay does not know has nothing to delete: the call never makes an account to delete it.
    func testDeleteAccountAndProbeNeverRegister() async throws {
        let phone = try await phone(seed: 80)

        await assertRelayError(.server(code: .unauthenticated, retryAfter: nil)) { try await phone.account.deleteAccount() }
        await assertRelayError(.server(code: .unauthenticated, retryAfter: nil)) { try await phone.account.probe() }

        XCTAssertEqual(registers(), 0)
    }

    /// 35 days after the deletion the relay has forgotten the phone.
    func testProbeAfterTheTombstoneIsUnauthenticated() async throws {
        let phone = try await registered(seed: 81)
        try await phone.account.deleteAccount()
        try clock.advance(by: .seconds(35 * 86_400 - 1))
        await assertRelayError(.server(code: .accountDeleted, retryAfter: nil)) { try await phone.account.probe() }

        try clock.advance(by: .seconds(1))

        await assertRelayError(.server(code: .unauthenticated, retryAfter: nil)) { try await phone.account.probe() }
    }

    // MARK: - Secrets

    func testNoMessageReachesAnError() async throws {
        let relay = try relay
        let phone = try await phone(seed: 59)
        let id = try await phone.account.accountID()
        let payload = try jws(id)
        var errors: [any Error] = []
        do { _ = try await phone.account.submit(jws: "garbage") } catch { errors.append(error) }
        relay.billingConfigured = false
        do { _ = try await phone.account.submit(jws: payload) } catch { errors.append(error) }
        relay.billingConfigured = true
        _ = try await phone.account.submit(jws: payload)
        let other = try await self.phone(seed: 60)
        let otherID = try await other.account.accountID()
        for index in 0..<3 {
            try clock.advance(by: .seconds(60))
            let holder = index.isMultiple(of: 2) ? other : phone
            _ = try await holder.account.submit(jws: try jws(id))
        }
        try clock.advance(by: .seconds(60))
        do { _ = try await phone.account.submit(jws: try jws(id)) } catch { errors.append(error) }
        XCTAssertNotEqual(otherID, id)

        XCTAssertEqual(errors.compactMap { $0 as? RelaySubmitRefusal }, [.invalidTransaction, .notImplemented, .transferLimit])
        for error in errors {
            let text = [String(describing: error), "\(error)", error.localizedDescription].joined(separator: "|").lowercased()
            for message in ["invalid transaction", "not implemented", "transfer limit", "garbage", payload.lowercased()] {
                XCTAssertFalse(text.contains(message), "\(message) in \(text)")
            }
        }
    }
}

/// Answers `submit_transaction` with the relay's real failure: HTTP 500, a readable UNSPECIFIED error.
private final class FailingSubmitHTTP: @unchecked Sendable {
    private let lock = NSLock()
    private var failing = false

    var isFailing: Bool {
        get { lock.withLock { failing } }
        set { lock.withLock { failing = newValue } }
    }

    func wrapping(_ inner: any RelayHTTP) -> any RelayHTTP {
        Wrapper(owner: self, inner: inner)
    }

    private struct Wrapper: RelayHTTP {
        let owner: FailingSubmitHTTP
        let inner: any RelayHTTP

        func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
            if owner.isFailing, let request = try? Relay_V1_Request(serializedBytes: body), case .submitTransaction? = request.op {
                var response = Relay_V1_Response()
                response.id = request.id
                response.error.code = .unspecified
                response.error.message = "internal error"
                return (500, try response.serializedData())
            }
            return try await inner.post(url, body: body, headers: headers)
        }

        func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
            try await inner.put(url, file: file, headers: headers)
        }

        func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
            try await inner.get(url, to: file, maxBytes: maxBytes, headers: headers)
        }
    }
}

/// Rewrites the relay's `registered` answer so its account id is no UUID.
private final class RewritingAccountHTTP: RelayHTTP, @unchecked Sendable {
    let inner: any RelayHTTP
    private let lock = NSLock()
    /// Register answers still to rewrite.
    private var remaining: Int

    init(inner: any RelayHTTP, times: Int = .max) {
        self.inner = inner
        remaining = times
    }

    func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
        let (status, data) = try await inner.post(url, body: body, headers: headers)
        guard var response = try? Relay_V1_Response(serializedBytes: data), case .registered = response.result else { return (status, data) }
        let rewrites = lock.withLock {
            guard remaining > 0 else { return false }
            remaining -= 1
            return true
        }
        guard rewrites else { return (status, data) }
        response.registered.accountID = "not-a-uuid"
        return (status, try response.serializedData())
    }

    func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
        try await inner.put(url, file: file, headers: headers)
    }

    func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
        try await inner.get(url, to: file, maxBytes: maxBytes, headers: headers)
    }
}

/// An in-memory `KeychainBackend` that records its adds and can be locked.
final class AccountTestKeychain: KeychainBackend, @unchecked Sendable {
    struct Add {
        let account: String
        let group: String?
        let access: KeyAccess
        let dataProtection: Bool
    }

    private let lock = NSLock()
    private var items: [String: Data] = [:]
    private var added: [Add] = []
    private var locked = false

    var adds: [Add] { lock.withLock { added } }

    var isLocked: Bool {
        get { lock.withLock { locked } }
        set { lock.withLock { locked = newValue } }
    }

    func item(_ account: String) -> Data? {
        lock.withLock { items[account] }
    }

    func read(account: String, group: String?) throws -> Data? {
        try lock.withLock {
            if locked { throw KeyStoreError.locked }
            return items[account]
        }
    }

    func write(_ data: Data, account: String, access: KeyAccess, group: String?, dataProtection: Bool) throws {
        try lock.withLock {
            if locked { throw KeyStoreError.locked }
            items[account] = data
        }
    }

    func add(_ data: Data, account: String, access: KeyAccess, group: String?, dataProtection: Bool) throws -> Bool {
        try lock.withLock {
            if locked { throw KeyStoreError.locked }
            added.append(Add(account: account, group: group, access: access, dataProtection: dataProtection))
            guard items[account] == nil else { return false }
            items[account] = data
            return true
        }
    }

    func delete(account: String, group: String?) throws {
        try lock.withLock {
            if locked { throw KeyStoreError.locked }
            items[account] = nil
        }
    }
}

/// Holds every `register` request at the relay until `release()`, and counts them; other ops pass.
private final class RegisterGateHTTP: RelayHTTP, @unchecked Sendable {
    private let lock = NSLock()
    private var inner: (any RelayHTTP)?
    private var requests = 0
    private var released = false
    private var woken = false
    private var held: [CheckedContinuation<Void, Never>] = []
    private var heldWatchers: [CheckedContinuation<Void, Never>] = []

    func wrapping(_ inner: any RelayHTTP) -> any RelayHTTP {
        lock.withLock { self.inner = inner }
        return self
    }

    /// `register` requests that reached the relay.
    var registerRequests: Int { lock.withLock { requests } }

    /// Returns once a register is held, or after `wake()`.
    func untilHeld() async {
        await withCheckedContinuation { continuation in
            let now = lock.withLock {
                if !held.isEmpty || woken { return true }
                heldWatchers.append(continuation)
                return false
            }
            if now { continuation.resume() }
        }
    }

    /// Ends every `untilHeld` wait, held or not (the first caller ended).
    func wake() {
        let watchers = lock.withLock {
            woken = true
            defer { heldWatchers = [] }
            return heldWatchers
        }
        watchers.forEach { $0.resume() }
    }

    func release() {
        let waiting = lock.withLock {
            released = true
            defer { held = [] }
            return held
        }
        waiting.forEach { $0.resume() }
    }

    func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
        let isRegister: Bool = if case .register? = (try? Relay_V1_Request(serializedBytes: body))?.op { true } else { false }
        if isRegister {
            await withCheckedContinuation { continuation in
                let (passes, watchers) = lock.withLock { () -> (Bool, [CheckedContinuation<Void, Never>]) in
                    requests += 1
                    // Only the first register is held: a second one (single-flight broken) passes and ends its caller.
                    if released || requests > 1 { return (true, []) }
                    held.append(continuation)
                    defer { heldWatchers = [] }
                    return (false, heldWatchers)
                }
                watchers.forEach { $0.resume() }
                if passes { continuation.resume() }
            }
        }
        return try await relay().post(url, body: body, headers: headers)
    }

    func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
        try await relay().put(url, file: file, headers: headers)
    }

    func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
        try await relay().get(url, to: file, maxBytes: maxBytes, headers: headers)
    }

    private func relay() throws -> any RelayHTTP {
        guard let inner = lock.withLock({ inner }) else { throw URLError(.badURL) }
        return inner
    }
}

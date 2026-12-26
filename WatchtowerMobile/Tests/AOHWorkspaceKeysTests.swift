import CryptoKit
import Foundation
import WatchtowerE2ETesting
import WatchtowerInterface
import WatchtowerKit
import WatchtowerRelayProto
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone's workspace key ring on the production path (AOH Task 34): the zone read brings this phone's keyboxes
/// `kb/<phone>/<epoch>`, `AOHWorkspaceKeys` opens them with the phone's agreement key and keeps the ring in the
/// Keychain; the lease sealed under that key then opens. Writers of the ring: `AOHWorkspaceKeys.take` (each whole
/// zone read) and `forget` (a Forget), both on the main actor, so the later call wins; the hosts write the
/// keyboxes, the phone never does.
@MainActor
final class AOHWorkspaceKeysTests: XCTestCase {
    private func workspace(keybox: Bool = true) async throws -> AOHWorkspaceFixture {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults(), keybox: keybox)
        try await fixture.publishHeartbeats()
        return fixture
    }

    private func epochs(_ fixture: AOHWorkspaceFixture) -> [UInt32] {
        fixture.env.aohKeyRing().keys.map(\.epoch)
    }

    private static let key5: AOHWorkspaceKey = {
        guard let key = AOHWorkspaceKey(id: UUID(), epoch: 5, secret: Data(repeating: 0x07, count: 32)) else {
            preconditionFailure("a 32-byte non-zero secret")
        }
        return key
    }()

    /// No ring is injected: the keybox in the zone fills it and the lease opens in the same read.
    func testTheKeyboxInTheZoneOpensTheLease() async throws {
        let fixture = try await workspace()
        XCTAssertEqual(epochs(fixture), [], "nothing before the first read")
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(epochs(fixture), [3])
        XCTAssertEqual(fixture.env.aohWorkspace?.isWaitingForKey, false)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the opened lease names the host")
    }

    /// The key has not come: the lease waits for it; the keybox arriving opens it on the next read.
    func testALeaseWaitsUntilItsKeyboxComes() async throws {
        let fixture = try await workspace(keybox: false)
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohWorkspace?.isWaitingForKey, true)
        XCTAssertEqual(fixture.env.aohInboxStatusLine, TowerText.aohWaitingForKey)

        fixture.putKeybox()
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohWorkspace?.isWaitingForKey, false)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host)
    }

    /// The ring outlives the app: a relaunch reads it back from the Keychain while the zone no longer carries the
    /// keybox (a read with none of this phone's boxes retires nothing). Without the Keychain the same read waits.
    func testTheRingSurvivesARelaunch() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        let stored = try AOHWorkspaceKeyRingStore(backend: fixture.ringBackend, group: nil).load(link: AOHWorkspaceFixture.link)
        XCTAssertEqual(stored?.keys.map(\.epoch), [3], "kept in the Keychain")

        fixture.zone.drop(AOHKeyboxReader.name(member: TestE2E.deviceIdentity.deviceID, epoch: 3))
        fixture.relaunchKeys()
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(epochs(fixture), [3])
        XCTAssertEqual(fixture.env.aohWorkspace?.isWaitingForKey, false)

        fixture.relaunchKeys(keychain: false)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohWorkspace?.isWaitingForKey, true, "the Keychain was what carried it")
    }

    /// A tampered keybox is skipped (logged by class) and another epoch's box still opens.
    func testATamperedKeyboxIsSkippedTheOthersOpen() async throws {
        let fixture = try await workspace(keybox: false)
        fixture.putKeybox(tamper: true)
        fixture.putKeybox(key: Self.key5)
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(epochs(fixture), [5], "epoch 3's box does not open; epoch 5's does")
        XCTAssertEqual(fixture.env.aohWorkspace?.isWaitingForKey, true, "the lease is sealed under epoch 3")
    }

    /// A keybox signed by a hub outside the pair does not open.
    func testAKeyboxFromAnotherHubIsRefused() async throws {
        let fixture = try await workspace(keybox: false)
        fixture.putKeybox(writer: "CCCC0000-0000-4000-8000-00000000000F")
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(epochs(fixture), [])
    }

    /// The Keychain locked at the read: the ring in memory serves (the lease opens) and is saved by the first read
    /// after the unlock. A save that throws keeps the ring in memory too.
    func testAKeychainThatCannotSaveKeepsTheRingInMemory() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        fixture.ringBackend.isLocked = true
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohWorkspace?.isWaitingForKey, false, "the ring in memory opens the lease")
        fixture.ringBackend.isLocked = false
        let store = AOHWorkspaceKeyRingStore(backend: fixture.ringBackend, group: nil)
        XCTAssertNil(try store.load(link: AOHWorkspaceFixture.link), "nothing saved while locked")
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(try store.load(link: AOHWorkspaceFixture.link)?.keys.map(\.epoch), [3], "saved after the unlock")

        let failing = try await workspace()
        failing.env.aohKeys = AOHWorkspaceKeys(
            keys: failing.phoneKeys, store: AOHWorkspaceKeyRingStore(backend: WritesFail(), group: nil)
        )
        failing.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await failing.env.refreshWorkspace()
        XCTAssertEqual(failing.env.aohWorkspace?.isWaitingForKey, false, "a failed save does not lose the key")
    }

    /// A Forget drops the ring in memory and in the Keychain.
    func testAForgetDropsTheRing() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        fixture.env.forgetWorkspace(hubID: AOHWorkspaceFixture.host)
        XCTAssertNil(try AOHWorkspaceKeyRingStore(backend: fixture.ringBackend, group: nil).load(link: AOHWorkspaceFixture.link))
    }

    // MARK: - removed/ needs the primary's signature (codex #9)

    func testARemovalSignedByAnotherKeyIsIgnored() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        // swiftlint:disable:next force_try
        fixture.removeHost(signer: try! Curve25519.Signing.PrivateKey(rawRepresentation: Data(repeating: 0x33, count: 32)))
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.workspaceListing?.removed, false, "any zone member can seal one; only the tower signs")
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host)
    }

    func testARemovalWaitsWhileThePrimarysKeyIsUnknown() async throws {
        let fixture = try await workspace()
        fixture.env.aohRelayAuthKey = { _ in nil }
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        fixture.removeHost()
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.workspaceListing?.removed, false)
        XCTAssertEqual(fixture.env.removalRecord(in: try zoneRecords(fixture), pair: try XCTUnwrap(fixture.env.aohPair)), .pending)

        fixture.env.aohRelayAuthKey = { $0 == AOHWorkspaceFixture.tower ? AOHWorkspaceFixture.relayAuth.publicKey : nil }
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.workspaceListing?.removed, true, "checked once the key is known")
    }

    private func zoneRecords(_ fixture: AOHWorkspaceFixture) throws -> [AOHPeerZoneRecord] {
        try fixture.zone.changes(Relay_V1_Changes()).changed.map { AOHPeerZoneRecord(name: $0.name, sealed: $0.envelope, savedAt: nil) }
    }

    // MARK: - The Inbox follows the holder

    /// The lease moved to another holder: the Inbox stack (screens of the old hub's card ids) goes back to the root;
    /// a read that keeps the holder keeps it (codex #5).
    func testTheInboxStackResetsWhenTheHolderChanges() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        fixture.env.navigation.inboxPath.append(InboxRoute.notDelivered)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.navigation.inboxPath.count, 1, "the same holder: the stack stays")

        fixture.lease(holder: AOHWorkspaceFixture.towerHost, lastWriter: AOHWorkspaceFixture.towerHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.tower)
        XCTAssertTrue(fixture.env.navigation.inboxPath.isEmpty)
    }

    /// The tab reads the holder's heartbeat for whether the Inbox is on and Allow always; the name stays the
    /// tower's, and the grants are the tower's (codex #6, left as is).
    func testInboxInputsReadTheHolderAndTheTowersName() async throws {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats(
            towerCapabilities: HeartbeatCapabilities(inbox: InboxCapability.policyOff),
            hostCapabilities: HeartbeatCapabilities(inbox: InboxCapability.on, builtinAlways: "on")
        )
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        let held = InboxInputs.current(fixture.env, now: Date())
        XCTAssertEqual(held.capability, InboxCapability.on, "the host's heartbeat")
        XCTAssertTrue(held.builtinAlways)
        XCTAssertEqual(held.hubName, "Acme Mac", "the tower on screen names the Inbox")

        fixture.lease(holder: AOHWorkspaceFixture.towerHost, lastWriter: AOHWorkspaceFixture.towerHost)
        await fixture.env.refreshWorkspace()
        let back = InboxInputs.current(fixture.env, now: Date())
        XCTAssertEqual(back.capability, InboxCapability.policyOff, "the tower's heartbeat again")
        XCTAssertFalse(back.builtinAlways)
        XCTAssertEqual(back.hubName, "Acme Mac")
    }

    // MARK: - A queued press the old holder refused (codex #8)

    private let request = ActRequest(
        requestID: "req-queued", target: DemoSeed.Inbox.waitingForMe, verb: .ref,
        params: ActParams(refKind: .inboxItem, refID: 301, refVerb: .resolve)
    )

    /// The tower's replica row of a queued press it refused `not_holder`, nobody waiting on it.
    private func refusedRow(at: Date, id: String = "act-queued") throws -> PendingAction {
        PendingAction(
            id: id,
            action: ActionRequestPayload(
                id: id, kind: .inboxAct, entityID: nil, params: try HubTransport.wireParams(request),
                createdAt: at, deviceID: "phone"
            ),
            entityRecordName: nil, createdAt: at, state: .failed, errorMessage: "Another host holds the workspace.",
            reason: .notSupported, result: ["code": .string("not_holder")], echoStatus: nil, actionSeq: nil, epoch: nil,
            delivery: nil, undeliveredReason: nil
        )
    }

    private func queuedInboxActs(_ session: HubSession) -> Int {
        ((try? session.store.pendingActions()) ?? []).filter { $0.action.kind == .inboxAct }.count
    }

    /// The holder shows the card: the queued press goes there once and its refusal leaves the tower's row.
    func testAQueuedPressTheOldHolderRefusedGoesToTheNewHolder() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        fixture.host.inbox.apply(DemoSeed.Inbox.feed(now: Date()))
        fixture.tower.inbox.receive(InboxReplicaSnapshot(actions: [try refusedRow(at: fixture.now)]))
        try await poll({ self.queuedInboxActs(fixture.host) == 1 }, "sent to the holder")
        XCTAssertNil(fixture.host.inbox.notice)
        XCTAssertFalse(fixture.tower.inbox.actions.isEmpty, "the tower's row stays until the holder answers")
        // The holder answers: the resend is done and the tower's refused row is dismissed.
        let sent = try XCTUnwrap(fixture.host.store.pendingActions().first { $0.action.kind == .inboxAct })
        fixture.host.inbox.transport.settle(actionID: sent.id, .applied(result: nil))
        try await poll({ fixture.tower.inbox.actions.isEmpty }, "the refusal left the tower's row")
        XCTAssertNil(fixture.host.inbox.notice, "applied, so nothing says it was not")
    }

    /// The Mac came back while the resend ran: the holder refuses it `not_holder` too, and the tower, on screen again,
    /// keeps its row with the refusal and Retry. The press never disappears.
    func testAQueuedPressBothHubsRefusedStaysOnTheTower() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        fixture.host.inbox.apply(DemoSeed.Inbox.feed(now: Date()))
        fixture.tower.inbox.receive(InboxReplicaSnapshot(actions: [try refusedRow(at: fixture.now)]))
        try await pollBounded({ self.queuedInboxActs(fixture.host) == 1 }, "sent to the holder")
        let sent = try XCTUnwrap(fixture.host.store.pendingActions().first { $0.action.kind == .inboxAct })

        fixture.lease(holder: AOHWorkspaceFixture.towerHost, lastWriter: AOHWorkspaceFixture.towerHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.tower)
        let row = InboxPress.row(of: request)
        // The pending row reads busy over any answer: seen, then gone with the refusal, as in the relaunch test below.
        try await pollBounded({ fixture.host.inbox.actions.contains { $0.id == sent.id } }, "the holder's row shows it")
        fixture.host.inbox.transport.settle(actionID: sent.id, .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        _ = try fixture.host.store.dismissAction(id: sent.id)
        try await pollBounded({
            if case .refused? = fixture.host.inbox.rowState(row) { return true }
            return false
        }, "the holder answered")
        for _ in 0 ..< 20 { await Task.yield() }
        XCTAssertEqual(fixture.tower.inbox.actions.map(\.id), ["act-queued"])
        guard case .refused? = fixture.tower.inbox.rowState(row) else {
            return XCTFail("the Inbox on screen shows the refusal with Retry")
        }
    }

    /// Killed after the holder applied the resend but before the tower's refused row was dismissed: on relaunch the
    /// row settles again (the settled set is per process; a fresh row id stands for it here) and is rerouted again,
    /// under the same request_id, so the holder's tower ledger answers it from its stored result (never Run Now twice).
    func testARelaunchRerouteResendsUnderTheSameRequestID() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        fixture.host.inbox.apply(DemoSeed.Inbox.feed(now: Date()))
        fixture.tower.inbox.receive(InboxReplicaSnapshot(actions: [try refusedRow(at: fixture.now)]))
        try await pollBounded({ self.queuedInboxActs(fixture.host) == 1 }, "sent to the holder")
        let first = try XCTUnwrap(fixture.host.store.pendingActions().first { $0.action.kind == .inboxAct })
        XCTAssertEqual(InboxPress.request(of: first)?.requestID, "req-queued:resend")
        // The holder's observation may deliver the pending row late: unseen, the row below reads free too early, then
        // busy again as the relaunch resends.
        try await pollBounded({ fixture.host.inbox.actions.contains { $0.id == first.id } }, "the holder's row shows it")
        // The holder applied it: its echo answers the press and takes the row out of the holder's outbox.
        fixture.host.inbox.transport.settle(actionID: first.id, .applied(result: nil))
        _ = try fixture.host.store.dismissAction(id: first.id)
        try await pollBounded({ fixture.tower.inbox.actions.isEmpty }, "the first run dismissed it")
        try await pollBounded({ fixture.host.inbox.rowState(InboxPress.row(of: self.request)) == nil }, "the holder's row is free")

        let relaunched = try refusedRow(at: fixture.now, id: "act-queued-relaunch")
        fixture.tower.inbox.receive(InboxReplicaSnapshot(actions: [relaunched]))
        try await pollBounded({
            ((try? fixture.host.store.pendingActions()) ?? []).contains { $0.action.kind == .inboxAct && $0.id != first.id }
        }, "sent again after the relaunch")
        let again = try XCTUnwrap(fixture.host.store.pendingActions().first { $0.action.kind == .inboxAct })
        XCTAssertEqual(InboxPress.request(of: again)?.requestID, "req-queued:resend", "one request in the holder's ledger")
    }

    /// The holder cannot take it (no such card): dropped visibly, a line on the Inbox on screen, once.
    func testAQueuedPressTheHolderCannotTakeIsDroppedVisibly() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        fixture.tower.inbox.receive(InboxReplicaSnapshot(actions: [try refusedRow(at: fixture.now)]))
        try await poll({ fixture.host.inbox.notice != nil }, "the Inbox on screen says so")
        XCTAssertEqual(fixture.host.inbox.notice, InboxPhoneText.queuedPressDropped(hub: fixture.tower.hubName ?? ""))
        XCTAssertEqual(queuedInboxActs(fixture.host), 0)
        try await poll({ fixture.tower.inbox.actions.isEmpty }, "dismissed, so a relaunch does not say it again")
    }
}

/// A Keychain that reads (empty) but refuses every write.
private final class WritesFail: KeychainBackend, @unchecked Sendable {
    struct Refused: Error {}

    func read(account: String, group: String?) throws -> Data? { nil }
    func write(_ data: Data, account: String, access: KeyAccess, group: String?, dataProtection: Bool) throws { throw Refused() }
    func add(_ data: Data, account: String, access: KeyAccess, group: String?, dataProtection: Bool) throws -> Bool {
        throw Refused()
    }
    func delete(account: String, group: String?) throws {}
}

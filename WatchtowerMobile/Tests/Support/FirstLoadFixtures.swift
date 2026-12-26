import CryptoKit
import Foundation
import os
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// What the test hub writes for a first load (#3549), sealed as the hub seals it, and the clocks its tests move.
enum FirstLoadRecords {
    /// `kind` records with these numbers.
    static func slices(_ kind: SliceKind, _ numbers: Range<Int>, epoch: UInt32) throws -> [CloudRecord] {
        let first = TestPhone.nextSeqBlock()
        return try numbers.enumerated().map { offset, number in
            let slice = SliceRecord(kind: kind, id: "\(kind.rawValue)-\(number)", modifiedAt: Date(), payload: Data("{}".utf8))
            return try TestE2E.sealedDataRecord(CloudRecordFactory.record(for: slice), epoch: epoch, seq: first + UInt64(offset))
        }
    }

    /// The hub's heartbeat of the data zone.
    static func heartbeat(epoch: UInt32, firstLoad: String? = "on", inbox: String? = "on") throws -> CloudRecord {
        let now = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))
        let beat = HeartbeatPayload(
            updatedAt: now, appVersion: "1", hubID: TestE2E.hubID.uuidString, macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now, ownerUser: "",
            sharing: .none, capabilities: HeartbeatCapabilities(inbox: inbox, firstLoad: firstLoad))
        return try TestE2E.sealedDataRecord(
            CloudRecordFactory.record(for: beat, modifiedAt: now), epoch: epoch, seq: TestPhone.nextSeqBlock())
    }

    static func hint(
        link: String, epoch: UInt32, ready: Bool = false, kinds: [SliceKind: Int]?, missing: [SliceKind]? = nil
    ) -> FirstLoadHint {
        let numbers = kinds.map { Dictionary(uniqueKeysWithValues: $0.map { ($0.key.rawValue, $0.value) }) }
        return FirstLoadHint(link: link, epoch: epoch, ready: ready, kinds: numbers, missing: missing?.map(\.rawValue))
    }

    /// The heartbeat copy of the phone's mailbox with the hub's word on the first load, for a phone linked with
    /// `linkNonce`.
    static func heartbeatCopy(
        _ hint: FirstLoadHint, linkNonce: Data = TestE2E.linkNonce, sealedAt epoch: UInt32
    ) async throws -> CloudRecord {
        let json = try XCTUnwrap(String(bytes: try JSONEncoder().encode(hint), encoding: .utf8))
        let named = try await TestPhone.transport().heartbeatCopyWireName()
        let wire = try XCTUnwrap(named)
        let frame = InnerFrame(
            kind: RelayRecordKind.heartbeat.rawValue, id: "heartbeat",
            payload: Data("{\"updated_at\":\(Int(Date().timeIntervalSince1970)),\"first_load\":\(json)}".utf8))
        let key = try KeyDerivation.relayKey(
            agreementPrivate: TestE2E.hubAgreementKey, peerPublic: TestE2E.deviceIdentity.agreement.publicKey,
            linkNonce: linkNonce, hubID: TestE2E.hubID, deviceID: TestE2E.deviceID, epoch: epoch, direction: .hubToPhone)
        let envelope = try EnvelopeSealer.sealSymmetric(
            frame, envelopeClass: .relayToPhone, key: key, hubID: TestE2E.hubID, senderID: TestE2E.hubID, epoch: epoch,
            seq: TestPhone.nextSeqBlock(), context: EnvelopeContext(zone: .relay, wireName: wire), signer: nil)
        return CloudRecord(recordName: wire, zone: .relay, kind: WireKind.envelope, modifiedAt: Date(), payload: envelope)
    }

    /// A session's sleep with the slow count on `slow` and every other sleep on `poll`.
    static func sleep(poll: TickSleeper, slow: ManualTestClock) -> @Sendable (Duration) async throws -> Void {
        { wait in
            guard wait == HubSession.firstLoadSlowAfter else { return try await poll.sleep(wait) }
            try await slow.sleep(until: slow.now.advanced(by: wait), tolerance: nil)
        }
    }
}

/// The network path a test sets.
final class FakeNetworkPath: NetworkPathReading {
    private struct State {
        var isOffline = false
        var body: (@Sendable () -> Void)?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    var isOffline: Bool { state.withLock { $0.isOffline } }

    func onChange(_ body: @escaping @Sendable () -> Void) {
        state.withLock { $0.body = body }
    }

    func set(offline: Bool) {
        let body = state.withLock { state in
            state.isOffline = offline
            return state.body
        }
        body?()
    }

    /// `inner` as the phone reaches it: every request fails while the path is offline.
    func wrap(_ inner: any RelayHTTP) -> any RelayHTTP { Wrapped(inner: inner, path: self) }

    private func check() throws {
        if isOffline { throw URLError(.notConnectedToInternet) }
    }

    private struct Wrapped: RelayHTTP {
        let inner: any RelayHTTP
        let path: FakeNetworkPath

        func post(_ url: URL, body: Data, headers: [String: String]) async throws -> (status: Int, body: Data) {
            try path.check()
            return try await inner.post(url, body: body, headers: headers)
        }

        func put(_ url: URL, file: URL, headers: [String: String]) async throws -> Int {
            try path.check()
            return try await inner.put(url, file: file, headers: headers)
        }

        func get(_ url: URL, to file: URL, maxBytes: Int64, headers: [String: String]) async throws -> Int {
            try path.check()
            return try await inner.get(url, to: file, maxBytes: maxBytes, headers: headers)
        }
    }
}

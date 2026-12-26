import CryptoKit
import WatchtowerE2ETesting
import XCTest
@testable import WatchtowerSync

/// The notification extension's half of `K_alert` (mobile E2E spec §2.2, §2.6, F21): an `ask_alert` envelope opens
/// with the alert key and the hub's public signing key only, both read from the shared alert group.
final class AlertOpenerTests: XCTestCase {
    private let stamp = Date(timeIntervalSince1970: 1_700_000_000)
    private var hubID: String { TestE2E.hubID.uuidString }

    /// The hub's payload as `AskAlertSlice` encodes it (RelayCoder: snake_case keys, sorted).
    private let alertJSON = """
        {"ask_id":42,"body":"Approve the Acme rollout plan","event":"ask","key":"ask-42","quick":true,"session_id":7,\
        "title":"Acme","workbench_id":3,"workbench_name":"Acme"}
        """

    private func alertRecord(id: String = "42") -> CloudRecord {
        CloudRecord(
            recordName: SliceKind.askAlert.recordName(id: id), zone: .data, kind: SliceKind.askAlert.rawValue,
            modifiedAt: stamp, payload: Data(alertJSON.utf8))
    }

    private func seal(_ record: CloudRecord, epoch: UInt32 = 1) async throws -> CloudRecord {
        try await TestE2E.hubTransport(TestE2E.hub(epoch: epoch)).seal(record)
    }

    private func material(epochs: [UInt32] = [1]) throws -> AlertMaterial {
        try XCTUnwrap(TestE2E.phoneStore(epochs: epochs).alertMaterial(hubID))
    }

    private let expected = WorkAlertPayload(
        event: .ask, key: "ask-42", workbenchID: 3, workbenchName: "Acme", sessionID: 7, askID: 42, requestID: nil,
        title: "Acme", body: "Approve the Acme rollout plan", quick: true)

    func testAnAlertOpensWithTheAlertKeyOnly() async throws {
        let wire = try await seal(alertRecord())
        let opener = AlertOpener(material: try material())

        XCTAssertEqual(try opener.payload(wireName: wire.recordName, envelope: wire.payload), expected)

        // The data key of the same epoch does not open it.
        XCTAssertThrowsError(try EnvelopeSealer.openSymmetric(
            wire.payload, accepting: [.alert], context: EnvelopeContext(zone: .data, wireName: wire.recordName),
            verifier: TestE2E.hubSigningKey.publicKey
        ) { _ in TestE2E.dataKey(epoch: 1) }) { XCTAssertEqual($0 as? EnvelopeError, .authenticationFailed) }

        // A `.data` envelope is refused by class, before any key is tried.
        let data = try await seal(CloudRecord(
            recordName: SliceKind.ownerAsk.recordName(id: "42"), zone: .data, kind: SliceKind.ownerAsk.rawValue,
            modifiedAt: stamp, payload: Data("{}".utf8)))
        XCTAssertThrowsError(try opener.payload(wireName: data.recordName, envelope: data.payload)) {
            XCTAssertEqual($0 as? EnvelopeError, .wrongClass(.data))
        }
        XCTAssertNil(opener.open(wireName: data.recordName, envelope: data.payload))

        // An alert envelope whose frame is not an ask alert is refused too.
        let other = try EnvelopeSealer.sealSymmetric(
            InnerFrame(kind: SliceKind.ownerAsk.rawValue, id: "owner_ask-42", payload: Data(alertJSON.utf8)),
            envelopeClass: .alert, key: TestE2E.alertKey(epoch: 1), hubID: TestE2E.hubID, senderID: TestE2E.hubID,
            epoch: 1, seq: 9, context: EnvelopeContext(zone: .data, wireName: "other"), signer: TestE2E.hubSigningKey)
        XCTAssertThrowsError(try opener.payload(wireName: "other", envelope: other)) {
            XCTAssertEqual($0 as? EnvelopeError, .frameMalformed)
        }
    }

    /// The shared-group item carries the alert keys and the hub's public signing key, nothing else (§2.6).
    func testTheAlertStoreHoldsNoDataOrMetaKey() throws {
        let backend = FakeKeychainBackend()
        let store = KeychainPhoneKeyStore(backend: backend, privateGroup: "TEAM.private", alertGroup: "TEAM.alerts")
        let dataKey = Data(repeating: 0xD1, count: 32), metaKey = Data(repeating: 0xA1, count: 32)
        let agreementKey = Data(repeating: 0x08, count: 32), linkNonce = Data(repeating: 0x09, count: 16)
        try store.saveHubLink(HubLinkKeys(
            hubID: "hub-1", hubSigningKey: Data(repeating: 0x07, count: 32), hubAgreementKey: agreementKey,
            linkNonce: linkNonce, metaKey: metaKey,
            epochs: [EpochKeys(epoch: 1, dataKey: dataKey, alertKey: Data(repeating: 0xE1, count: 32))]))

        let shared = backend.writes.filter { $0.group == "TEAM.alerts" }
        XCTAssertEqual(shared.map(\.account), ["alert.hub-1"], "one item in the shared group")
        let bytes = try XCTUnwrap(shared.first?.data)
        for secret in [dataKey, metaKey, agreementKey, linkNonce] {
            XCTAssertNil(bytes.firstRange(of: secret), "raw secret in the shared item")
            XCTAssertNil(bytes.firstRange(of: Data(secret.base64EncodedString().utf8)), "base64 secret in the shared item")
        }
        let object = try XCTUnwrap(try JSONSerialization.jsonObject(with: bytes) as? [String: Any])
        XCTAssertEqual(Set(object.keys), ["epochs", "hubSigningKey"])
        let epochs = try XCTUnwrap(object["epochs"] as? [[String: Any]])
        XCTAssertEqual(epochs.map { $0["dataKey"] as? String }, [""], "the data key slot is empty")
    }

    /// F21: the opener is built from `AlertMaterial` alone, so it cannot reach a private item by construction.
    func testTheOpenerNeedsOnlyAlertMaterial() async throws {
        let wire = try await seal(alertRecord())
        let material = try material()
        let opener = AlertOpener(material: material)
        XCTAssertEqual(Mirror(reflecting: opener).children.map(\.label), ["material"], "no store, no other key")
        XCTAssertEqual(opener.open(wireName: wire.recordName, envelope: wire.payload), expected)

        let wrongSigner = AlertMaterial(
            epochs: material.epochs, hubSigningKey: Curve25519.Signing.PrivateKey().publicKey.rawRepresentation)
        XCTAssertThrowsError(try AlertOpener(material: wrongSigner).payload(wireName: wire.recordName, envelope: wire.payload)) {
            XCTAssertEqual($0 as? EnvelopeError, .signatureInvalid)
        }
        XCTAssertNil(AlertOpener(material: wrongSigner).open(wireName: wire.recordName, envelope: wire.payload))

        // The AAD binds the record name: the envelope moved under another name does not open.
        XCTAssertNil(opener.open(wireName: "moved", envelope: wire.payload))
    }

    /// Task 14: a rotation reseals open alerts under the new epoch without a new signal, so an alert of the current
    /// and of the previous epoch both open; an epoch the material does not hold is nil (the generic text is shown).
    func testAnAlertOfAnUnknownEpochFailsQuietly() async throws {
        let material = try material(epochs: [1, 2])
        let opener = AlertOpener(material: material)
        for epoch: UInt32 in [1, 2] {
            let wire = try await seal(alertRecord(), epoch: epoch)
            XCTAssertEqual(opener.open(wireName: wire.recordName, envelope: wire.payload), expected, "epoch \(epoch)")
        }
        let newer = try await seal(alertRecord(), epoch: 3)
        XCTAssertNil(opener.open(wireName: newer.recordName, envelope: newer.payload))
        XCTAssertThrowsError(try opener.payload(wireName: newer.recordName, envelope: newer.payload)) {
            XCTAssertEqual($0 as? SecureTransportError, .keysUnavailable)
        }
        XCTAssertNil(opener.open(wireName: "garbage", envelope: Data("not an envelope".utf8)))
    }

    /// A payload that does not decode is `frameMalformed`, never a `DecodingError` that could carry its content.
    func testAnUndecodablePayloadIsMalformed() async throws {
        var record = alertRecord()
        record = CloudRecord(
            recordName: record.recordName, zone: .data, kind: record.kind, modifiedAt: stamp, payload: Data("{\"ask_id\":\"x\"}".utf8))
        let wire = try await seal(record)
        XCTAssertThrowsError(try AlertOpener(material: try material()).payload(wireName: wire.recordName, envelope: wire.payload)) {
            XCTAssertEqual($0 as? EnvelopeError, .frameMalformed)
        }
    }

    func testEveryEventRoundTripsThroughTheSealedEnvelope() async throws {
        let opener = AlertOpener(material: try material())
        let stopped = WorkAlertPayload(
            event: .sessionStopped, key: WorkAlertKey.stop(session: 7, stateAt: stamp), workbenchID: 3,
            workbenchName: "Acme", sessionID: 7, askID: nil, requestID: nil, title: "Acme \u{00B7} Fix login",
            body: "Stopped", quick: false)
        let payloads = [
            expected,
            WorkAlertPayload(
                event: .permission, key: WorkAlertKey.permission(5), workbenchID: 3, workbenchName: "Acme", sessionID: 7,
                askID: nil, requestID: 5, title: "Acme", body: "Needs permission", quick: false),
            stopped,
            WorkAlertPayload(
                event: .sessionFailed, key: "stop-7-1", workbenchID: 3, workbenchName: "Acme", sessionID: nil,
                askID: nil, requestID: nil, title: "Acme", body: "Failed", quick: false)
        ]
        for payload in payloads {
            let record = CloudRecord(
                recordName: SliceKind.askAlert.recordName(id: payload.key), zone: .data, kind: SliceKind.askAlert.rawValue,
                modifiedAt: stamp, payload: try JSONEncoder().encode(payload))
            let wire = try await seal(record)
            XCTAssertEqual(opener.open(wireName: wire.recordName, envelope: wire.payload), payload, payload.key)
        }
        // The encoder writes the spec's snake_case keys.
        let object = try XCTUnwrap(try JSONSerialization.jsonObject(with: JSONEncoder().encode(payloads[1])) as? [String: Any])
        XCTAssertEqual(
            Set(object.keys),
            ["event", "key", "workbench_id", "workbench_name", "session_id", "request_id", "title", "body", "quick"])
        XCTAssertEqual(object["event"] as? String, "permission")
        let stoppedObject = try JSONSerialization.jsonObject(with: JSONEncoder().encode(stopped)) as? [String: Any]
        XCTAssertEqual(stoppedObject?["event"] as? String, "session_stopped")
    }

    func testAnOldAskShapedPayloadDoesNotOpen() async throws {
        let old = """
            {"ask_id":42,"kind":"question","quick":true,"session_id":7,"title":"Approve","workbench_id":3,"workbench_name":"Acme"}
            """
        let wire = try await seal(CloudRecord(
            recordName: SliceKind.askAlert.recordName(id: "42"), zone: .data, kind: SliceKind.askAlert.rawValue,
            modifiedAt: stamp, payload: Data(old.utf8)))
        XCTAssertNil(AlertOpener(material: try material()).open(wireName: wire.recordName, envelope: wire.payload))
    }

    /// A notice the hub pushes (`WorkAlertFields` of a notice, RelayCoder's sorted snake_case keys) opens with its kind,
    /// category and deeplink.
    func testNoticePayloadDecodes() async throws {
        let json = """
            {"body":"Starts in 5 minutes","category":"meetings","deeplink":"tab:calendar","event":"notice",\
            "key":"ntc-meeting-1","kind_id":"meeting.reminder","quick":false,"title":"Acme sync","workbench_id":0,\
            "workbench_name":""}
            """
        let wire = try await seal(CloudRecord(
            recordName: SliceKind.askAlert.recordName(id: "ntc-meeting-1"), zone: .data, kind: SliceKind.askAlert.rawValue,
            modifiedAt: stamp, payload: Data(json.utf8)))
        let payload = try AlertOpener(material: try material()).payload(wireName: wire.recordName, envelope: wire.payload)
        XCTAssertEqual(payload, WorkAlertPayload(
            event: .notice, key: "ntc-meeting-1", workbenchID: 0, workbenchName: "", sessionID: nil, askID: nil,
            requestID: nil, title: "Acme sync", body: "Starts in 5 minutes", quick: false, kindID: "meeting.reminder",
            category: "meetings", deeplink: "tab:calendar"))
        // The encoder writes the hub's keys back.
        let object = try XCTUnwrap(try JSONSerialization.jsonObject(with: JSONEncoder().encode(payload)) as? [String: Any])
        XCTAssertEqual(object["kind_id"] as? String, "meeting.reminder")
        XCTAssertEqual(object["category"] as? String, "meetings")
        XCTAssertEqual(object["deeplink"] as? String, "tab:calendar")
    }

    /// An agent alert from a hub before the notifications module has no `kind_id`, `category` or `deeplink`: it still
    /// opens, with all three nil.
    func testOldPayloadWithoutKindIDStillDecodes() async throws {
        let wire = try await seal(alertRecord())
        let payload = try AlertOpener(material: try material()).payload(wireName: wire.recordName, envelope: wire.payload)
        XCTAssertEqual(payload, expected)
        XCTAssertNil(payload.kindID)
        XCTAssertNil(payload.category)
        XCTAssertNil(payload.deeplink)
    }

    /// An event this build does not know does not open: the extension shows the generic text.
    func testAnUnknownEventDoesNotOpen() async throws {
        let json = #"{"body":"B","event":"something_new","key":"x-1","quick":false,"title":"T","workbench_id":0,"workbench_name":""}"#
        let wire = try await seal(CloudRecord(
            recordName: SliceKind.askAlert.recordName(id: "x-1"), zone: .data, kind: SliceKind.askAlert.rawValue,
            modifiedAt: stamp, payload: Data(json.utf8)))
        XCTAssertNil(AlertOpener(material: try material()).open(wireName: wire.recordName, envelope: wire.payload))
    }

    func testKeyFormats() {
        XCTAssertEqual(WorkAlertKey.ask(42), "ask-42")
        XCTAssertEqual(WorkAlertKey.permission(5), "perm-5")
        XCTAssertEqual(WorkAlertKey.stop(session: 7, stateAt: Date(timeIntervalSince1970: 1_700_000_000.123)), "stop-7-1700000000123")
    }

    /// The stop key is exact integer milliseconds: a stamp whose `* 1000` lands just under the whole millisecond in
    /// floating point still keys at that millisecond, so every pass names one stop the same way.
    func testTheStopKeyIsExactMilliseconds() {
        // 1_089_010_964.738 * 1000 is 1089010964737.9998… as a Double.
        XCTAssertEqual(WorkAlertKey.stop(session: 7, stateAt: Date(timeIntervalSince1970: 1_089_010_964.738)), "stop-7-1089010964738")
        XCTAssertEqual(
            WorkAlertKey.stop(session: 7, stateAt: Date(timeIntervalSince1970: Double(1_080_484_254_215) / 1000)), "stop-7-1080484254215"
        )
    }

    /// The extension reads the material from the alert group without a full phone key store.
    func testTheExtensionReadsTheMaterialFromTheAlertGroupDirectly() throws {
        let backend = FakeKeychainBackend()
        let store = KeychainPhoneKeyStore(backend: backend, privateGroup: "TEAM.private", alertGroup: "TEAM.alerts")
        let keys = HubLinkKeys(
            hubID: "hub-1", hubSigningKey: Data(repeating: 0x07, count: 32), hubAgreementKey: Data(repeating: 0x08, count: 32),
            linkNonce: Data(repeating: 0x09, count: 16), metaKey: Data(repeating: 0xA1, count: 32),
            epochs: [EpochKeys(epoch: 1, dataKey: Data(repeating: 0xD1, count: 32), alertKey: Data(repeating: 0xE1, count: 32))])
        try store.saveHubLink(keys)
        XCTAssertEqual(
            try KeychainPhoneKeyStore.alertMaterial("hub-1", backend: backend, alertGroup: "TEAM.alerts"),
            try store.alertMaterial("hub-1"))
        XCTAssertNil(try KeychainPhoneKeyStore.alertMaterial("hub-1", backend: backend, alertGroup: "TEAM.private"))
    }
}

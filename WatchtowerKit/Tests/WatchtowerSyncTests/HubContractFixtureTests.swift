import CryptoKit
import XCTest
@testable import WatchtowerSync

/// The phone side of the shared phone <-> hub contract fixture
/// (`Tests/Fixtures/link/hub_contract_cases.json`, go hub spec §12a). The Go
/// hub's `internal/hub/wire` reads the same file.
final class HubContractFixtureTests: XCTestCase {
    private static let fixtureURL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // WatchtowerSyncTests
        .deletingLastPathComponent() // Tests
        .appendingPathComponent("Fixtures/link/hub_contract_cases.json")

    private func load() throws -> [String: [[String: Any]]] {
        let data = try Data(contentsOf: Self.fixtureURL)
        return try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: [[String: Any]]])
    }

    /// Re-serialises a fixture object (the `json` member) to bytes for the decoder.
    private func bytes(_ object: Any) throws -> Data {
        try JSONSerialization.data(withJSONObject: object)
    }

    func testDeviceGrantCasesDecodeAndIgnoreNewKeys() throws {
        let cases = try XCTUnwrap(load()["device_grant"])
        XCTAssertFalse(cases.isEmpty)
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let grant = try RelayCoder.makeDecoder().decode(DeviceGrant.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
            // The expected decoding (new keys included) reads to the same grant.
            let expected = try RelayCoder.makeDecoder().decode(DeviceGrant.self, from: bytes(try XCTUnwrap(fixtureCase["expect"])))
            XCTAssertEqual(grant, expected, name)

            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(grant.linked, kit["linked"] as? Bool, name)
            XCTAssertEqual(grant.awaitingConfirmation, kit["awaiting_confirmation"] as? Bool, name)
            XCTAssertEqual(grant.confirmNonce, kit["confirm_nonce"] as? String, name)
            XCTAssertEqual(grant.linkCodeTag, kit["link_code_tag"] as? String, name)
            XCTAssertEqual(grant.revoked, kit["revoked"] as? Bool, name)
            XCTAssertEqual(grant.mayStartSessions, kit["may_start_sessions"] as? Bool, name)
            XCTAssertEqual(grant.permissionsAllowed, kit["permissions_allowed"] as? Bool, name)
            XCTAssertEqual(grant.chatAllowed, kit["chat_allowed"] as? Bool, name)
            XCTAssertEqual(grant.name, kit["name"] as? String, name)
            XCTAssertEqual(grant.scope.rawValue, kit["scope"] as? String, name)
            XCTAssertEqual(grant.typingAllowed, kit["typing_allowed"] as? Bool, name)
            XCTAssertEqual(grant.linkedAt?.timeIntervalSince1970, kit["linked_at"] as? Double, name)
            XCTAssertEqual(grant.decidedAt?.timeIntervalSince1970, kit["decided_at"] as? Double, name)
            XCTAssertTrue(kit.keys.contains("ordered_actions"), name)
            let ordered = kit["ordered_actions"] as? Int
            XCTAssertEqual(grant.orderedActions, ordered, name)
            XCTAssertEqual(grant.runsOrderedActions, (ordered ?? 0) >= 1, name)
        }
    }

    /// The heartbeat's hub kind (#1783): an older hub sends none and reads as a Mac; `server` and a kind this
    /// build does not know do not. Every case decodes, and `hub_kind` re-encodes exactly as the Go hub writes it.
    func testHeartbeatCasesReadTheHubKind() throws {
        let cases = try XCTUnwrap(load()["heartbeat"])
        XCTAssertTrue(cases.contains { $0["name"] as? String == "hub_kind_server" })
        XCTAssertTrue(cases.contains { $0["name"] as? String == "first_load_on" })
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let json = try XCTUnwrap(fixtureCase["json"] as? [String: Any], name)
            let heartbeat = try RelayCoder.makeDecoder().decode(HeartbeatPayload.self, from: bytes(json))
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(heartbeat.isMac, kit["is_mac"] as? Bool, name)
            XCTAssertEqual(heartbeat.hubKind?.rawValue, json["hub_kind"] as? String, name)
            let encoded = try XCTUnwrap(
                JSONSerialization.jsonObject(with: RelayCoder.makeEncoder().encode(heartbeat)) as? [String: Any], name)
            XCTAssertEqual(encoded["hub_kind"] as? String, json["hub_kind"] as? String, name)
            // The capabilities: recordings is on unless "off"; chat is offered only on an explicit "on" (D4).
            XCTAssertEqual(heartbeat.recordingsOffered, kit["recordings_offered"] as? Bool, name)
            XCTAssertEqual(heartbeat.chatOffered, (kit["chat"] as? String) == "on", name)
            XCTAssertEqual(heartbeat.capabilities?.chat, kit["chat"] as? String, name)
            XCTAssertEqual(heartbeat.capabilities?.chatReason, kit["chat_reason"] as? String, name)
            // The phone Inbox: "on" or "policy_off" with its reason; absent on an older hub.
            XCTAssertEqual(heartbeat.capabilities?.inbox, kit["inbox"] as? String, name)
            XCTAssertEqual(heartbeat.capabilities?.inboxReason, kit["inbox_reason"] as? String, name)
            // The chat's Retry and Dismiss (mobile Inbox spec §12.9): absent on an older hub.
            XCTAssertEqual(heartbeat.capabilities?.chatActions, kit["chat_actions"] as? String, name)
            // #2595: Allow always on a chat's built-in call card; absent on an older hub.
            XCTAssertEqual(heartbeat.capabilities?.builtinAlways, kit["builtin_always"] as? String, name)
            XCTAssertEqual(heartbeat.capabilities?.builtinAlwaysOn ?? false, kit["builtin_always"] as? String == "on", name)
            // #3277: the hub honours the phone's press_id; absent from an older hub.
            XCTAssertEqual(heartbeat.capabilities?.pressIDs, kit["press_ids"] as? String, name)
            XCTAssertEqual(heartbeat.capabilities?.pressIDsOn ?? false, kit["press_ids"] as? String == "on", name)
            // #3549: the hub sends the first-load hint; absent from an older hub.
            XCTAssertEqual(heartbeat.capabilities?.firstLoad, kit["first_load"] as? String, name)
            XCTAssertEqual(heartbeat.capabilities?.firstLoadOn ?? false, kit["first_load"] as? String == "on", name)
            // #1873: stuck_since reads as a date and re-encodes as the hub wrote it; absent unless a kind is stuck.
            XCTAssertEqual(heartbeat.stuckSince?.timeIntervalSince1970, kit["stuck_since"] as? Double, name)
            XCTAssertEqual(encoded["stuck_since"] as? Double, json["stuck_since"] as? Double, name)
            // #1886: background_ai is optional; an unknown value reads as nil.
            XCTAssertEqual(heartbeat.backgroundAI?.rawValue, kit["background_ai"] as? String, name)
            XCTAssertEqual(encoded["background_ai"] as? String, json["background_ai"] as? String, name)
            // AOH Task 31: aoh_reason and aoh_link travel as the hub wrote them; absent from a hub with no link.
            XCTAssertEqual(heartbeat.aohReason, kit["aoh_reason"] as? String, name)
            let link = heartbeat.aohLink.map { [$0.workspaceLinkID, $0.role.rawValue, $0.hostID, $0.peerHostID] }
            XCTAssertEqual(link, kit["aoh_link"] as? [String], name)
            XCTAssertEqual(encoded["aoh_link"] as? NSDictionary, json["aoh_link"] as? NSDictionary, name)
            // Re-encoded, the capabilities this build knows are what the hub wrote (an unknown key is dropped).
            let knownKeys = [
                "recordings", "chat", "chat_reason", "inbox", "inbox_reason", "chat_actions", "inbox_tune",
                "builtin_always", "press_ids", "first_load"
            ]
            let known = (json["capabilities"] as? [String: Any])?.filter { knownKeys.contains($0.key) }
            XCTAssertEqual(encoded["capabilities"] as? NSDictionary, known as NSDictionary?, name)
        }
    }

    /// The exact cases, as the Go `TestHubContractFixture_RecordingSwitch` lists them: one added or renamed on one
    /// side only fails here.
    func testHeartbeatCaseNames() throws {
        let cases = try XCTUnwrap(load()["heartbeat"])
        XCTAssertEqual(cases.compactMap { $0["name"] as? String }.sorted(), [
            "capabilities_on", "capabilities_off", "capabilities_absent", "capabilities_unknown_value",
            "unknown_capability_key", "hub_kind_mac", "hub_kind_server", "hub_kind_unknown_value", "chat_on",
            "chat_actions_retry_dismiss", "builtin_always_on", "first_load_on", "chat_off_runner_down", "inbox_on",
            "inbox_policy_off", "stuck_since", "background_ai_organization", "aoh_link_and_reason"
        ].sorted())
    }

    /// The chat capability fixture cases are there, and an absent `capabilities` object is not a chat host.
    func testHeartbeatChatCapabilityIsAnExplicitOn() throws {
        let cases = try XCTUnwrap(load()["heartbeat"])
        let names = cases.compactMap { $0["name"] as? String }
        XCTAssertTrue(names.contains("chat_on") && names.contains("chat_off_runner_down"))
        let older = HeartbeatPayload(
            updatedAt: Date(), appVersion: "1", hubID: "h", macName: "m", flavor: .default, lastPublishAt: nil,
            lastRelayAt: nil, relayBacklog: 0, accounts: [], enabledAt: Date(), ownerUser: "", sharing: .none)
        XCTAssertFalse(older.chatOffered)
        XCTAssertTrue(older.recordingsOffered)
        let reason = HeartbeatCapabilities(chat: "off", chatReason: "desktop_too_old")
        XCTAssertEqual(reason.chatOffReason, .desktopTooOld)
        XCTAssertEqual(HeartbeatCapabilities(chat: "off", chatReason: "from_the_future").chatOffReason?.isKnown, false)
    }

    /// `inbox_act`'s idempotency and grant per verb, pinned for the Go hub's dispatcher and the phone alike: the
    /// rows are well formed, every verb is listed, and exactly approve, approve_all, retry, every press and Run Now are not
    /// idempotent (the hub answers outcome_unknown for those after a stop; the phone never re-sends them).
    func testInboxActIdempotency() throws {
        XCTAssertEqual(ActionKind.inboxAct.rawValue, "inbox_act")
        let rows = try XCTUnwrap(load()["inbox_act_idempotency"])
        var verbs = Set<String>()
        for row in rows {
            let verb = try XCTUnwrap(row["verb"] as? String)
            let idempotent = try XCTUnwrap(row["idempotent"] as? Bool, verb)
            let grant = try XCTUnwrap(row["grant"] as? String, verb)
            XCTAssertTrue(["", "permissions", "typing"].contains(grant), verb)
            let approval = row["approval_verb"] as? String
            let nonIdempotent = verb == "press" || verb == "run_now" || ["approve", "approve_all", "retry"].contains(approval ?? "")
            XCTAssertEqual(idempotent, !nonIdempotent, "\(verb) \(approval ?? "")")
            // ask #1349: typing for a Reply; permissions for the other owner gestures; none for the rest.
            let reply = verb == "reply_propose" || (verb == "press" && row["action_kind"] as? String == "reply")
            let owner = verb == "press" || ["approve", "approve_all", "retry", "dismiss"].contains(approval ?? "")
                || row["ref_verb"] as? String == "make_task"
            XCTAssertEqual(grant, reply ? "typing" : owner ? "permissions" : "", verb)
            verbs.insert(verb)
        }
        XCTAssertEqual(verbs, ["read", "done", "dismiss", "press", "run_now", "ref", "reply_propose", "approval"])
    }

    /// Equal as JSON objects (key order and number spelling aside).
    private func assertSameJSON(_ data: Data, _ expected: Any, _ name: String) throws {
        let got = try JSONSerialization.jsonObject(with: data) as? NSDictionary
        XCTAssertEqual(got, expected as? NSDictionary, name)
    }

    /// The phone's action payloads: `action_seq` is read and written exactly as the Go `wire.ActionRequest`
    /// does, and the re-encoding carries no key the Go struct lacks.
    /// Compares with `expect` (the Go `wire.Marshal` re-encoding), which equals `json` minus dropped unknown keys.
    func testActionCasesRoundTrip() throws {
        let cases = try XCTUnwrap(load()["action"])
        XCTAssertGreaterThanOrEqual(cases.count, 4)
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let action = try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            let seq = (kit["action_seq"] as? NSNumber)?.uint64Value
            XCTAssertEqual(action.actionSeq, seq, name)
            XCTAssertEqual(action.status.rawValue, kit["status"] as? String, name)
            let recordName: String
            if let seq {
                let device = try XCTUnwrap(action.deviceID.flatMap(UUID.init(uuidString:)), name)
                recordName = ActionRequestPayload.orderedRecordName(deviceID: device, actionSeq: seq)
            } else {
                recordName = action.recordName
            }
            XCTAssertEqual(recordName, kit["record_name"] as? String, name)
            try assertSameJSON(RelayCoder.makeEncoder().encode(action), try XCTUnwrap(fixtureCase["expect"]), name)
        }
    }

    /// Control records decode whatever their kind; an unknown kind keeps its raw value, and the keybox inside
    /// `transport_switched` is ignored in Phase 1.
    func testControlCasesDecode() throws {
        let cases = try XCTUnwrap(load()["control"])
        XCTAssertGreaterThanOrEqual(cases.count, 5)
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let control = try RelayCoder.makeDecoder().decode(ControlPayload.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(control.kind.rawValue, kit["kind"] as? String, name)
            XCTAssertEqual(control.deviceID, kit["device_id"] as? String, name)
            XCTAssertEqual(control.hubID, kit["hub_id"] as? String, name)
            XCTAssertEqual(control.seq, (kit["seq"] as? NSNumber)?.uint64Value, name)
            XCTAssertEqual(control.epoch, (kit["epoch"] as? NSNumber)?.uint32Value, name)
            XCTAssertEqual(control.target, kit["target"] as? String, name)
            XCTAssertEqual(control.by, kit["by"] as? String, name)
            XCTAssertEqual(control.at?.timeIntervalSince1970, kit["at"] as? Double, name)
            XCTAssertEqual(control.reason, kit["reason"] as? String, name)
            XCTAssertEqual(control.retryAfterS, (kit["retry_after_s"] as? NSNumber)?.uint32Value, name)
            XCTAssertEqual(control.recordName, kit["record_name"] as? String, name)
            // `expect` is Go's re-encoding; keys the Kit does not read yet (the keybox) are listed in `ignored_keys`.
            var expected = try XCTUnwrap(fixtureCase["expect"] as? [String: Any], name)
            for key in kit["ignored_keys"] as? [String] ?? [] {
                expected.removeValue(forKey: key)
            }
            try assertSameJSON(RelayCoder.makeEncoder().encode(control), expected, name)
        }
        let unknown = try XCTUnwrap(cases.first { $0["name"] as? String == "unknown_kind" })
        let decoded = try RelayCoder.makeDecoder().decode(ControlPayload.self, from: bytes(try XCTUnwrap(unknown["json"])))
        XCTAssertFalse(decoded.kind.isKnown)
        XCTAssertEqual(decoded.kind.rawValue, "future_control")
    }

    /// `epoch_ack` with and without the phone's next relay key offer (`next_kx`), byte-compatible with Go.
    func testEpochAckCasesCarryTheOptionalOffer() throws {
        let cases = try XCTUnwrap(load()["epoch_ack"])
        XCTAssertEqual(cases.compactMap { $0["name"] as? String }, ["epoch_ack_with_offer", "epoch_ack_without_offer"])
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let control = try RelayCoder.makeDecoder().decode(ControlPayload.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(control.kind, .epochAck, name)
            XCTAssertEqual(control.epoch, (kit["epoch"] as? NSNumber)?.uint32Value, name)
            XCTAssertEqual(control.nextKX, kit["next_kx"] as? String, name)
            try assertSameJSON(RelayCoder.makeEncoder().encode(control), try XCTUnwrap(fixtureCase["expect"]), name)
        }
    }

    /// A keybox with `relay_kx` and `previous_relay_kx`, and an old-shape keybox that decodes with both nil.
    func testKeyboxCasesCarryTheOptionalRelayKX() throws {
        let cases = try XCTUnwrap(load()["keybox"])
        XCTAssertEqual(cases.compactMap { $0["name"] as? String }, ["keybox_with_relay_kx", "keybox_old_shape"])
        func pair(_ value: Any?) -> KeyboxRelayKX? {
            guard let object = value as? [String: String], let hub = object["hub_pub"], let device = object["device_pub"]
            else { return nil }
            return KeyboxRelayKX(hubPub: hub, devicePub: device)
        }
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let keybox = try RelayCoder.makeDecoder().decode(Keybox.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            let keys = try XCTUnwrap(keybox.keys, name)
            XCTAssertEqual(keys.relayKX, pair(kit["relay_kx"]), name)
            XCTAssertEqual(keys.previousRelayKX, pair(kit["previous_relay_kx"]), name)
            try assertSameJSON(RelayCoder.makeEncoder().encode(keybox), try XCTUnwrap(fixtureCase["expect"]), name)
        }
    }

    private func linkCase(_ name: String) throws -> [String: Any] {
        let cases = try XCTUnwrap(load()["link_payload"])
        return try XCTUnwrap(cases.first { $0["name"] as? String == name }, name)
    }

    /// A `watchtower://link` URL carrying `object`, sorted keys as the link encoder writes them.
    private func linkURL(_ object: [String: Any]) throws -> URL {
        let json = try JSONSerialization.data(withJSONObject: object, options: [.sortedKeys, .withoutEscapingSlashes])
        return try XCTUnwrap(URL(string: "watchtower://link?d=" + WireBytes.base64URL(json)))
    }

    /// The relay identity a case's fixed seed derives: base64url `relay_auth` public key and relay device id.
    private func relayPair(seed: Any?) throws -> (pub: String, id: String) {
        let seedBytes = try XCTUnwrap(WireBytes.fromBase64URL(try XCTUnwrap(seed as? String)))
        let pub = try Curve25519.Signing.PrivateKey(rawRepresentation: seedBytes).publicKey.rawRepresentation
        return (WireBytes.base64URL(pub), RelayIDs.deviceID(publicKey: pub))
    }

    /// Owner approval 5: a v4 code decodes on this phone. `v4_desktop` offers both routes, `v4_headless` the relay
    /// only; both carry the relay identity their seed derives.
    func testV4LinksDecodeOnThisPhone() throws {
        for name in ["v4_desktop", "v4_desktop_relay_switch", "v4_headless"] {
            let fixtureCase = try linkCase(name)
            let url = try XCTUnwrap(URL(string: try XCTUnwrap(fixtureCase["url"] as? String)), name)
            let payload = try LinkPayload.parse(url).get()
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(payload.v, 4, name)
            XCTAssertEqual(payload.offersCloudKit, kit["offers_cloudkit"] as? Bool, name)
            XCTAssertEqual(payload.offersRelay, kit["offers_relay"] as? Bool, name)
            XCTAssertEqual(payload.container, kit["container"] as? String, name)
            XCTAssertEqual(payload.ownerUser, kit["owner_user"] as? String, name)
            XCTAssertEqual(payload.transport?.rawValue, kit["transport"] as? String, name)
            XCTAssertEqual(payload.transports, kit["transports"] as? [String], name)
            XCTAssertEqual(payload.relayDeviceID, kit["relay_device_id"] as? String, name)
            XCTAssertEqual(payload.relayAuthPub, kit["relay_auth_pub"] as? String, name)
            XCTAssertEqual(payload.dataShare, kit["data_share"] as? String, name)
            XCTAssertEqual(payload.relayShare, kit["relay_share"] as? String, name)
            // `relay_switch` (#2191, ask #1827): a current Mac sends it; a case without the key reads false.
            XCTAssertEqual(payload.switchesToRelay, kit["relay_switch"] as? Bool ?? false, name)
            let pair = try relayPair(seed: fixtureCase["relay_auth_seed"])
            XCTAssertEqual(payload.relayAuthPub, pair.pub, name)
            XCTAssertEqual(payload.relayDeviceID, pair.id, name)
            // The Kit writes the bytes Go wrote (Go re-encodes the fixture URL from `expect`).
            XCTAssertEqual(payload.url().absoluteString, fixtureCase["url"] as? String, name)
        }
        XCTAssertFalse(try LinkPayload.parse(try linkURL(try XCTUnwrap(linkCase("v4_headless")["expect"] as? [String: Any]))).get().offersCloudKit)
    }

    func testV5IsStillNewerAndV2Older() throws {
        let newer = try linkCase("v5_newer")
        XCTAssertEqual(newer["kit"] as? String, "newer_version")
        XCTAssertEqual(LinkPayload.parse(try XCTUnwrap(URL(string: try XCTUnwrap(newer["url"] as? String)))), .failure(.newerVersion))
        var object = try XCTUnwrap(linkCase("v4_desktop")["expect"] as? [String: Any])
        object["v"] = 5
        XCTAssertEqual(LinkPayload.parse(try linkURL(object)), .failure(.newerVersion))
        object["v"] = 2
        XCTAssertEqual(LinkPayload.parse(try linkURL(object)), .failure(.olderVersion))
    }

    /// R6: the phone vouches for `relay_auth_pub` and opens a slot for `relay_device_id`, so a pair that does not
    /// match, a malformed key or half a pair is refused.
    func testAMismatchedRelayIdentityIsRefused() throws {
        let base = try XCTUnwrap(linkCase("v4_desktop")["expect"] as? [String: Any])
        let other = try relayPair(seed: WireBytes.base64URL(Data(repeating: 0x07, count: 32)))
        var variants: [[String: Any]] = []
        var object = base
        object["relay_device_id"] = other.id
        variants.append(object)
        object = base
        object["relay_auth_pub"] = other.pub
        variants.append(object)
        object = base
        object["relay_auth_pub"] = WireBytes.base64URL(Data(count: 32))
        variants.append(object)
        object = base
        object["relay_auth_pub"] = WireBytes.base64URL(Data(repeating: 1, count: 31))
        variants.append(object)
        object = base
        object.removeValue(forKey: "relay_auth_pub")
        variants.append(object)
        object = base
        object.removeValue(forKey: "relay_device_id")
        variants.append(object)
        for (index, variant) in variants.enumerated() {
            XCTAssertEqual(LinkPayload.parse(try linkURL(variant)), .failure(.badRelayIdentity), "variant \(index)")
        }
        // Without either key a v4 code is a plain iCloud code.
        object = base
        object.removeValue(forKey: "relay_auth_pub")
        object.removeValue(forKey: "relay_device_id")
        let plain = try LinkPayload.parse(try linkURL(object)).get()
        XCTAssertTrue(plain.offersCloudKit)
        XCTAssertFalse(plain.offersRelay)
    }

    /// The hello's `relay_device_id` (wire key), read and written as the Go `wire.DeviceHello` does.
    func testHelloCasesRoundTrip() throws {
        let cases = try XCTUnwrap(load()["device_hello"])
        XCTAssertEqual(cases.map { $0["name"] as? String }, [
            "with_relay_id", "with_proven_relay_id", "proof_of_another_id", "without_relay_id", "bad_relay_id"
        ])
        var marked = 0
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let hello = try RelayCoder.makeDecoder().decode(DeviceHello.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(hello.relayDeviceID, kit["relay_device_id"] as? String, name)
            // #2387: the hub's verdict on a slot hello of these bytes (`link.slotRelayIDProof`), the Kit's too.
            if let mark = fixtureCase["slot_relay_link"] as? Bool {
                let hubID = try XCTUnwrap(UUID(uuidString: try XCTUnwrap(fixtureCase["hub_id"] as? String)), name)
                XCTAssertEqual(RelayIDProof.verify(hello, hubID: hubID), mark, name)
                XCTAssertFalse(RelayIDProof.verify(hello, hubID: UUID()), name)
                marked += mark ? 1 : 0
            }
            let encoded = try XCTUnwrap(String(bytes: try RelayCoder.makeEncoder().encode(hello), encoding: .utf8), name)
            XCTAssertFalse(encoded.contains("relayDeviceId"), name)
            if let relayCoder = fixtureCase["relay_coder"] as? String {
                XCTAssertEqual(encoded, relayCoder, name)
            } else {
                XCTAssertFalse(encoded.contains("relay_device_id"), name)
            }
        }
        XCTAssertEqual(marked, 1)
        let withID = try XCTUnwrap(cases.first)
        let decoded = try RelayCoder.makeDecoder().decode(DeviceHello.self, from: bytes(try XCTUnwrap(withID["json"])))
        XCTAssertEqual(decoded.relayDeviceID, try relayPair(seed: withID["relay_auth_seed"]).id)
        XCTAssertTrue(RelayIDs.isValid(try XCTUnwrap(decoded.relayDeviceID)))
    }

    /// #2387: the slot hello this phone writes (`DeviceHello(device:…relayIDProof:)`) is the fixture's proven case,
    /// byte for byte, from the same proof; one signed now by a fresh key passes the hub's check for its hub only.
    func testASlotHelloCarriesItsRelayIDProof() throws {
        let proven = try XCTUnwrap(load()["device_hello"]?.first { $0["name"] as? String == "with_proven_relay_id" })
        let older = try XCTUnwrap(load()["device_hello"]?.first { $0["name"] as? String == "with_relay_id" })
        let hubID = try XCTUnwrap(UUID(uuidString: try XCTUnwrap(proven["hub_id"] as? String)))
        let fixture = try RelayCoder.makeDecoder().decode(DeviceHello.self, from: bytes(try XCTUnwrap(proven["json"])))
        let plain = try RelayCoder.makeDecoder().decode(DeviceHello.self, from: bytes(try XCTUnwrap(older["json"])))
        XCTAssertNil(plain.device.relayIDSig, "an older phone's hello names its id without a proof")

        let rebuilt = DeviceHello(
            device: plain.device, signingKey: plain.signingKey, agreementKey: plain.agreementKey,
            relayIDProof: (
                try XCTUnwrap(fixture.device.relayDeviceID), try XCTUnwrap(fixture.device.relayAuthPub),
                try XCTUnwrap(fixture.device.relayIDSig)
            )
        )
        XCTAssertEqual(rebuilt, fixture)
        let encoded = try XCTUnwrap(String(bytes: try RelayCoder.makeEncoder().encode(rebuilt), encoding: .utf8))
        XCTAssertEqual(encoded, proven["relay_coder"] as? String)

        let key = Curve25519.Signing.PrivateKey()
        let deviceID = try XCTUnwrap(UUID(uuidString: plain.device.deviceID))
        let proof = try RelayIDProof.sign(authPub: key.publicKey.rawRepresentation, hubID: hubID, deviceID: deviceID) {
            try key.signature(for: $0)
        }
        let hello = DeviceHello(device: plain.device, signingKey: plain.signingKey, agreementKey: plain.agreementKey, relayIDProof: proof)
        let read = try RelayCoder.makeDecoder().decode(DeviceHello.self, from: try RelayCoder.makeEncoder().encode(hello))
        XCTAssertEqual(read.relayDeviceID, RelayIDs.deviceID(publicKey: key.publicKey.rawRepresentation))
        XCTAssertTrue(RelayIDProof.verify(read, hubID: hubID))
        XCTAssertFalse(RelayIDProof.verify(read, hubID: UUID()), "bound to the hub")
        XCTAssertFalse(RelayIDProof.verify(plain, hubID: hubID))
    }

    /// The "When work stops" switch in a device record (Open decision 1, option A): written only when true, an absent
    /// or false value reads as on. `TestDevicePayloadCases` reads the same bytes through `wire.DevicePayload`.
    func testDevicePayloadWorkAlertsOff() throws {
        let fixtureCase = try XCTUnwrap(load()["device_payload"]?.first { $0["name"] as? String == "work_alerts_off" })
        let payload = try RelayCoder.makeDecoder().decode(DevicePayload.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
        XCTAssertTrue(payload.workAlertsOff)
        let encoded = try XCTUnwrap(String(bytes: try RelayCoder.makeEncoder().encode(payload), encoding: .utf8))
        XCTAssertEqual(encoded, fixtureCase["relay_coder"] as? String)

        let on = DevicePayload(
            deviceID: payload.deviceID, name: payload.name, model: payload.model, appVersion: payload.appVersion,
            scope: payload.scope, userRecordName: payload.userRecordName, typingRequested: payload.typingRequested,
            startSessions: payload.startSessions, updatedAt: payload.updatedAt, workAlertsOff: false
        )
        XCTAssertFalse(on.workAlertsOff)
        let onBytes = try XCTUnwrap(String(bytes: try RelayCoder.makeEncoder().encode(on), encoding: .utf8))
        XCTAssertFalse(onBytes.contains("work_alerts_off"), "written only when true")
    }

    /// A device record's relay identity (`relay_device_id`, `relay_auth_pub`, `relay_id_sig`), read and written as
    /// the Go `wire.DevicePayload` does; an invalid id reads as none. `RelayIDProof.verify` gives each case's `proof`,
    /// the verdict of the Go hub's `link.VerifyRelayIDProof`.
    func testDevicePayloadRelayIDCases() throws {
        let cases = try XCTUnwrap(load()["device_payload"])
        XCTAssertEqual(cases.map { $0["name"] as? String }, [
            "with_proven_relay_id", "without_relay_id", "invalid_relay_id_reads_as_none", "wrong_key", "bad_signature",
            "other_hub", "work_alerts_off"
        ])
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let payload = try RelayCoder.makeDecoder().decode(DevicePayload.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(payload.relayDeviceID, kit["relay_device_id"] as? String, name)
            let hubID = try XCTUnwrap(UUID(uuidString: try XCTUnwrap(fixtureCase["hub_id"] as? String)), name)
            let deviceID = try XCTUnwrap(UUID(uuidString: payload.deviceID), name)
            XCTAssertEqual(RelayIDProof.verify(payload, hubID: hubID, deviceID: deviceID), fixtureCase["proof"] as? Bool, name)
            let encoded = try XCTUnwrap(String(bytes: try RelayCoder.makeEncoder().encode(payload), encoding: .utf8), name)
            if name == "invalid_relay_id_reads_as_none" {
                XCTAssertFalse(encoded.contains("relay_device_id"), name)
            } else {
                XCTAssertEqual(encoded, fixtureCase["relay_coder"] as? String, name)
            }
        }
        let proven = try XCTUnwrap(cases.first)
        let payload = try RelayCoder.makeDecoder().decode(DevicePayload.self, from: bytes(try XCTUnwrap(proven["json"])))
        let pair = try relayPair(seed: proven["relay_auth_seed"])
        XCTAssertEqual(payload.relayAuthPub, pair.pub)
        XCTAssertEqual(payload.relayDeviceID, pair.id)
    }

    /// The grant's relay fields; an absent `transports` reads as an iCloud-only hub.
    func testDeviceGrantRelayFieldsDecode() throws {
        let cases = try XCTUnwrap(load()["device_grant"])
        var withRelay = 0
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let grant = try RelayCoder.makeDecoder().decode(DeviceGrant.self, from: bytes(try XCTUnwrap(fixtureCase["json"])))
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            let hubTransports = kit["hub_transports"] as? [String] ?? ["cloudkit"]
            XCTAssertEqual(Set(grant.hubTransports.map(\.rawValue)), Set(hubTransports), name)
            XCTAssertEqual(grant.transports, kit["transports"] as? [String], name)
            XCTAssertEqual(grant.relayDeviceID, kit["relay_device_id"] as? String, name)
            XCTAssertEqual(grant.relayAuthPub, kit["relay_auth_pub"] as? String, name)
            if let seed = fixtureCase["relay_auth_seed"] {
                let pair = try relayPair(seed: seed)
                XCTAssertEqual(grant.relayAuthPub, pair.pub, name)
                XCTAssertEqual(grant.relayDeviceID, pair.id, name)
                withRelay += 1
            }
        }
        XCTAssertEqual(withRelay, 2) // desktop_awaiting, headless_linked
    }

    private struct Stamps: Codable {
        let whole: Date
        let at: Date
        let before: Date
    }

    /// The exact bytes the Kit's encoders write (RelayCoder escapes "/", the link encoder does not); the Go
    /// `wire.Marshal` / `wire.MarshalUnescapedSlashes` are pinned to the same strings.
    func testEncoderBytesMatchFixture() throws {
        let cases = try XCTUnwrap(load()["encoding"])
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let value = try XCTUnwrap(fixtureCase["value"])
            let relay: Data
            var link: Data?
            switch fixtureCase["kind"] as? String {
            case "strings":
                let strings = try XCTUnwrap(value as? [String: String], name)
                relay = try RelayCoder.makeEncoder().encode(strings)
                link = try LinkPayload.makeEncoder().encode(strings)
            case "dates":
                let stamps = try RelayCoder.makeDecoder().decode(Stamps.self, from: bytes(value))
                relay = try RelayCoder.makeEncoder().encode(stamps)
            default:
                return XCTFail("unknown kind in \(name)")
            }
            XCTAssertEqual(String(bytes: relay, encoding: .utf8), fixtureCase["relay_coder"] as? String, name)
            if let link {
                XCTAssertEqual(String(bytes: link, encoding: .utf8), fixtureCase["link_encoder"] as? String, name)
            }
        }
    }

    /// The phone's reading of `transport_switched.keybox` (phone contract
    /// point 3): a string of unpadded base64url (RFC 4648 §5 alphabet
    /// `A–Z a–z 0–9 - _`, no `=`) is the sealed keybox envelope; any other
    /// value, or a string outside that alphabet, reads as no keybox.
    private func switchKeybox(_ value: Any?) -> Data? {
        guard let text = value as? String, !text.isEmpty else { return nil }
        let alphabet = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_")
        guard text.unicodeScalars.allSatisfy(alphabet.contains) else { return nil }
        var base64 = text.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        base64 += String(repeating: "=", count: (4 - base64.count % 4) % 4)
        return Data(base64Encoded: base64)
    }

    func testTransportSwitchedCarriesTheKeyboxAsUnpaddedBase64URL() throws {
        let cases = try XCTUnwrap(load()["transport_switched"])
        XCTAssertEqual(cases.count, 4)
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let json = try XCTUnwrap(fixtureCase["json"] as? [String: Any], name)
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(json["kind"] as? String, "transport_switched", name)
            XCTAssertEqual(json["target"] as? String, kit["target"] as? String, name)
            XCTAssertEqual((json["epoch"] as? NSNumber)?.uint32Value, (kit["epoch"] as? NSNumber)?.uint32Value, name)
            let keybox = switchKeybox(json["keybox"])
            if let want = kit["keybox"] as? String {
                XCTAssertEqual(json["keybox"] as? String, want, name)
                XCTAssertNotNil(keybox, name)
                XCTAssertFalse(want.contains("="), "unpadded: \(name)")
            } else {
                XCTAssertNil(keybox, "an object or absent keybox reads as none: \(name)")
            }
            if name == "transport_marker" {
                XCTAssertNil(json["device_id"], name)
                XCTAssertNil(json["keybox"], name)
            }
        }
        XCTAssertNil(switchKeybox("AQID=="), "padding is not the contract")
        XCTAssertNil(switchKeybox("AQ+/"), "the standard alphabet is not the contract")
    }

    func testTransportSwitchRejectedReasonsArePinned() throws {
        let cases = try XCTUnwrap(load()["transport_switch_rejected"])
        var reasons: [String] = []
        for fixtureCase in cases {
            let name = try XCTUnwrap(fixtureCase["name"] as? String)
            let json = try XCTUnwrap(fixtureCase["json"] as? [String: Any], name)
            let kit = try XCTUnwrap(fixtureCase["kit"] as? [String: Any], name)
            XCTAssertEqual(json["kind"] as? String, "transport_switch_rejected", name)
            XCTAssertEqual(json["reason"] as? String, kit["reason"] as? String, name)
            XCTAssertEqual((json["retry_after_s"] as? NSNumber)?.intValue, (kit["retry_after_s"] as? NSNumber)?.intValue, name)
            reasons.append(try XCTUnwrap(kit["reason"] as? String, name))
        }
        XCTAssertEqual(Set(reasons), ["too_soon", "not_paying", "unavailable", "not supported yet"])
    }
}

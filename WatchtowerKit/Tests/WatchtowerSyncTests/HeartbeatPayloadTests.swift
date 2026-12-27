import XCTest
@testable import WatchtowerSync

/// The heartbeat's capabilities as the phone decodes them.
final class HeartbeatPayloadTests: XCTestCase {
    private func decode(_ capabilities: String) throws -> HeartbeatPayload {
        let json = """
            {"accounts":[],"app_version":"1.0.0",\(capabilities)"enabled_at":1730000000,"flavor":"default",
            "hub_id":"AAAAAAAA-0000-4000-8000-000000000001","mac_name":"Test Hub","owner_user":"","relay_backlog":0,
            "sharing":"none","updated_at":1730000100}
            """
        return try RelayCoder.makeDecoder().decode(HeartbeatPayload.self, from: Data(json.utf8))
    }

    /// The phone Inbox capability: "on", "policy_off" with its reason, and nil for an older hub that sends no key.
    func testInboxCapabilityDecodes() throws {
        let on = try decode(#""capabilities":{"inbox":"on"},"#)
        XCTAssertEqual(on.capabilities?.inbox, "on")
        XCTAssertNil(on.capabilities?.inboxReason)
        let off = try decode(#""capabilities":{"inbox":"policy_off","inbox_reason":"policy"},"#)
        XCTAssertEqual(off.capabilities?.inbox, "policy_off")
        XCTAssertEqual(off.capabilities?.inboxReason, "policy")
        let older = try decode(#""capabilities":{"recordings":"on"},"#)
        XCTAssertNil(older.capabilities?.inbox)
        XCTAssertNil(try decode("").capabilities?.inbox)
    }

    private func decode(backgroundAI: String?) throws -> HeartbeatPayload {
        var json: [String: Any] = [
            "accounts": [], "app_version": "1.0.0", "enabled_at": 1_730_000_000, "flavor": "default",
            "hub_id": "hub", "mac_name": "Mac", "owner_user": "", "relay_backlog": 0, "sharing": "none",
            "updated_at": 1_730_000_100
        ]
        if let backgroundAI { json["background_ai"] = backgroundAI }
        let data = try JSONSerialization.data(withJSONObject: json)
        return try RelayCoder.makeDecoder().decode(HeartbeatPayload.self, from: data)
    }

    /// AOH Task 31: a damaged or partial `aoh_link` (an unknown role, a missing id) reads as no link — the hub shows
    /// alone — never as a failed heartbeat.
    func testAOHLinkDamagedReadsAsNone() throws {
        let good = try decode(#""aoh_link":{"workspace_link_id":"l","role":"primary","host_id":"a","peer_host_id":"b"},"#)
        XCTAssertEqual(good.aohLink, HeartbeatAOHLink(workspaceLinkID: "l", role: .primary, hostID: "a", peerHostID: "b"))
        XCTAssertNil(try decode(#""aoh_link":{"workspace_link_id":"l","role":"boss","host_id":"a","peer_host_id":"b"},"#).aohLink)
        XCTAssertNil(try decode(#""aoh_link":{"workspace_link_id":"l","role":"aoh"},"#).aohLink)
        XCTAssertNil(try decode(#""aoh_link":7,"#).aohLink)
        XCTAssertNil(try decode("").aohLink)
    }

    func testBackgroundAIKeyIsOptional() throws {
        XCTAssertNil(try decode(backgroundAI: nil).backgroundAI)
        XCTAssertNil(try decode(backgroundAI: "later").backgroundAI)
        XCTAssertEqual(try decode(backgroundAI: "organization").backgroundAI, .organization)
        XCTAssertEqual(try decode(backgroundAI: "allowed").backgroundAI, .allowed)
        XCTAssertEqual(try decode(backgroundAI: "paused").backgroundAI, .paused)
    }

    /// The chat's Retry and Dismiss (mobile Inbox spec §12.9): "retry_dismiss" from a hub that takes them, nil from an
    /// older hub.
    func testChatActionsCapabilityDecodes() throws {
        let newer = try decode(#""capabilities":{"chat":"on","chat_actions":"retry_dismiss"},"#)
        XCTAssertEqual(newer.capabilities?.chatActions, "retry_dismiss")
        XCTAssertTrue(newer.capabilities?.chatRetryAndDismiss == true)
        let older = try decode(#""capabilities":{"chat":"on"},"#)
        XCTAssertNil(older.capabilities?.chatActions)
        XCTAssertFalse(older.capabilities?.chatRetryAndDismiss == true)
    }

    /// #3277: "press_ids":"on" from a hub that dedupes Inbox presses by press_id; nil from an older hub.
    func testPressIDsCapability() throws {
        let newer = try decode(#""capabilities":{"inbox":"on","press_ids":"on"},"#)
        XCTAssertEqual(newer.capabilities?.pressIDs, "on")
        XCTAssertTrue(newer.capabilities?.pressIDsOn == true)
        let older = try decode(#""capabilities":{"inbox":"on"},"#)
        XCTAssertNil(older.capabilities?.pressIDs)
        XCTAssertFalse(older.capabilities?.pressIDsOn == true)
    }

    /// #3675: "watchman_start":"on" from a hub that serves the kind; nil from an older hub, which would answer it as
    /// unknown.
    func testWatchmanStartCapability() throws {
        let newer = try decode(#""capabilities":{"watchman_start":"on"},"#)
        XCTAssertEqual(newer.capabilities?.watchmanStart, "on")
        XCTAssertTrue(newer.capabilities?.watchmanStartOn == true)
        let off = try decode(#""capabilities":{"watchman_start":"later"},"#)
        XCTAssertFalse(off.capabilities?.watchmanStartOn == true)
        let older = try decode(#""capabilities":{"inbox":"on"},"#)
        XCTAssertNil(older.capabilities?.watchmanStart)
        XCTAssertFalse(older.capabilities?.watchmanStartOn == true)
    }

    /// "mac_load":"on" while the owner's switch is; nil while it is off, off a Mac and from an older hub.
    func testMacLoadCapability() throws {
        let measuring = try decode(#""capabilities":{"mac_load":"on"},"#)
        XCTAssertEqual(measuring.capabilities?.macLoad, "on")
        XCTAssertTrue(measuring.capabilities?.macLoadOn == true)
        let other = try decode(#""capabilities":{"mac_load":"later"},"#)
        XCTAssertFalse(other.capabilities?.macLoadOn == true)
        let older = try decode(#""capabilities":{"inbox":"on"},"#)
        XCTAssertNil(older.capabilities?.macLoad)
        XCTAssertFalse(older.capabilities?.macLoadOn == true)
    }

    /// #3549: "first_load":"on" from a hub that sends the first-load hint; nil from an older hub.
    func testFirstLoadCapability() throws {
        let newer = try decode(#""capabilities":{"first_load":"on"},"#)
        XCTAssertEqual(newer.capabilities?.firstLoad, "on")
        XCTAssertTrue(newer.capabilities?.firstLoadOn == true)
        let older = try decode(#""capabilities":{"inbox":"on"},"#)
        XCTAssertNil(older.capabilities?.firstLoad)
        XCTAssertFalse(older.capabilities?.firstLoadOn == true)
    }
}

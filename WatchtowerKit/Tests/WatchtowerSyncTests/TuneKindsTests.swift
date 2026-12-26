import XCTest
@testable import WatchtowerSync

/// The Inbox Tune chat over the relay (inbox redesign spec, "Phone Tune over the hub"): its action kinds, the
/// `tune_feed` record and the heartbeat's `inbox_tune` capability, as the Go hub's `tuneKinds`, `KindTuneFeed` and
/// `HeartbeatCapabilities.InboxTune`.
final class TuneKindsTests: XCTestCase {
    func testKindsAndSliceRoundTrip() throws {
        let kinds: [ActionKind] = [.tuneStart, .tuneTurn, .tuneCancel, .tuneFeedRequest, .tuneBranchSelect]
        XCTAssertEqual(
            kinds.map(\.rawValue),
            ["tune_start", "tune_turn", "tune_cancel", "tune_feed_request", "tune_branch_select"]
        )
        for kind in kinds {
            let data = try JSONEncoder().encode(kind)
            XCTAssertEqual(try JSONDecoder().decode(ActionKind.self, from: data), kind)
            // A tune_turn also nudges the Watchman's feed and setup records (the hub's nudge table); the console's
            // orchestrator_chat is gone (#3058).
            let expected = kind == .tuneTurn
                ? ["tune_feed", "orchestrator_feed", "orchestrator_setup"] : ["tune_feed"]
            XCTAssertEqual(ActionEffectKinds.kinds(for: kind.rawValue), expected, kind.rawValue)
        }
        XCTAssertEqual(SliceKind.tuneFeed.rawValue, "tune_feed")
        XCTAssertEqual(SliceKind.tuneFeed.recordName(id: "12"), "tune_feed-12")
        XCTAssertEqual(try JSONDecoder().decode(SliceKind.self, from: Data(#""tune_feed""#.utf8)), .tuneFeed)
    }

    func testHeartbeatDecodesInboxTune() throws {
        func decode(_ capabilities: String) throws -> HeartbeatPayload {
            let json = """
                {"accounts":[],"app_version":"1.0.0",\(capabilities)"enabled_at":1730000000,"flavor":"default",
                "hub_id":"AAAAAAAA-0000-4000-8000-000000000001","mac_name":"Test Hub","owner_user":"","relay_backlog":0,
                "sharing":"none","updated_at":1730000100}
                """
            return try RelayCoder.makeDecoder().decode(HeartbeatPayload.self, from: Data(json.utf8))
        }
        let on = try decode(#""capabilities":{"chat":"on","inbox_tune":"on"},"#)
        XCTAssertEqual(on.capabilities?.inboxTune, "on")
        XCTAssertTrue(on.capabilities?.inboxTuneOn == true)
        let older = try decode(#""capabilities":{"chat":"on"},"#)
        XCTAssertNil(older.capabilities?.inboxTune)
        XCTAssertFalse(older.capabilities?.inboxTuneOn == true)
    }
}

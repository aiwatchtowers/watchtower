import XCTest
@testable import WatchtowerSync

/// The phone side of `Tests/Fixtures/link/hub_keybox_all_allowed.json` (#2574): the bytes the Go hub's link center
/// writes for a linked phone with every grant on (`internal/hub/link` TestKeyboxFixtureIsTheHubsBytes pins them).
/// A hub field added, renamed or retyped changes the file there, and this test reads the new shape.
final class HubKeyboxFixtureTests: XCTestCase {
    private static let fixtureURL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // WatchtowerSyncTests
        .deletingLastPathComponent() // Tests
        .appendingPathComponent("Fixtures/link/hub_keybox_all_allowed.json")

    func testTheHubsKeyboxDecodesWithEveryGrantOn() throws {
        let keybox = try RelayCoder.makeDecoder().decode(Keybox.self, from: Data(contentsOf: Self.fixtureURL))
        let grant = keybox.grant
        XCTAssertTrue(grant.linked)
        XCTAssertTrue(grant.typingAllowed)
        XCTAssertTrue(grant.mayStartSessions)
        XCTAssertTrue(grant.permissionsAllowed)
        XCTAssertTrue(grant.chatAllowed)
        XCTAssertTrue(grant.runsOrderedActions)
        XCTAssertEqual(grant.hubTransports, [.relay])
        XCTAssertNotNil(grant.linkedAt)
        XCTAssertNotNil(keybox.keys)
        // The grant the replica hands the readers (re-encoded by the opener) decodes the same.
        let reencoded = try RelayCoder.makeEncoder().encode(grant)
        XCTAssertEqual(try RelayCoder.makeDecoder().decode(DeviceGrant.self, from: reencoded), grant)
    }
}

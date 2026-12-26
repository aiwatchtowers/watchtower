import XCTest
@testable import WatchtowerCore

/// `CoachProposal.destinationName` mirrors the Go harness modules' Coach
/// facets. Go writes the mapping to `internal/coach/testdata/coach_destinations.json`
/// (`TestCoachDestinationsFixture`, `-update`); this reads it, so a module
/// that adds, renames or drops a destination fails here until `legacyNames`
/// follows.
final class CoachDestinationParityTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Pair: Decodable {
            let destination: String
            let harness: String
            let name: String
        }
        let harness: [Pair]
        let neutral: [String]
    }

    private static let goFixture = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Core
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .deletingLastPathComponent() // repository root
        .appendingPathComponent("internal/coach/testdata/coach_destinations.json")

    private func fixture() throws -> Fixture {
        try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: Self.goFixture))
    }

    func testEveryGoPairReadsAsItsName() throws {
        let fixture = try fixture()
        XCTAssertFalse(fixture.harness.isEmpty, "the Go fixture lists no harness destinations")
        for pair in fixture.harness {
            XCTAssertEqual(
                CoachProposal.destinationName(pair.destination, harness: pair.harness), pair.name,
                "\(pair.destination) + \(pair.harness)")
        }
        for dest in fixture.neutral {
            XCTAssertEqual(CoachProposal.destinationName(dest, harness: nil), dest)
        }
    }

    /// The other direction: Swift names no pair Go does not have. A name the
    /// fallback already gives (`<destination>:<harness>`) needs no row, and has none.
    func testLegacyNamesIsExactlyGosMapping() throws {
        let legacy = try fixture().harness.filter { $0.name != "\($0.destination):\($0.harness)" }
        let go = Dictionary(uniqueKeysWithValues: legacy.map { ("\($0.destination)/\($0.harness)", $0.name) })
        XCTAssertEqual(CoachProposal.legacyNames, go)
    }

    func testUnknownPairReadsAsDestinationColonHarness() {
        XCTAssertEqual(CoachProposal.destinationName("instructions_user", harness: "gemini"), "instructions_user:gemini")
    }
}

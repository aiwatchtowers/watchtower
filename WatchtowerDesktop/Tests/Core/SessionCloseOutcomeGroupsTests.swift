import XCTest
import WatchtowerCore

/// The Go hub's session close groups an item's reason the way the Desktop's
/// `SessionAutoCleanupOutcome` does (phone session close spec §8, PROJ-18):
/// both read `internal/sessioncleanup/testdata/outcome_groups.json`.
final class SessionCloseOutcomeGroupsTests: XCTestCase {
    private static func repositoryRoot(from file: String = #filePath) throws -> URL {
        var url = URL(fileURLWithPath: file).deletingLastPathComponent()
        while !FileManager.default.fileExists(atPath: url.appendingPathComponent("go.mod").path) {
            let parent = url.deletingLastPathComponent()
            guard parent != url else { throw XCTSkip("no repository root above \(file)") }
            url = parent
        }
        return url
    }

    private static func swiftGroup(_ name: String) -> CleanupItemGroup? {
        switch name {
        case "kept_on_purpose": .keptOnPurpose
        case "not_ours": .notOurs
        case "could_not": .couldNot
        default: nil
        }
    }

    func testOutcomeGroupsFixtureMatchesSwift() throws {
        let url = try Self.repositoryRoot().appendingPathComponent("internal/sessioncleanup/testdata/outcome_groups.json")
        let groups = try XCTUnwrap(
            JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: String], "outcome_groups.json is not a string map"
        )
        XCTAssertFalse(groups.isEmpty)
        for (code, name) in groups.sorted(by: { $0.key < $1.key }) {
            guard let known = SessionCleanupReason.Code(rawValue: code) else {
                XCTFail("the fixture's reason \(code) is not a Swift reason code")
                continue
            }
            XCTAssertEqual(
                SessionAutoCleanupOutcome.group(reason: .known(known)), Self.swiftGroup(name), "reason \(code): Go says \(name)"
            )
        }
        let missing = Set(SessionCleanupReason.Code.allCases.map(\.rawValue)).subtracting(groups.keys)
        XCTAssertTrue(missing.isEmpty, "Swift reason codes the fixture does not group: \(missing.sorted())")
    }
}

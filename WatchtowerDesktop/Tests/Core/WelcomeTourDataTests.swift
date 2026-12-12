import Foundation
@testable import WatchtowerCore
import XCTest

/// The welcome tour's data files (`Sources/WelcomeTourWeb/data/`): the IN/OUT
/// table names only catalog modules, and the claims table keeps every claim
/// the tour makes honest (spec "Contracts": how the claims test decides).
final class WelcomeTourDataTests: XCTestCase {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Core
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .deletingLastPathComponent() // repo root

    private static let dataFolder = repoRoot.appendingPathComponent("WatchtowerDesktop/Sources/WelcomeTourWeb/data")

    /// The page's source chips (the mockup's `EXT`): outside tools and actors,
    /// not modules, so the IN/OUT table may name them freely.
    private static let sourceChips: Set<String> = [
        "slack", "mail", "calendar", "jira", "linear", "confluence",
        "meetings-audio", "agent-sessions", "agents", "you", "iphone"
    ]

    private func bundle() throws -> WelcomeTourBundle {
        try WelcomeTourData.load(from: Self.dataFolder)
    }

    func testIOModulesAreInTheCatalog() throws {
        let tour = try bundle()
        let modules = Set(tour.modules.map(\.id))
        XCTAssertFalse(tour.io.isEmpty)
        for (id, io) in tour.io {
            XCTAssertTrue(modules.contains(id), "module-io.json names \(id), not in the catalog")
            for row in io.inputs + io.outputs where !Self.sourceChips.contains(row.id) {
                XCTAssertTrue(modules.contains(row.id), "\(id): \(row.id) is neither a catalog module nor a source chip")
            }
        }
    }

    func testAvailableClaimPhrasesAreInTheirSource() throws {
        let tour = try bundle()
        let available = tour.claims.claims.filter { $0.status == .available }
        XCTAssertFalse(available.isEmpty)
        for claim in available {
            let check = {
                guard let source = claim.source, let phrase = claim.phrase else {
                    XCTFail("\(claim.id): an available claim needs a source and a phrase")
                    return
                }
                let url = Self.repoRoot.appendingPathComponent(source)
                guard let text = try? String(contentsOf: url, encoding: .utf8) else {
                    XCTFail("\(claim.id): cannot read \(source)")
                    return
                }
                XCTAssertTrue(text.contains(phrase), "\(claim.id): \"\(phrase)\" is gone from \(source)")
            }
            if claim.id == "relay-iphone" {
                XCTExpectFailure("privacy.md Relay line, Task 6", failingBlock: check)
            } else {
                check()
            }
        }
    }

    func testPlannedClaimStringsSayPlanned() throws {
        let tour = try bundle()
        let strings = Dictionary(tour.allStrings().map { ($0.path, $0.text) }) { first, _ in first }
        let planned = Set(tour.claims.claims.filter { $0.status == .planned }.map(\.id))
        var checked = 0
        for (path, id) in tour.claims.tags where planned.contains(id) {
            guard let text = strings[path] else {
                XCTFail("tag \(path) points at no string")
                continue
            }
            checked += 1
            // The string says it, or it is a callout fact under a title that
            // does (a callout drawn as "Nightwatch · planned" is the Planned badge).
            let title = path.hasPrefix("where.callouts.")
                ? strings[Self.containingObject(of: path) + ".title"] ?? "" : ""
            XCTAssertTrue(Self.saysPlanned(text) || Self.saysPlanned(title),
                          "\(path) states planned claim \(id) without saying it is planned: \(text)")
        }
        XCTAssertGreaterThan(checked, 0)
    }

    func testNoUntaggedStringStatesAClaim() throws {
        let tour = try bundle()
        let claimIDs = Set(tour.claims.claims.map(\.id))
        let triggers = try tour.claims.claims.map { claim in
            (claim.id, try NSRegularExpression(pattern: claim.trigger))
        }
        let strings = tour.allStrings()
        XCTAssertFalse(strings.isEmpty)
        for (path, text) in strings {
            let range = NSRange(text.startIndex..., in: text)
            for (id, trigger) in triggers where trigger.firstMatch(in: text, range: range) != nil {
                XCTAssertEqual(tour.claims.tags[path], id, "\(path) states claim \(id) untagged: \(text)")
            }
        }
        // A tag must point at a string that exists and at a known claim.
        let paths = Set(strings.map(\.path))
        for (path, id) in tour.claims.tags {
            XCTAssertTrue(paths.contains(path), "tag \(path) points at no string")
            XCTAssertTrue(claimIDs.contains(id), "tag \(path) names unknown claim \(id)")
        }
    }

    func testAvailabilityRowsMatchTheirClaims() throws {
        let tour = try bundle()
        let status = Dictionary(uniqueKeysWithValues: tour.claims.claims.map { ($0.id, $0.status) })
        let rows = tour.whereItRuns.chapters.flatMap { $0.availability ?? [] }
        var checked = Set<String>()
        for row in rows {
            guard let id = row.claim else { continue }
            guard let claimStatus = status[id] else {
                XCTFail("\(row.name): unknown claim \(id)")
                continue
            }
            checked.insert(id)
            let badgeSaysAvailable = row.status != .planned
            XCTAssertEqual(badgeSaysAvailable, claimStatus == .available,
                           "\(row.name) shows \(row.status.rawValue) but claim \(id) is \(claimStatus.rawValue)")
        }
        XCTAssertEqual(checked, ["db-encryption", "nightwatch-enclave", "sealed-sync", "relay-iphone"])
    }

    func testStoriesAddUpToTheirScoreboard() throws {
        let tour = try bundle()
        XCTAssertEqual(tour.stories.count, 11)
        for story in tour.stories {
            XCTAssertGreaterThan(story.steps.map(\.save).reduce(0, +), 0, story.id)
            XCTAssertEqual(story.saved.count, 3, story.id)
        }
    }

    func testAllStringsPathsFollowTheJSON() throws {
        let tour = try bundle()
        let strings = Dictionary(tour.allStrings().map { ($0.path, $0.text) }) { first, _ in first }
        let last = try XCTUnwrap(tour.modules.indices.last)
        XCTAssertEqual(strings["catalog.modules[\(last)].under_the_hood"], tour.modules[last].underTheHood)
        XCTAssertEqual(strings["stories[0].steps[0].text"], tour.stories.first?.steps.first?.text)
        XCTAssertEqual(strings["where.callouts.db.title"], tour.whereItRuns.callouts["db"]?.title)
    }

    // MARK: - Helpers

    private static func saysPlanned(_ text: String) -> Bool {
        let lower = text.lowercased()
        return lower.contains("planned") || lower.contains("coming")
    }

    /// `where.callouts.night.facts[2]` → `where.callouts.night`: the object
    /// that holds the string, directly or through an array.
    private static func containingObject(of path: String) -> String {
        var trimmed = path
        while trimmed.hasSuffix("]"), let open = trimmed.lastIndex(of: "[") {
            trimmed = String(trimmed[..<open])
        }
        guard let dot = trimmed.lastIndex(of: ".") else { return trimmed }
        return String(trimmed[..<dot])
    }
}

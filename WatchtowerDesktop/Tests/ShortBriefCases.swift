import Foundation
import WatchtowerInterface

/// Go's shared cases of the short brief
/// (`internal/inboxfeed/testdata/short_brief_cases.json`): each case's
/// `short` as Go builds it, and what it shows.
enum ShortBriefCases {
    struct Case: Decodable {
        struct Shown: Decodable {
            struct Line: Decodable {
                let title: String
                let reason: String
                let button: String?
            }

            let row: String
            let sentence: String?
            let lines: [Line]?
        }

        let name: String
        let tz: String
        let short: ShortBrief?
        /// Nil: the feed fails, and there is nothing to show.
        let shown: Shown?
    }

    private struct File: Decodable { let cases: [Case] }

    static func all() throws -> [Case] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // the repository
            .appendingPathComponent("internal/inboxfeed/testdata/short_brief_cases.json")
        return try JSONDecoder().decode(File.self, from: Data(contentsOf: url)).cases
    }

    static func short(_ name: String) throws -> ShortBrief? {
        try all().first { $0.name == name }?.short
    }
}

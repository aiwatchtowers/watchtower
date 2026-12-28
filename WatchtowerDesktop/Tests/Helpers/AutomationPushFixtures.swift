import Foundation
import GRDB
import WatchtowerCore
import WatchtowerTestSupport

/// One recipe as `automations git-status --json` words it.
struct PushStatusFixture: Sendable {
    var path: String
    var name = "Morning digest"
    var state = "pending"
    var generation: Int64 = 1
    var folderID: Int64 = 1
    var workbenchID: Int64 = 1
    var automationID: Int64 = 6
    var op = "write"
    var line = "In Git"
    var hasBanner = false
    var needsNotice = false
    var bannerTitle = "Not on main yet"
    var bannerText = "The repository's check said:\nsecret hook output"
    var buttons = ["edit"]
    var rowLine = ""
    var confirmPushes = false

    /// A state only the owner can settle, not announced yet.
    static func refused(_ path: String, _ state: String = "refused_hook", generation: Int64 = 1) -> Self {
        Self(path: path, state: state, generation: generation, hasBanner: true, needsNotice: true)
    }

    fileprivate var object: [String: Any] {
        [
            "path": path, "workbench_id": workbenchID, "folder_id": folderID, "folder_name": "acme-app",
            "automation_id": automationID, "name": name, "op": op, "state": state, "generation": generation,
            "main_branch": "main", "line": line, "row_line": rowLine, "confirm_pushes": confirmPushes,
            "deleted": op == "delete", "needs_notice": needsNotice,
            "banner": hasBanner
                ? ["title": bannerTitle, "text": bannerText, "tooltip": "", "buttons": buttons] as [String: Any]
                : NSNull()
        ]
    }

    static func json(_ recipes: [Self]) -> Data {
        // swiftlint:disable:next force_try
        try! JSONSerialization.data(withJSONObject: ["recipes": recipes.map(\.object)])
    }

    static func decoded(_ recipes: [Self]) throws -> [RecipeGitStatus] {
        struct Answer: Decodable { let recipes: [RecipeGitStatus] }
        return try JSONDecoder().decode(Answer.self, from: json(recipes)).recipes
    }
}

/// A row of `automation_pushes` as Go leaves it.
struct PushRowFixture: Sendable {
    var path: String
    var state = "pending"
    var generation: Int64 = 1
    var synced = false
    var nextAttemptAt: String?
    var detail = ""
    var op = "write"
    var queuedAt = "2026-10-01T09:00:00Z"
    var workbenchID: Int64 = 1

    func write(_ db: Database) throws {
        try db.execute(sql: """
            INSERT OR REPLACE INTO automation_pushes (path, workbench_id, op, recipe_text, state, generation, synced,
                next_attempt_at, detail, queued_at, updated_at)
            VALUES (?, ?, ?, 'text', ?, ?, ?, ?, ?, ?, ?)
            """, arguments: [path, workbenchID, op, state, generation, synced, nextAttemptAt, detail, queuedAt, queuedAt])
    }
}

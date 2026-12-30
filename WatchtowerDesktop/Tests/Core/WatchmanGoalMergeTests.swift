import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The merging row of the Watchman panel and its menu (spec 2026-12-29-watchman-manager §5.8, mockup state 6): which
/// rule is in force, what the owner may set, and that Swift counts it as Go does.
final class WatchmanGoalMergeTests: XCTestCase {
    private let all = "Watchman merges everything, main included"
    private let umbrella = "Watchman merges tasks, I merge into main"
    private let off = "I merge everything"
    private let yours = "Your rule for this goal. The project allows more."

    private func menu(_ auto: String?, _ cap: WatchmanMergeCap = .project, tree: WatchmanMergeCap? = nil) -> WatchmanGoalMerge {
        WatchmanGoalMerge(autoMerge: auto, cap: cap, treeCap: tree ?? cap)
    }

    /// The mockup's menu, for each rule a project can have.
    func testMenuListsOnlyWhatTheProjectAllows() {
        XCTAssertEqual(menu("all").entries.map(\.text), ["As the project: " + all, umbrella, off])
        XCTAssertEqual(menu(nil).entries, menu("all").entries, "a project that set none merges everything")
        XCTAssertEqual(menu("umbrella").entries.map(\.text), ["As the project: " + umbrella, umbrella, off])
        XCTAssertEqual(menu("off").entries.map(\.cap), [.project, .off])
        XCTAssertEqual(menu("off").entries.map(\.text), ["As the project: " + off, off])
        XCTAssertEqual(menu("sometimes").entries, menu("off").entries, "a value no one knows is the narrowest, as in Go")
    }

    func testTheGoalsOwnRuleIsTicked() {
        func current(_ menu: WatchmanGoalMerge) -> [WatchmanMergeCap] { menu.entries.filter(\.isCurrent).map(\.cap) }
        for cap in WatchmanMergeCap.allCases {
            XCTAssertEqual(current(menu("all", cap)), [cap])
        }
        XCTAssertEqual(current(menu("all", tree: .off)), [.project], "a goal above does not move this goal's tick")
        XCTAssertEqual(current(menu("off", .umbrella)), [.project], "the project was narrowed under the rule: its own holds")
    }

    func testTheRowSaysTheRuleInForce() {
        func row(_ menu: WatchmanGoalMerge) -> [String?] { [menu.text, menu.note] }
        XCTAssertEqual(row(menu("all")), [all, nil])
        XCTAssertEqual(row(menu("all", .umbrella)), [umbrella, yours], "the mockup's state 6")
        XCTAssertEqual(row(menu("umbrella", .off)), [off, yours])
        XCTAssertEqual(row(menu("umbrella", .umbrella)), [umbrella, nil], "the project allows no more")
        XCTAssertEqual(row(menu("off", .umbrella)), [off, nil], "a rule never widens the project's")
        XCTAssertEqual(row(menu("all", tree: .off)), [off, nil], "a goal above: in force, not this goal's rule")
        XCTAssertEqual(row(menu("all", .umbrella, tree: .off)), [off, nil])
        XCTAssertEqual(row(menu("all", .off, tree: .off)), [off, yours])
    }

    func testCommandLineOfEachChoice() {
        XCTAssertEqual(WatchmanMergeCap.allCases.map { WatchmanGoalMerge.arguments(target: 120, cap: $0) }, [
            ["watchman", "goal", "merge-cap", "--target", "120", "--mode", "project", "--json"],
            ["watchman", "goal", "merge-cap", "--target", "120", "--mode", "umbrella", "--json"],
            ["watchman", "goal", "merge-cap", "--target", "120", "--mode", "off", "--json"]
        ])
    }

    // MARK: - Go's own words

    private func goSource(_ file: String) throws -> String {
        var folder = URL(fileURLWithPath: FileManager.default.currentDirectoryPath)
        while folder.path != "/", !FileManager.default.fileExists(atPath: folder.appendingPathComponent(file).path) {
            folder.deleteLastPathComponent()
        }
        return try String(contentsOf: folder.appendingPathComponent(file), encoding: .utf8)
    }

    private func words(_ list: Substring) -> [String] {
        list.matches(of: #/"([^"]*)"/#).map { String($0.1) }
    }

    /// The values, their order, the project's ranks, the verb's name for "as the project" and the length of the walk up.
    func testRulesAreGos() throws {
        let caps = try goSource("internal/db/watchman_merge_cap.go")
        let listed = try XCTUnwrap(caps.firstMatch(of: #/watchmanMergeCaps = \[\]string\{([^}]*)\}/#)?.1)
        XCTAssertEqual(WatchmanMergeCap.allCases.map(\.rawValue), words(listed))

        let settings = try goSource("internal/db/watchman_project_settings.go")
        let ranks = try XCTUnwrap(settings.firstMatch(of: #/"auto_merge": +\{([^}]*)\}/#)?.1)
        XCTAssertEqual(WatchmanMergeChoice.narrowestFirst.map(\.rawValue), words(ranks))
        let unset = try XCTUnwrap(settings.firstMatch(of: #/"auto_merge": +"([^"]*)"/#)?.1)
        XCTAssertEqual(WatchmanMergeChoice(autoMerge: nil).rawValue, String(unset))

        let verb = try goSource("cmd/watchman_goal.go")
        let name = try XCTUnwrap(verb.firstMatch(of: #/const asProject = "([^"]*)"/#)?.1)
        XCTAssertEqual(WatchmanMergeCap.project.name, String(name))

        let walk = try goSource("internal/db/watchman_judge.go")
        let limit = try XCTUnwrap(walk.firstMatch(of: #/const watchmanUpLimit = "([^"]*)"/#)?.1)
        XCTAssertEqual(String(WatchmanGoalQueries.goalsUpLimit), String(limit))
    }

    // MARK: - What the panel reads

    /// Goals nested one in another, the session on the lowest: its own rule and the narrowest over it.
    func testPanelReadsTheRulesUpTheTree() throws {
        try TestDatabase.create().write { db in
            let project = try TestDatabase.insertWorkbench(db)
            let top = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            let group = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: top)
            let mine = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: group)
            for goal in [top, mine] { try TestDatabase.insertWatchmanGoal(db, target: goal) }
            let session = try self.session(db, project, on: mine)
            func rules(top above: String, mine own: String) throws -> [WatchmanMergeCap] {
                try TestDatabase.setMergeCap(db, target: top, above)
                try TestDatabase.setMergeCap(db, target: mine, own)
                let panel = try XCTUnwrap(WatchmanGoalQueries.panel(db, session: session))
                return [panel.mergeCap, panel.treeMergeCap]
            }
            XCTAssertEqual(try rules(top: "", mine: ""), [.project, .project])
            XCTAssertEqual(try rules(top: "", mine: "umbrella"), [.umbrella, .umbrella])
            XCTAssertEqual(try rules(top: "off", mine: "umbrella"), [.umbrella, .off])
            XCTAssertEqual(try rules(top: "umbrella", mine: "off"), [.off, .off])
            XCTAssertEqual(try rules(top: "umbrella", mine: ""), [.project, .umbrella])
            // A loop of parents ends the walk, and hides nothing.
            try db.execute(sql: "UPDATE targets SET parent_id = ? WHERE id = ?", arguments: [mine, top])
            XCTAssertEqual(try rules(top: "umbrella", mine: ""), [.project, .umbrella])
        }
    }

    /// A goal the walk does not reach may narrow the rule: the row says the narrowest, as Go merges by it.
    func testATreeCutAtTheLimitIsTheOwners() throws {
        try TestDatabase.create().write { db in
            let project = try TestDatabase.insertWorkbench(db)
            var last = try TestDatabase.insertWorkbenchTarget(db, projectID: project)
            for _ in 0..<WatchmanGoalQueries.goalsUpLimit {
                last = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: last)
            }
            func tree(_ target: Int64) throws -> WatchmanMergeCap? {
                try TestDatabase.insertWatchmanGoal(db, target: target)
                return try WatchmanGoalQueries.panel(db, session: self.session(db, project, on: target))?.treeMergeCap
            }
            XCTAssertEqual(try tree(last), .project, "the whole tree was read")
            let below = try TestDatabase.insertWorkbenchTarget(db, projectID: project, parentID: last)
            XCTAssertEqual(try tree(below), .off)
        }
    }

    private func session(_ db: Database, _ project: Int64, on target: Int64) throws -> Int64 {
        let id = try TerminalSessionQueries.create(db, .init(
            projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
            agentSessionID: UUID().uuidString.lowercased())).id
        try TestDatabase.setSessionTarget(db, session: id, target: target)
        return id
    }
}

import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The rules shared with Go: which switch governs a chat (`ChatSwitchFor`) and
/// where an agent may stand (`browserSession`, `devpack.BrowserPlace`).
@MainActor
final class BrowserHostIdentityTests: XCTestCase {
    private var space: BrowserWorkspace!
    private var identity: BrowserIdentity!

    override func setUp() async throws {
        space = try BrowserWorkspace()
        identity = BrowserIdentity(pool: space.pool, dbPath: space.dbPath, claudeConfigDir: "")
    }

    override func tearDown() async throws {
        identity = nil
        space = nil
    }

    private func standing(_ key: BrowserKey) throws -> BrowserIdentity.Standing {
        try space.pool.read { try identity.standing(of: key, $0) }
    }

    /// With the workbench on and the chats off, "live" names the chats that
    /// follow a workbench.
    func testEveryChatContextType() throws {
        let workbench = space.workbench
        let (target, loose, automation, personal, ask) = try space.pool.write { db in
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench)
            let loose = try TestDatabase.insertWorkbenchTarget(db, projectID: workbench)
            try db.execute(sql: "UPDATE targets SET project_id = NULL, custom_label = '' WHERE id = ?", arguments: [loose])
            return (
                target, loose,
                try TestDatabase.insertAutomation(db, workbenchID: workbench),
                try TestDatabase.insertAutomation(db, slug: "own"),
                try TestDatabase.insertOwnerAsk(db, projectID: workbench)
            )
        }
        try space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
        let cases: [(type: String?, context: String?, bound: Bool)] = [
            ("target", "\(target)", true), ("target", " \(target) ", true), ("target", "\(loose)", false),
            ("target", "999", false), ("target", "x", false), ("target", nil, false),
            ("watchman_goal", "\(target)", true), ("watchman_goal", "\(loose)", false),
            ("automation", "\(automation)", true), ("automation", "\(personal)", false),
            ("automation_draft", "draft-1-wb\(workbench)", true), ("automation_draft", "draft-1", false),
            ("automation_draft", "draft-1-wb999", false),
            ("spec_review_thread", "999:\(ask):3", true), ("spec_review_thread", "\(workbench):999", false),
            ("spec_review_thread", "\(workbench)", false),
            ("owner_ask_explain", "\(workbench):\(ask):q1", true),
            ("review_reviewer", "\(workbench):feature/x", true), ("review_reviewer", "999:feature/x", false),
            (nil, nil, false), ("", "\(workbench)", false), ("idea", "\(workbench)", false), ("track", "\(workbench)", false)
        ]
        for item in cases {
            let chat = try space.chat(type: item.type, context: item.context)
            XCTAssertEqual(
                try standing(.chat(chat)), item.bound ? .live : .off, "\(item.type ?? "nil") \(item.context ?? "nil")"
            )
        }
        try space.execute("UPDATE projects SET agent_browser = 0")
        try space.execute("UPDATE agent_browser_settings SET chats = 1")
        for item in cases {
            let chat = try space.chat(type: item.type, context: item.context)
            XCTAssertEqual(
                try standing(.chat(chat)), item.bound ? .off : .live, "\(item.type ?? "nil") \(item.context ?? "nil")"
            )
        }
    }

    func testSessions() throws {
        XCTAssertEqual(try standing(.session(space.session)), .live)
        XCTAssertEqual(try standing(.session(999)), .gone)
        let personal = try space.pool.write { try BrowserWorkspace.insertSession($0, workbench: nil) }
        XCTAssertEqual(try standing(.session(personal)), .gone)
        // Neither a finished session nor one with the retired stamp is over.
        try space.execute("UPDATE terminal_sessions SET finished_at = 'x', closed_at = 'x'")
        XCTAssertEqual(try standing(.session(space.session)), .live)
    }

    // MARK: - Folders

    private func stands(_ key: BrowserKey, _ cwd: String) -> Bool { identity.refusal(of: key, cwd: cwd) == nil }

    func testSessionFolders() throws {
        let key = BrowserKey.session(space.session)
        let files = FileManager.default
        let second = space.dir + "/second", removed = space.dir + "/removed"
        for folder in [second, removed] { try files.createDirectory(atPath: folder, withIntermediateDirectories: true) }
        try space.execute("""
            INSERT INTO workbench_folders (workbench_id, folder_path, position, added_by, name, removed_at) VALUES
            (\(space.workbench), '\(second)', 1, 'owner', 'second', NULL),
            (\(space.workbench), '\(removed)', 2, 'owner', 'removed', '2026-12-18T10:00:00Z')
            """)
        try files.createSymbolicLink(atPath: space.dir + "/link", withDestinationPath: "app")
        XCTAssertTrue(stands(key, space.folder))
        XCTAssertTrue(stands(key, second))
        XCTAssertFalse(stands(key, removed))
        XCTAssertTrue(stands(key, space.dir + "/link"))
        XCTAssertFalse(stands(key, space.dir + "/APP"), "another case is no match")
        // Every folder taken away: the workbench's own path does not come back.
        try space.execute("UPDATE workbench_folders SET removed_at = 'x'")
        XCTAssertFalse(stands(key, space.folder))
        // No folder rows at all (an old workbench): its path counts.
        try space.execute("DELETE FROM workbench_folders")
        XCTAssertTrue(stands(key, space.folder))
    }

    /// A linked worktree outside the folder counts as its main checkout, and only
    /// while the checkout points back at it.
    func testLinkedWorktree() throws {
        let files = FileManager.default
        let admin = space.folder + "/.git/worktrees/t", tree = space.dir + "/tree"
        for folder in [admin, tree + "/sub"] { try files.createDirectory(atPath: folder, withIntermediateDirectories: true) }
        func write(_ text: String, _ path: String) throws { try Data((text + "\n").utf8).write(to: URL(fileURLWithPath: path)) }
        try write("gitdir: \(admin)", tree + "/.git")
        try write("../..", admin + "/commondir")
        try write("\(tree)/.git", admin + "/gitdir")
        let key = BrowserKey.session(space.session)
        XCTAssertTrue(stands(key, tree))
        XCTAssertTrue(stands(key, tree + "/sub"))
        identity.claudeConfigDir = "relative"
        XCTAssertFalse(stands(key, tree))
        identity.claudeConfigDir = ""
        try write("\(space.dir)/elsewhere/.git", admin + "/gitdir")
        XCTAssertFalse(stands(key, tree), "a copied worktree folder is not linked")
    }

    func testChatFolder() throws {
        let plain = try space.chat()
        XCTAssertTrue(stands(.chat(plain), space.ownFolder(chat: plain)))
        XCTAssertFalse(stands(.chat(plain), space.ownFolder(chat: plain + 1)))
        XCTAssertFalse(stands(.chat(plain), space.folder))
        let bound = try space.chat(type: "review_reviewer", context: "\(space.workbench):main")
        XCTAssertTrue(stands(.chat(bound), space.folder))
        XCTAssertFalse(stands(.chat(bound), space.folder + "/sub"), "exactly the folder the chat runs in")
        // The workbench's folder is not on disk: the chat runs in its own.
        try FileManager.default.removeItem(atPath: space.folder)
        XCTAssertFalse(stands(.chat(bound), space.folder))
        XCTAssertTrue(stands(.chat(bound), space.ownFolder(chat: bound)))
    }
}

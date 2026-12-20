import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The rules shared with Go: which chats have a browser (`BigChat`) and where an
/// agent may stand (`browserSession`, `devpack.BrowserPlace`).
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

    /// Ask #2763: a chat that belongs to something else has no browser, whatever the
    /// switches say and whether it has a workbench or not. A big chat follows only the
    /// switch of the chats.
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
        let cases: [(type: String?, context: String?, isBig: Bool)] = [
            ("target", "\(target)", false), ("target", " \(target) ", false), ("target", "\(loose)", false),
            ("target", "999", false), ("target", "x", false), ("target", nil, false),
            ("watchman_goal", "\(target)", false), ("watchman_goal", "\(loose)", false),
            ("automation", "\(automation)", false), ("automation", "\(personal)", false),
            ("automation_draft", "draft-1-wb\(workbench)", false), ("automation_draft", "draft-1", false),
            ("automation_draft", "draft-1-wb999", false),
            ("spec_review_thread", "999:\(ask):3", false), ("spec_review_thread", "\(workbench):999", false),
            ("spec_review_thread", "\(workbench)", false),
            ("owner_ask_explain", "\(workbench):\(ask):q1", false),
            ("review_reviewer", "\(workbench):feature/x", false), ("review_reviewer", "999:feature/x", false),
            ("idea", "\(workbench)", false), ("track", "\(workbench)", false),
            (nil, nil, true), ("", "\(workbench)", true)
        ]
        try space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
        for (workbenchOn, chatsOn) in [(1, 0), (0, 1), (1, 1)] {
            try space.execute("UPDATE projects SET agent_browser = \(workbenchOn)")
            try space.execute("UPDATE agent_browser_settings SET chats = \(chatsOn)")
            for item in cases {
                let chat = try space.chat(type: item.type, context: item.context)
                XCTAssertEqual(
                    try standing(.chat(chat)), item.isBig ? (chatsOn == 1 ? .live : .off) : .notBig,
                    "\(item.type ?? "nil") \(item.context ?? "nil")"
                )
            }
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
        XCTAssertFalse(stands(.chat(plain), space.ownFolder(chat: plain) + "/sub"), "exactly the folder the chat runs in")
        // One of a workbench has no browser, wherever it stands.
        let bound = try space.chat(type: "review_reviewer", context: "\(space.workbench):main")
        for folder in [space.folder, space.ownFolder(chat: bound)] {
            let refusal = identity.refusal(of: .chat(bound), cwd: folder)
            XCTAssertEqual(refusal?.code, .unknownKey)
            XCTAssertEqual(
                refusal?.message,
                "the agent browser works only in the main AI Chat and in workbench sessions, not in this chat"
            )
        }
    }
}

import XCTest
@testable import WatchtowerCore

/// Spec 2026-11-27 workbench shell session, rules 3–4 (changed by #3653): where a new plain terminal starts.
final class NewShellPlaceTests: XCTestCase {
    private let homeID: Int64 = 1
    private let siteID: Int64 = 2
    private let workbenchPath = "/tmp/acme/hub"

    private var hub: WorkbenchFolder {
        WorkbenchFolder(id: homeID, workbenchID: 1, folderPath: workbenchPath, position: 0, name: "hub")
    }

    private var site: WorkbenchFolder {
        WorkbenchFolder(id: siteID, workbenchID: 1, folderPath: "/tmp/acme/site", position: 1, name: "site")
    }

    private var bench: BenchFolders { BenchFolders(folders: [hub, site], homeID: homeID) }

    private func resolve(
        _ context: NewSessionFolder.Context, bench: BenchFolders?
    ) -> NewShellPlace {
        NewShellPlace.resolve(context: context, workbenchPath: workbenchPath, bench: bench)
    }

    /// ⇧⌘T with a session working in `path` on screen.
    private func beside(_ path: String, folderID: Int64?) -> NewSessionFolder.Context {
        .shortcut(currentSession: TerminalSession(
            id: 7, projectID: 1, kind: .claude, title: "agent", titleSource: .auto, targetID: nil, folderPath: path,
            claudeSessionID: "uuid-7", createdAt: "2026-12-26T00:00:00Z", lastActiveAt: "2026-12-26T00:00:00Z", workbenchFolderID: folderID
        ), selectedRoot: nil)
    }

    func testBesideASessionInItsWorktreeOpensInItsBenchFolderRoot() {
        let place = resolve(beside("/tmp/acme/site/.worktrees/export", folderID: siteID), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: site.folderPath, workbenchFolderID: siteID))
    }

    func testBesideAHomeSessionInItsWorktreeOpensInTheHomeRoot() {
        let worktree = "/tmp/acme/hub/.worktrees/export"
        let home = NewShellPlace(folderPath: workbenchPath, workbenchFolderID: nil)
        XCTAssertEqual(resolve(beside(worktree, folderID: nil), bench: bench), home)
        XCTAssertEqual(resolve(beside(worktree, folderID: homeID), bench: bench), home)
        XCTAssertEqual(resolve(beside(worktree, folderID: nil), bench: nil), home, "the bench is not read yet")
    }

    func testInFolderEntryOpensInThatFoldersRoot() {
        let place = resolve(.menu(folderID: siteID), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: site.folderPath, workbenchFolderID: siteID))
    }

    func testRemovedFolderOpensInHome() {
        let removed = WorkbenchFolder(id: siteID, workbenchID: 1, folderPath: "/tmp/acme/site", position: 1,
                                      removedAt: "2026-11-27T10:00:00Z", name: "site")
        let place = resolve(.menu(folderID: siteID), bench: BenchFolders(folders: [hub, removed], homeID: homeID))
        XCTAssertEqual(place, NewShellPlace(
            folderPath: hub.folderPath, workbenchFolderID: nil,
            notice: SessionStartPlacementPresentation.folderLeftTheBench(home: "hub", folder: "site")
        ), "the agent path's notice: the folder left the bench")
    }

    func testOnlyAFolderThatLeftTheBenchCarriesANotice() {
        XCTAssertNil(resolve(.menu(folderID: siteID), bench: bench).notice)
        XCTAssertNil(resolve(.shortcut(currentSession: nil, selectedRoot: nil), bench: bench).notice)
        XCTAssertNil(resolve(.menu(folderID: siteID), bench: nil).notice)
    }

    func testOneFolderWorkbenchOpensInTheWorkbenchFolder() {
        let place = resolve(.shortcut(currentSession: nil, selectedRoot: nil), bench: nil)
        XCTAssertEqual(place, NewShellPlace(folderPath: workbenchPath, workbenchFolderID: nil))
    }

    func testFilesRootChosenUnderTheSessionPicksTheSameFolderAsTheShortcut() {
        // A Files root chosen under the page's session may be a worktree of
        // site: ⌘T starts in site, so the shell opens in site's root.
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/acme/site/.worktrees/export"),
                            folderID: siteID, homeFolderID: homeID)
        let context = NewSessionFolder.Context.shortcut(currentSession: nil, selectedRoot: root)
        let place = resolve(context, bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: site.folderPath, workbenchFolderID: siteID))
        XCTAssertEqual(NewSessionFolder.folderID(for: context, homeFolderID: homeID), place.workbenchFolderID)
    }

    func testFolderTheOwnerLastOpenedPicksTheSameFolderAsTheShortcut() {
        let context = NewSessionFolder.Context.shortcut(
            currentSession: nil, selectedRoot: CodeRoot(folder: site, homeFolderID: homeID)
        )
        let place = resolve(context, bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: site.folderPath, workbenchFolderID: siteID))
        XCTAssertEqual(NewSessionFolder.folderID(for: context, homeFolderID: homeID), place.workbenchFolderID)
    }

    func testNoContextOpensInHome() {
        let place = resolve(.shortcut(currentSession: nil, selectedRoot: nil), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: hub.folderPath, workbenchFolderID: nil))
    }
}

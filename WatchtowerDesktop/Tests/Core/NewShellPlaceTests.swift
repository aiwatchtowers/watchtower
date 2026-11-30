import XCTest
@testable import WatchtowerCore

/// Spec 2026-11-27 workbench shell session, rules 3–4 and the first failure
/// row: where a new plain terminal starts.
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
        _ context: NewShellPlace.Context, bench: BenchFolders?, existing: Set<String> = []
    ) -> NewShellPlace {
        NewShellPlace.resolve(context: context, workbenchPath: workbenchPath, bench: bench) { existing.contains($0) }
    }

    func testSessionInAnExistingWorktreeOpensThere() {
        let worktree = "/tmp/acme/site/.worktrees/export"
        let place = resolve(.session(folderPath: worktree, workbenchFolderID: siteID), bench: bench, existing: [worktree])
        XCTAssertEqual(place, NewShellPlace(folderPath: worktree, workbenchFolderID: siteID))
    }

    func testSessionWhosePathIsGoneOpensInItsBenchFolderRoot() {
        let place = resolve(.session(folderPath: "/tmp/acme/site/.worktrees/gone", workbenchFolderID: siteID), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: site.folderPath, workbenchFolderID: siteID))
    }

    func testHomeSessionWhosePathIsGoneOpensInTheHomeRoot() {
        let place = resolve(.session(folderPath: "/tmp/acme/hub/.worktrees/gone", workbenchFolderID: nil), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: hub.folderPath, workbenchFolderID: nil))
    }

    func testSessionOfARemovedFolderWhosePathIsGoneOpensInHome() {
        let removed = WorkbenchFolder(id: siteID, workbenchID: 1, folderPath: "/tmp/acme/site", position: 1,
                                      removedAt: "2026-11-27T10:00:00Z", name: "site")
        let place = resolve(.session(folderPath: "/tmp/acme/site/.worktrees/gone", workbenchFolderID: siteID),
                            bench: BenchFolders(folders: [hub, removed], homeID: homeID))
        XCTAssertEqual(place, NewShellPlace(folderPath: hub.folderPath, workbenchFolderID: nil))
    }

    func testInFolderEntryOpensInThatFoldersRoot() {
        let place = resolve(.folder(.menu(folderID: siteID)), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: site.folderPath, workbenchFolderID: siteID))
    }

    func testRemovedFolderOpensInHome() {
        let removed = WorkbenchFolder(id: siteID, workbenchID: 1, folderPath: "/tmp/acme/site", position: 1,
                                      removedAt: "2026-11-27T10:00:00Z", name: "site")
        let place = resolve(.folder(.menu(folderID: siteID)), bench: BenchFolders(folders: [hub, removed], homeID: homeID))
        XCTAssertEqual(place, NewShellPlace(
            folderPath: hub.folderPath, workbenchFolderID: nil,
            notice: SessionStartPlacementPresentation.folderLeftTheBench(home: "hub", folder: "site")
        ), "the agent path's notice: the folder left the bench")
    }

    func testOnlyAFolderThatLeftTheBenchCarriesANotice() {
        XCTAssertNil(resolve(.folder(.menu(folderID: siteID)), bench: bench).notice)
        XCTAssertNil(resolve(.folder(.shortcut(currentSession: nil, selectedRoot: nil)), bench: bench).notice)
        XCTAssertNil(resolve(.folder(.menu(folderID: siteID)), bench: nil).notice)
    }

    func testAContextSessionWhosePathIsGoneCarriesNoNotice() {
        let removed = WorkbenchFolder(id: siteID, workbenchID: 1, folderPath: "/tmp/acme/site", position: 1,
                                      removedAt: "2026-11-27T10:00:00Z", name: "site")
        let gone = "/tmp/acme/site/.worktrees/gone"
        XCTAssertNil(resolve(.session(folderPath: gone, workbenchFolderID: siteID), bench: bench).notice)
        XCTAssertNil(resolve(.session(folderPath: gone, workbenchFolderID: siteID),
                             bench: BenchFolders(folders: [hub, removed], homeID: homeID)).notice,
                     "the approved silence, even when its folder left the bench")
    }

    func testOneFolderWorkbenchOpensInTheWorkbenchFolder() {
        let place = resolve(.folder(.shortcut(currentSession: nil, selectedRoot: nil)), bench: nil)
        XCTAssertEqual(place, NewShellPlace(folderPath: workbenchPath, workbenchFolderID: nil))
        let gone = resolve(.session(folderPath: "/tmp/acme/hub/.worktrees/gone", workbenchFolderID: nil), bench: nil)
        XCTAssertEqual(gone, NewShellPlace(folderPath: workbenchPath, workbenchFolderID: nil))
    }

    func testFilesRootChosenUnderTheSessionPicksTheSameFolderAsTheShortcut() {
        // A Files root chosen under the page's session may be a worktree of
        // site: ⌘T starts in site, so the shell opens in site's root.
        let root = CodeRoot(workbenchID: 1, worktree: URL(fileURLWithPath: "/tmp/acme/site/.worktrees/export"),
                            folderID: siteID, homeFolderID: homeID)
        let context = NewSessionFolder.Context.shortcut(currentSession: nil, selectedRoot: root)
        let place = resolve(.folder(context), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: site.folderPath, workbenchFolderID: siteID))
        XCTAssertEqual(NewSessionFolder.folderID(for: context, homeFolderID: homeID), place.workbenchFolderID)
    }

    func testFolderTheOwnerLastOpenedPicksTheSameFolderAsTheShortcut() {
        let context = NewSessionFolder.Context.shortcut(
            currentSession: nil, selectedRoot: CodeRoot(folder: site, homeFolderID: homeID)
        )
        let place = resolve(.folder(context), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: site.folderPath, workbenchFolderID: siteID))
        XCTAssertEqual(NewSessionFolder.folderID(for: context, homeFolderID: homeID), place.workbenchFolderID)
    }

    func testNoContextOpensInHome() {
        let place = resolve(.folder(.shortcut(currentSession: nil, selectedRoot: nil)), bench: bench)
        XCTAssertEqual(place, NewShellPlace(folderPath: hub.folderPath, workbenchFolderID: nil))
    }
}

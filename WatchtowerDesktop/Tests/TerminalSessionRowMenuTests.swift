import GRDB
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The sessions panel row's context menu (spec 2026-11-27 workbench shell
/// session, rules 5–6): a workbench shell row offers Rename… and Delete…
/// as any session does, but none of an agent's actions — no Clean Up…,
/// no Review Branch (a shell has no branch of its own).
@MainActor
final class TerminalSessionRowMenuTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
    }

    override func tearDown() {
        TestDatabase.cleanup(path: path)
        super.tearDown()
    }

    private func session(kind: TerminalSession.Kind) async throws -> TerminalSession {
        try await pool.write { db in
            let bench = try TestDatabase.insertWorkbench(db)
            return try TerminalSessionQueries.create(db, .init(
                projectID: bench, kind: kind, title: "Release", folderPath: "/tmp/acme",
                claudeSessionID: kind.isAgent ? UUID().uuidString.lowercased() : nil
            ))
        }
    }

    /// Every action set, so only the row's own gates decide what shows.
    private var allActions: SessionRowActions {
        SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in }, cleanUp: { _ in },
                          reviewChanges: { _ in }, openIn: { _, _ in })
    }

    private func menuTitles(_ session: TerminalSession) throws -> [String] {
        try TerminalSessionRowMenu(session: session, actions: allActions)
            .inspect()
            .findAll(ViewType.Button.self)
            .compactMap { try? $0.labelView().text().string() }
    }

    func testAWorkbenchShellRowOffersNoAgentActions() async throws {
        let titles = try menuTitles(try await session(kind: .shell))
        XCTAssertTrue(titles.contains("Rename…"), "\(titles)")
        XCTAssertTrue(titles.contains("Delete…"), "\(titles)")
        XCTAssertFalse(titles.contains("Clean Up…"), "\(titles)")
        XCTAssertFalse(titles.contains("Review Branch"), "\(titles)")
        XCTAssertFalse(titles.contains("Open in Workchat"), "\(titles)")
    }

    func testAnAgentRowKeepsItsActions() async throws {
        let titles = try menuTitles(try await session(kind: .claude))
        for title in ["Rename…", "Clean Up…", "Review Branch", "Open in Terminal", "Open in Workchat", "Delete…"] {
            XCTAssertTrue(titles.contains(title), "\(title) missing from \(titles)")
        }
    }
}

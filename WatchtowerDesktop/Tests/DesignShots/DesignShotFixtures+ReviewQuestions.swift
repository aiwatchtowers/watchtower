import AppKit
import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The drawer of a review ask whose document is no spec or plan and that
/// carries questions (board #1260, spec 2026-12-11 §5.1): Send answer in
/// Approve's place. Mockups M1 (nothing picked) and M2 (every question
/// answered) in `docs/design/mockups/review-questions-without-verdict/`.
/// Sample data only.
@MainActor
enum ReviewQuestionsShotFixtures {
    private static var poolPaths: [String] = []

    static var shots: [DesignShot] {
        [
            DesignShot(name: "review-questions-open", prepare: { try await drawer(picked: false) },
                       size: NSSize(width: 440, height: 760)),
            DesignShot(name: "review-questions-picked", prepare: { try await drawer(picked: true) },
                       size: NSSize(width: 440, height: 760))
        ]
    }

    static func cleanUp() {
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
    }

    private static let payload = #"""
        {"questions":[
        {"id":"backend","question":"Which cache backend for the session store?","options":[
        {"label":"A: in-process LRU","description":"fastest, lost on restart"},
        {"label":"B: SQLite table","description":"survives restarts, one writer"},
        {"label":"C: Redis","description":"shared, a new dependency"}]},
        {"id":"flag","question":"Ship behind a flag?","options":[{"label":"Yes"},{"label":"No"}]}]}
        """#

    private static let document = """
        # Session cache: three options

        The login redirect reads the session three times per request.

        ## A: in-process LRU

        Fastest; lost on restart.
        """

    /// A workbench with one session and the review ask, its drawer open;
    /// `picked`: B and Yes.
    private static func drawer(picked: Bool) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let (project, session, askID) = try await pool.write { db -> (Int64, TerminalSession, Int64) in
            let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            let session = try TerminalSessionQueries.create(
                db, .init(projectID: id, kind: .shell, title: "Session cache", folderPath: "/tmp/acme"))
            let ask = try TestDatabase.insertOwnerAsk(db, projectID: id, sessionID: session.id, kind: "review",
                                                      title: "Session cache: pick A, B or C", payload: payload,
                                                      docPath: "docs/decisions/session-cache.md")
            try db.execute(sql: "UPDATE owner_asks SET doc_type = 'other', doc_snapshot = ?, summary = ? WHERE id = ?",
                           arguments: [document, "The three options and their trade-offs are in the document.", ask])
            return (id, session, ask)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        vm.selectedWorkbenchID = project
        vm.terminalSessions[project] = [session]
        await vm.asks.load(projectID: project)
        let ask = try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == askID })
        vm.asks.openDrawer(ask)
        if picked {
            vm.asks.drafts.update(askID) {
                $0.picks["backend"] = .init(labels: ["B: SQLite table"])
                $0.picks["flag"] = .init(labels: ["Yes"])
            }
        }
        return AnyView(OwnerAskDrawer(vm: vm, ask: ask).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top))
    }
}

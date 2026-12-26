import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The review drawer with two comments whose write failed (#3642): **Comments not saved** above the buttons. Sample
/// data only.
@MainActor
enum SpecReviewFailedCommentsShotFixtures {
    private static var poolPaths: [String] = []

    static var shots: [DesignShot] {
        [DesignShot(name: "spec-review-comments-not-saved", prepare: drawer, size: NSSize(width: 560, height: 860))]
    }

    static func cleanUp() {
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
    }

    private static let document = "# Channel mute\n\nMuting a channel hides its unread count for a day.\n"
    private static let result = """
        {"summary":"The mute hides a channel for a day.","chapters":[{"key":"ch:0","heading":"Channel mute","start":0,"end":\(document.utf8.count)}],
        "agreements":[{"key":"ag:1","text":"A muted channel stays in the list","status":"missing","chapter":"ch:0"}],
        "blind_spots":[{"key":"bs:1","text":"Nothing says what a followed thread does while muted","chapter":"ch:0"}]}
        """

    private static func drawer() async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let (project, askID) = try await pool.write { db -> (Int64, Int64) in
            let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            let ask = try TestDatabase.insertOwnerAsk(db, projectID: id, kind: "review", title: "Review the channel mute spec",
                                                      docPath: "docs/specs/channel-mute.md")
            try db.execute(sql: "UPDATE owner_asks SET doc_type = 'spec', doc_snapshot = ? WHERE id = ?", arguments: [document, ask])
            try db.execute(sql: """
                INSERT INTO spec_reviews (ask_id, status, model, result, queued_at) VALUES (?, 'done', 'opus', ?, '2026-10-25T10:00:00Z')
                """, arguments: [ask, result])
            return (id, ask)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = WorkbenchesViewModel(dbPool: pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        vm.selectedWorkbenchID = project
        await vm.asks.load(projectID: project)
        let ask = try XCTUnwrap(vm.asks.openAsks[project]?.first { $0.id == askID })
        vm.asks.openDrawer(ask)
        for (key, about, words) in [
            ("ag:1", "A muted channel stays in the list", "Grey it out as agreed, do not hide it."),
            ("bs:1", "Nothing says what a followed thread does while muted", "A followed thread still notifies.")
        ] {
            _ = await vm.asks.markWrites.start(askID: askID, key: key, comment: words, about: about) {
                "Could not save the mark: database is locked"
            }.value
        }
        return AnyView(OwnerAskDrawer(vm: vm, ask: ask).frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top))
    }
}

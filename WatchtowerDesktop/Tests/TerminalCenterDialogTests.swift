import Foundation
import GRDB
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// #3700: a computer-use call may draw its dialog, answered only in the
/// terminal, while the state still says working (Go `TerminalDialog`). The
/// rules a v1-only host leaves to the app.
@MainActor
final class TerminalCenterDialogTests: XCTestCase {
    private var folder: URL!
    private var session: FakeTerminalSession!
    /// Runs inside the pause between the paste and the Return.
    private var onSleep: (() -> Void)?

    override func setUpWithError() throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt dialog \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        session = FakeTerminalSession()
        session.hostDelivers = false
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        super.tearDown()
    }

    /// A center with one running Claude Code session.
    private func running() throws -> (TerminalCenter, Int64) {
        let center = TerminalCenter(
            makeProcess: { [session] in session ?? FakeTerminalSession() },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { [weak self] _ in self?.onSleep?() })
        )
        center.shell = { "/bin/zsh" }
        let path = folder.path
        let row = try TestDatabase.create().write { db in
            let workbench = try TestDatabase.insertWorkbench(db, folder: path)
            return try TerminalSessionQueries.create(db, .init(projectID: workbench, kind: .claude, title: "s", folderPath: path,
                                                               agentSessionID: UUID().uuidString.lowercased()))
        }
        center.start(row, fresh: true)
        return (center, row.id)
    }

    /// PROJ-12: the owner's Return in the pause may have gone into the
    /// dialog, so the line stays typed.
    func testProj12_TheOwnersReturnDuringThePauseOverATerminalDialogLeavesTheLineTyped() async throws {
        let (center, id) = try running()
        var dialog = false
        center.terminalDialogMayBeUp = { $0 == id && dialog }
        onSleep = { [session] in
            session?.onOwnerInput?([0x0D])
            dialog = true
        }

        let delivery = await center.deliver("x", sessionID: id) { true }

        XCTAssertEqual(delivery, .pasted)
        XCTAssertEqual(session.inputs, [Array("\u{1B}[200~x\u{1B}[201~".utf8)], "no Return of ours")
        XCTAssertTrue(center.drafts[id]?.holdsText == true, "the next line must not submit it")
    }

    /// Such a call mostly runs with no dialog drawn: what the owner types
    /// then is in the prompt, and counts as a draft.
    func testAKeyTypedWhileATerminalDialogMayBeUpIsADraft() throws {
        let (center, id) = try running()
        center.terminalDialogMayBeUp = { _ in true }
        session.onOwnerInput?(Array("a".utf8))
        XCTAssertTrue(center.drafts[id]?.holdsText == true)
    }
}

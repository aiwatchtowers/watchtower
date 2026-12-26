import XCTest
import AppKit
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Workchat pastes go with their session (#604 S9). Split from
/// `WorkbenchesViewModelSessionsTests` (its fixtures) for the lint budget.
extension WorkbenchesViewModelSessionsTests {
    /// A session's exit removes what the owner pasted into its Workchat
    /// (#604 S9); another session's files stay.
    func testASessionExitRemovesItsWorkchatFiles() async throws {
        let root = folder.appendingPathComponent("workchat-attachments", isDirectory: true)
        let store = WorkchatAttachmentStore(root: root)
        let gone = try store.save(Data("png".utf8), name: "a.png", sessionID: 41)
        let kept = try store.save(Data("png".utf8), name: "b.png", sessionID: 42)
        let vm = makeVM()
        vm.attachmentStore = store

        vm.sessionExited(41, code: 0)

        let removed = await waitForCondition { !FileManager.default.fileExists(atPath: gone.deletingLastPathComponent().path) }
        XCTAssertTrue(removed)
        XCTAssertTrue(FileManager.default.fileExists(atPath: kept.path))
    }

    /// The launch sweep of pasted Workchat files waits for the session
    /// host's reattach: a run it adopts keeps its files, however old.
    func testAttachmentSweepKeepsSessionsTheReattachAdopts() async throws {
        let p = try await workbenchWithFolder()
        let adopted = try await insertSession(.init(
            projectID: p, kind: .claude, title: "adopted", folderPath: acme, agentSessionID: UUID().uuidString.lowercased()
        ))
        let root = folder.appendingPathComponent("workchat-attachments", isDirectory: true)
        let old = Date().addingTimeInterval(-30 * 86_400)
        for id: Int64 in [adopted.id, 9_999] {
            let dir = root.appendingPathComponent(String(id), isDirectory: true)
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
            let file = dir.appendingPathComponent("old.png")
            try Data("png".utf8).write(to: file)
            try FileManager.default.setAttributes([.modificationDate: old], ofItemAtPath: file.path)
        }
        let vm = makeVM()
        vm.attachmentStore = WorkchatAttachmentStore(root: root)
        // Stands in for the host's reattach: the run becomes live only then.
        vm.hostReattach = Task { [center] in
            await Task.yield()
            center?.start(adopted, fresh: false)
        }

        await vm.sweepAttachmentsAfterReattach()

        XCTAssertTrue(center.liveIDs.contains(adopted.id))
        XCTAssertTrue(FileManager.default.fileExists(atPath: root.appendingPathComponent("\(adopted.id)/old.png").path),
                      "a run adopted by the reattach keeps its files")
        XCTAssertFalse(FileManager.default.fileExists(atPath: root.appendingPathComponent("9999").path),
                       "a session not running loses its old files")
    }
}

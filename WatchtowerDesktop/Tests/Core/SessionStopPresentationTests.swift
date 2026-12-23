import XCTest
@testable import WatchtowerCore

/// The Stop and Clean Up row button and sheet (spec
/// 2026-12-22-stop-and-clean-up-design, "Whose process it is" and "Rows"),
/// word for word.
final class SessionStopPresentationTests: XCTestCase {
    typealias Copy = SessionStopPresentation

    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    private func holder(
        worktree: String = "",
        folder: String = "",
        worktreeStays: SessionCleanupReason? = nil,
        sessionID: Int64 = 0,
        sessionTitle: String = "",
        finishedAt: Date? = nil,
        stoppable: Bool = true,
        leftover: Bool = false,
        refusal: SessionHolder.Refusal? = nil,
        keptBy: String = "",
        programs: [SessionHolder.Program] = []
    ) -> SessionHolder {
        SessionHolder(
            key: "process:5321:x", pid: 5321, name: "claude", worktree: worktree, folder: folder,
            worktreeStays: worktreeStays, sessionID: sessionID, sessionTitle: sessionTitle, finishedAt: finishedAt,
            stoppable: stoppable, leftover: leftover, refusal: refusal, keptBy: keptBy, programs: programs
        )
    }

    private func refused(_ refusal: SessionHolder.Refusal, title: String = "", keptBy: String = "") -> String? {
        Copy.refusal(holder(sessionID: 9, sessionTitle: title, stoppable: false, refusal: refusal, keptBy: keptBy))
    }

    func testTitleCopy() {
        XCTAssertEqual(Copy.title(count: 1, session: "T"), "Stop 1 process and clean up “T”?")
        XCTAssertEqual(Copy.title(count: 6, session: "T"), "Stop 6 processes and clean up “T”?")
        XCTAssertEqual(Copy.title(count: 0, session: "T"), "Nothing to stop for “T”")
    }

    func testMessageCopy() {
        XCTAssertEqual(Copy.message(count: 1), "It runs in its worktrees. Uncommitted and unpushed work stays.")
        XCTAssertEqual(Copy.message(count: 2), "They run in its worktrees. Uncommitted and unpushed work stays.")
        XCTAssertEqual(Copy.message(count: 0), "Its worktrees stay while these processes run.")
    }

    func testOwnerCopy() {
        func finished(secondsAgo: TimeInterval) -> String {
            let holder = holder(sessionID: 7, sessionTitle: "T", finishedAt: now.addingTimeInterval(-secondsAgo))
            return Copy.owner(holder, now: now)
        }
        XCTAssertEqual(finished(secondsAgo: 8 * 86_400 + 60), "Session “T”, finished 8 days ago")
        XCTAssertEqual(finished(secondsAgo: 86_400), "Session “T”, finished 1 day ago")
        XCTAssertEqual(finished(secondsAgo: 86_399), "Session “T”, finished today")
        XCTAssertEqual(finished(secondsAgo: -60), "Session “T”, finished today")
        XCTAssertEqual(Copy.owner(holder(sessionID: 7, sessionTitle: "T"), now: now), "Session “T”")
        XCTAssertEqual(Copy.owner(holder(sessionID: 7), now: now), "A deleted Watchtower session")
        XCTAssertEqual(Copy.owner(holder(), now: now), "Not a Watchtower session")
        XCTAssertEqual(
            Copy.owner(holder(leftover: true), now: now),
            "Could not tell whose it is: it has no running parent"
        )
    }

    func testProgramsCopy() {
        let node = SessionHolder.Program(key: "process:5322:x", pid: 5322, name: "node")
        let outside = SessionHolder.Program(key: "", pid: 5323, name: "watchtower")
        XCTAssertNil(Copy.programs(holder()))
        XCTAssertEqual(Copy.programs(holder(programs: [node])), "and 1 program it started: node")
        // One outside the worktree is named too.
        XCTAssertEqual(Copy.programs(holder(programs: [node, outside])), "and 2 programs it started: node, watchtower")
    }

    func testStaysCopy() {
        XCTAssertNil(Copy.stays(holder()))
        XCTAssertEqual(
            Copy.stays(holder(worktreeStays: .known(.unpushedCommits))), "Its worktree will stay: unpushed commits"
        )
    }

    func testRefusalCopy() {
        XCTAssertNil(Copy.refusal(holder()))
        XCTAssertEqual(refused(.sessionUnfinished, title: "T"), "Will not stop: session “T” is not finished")
        // Go's name for a session without a title.
        XCTAssertEqual(refused(.sessionUnfinished), "Will not stop: session 9 is not finished")
        XCTAssertEqual(refused(.unknownOwner), "Will not stop: could not tell whose it is")
        XCTAssertEqual(refused(.otherWorkspace), "Will not stop: it belongs to another Watchtower workspace")
        XCTAssertEqual(refused(.otherUser), "Will not stop: it runs as another user")
        XCTAssertEqual(refused(.unknownFolder), "Will not stop: could not see its folder")
        XCTAssertEqual(refused(.watchtower), "Will not stop: it is part of Watchtower")
        XCTAssertEqual(
            refused(.worktreeKept, keptBy: "claude (pid 5377)"),
            "Will not stop: claude (pid 5377) keeps this worktree"
        )
    }

    /// A code this app does not know, and a row that only says it may not be
    /// stopped, both say why the button leaves it alone.
    func testUnknownRefusalCopy() {
        XCTAssertEqual(refused(.unknown("new_code")), "Will not stop: could not tell whose it is")
        XCTAssertEqual(Copy.refusal(holder(stoppable: false)), "Will not stop: could not tell whose it is")
    }

    func testFolderCopy() {
        let tree = "/tmp/acme/.claude/worktrees/session-7"
        XCTAssertEqual(Copy.folder(holder(worktree: tree, folder: tree)), "session-7")
        XCTAssertEqual(Copy.folder(holder(worktree: tree, folder: tree + "/web")), "session-7/web")
        XCTAssertEqual(Copy.folder(holder(worktree: tree)), "unknown folder")
        // Not inside the worktree (a neighbour with the same prefix): in full.
        XCTAssertEqual(Copy.folder(holder(worktree: tree, folder: tree + "0")), tree + "0")
        XCTAssertEqual(Copy.folder(holder(folder: "/tmp/acme")), "/tmp/acme")
    }

    func testButtonCopy() {
        XCTAssertEqual(Copy.rowButton, "Stop and Clean Up…")
        XCTAssertEqual(Copy.rowButtonHelp, "Show what runs in its worktrees, stop it, then clean up")
        XCTAssertEqual(Copy.confirm, "Stop and Clean Up")
    }
}

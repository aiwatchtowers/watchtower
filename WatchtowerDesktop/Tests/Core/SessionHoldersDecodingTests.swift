import XCTest
@testable import WatchtowerCore

/// The listing of the processes that hold a session's worktrees, and the
/// stop's outcome (spec 2026-12-22-stop-and-clean-up-design). The golden
/// `cmd/testdata/session_holders.golden.json` is the Go side's bytes.
final class SessionHoldersDecodingTests: XCTestCase {
    private static let golden = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Core
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerDesktop
        .deletingLastPathComponent() // repository root
        .appendingPathComponent("cmd/testdata/session_holders.golden.json")

    private static let claudeKey = "process:5321:Tue Dec 22 10:00:00 2026"
    private static let nodeKey = "process:5322:Tue Dec 22 10:00:05 2026"
    private static let finished = ISO8601DateFormatter().date(from: "2026-12-22T09:30:00Z")

    private func rows() throws -> [SessionHolder] {
        try JSONDecoder().decode(SessionHolderList.self, from: Data(contentsOf: Self.golden)).processes
    }

    private func worktree(_ session: Int) -> String { "/tmp/acme/.claude/worktrees/session-\(session)" }

    func testGoldenRows() throws {
        XCTAssertNotNil(Self.finished)
        XCTAssertEqual(try rows(), [
            SessionHolder(
                key: Self.claudeKey, pid: 5321, name: "claude", worktree: worktree(7), folder: worktree(7),
                sessionID: 7, sessionTitle: "T", finishedAt: Self.finished, stoppable: true,
                programs: [
                    .init(key: Self.nodeKey, pid: 5322, name: "node"),
                    .init(key: "", pid: 5323, name: "make")
                ]
            ),
            SessionHolder(
                key: "process:5340:Tue Dec 22 10:01:00 2026", pid: 5340, name: "zsh", worktree: worktree(7),
                folder: worktree(7), worktreeStays: .known(.unpushedCommits), stoppable: true, leftover: true
            ),
            SessionHolder(
                key: "process:5377:Tue Dec 22 10:02:00 2026", pid: 5377, name: "claude", worktree: worktree(9),
                folder: worktree(9), sessionID: 9, sessionTitle: "T2", refusal: .sessionUnfinished
            ),
            SessionHolder(
                key: "process:5402:Tue Dec 22 10:03:00 2026", pid: 5402, name: "node", worktree: worktree(9),
                folder: worktree(9), sessionID: 7, sessionTitle: "T", finishedAt: Self.finished,
                refusal: .worktreeKept, keptBy: "claude (pid 5377)"
            ),
            SessionHolder(
                key: "process:5500:Tue Dec 22 10:04:00 2026", pid: 5500, name: "python3", worktree: worktree(12),
                folder: worktree(12) + "/web", sessionID: 12, stoppable: true
            )
        ])
    }

    func testStopKeys() throws {
        let rows = try rows()
        XCTAssertEqual(rows.first?.id, Self.claudeKey)
        XCTAssertEqual(rows.first?.stopKeys, [Self.claudeKey, Self.nodeKey])
        let refused = rows.filter { $0.refusal != nil }
        XCTAssertEqual(refused.count, 2)
        XCTAssertEqual(refused.flatMap(\.stopKeys), [])
    }

    func testEveryRefusalCodeDecodes() throws {
        let codes: [(String, SessionHolder.Refusal)] = [
            ("session_unfinished", .sessionUnfinished), ("unknown_owner", .unknownOwner),
            ("other_workspace", .otherWorkspace), ("other_user", .otherUser),
            ("unknown_folder", .unknownFolder), ("watchtower", .watchtower), ("worktree_kept", .worktreeKept)
        ]
        for (code, refusal) in codes {
            XCTAssertEqual(try decode(#"{"key":"k","refusal":"\#(code)"}"#).refusal, refusal, code)
        }
    }

    func testUnknownRefusalDecodes() throws {
        let holder = try decode(#"{"key":"k","refusal":"new_code"}"#)
        XCTAssertEqual(holder.refusal, .unknown("new_code"))
        XCTAssertEqual(holder.stopKeys, [])
    }

    /// A row that does not say it is stoppable is not.
    func testMissingFieldsAreClosed() throws {
        let holder = try decode(#"{"key":"k"}"#)
        XCTAssertFalse(holder.stoppable)
        XCTAssertNil(holder.refusal)
        XCTAssertNil(holder.finishedAt)
        XCTAssertNil(holder.worktreeStays)
        XCTAssertEqual(holder.programs, [])
        XCTAssertEqual(holder.stopKeys, [])
        XCTAssertThrowsError(try decode("{}"))
        XCTAssertThrowsError(try JSONDecoder().decode(SessionHolderList.self, from: Data("{}".utf8)))
    }

    func testFinishedAtDecodesWithAndWithoutFractions() throws {
        let whole = try XCTUnwrap(Self.finished)
        XCTAssertEqual(try decode(#"{"key":"k","finished_at":"2026-12-22T09:30:00Z"}"#).finishedAt, whole)
        let fraction = try XCTUnwrap(try decode(#"{"key":"k","finished_at":"2026-12-22T09:30:00.250Z"}"#).finishedAt)
        XCTAssertEqual(fraction.timeIntervalSince(whole), 0.25, accuracy: 0.001)
    }

    func testEmptyListDecodes() throws {
        let list = try JSONDecoder().decode(SessionHolderList.self, from: Data(#"{"processes":[]}"#.utf8))
        XCTAssertEqual(list.processes, [])
    }

    func testStoppedDecodes() throws {
        let json = #"{"mode":"apply","stopped":[{"key":"process:5410:s","pid":5410,"name":"zsh","#
            + #""outcome":"failed","error":"operation not permitted"}]}"#
        let plan = try JSONDecoder().decode(SessionCleanupPlan.self, from: Data(json.utf8))
        XCTAssertEqual(plan.stopped, [StoppedProcess(
            key: "process:5410:s", pid: 5410, name: "zsh", outcome: "failed", error: "operation not permitted"
        )])
        let absent = try JSONDecoder().decode(SessionCleanupPlan.self, from: Data(#"{"mode":"apply"}"#.utf8))
        XCTAssertEqual(absent.stopped, [])
    }

    private func decode(_ json: String) throws -> SessionHolder {
        try JSONDecoder().decode(SessionHolder.self, from: Data(json.utf8))
    }
}

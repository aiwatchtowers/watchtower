import Foundation
import WatchtowerKit
import WatchtowerSync

extension DemoSeed {
    /// Two applied `session_close` echoes for the screenshot tour (phone session close mockup screens 4 and 5):
    /// session 17 closed with its cleanup summary, and session 15 kept, with a worktree that has uncommitted changes
    /// and a branch that is not pushed. Fed to `SessionStarter.receiveApplied` as the outbox's applied observer would.
    static func closeEchoes(now: Date) -> [ActionRequestPayload] {
        [
            closeEcho("demo-close-closed", sessionID: 17, now: now, result: [
                "outcome": .string("closed"), "summary": .string("Removed 1 worktree and 1 branch."), "kept": .array([])
            ]),
            closeEcho("demo-close-kept", sessionID: 15, now: now, result: [
                "outcome": .string("kept"), "summary": .string("Kept 2 items."),
                "kept": .array([
                    .object(["kind": .string("worktree"), "name": .string("login-crash"),
                             "reason": .string("uncommitted_changes"), "detail": .string("2 files")]),
                    .object(["kind": .string("branch"), "name": .string("fix/login-crash"),
                             "reason": .string("unpushed_commits"), "detail": .string("")])
                ])
            ])
        ]
    }

    private static func closeEcho(_ id: String, sessionID: Int64, now: Date, result: [String: JSONValue]) -> ActionRequestPayload {
        var echo = ActionRequestPayload(
            id: id, kind: .sessionClose, entityID: String(sessionID), params: [:], createdAt: now.addingTimeInterval(-20)
        )
        echo.status = .applied
        echo.result = result
        return echo
    }
}

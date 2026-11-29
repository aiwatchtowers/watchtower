import XCTest
@testable import WatchtowerCore

final class TuningChatTextsTests: XCTestCase {
    func testFigures() {
        XCTAssertEqual(TuningChatTexts.figures(.init(days: 7, sessions: 23, tasks: 7, costUSD: 41.2, perTaskUSD: 2.94, previousPerTaskUSD: 2.31)),
                       "7 days · 23 sessions · 7 tasks · $41.20 · $2.94 per task (was $2.31)")
        XCTAssertEqual(TuningChatTexts.figures(.init(days: 1, sessions: 1, tasks: 1, costUSD: 0.4)), "1 day · 1 session · 1 task · $0.40")
        XCTAssertEqual(TuningChatTexts.figures(.init(days: 7, sessions: 2, tasks: 2, costUSD: 1, perTaskUSD: 0.5)),
                       "7 days · 2 sessions · 2 tasks · $1.00 · $0.50 per task")
    }

    /// The panel's strings (spec 2026-11-28 §2.3), verbatim.
    func testSessionPanelTexts() {
        XCTAssertEqual(TuningChatTexts.title, "Tuning")
        XCTAssertEqual(TuningChatTexts.tuneHelp, "Tune prompts, skills and agent instructions in a workbench session")
        XCTAssertEqual(TuningChatTexts.openInTerminal, "Open in Terminal")
        XCTAssertEqual(TuningChatTexts.newSession, "New Tuning Session")
        XCTAssertEqual(TuningChatTexts.starting, "Starting a tuning session in this workbench folder…")
        XCTAssertEqual(TuningChatTexts.startingStatus, "Starting…")
        XCTAssertEqual(TuningChatTexts.tryAgain, "Try Again")
        XCTAssertEqual(TuningChatTexts.resume, "Resume")
        XCTAssertEqual(TuningChatTexts.startFailed("your organization doesn't allow Codex."),
                       "Couldn't start the session: your organization doesn't allow Codex.")
        XCTAssertEqual(TuningChatTexts.status(agent: "Claude Code", running: true), "Claude Code · running")
        XCTAssertEqual(TuningChatTexts.status(agent: "Codex", running: false), "Codex · not running")
    }

    func testRepoFileLines() {
        XCTAssertEqual(TuningChatTexts.awaitingCommit, "Accepted · waiting for your commit")
        XCTAssertEqual(TuningChatTexts.notCommitted, "Not committed in 30 days — not measured")
        XCTAssertEqual(TuningChatTexts.rolledBackRepoFile(path: ".claude/skills/review-pr/SKILL.md"),
                       "Rolled back · restored .claude/skills/review-pr/SKILL.md — commit it yourself")
        XCTAssertEqual(TuningChatTexts.repoDirty(path: "CLAUDE.md"),
                       "CLAUDE.md has uncommitted changes — commit or discard them, then press Accept again.")
        XCTAssertEqual(TuningChatTexts.repoNotGit,
                       "This workbench folder is not a git repository: Watchtower changes files here only where you "
                       + "can review and commit the change.")
    }

    func testWrittenFileFromTheAcceptResult() {
        let ok = #"{"ok":true,"id":9,"status":"accepted","pack_copies_updated":0,"pack_copies_drifted":0,"#
            + #""written_path":"CLAUDE.md","written_branch":"main"}"#
        XCTAssertEqual(CoachWrittenFile.parse(acceptResult: Data(ok.utf8)), CoachWrittenFile(path: "CLAUDE.md", branch: "main"))
        let other = #"{"ok":true,"id":9,"status":"accepted","written_path":"","written_branch":""}"#
        XCTAssertNil(CoachWrittenFile.parse(acceptResult: Data(other.utf8)))
        XCTAssertNil(CoachWrittenFile.parse(acceptResult: Data(#"{"ok":true}"#.utf8)))
        let pr = #"{"ok":true,"id":9,"status":"accepted","pack_copies_updated":0,"pack_copies_drifted":0,"#
            + #""written_path":"CLAUDE.md","written_branch":"coach/a1b2c3d4/proposal-9","pr_url":"https://github.com/acme/repo/pull/12"}"#
        XCTAssertEqual(CoachWrittenFile.parse(acceptResult: Data(pr.utf8)),
                       CoachWrittenFile(path: "CLAUDE.md", branch: "coach/a1b2c3d4/proposal-9",
                                        prURL: "https://github.com/acme/repo/pull/12"))
    }
}

import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

final class TerminalSessionPolicyTests: XCTestCase {
    private func make(
        _ id: Int64,
        kind: TerminalSession.Kind = .claude,
        source: TerminalSession.TitleSource = .auto,
        target: Int64? = nil,
        active: String = "2026-09-30T10:00:00Z"
    ) -> TerminalSession {
        TerminalSession(
            id: id, projectID: 1, kind: kind, title: "t\(id)", titleSource: source, targetID: target,
            folderPath: "/tmp", agentSessionID: nil, createdAt: "2026-09-30T09:00:00Z",
            lastActiveAt: active)
    }

    func testActivePrefersLastFocusedLiveClaude() {
        let s = [make(1), make(2), make(3)]
        XCTAssertEqual(TerminalSessionPolicy.activeSession(s, live: [1, 2, 3], lastFocused: [3, 1])?.id, 1)
    }

    func testActiveSkipsNonLiveAndShellInFocusOrder() {
        let s = [make(1), make(2, kind: .shell), make(3)]
        XCTAssertEqual(TerminalSessionPolicy.activeSession(s, live: [1, 2], lastFocused: [1, 2, 3])?.id, 1)
    }

    func testActiveFallsBackToMostRecentlyActive() {
        let s = [make(1, active: "2026-09-30T10:00:00Z"), make(2, active: "2026-09-30T11:00:00Z")]
        XCTAssertEqual(TerminalSessionPolicy.activeSession(s, live: [1, 2], lastFocused: [])?.id, 2)
    }

    func testActiveNilWhenNoneLive() {
        XCTAssertNil(TerminalSessionPolicy.activeSession([make(1)], live: [], lastFocused: [1]))
        XCTAssertNil(TerminalSessionPolicy.activeSession([make(1, kind: .shell)], live: [1], lastFocused: [1]))
    }

    func testPolicyPicksLiveCodexSessionAsActive() {
        let s = [make(1), make(2, kind: .codex), make(3, kind: .shell)]
        XCTAssertEqual(TerminalSessionPolicy.activeSession(s, live: [1, 2, 3], lastFocused: [1, 2, 3])?.id, 2,
                       "the newest focused agent, past a shell")
        XCTAssertEqual(TerminalSessionPolicy.activeSession(s, live: [2, 3], lastFocused: [])?.id, 2)
        XCTAssertTrue(TerminalSessionPolicy.needsTitle(make(4, kind: .codex), attempts: 0))
    }

    func testShellIsNeverAnAgent() {
        XCTAssertFalse(TerminalSession.Kind.shell.isAgent)
        XCTAssertNil(TerminalSession.Kind.shell.agent)
        XCTAssertEqual(TerminalSession.Kind.claude.agent, .claude)
        XCTAssertEqual(TerminalSession.Kind.codex.agent, .codex)
        XCTAssertNil(AgentKind(rawValue: "shell"))
        XCTAssertNil(AgentKind(rawValue: ""))
        XCTAssertNil(AgentKind(rawValue: "Codex"), "case-sensitive, like the schema CHECK")
    }

    /// The session strip's Terminal/Workchat, Report and Review (spec
    /// 2026-11-27-workbench-shell-session rule 6): never for a shell.
    func testShellStripShowsNoSessionModes() {
        XCTAssertFalse(TerminalSession.Kind.shell.showsSessionModes)
        XCTAssertTrue(TerminalSession.Kind.claude.showsSessionModes)
        XCTAssertTrue(TerminalSession.Kind.codex.showsSessionModes)
        XCTAssertTrue(TerminalSession.Kind.unsupported("future").showsSessionModes, "unchanged for an unknown kind")
    }

    func testAgentKindNamesAndSQLList() {
        XCTAssertEqual(AgentKind.allCases.map(\.displayName), ["Claude Code", "Codex", "OpenCode", "Antigravity", "Copilot"])
        XCTAssertEqual(AgentKind.allCases.map(\.displayName), AgentFixtures.rows.filter(\.session).map(\.displayName))
        XCTAssertEqual(AgentKind.sqlKinds, "(" + AgentFixtures.sessionKinds.map { "'\($0)'" }.joined(separator: ",") + ")")
        XCTAssertEqual(AgentKind.sqlKinds, "('claude','codex','opencode','agy','copilot')")
    }

    func testSessionForTargetPicksMostRecent() {
        let s = [
            make(1, target: 5, active: "2026-09-30T10:00:00Z"),
            make(2, target: 5, active: "2026-09-30T12:00:00Z"),
            make(3, target: 6, active: "2026-09-30T13:00:00Z")
        ]
        XCTAssertEqual(TerminalSessionPolicy.sessionForTarget(5, in: s)?.id, 2)
        XCTAssertNil(TerminalSessionPolicy.sessionForTarget(9, in: s))
    }

    func testSessionForTargetTieBrokenByHigherID() {
        let s = [make(1, target: 5), make(2, target: 5)]
        XCTAssertEqual(TerminalSessionPolicy.sessionForTarget(5, in: s)?.id, 2)
    }

    /// A helper that inherited its parent's target never opens for the target
    /// while another session has it, however recent the helper is.
    func testSessionForTargetPrefersItsOwnOverAHelper() {
        var helper = make(2, target: 5, active: "2026-09-30T12:00:00Z")
        helper.targetInherited = 1
        var onPurpose = make(1, target: 5, active: "2026-09-30T10:00:00Z")
        onPurpose.targetInherited = 2
        XCTAssertEqual(TerminalSessionPolicy.sessionForTarget(5, in: [onPurpose, helper])?.id, 1)
        XCTAssertEqual(TerminalSessionPolicy.sessionForTarget(5, in: [make(1, target: 5), helper])?.id, 1)
        XCTAssertEqual(TerminalSessionPolicy.sessionForTarget(5, in: [helper])?.id, 2)
    }

    func testNeedsTitleTable() {
        XCTAssertTrue(TerminalSessionPolicy.needsTitle(make(1), attempts: 0))
        XCTAssertTrue(TerminalSessionPolicy.needsTitle(make(1), attempts: 4))
        XCTAssertFalse(TerminalSessionPolicy.needsTitle(make(1), attempts: 5))
        XCTAssertFalse(TerminalSessionPolicy.needsTitle(make(1, kind: .shell), attempts: 0))
        XCTAssertFalse(TerminalSessionPolicy.needsTitle(make(1, source: .ai), attempts: 0))
        XCTAssertFalse(TerminalSessionPolicy.needsTitle(make(1, source: .user), attempts: 0))
        XCTAssertFalse(TerminalSessionPolicy.needsTitle(make(1, target: 3), attempts: 0))
        var setup = make(1)
        setup.title = TerminalSessionNaming.setupTitle
        XCTAssertFalse(TerminalSessionPolicy.needsTitle(setup, attempts: 0))
    }

    /// A setup row created before the Workbench rename keeps its old title
    /// and is never auto-retitled either.
    func testNeedsTitleSkipsALegacySetupRow() {
        var setup = make(1)
        setup.title = "Project setup"
        XCTAssertFalse(TerminalSessionPolicy.needsTitle(setup, attempts: 0))
    }
}

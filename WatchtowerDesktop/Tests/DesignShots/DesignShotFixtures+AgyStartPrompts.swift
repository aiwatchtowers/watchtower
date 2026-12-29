import SwiftUI
import WatchtowerTestSupport
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// Scene `session-start-prompts` of `docs/design/mockups/harness-agy` (spec
/// P10): a running session that has not reported yet, beside another agent's
/// at the same moment, and the header's chip. Built from the real state
/// resolution, row and chip.
@MainActor
enum AgyStartPromptsShotFixtures {
    static var shots: [DesignShot] {
        [DesignShot(name: "session-start-prompts", size: NSSize(width: 380, height: 0)) { view() }]
    }

    private static func view() -> AnyView {
        let now = Date(timeIntervalSince1970: 1_790_000_000)
        let sessions = [
            session(44, kind: .agy, title: "Fix the export"),
            session(42, kind: .codex, title: "Another agent, same moment")
        ]
        let states = sessions.map {
            SessionAgentStateRow(id: $0.id, projectID: 1, title: $0.title, agentState: nil, agentStateAt: nil,
                                 workbenchName: "acme", kind: $0.kind.rawValue)
        }
        let live: Set<Int64> = [44, 42]
        let statuses = SessionAgentStatus.resolve(
            states, liveIDs: live, startedAt: [44: now, 42: now], now: now.addingTimeInterval(10)
        )
        let rows = SessionSwitcherPresentation.rows(sessions, liveIDs: live, statuses: statuses, now: now, shortcutOrder: [])
        let actions = SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in })
        return AnyView(VStack(alignment: .leading, spacing: Spacing.medium) {
            Text("Session rows").font(.caption).foregroundStyle(.secondary)
            ForEach(rows) { TerminalSessionRow(row: $0, actions: actions) }
            Text("Header chip").font(.caption).foregroundStyle(.secondary)
            if let first = rows.first {
                SessionStatusChipLabel(state: first.state, opens: false)
            }
        }
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, alignment: .topLeading)
        .panelBackground())
    }

    private static func session(_ id: Int64, kind: AgentKind, title: String) -> TerminalSession {
        TerminalSession(id: id, projectID: 1, kind: .agent(kind), title: title, titleSource: .user,
                        folderPath: "/tmp/acme", createdAt: "2026-10-01T12:00:00Z", lastActiveAt: "2026-10-01T12:00:00Z")
    }
}

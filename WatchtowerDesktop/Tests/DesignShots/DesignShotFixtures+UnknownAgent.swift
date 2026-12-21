import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// #2850 Task 10 (spec P1): a workbench session whose kind no registry row
/// has (a newer build's "gemini") above a Codex one. The unknown row says
/// "unknown agent gemini" in the agent tag slot, in its secondary style,
/// and "Not supported by this version" for its caption.
@MainActor
enum UnknownAgentShotFixtures {
    static func rows() -> [SessionSwitcherPresentation.Row] {
        func session(_ id: Int64, kind: String, title: String) -> TerminalSession {
            TerminalSession(id: id, projectID: 1, kind: TerminalSession.Kind(rawValue: kind), title: title,
                            titleSource: .user, folderPath: "/tmp/acme", createdAt: "2026-10-01T12:00:00Z",
                            lastActiveAt: "2026-10-01T12:00:00Z")
        }
        return SessionSwitcherPresentation.rows(
            [session(44, kind: "gemini", title: "acme invoice export"),
             session(42, kind: AgentKind.codex.rawValue, title: "acme billing export")],
            liveIDs: [42], statuses: [:], now: Date(timeIntervalSince1970: 1_790_000_000), shortcutOrder: []
        )
    }

    static func sessionRows(width: CGFloat) -> AnyView {
        let actions = SessionRowActions(open: { _ in }, rename: { _ in }, delete: { _ in })
        return AnyView(VStack(alignment: .leading, spacing: Spacing.medium) {
            ForEach(rows()) { TerminalSessionRow(row: $0, actions: actions) }
        }
        .frame(width: width)
        .padding(Spacing.medium)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .panelBackground())
    }
}

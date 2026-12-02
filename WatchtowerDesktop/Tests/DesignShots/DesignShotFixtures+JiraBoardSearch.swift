import AppKit
import DesignKit
import GRDB
import SwiftUI
@testable import WatchtowerDesktop
@testable import WatchtowerCore

/// Board search and filters (spec 2026-12-01 §2), from the real views on a
/// list already loaded: Connections → Jira → Boards with a query over two
/// sites, the same page with nothing matching, and the add-site board choice
/// with a query. Sample data only (`acme`, `example`).
@MainActor
enum JiraBoardSearchShotFixtures {
    static var shots: [DesignShot] {
        [
            DesignShot(name: "jira-boards-search", size: NSSize(width: 720, height: 0)) {
                boardsPage(JiraBoardFilter(query: "plat"))
            },
            DesignShot(name: "jira-boards-no-match", size: NSSize(width: 720, height: 0)) {
                boardsPage(JiraBoardFilter(query: "zzz"))
            },
            DesignShot(name: "jira-board-choice-search", size: NSSize(width: 420, height: 420)) {
                AnyView(
                    JiraBoardChoiceView(sites: [sites[0]], boards: boards.filter { $0.accountID == 1 },
                                        filter: JiraBoardFilter(query: "pl"))
                        .padding(Spacing.page)
                        .environment(AppState.isolated())
                        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                        .background(Surface.window)
                )
            }
        ]
    }

    private static func boardsPage(_ filter: JiraBoardFilter) -> AnyView {
        AnyView(
            JiraBoardsSettingsView(boards: boards, sites: sites, filter: filter)
                .padding(Spacing.page)
                .environment(AppState.isolated())
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .detailBackground()
        )
    }

    private static let sites: [JiraAccount] = [
        site(1, name: "acme", url: "https://acme.atlassian.net"),
        site(2, name: "example", url: "https://example.atlassian.net")
    ]

    private static let boards: [JiraBoard] = [
        board(1, 10, "ACME Platform", key: "PLAT", selected: true, issues: 1204, analyzed: true),
        board(1, 11, "ACME Mobile", key: "MOB", selected: true, issues: 388, analyzed: true),
        board(1, 12, "ACME Planning", key: "PLN", selected: false, issues: 0, analyzed: false),
        board(2, 10, "Example Platform Support", key: "SUP", selected: false, issues: 0, analyzed: false),
        board(2, 11, "Example Web", key: "WEB", selected: false, issues: 0, analyzed: false)
    ]

    private static func site(_ id: Int, name: String, url: String) -> JiraAccount {
        JiraAccount(row: ["id": id, "site_name": name, "site_url": url, "enabled": true])
    }

    private static func board(
        _ accountID: Int64, _ id: Int, _ name: String, key: String, selected: Bool, issues: Int, analyzed: Bool
    ) -> JiraBoard {
        JiraBoard(
            accountID: accountID, id: id, name: name, projectKey: key, boardType: id == 11 ? "kanban" : "scrum",
            isSelected: selected, issueCount: issues, syncedAt: "", rawColumnsJSON: "", rawConfigJSON: "",
            llmProfileJSON: analyzed ? "{}" : "", workflowSummary: "", userOverridesJSON: "", configHash: "",
            profileGeneratedAt: ""
        )
    }
}

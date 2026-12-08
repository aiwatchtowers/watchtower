import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// Settings → Profile → Allowed without asking (chat workbench parity
/// mockup §4): the rules list and the empty state, over a stub CLI.
@MainActor
enum ChatToolRulesShotFixtures {
    static func section(empty: Bool) -> AnyView {
        let rules = empty ? "" : """
        {"id":1,"tool":"Bash","pattern":"git log","created_at":"2026-12-03T10:00:00Z"},
        {"id":2,"tool":"Bash","pattern":"go test","created_at":"2026-12-03T09:00:00Z"},
        {"id":3,"tool":"Edit","pattern":"~/IdeaProjects/acme","created_at":"2026-12-02T10:00:00Z"},
        {"id":4,"tool":"WebFetch","pattern":"example.com","created_at":"2026-12-01T10:00:00Z"}
        """
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"rules":[\#(rules)]}"#.utf8))
        let model = ChatToolRulesModel(service: ChatToolRulesService(runner: runner))
        return AnyView(
            Form { ChatToolRulesSection(model: model) }
                .formStyle(.grouped)
                .detailBackground())
    }
}

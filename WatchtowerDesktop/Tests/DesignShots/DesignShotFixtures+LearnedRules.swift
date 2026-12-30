import GRDB
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// Learned Rules with the Inbox section, against
/// `docs/design/mockups/quiet-start` (11) and `inbox-setup-mac` (J).
@MainActor
enum LearnedRulesShotFixtures {
    private typealias Sample = InboxSetupSample

    private static var paths: [String] = []

    static func cleanUp() {
        paths.forEach(TestDatabase.cleanup(path:))
        paths = []
    }

    static var shots: [DesignShot] {
        [
            shot("rules") { try await pane($0) },
            shot("failed") { tower in
                try await pane(tower) { vm in
                    tower.saveError = TowerWriteError(Sample.down)
                    await vm.removeInboxRule(tower.setup.rules[0])
                }
            },
            shot("changed") { tower in
                try await pane(tower) { vm in
                    let pressed = tower.setup.rules[0]
                    tower.setup.rules = [
                        Sample.tickets.saved("k2"),
                        Sample.rule("Reactions in #release", key: "k3", action: "fold", unreadable: true)
                    ]
                    tower.saveError = TowerWriteError("The rules changed meanwhile. Look again.", code: .changed)
                    await vm.removeInboxRule(pressed)
                }
            },
            shot("unreadable") { tower in
                tower.getError = TowerWriteError(TowerText.unreadableAnswer)
                return try await pane(tower)
            }
        ]
    }

    private static func shot(_ name: String, _ prepare: @escaping @MainActor (InboxSetupSample.Tower) async throws -> AnyView) -> DesignShot {
        DesignShot(name: "learned-rules-\(name)", prepare: {
            try await prepare(Sample(state: "rules", rules: [
                Sample.rule("Messages to you from Colleague A and Colleague B", key: "k1", senders: ["1:U1", "1:U2"]),
                Sample.tickets.saved("k2"),
                Sample.release.saved("k3")
            ]).tower)
        }, size: NSSize(width: 620, height: 420))
    }

    private static func pane(
        _ tower: InboxSetupSample.Tower,
        _ act: (InboxLearnedRulesViewModel) async -> Void = { _ in }
    ) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        try await pool.write { db in
            try TestDatabase.insertLearnedRule(db, scopeKey: "channel:random", weight: -0.8, source: "user_rule")
            try TestDatabase.insertLearnedRule(
                db, scopeKey: "sender:colleague-a", weight: 0.6, source: "user_rule", ruleType: "source_boost")
        }
        let vm = InboxLearnedRulesViewModel(db: pool, tower: tower)
        await vm.load()
        await vm.loadInbox()
        await act(vm)
        return AnyView(InboxLearnedRulesView(vm: vm).detailBackground())
    }
}

import Foundation
import WatchtowerCore

// The plan-usage tests' two subscriptions by name (the generated
// `PlanUsageProvider.claude`/`.codex`). Sources take the statuses keyed by
// provider, in the registry's order; these keep the tests' fixed pair readable.

extension PlansScreenPresentation {
    /// The screen over the tests' two subscriptions; nil is one not read yet.
    package init(
        claude: PlanUsageStatus?,
        codex: PlanUsageStatus?,
        errors: [PlanUsageProvider: PlansOperationError] = [:],
        refreshing: Set<PlanUsageProvider> = [],
        now: Date,
        enabled: Bool = true
    ) {
        self.init(statuses: PlansTestStatuses.of(claude: claude, codex: codex), errors: errors,
                  refreshing: refreshing, now: now, enabled: enabled)
    }
}

extension PlansPresentation {
    /// The menu-bar label over the tests' two subscriptions.
    package static func menuBar(claude: PlanUsageStatus?, codex: PlanUsageStatus?, show: Bool, now: Date) throws -> String? {
        try menuBar(PlansTestStatuses.of(claude: claude, codex: codex), show: show, now: now)
    }
}

package enum PlansTestStatuses {
    package static func of(claude: PlanUsageStatus?, codex: PlanUsageStatus?) -> [PlanUsageProvider: PlanUsageStatus] {
        [PlanUsageProvider.claude: claude, .codex: codex].compactMapValues { $0 }
    }
}

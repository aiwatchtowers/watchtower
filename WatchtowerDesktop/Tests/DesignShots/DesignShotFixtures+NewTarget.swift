import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Quiet start, part 3 (mockup screens 6 and 14): the real New Target sheet,
/// empty and with a text, and a target's Details with Brainstorm beside the
/// Intent heading, over sample targets.
@MainActor
enum NewTargetShotFixtures {
    private static var paths: [String] = []
    private static let nextStep = """
        {"title":"Ask the client which report they want to see","rationale":"The call is on Friday.",\
        "urgency":"normal","urgency_detail":"","actions":[]}
        """

    static var shots: [DesignShot] {
        [
            sheet("new-target-sheet", text: "Prepare the client demo",
                  intent: "Show the new report.\nThe call is on Friday."),
            sheet("new-target-sheet-empty", text: "", intent: ""),
            DesignShot(name: "target-details-brainstorm", prepare: { try await details(status: "todo") },
                       size: NSSize(width: 620, height: 760)),
            DesignShot(name: "target-details-done-no-brainstorm", prepare: { try await details(status: "done") },
                       size: NSSize(width: 620, height: 760))
        ]
    }

    static func cleanUp() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        paths = []
    }

    private static func sheet(_ name: String, text: String, intent: String) -> DesignShot {
        DesignShot(name: name, size: NSSize(width: 520, height: 0)) {
            let prefill = TargetPrefill(text: text, intent: intent, sourceType: "manual", sourceID: "")
            return AnyView(CreateTargetSheet(prefill: prefill, origin: .targets)
                .environment(AppState.isolated())
                .background(Surface.window))
        }
    }

    private static func details(status: String) async throws -> AnyView {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        paths.append(path)
        let appState = AppState.isolated()
        appState.databaseManager = manager
        let target = try await manager.dbPool.write { db -> Target? in
            let id = try TargetQueries.create(
                db, text: "Prepare the client demo", intent: "Show the new report.\nThe call is on Friday.",
                periodStart: "2026-08-03", periodEnd: "2026-08-03", status: status
            )
            // A stored next step: a page whose target has none asks the
            // `watchtower` CLI for one when it appears, and a shot runs no CLI.
            try db.execute(sql: "UPDATE targets SET next_step = ? WHERE id = ?", arguments: [nextStep, id])
            return try TargetQueries.fetchByID(db, id: id)
        }
        guard let target else { throw TargetNotFoundError(id: 0) }
        let viewModel = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        return AnyView(TargetDetailView(target: target, viewModel: viewModel)
            .environment(appState)
            .detailBackground())
    }
}

import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Quiet start, part 3 (mockup screens 6 and 14): the real New Target sheet,
/// empty and with a text, and a target's Details with Brainstorm beside the
/// Intent heading, over sample targets; and (screen 13) the brainstorm chat
/// while its mark is open.
@MainActor
enum NewTargetShotFixtures {
    private static var paths: [String] = []
    private static var rigs: [BrainstormFixture] = []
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
                       size: NSSize(width: 620, height: 760)),
            DesignShot(name: "target-brainstorm-open", prepare: { try await brainstorm(.asks) },
                       size: NSSize(width: 620, height: 640)),
            DesignShot(name: "target-brainstorm-proposed", prepare: { try await brainstorm(.proposes) },
                       size: NSSize(width: 620, height: 980)),
            DesignShot(name: "target-brainstorm-intent-changed", prepare: { try await brainstorm(.refused) },
                       size: NSSize(width: 620, height: 760))
        ]
    }

    static func cleanUp() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        paths = []
        rigs.forEach { $0.cleanUp() }
        rigs = []
    }

    private enum Brainstorm { case asks, proposes, refused }

    /// The real chat pane after one scripted reply; `refused` also approved
    /// its text after the Intent was changed by hand.
    private static func brainstorm(_ state: Brainstorm) async throws -> AnyView {
        ProviderCatalogFixture.seedShared()
        let rig = try BrainstormFixture(intent: "Show the new report.\nThe call is on Friday.")
        rigs.append(rig)
        let text = "Show the client the new report on their own numbers.\nDone when it opens without our help."
        var reply = "Which report do they want to see?\n\n" + BrainstormFixture.question
        if state != .asks {
            reply = try "Here is the target as I understood it.\n"
                + BrainstormFixture.block("update_intent", ["text": text])
        }
        if state == .proposes {
            reply += try "\n" + BrainstormFixture.block(
                "create_child_target", ["text": "Collect the numbers", "intent": "Last quarter, by region."])
                + "\n" + BrainstormFixture.block("update_due_date", ["due_date": "2026-08-14"], execute: true)
        }
        let chat = rig.chat(try rig.conversation(), BrainstormFixture.service([reply, "Shall I start from the Intent as it is now?"]))
        await rig.ask(chat, state == .asks ? "Prepare the client demo\n\nShow the new report." : "Enough, write it down")
        if state == .refused, let card = chat.actionCards.first {
            try rig.editIntent("Show the old report first.")
            await chat.approve(card)
            await rig.settle(chat)
        }
        return AnyView(TargetChatPane(chatVM: chat)
            .environment(AppState.isolated())
            .detailBackground())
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

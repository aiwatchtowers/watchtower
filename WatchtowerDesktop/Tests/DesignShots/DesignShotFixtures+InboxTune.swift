import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Inbox's Tune panel as mockup `final.html` §4 draws it: one owner
/// turn ("No briefs on weekends, …"), the reads it ran and its two
/// proposals — a `save_automation` of Morning brief and a
/// `propose_inbox_route` of the release status — over the real
/// `InboxTuningChat`, its turn run through the embedded-chat engine with a
/// scripted AI service. Sample data only: acme.
@MainActor
enum InboxTuneShotFixtures {
    static let ask = "No briefs on weekends, and put the release status in the release folder"
    static let answer = "Two changes. Neither applies until you Accept."

    private static var services: [ScriptedAIService] = []

    static func cleanUp() {
        services.filter { !$0.calls.isEmpty }.forEach { $0.finish() }
        services = []
    }

    /// The panel's chat over `pool`, its turn finished and its cards read.
    static func chat(_ pool: DatabasePool) async throws -> InboxTuningChat {
        ProviderCatalogFixture.seedShared()
        let ai = ScriptedAIService()
        services.append(ai)
        let center = EmbeddedChatCenter(idleTTL: 3600, clock: Date.init) { spec, gate in
            makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
        }
        // Another chat's row first, so this conversation's id is not the one
        // the list's own approval names (the Inbox list's fixture files it on 1).
        try await pool.write { db in
            try db.execute(sql: "INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('Other', 1, 1)")
        }
        let writes = ChatWrites.fake(pool)
        let conversation = try await InboxTuningChatSurface.latestOrNewConversation(dbPool: pool, writes: writes,
                                                                                    folderID: 1)
        let chat = InboxTuningChat(folderID: 1, conversation: conversation, dbPool: pool, writes: writes,
                                   center: center, decideTools: { true }, now: Date.init)
        XCTAssertTrue(chat.engine.send(ask))
        _ = await eventually { ai.calls.count == 1 && chat.engine.liveTurn != nil }
        let turn = chat.engine.liveTurn?.turnID ?? ""
        for (name, args) in [("inbox_overview", "{}"), ("inbox_presses", #"{"days":14}"#),
                             ("get_automation", #"{"slug":"morning-brief"}"#),
                             ("propose_inbox_route", "{}")] {
            ai.emit(.toolStart(ChatToolStart(turnID: turn, id: "tool-\(name)", name: name, argsJSON: args)), call: 0)
            ai.emit(.toolEnd(ChatToolEnd(turnID: turn, id: "tool-\(name)", ok: true, summary: "", sources: [])),
                    call: 0)
        }
        let conv = chat.conversationID
        try await pool.write { db in
            _ = try TestDatabase.insertAgentAction(
                db, tool: SaveAutomationCardModel.tool, argsJSON: saveArgs, reason: "Don't run on Saturday and Sunday",
                surface: InboxTuningChatSurface.surface, conversationID: conv,
                contextType: InboxTuningChatSurface.contextType, contextID: "1", turnID: turn)
            _ = try TestDatabase.insertAgentAction(
                db, tool: "propose_inbox_route", argsJSON: routeArgs,
                reason: "The status cards belong with the release",
                surface: InboxTuningChatSurface.surface, conversationID: conv,
                contextType: InboxTuningChatSurface.contextType, contextID: "1", turnID: turn)
        }
        ai.emit(.text(answer), .turnComplete(answer), .done, call: 0)
        ai.finish(call: 0)
        _ = await eventually { !chat.engine.isStreaming }
        await chat.engine.finished()
        await chat.refreshCards()
        return chat
    }

    private static let saveArgs = """
        {"name":"Morning brief","slug":"morning-brief","trigger_kind":"schedule",\
        "trigger_spec":{"schedule":"0 8 * * 1-5"},"permissions":[],"outputs":["inbox"],\
        "path":"/tmp/acme/automations/morning-brief.md","is_new":false,\
        "recipe_text":"schedule: weekdays 08:00","previous_recipe_text":"schedule: daily 08:00"}
        """

    private static let routeArgs = """
        {"automation_id":4,"folder_id":12,"reason":"The status cards belong with the release",\
        "expect_revision":7,"past_cards":6,"automation_name":"Release acme 2.0 — status",\
        "folder_title":"Release acme 2.0","folder_path":["Release acme 2.0"]}
        """
}

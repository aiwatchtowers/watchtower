import ChatUI
import GRDB
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The session's Watchman view as built (#2732, mockup `watchman-mode` §4–§7): the chat with Watchman beside the side
/// panel, Progress, and the goal-reached report. The real `WatchmanChat` over a test database holds Watchman's notes;
/// the panel's reads are fixtures. Sample data only: acme.
@MainActor
enum WatchmanSessionShotFixtures {
    private static var managers: [(DatabaseManager, String)] = []
    private static var services: [ScriptedAIService] = []
    private static var chats: [WatchmanChat] = []

    static func cleanUp() {
        chats.forEach { $0.disappeared() }
        chats = []
        services.filter { !$0.calls.isEmpty }.forEach { $0.finish() }
        services = []
        managers.forEach { TestDatabase.cleanup(path: $0.1) }
        managers = []
    }

    static var shots: [DesignShot] {
        [
            DesignShot(name: "watchman-view", prepare: { try await view(.chat) }, size: size),
            DesignShot(name: "watchman-view-files", prepare: { try await view(.files) }, size: size),
            DesignShot(name: "watchman-progress", prepare: { try await view(.progress) }, size: size),
            DesignShot(name: "watchman-goal-reached", prepare: { try await view(.reached) }, size: size)
        ] + WatchmanPanelShotFixtures.shots
    }

    private static let size = NSSize(width: 1100, height: 720)

    private enum Frame { case chat, files, progress, reached }

    nonisolated private static func date(_ text: String) -> Date { AutomationDates.parse(text) ?? .distantPast }
    private static let now = date("2026-12-10T16:05:00Z")
    private static var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .gmt
        return calendar
    }

    private static func view(_ frame: Frame) async throws -> AnyView {
        ProviderCatalogFixture.seedShared()
        let (manager, path) = try TestDatabase.createDatabaseManager()
        managers.append((manager, path))
        let pool = manager.dbPool
        let itemID = try await seed(pool, reached: frame == .reached)
        let ai = ScriptedAIService()
        services.append(ai)
        let center = EmbeddedChatCenter(idleTTL: 3600, clock: Date.init) { spec, gate in
            let engine = makeSurfaceEngine(spec, dbPool: pool, ai: ai, gate: gate)
            if frame == .files, spec.attachments, case .database(let conversationID) = spec.persistence {
                // As EmbeddedChatWiring hands it in the app: the goal chat takes files (#3001).
                engine.attachmentTray = ChatAttachmentTray(client: ComposerShotClient(), conversationID: conversationID)
            }
            return engine
        }
        let chat = WatchmanChat(targetID: 4, conversationID: 1, dbPool: pool, center: center, writes: .fake(pool),
                                decide: { _, _ in nil }, lockHeld: { _ in false })
        chat.appeared()
        chats.append(chat)
        await chat.follow()
        if frame == .files, let tray = chat.engine.chatAttachmentTray {
            await tray.attach(.path("/tmp/acme/export-dialog.png"))
            await tray.attach(.path("/tmp/acme/import-log.txt"))
            chat.engine.draft = "The import fails on this file — see the log"
        }
        let item = try await pool.read { try WatchmanJournalQueries.items($0, ids: [itemID]) }
        let snapshot = snapshot(reached: frame == .reached, items: item)
        let progress = try JSONDecoder().decode(WatchmanProgress.self, from: Data(progressJSON(reached: frame == .reached).utf8))
        let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
            read: { _ in snapshot },
            progress: { _, _, _ in .success(progress) },
            ok: { _ in nil },
            correct: { _ in },
            tick: { _ in throw CancellationError() },
            now: { now },
            calendar: utc
        ))
        await model.watch()
        if frame == .progress { model.openProgress() }
        let actions = WatchmanSessionActions(
            showTarget: { _ in }, editGoal: {}, openJournal: {}, openReport: {}, openProject: {},
            openSession: { _ in }, openChanges: { _ in }, finish: {}, newGoal: {}, inChat: { _ in nil })
        return AnyView(
            WatchmanReadyPane(model: model, chat: chat, chatFailed: false, actions: actions,
                              state: frame == .reached ? .unarmed
                                  : WatchmanArmedState(arming: .direct(since: date("2026-12-10T09:40:00Z")), ownRow: true))
                .environment(\.calendar, utc)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .detailBackground())
    }

    /// The goal's conversation, an owner turn, Watchman's answer, one decision line and — reached — the report.
    private static func seed(_ pool: DatabasePool, reached: Bool) async throws -> Int64 {
        try await pool.write { db in
            let workbench = try TestDatabase.insertWorkbench(db)
            try db.execute(sql: """
                INSERT INTO watchman_items (workbench_id, target_id, kind, ref_kind, ref_id, state, outcome, question,
                    choice, rationale, confidence, created_at, decided_at)
                VALUES (?, 4, 'ask', 'ask', 1, 'done', 'answered', 'Store the export window per workbench or global?',
                    'Per workbench', 'You split settings per workbench.', 'high',
                    '2026-12-10T14:12:00Z', '2026-12-10T14:12:00Z')
                """, arguments: [workbench])
            let item = db.lastInsertedRowID
            try db.execute(sql: """
                INSERT INTO chat_conversations (id, title, context_type, context_id, created_at, updated_at)
                VALUES (1, 'Export settings', 'watchman_goal', '4', '2026-12-10T09:40:00Z', '2026-12-10T16:05:00Z')
                """)
            var rows: [(String, String, String, String?)] = [
                ("user", "How far are we?", "2026-12-10T13:58:00Z", nil),
                ("assistant", "Two of five criteria are met. The export task is in review; the import task waits on it.",
                 "2026-12-10T13:58:30Z", "turn-1"),
                ("assistant", "Asked: per workbench or global? — Per workbench.", "2026-12-10T14:12:00Z",
                 "watchman:item:\(item)")
            ]
            if reached {
                // Go's note: the report, what is left to merge, who has the work; the key carries the hand-over's start
                // (09:40), so the card shows how long it lasted.
                rows.append(("assistant", """
                    **Goal reached:** Ship the export window

                    Left for you: `watchman/umbrella-4` holds the work; merge its pull request if it is still open.

                    The work is yours again: finish the session, or give me a new goal.
                    """, "2026-12-10T16:05:00Z", "watchman:reached:2:1:1796895600"))
            }
            for (role, text, at, key) in rows {
                try db.execute(sql: """
                    INSERT INTO chat_messages (conversation_id, role, text, created_at, client_key, turn_id)
                    VALUES (1, ?, ?, ?, ?, ?)
                    """, arguments: [role, text, date(at).timeIntervalSince1970, key?.hasPrefix("watchman:") == true ? key : nil,
                                     key?.hasPrefix("turn") == true ? key : ""])
            }
            return item
        }
    }

    private static func snapshot(reached: Bool, items: [WatchmanItem]) -> WatchmanSessionSnapshot {
        let met: WatchmanGoalPanel.Verdict = reached ? .met : .open
        let panel = WatchmanGoalPanel(
            session: 42, workbenchID: 1, targetID: 4, goal: "Export settings as one file and import them back",
            revision: 2,
            criteria: [
                .init(id: 1, text: "Export writes every setting to one JSON file", verdict: .met,
                      why: "TestExportAll passes", evidence: [.init(kind: "test", ref: "TestExportAll",
                                                                    label: "TestExportAll")]),
                .init(id: 2, text: "Import restores them on a fresh workbench", verdict: .met,
                      why: "TestImportFresh passes", evidence: [.init(kind: "test", ref: "TestImportFresh",
                                                                      label: "TestImportFresh")]),
                .init(id: 3, text: "A file from a newer version is refused with a line", verdict: met),
                .init(id: 4, text: "The guide page covers both", verdict: met),
                .init(id: 5, text: "No secret leaves in the file", verdict: reached ? .met : .notMet,
                      why: "The token field is still written")
            ],
            reachedAt: reached ? now : nil, autoMerge: "umbrella")
        return WatchmanSessionSnapshot(panel: panel, decisions: WatchmanDecisions(items: items, total: 4, new: 1))
    }

    private static func progressJSON(reached: Bool) -> String {
        let stage = reached ? "merged" : "review"
        return """
            {"target_id":4,"met":\(reached ? 5 : 2),"total":5,"merged":\(reached ? 3 : 1),"tasks":3,"running":1,
            "rounds_today":3,"decisions":4,"corrections":0,"items":[
            {"target_id":5,"title":"Export to one file","stage":"merged","blocked":false,"now":"","since_change_ns":0,
            "session_id":0,"rounds":[{"start":"2026-12-10T10:00:00Z","end":"2026-12-10T11:30:00Z"}]},
            {"target_id":6,"title":"Import on a fresh workbench","stage":"\(stage)","blocked":false,
            "now":"\(reached ? "" : "running the import tests")","since_change_ns":720000000000,"session_id":42,
            "rounds":[{"start":"2026-12-10T12:00:00Z","end":"2026-12-10T13:00:00Z","sent_back":true},
            {"start":"2026-12-10T13:10:00Z"}]},
            {"target_id":7,"title":"Guide page","stage":"\(reached ? "merged" : "plan")","blocked":false,"now":"",
            "since_change_ns":0,"session_id":0,"rounds":null}],
            "timeline":[
            {"at":"2026-12-10T11:30:00Z","kind":"merge","text":"Export to one file merged","ref":"target:5"},
            {"at":"2026-12-10T13:00:00Z","kind":"status","text":"Import on a fresh workbench: sent back","ref":"target:6"},
            {"at":"2026-12-10T14:12:00Z","kind":"watchman","text":"Per workbench or global? — Per workbench","ref":""},
            {"at":"2026-12-10T15:20:00Z","kind":"criterion","text":"Import restores them: met","ref":"criterion:2"}]}
            """
    }
}

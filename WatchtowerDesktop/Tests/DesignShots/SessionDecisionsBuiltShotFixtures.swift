import AppKit
import DesignKit
import GRDB
import SwiftUI
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The session decisions list as built (board #2640), on the mockups' rows
/// (`SessionDecisionsMockShotFixtures.rows`), for a by-eye comparison with
/// `docs/design/mockups/session-decisions/`: the Session tab's line and
/// section, a target panel's section, the workbench page and the empty
/// state. Sample data only.
@MainActor
enum SessionDecisionsBuiltShotFixtures {
    typealias Mock = SessionDecisionsMockShotFixtures

    /// The day every row was made, so a row shows its clock time.
    static let now: Date = {
        let parts = DateComponents(year: 2026, month: 12, day: 4, hour: 15)
        return Calendar.current.date(from: parts) ?? Date()
    }()

    private static let sessionIDs = ["Session 7": Int64(7), "Session 4": 4]
    private static let targetTitles = ["#2617": "Single-user lock file", "#2619": "Learn card",
                                       "#2621": "Upload retries"]

    /// The mock's rows as `session_decisions` rows, newest first.
    static var decisions: [SessionDecision] {
        Mock.rows.map(decision).sorted { $0.createdAt > $1.createdAt }
    }

    private static func decision(_ row: Mock.Row) -> SessionDecision {
        let kind: SessionDecision.DecidedBy = switch row.who {
        case .owner: .owner
        case .watchman: .watchman
        case .agent: .agent
        }
        var askID: Int64?
        var quote = ""
        switch row.source {
        case .none: break
        case let .ask(number): askID = Int64(number)
        case let .quote(words): quote = words
        }
        let targetID = row.target.flatMap { Int64($0.dropFirst()) }
        return SessionDecision(
            id: Int64(row.id), workbenchID: 1, sessionID: row.session.flatMap { sessionIDs[$0] },
            targetID: targetID, askID: askID, decidedBy: kind, decision: row.decision, why: row.why,
            ifWrong: row.ifWrong, ownerQuote: quote, createdAt: iso(row.time),
            sessionTitle: row.session, targetTitle: row.target.flatMap { targetTitles[$0] }
        )
    }

    /// "10:42" on `now`'s day, as Go stores it (UTC ISO-8601).
    private static func iso(_ time: String) -> String {
        let clock = time.split(separator: ":").compactMap { Int($0) }
        let calendar = Calendar.current
        let date = calendar.date(bySettingHour: clock[0], minute: clock[1], second: 0, of: now) ?? now
        return TimeFormattingISO.string(date)
    }

    static func counts(_ rows: [SessionDecision]) -> [SessionDecision.DecidedBy: Int] {
        Dictionary(grouping: rows, by: \.decidedBy).mapValues(\.count)
    }

    static var shots: [DesignShot] {
        [
            DesignShot(name: "session-decisions-built-session", size: NSSize(width: 640, height: 0)) {
                AnyView(BuiltShot(screen: .session))
            },
            DesignShot(name: "session-decisions-built-target", size: NSSize(width: 460, height: 0)) {
                AnyView(BuiltShot(screen: .target))
            },
            DesignShot(name: "session-decisions-built-workbench", size: NSSize(width: 760, height: 0)) {
                AnyView(BuiltShot(screen: .workbench))
            },
            DesignShot(name: "session-decisions-built-empty", size: NSSize(width: 640, height: 0)) {
                AnyView(BuiltShot(screen: .empty))
            },
            DesignShot(name: "session-decisions-built-discuss", prepare: { try await discussView() },
                       size: NSSize(width: 440, height: 620))
        ]
    }

    // MARK: - Discuss

    /// The databases the Discuss shot made, removed by `cleanUp`.
    private static var paths: [String] = []

    static func cleanUp() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        paths = []
    }

    /// The mock's decision 2 with the mock's chat stored: the explanation,
    /// the owner's follow-up and its reply, opened through the center.
    private static func discussView() async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let (writes, _) = FakeChatTower.writes(pool)
        let row = try XCTUnwrap(decisions.first { $0.id == 2 })
        try await pool.write { db in
            let bench = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            let target = try TestDatabase.insertWorkbenchTarget(db, projectID: bench, text: "Learn card")
            try db.execute(sql: """
                INSERT INTO session_decisions (id, workbench_id, target_id, decided_by, decision, why, if_wrong,
                                               created_at)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?)
                """, arguments: [row.id, bench, target, row.decidedBy.rawValue, row.decision, row.why, row.ifWrong,
                                 row.createdAt])
        }
        let read = try await pool.read { try SessionDecisionQueries.decision($0, id: 2) }
        let decision = try XCTUnwrap(read)
        let conversationID = try await SessionDecisionDiscussSurface.conversationID(
            decision: decision, dbPool: pool, writes: writes)
        try await pool.write { db in
            let start = Date().timeIntervalSince1970 - 600
            for (offset, (role, text)) in DiscussSample.messages.enumerated() {
                _ = try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: role, text: text,
                                                       createdAt: start + Double(offset))
            }
        }
        let ai = ScriptedAIService()
        let chats = EmbeddedChatCenter(gate: EmbeddedStreamGate(limit: 3)) { spec, gate in
            EmbeddedChatEngine(spec: spec,
                               store: DatabaseEmbeddedChatStore(dbPool: pool, writes: writes,
                                                                conversationID: spec.key.conversationID ?? 0),
                               aiService: ai, gate: gate)
        }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let center = SessionDecisionDiscussCenter(dbPool: pool, defaults: defaults)
        center.chats = chats
        center.chatWrites = writes
        center.configProvider = { "claude" }
        await center.open(decision.id)
        // The row as the list shows it: "ask #1801" and the target chip.
        let shown = SessionDecision(
            id: row.id, workbenchID: decision.workbenchID, sessionID: nil, targetID: 2619, askID: 1801,
            decidedBy: row.decidedBy, decision: row.decision, why: row.why, ifWrong: row.ifWrong, ownerQuote: "",
            createdAt: row.createdAt, sessionTitle: nil, targetTitle: "Learn card")
        let actions = SessionDecisionActions(openAsk: { _ in }, openTarget: { _ in })
        let pane = SessionDecisionDiscussPane(center: center, decision: shown, actions: actions) {}
        return AnyView(pane.font(.callout).detailBackground())
    }

    private enum DiscussSample {
        static let messages: [(String, String)] = [
            ("assistant", "You and the agent settled this in ask #1801. The projects tab lists every workbench, "
                + "so a Learn card that points there always has somewhere to land.\n\n"
                + "If it is wrong, a user with no workbench yet sees an empty page, and the card promises "
                + "something that is not there."),
            ("user", "What if the user has no workbench?"),
            ("assistant", "Then the tab shows its first-run empty state with a Create workbench button, so the link "
                + "is never a dead end. The risk is only the extra click.")
        ]
    }

    private struct BuiltShot: View {
        enum Screen { case session, target, workbench, empty }
        let screen: Screen

        var body: some View {
            VStack(alignment: .leading, spacing: Spacing.wide) {
                switch screen {
                case .session:
                    let rows = decisions.filter { $0.sessionID == 7 }
                    SessionDecisionsLine(total: rows.count, agent: rows.filter { $0.decidedBy == .agent }.count) {}
                    list(.session(7), rows)
                case .target:
                    list(.target(2617), decisions.filter { $0.targetID == 2617 })
                case .workbench:
                    list(.workbench(1), decisions, sessions: [
                        SessionDecisionSessionOption(id: 7, title: "Session 7"),
                        SessionDecisionSessionOption(id: 4, title: "Session 4")
                    ])
                case .empty:
                    list(.workbench(1), [])
                }
            }
            .font(.callout)
            .padding(Spacing.large)
            .frame(maxWidth: .infinity, alignment: .topLeading)
            .detailBackground()
        }

        private func list(
            _ scope: SessionDecisionScope, _ rows: [SessionDecision], sessions: [SessionDecisionSessionOption] = []
        ) -> some View {
            SessionDecisionsListContent(
                scope: scope, rows: rows, counts: counts(rows), filter: .constant(nil), sessions: sessions,
                sessionFilter: .constant(nil), actions: SessionDecisionActions(openAsk: { _ in }, openTarget: { _ in }),
                now: now
            )
        }
    }
}

/// UTC ISO-8601 without fractions, the shape Go writes `created_at` in.
private enum TimeFormattingISO {
    static func string(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.timeZone = TimeZone(identifier: "UTC")
        formatter.formatOptions = [.withInternetDateTime]
        return formatter.string(from: date)
    }
}

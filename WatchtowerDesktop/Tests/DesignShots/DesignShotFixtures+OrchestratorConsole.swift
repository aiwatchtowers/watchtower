import AppKit
import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// The project console's feed (#2731 §4.2, Task 12) on fixture data: empty,
/// busy (a turn runs, every entry kind), paused (background AI off) and a
/// held call's Confirm card. Sample data only (`acme-web`, made-up ids).
@MainActor
enum OrchestratorConsoleShotFixtures {
    private static var paths: [String] = []

    static func cleanUp() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        paths = []
    }

    static var shots: [DesignShot] {
        [
            DesignShot(name: "orchestrator-console-empty", prepare: { try await feed(.empty) },
                       size: NSSize(width: 760, height: 360)),
            DesignShot(name: "orchestrator-console-busy", prepare: { try await feed(.busy) },
                       size: NSSize(width: 760, height: 720)),
            DesignShot(name: "orchestrator-console-paused", prepare: { try await feed(.paused) },
                       size: NSSize(width: 760, height: 420)),
            DesignShot(name: "orchestrator-console-confirm", prepare: { try await feed(.confirm) },
                       size: NSSize(width: 760, height: 420))
        ]
    }

    private enum State { case empty, busy, paused, confirm }

    private static let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    nonisolated private static func date(_ text: String) -> Date { FeedStamp.parse(text)?.date ?? .distantPast }

    private static func feed(_ state: State) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        let snapshot = OrchestratorFeedViewModel.Snapshot(entries: entries(state), now: now(state), conversationID: 5)
        var deps = OrchestratorFeedViewModel.Deps.none
        deps.read = { _ in snapshot }
        deps.mergeIsSet = { state != .empty }
        deps.turnRuns = { _ in state == .busy }
        deps.backgroundPaused = { state == .paused }
        let clock: () -> Date = { date("2026-12-10T12:00:00Z") }
        let read: @Sendable () async throws -> WatchmanJournalViewModel.Snapshot = { .init(nights: [], deciding: []) }
        let journal = WatchmanJournalViewModel(read: read, now: clock, calendar: calendar)
        let still: @Sendable (Duration) async -> Void = { _ in }
        let model = OrchestratorFeedViewModel(
            workbenchID: 1, journal: journal, actions: AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner()),
            deps: deps, now: clock, calendar: calendar, sleep: still)
        await model.reload()
        model.stop()
        let composer = HStack {
            Text(state == .busy ? "Watchman is answering…" : OrchestratorFeedViewModel.composerPlaceholder)
                .foregroundStyle(.secondary)
            Spacer()
        }
        .padding(Spacing.regular)
        .background(RoundedRectangle(cornerRadius: Radius.control).stroke(Stroke.hairlineColor))
        .padding(Spacing.medium)
        let prURL: (Int) -> URL? = { URL(string: "https://example.com/acme-web/pull/\($0)") }
        return AnyView(VStack(spacing: 0) {
            ProjectConsoleFeedView(model: model, pullRequestURL: prURL) {
                Text("Who merges acme-web's pull requests? (setup card)")
                    .padding(Spacing.medium)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(RoundedRectangle(cornerRadius: Radius.container).stroke(Stroke.hairlineColor))
            }
            composer.opacity(model.composerDisabled ? 0.5 : 1)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .detailBackground())
    }

    private static let busyNow = "Billing export is in review (PR #12). Invoice PDF layout waits for your call "
        + "on the font licence. Search index is parked."

    private static func now(_ state: State) -> OrchestratorNowRow? {
        switch state {
        case .empty: nil
        case .busy, .confirm:
            OrchestratorNowRow(body: busyNow, trigger: "a session finished",
                               builtAt: date("2026-12-10T11:40:00Z"), error: nil)
        case .paused:
            OrchestratorNowRow(body: "Billing export is in review (PR #12).", trigger: "you asked",
                               builtAt: date("2026-12-10T09:10:00Z"), error: "quota reached")
        }
    }

    private static func entry(
        _ id: String,
        _ kind: OrchestratorFeedEntry.Kind,
        at: String,
        fill: (inout OrchestratorFeedEntry) -> Void
    ) -> OrchestratorFeedEntry {
        var entry = OrchestratorFeedEntry(id: id, kind: kind, at: date(at), sortKey: at + id)
        fill(&entry)
        return entry
    }

    private static func message(_ id: Int64, _ role: String, _ text: String, at: String) -> OrchestratorFeedEntry {
        entry("message-\(id)", .message, at: at) {
            $0.message = OrchestratorMessageEntry(messageID: id, role: role, text: text, status: "done", turnID: "t\(id)")
        }
    }

    private static func action(
        _ id: Int64,
        _ tool: String,
        status: String,
        result: String,
        args: String = "{}",
        reason: String = "",
        at: String,
        undo: OrchestratorActionUndo? = nil
    ) -> OrchestratorFeedEntry {
        entry("action-\(id)", .action, at: at) {
            $0.action = OrchestratorActionEntry(actionID: id, tool: tool, argsJSON: args, reason: reason, status: status,
                                                resultJSON: result, error: "", turnID: "t1", cleared: false,
                                                movedFrom: 0, undo: undo)
        }
    }

    private static func entries(_ state: State) -> [OrchestratorFeedEntry] {
        switch state {
        case .empty:
            return []
        case .paused:
            return [message(1, "user", "Where is billing?", at: "2026-12-10T09:00:00Z"),
                    message(2, "assistant", "Billing export is in review as PR #12.", at: "2026-12-10T09:00:10Z")]
        case .confirm:
            return [
                message(1, "user", "Stop the search index session, it's going nowhere.", at: "2026-12-10T11:50:00Z"),
                action(20, "stop_session", status: "pending", result: "{}", args: "{\"session_id\":63}",
                       reason: "You asked to stop the search index session.", at: "2026-12-10T11:50:05Z")
            ]
        case .busy:
            let until = "2026-12-10T12:08:00Z"
            return [
                action(10, "hand_over", status: "applied", result: "{\"line\":\"Handed #61 to Watchman\",\"session_id\":61}",
                       at: "2026-12-09T15:00:00Z", undo: OrchestratorActionUndo(kind: "hand_over", undoneAt: "")),
                message(3, "user", "Hand billing to Watchman and merge into main when green.", at: "2026-12-10T10:00:00Z"),
                action(11, "edit_setup", status: "applied",
                       result: "{\"line\":\"Changed who merges\",\"diff\":\"- you merge\\n+ merge into main\"}",
                       at: "2026-12-10T10:00:05Z", undo: OrchestratorActionUndo(kind: "setup", undoneAt: "")),
                action(12, "take_back", status: "applied",
                       result: "{\"line\":\"Took #62 back\",\"session_id\":62,\"undo_until\":\"\(until)\"}",
                       at: "2026-12-10T11:58:00Z", undo: OrchestratorActionUndo(kind: "take_back", undoneAt: "")),
                entry("watchman-61-2026-12-10", .watchman, at: "2026-12-10T10:30:00Z") {
                    $0.watchman = OrchestratorWatchmanEntry(
                        sessionID: 61, targetID: 0, sessionTitle: "Billing export", day: "2026-12-10",
                        items: [OrchestratorWatchmanItem(id: 100, source: "item", at: "2026-12-10T10:30:00Z",
                                                         kind: "check", state: "done", outcome: "answered",
                                                         question: "Round invoice totals to cents?", choice: "yes",
                                                         rationale: "Matches the ledger.", parkReason: "",
                                                         decision: "", why: "")])
                },
                entry("merge-50", .merge, at: "2026-12-10T11:00:00Z") {
                    $0.merge = OrchestratorMergeEntry(
                        itemID: 50, sessionID: 61, targetID: 0, since: "2026-12-10T11:00:00Z",
                        card: OrchestratorMergeCard(pr: 12, base: "main", branch: "feature/billing",
                                                    title: "Billing export", hasCI: true),
                        ask: "")
                },
                entry("coach-60", .coach, at: "2026-12-10T11:10:00Z") {
                    $0.coach = OrchestratorCoachEntry(proposalID: 60, title: "Run the billing tests before a PR",
                                                      why: "Two PRs failed CI on them this week.", kind: "add",
                                                      destination: "project")
                },
                message(4, "user", "What's left on invoice PDFs?", at: "2026-12-10T11:59:00Z")
            ]
        }
    }
}

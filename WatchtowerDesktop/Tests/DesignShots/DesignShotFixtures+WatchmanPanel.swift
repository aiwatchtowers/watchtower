import DesignKit
import SwiftUI
@testable import WatchtowerDesktop
import WatchtowerCore

/// The Watchman side panel's states (#1395, mockup `watchman-panel-progress`, "Option A, other states"), each at the
/// panel's narrowest, ideal and widest width side by side. Sample data only: acme.
@MainActor
enum WatchmanPanelShotFixtures {
    private enum Progress { case unread, failed, tasks([[String: Any]]) }

    @MainActor
    private struct Sample {
        let name: String
        var criteria: [WatchmanGoalPanel.Criterion] = sampleCriteria
        var progress: Progress = .tasks(sampleTasks)
        var reached = false
        var folds = WatchmanPanelFolds()
        /// More of the reply: the criteria's tasks, the groups elsewhere.
        var reply: [String: Any] = [:]
        var decisions = WatchmanDecisions()
        var height: CGFloat = 860
        var autoMerge = "umbrella"
        var mergeCap = WatchmanMergeCap.project
    }

    static let widths: [CGFloat] = [240, 300, 440]
    private static let goal: Int64 = 120
    private static let now = Date(timeIntervalSince1970: 1_796_900_000)
    private static let utc: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    static var shots: [DesignShot] {
        (states + managerStates).map { state in
            DesignShot(name: "watchman-panel-\(state.name)", prepare: { try await view(state) },
                       size: NSSize(width: 1060, height: state.height))
        } + [
            DesignShot(name: "watchman-panel-notes", size: NSSize(width: 1060, height: 260)) {
                AnyView(columns { _ in notes.padding(Spacing.regular) })
            },
            DesignShot(name: "watchman-panel-merging-menu", size: NSSize(width: 520, height: 150)) { AnyView(mergingMenu) }
        ]
    }

    private static var states: [Sample] {
        let longProof = "Settings block: the switch, the folder and the list of recordings that were sent, "
            + "seen in the running app and in the export log of the last three days"
        var long = sampleCriteria
        long[0] = criterion(1, long[0].text, .met, proof: longProof)
        long[1] = criterion(2, longProof, .met, proof: longProof)
        var notMet = sampleCriteria
        notMet[1] = criterion(2, notMet[1].text, .notMet)
        let many = (1...20).map { criterion(Int64($0), "Criterion \($0)", $0 <= 9 ? .met : $0 == 10 ? .notMet : .open) }
        var folds = WatchmanPanelFolds()
        folds.toggle(.next, goal: goal)
        folds.toggle(.merged, goal: goal)
        let quiet = tasks(["merged", "merged", "merged", "plan", "plan", "plan", "plan", "plan"])
        return [
            Sample(name: "sample"),
            Sample(name: "long-evidence", criteria: long),
            Sample(name: "loading", progress: .unread, height: 460),
            Sample(name: "failed", progress: .failed, height: 460),
            Sample(name: "no-tasks", progress: .tasks([]), height: 500),
            Sample(name: "no-criteria", criteria: []),
            Sample(name: "not-met", criteria: notMet),
            Sample(name: "many-criteria", criteria: many, height: 1300),
            Sample(name: "unfolded", progress: .tasks(quiet), folds: folds),
            Sample(name: "reached", criteria: sampleCriteria.map { criterion($0.id, $0.text, .met) },
                   progress: .tasks(tasks(Array(repeating: "merged", count: 46))), reached: true, height: 560),
            Sample(name: "300-tasks", progress: .tasks(tasks(
                Array(repeating: "merged", count: 295) + ["review", "code", "blocked", "plan", "plan"])))
        ]
    }

    private static func view(_ state: Sample) async throws -> AnyView {
        let progress: Result<WatchmanProgress, WatchmanCenter.EditProblem>? = switch state.progress {
        case .unread: nil
        case .failed: .failure(.init(line: WatchmanSessionCopy.progressUnreadable))
        case let .tasks(items): .success(try decode(items, state.reply))
        }
        let snapshot = WatchmanSessionSnapshot(
            panel: WatchmanGoalPanel(session: 42, workbenchID: 1, targetID: goal,
                                     goal: "Export recordings to the company storage", criteria: state.criteria,
                                     reachedAt: state.reached ? Date(timeIntervalSince1970: 1_796_900_000) : nil,
                                     autoMerge: state.autoMerge, mergeCap: state.mergeCap),
            decisions: state.decisions)
        let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
            read: { _ in snapshot },
            progress: { _, _, _ in progress ?? .failure(.init(line: "")) },
            ok: { _ in nil },
            correct: { _ in },
            now: { now },
            calendar: utc
        ))
        await model.load()
        if progress != nil { await model.readProgress() }
        model.folds = state.folds
        return AnyView(columns { _ in
            WatchmanSidePanel(model: model, actions: WatchmanSessionActions(), state: .unarmed)
        })
    }

    /// The same content at every width, each behind the panel's own leading hairline.
    private static func columns(@ViewBuilder _ content: @escaping (CGFloat) -> some View) -> some View {
        HStack(alignment: .top, spacing: Spacing.wide) {
            ForEach(widths, id: \.self) { width in
                content(width)
                    .frame(width: width)
                    .frame(maxHeight: .infinity, alignment: .top)
                    .overlay(alignment: .leading) {
                        Rectangle().fill(Stroke.hairlineColor).frame(width: Stroke.hairline)
                    }
                    .overlay(alignment: .trailing) {
                        Rectangle().fill(Stroke.hairlineColor).frame(width: Stroke.hairline)
                    }
            }
        }
        .padding(Spacing.large)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .detailBackground()
    }

    /// The open menu of the merging row, on a project that allows every merge (mockup `watchman-manager`, state 6).
    private static var mergingMenu: some View {
        WatchmanMergeChoices(menu: WatchmanGoalMerge(autoMerge: "all", cap: .umbrella, treeCap: .umbrella)) { _ in }
            .popoverSurface()
            .background(.regularMaterial, in: RoundedRectangle(cornerRadius: Radius.control))
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .detailBackground()
    }

    /// Rows with a second line, as a blocked task will have (#1397), and the waiting stage no task has yet.
    private static var notes: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            WatchmanPanelHeader(title: WatchmanSessionCopy.inWork(4), link: WatchmanSessionCopy.report) {}
            WatchmanPanelRow(mark: "!", tone: WatchmanMarks.stage(.needsYou).1, text: "6 · One-week trial run",
                             chip: .needsYou, note: "Delete trial-export? It is outside the project and holds old files.")
            WatchmanPanelRow(mark: "◌", tone: WatchmanMarks.stage(.waiting).1, text: "31 · Release checklist",
                             chip: .waiting, note: "Waits for #6")
            WatchmanPanelRow(mark: "●", tone: WatchmanMarks.stage(.coding).1,
                             text: "24 · Tell a paused export from a failed one", chip: .coding)
            WatchmanPanelRow(mark: "◐", tone: WatchmanMarks.stage(.review).1, text: "23 · Settings screen for exports",
                             chip: .review)
        }
    }

    // MARK: - Sample data

    private static let sampleCriteria = [
        criterion(1, "Settings block with a switch", .met, proof: "TestExportSettings"),
        criterion(2, "Setup guide for a new Mac", .open),
        criterion(3, "Choice for when storage is offline", .open),
        criterion(4, "Works over the local network", .open)
    ]

    private static func criterion(
        _ id: Int64,
        _ text: String,
        _ verdict: WatchmanGoalPanel.Verdict,
        proof: String = "TestExport"
    ) -> WatchmanGoalPanel.Criterion {
        .init(id: id, text: text, verdict: verdict,
              evidence: verdict == .met ? [.init(kind: "test", ref: "TestExport", label: proof)] : [])
    }

    /// 46 tasks: 21 merged, one blocked, three coded, one in review, 20 planned.
    private static var sampleTasks: [[String: Any]] {
        var stages = Array(repeating: "merged", count: 23) + Array(repeating: "plan", count: 23)
        stages[5] = "blocked"
        stages[22] = "review"
        (23...25).forEach { stages[$0] = "code" }
        return tasks(stages)
    }

    private static let titles = [
        6: "One-week trial run", 23: "Settings screen for exports", 24: "Tell a paused export from a failed one",
        25: "Table of sent items", 26: "Check right before each upload", 27: "Pick a storage folder",
        28: "Retry after sleep", 29: "Notify when an export starts"
    ]

    private static func tasks(_ stages: [String]) -> [[String: Any]] {
        stages.enumerated().map { index, stage in
            ["target_id": 1000 + index, "title": titles[index + 1] ?? "Export task \(index + 1)",
             "stage": stage == "blocked" ? "code" : stage, "blocked": stage == "blocked", "session_id": 0]
        }
    }

    private static func decode(_ items: [[String: Any]], _ more: [String: Any]) throws -> WatchmanProgress {
        let merged = items.count { $0["stage"] as? String == "merged" }
        let reply: [String: Any] = [
            "target_id": goal, "met": 1, "total": 4, "merged": merged, "tasks": items.count, "running": 3,
            "rounds_today": 2, "decisions": 0, "corrections": 0, "items": items, "timeline": [[String: Any]]()
        ]
        return try JSONDecoder().decode(WatchmanProgress.self, from: JSONSerialization.data(
            withJSONObject: reply.merging(more) { _, new in new }))
    }
}

// MARK: - The states of the mockup `watchman-manager`

extension WatchmanPanelShotFixtures {
    private static func ago(_ minutes: Double) -> String {
        ISO8601DateFormatter().string(from: now.addingTimeInterval(-minutes * 60))
    }

    private static let doneWhen = ["Settings block with a switch", "Setup guide for a new Mac", "Works over the local network"]

    private static func doneWhen(_ verdicts: [WatchmanGoalPanel.Verdict], why: String = "") -> [WatchmanGoalPanel.Criterion] {
        zip(doneWhen, verdicts).enumerated().map { index, pair in
            .init(id: Int64(index + 1), text: pair.0, verdict: pair.1, why: pair.1 == .met ? "" : why)
        }
    }

    private static func waits(
        _ id: Int,
        _ merged: Int,
        _ tasks: Int,
        on open: [Int] = [],
        judged: Bool = false,
        uncheckable: Bool = false
    ) -> [String: Any] {
        ["id": id, "merged": merged, "tasks": tasks, "waits_for": open.map { 999 + $0 }, "judged_after_merge": judged,
         "uncheckable": uncheckable]
    }

    /// Ten tasks: six merged, 7 coded, 8 in review, two planned; `more` adds to task 7.
    private static func ten(_ more: [String: Any] = [:]) -> [[String: Any]] {
        var items = tasks(Array(repeating: "merged", count: 6) + ["code", "review", "plan", "plan"])
        for (index, title) in [6: "Start the export from the menu", 7: "Table of sent items", 8: "Docs and guide"] {
            items[index]["title"] = title
        }
        items[6].merge(more) { _, new in new }
        return items
    }

    private static func line(_ state: String, _ reason: String) -> [String: Any] {
        ["line": ["message_id": 1, "session_id": 12, "state": state, "reason": reason, "queued_at": ago(11)] as [String: Any]]
    }

    private static func run(_ minutes: Double) -> [String: Any] { ["now": "Running tests", "now_since": ago(minutes)] }

    private static var decided: WatchmanDecisions {
        let mine = SessionDecision(
            id: 1, workbenchID: 1, sessionID: nil, targetID: goal, askID: nil, decidedBy: .owner,
            decision: "do all tasks, keep task 8", why: "", ifWrong: "", ownerQuote: "do them all but keep 8",
            createdAt: ago(29), sessionTitle: nil, targetTitle: nil
        )
        let questions = ["Spec: export settings", "Design: export settings", "Plan: export settings"]
        let items = questions.enumerated().map { index, question -> WatchmanItem in
            let made: Date = now.addingTimeInterval(TimeInterval(-3_600 * (index + 10)))
            return WatchmanItem(id: Int64(index + 1), kind: "ask", question: question, choice: "Approve",
                                unsure: index > 0, createdAt: made)
        }
        return WatchmanDecisions(items: items, total: 4, new: 2, owner: [mine])
    }

    private static var managerStates: [Sample] {
        let waiting: [String: Any] = ["criteria": [waits(1, 3, 4, on: [7]), waits(2, 0, 2, on: [8, 9]), waits(3, 2, 2)]]
        let lastOpen = doneWhen([.met, .met, .open], why: "no test runs over the local network")
        let allMerged = tasks(Array(repeating: "merged", count: 10))
        let group: [String: Any] = ["target_id": 88, "title": "Export pipeline", "open_leaves": 22, "clean": true]
        let moved: [String] = Array(repeating: "merged", count: 3) + ["code", "code"] + Array(repeating: "plan", count: 17)
        let next: [String: Any] = ["criteria": [waits(2, 2, 3, on: [8]), waits(3, 1, 2, on: [9])]]
        let notMet: [String: Any] = ["criteria": [waits(3, 1, 2, on: [9])]]
        let rewrite: [String: Any] = ["criteria": [waits(3, 2, 2, judged: true, uncheckable: true)], "held_by_rewrite": true]
        let notShown: [String: Any] = ["criteria": [waits(3, 2, 2, judged: true)]]
        var longCall = run(130)
        longCall["long_call"] = true
        let stalled: [String: Any] = ["stalled": true, "stalled_since": ago(12), "restarted_at": ago(10)]
        let rootLine: [String: Any] = ["root_line": line("queued", "agent_busy")["line"] ?? [:]]
        return [
            Sample(name: "manager", criteria: doneWhen([.met, .open, .open]), progress: .tasks(ten(run(14))),
                   reply: next, decisions: decided),
            Sample(name: "manager-elsewhere", criteria: doneWhen([.open, .open, .open]), progress: .tasks([]),
                   reply: ["elsewhere": [group]], height: 560),
            Sample(name: "manager-moved", criteria: [], progress: .tasks(tasks(moved)), height: 560),
            Sample(name: "manager-waits", criteria: doneWhen([.open, .open, .open]), progress: .tasks(ten()), reply: waiting),
            Sample(name: "manager-not-met",
                   criteria: doneWhen([.met, .notMet, .open], why: "The guide has no step for a second Mac"),
                   progress: .tasks(ten()), reply: notMet),
            Sample(name: "manager-rewrite", criteria: lastOpen, progress: .tasks(allMerged),
                   reply: rewrite, height: 500),
            Sample(name: "manager-not-shown", criteria: lastOpen, progress: .tasks(allMerged),
                   reply: notShown, height: 500),
            Sample(name: "manager-long-call", criteria: [], progress: .tasks(ten(longCall)), height: 560),
            Sample(name: "manager-stalled", criteria: [], progress: .tasks(ten(stalled)), height: 560),
            Sample(name: "manager-line-waits", criteria: [], progress: .tasks(ten(line("queued", "agent_busy"))), height: 560),
            Sample(name: "manager-line-failed", criteria: [], progress: .tasks(ten(line("failed", "not_found"))), height: 560),
            Sample(name: "manager-root-line", criteria: [], progress: .tasks(ten()), reply: rootLine, height: 560),
            Sample(name: "manager-merging", criteria: [], progress: .tasks([]), height: 460, autoMerge: "all", mergeCap: .umbrella)
        ]
    }
}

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
        var height: CGFloat = 860
    }

    static let widths: [CGFloat] = [240, 300, 440]
    private static let goal: Int64 = 120

    static var shots: [DesignShot] {
        states.map { state in
            DesignShot(name: "watchman-panel-\(state.name)", prepare: { try await view(state) },
                       size: NSSize(width: 1060, height: state.height))
        } + [
            DesignShot(name: "watchman-panel-notes", size: NSSize(width: 1060, height: 260)) {
                AnyView(columns { _ in notes.padding(Spacing.regular) })
            }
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
        case let .tasks(items): .success(try decode(items))
        }
        let snapshot = WatchmanSessionSnapshot(
            panel: WatchmanGoalPanel(session: 42, workbenchID: 1, targetID: goal,
                                     goal: "Export recordings to the company storage", criteria: state.criteria,
                                     reachedAt: state.reached ? Date(timeIntervalSince1970: 1_796_900_000) : nil,
                                     autoMerge: "umbrella"),
            decisions: WatchmanDecisions())
        let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
            read: { _ in snapshot },
            progress: { _, _, _ in progress ?? .failure(.init(line: "")) },
            ok: { _ in nil },
            correct: { _ in }
        ))
        await model.load()
        if progress != nil { await model.readProgress() }
        return AnyView(columns { _ in
            WatchmanSidePanel(model: model, actions: WatchmanSessionActions(), state: .unarmed, folds: state.folds)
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

    private static func decode(_ items: [[String: Any]]) throws -> WatchmanProgress {
        let merged = items.count { $0["stage"] as? String == "merged" }
        let reply: [String: Any] = [
            "target_id": goal, "met": 1, "total": 4, "merged": merged, "tasks": items.count, "running": 3,
            "rounds_today": 2, "decisions": 0, "corrections": 0, "items": items, "timeline": [[String: Any]]()
        ]
        return try JSONDecoder().decode(WatchmanProgress.self, from: JSONSerialization.data(withJSONObject: reply))
    }
}

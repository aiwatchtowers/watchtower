import SwiftUI
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The coach v2 Accepted edits rows (#2594): an edit judged on its own
/// signal with the workbench-wide metric as context, a v2 edit with no
/// effect and a cut, an edit the coach cannot count (the hollow dot), and a
/// row decided before v2 (its label). Rendered in the real
/// `CoachAcceptedLogView`; data is synthetic.
@MainActor
enum CoachSignalsShotFixtures {
    private static var centers: [CoachCenter] = []

    static func cleanUp() {
        centers.forEach { $0.stop() }
        centers = []
    }

    static var shots: [DesignShot] {
        [DesignShot(name: "coach-signals-accepted", size: NSSize(width: 900, height: 360)) { screen() }]
    }

    nonisolated static func proposal(
        _ id: Int64,
        title: String,
        verdict: String,
        numbers: (Double?, Double?),
        signal: String = "",
        signalArg: String = "",
        context: (Double?, Double?) = (nil, nil)
    ) -> CoachProposal {
        var p = CoachProposal(
            id: id, title: title, why: "The agent re-ran the same test command in 5 sessions.",
            destination: "session", workbenchID: 3, promptID: "", kind: "add", metric: "corrections",
            before: "", after: "Run the narrowest test first.", evidence: [], sources: 5, status: "accepted",
            createdAt: "2026-11-0\(id % 9 + 1)T09:00:00Z", decidedAt: "2026-11-0\(id % 9 + 1)T10:00:00Z",
            baseline: numbers.0, verdict: verdict, verdictValue: numbers.1, verdictAt: nil, revertsID: 0, budget: 0)
        p.signal = signal
        p.signalArg = signalArg
        p.contextBaseline = context.0
        p.contextValue = context.1
        return p
    }

    /// The four rows, newest first.
    static var acceptedRows: [CoachProposal] {
        [
            proposal(34, title: "Run the narrowest test first", verdict: "works", numbers: (2.4, 1.1),
                     signal: "repeat_runs", context: (2.1, 1.8)),
            proposal(33, title: "Ask before running git push", verdict: "no_effect", numbers: (0.04, 0.05),
                     signal: "denied", signalArg: "git", context: (2.1, 2.2)),
            proposal(32, title: "Write in short paragraphs", verdict: "not_measured", numbers: (nil, nil),
                     signal: "none"),
            proposal(31, title: "Name the spec's non-goals", verdict: "no_effect", numbers: (2.4, 2.3))
        ]
    }

    /// The open cut of row 33, so its line says a cut is proposed.
    nonisolated static var cut: CoachProposal {
        CoachProposal(
            id: 35, title: "Remove: Ask before running git push", why: "No effect in 14 days.",
            destination: "session", workbenchID: 3, promptID: "", kind: "remove", metric: "corrections",
            before: "Ask before running git push.", after: "", evidence: [], sources: 1, status: "open",
            createdAt: "2026-11-09T09:00:00Z", decidedAt: nil, baseline: nil, verdict: "",
            verdictValue: nil, verdictAt: nil, revertsID: 33, budget: 0)
    }

    private static func screen() -> AnyView {
        let coach = CoachCenter(runner: Runner(), interval: .seconds(3600))
        centers.append(coach)
        return AnyView(CoachAcceptedLogView(accepted: acceptedRows, open: [cut], coach: coach) { _ in }
            .padding(Spacing.page)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .detailBackground())
    }

    private final class Runner: CLIRunnerProtocol, @unchecked Sendable {
        func run(args: [String]) async throws -> Data {
            args.dropFirst().first == "sync-prs"
                ? Data(#"{"ok":true,"changed":0,"sync_error":"","sync_code":""}"#.utf8)
                : Data(#"{"ok":true,"proposals":[]}"#.utf8)
        }

        func run(args: [String], timeout: TimeInterval) async throws -> Data { try await run(args: args) }
        func run(args: [String], stdin: Data) async throws -> Data { try await run(args: args) }
    }
}

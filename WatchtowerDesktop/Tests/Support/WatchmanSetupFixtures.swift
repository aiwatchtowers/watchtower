import Foundation
import WatchtowerCore

/// `watchman settings get --json` replies and database rows of acme-web
/// (workbench 1), shared by the setup model's tests and the design shots.
package enum WatchmanSetupFixtures {
    package static let lastProjectHint = "Pre-filled from your last project. Skip it and the first hand-over asks. "
        + "Anything else — tell it in the chat below."
    package static let firstHint = "Skip it and the first hand-over asks. Anything else — tell it in the chat below."
    package static let armedHint = "Now: Watchman merges everything, as before. Pick another and Save to change it."

    /// Watchman approves all three, stored: no review row is asked.
    package static let allWatchman: [WatchmanReviewDoc: WatchmanReviewer] = [.design: .watchman, .spec: .watchman,
                                                                             .plan: .watchman]
    /// The mockup's pick: design and spec are the owner's.
    package static let mockupReviews: [WatchmanReviewDoc: WatchmanReviewer] = [.design: .me, .spec: .me, .plan: .watchman]
    package static let reviewLastHint = "Pre-filled from your last project."
    package static let reviewArmedHint = "Now: Watchman approves all three, as before."
    package static let reviewFirstHint = "All three are yours until you change them."

    /// `reviews`: the approvers the project stored; any other reads
    /// `watchman` with source `default`, as Go prints it.
    package static func settings(
        workbench: Int64 = 1,
        autoMerge: String = "all",
        source: String = "default",
        armed: Bool = false,
        preFill: String = "umbrella",
        hint: String = lastProjectHint,
        learningLine: String? = nil,
        reviews: [WatchmanReviewDoc: WatchmanReviewer] = allWatchman,
        reviewPreFill: [WatchmanReviewDoc: WatchmanReviewer] = mockupReviews,
        reviewHint: String? = nil,
        checkinEvery: String = "2h",
        checkinSource: String = "default"
    ) -> String {
        let learning = learningLine.map { #", "learning_line": "\#($0)""# } ?? ""
        let docs = WatchmanReviewDoc.allCases
        let inForce = docs.map { #""\#($0.rawValue)": "\#((reviews[$0] ?? .watchman).rawValue)""# }
        let sources = docs.map { #""\#($0.key)": "\#(reviews[$0] == nil ? "default" : "project")""# }
        let filled = docs.map { #""\#($0.rawValue)": "\#((reviewPreFill[$0] ?? .me).rawValue)""# }
        let why = reviewHint ?? (reviews.count == docs.count ? "" : reviewLastHint)
        return """
            {"workbench_id": \(workbench), "auto_merge": "\(autoMerge)", "checkin_every": "\(checkinEvery)",
             "sources": {"auto_merge": "\(source)", \(sources.joined(separator: ", ")), "checkin_every": "\(checkinSource)"},
             "last_saved": {"auto_merge": ""}, "armed": \(armed),
             "pre_fill": {"auto_merge": "\(preFill)", "hint": "\(hint)"},
             "reviews": {\(inForce.joined(separator: ", "))},
             "review_pre_fill": {\(filled.joined(separator: ", ")), "hint": "\(why)"}\(learning)}
            """
    }

    /// Sessions were handed over before the settings existed.
    package static let armed = settings(armed: true, preFill: "all", hint: armedHint)

    package static func rows(
        name: String = "acme-web",
        autoMerge: String? = nil,
        goal: String = "",
        limits: [WatchmanProjectLimit] = [limit],
        reviews: [WatchmanReviewDoc: WatchmanReviewer] = allWatchman,
        checkinEvery: String? = nil
    ) -> WatchmanProjectRows {
        WatchmanProjectRows(name: name, autoMerge: autoMerge, goal: goal, limits: limits, reviews: reviews,
                            checkinEvery: checkinEvery)
    }

    package static let limit = WatchmanProjectLimit(
        id: 4, kind: "command", pattern: "terraform apply", createdAt: "2026-12-09T12:00:00Z", addedVia: "chat")

    /// A model that has read `rows` and `settings`.
    @MainActor
    package static func model(
        rows: WatchmanProjectRows?, settings: String, runner: ScriptedSetupRunner? = nil
    ) async -> WatchmanProjectSetupModel {
        let runner = runner ?? ScriptedSetupRunner(settings: settings)
        let model = WatchmanProjectSetupModel(workbenchID: 1, runner: runner) { _ in rows }
        await model.load()
        return model
    }
}

/// `watchman settings|limits|merged` with scripted results. A verb (`get`,
/// `set`, `remove`, `merged`) can be held until `release`.
package final class ScriptedSetupRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private let signal = StateSignal()
    private var calls: [[String]] = []
    private var held: Set<String> = []
    private var results: [String: Result<CLICapturedResult, Error>]

    package init(settings: String) {
        results = ["get": .success(CLICapturedResult(stdout: Data(settings.utf8), exitCode: 0))]
    }

    package var invocations: [[String]] { lock.withLock { calls } }
    package func calls(_ verb: String) -> [[String]] { invocations.filter { Self.verb($0) == verb } }

    package func succeed(_ verb: String, stdout: String = "", stderr: String = "") {
        set(verb, .success(CLICapturedResult(stdout: Data(stdout.utf8), exitCode: 0, stderr: stderr)))
    }
    package func fail(_ verb: String, stderr: String, code: Int32 = 1) {
        set(verb, .success(CLICapturedResult(stdout: Data(), exitCode: code, stderr: stderr)))
    }
    package func fail(_ verb: String, _ error: Error) { set(verb, .failure(error)) }
    private func set(_ verb: String, _ result: Result<CLICapturedResult, Error>) {
        lock.withLock { results[verb] = result }
    }

    package func hold(_ verb: String) { lock.withLock { _ = held.insert(verb) } }
    package func release(_ verb: String) {
        lock.withLock { _ = held.remove(verb) }
        signal.changed()
    }
    package func untilCalled(_ verb: String, times: Int = 1) async {
        await signal.until { [self] in calls(verb).count >= times }
    }

    private static func verb(_ args: [String]) -> String {
        args.first { ["get", "set", "remove", "merged"].contains($0) } ?? ""
    }

    package func capture(args: [String], timeout _: TimeInterval) async throws -> CLICapturedResult {
        let verb = Self.verb(args)
        // The answer is taken when the call starts: a held one is stale.
        let result = lock.withLock { () -> Result<CLICapturedResult, Error> in
            calls.append(args)
            return results[verb] ?? .success(CLICapturedResult(stdout: Data(), exitCode: 0))
        }
        signal.changed()
        await signal.until { [self] in lock.withLock { !held.contains(verb) } }
        try Task.checkCancellation()
        return try result.get()
    }

    package func run(args: [String]) async throws -> Data {
        let result = try await capture(args: args, timeout: 0)
        guard result.exitCode == 0 else { throw CLIRunnerError.nonZeroExit(code: result.exitCode, stderr: result.stderr) }
        return result.stdout
    }
}

import Foundation
import GRDB
import WatchtowerCore
@testable import WatchtowerDesktop

/// A features CLI whose list follows its own switches and whose dry run
/// answers from a dependency table, as `watchtower features` does.
final class FeaturesCLI: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var on: [String: Bool]
    private var recorded: [[String]] = []
    private var failing: [String: String] = [:]
    private var duringDisable: (@Sendable (String) async -> Void)?
    private var afterList: (@Sendable () async -> Void)?

    static let titles = [
        "slack-digests": "Slack Digests", "stream-digests": "Stream Digests", "tracks": "Tracks",
        "people-cards": "People Cards", "ideas": "Ideas & Decisions", "briefing": "Daily Briefing",
        "day-plan": "Day Plan", "memory": "Memory", "secretary-inbox": "Attention detection"
    ]
    /// `FeedsInto` of `internal/features/registry.go`.
    static let feeds = [
        "slack-digests": ["tracks", "people-cards", "ideas", "briefing"],
        "stream-digests": ["ideas", "secretary-inbox"],
        "secretary-inbox": ["briefing"], "tracks": ["briefing", "memory"],
        "people-cards": ["briefing", "day-plan"], "memory": ["briefing", "day-plan"], "briefing": ["day-plan"]
    ]
    /// The registry's order, in which the dry run lists them.
    static let order = [
        "secretary-inbox", "slack-digests", "stream-digests", "tracks", "people-cards", "ideas", "memory",
        "briefing", "day-plan"
    ]

    init(off: Set<String> = []) {
        on = Self.titles.mapValues { _ in true }
        for id in off { on[id] = false }
    }

    /// Every switch that was turned, in order: "disable tracks".
    var switches: [String] {
        lock.withLock { recorded.filter { $0.count == 3 && $0[1] != "list" }.map { "\($0[1]) \($0[2])" } }
    }
    func isOn(_ id: String) -> Bool { lock.withLock { on[id] == true } }
    /// `key`: a feature id for its switch, "list" or "dry-run" for a read; nil works again.
    func fail(_ key: String, _ reason: String?) { lock.withLock { failing[key] = reason } }
    func onDisable(_ hook: @escaping @Sendable (String) async -> Void) { lock.withLock { duringDisable = hook } }

    /// Runs once, after the next list was read and before it is returned: a list that is on its way.
    func afterNextList(_ hook: @escaping @Sendable () async -> Void) { lock.withLock { afterList = hook } }
    /// How many lists were asked for.
    var listCount: Int { lock.withLock { recorded.filter { $0[1] == "list" }.count } }

    func run(args: [String]) async throws -> Data {
        let isDryRun = args.contains("--dry-run")
        let hook: (@Sendable (String) async -> Void)? = try lock.withLock {
            recorded.append(args)
            let key = isDryRun ? "dry-run" : args[1] == "list" ? "list" : args[2]
            if let reason = failing[key] { throw CLIRunnerError.nonZeroExit(code: 1, stderr: reason) }
            if args[1] != "list", !isDryRun { on[args[2]] = args[1] == "enable" }
            return args[1] == "disable" && !isDryRun ? duringDisable : nil
        }
        if let hook { await hook(args[2]) }
        let (answer, late) = try lock.withLock {
            defer { if args[1] == "list" { afterList = nil } }
            return (try isDryRun ? dependentsJSON(args[2]) : listJSON(), args[1] == "list" ? afterList : nil)
        }
        if let late { await late() }
        return answer
    }

    private func dependentsJSON(_ id: String) throws -> Data {
        var reached: Set<String> = []
        var queue = Self.feeds[id] ?? []
        while let next = queue.popLast() {
            guard on[next] == true, next != id, reached.insert(next).inserted else { continue }
            queue += Self.feeds[next] ?? []
        }
        let rows = Self.order.filter(reached.contains)
            .map { ["id": $0, "title": Self.titles[$0] ?? $0] }
        return try JSONSerialization.data(withJSONObject: ["feature": id, "dependents": rows])
    }

    private func listJSON() throws -> Data {
        let rows: [[String: Any]] = on.keys.sorted().map { id in
            ["id": id, "title": Self.titles[id] ?? id, "description": "", "tagline": "", "benefits": [String](),
             "icon": "", "state": on[id] == true ? "enabled" : "disabled", "core": false, "parent": "",
             "config_key": "", "cost": "light", "feeds_into": [String](), "sub_toggles": [String]()]
        }
        return try JSONSerialization.data(withJSONObject: ["features": rows])
    }
}

/// The store's four reads and its doors, set per test.
@MainActor
final class ModuleWorld {
    var featuresRead = true
    var sourcesRead = true
    var readinessRead = true
    var connected = ConnectedSources.none
    var policy = ManagedPolicy.none
    var ai = BackgroundAIConsent.State.allowedByOwner
    var boards = true
    var restartError: Error?
    var restarts = 0
    var opened: [ModuleStep] = []
    var left: [ModuleID] = []
    var blocker: String?
    let cli: FeaturesCLI
    let manager: FeatureManagerService
    init(_ cli: FeaturesCLI) {
        self.cli = cli
        manager = FeatureManagerService(runner: cli)
    }

    var inputs: ReadinessInputs? {
        guard readinessRead else { return nil }
        return ReadinessInputs(
            now: Date(timeIntervalSince1970: 0), disabledFeatureIDs: manager.savedDisabledFeatureIDs, connected: connected,
            daemonRunning: true, daemonNotRunningSince: nil, syncProgress: nil, lastSyncTime: nil, latestRuns: [:],
            contentPresent: [], stamps: ReadinessStamps(), briefingHour: 8, pollIntervalMinutes: 15,
            runningBackfillStarts: [], memoryHasRun: false, backfillOff: false, jiraBoardsSelected: boards,
            slackLiveOnly: false, backgroundAI: ai)
    }

    func store(_ pool: DatabasePool, at: Int64 = 100) -> ModuleStateStore {
        let store = ModuleStateStore(manager: manager, environment: ModuleStateStore.Environment(
            featuresRead: { self.featuresRead }, sourcesRead: { self.sourcesRead }, inputs: { self.inputs },
            policy: { self.policy },
            turnOn: { ids in
                await self.manager.enableNow(ids) {}
                return self.manager.loadError
            },
            restart: {
                self.restarts += 1
                if let error = self.restartError { throw error }
            },
            open: { step, _ in self.opened.append(step) },
            removalBlocker: { _ in self.blocker },
            onRemoved: { self.left.append($0.id) },
            now: { Date(timeIntervalSince1970: TimeInterval(at)) }))
        manager.onDisabledChanged = { [weak store] _ in store?.featuresListLoaded() }
        store.start(pool: pool)
        return store
    }
}

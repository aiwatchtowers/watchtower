import Foundation
import GRDB
import Observation
import WatchtowerCore

/// The non-DB inputs of `FeatureReadiness`, injectable for tests.
@MainActor
protocol ReadinessEnvironment: AnyObject {
    var now: Date { get }
    var daemonRunning: Bool { get }
    /// `DaemonManager.notRunningSince`.
    var daemonNotRunningSince: Date? { get }
    var syncProgress: SyncProgress? { get }
    /// When the last Slack sync finished (`last_sync.json`); nil before the first.
    var lastSyncTime: Date? { get }
    var disabledFeatureIDs: Set<String> { get }
    var connected: ConnectedSources { get }
    var briefingHour: Int { get }
    /// `sync.poll_interval` as written in config.yaml ("15m").
    var pollInterval: String? { get }
    /// `sync.backfill_days` as written in config.yaml; nil = unset (Go's
    /// default, 30, so the backfill is on).
    var backfillDays: Int? { get }
    /// The background AI consent (`AppState.backgroundAI`, #1886).
    var backgroundAI: BackgroundAIConsent.State { get }
    /// A stamp file in the active workspace directory; missing or garbage → nil.
    func stamp(_ fileName: String) -> Date?
}

/// Live feature readiness, app-wide so a reading survives tab switches. It
/// re-evaluates on a GRDB observation of the content tables and
/// `pipeline_runs` (this process' writes), on any change of the observable
/// inputs the environment reads (the daemon's status poll, the feature/source
/// visibility store), and on a 30 s tick that re-reads the DB — the daemon
/// writes those tables from another process, which a ValueObservation never
/// sees — and rolls scheduled times over.
@MainActor
@Observable
final class ReadinessCenter {
    /// Empty until the first evaluation, which waits for the first DB read.
    private(set) var readiness: [ReadinessFeature: Readiness] = [:]
    /// The briefing hour the last evaluation read, for the empty states' "at
    /// or after HH:00" of the brief and the day plan (Go's
    /// `config.DefaultBriefingHour` until then).
    private(set) var briefingHour = 8
    /// Today's brief was already made, there or not
    /// (`FeatureReadiness.briefMadeToday`), for Home's line.
    private(set) var briefMadeToday = false
    /// The daemon has been down past `FeatureReadiness.daemonDownGrace`:
    /// the app-wide banner's Start shows. Follows the status poll and the tick.
    private(set) var daemonDown = false
    /// What an evaluation read, for `ModuleStateStore`; nil until the first
    /// one and after `stop()`. Replaced only when something a module needs
    /// changed (`isSameForModules`), so a view that follows a module is not
    /// redrawn by the clock or a sync's progress: the other fields may be old.
    private(set) var inputs: ReadinessInputs?

    /// The daemon's throttle stamps read here, a subset of
    /// `DaemonStampFiles.names`.
    static let stampFiles = ["last_people.txt", "last_briefing.txt", "last_ideas.txt", "last_streams.txt"]

    struct DBSnapshot: Equatable, Sendable {
        var contentPresent: Set<ReadinessFeature>
        var latestRuns: [String: RunSnapshot]
        /// `history_backfill` is outside the observed region (only the daemon
        /// writes it), so the tick's re-read picks its changes up.
        var runningBackfillStarts: [Date]
        var memoryHasRun: Bool
        var jiraBoardsSelected: Bool
        /// The Slack Live verdicts behind `ReadinessInputs.slackLiveOnly`.
        var slackLiveVerdicts: [String]
        /// What the clearing of the Inbox left for the brief's gate.
        var cleared: ClearedInbox?
        /// Which modules made something; nil when that read failed, which
        /// leaves the rest of the snapshot standing.
        var modulesWithOutput: Set<ModuleID>?
    }

    @ObservationIgnored private let environment: any ReadinessEnvironment
    @ObservationIgnored private let tickInterval: Duration
    @ObservationIgnored private var snapshot: DBSnapshot?
    /// The pool `start` reads, for `rereadDatabase()`.
    @ObservationIgnored private var pool: DatabasePool?
    @ObservationIgnored private var observationTask: Task<Void, Never>?
    @ObservationIgnored private var tickTask: Task<Void, Never>?
    /// Called when a read finds the Slack Live verdicts changed (a chat or an
    /// automation wrote `slack_live_status`): the sidebar's sources re-read,
    /// so Catch-Up and Statistics follow the same Live the readiness does.
    @ObservationIgnored var onSlackLiveChange: (@MainActor () async -> Void)?
    /// Called after every read that found out which modules have output, a
    /// read that found no change included: a mark that failed to be written
    /// is tried again on the next tick.
    @ObservationIgnored var onModuleOutputs: (@MainActor (Set<ModuleID>) async -> Void)?
    /// The tick's wait between re-reads; tests replace it to tick by hand.
    @ObservationIgnored var tickSleep: @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// Bumped by `start`/`stop`: a value from an earlier observation is dropped.
    @ObservationIgnored private var generation = 0
    /// Bumped by every `refresh`: only the newest input tracking may trigger
    /// another one, so registrations don't pile up.
    @ObservationIgnored private var trackingToken = 0

    init(environment: any ReadinessEnvironment, tickInterval: Duration = .seconds(30)) {
        self.environment = environment
        self.tickInterval = tickInterval
    }

    /// Observes the content tables that exist in this DB (a table missing
    /// mid-migration is left out of the region, and reads as no content) and
    /// starts the tick. A second call restarts both.
    func start(pool: DatabasePool) {
        stop()
        self.pool = pool
        let current = generation
        observationTask = Task { [weak self] in
            do {
                let tables = try await pool.read { db in
                    try Set(String.fetchAll(db, sql: "SELECT name FROM sqlite_master WHERE type = 'table'"))
                }
                let observed = Set(ReadinessQueries.observedTables + ModuleStateQueries.outputTables)
                let regions: [any DatabaseRegionConvertible] = observed
                    .filter(tables.contains)
                    .map { Table($0) }
                let observation = ValueObservation.tracking(regions: regions, fetch: Self.readSnapshot)
                    .removeDuplicates()
                for try await value in observation.values(in: pool) {
                    guard let self, self.generation == current else { return }
                    self.apply(value)
                    self.reportModuleOutputs(value)
                    self.refresh()
                }
            } catch {
                guard !Task.isCancelled else { return }
                // The last reading stays; the tick re-reads the DB.
                NSLog("ReadinessCenter: observing readiness: %@", error.localizedDescription)
            }
        }
        let interval = tickInterval
        let sleep = tickSleep
        tickTask = Task { [weak self] in
            while !Task.isCancelled {
                await sleep(interval)
                guard !Task.isCancelled, let self, self.generation == current else { return }
                await self.reread(pool, generation: current)
            }
        }
    }

    nonisolated private static func readSnapshot(_ db: Database) throws -> DBSnapshot {
        DBSnapshot(contentPresent: try ReadinessQueries.contentPresent(db),
                   latestRuns: try ReadinessQueries.latestRuns(db),
                   runningBackfillStarts: try ReadinessQueries.runningBackfillStarts(db),
                   memoryHasRun: try ReadinessQueries.memoryHasRun(db),
                   jiraBoardsSelected: try ReadinessQueries.jiraBoardsSelected(db),
                   slackLiveVerdicts: try ReadinessQueries.slackLiveVerdicts(db),
                   cleared: try ReadinessQueries.clearedInbox(db),
                   modulesWithOutput: readModuleOutputs(db))
    }

    nonisolated private static func readModuleOutputs(_ db: Database) -> Set<ModuleID>? {
        do {
            return try ModuleStateQueries.withOutput(db)
        } catch {
            NSLog("ReadinessCenter: reading the modules' output: %@", error.localizedDescription)
            return nil
        }
    }

    private func reportModuleOutputs(_ value: DBSnapshot) {
        guard let found = value.modulesWithOutput, let onModuleOutputs else { return }
        Task { await onModuleOutputs(found) }
    }

    /// Takes a fresh snapshot; a change of the Live verdicts after the first
    /// read calls `onSlackLiveChange`.
    private func apply(_ value: DBSnapshot) {
        let liveChanged = snapshot.map { $0.slackLiveVerdicts != value.slackLiveVerdicts } ?? false
        snapshot = value
        if liveChanged, let onSlackLiveChange { Task { await onSlackLiveChange() } }
    }

    /// Re-reads the DB now instead of at the next tick: another process
    /// wrote what the observation cannot see (the Live probe's
    /// `slack_live_status`, screens spec §6). A no-op before `start`.
    func rereadDatabase() async {
        guard let pool else { return }
        await reread(pool, generation: generation)
    }

    /// The tick's one-shot read: picks up the daemon's writes, and a table a
    /// migration created after `start`. A failed read keeps the last snapshot.
    private func reread(_ pool: DatabasePool, generation current: Int) async {
        do {
            let value = try await pool.read(Self.readSnapshot)
            guard generation == current else { return }
            if value != snapshot { apply(value) }
            reportModuleOutputs(value)
        } catch {
            NSLog("ReadinessCenter: re-reading readiness: %@", error.localizedDescription)
        }
        guard generation == current else { return }
        refresh()
    }

    /// Stops the observation and the tick; the last reading stays.
    func stop() {
        generation += 1
        observationTask?.cancel()
        observationTask = nil
        tickTask?.cancel()
        tickTask = nil
        snapshot = nil
        pool = nil
        if inputs != nil { inputs = nil }
    }

    /// Re-reads the non-DB inputs and re-evaluates. A no-op until the first
    /// DB read, and after `stop()`.
    func refresh() {
        guard let snapshot else { return }
        trackingToken += 1
        let token = trackingToken
        let inputs = withObservationTracking {
            makeInputs(snapshot)
        } onChange: { [weak self] in
            Task { @MainActor in
                guard let self, self.trackingToken == token else { return }
                self.refresh()
            }
        }
        publish(inputs)
        let next = FeatureReadiness.evaluate(inputs)
        if next != readiness { readiness = next }
        if inputs.briefingHour != briefingHour { briefingHour = inputs.briefingHour }
        let made = FeatureReadiness.briefMadeToday(inputs)
        if made != briefMadeToday { briefMadeToday = made }
        let down = FeatureReadiness.isDaemonDown(
            running: inputs.daemonRunning, since: inputs.daemonNotRunningSince, now: inputs.now)
        if down != daemonDown { daemonDown = down }
    }

    private func publish(_ next: ReadinessInputs) {
        if let inputs, inputs.isSameForModules(next) { return }
        inputs = next
    }

    func readiness(for feature: ReadinessFeature) -> Readiness? {
        readiness[feature]
    }

    private func makeInputs(_ snapshot: DBSnapshot) -> ReadinessInputs {
        ReadinessInputs(
            now: environment.now,
            disabledFeatureIDs: environment.disabledFeatureIDs,
            connected: environment.connected,
            daemonRunning: environment.daemonRunning,
            daemonNotRunningSince: environment.daemonNotRunningSince,
            syncProgress: environment.syncProgress,
            lastSyncTime: environment.lastSyncTime,
            latestRuns: snapshot.latestRuns,
            contentPresent: snapshot.contentPresent,
            stamps: ReadinessStamps(
                lastPeople: environment.stamp("last_people.txt"),
                lastBriefing: environment.stamp("last_briefing.txt"),
                lastIdeas: environment.stamp("last_ideas.txt"),
                lastStreams: environment.stamp("last_streams.txt")
            ),
            cleared: snapshot.cleared,
            briefingHour: environment.briefingHour,
            pollIntervalMinutes: FeatureReadiness.parsePollInterval(environment.pollInterval),
            runningBackfillStarts: snapshot.runningBackfillStarts,
            memoryHasRun: snapshot.memoryHasRun,
            backfillOff: environment.backfillDays.map { $0 <= 0 } ?? false,
            jiraBoardsSelected: snapshot.jiraBoardsSelected,
            slackLiveOnly: SlackMode.derive(
                full: environment.connected.slack, liveStatuses: snapshot.slackLiveVerdicts) == .live,
            backgroundAI: environment.backgroundAI
        )
    }
}

/// Production environment: AppState's `DaemonManager` and
/// `FeatureVisibilityStore`, config.yaml through a `ConfigService`, stamps
/// from the active workspace directory.
@MainActor
final class LiveReadinessEnvironment: ReadinessEnvironment {
    private let daemon: DaemonManager
    private let visibility: FeatureVisibilityStore
    private let workspaceDir: () -> String?
    private let configPath: String
    private let consent: () -> BackgroundAIConsent.State
    /// One parse of config.yaml serves the three reads of a refresh.
    private var config: ConfigService?
    private var configReadAt = Date.distantPast
    private static let configMaxAge: TimeInterval = 1

    init(
        daemon: DaemonManager,
        visibility: FeatureVisibilityStore,
        configPath: String = Constants.configPath,
        backgroundAI: @escaping () -> BackgroundAIConsent.State,
        workspaceDir: @escaping () -> String?
    ) {
        self.daemon = daemon
        self.visibility = visibility
        self.configPath = configPath
        self.consent = backgroundAI
        self.workspaceDir = workspaceDir
    }

    var now: Date { Date() }
    var daemonRunning: Bool { daemon.isRunning }
    var daemonNotRunningSince: Date? { daemon.notRunningSince }
    var syncProgress: SyncProgress? { daemon.syncProgress }
    var lastSyncTime: Date? { daemon.lastSyncTime }
    var disabledFeatureIDs: Set<String> { visibility.disabledFeatureIDs }
    var connected: ConnectedSources { visibility.connectedSources }
    var briefingHour: Int { currentConfig().briefingHour }
    var pollInterval: String? { currentConfig().syncInterval }
    var backfillDays: Int? { currentConfig().backfillDays }
    /// Observed: an answer or a profile change re-evaluates at once.
    var backgroundAI: BackgroundAIConsent.State { consent() }

    /// Stamp files are a dual-path contract with Go's `saveLastPeople`,
    /// `saveLastBriefing`, `saveLastIdeas`, `saveLastStreams`
    /// (internal/daemon/daemon.go): decimal unix seconds. Missing, unreadable
    /// or not a number all read as "no stamp", the same as the daemon's
    /// `loadLast*` does.
    func stamp(_ fileName: String) -> Date? {
        guard let dir = workspaceDir(),
              let text = try? String(contentsOfFile: (dir as NSString).appendingPathComponent(fileName), encoding: .utf8),
              let seconds = Int64(text.trimmingCharacters(in: .whitespacesAndNewlines))
        else { return nil }
        return Date(timeIntervalSince1970: TimeInterval(seconds))
    }

    private func currentConfig() -> ConfigService {
        if let config, Date().timeIntervalSince(configReadAt) < Self.configMaxAge { return config }
        let fresh = ConfigService(configPath: configPath)
        config = fresh
        configReadAt = Date()
        return fresh
    }
}

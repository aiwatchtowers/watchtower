import Foundation
import GRDB
import Observation
import OSLog
import WatchtowerCore

/// Home's non-DB inputs, injectable for tests.
@MainActor
protocol HomeEnvironment: AnyObject {
    var now: Date { get }
    var calendar: Calendar { get }
    var ownerKnown: Bool { get }
    /// `AppState.ownerPendingSource`.
    var ownerPendingSource: String? { get }
    /// `AppState.firstSyncLine`.
    var firstSync: FirstSyncLine? { get }
    /// `AppState.homeLinksAllowed`.
    var linksAllowed: Set<HomeLinkKind> { get }
    /// `AppState.homeFeedSourcesAllowed`.
    var feedSourcesAllowed: Set<FeedSource> { get }
    /// The organization's policy (`AppState.managedPolicy.policy`): Getting
    /// ready offers no Connect row for a source it forbids.
    var managedPolicy: ManagedPolicy { get }
    /// The live session states (`SessionAgentStateCenter.statuses`), read
    /// under observation tracking: a state change rebuilds without a read.
    var workbenchSessions: [SessionAgentStatus] { get }
    /// The workbench last opened (`WorkbenchesViewModel.selectedWorkbenchID`):
    /// where a global coach proposal opens when its Analytics is on.
    var lastOpenedWorkbench: Int64? { get }
}

/// The Getting ready memory, per install: `home.gettingReady.hidden` (Bool),
/// `home.gettingReady.firstShownAt` and `home.gettingReady.completedAt`
/// (Double, unix seconds). A missing key, or a value of another type, reads
/// as false/nil.
@MainActor
final class GettingReadyStore {
    static let hiddenKey = "home.gettingReady.hidden"
    static let firstShownAtKey = "home.gettingReady.firstShownAt"
    static let completedAtKey = "home.gettingReady.completedAt"

    private let defaults: UserDefaults

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
    }

    var memory: GettingReadyMemory {
        get {
            GettingReadyMemory(
                hiddenByOwner: defaults.object(forKey: Self.hiddenKey) as? Bool ?? false,
                firstShownAt: date(Self.firstShownAtKey),
                completedAt: date(Self.completedAtKey)
            )
        }
        set {
            defaults.set(newValue.hiddenByOwner, forKey: Self.hiddenKey)
            setDate(newValue.firstShownAt, Self.firstShownAtKey)
            setDate(newValue.completedAt, Self.completedAtKey)
        }
    }

    private func date(_ key: String) -> Date? {
        (defaults.object(forKey: key) as? Double).map(Date.init(timeIntervalSince1970:))
    }

    private func setDate(_ date: Date?, _ key: String) {
        if let date {
            defaults.set(date.timeIntervalSince1970, forKey: key)
        } else {
            defaults.removeObject(forKey: key)
        }
    }
}

private let homeSwitchLog = Logger(subsystem: Constants.bundleID, category: "home")

/// Home's switches, per install (C8): `home.waiting.view` (`new` | `older`),
/// `home.day.view` (`today` | `tomorrow` | `week`) and `home.numbers.view`
/// (`today` | `week`). A missing key, a value of another type or an unknown
/// string reads as that switch's default, is logged once per launch (key
/// name only) and is left in place until the owner's next press overwrites
/// it. Only the owner's press writes (D8).
@MainActor
final class HomeSwitchStore {
    static let waitingKey = "home.waiting.view"
    static let dayKey = "home.day.view"
    static let numbersKey = "home.numbers.view"

    private let defaults: UserDefaults
    private let log: (String) -> Void
    /// What the last read or write saw; `write` sets only the keys that differ.
    private var last: HomeSwitches?
    /// Keys whose missing or unreadable value was already logged this launch.
    private var loggedKeys: Set<String> = []

    init(defaults: UserDefaults = .standard, log: @escaping (String) -> Void = HomeSwitchStore.logUnreadable) {
        self.defaults = defaults
        self.log = log
    }

    var switches: HomeSwitches {
        let read = HomeSwitches(
            waiting: value(Self.waitingKey, default: .new),
            day: value(Self.dayKey, default: .today),
            numbers: value(Self.numbersKey, default: .today))
        last = read
        return read
    }

    func write(_ next: HomeSwitches) {
        let previous = last ?? switches
        if next.waiting != previous.waiting { defaults.set(next.waiting.rawValue, forKey: Self.waitingKey) }
        if next.day != previous.day { defaults.set(next.day.rawValue, forKey: Self.dayKey) }
        if next.numbers != previous.numbers { defaults.set(next.numbers.rawValue, forKey: Self.numbersKey) }
        last = next
    }

    private func value<V: RawRepresentable>(_ key: String, default fallback: V) -> V where V.RawValue == String {
        if let raw = defaults.object(forKey: key) as? String, let view = V(rawValue: raw) { return view }
        if loggedKeys.insert(key).inserted { log(key) }
        return fallback
    }

    nonisolated static func logUnreadable(_ key: String) {
        homeSwitchLog.info("no readable Home switch value under \(key, privacy: .public); using its default")
    }
}

/// The Home snapshot, app-wide so it survives tab switches, and the only
/// writer of the Getting ready memory. It re-reads the feed, Workbench and
/// links tables in one read, and the numbers in a read of their own (a
/// sync's `messages` writes must not rebuild the feed), each on its own GRDB
/// observation (this process' writes) and both on a 30 s tick (the daemon's
/// writes from another process, which an observation never sees, and the
/// brief's meeting in progress); a readiness, live-session or environment
/// change rebuilds from the last reads without touching the DB. It writes
/// nothing but the Getting ready memory: Home's presses go through the
/// Inbox (`HomeInboxCenter`) and the coach CLI.
@MainActor
@Observable
final class HomeCenter {
    /// nil until the first read.
    private(set) var snapshot: HomeSnapshot?
    @ObservationIgnored private let readiness: ReadinessCenter
    @ObservationIgnored private let environment: any HomeEnvironment
    @ObservationIgnored private let store: GettingReadyStore
    /// Home's switches (D9), app-wide so they survive tab switches; read
    /// from `switchStore` at init, changed only by `setSwitches`.
    private(set) var switches: HomeSwitches
    @ObservationIgnored private let switchStore: HomeSwitchStore
    @ObservationIgnored private let tickInterval: Duration
    /// Today's `usage llm` read behind the numbers' AI spend; not a DB read,
    /// so it runs only while Home is on screen with Numbers on Today
    /// (`refreshAISpend`).
    @ObservationIgnored private let spendUsage: LLMUsageViewModel
    /// The week's (`--since week`), refreshed only while Numbers shows Week.
    @ObservationIgnored private let spendUsageWeek: LLMUsageViewModel
    /// The line under the Workbench zone's coach place after a proposal
    /// changed under the owner's press; cleared after 5 s. Held here, not in
    /// the row, because the re-read replaces or removes the row.
    private(set) var coachNote: String?
    @ObservationIgnored private var coachNoteTask: Task<Void, Never>?
    /// The tick's wait between re-reads; tests replace it to tick by hand.
    @ObservationIgnored var tickSleep: @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// The coach note's wait before it clears; tests replace it to clear it by hand.
    @ObservationIgnored var coachNoteSleep: @Sendable (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    /// The Workbench read; nil until the first read (the snapshot waits on it).
    @ObservationIgnored private var data: HomeWorkbenchData?
    /// The feed read, landed with `data`.
    @ObservationIgnored private var feedData = HomeFeedData()
    /// The links read, landed with `data`.
    @ObservationIgnored private var linksData = HomeLinksData()
    /// Watchman's last night, landed with `data`.
    @ObservationIgnored private var watchman = HomeWatchmanRead()
    /// The numbers reads, on their own, one per range; each nil until a read
    /// of its range lands. Only the range the switch shows is read.
    @ObservationIgnored private var numbers: HomeNumbers?
    @ObservationIgnored private var numbersWeek: HomeNumbers?
    /// The pool `beginReading` reads, for `rereadNow`; nil while stopped.
    @ObservationIgnored private var pool: DatabasePool?
    /// The zone showed unready cards during this launch (`GettingReadyPolicy`).
    @ObservationIgnored private var sawUnready = false
    /// Feed + Workbench + links reads issued; tests check a rebuild did not read.
    @ObservationIgnored private(set) var todayReads = 0
    /// Numbers reads issued. Observable so a test can wait on one; no view
    /// reads it.
    private(set) var numbersReads = 0
    /// Week numbers reads issued (a part of `numbersReads`); tests check that
    /// only the shown range is read.
    @ObservationIgnored private(set) var weekNumbersReads = 0
    @ObservationIgnored private var observationTask: Task<Void, Never>?
    @ObservationIgnored private var numbersObservationTask: Task<Void, Never>?
    @ObservationIgnored private var tickTask: Task<Void, Never>?
    /// Bumped by `beginReading`/`endReading`: a read from an earlier run is dropped.
    @ObservationIgnored private var generation = 0
    /// Bumped by every read: an older read landing after a newer one is
    /// dropped (`landedToken`), a newer one always lands — so `rereadNow`'s
    /// read lands even while an observation's read is still in flight.
    @ObservationIgnored private var readToken = 0
    /// The token of the newest read that landed.
    @ObservationIgnored private var landedToken = 0
    /// `readToken` / `landedToken` for the numbers read.
    @ObservationIgnored private var numbersToken = 0
    @ObservationIgnored private var numbersLandedToken = 0
    /// Bumped by every `rebuildSnapshot`: only the newest input tracking may trigger
    /// another one, so registrations don't pile up.
    @ObservationIgnored private var trackingToken = 0

    init(
        readiness: ReadinessCenter,
        environment: any HomeEnvironment,
        store: GettingReadyStore,
        switchStore: HomeSwitchStore,
        tickInterval: Duration = .seconds(30),
        spendUsage: LLMUsageViewModel? = nil,
        spendUsageWeek: LLMUsageViewModel? = nil
    ) {
        self.readiness = readiness
        self.environment = environment
        self.store = store
        self.switchStore = switchStore
        self.switches = switchStore.switches
        self.tickInterval = tickInterval
        self.spendUsage = spendUsage ?? LLMUsageViewModel(period: .today)
        self.spendUsageWeek = spendUsageWeek ?? LLMUsageViewModel(period: .week)
    }

    /// The owner's press on a Home switch: shown at once and remembered. A
    /// Numbers change reads the new range once; until it lands that range
    /// shows no numbers, never the other range's.
    func setSwitches(_ next: HomeSwitches) {
        let numbersChanged = next.numbers != switches.numbers
        switches = next
        switchStore.write(next)
        guard numbersChanged else { return }
        switch next.numbers {
        case .today: numbers = nil
        case .week: numbersWeek = nil
        }
        rebuildSnapshot()
        guard let pool else { return }
        let current = generation
        Task { await rereadNumbers(pool, generation: current) }
    }

    /// How often Home re-reads the shown period's AI spend while it is on screen.
    static let aiSpendRefreshInterval: TimeInterval = 5 * 60

    /// The numbers' AI spend for a view: that period's `page_total`
    /// (Watchtower, automations and chats), "—" until a read lands and while
    /// the latest one failed.
    func aiSpend(_ view: HomeNumbersView) -> HomeAISpend {
        let usage = spendUsage(view)
        return LLMUsagePresentation.homeAISpend(report: usage.report, error: usage.error)
    }

    private func spendUsage(_ view: HomeNumbersView) -> LLMUsageViewModel {
        switch view {
        case .today: spendUsage
        case .week: spendUsageWeek
        }
    }

    /// Reads the shown period's AI spend now and every five minutes until the
    /// calling task ends (Home's `.task`, keyed by the Numbers switch: Home
    /// left the screen or the switch moved). The other period is not read.
    func refreshAISpend() async {
        await spendUsage(switches.numbers).refreshLoop(every: Self.aiSpendRefreshInterval)
    }

    /// Observes the Home tables that exist in this DB — the feed, Workbench
    /// and links tables in one region, the numbers tables in another (a table
    /// missing mid-migration is left out of its region; the tick still
    /// re-reads it) — and starts the tick. A second call restarts all three.
    func beginReading(pool: DatabasePool) {
        endReading()
        self.pool = pool
        let current = generation
        observationTask = observe(
            pool, HomeQueries.observedTables + HomeFeedQueries.observedTables + HomeLinksQueries.observedTables
                + WatchmanJournalQueries.observedTables,
            generation: current) { center in await center.reread(pool, generation: current) }
        numbersObservationTask = observe(pool, HomeNumbersQueries.observedTables, generation: current) { center in
            await center.rereadNumbers(pool, generation: current)
        }
        let interval = tickInterval
        let sleep = tickSleep
        tickTask = Task { [weak self] in
            while !Task.isCancelled {
                await sleep(interval)
                guard !Task.isCancelled, let self, self.generation == current else { return }
                await self.reread(pool, generation: current)
                await self.rereadNumbers(pool, generation: current)
            }
        }
    }

    /// One observation over `tables` (those that exist), calling `onChange`
    /// for the first value and every change after it.
    private func observe(
        _ pool: DatabasePool,
        _ tables: [String],
        generation current: Int,
        onChange: @escaping @MainActor (HomeCenter) async -> Void
    ) -> Task<Void, Never> {
        Task { [weak self] in
            do {
                let existing = try await pool.read { db in
                    try Set(String.fetchAll(db, sql: "SELECT name FROM sqlite_master WHERE type = 'table'"))
                }
                let regions: [any DatabaseRegionConvertible] = Set(tables)
                    .filter(existing.contains)
                    .map { Table($0) }
                // A change signal only: the read itself takes `now` from the
                // environment, the same as the tick's.
                let observation = ValueObservation.tracking(regions: regions) { _ in }
                for try await _ in observation.values(in: pool) {
                    guard let self, self.generation == current else { return }
                    await onChange(self)
                }
            } catch {
                guard !Task.isCancelled else { return }
                // The last snapshot stays; the tick re-reads the DB.
                NSLog("HomeCenter: observing the Home tables: %@", error.localizedDescription)
            }
        }
    }

    /// One feed + Workbench + links read, in one `pool.read`. Each source's
    /// failure is caught inside its query; what lands here is the pool itself
    /// failing: every zone is marked failed (keeping the last read's content),
    /// so Home shows the read errors and Getting ready instead of a spinner,
    /// and never an all-clear.
    private func reread(_ pool: DatabasePool, generation current: Int) async {
        readToken += 1
        todayReads += 1
        let token = readToken
        let now = environment.now
        let calendar = environment.calendar
        let lastOpened = environment.lastOpenedWorkbench
        var value: HomeWorkbenchData
        var feedValue: HomeFeedData
        var linksValue: HomeLinksData
        var watchmanValue: HomeWatchmanRead
        do {
            (value, feedValue, linksValue, watchmanValue) = try await pool.read { db in
                (HomeQueries.workbench(db, lastOpened: lastOpened),
                 HomeFeedQueries.read(db, now: now, calendar: calendar),
                 HomeLinksQueries.read(db, now: now, calendar: calendar),
                 Self.watchmanNight(db, now: now, calendar: calendar))
            }
        } catch {
            NSLog("HomeCenter: reading Home: %@", error.localizedDescription)
            value = data ?? HomeWorkbenchData()
            value.failed = true
            feedValue = feedData
            feedValue.failed = Set(FeedSource.allCases)
            linksValue = linksData
            linksValue.failed = true
            watchmanValue = HomeWatchmanRead(failed: true)
        }
        guard generation == current, token > landedToken else { return }
        landedToken = token
        data = value
        feedData = feedValue
        linksData = linksValue
        watchman = watchmanValue
        rebuildSnapshot()
    }

    /// Watchman's tile: its night, and whether it is off (no workbench
    /// learning or learned). A failed read is flagged (C11): the night is
    /// left out and it never reads as off, which would offer Turn On.
    nonisolated private static func watchmanNight(_ db: Database, now: Date, calendar: Calendar) -> HomeWatchmanRead {
        var read = HomeWatchmanRead()
        do {
            read.night = try WatchmanJournalQueries.homeNight(db, now: now, calendar: calendar)
            read.off = try !WatchmanJournalQueries.isOn(db)
        } catch {
            NSLog("HomeCenter: reading Watchman's night: %@", error.localizedDescription)
            read = HomeWatchmanRead(failed: true)
        }
        return read
    }

    /// One numbers read of the range the switch shows. The pool failing
    /// marks every number failed ("—"), keeping nothing stale on show. A read
    /// landing after the switch moved to the other range is dropped.
    private func rereadNumbers(_ pool: DatabasePool, generation current: Int) async {
        numbersToken += 1
        numbersReads += 1
        let token = numbersToken
        let view = switches.numbers
        let range: HomeNumbersRange = view == .week ? .week : .today
        if range == .week { weekNumbersReads += 1 }
        let now = environment.now
        let calendar = environment.calendar
        var value: HomeNumbers
        do {
            value = try await pool.read { db in HomeNumbersQueries.read(db, now: now, calendar: calendar, range: range) }
        } catch {
            NSLog("HomeCenter: reading the numbers: %@", error.localizedDescription)
            value = HomeNumbers()
            value.failed = HomeNumbers.fieldNames
        }
        guard generation == current, token > numbersLandedToken, switches.numbers == view else { return }
        numbersLandedToken = token
        switch range {
        case .today: numbers = value
        case .week: numbersWeek = value
        }
        rebuildSnapshot()
    }

    /// One feed + Workbench + links read now, for a write from another
    /// process (a CLI call) the observation never sees; a no-op while stopped.
    func rereadNow() async {
        guard let pool else { return }
        await reread(pool, generation: generation)
    }

    /// Shows `text` for `seconds`; a newer note replaces it and restarts the clock.
    func showCoachNote(_ text: String, seconds: Double = 5) {
        coachNoteTask?.cancel()
        coachNote = text
        let sleep = coachNoteSleep
        coachNoteTask = Task { [weak self] in
            await sleep(.seconds(seconds))
            guard !Task.isCancelled else { return }
            self?.coachNote = nil
        }
    }

    /// Stops the observation and the tick; the last snapshot stays.
    func endReading() {
        generation += 1
        pool = nil
        observationTask?.cancel()
        observationTask = nil
        numbersObservationTask?.cancel()
        numbersObservationTask = nil
        tickTask?.cancel()
        tickTask = nil
        data = nil
        feedData = HomeFeedData()
        linksData = HomeLinksData()
        numbers = nil
        numbersWeek = nil
    }

    /// Rebuilds from the last reads and the current readiness, owner, allowed
    /// links and feed sources, live sessions and first-sync line, and follows
    /// those inputs. A no-op until the first feed read, and after `endReading()`.
    func rebuildSnapshot() {
        guard let data else { return }
        trackingToken += 1
        let token = trackingToken
        let inputs = withObservationTracking {
            Inputs(
                readiness: readiness.readiness,
                briefingHour: readiness.briefingHour,
                ownerKnown: environment.ownerKnown,
                ownerPendingSource: environment.ownerPendingSource,
                policy: environment.managedPolicy,
                firstSync: environment.firstSync,
                links: environment.linksAllowed,
                feedSources: environment.feedSourcesAllowed,
                sessions: environment.workbenchSessions
            )
        } onChange: { [weak self] in
            Task { @MainActor in
                guard let self, self.trackingToken == token else { return }
                self.rebuildSnapshot()
            }
        }
        let next = makeSnapshot(data, inputs, now: environment.now, calendar: environment.calendar)
        if next != snapshot { snapshot = next }
    }

    /// The owner's ×: the zone is gone for good on this install.
    func hideGettingReady() {
        var memory = store.memory
        memory.hiddenByOwner = true
        store.memory = memory
        rebuildSnapshot()
    }

    private struct Inputs {
        let readiness: [ReadinessFeature: Readiness]
        let briefingHour: Int
        let ownerKnown: Bool
        let ownerPendingSource: String?
        let policy: ManagedPolicy
        let firstSync: FirstSyncLine?
        let links: Set<HomeLinkKind>
        let feedSources: Set<FeedSource>
        let sessions: [SessionAgentStatus]
    }

    /// Steps the Getting ready policy (persisting what it changed) and builds
    /// the feed and the right column's zones.
    private func makeSnapshot(_ data: HomeWorkbenchData, _ inputs: Inputs, now: Date, calendar: Calendar) -> HomeSnapshot {
        let memory = store.memory
        let step = GettingReadyPolicy.step(
            readiness: inputs.readiness, ownerKnown: inputs.ownerKnown, ownerPendingSource: inputs.ownerPendingSource,
            policy: inputs.policy, memory: memory, sawUnready: sawUnready,
            now: now, briefingHour: inputs.briefingHour)
        sawUnready = step.sawUnready
        if step.memory != memory { store.memory = step.memory }
        let links = HomeLinksBuilder.links(linksData, allowed: inputs.links, now: now, calendar: calendar)
        let shown = shownFeedData(feedData, sources: inputs.feedSources)
        return HomeSnapshot(
            gettingReady: step.zone,
            firstSync: inputs.firstSync,
            feed: HomeFeedBuilder.feed(shown, now: now, calendar: calendar),
            day: HomeDayBuilder.day(shown, now: now, calendar: calendar),
            workbenchSummary: HomeWorkbenchSummary.build(sessions: inputs.sessions, asks: data.asks, now: now),
            coach: data.coach,
            workbenchFailed: data.failed,
            links: links,
            // A failure behind no visible link is not shown.
            linksFailed: linksData.failed && !links.isEmpty,
            numbers: numbers,
            numbersWeek: numbersWeek,
            watchman: watchman.night,
            watchmanOff: watchman.off,
            watchmanFailed: watchman.failed
        )
    }

    /// The feed read as Home may show it, for the feed and Day builds: a
    /// source Home may not show leaves no row and no failure behind.
    private func shownFeedData(_ data: HomeFeedData, sources: Set<FeedSource>) -> HomeFeedData {
        var data = data
        if !sources.contains(.targets) { data.targets = [] }
        if !sources.contains(.calendar) {
            data.events = []
            data.allDayEvents = []
            data.nextMeetingEvent = nil
            data.prepEventIDs = []
        }
        data.failed.formIntersection(sources)
        return data
    }
}

/// Watchman's tile read: last night's counts, whether Watchman is off, and
/// whether the read failed (then neither of the others holds).
private struct HomeWatchmanRead {
    var night: WatchmanNightCounts?
    var off = false
    var failed = false
}

/// Production environment: reads through to AppState, held weakly (AppState
/// owns the center that owns this).
@MainActor
final class LiveHomeEnvironment: HomeEnvironment {
    private weak var appState: AppState?

    init(appState: AppState) {
        self.appState = appState
    }

    var now: Date { Date() }
    var calendar: Calendar { .current }
    var ownerKnown: Bool { appState?.owner.isKnown ?? false }
    var ownerPendingSource: String? { appState?.ownerPendingSource }
    var firstSync: FirstSyncLine? { appState?.firstSyncLine }
    var linksAllowed: Set<HomeLinkKind> { appState?.homeLinksAllowed ?? [] }
    var feedSourcesAllowed: Set<FeedSource> { appState?.homeFeedSourcesAllowed ?? AppState.homeFeedAlwaysAllowed }
    var managedPolicy: ManagedPolicy { appState?.managedPolicy.policy ?? .none }
    var workbenchSessions: [SessionAgentStatus] {
        appState?.sessionAgentStateCenter.map { Array($0.displayStatuses.values) } ?? []
    }
    var lastOpenedWorkbench: Int64? { appState?.workbenchesViewModel?.selectedWorkbenchID }
}

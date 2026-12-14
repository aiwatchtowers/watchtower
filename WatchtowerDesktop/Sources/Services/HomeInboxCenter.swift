import Foundation
import Observation
import OSLog
import WatchtowerCore
import WatchtowerInterface

private let homeDismissLog = Logger(subsystem: Constants.bundleID, category: "home")

/// Home's "Waiting for you" (Inbox redesign spec §5, C13): its own read of
/// the Inbox feed — the open Inbox's feed while its last read succeeded,
/// else one whole read beside the screen (no folder, no limit, the owner's
/// zone), never the badge's one-card read; Brief of the day takes today's
/// brief card from the same read — the approval records of the New rows,
/// and the rows' presses (`HomeInboxSender`). App-wide, so coming back to
/// Home shows the last read.
@MainActor
@Observable
final class HomeInboxCenter {
    /// The last feed read; kept under a failed read, which `readFailed` says.
    private(set) var feed: Feed?
    private(set) var records: [Int64: AgentAction] = [:]
    /// The last read failed: the zone says so, never the all-clear.
    private(set) var readFailed = false
    /// Go's sentence for a refused press, by row; the next press on the row clears it.
    private(set) var failures: [String: String] = [:]
    /// Rows whose press, and the read after it, are under way.
    private(set) var busy: Set<String> = []
    /// Each busy row's first read that may release it: a read started
    /// after its press. A later read that supersedes it releases it too.
    @ObservationIgnored private var busyUntil: [String: Int] = [:]

    @ObservationIgnored private let readFeed: () async -> Feed?
    @ObservationIgnored private let readRecords: ([Int64]) async -> [Int64: AgentAction]
    /// Sends one press; Go's sentence when it did not land.
    @ObservationIgnored private let send: (HomeWaitingRow) async -> String?
    /// Retry's way back to the tower (start or restart the daemon).
    @ObservationIgnored private let retryTower: () async -> Void
    /// Bumped per read: an older read landing late is dropped.
    @ObservationIgnored private var generation = 0

    /// Older's Dismiss: its confirmation, its run's progress and its lines.
    private(set) var dismiss = HomeDismissState()
    /// Dismiss's own whole read (`readAside`), never the shown feed.
    @ObservationIgnored private let readFresh: () async -> Feed?
    /// One proposal's reject, the existing `inbox.act approval reject`.
    @ObservationIgnored private let reject: (Int64) async -> HomeDismissStep
    /// Whoever counts reads again once a run ends (the Inbox, else the badge).
    @ObservationIgnored private let refreshAfterDismiss: () async -> Void
    /// A plan's fresh read is under way: a second press reads nothing.
    @ObservationIgnored private var planning = false
    /// The app has a tower to read and write through (`screenTower`).
    @ObservationIgnored private let hasTower: () -> Bool

    init(
        readFeed: @escaping () async -> Feed?,
        readRecords: @escaping ([Int64]) async -> [Int64: AgentAction],
        send: @escaping (HomeWaitingRow) async -> String?,
        retryTower: @escaping () async -> Void = {},
        readFresh: @escaping () async -> Feed? = { nil },
        reject: @escaping (Int64) async -> HomeDismissStep = { _ in .failed },
        refreshAfterDismiss: @escaping () async -> Void = {},
        hasTower: @escaping () -> Bool = { true }
    ) {
        self.readFeed = readFeed
        self.readRecords = readRecords
        self.send = send
        self.retryTower = retryTower
        self.readFresh = readFresh
        self.reject = reject
        self.refreshAfterDismiss = refreshAfterDismiss
        self.hasTower = hasTower
    }

    /// The whole feed beside the screen's read (`readAside`: never the
    /// screen's last read, never its state); nil when the tower did not answer.
    static func readAside(_ client: TowerClient) async -> Feed? {
        await client.readAside(.inboxFeed, params: FeedRequest(tz: TimeZone.current.identifier))
    }

    /// The open Inbox's feed while its loader is open and its last read
    /// succeeded; otherwise a fresh read (`aside`).
    static func feed(strip: ActionStripViewModel?, aside: () async -> Feed?) async -> Feed? {
        if let strip, let loader = strip.feedLoader, loader.isOpen, loader.failure == nil, let feed = strip.towerFeed {
            return feed
        }
        return await aside()
    }

    func refresh() async {
        generation += 1
        let current = generation
        guard let read = await readFeed() else {
            if current == generation {
                readFailed = true
                release(upTo: current)
            }
            return
        }
        let records = await readRecords(HomeWaitingModel.newApprovalIDs(read, now: Date()))
        guard current == generation else { return }
        feed = read
        self.records = records
        readFailed = false
        let listed = state(now: Date()).waiting.map { Set(($0.newRows + $0.olderRows).map(\.id)) } ?? []
        failures = failures.filter { listed.contains($0.key) }
        release(upTo: current)
    }

    /// Read `generation` published: the rows pressed before it started are free.
    private func release(upTo generation: Int) {
        let freed = busyUntil.filter { $0.value <= generation }.map(\.key)
        freed.forEach { busyUntil[$0] = nil }
        busy.subtract(freed)
    }

    /// Retry under "Couldn't read the Inbox.": the tower's own retry (it
    /// starts a stopped daemon), then a read.
    func retry() async {
        await retryTower()
        await refresh()
    }

    /// A row's own press: the row stays busy until a read started after
    /// the press has published (its own, or a later one that superseded
    /// it), so a second press meanwhile sends nothing; a refusal stays
    /// under the row.
    func press(_ row: HomeWaitingRow) async {
        guard row.press.request != nil, !busy.contains(row.id) else { return }
        busy.insert(row.id)
        busyUntil[row.id] = .max
        failures[row.id] = nil
        let failure = await send(row)
        if let failure { failures[row.id] = failure }
        busyUntil[row.id] = generation + 1
        await refresh()
    }

    /// Brief of the day's card: today's brief in the last read, nil before
    /// it exists (or before a read).
    func brief(now: Date, calendar: Calendar) -> HomeBriefOfTheDay? {
        feed.flatMap { HomeBriefOfTheDay(feed: $0, now: now, calendar: calendar) }
    }

    // MARK: - Dismiss all older than 30 days

    /// The button (and Retry under it): plans from a fresh whole read, never
    /// the shown feed, which it leaves as it is. With no tower nothing is
    /// read or sent and the line says the request couldn't be sent; a failed
    /// read opens no dialog and says so; an empty plan opens none and reads
    /// again, which hides the button; else the dialog asks about exactly the
    /// plan's ids. Nothing happens while a run or another plan is under way.
    func planDismiss() async {
        guard dismiss.progressDone == nil, !planning else { return }
        planning = true
        defer { planning = false }
        dismiss.readFailed = false
        dismiss.noTower = false
        dismiss.resultLine = nil
        guard hasTower() else {
            dismiss.noTower = true
            return
        }
        guard let fresh = await readFresh() else {
            dismiss.readFailed = true
            return
        }
        let ids = HomeDismissPlan.ids(fresh)
        guard !ids.isEmpty else {
            await refresh()
            return
        }
        dismiss.confirm = ids
    }

    /// The dialog's "Dismiss K" with the plan it presented (`presenting:`):
    /// claims the run at once, then runs it in a task. Never reads
    /// `dismiss.confirm`, which the dialog's dismissal clears, possibly
    /// before this runs (#1163).
    func startDismiss(_ ids: [Int64]) {
        guard claim(ids) else { return }
        Task { await run(ids) }
    }

    /// Rejects exactly `ids` (the plan the dialog presented), oldest first,
    /// one at a time; a second call while one runs returns at once.
    func confirmDismiss(_ ids: [Int64]) async {
        guard claim(ids) else { return }
        await run(ids)
    }

    /// The dialog's Cancel, or its dismissal: nothing is sent.
    func cancelDismiss() {
        dismiss.confirm = nil
    }

    /// Marks a run of `ids` going; false while one goes or with nothing to run.
    private func claim(_ ids: [Int64]) -> Bool {
        guard !ids.isEmpty, dismiss.progressDone == nil else { return false }
        dismiss.confirm = nil
        dismiss.progressDone = 0
        dismiss.progressOf = ids.count
        return true
    }

    /// One reject per id; `changed` (decided elsewhere) is skipped, never
    /// reported. Then one refresh of whoever counts and one read; the line
    /// says what failed, only when something did.
    private func run(_ ids: [Int64]) async {
        var done = 0
        var failed = 0
        for id in ids {
            switch await reject(id) {
            case .done: done += 1
            case .skipped: break
            case .failed: failed += 1
            }
            dismiss.progressDone = (dismiss.progressDone ?? 0) + 1
        }
        await refreshAfterDismiss()
        await refresh()
        dismiss.progressDone = nil
        dismiss.progressOf = nil
        dismiss.resultLine = failed > 0 ? "Dismissed \(done) of \(ids.count). \(failed) couldn't be dismissed." : nil
    }

    /// One Dismiss reject on the app's tower: `inbox.act` approval reject on
    /// `a<id>` (STRIP-03's path, no new verb). No tower fails at once, never
    /// the CLI. Go's `already` is done, `changed` skipped, anything else
    /// failed; each failure's cause goes to `log` once (the owner's line
    /// only counts them).
    static func reject(
        _ id: Int64, tower: (any TowerSending)?, log: (String) -> Void = logRejectFailure
    ) async -> HomeDismissStep {
        guard let tower else {
            log("Dismiss reject a\(id): no tower")
            return .failed
        }
        let target = "a\(id)"
        let params = ActParams(approvalVerb: .reject)
        let outcome: TowerActOutcome<ActResult> = await tower.act(
            .inboxAct, key: InboxTowerWrites.key(target, .approval, params)
        ) {
            ActRequest(requestID: $0, target: target, verb: .approval, params: params)
        }
        switch outcome {
        case .ok: return .done
        case let .refused(refusal) where refusal.code == .changed: return .skipped
        case let .refused(refusal):
            log("Dismiss reject \(target) refused (\(refusal.code)): \(refusal.sentence)")
        case .unknown:
            log("Dismiss reject \(target): the answer was lost")
        case let .failed(failure):
            log("Dismiss reject \(target) failed (\(failure.kind)): \(failure.sentence)")
        }
        return .failed
    }

    /// `reject`'s log: the `home` category, as the rest of Home logs.
    static func logRejectFailure(_ line: String) {
        homeDismissLog.error("\(line, privacy: .public)")
    }

    func state(now: Date) -> HomeWaitingState {
        HomeWaitingState(
            waiting: feed.map { HomeWaitingModel(feed: $0, records: records, now: now) },
            readFailed: readFailed, failures: failures, busy: busy)
    }
}

/// How one Dismiss reject ended: done (Go's `already` included), skipped
/// (decided elsewhere meanwhile, Go's `changed`), or failed.
enum HomeDismissStep: Equatable {
    case done, skipped, failed
}

/// Older's Dismiss as the zone draws it: the dialog's plan (open while
/// set), the run's progress (`progressDone` set while one goes), a failed
/// fresh read, no tower at the press, and the line after a run where
/// something failed.
struct HomeDismissState: Equatable {
    var confirm: [Int64]?
    var progressDone: Int?
    var progressOf: Int?
    var readFailed = false
    var noTower = false
    var resultLine: String?
}

/// How a Home press reaches the tower. With the Inbox's view model and its
/// tower writer, Approve, a reminder's Done and a listed thread row's press
/// go through it (`approve(_:digest:)`, `markReminderDone`, `pressThread`),
/// so the Inbox shows the same press in flight and its failure. Otherwise
/// the press is one `inbox.act` on the app's tower, or fails at once with
/// no tower: Home never falls back to the `watchtower` CLI. Then whoever
/// counts reads again: the view model (whose refresh also refreshes the
/// sidebar badge), else the badge itself.
struct HomeInboxSender {
    let strip: ActionStripViewModel?
    let writes: InboxTowerWrites?
    let refreshSidebar: () async -> Void

    @MainActor
    func send(_ row: HomeWaitingRow) async -> String? {
        if let strip, strip.towerWrites != nil {
            switch row.press {
            case let .approve(id, digest):
                await strip.approve(id, digest: digest)
                return strip.actionFeed.rowErrors[id]?.message
            case let .reminderDone(id) where strip.feed.reminders.map(\.id).contains(id):
                await strip.markReminderDone(id)
                return strip.rowErrors[.reminder(id)]?.message
            case let .ref(_, request) where strip.listEntries.map(\.id).contains(row.id):
                guard let verb = request.params.refVerb else { break }
                // A failure can come back blank when the Inbox thinks the record is gone; the next read corrects it.
                await strip.pressThread(row.id, verb: verb, until: request.params.until)
                return strip.entryFailure(row.id)
            default:
                break
            }
        }
        guard let request = row.press.request else { return nil }
        let failure: String? = if let writes {
            switch await writes.act(target: request.target, verb: request.verb, params: request.params) {
            case .done: nil
            case let .failed(sentence, _): sentence
            }
        } else {
            TowerText.couldNotSend
        }
        if let strip { await strip.refresh() } else { await refreshSidebar() }
        return failure
    }
}

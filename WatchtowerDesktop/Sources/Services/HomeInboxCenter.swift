import Foundation
import Observation
import WatchtowerCore
import WatchtowerInterface

/// Home's "Waiting for you" (Inbox redesign spec §5, C13): its own read of
/// the Inbox feed — the open Inbox's feed when the Inbox is reading, else
/// one whole read beside the screen (no folder, no limit, the owner's
/// zone), never the badge's one-card read; Brief of the day takes today's
/// brief card from the same read — the approval records the
/// approve gate needs, and the rows' presses as `inbox.act` through the
/// app's writer. App-wide, so coming back to Home shows the last read.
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
    private(set) var busy: Set<String> = []

    @ObservationIgnored private let readFeed: () async -> Feed?
    @ObservationIgnored private let readRecords: ([Int64]) async -> [Int64: AgentAction]
    /// Sends one press; Go's sentence when it did not land.
    @ObservationIgnored private let act: (ActRequest) async -> String?
    /// After a press: what else re-reads (the Inbox, the badge).
    @ObservationIgnored private let afterAct: () async -> Void
    /// Bumped per read: an older read landing late is dropped.
    @ObservationIgnored private var generation = 0

    init(
        readFeed: @escaping () async -> Feed?,
        readRecords: @escaping ([Int64]) async -> [Int64: AgentAction],
        act: @escaping (ActRequest) async -> String?,
        afterAct: @escaping () async -> Void = {}
    ) {
        self.readFeed = readFeed
        self.readRecords = readRecords
        self.act = act
        self.afterAct = afterAct
    }

    /// The whole feed beside the screen's read (`readAside`: never the
    /// screen's last read, never its state); nil when the tower did not answer.
    static func readAside(_ client: TowerClient) async -> Feed? {
        await client.readAside(.inboxFeed, params: FeedRequest(tz: TimeZone.current.identifier))
    }

    func refresh() async {
        generation += 1
        let current = generation
        guard let read = await readFeed() else {
            if current == generation { readFailed = true }
            return
        }
        let records = await readRecords(HomeWaitingModel.approvalIDs(read))
        guard current == generation else { return }
        feed = read
        self.records = records
        readFailed = false
        let shown = Set(state(now: Date()).waiting?.rows.map(\.id) ?? [])
        failures = failures.filter { shown.contains($0.key) }
    }

    /// A row's `.act` press: one at a time per row; a refusal stays under
    /// the row; then Home, the Inbox and the badge read again.
    func press(_ row: HomeWaitingRow) async {
        guard case let .act(_, request) = row.press, !busy.contains(row.id) else { return }
        busy.insert(row.id)
        failures[row.id] = nil
        let failure = await act(request)
        busy.remove(row.id)
        if let failure { failures[row.id] = failure }
        await afterAct()
        await refresh()
    }

    /// Brief of the day's card: today's brief in the last read, nil before
    /// it exists (or before a read).
    func brief(now: Date, calendar: Calendar) -> HomeBriefOfTheDay? {
        feed.flatMap { HomeBriefOfTheDay(feed: $0, now: now, calendar: calendar) }
    }

    func state(now: Date) -> HomeWaitingState {
        HomeWaitingState(
            waiting: feed.map { HomeWaitingModel(feed: $0, records: records, now: now) },
            readFailed: readFailed, failures: failures, busy: busy)
    }
}

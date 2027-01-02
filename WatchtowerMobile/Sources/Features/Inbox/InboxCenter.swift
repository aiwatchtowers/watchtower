import CryptoKit
import Foundation
import GRDB
import Observation
import os
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

/// What the Inbox reads off the replica besides the feed: the three kinds' versions (a publish moves them) and the
/// `inbox_act` rows still in the outbox or failed there.
struct InboxReplicaSnapshot: Equatable {
    var folderVersion: Int64 = 0
    var cardVersion: Int64 = 0
    /// Every `inbox_act` row the replica holds.
    var actions: [PendingAction] = []
    /// `inbox_brief_day`: the past brief days the brief's History opens.
    var briefDayVersion: Int64 = 0

    nonisolated static func read(from db: Database, store: ReplicaStore) throws -> Self {
        let versions = try store.kindVersions([.inboxFolder, .inboxCard, .inboxBriefDay], from: db)
        return Self(
            folderVersion: versions[.inboxFolder] ?? 0,
            cardVersion: versions[.inboxCard] ?? 0,
            actions: try store.pendingActions(from: db).filter { $0.action.kind == .inboxAct },
            briefDayVersion: versions[.inboxBriefDay] ?? 0
        )
    }
}

/// How a row's press that did not go through gets another try.
enum InboxRetry: Equatable {
    /// The outbox never delivered it: the outbox's own Retry, the same action (one request_id) whichever screen
    /// asks — the Not delivered list's Retry is the same call. `request` is that action's press (it names the
    /// row's only button, "Retry Done").
    case outbox(actionID: String, ActRequest)
    /// The hub (or this phone) refused it: the same press again under a new request_id, the failed row dismissed.
    case resend(ActRequest, dismiss: String?)
}

/// A row's or card's press as the screen draws it.
enum InboxRowState: Equatable {
    /// On its way: sending, or queued in the outbox (also after a relaunch).
    case busy(ActRequest)
    /// Refused or not delivered, with the sentence and its Retry; kept in the replica, so it survives a relaunch.
    case refused(String, InboxRetry)
    /// The hub stopped mid-way (`outcome_unknown`): never sent again; Refresh.
    case unknown

    /// Not delivered: every action of the row is off but its named Retry.
    var isUndelivered: Bool {
        if case .refused(_, .outbox) = self { return true }
        return false
    }

    /// The Retry button's title: "Retry Done" for a Not delivered press, else "Retry".
    var retryTitle: String {
        if case let .refused(_, .outbox(_, request)) = self { return InboxPhoneText.retryTitle(for: request) }
        return InboxText.retry
    }

    /// The busy line ("Marking done…"); nil when the press shows a spinner only.
    var busyLabel: String? {
        if case let .busy(request) = self { return InboxText.busyLabel(for: request) }
        return nil
    }
}

/// One hub's Inbox on the phone (mobile Inbox spec §7): the tab's `TowerClient` over `HubTransport`, the feed it
/// last read, the presses and what became of them, and the optimistic hide. Owned by the `HubSession`, so a press
/// waiting for the hub survives the tab switch.
///
/// - A publish of `inbox_card` or `inbox_folder` reaches the client's watch, which re-reads the feed. Only a
///   publish of the cards counts toward the optimistic hide (`InboxHiddenRows`: two of them and the hub wins).
/// - A press goes through `TowerClient.act` (one request_id per press); on a Not delivered row only its named Retry
///   sends (the outbox's retry of the same action), and on a refused row a press supersedes the failure. Its row's state (`rowState`) comes from the
///   press on its way, then from the replica's `inbox_act` rows (queued: busy; failed: the hub's sentence and
///   Retry, kept across a relaunch until Retry, Refresh or an `ok` on the row), then from the client's answer (a
///   local failure). `ok` hides its row or card, also when it lands with no press waiting (the client gave up, or
///   a relaunch); a mark-read stays pressed until a feed that differs lands; `unknown` is never sent again — a
///   second tap does nothing until Refresh.
@MainActor
@Observable
final class InboxCenter {
    /// The phone's feed (spec "Phone feed").
    nonisolated static let feedRequest = FeedRequest(limit: 300, clip: true)

    private(set) var feed: Feed? {
        // A feed with nothing older left closes the Older fold, drawn or not: the fold never reopens by itself when an
        // older card comes back (Home switches §8, review round 2). The folded group closes once All has none.
        didSet {
            closeOlderWithNothingInIt()
            closeFoldedOnceAllHasNone()
            takeInBriefs(feed?.cards ?? [])
        }
    }
    /// The past brief days the hub keeps for the phone (`inbox_brief_day`), by date: read off the main actor at
    /// start and whenever that kind's version moves, never with the feed.
    private(set) var briefDays: [String: InboxCard] = [:] {
        didSet { takeInBriefs(Array(briefDays.values)) }
    }
    private(set) var hidden = InboxHiddenRows() {
        // The last folded row answered here takes the group off the list with no new feed.
        didSet { closeFoldedOnceAllHasNone() }
    }
    /// The root list's "All ▾" filter, kept here so a fold, which redraws the list in another column (iPhone Duo
    /// spec §2), keeps it. A hub switch sets it back to All (`resetList`); nothing persists it.
    var listFilter: InboxListFilter = .all
    /// The Older fold under All (Home switches §8), here for the same reason: a card opened from it keeps its row
    /// on screen after a fold. Closed at launch and on a hub switch, never remembered (C18).
    var listOlderOpen = false
    /// "Folded by your rules" under All (quiet start spec §1.4), here for the same reason. Closed at launch and on
    /// a hub switch, never remembered. It stays open over a filter change, which only stops drawing the group; it
    /// closes once All itself has no group (the feed lost it, or its last row was answered here).
    var listFoldedOpen = false
    /// What the owner opened on each brief (today's and the past days'), by card id, here for the same reason.
    /// Closed at launch and on a hub switch, never remembered.
    var briefFolds: [String: InboxBriefFolds] = [:]
    /// The clearing (`FeedSetup.freshStartAt`) whose line this phone closed (quiet start spec §1.5), 0 for none:
    /// `InboxFreshStartNotice.line`'s `closedAt`. The phone's own, kept for this hub across launches; an always-on
    /// workspace's two hubs keep the same one (`AppEnvironment.shareFreshStartClosed`).
    private(set) var freshStartClosedAt: Int64
    /// The owner closed the line here: the environment brings the workspace's other hub along.
    @ObservationIgnored var freshStartLineClosed: ((Int64) -> Void)?
    /// The approval decisions this phone sent that answered `ok`, by row (`a<id>`): a chat's carried card for one never
    /// shows again, while `hidden` forgets a row as soon as an Inbox feed leaves it out (the carried card is drawn
    /// exactly when the Inbox does not hold it, #2985) and the chat's record may still say pending.
    private(set) var decidedHere: Set<String> = []
    /// A press that did part of what it was asked (the act's `note`): an Allow always whose rule was not saved
    /// (#2595). Its card leaves the list on the approve, so the line shows on the screen until it is closed.
    private(set) var notice: String?
    /// The presses on their way, by key.
    private(set) var inflight: [String: ActRequest] = [:]
    /// Each press's last answer that was not `ok` (a refusal, unknown, a local failure), by key.
    private(set) var answered: [String: Answer] = [:]
    /// Queued presses this hub refused `not_holder` whose `reroute` waits on the lease, by action id: their rows read
    /// busy meanwhile, so no Retry sends the press a second time while the reroute may still send it (#3277).
    private(set) var rerouting: [String: ActRequest] = [:]
    /// The replica's `inbox_act` rows.
    private(set) var actions: [PendingAction] = []
    /// The outbox's Inbox lines: the `inbox_act` rows still on their way, and the ones it could not deliver.
    private(set) var outbox = InboxOutboxModel()
    /// Presses whose resend the workspace declined in a way that keeps the refusal here with its Retry
    /// (`keepRefusal`), by press id: read once by the queued reroute that asked.
    @ObservationIgnored private var keptRefusals: Set<String> = []
    /// The screenshot tour's row states.
    private(set) var tourRows: [String: InboxRowState] = [:]
    /// A mark-read the hub applied (not `already`), shown pressed on its row until its own card settles it: read,
    /// gone, or redrawn (a new `contentHash`); after two card publishes that still draw it unread the hub wins, as
    /// `InboxHiddenRows` does. A change to any other card leaves it.
    private(set) var awaitingFeed: [String: AwaitingRead] = [:]

    struct AwaitingRead: Equatable {
        let request: ActRequest
        /// The version it marked.
        let contentHash: String
        /// Card publishes that still drew it unread since.
        var publishes = 0
    }

    struct Answer: Equatable {
        let request: ActRequest
        let state: TowerActionState
        let seq: Int
    }

    @ObservationIgnored let transport: HubTransport
    @ObservationIgnored let client: TowerClient
    /// The hub's name for the not-delivered sentence.
    @ObservationIgnored var hubName: @MainActor () -> String = { "" }
    /// A press this hub refused `not_holder` (it lost the always-on workspace's lease, AOH Task 31): sent again,
    /// once, to the hub holding the lease now, whose own row then shows it (`AppEnvironment.resendNotHolder`), under
    /// a request_id derived from the refused one (`InboxPress.resent`). Never an approval (`carries`).
    /// True when it was sent there; false settles the refusal here as today. nil outside a workspace. `pressedAt` is
    /// the tap (`pressClock` when the press began), the start of the resend's expiry bound.
    @ObservationIgnored var resendNotHolder: (@MainActor (
        _ request: @escaping @Sendable (String) -> ActRequest, _ pressedAt: Date
    ) async -> Bool)?
    /// The press's clock for `resendNotHolder`'s `pressedAt` (the workspace's clock once wired).
    @ObservationIgnored var pressClock: @MainActor () -> Date = { Date() }
    /// A queued press this hub refused `not_holder` with no press waiting on it that the holder did not take
    /// (`reroute`): true when the Inbox on screen is another hub's and said so (`AppEnvironment.queuedPressDropped`),
    /// so the row's refusal here goes; false keeps it on this hub's row, with Retry.
    @ObservationIgnored var queuedPressDropped: @MainActor () -> Bool = { false }
    /// A press applied here (its live `ok` or its applied echo), by its `press_id`: the workspace clears the other
    /// hub's kept refusal of the same press (`forgetPress`), whose Retry would only be answered from the record.
    @ObservationIgnored var pressApplied: (@MainActor (String) -> Void)?
    /// Where `freshStartClosedAt` is kept; nil for a center over nothing (the tour's), which keeps it in memory.
    @ObservationIgnored private let freshStartClosed: InboxFreshStartClosed?
    @ObservationIgnored private var tasks: [Task<Void, Never>] = []
    @ObservationIgnored private var observation: ResilientObservation?
    @ObservationIgnored private var replica = InboxReplicaSnapshot()
    @ObservationIgnored private var dismissRow: (String) -> Void = { _ in }
    @ObservationIgnored private var retryUndelivered: (String) async throws -> Void = { _ in }
    @ObservationIgnored private var retrying: Set<String> = []
    @ObservationIgnored private var answers = 0
    /// Card publishes the hide has not counted yet.
    @ObservationIgnored private var unseenPublishes = 0
    @ObservationIgnored private var settled: Set<String> = []
    /// Request ids of live presses this hub refused `not_holder` that `press` sent on to the holder: their failed
    /// rows here are dismissed (`resentOn`), whenever they land.
    @ObservationIgnored private var resentRequestIDs: Set<String> = []
    /// Feeds applied so far (tests wait on it).
    @ObservationIgnored private(set) var reads = 0
    /// Brief-day reads applied so far (tests wait on it), and the newest one started.
    @ObservationIgnored private(set) var briefDayReads = 0
    @ObservationIgnored private var briefDayGeneration = 0
    /// The last brief-day read failed: the next feed read or Refresh tries again (one retry at a time).
    @ObservationIgnored private var briefDaysFailed = false
    /// Brief-day reads on their way (superseded ones included); a retry asked meanwhile waits for the last.
    @ObservationIgnored private(set) var briefDayReading = 0
    @ObservationIgnored private var briefDayRetryPending = false
    /// The generation of the retry on its way: it answers every retry asked meanwhile while the read it makes is
    /// still the newest (a version change supersedes it, and an ask after that waits for the last read).
    @ObservationIgnored private var briefDayRetrying: Int?
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "InboxCenter")

    /// `link` is the client's way to the hub, `transport` itself unless a test drops it; `freshStartClosed` is where
    /// this hub's closed clearing line is kept.
    init(
        transport: HubTransport,
        clock: any Clock<Duration> = ContinuousClock(),
        link: (any TowerTransport)? = nil,
        freshStartClosed: InboxFreshStartClosed? = nil
    ) {
        self.transport = transport
        self.freshStartClosed = freshStartClosed
        freshStartClosedAt = freshStartClosed?.closedAt ?? 0
        client = TowerClient(transport: link ?? transport, clock: clock, restartDaemon: nil, startDaemon: nil)
    }

    /// A card of the feed, or a past brief day the hub keeps (`brief-<date>`).
    func card(_ id: String) -> InboxCard? {
        if let card = feed?.cards.first(where: { $0.id == id }) { return card }
        return InboxBriefHistory.date(of: id).flatMap { briefDays[$0] }
    }

    /// The Needs approval card of agent action `actionID` (its decision target `a<id>`), while the Inbox shows it: one
    /// this phone decided (hidden on its `ok`) is gone, so it is never offered live again.
    func approvalCard(actionID: Int64) -> InboxCard? {
        feed?.cards.first { InboxApprovalModel.target(of: $0) == "a\(actionID)" && !hidden.isHidden(card: $0) }
    }

    /// The tab's badge: New only, the shown folders' `waiting − waitingOlder` (ask #1349, Home switches D12), while
    /// the hub publishes the Inbox (`inbox` on); records an organization's policy left behind count nothing. An older
    /// tower sends no `waitingOlder`, so its badge counts everything waiting, as before.
    func badge(capability: String?) -> Int {
        guard capability == InboxCapability.on else { return 0 }
        return feed.map { InboxRootModel(feed: $0, platform: .phone).newBadge } ?? 0
    }

    /// The hub's first Inbox publish has arrived (the root folder is always in it).
    var fetched: Bool {
        feed?.folders.isEmpty == false
    }

    /// The feed shows the card `request` names, as drawn when it was pressed (`content_hash`). A `not_holder` resend
    /// goes only to a hub that does: card ids are each host's own (an automation output's is its local row id, AOH
    /// journal key `(host, origin_id)`), so the same id elsewhere may be another card.
    /// A press with no `content_hash` names what it acts on otherwise: a row press its ref (kind, id; `inbox_items`
    /// ids are the same on both hosts). A press naming none of these is never sent.
    /// An approval (`a<id>`) is never carried: `agent_actions` are keyed `(host, origin_id)`, each host numbers its
    /// own, and chat, workbench and project actions never ship, so the holder's `a<id>` is always another action;
    /// its arguments' hash covers the arguments, not the tool, so identical arguments would match the wrong row.
    func carries(_ request: ActRequest) -> Bool {
        guard request.verb != .approval, let card = feed?.cards.first(where: { $0.id == request.target }) else { return false }
        let params = request.params
        if let hash = params.contentHash { return hash == card.contentHash }
        if let kind = params.refKind, let id = params.refID {
            return card.refFacts.contains { $0.kind == kind && $0.id == id }
        }
        return false
    }

    /// The state of the press made last on a row or card (`InboxPress.row`).
    func rowState(_ row: String) -> InboxRowState? {
        if let tour = tourRows[row] { return tour }
        if let request = inflight.values.first(where: { InboxPress.row(of: $0) == row }) { return .busy(request) }
        if let wait = awaitingFeed[row] { return .busy(wait.request) }
        if let request = rerouting.values.first(where: { InboxPress.row(of: $0) == row }) { return .busy(request) }
        if let newest = actions.filter({ InboxPress.row(of: $0) == row }).max(by: { $0.createdAt < $1.createdAt }),
           let request = InboxPress.request(of: newest) {
            switch newest.state {
            case .pending: return .busy(request)
            case .failed:
                switch InboxActSettlement.of(newest, hubName: hubName()) {
                case .unknown?: return .unknown
                case let .notDelivered(sentence)?: return .refused(sentence, .outbox(actionID: newest.id, request))
                case let .refused(code, sentence)?:
                    // A `not_holder` refusal wrote nothing, but the press may have applied on the other hub: its
                    // Retry is the same press (a row from before press ids keys it by its request id, as `reroute`
                    // does). Any other refusal's Retry is a new press.
                    let pressID = code == .notHolder ? (request.pressID ?? request.requestID) : nil
                    return .refused(sentence, .resend(InboxPress.withPressID(request, pressID), dismiss: newest.id))
                case .applied?, nil: break
                }
            }
        }
        guard let last = answered.values.filter({ InboxPress.row(of: $0.request) == row }).max(by: { $0.seq < $1.seq }) else {
            return nil
        }
        switch last.state {
        case let .refused(sentence): return .refused(sentence, .resend(last.request, dismiss: nil))
        case .unknown: return .unknown
        case .busy: return .busy(last.request)
        }
    }

    // MARK: - Reading

    /// Opens the watch and reads the feed once; the client's own re-reads (it came back, an action answered
    /// unknown) land here too.
    func start() {
        guard tasks.isEmpty else { return }
        tasks.append(Task { [weak self] in await self?.reloadBriefDays() })
        let client = client
        tasks.append(Task { [weak self] in
            for await _ in await client.watch(.inboxWatch) {
                await self?.reload()
            }
        })
        tasks.append(Task { [weak self] in
            for await refresh in await client.refreshes() where refresh.command == .inboxFeed {
                guard let feed = try? refresh.decode(Feed.self) else { continue }
                self?.apply(feed)
            }
        })
        tasks.append(Task { [weak self] in await self?.reload() })
    }

    func stop() {
        tasks.forEach { $0.cancel() }
        tasks = []
        observation = nil
    }

    /// Reads the feed now.
    func reload() async {
        let result: Result<Feed, TowerFailure> = await client.read(.inboxFeed, params: Self.feedRequest)
        switch result {
        case let .success(feed): apply(feed)
        case let .failure(failure): Self.logger.warning("inbox feed not read: \(failure.sentence, privacy: .public)")
        }
    }

    /// The past brief days, read off the main actor, because their version moved (or at start): this read
    /// supersedes any on its way — only the newest applies, whichever ends first. A read that fails keeps the days
    /// as they were and is tried again on the next feed read or Refresh; a read that finds none deletes them.
    func reloadBriefDays() async {
        briefDayGeneration += 1
        await runBriefDayRead(generation: beginBriefDayRead())
    }

    /// After a failed read, the feed reads (and Refresh) share one retry, and a retry supersedes nothing. Asked
    /// while a read is on its way — a superseded one included —, it is kept and runs when the last read ends.
    private func retryBriefDays() {
        guard briefDaysFailed, briefDayRetrying != briefDayGeneration else { return }
        guard briefDayReading == 0 else {
            briefDayRetryPending = true
            return
        }
        // Claimed now, on the main actor: the feed reads of this same turn find it running.
        let generation = beginBriefDayRead()
        briefDayRetrying = generation
        Task { [weak self] in await self?.runBriefDayRead(generation: generation, retry: true) }
    }

    /// One more brief-day read on its way; the generation it reads for.
    private func beginBriefDayRead() -> Int {
        briefDayReading += 1
        return briefDayGeneration
    }

    /// Reads, then ends the read on every path (`readBriefDays` cannot fail out of it); the last read to end runs a
    /// retry asked meanwhile.
    private func runBriefDayRead(generation: Int, retry: Bool = false) async {
        await readBriefDays(generation: generation)
        if retry, briefDayRetrying == generation { briefDayRetrying = nil }
        briefDayReading -= 1
        if briefDayReading == 0, briefDayRetryPending {
            briefDayRetryPending = false
            retryBriefDays()
        }
    }

    private func readBriefDays(generation: Int) async {
        let transport = transport
        let result: Result<[String: InboxCard], Error> = await Task.detached {
            do {
                return .success(try await transport.briefDays())
            } catch {
                return .failure(error)
            }
        }.value
        guard generation == briefDayGeneration else { return }
        briefDayReads += 1
        switch result {
        case let .success(days):
            briefDays = days
            briefDaysFailed = false
        case let .failure(error):
            // Logged once per streak of failures, not on every retry.
            if !briefDaysFailed {
                Self.logger.error("inbox brief days not read: \(String(describing: type(of: error)), privacy: .public)")
            }
            briefDaysFailed = true
        }
    }

    /// Didn't confirm's Refresh (also a row's, while a press on it seems stuck): the unconfirmed presses forgotten
    /// (the owner looks first, then may press again), a read's wait dropped, and the feed again.
    /// Refresh, always a row's own (`InboxRowRecovery.refresh`, a card's Didn't confirm banner, a ref row's Didn't
    /// confirm): the unconfirmed presses and read waits of `rows` alone forgotten — never another row's Didn't
    /// confirm, which a second press could then send unchecked —, then the feed again.
    func refresh(rows: [String]) async {
        let rows = Set(rows)
        await refresh { rows.contains($0) }
    }

    private func refresh(where forgets: (String) -> Bool) async {
        answered = answered.filter { $0.value.state != .unknown || !forgets(InboxPress.row(of: $0.value.request)) }
        awaitingFeed = awaitingFeed.filter { !forgets($0.key) }
        let unknown = actions.filter { row in
            row.state == .failed && row.reason == .outcomeUnknown && InboxPress.row(of: row).map(forgets) ?? false
        }
        for row in unknown {
            dismissRow(row.id)
        }
        actions.removeAll { row in unknown.contains { $0.id == row.id } }
        retryBriefDays()
        await reload()
    }

    /// A feed as read. A card publish since the last one counts once toward the optimistic hide.
    func apply(_ feed: Feed) {
        reads += 1
        let published = unseenPublishes > 0
        if published {
            hidden.observe(feed: feed)
            unseenPublishes = 0
        }
        settleReads(feed, published: published)
        self.feed = feed
        retryBriefDays()
    }

    /// Every brief's fold takes in its `restOpen`, on screen or not; the one on screen follows it itself.
    private func takeInBriefs(_ cards: [InboxCard]) {
        for card in cards {
            guard let short = card.legacy?.short, var folds = briefFolds[card.id] else { continue }
            folds.rest.takeIn(short)
            if folds != briefFolds[card.id] { briefFolds[card.id] = folds }
        }
    }

    /// Each awaited read against `feed`: settled when its card reads as read, is gone or was redrawn; counted when
    /// `published` (a card publish) still draws it unread, and dropped at the second.
    private func settleReads(_ feed: Feed, published: Bool) {
        for (row, wait) in awaitingFeed {
            let card = feed.cards.first { $0.id == wait.request.target }
            guard let card, card.unread, card.contentHash == wait.contentHash else {
                awaitingFeed[row] = nil
                continue
            }
            guard published else { continue }
            if wait.publishes + 1 >= InboxHiddenRows.maxFeeds {
                awaitingFeed[row] = nil
            } else {
                awaitingFeed[row]?.publishes += 1
            }
        }
    }

    /// The hub published the cards: the watch re-reads, and the next feed counts toward the hide.
    func cardsPublished() {
        unseenPublishes += 1
        transport.published()
    }

    // MARK: - Pressing

    /// Sends one press, built by `request` from its request_id. Its key, row and whether an `ok` hides the row come
    /// from the request (`InboxPress`). Nothing is sent while the row has a press on its way (queued included) or
    /// one that answered unknown.
    /// `isResend`: this is another hub's `not_holder` press sent here (`resendNotHolder`): a second refusal settles
    /// here, never sent on again (one resend per press).
    /// Returns false when nothing was sent (the row busy, unknown or not delivered), and for a resend also when it
    /// never reached the outbox (a local write failure) or was refused `not_holder` here too, so the refusal settles
    /// on the hub that refused first instead of dropping the press.
    /// Each tap gets one `press_id` (shared press key spec §4.1), unless `request` names one already (a Retry, a
    /// resend) or the row keeps a `not_holder` refusal of the same press (`InboxPress.key`), which may still apply on
    /// the other hub: every send of it carries that id, so the towers apply the press once however often it is sent.
    @discardableResult
    func press(_ pressed: @escaping @Sendable (String) -> ActRequest, isResend: Bool = false) async -> Bool {
        let pressID = pressed("").pressID ?? keptPressID(for: pressed("")) ?? UUID().uuidString.lowercased()
        let request: @Sendable (String) -> ActRequest = { InboxPress.withPressID(pressed($0), pressID) }
        let probe = request("")
        let key = InboxPress.key(of: probe)
        let row = InboxPress.row(of: probe)
        let pressedAt = pressClock()
        switch rowState(row) {
        case let .busy(busy)?:
            // A resend of the press this hub is already sending (the same `press_id`) is on its way here: sent. A row
            // busy only with a reroute of it away from here (`rerouting`) delivers nothing here, so that is not sent.
            return isResend && busy.pressID == probe.pressID && !onlyRerouting(row)
        case .unknown?:
            return false
        case .refused(_, .outbox)?:
            // Not delivered: the row's only action is its named Retry (`retry`), the same request_id; any other
            // press sends nothing, never a second action the Not delivered list could also retry.
            return false
        case let .refused(_, .resend(_, dismiss))?:
            // The new press supersedes the older failure: its outcome is the one the row shows.
            if let dismiss { forget(dismiss) }
            answered = answered.filter { InboxPress.row(of: $0.value.request) != row }
        case nil:
            break
        }
        inflight[key] = probe
        answered[key] = nil
        let sentID = OSAllocatedUnfairLock(initialState: "")
        let outcome: TowerActOutcome<RawJSON> = await client.act(.inboxAct, key: key) { requestID in
            // The id the transport sees: a resend carries its own (`InboxPress.resent`), not the client's.
            let sent = request(requestID)
            sentID.withLock { $0 = sent.requestID }
            return sent
        }
        inflight[key] = nil
        // Asked for every press, so the transport forgets it.
        let queued = transport.takeQueued(requestID: sentID.withLock { $0 })
        switch outcome {
        case let .ok(result):
            succeeded(probe, already: InboxPress.already(result.data))
            if let note = InboxPress.note(result.data) { notice = note }
        case let .refused(refusal):
            let original = sentID.withLock { $0 }
            if refusal.code == .notHolder, !isResend, probe.verb != .approval, !original.isEmpty, let resend = resendNotHolder {
                // A `not_holder` refusal wrote nothing here: the row stays busy while the lease is read again.
                // An approval is never sent on (`carries`): its refusal stays here, with Retry.
                inflight[key] = probe
                let resent = await resend(InboxPress.resent(probe, requestID: original), pressedAt)
                inflight[key] = nil
                // A live press keeps its refusal here whatever the workspace said (`answer` below).
                keptRefusals.remove(pressID)
                if resent {
                    resentOn(original)
                    return true
                }
            }
            answer(key, probe, .refused(refusal.sentence), keepsPress: refusal.code == .notHolder)
            if refusal.code == .notHolder, isResend {
                // The lease moved again: nothing was written here either, so the press was not sent. The refusing hub
                // keeps its row; this hub's failed row goes, or a relaunch would send the press on from here as well.
                resentOn(original)
                return false
            }
        case .unknown:
            answer(key, probe, .unknown, keepsPress: false)
        case let .failed(failure) where failure.kind == .down:
            // The client stopped waiting (its write limit) while the action still sits in the outbox: its replica
            // row shows it busy, and its settlement shows on the row whenever it comes.
            break
        case let .failed(failure):
            answer(key, probe, .refused(failure.sentence), keepsPress: false)
        }
        // A resend counts as sent only once the holder queued it: a refusal before its outbox (a local write
        // failure) leaves the refusing hub's row as the press's only record, so `resentOn` must not dismiss it.
        return !isResend || queued
    }

    /// A refused or not delivered press's Retry (`InboxRowState.refused`).
    func retry(_ retry: InboxRetry) async {
        switch retry {
        case let .outbox(actionID, _):
            // The same action again: a second Retry (here or on the Not delivered list) finds it gone or running.
            guard retrying.insert(actionID).inserted else { return }
            defer { retrying.remove(actionID) }
            do {
                try await retryUndelivered(actionID)
            } catch {
                Self.logger.warning("inbox retry not queued: \(String(describing: type(of: error)), privacy: .public)")
            }
        case let .resend(request, dismiss):
            if let dismiss { forget(dismiss) }
            let row = InboxPress.row(of: request)
            answered = answered.filter { InboxPress.row(of: $0.value.request) != row }
            // The refusal's press id, when it kept one (`answer`, `rowState`): the same press sent again.
            await press { requestID in
                ActRequest(requestID: requestID, pressID: request.pressID, target: request.target, verb: request.verb, params: request.params)
            }
        }
    }

    /// A live press sent on to the holder: this hub's failed `not_holder` row for it is dismissed, as `reroute`
    /// dismisses a queued one, so a relaunch finds nothing to send on again. The row may already be here (it landed
    /// while the resend ran, when `reroute` skips it) or land later (`receive`).
    /// A holder that refused the resend `not_holder` too drops its own row the same way: the first hub keeps the press.
    private func resentOn(_ requestID: String) {
        resentRequestIDs.insert(requestID)
        for row in actions where row.state == .failed && InboxPress.request(of: row)?.requestID == requestID {
            forget(row.id)
        }
    }

    /// The press applied on the other hub of the workspace (`pressApplied` there): its refusal kept here goes, with
    /// its failed replica row, so no Retry is left to send it again. A reroute of it still waiting is let go: its row
    /// no longer reads busy, and its end (sent or not) says nothing (`reroute`).
    func forgetPress(_ pressID: String) {
        answered = answered.filter { $0.value.request.pressID != pressID }
        keptRefusals.remove(pressID)
        // A row without a press id of its own stands for it by its request id (`reroute`, `rowState`'s Retry), rerouted
        // now or kept after its reroute: its row goes too.
        let rerouted = Set(rerouting.filter { $0.value.pressID == pressID }.keys)
        rerouting = rerouting.filter { !rerouted.contains($0.key) }
        for row in actions where row.state == .failed
            && (rerouted.contains(row.id) || InboxPress.request(of: row).map { $0.pressID ?? $0.requestID } == pressID) {
            forget(row.id)
        }
    }

    /// The press id a `not_holder` refusal on the row keeps for the same press (`rowState`'s Retry); nil otherwise.
    private func keptPressID(for request: ActRequest) -> String? {
        guard case let .refused(_, .resend(kept, _))? = rowState(InboxPress.row(of: request)),
              InboxPress.key(of: kept) == InboxPress.key(of: request) else { return nil }
        return kept.pressID
    }

    /// The row reads busy only because a reroute of its press waits (no press on its way here, none waiting on the
    /// feed, no queued row).
    private func onlyRerouting(_ row: String) -> Bool {
        rerouting.values.contains { InboxPress.row(of: $0) == row }
            && !inflight.values.contains { InboxPress.row(of: $0) == row } && awaitingFeed[row] == nil
            && !actions.contains { $0.state == .pending && InboxPress.row(of: $0) == row }
    }

    /// A failed replica row the row no longer shows: dismissed from the replica too.
    private func forget(_ actionID: String) {
        dismissRow(actionID)
        actions.removeAll { $0.id == actionID }
    }

    /// `keepsPress`: the answer's Retry is the same press (a `not_holder` refusal, which wrote nothing here while the
    /// press may apply on the other hub); otherwise the press id goes, so the owner's next press is a new one.
    private func answer(_ key: String, _ request: ActRequest, _ state: TowerActionState, keepsPress: Bool) {
        answers += 1
        let kept = keepsPress ? request : InboxPress.withPressID(request, nil)
        answered[key] = Answer(request: kept, state: state, seq: answers)
    }

    /// An `ok`: the row's earlier failures go (from the replica too), and a hiding verb hides it.
    private func succeeded(_ request: ActRequest, already: Bool) {
        if let pressID = request.pressID { pressApplied?(pressID) }
        let row = InboxPress.row(of: request)
        answered = answered.filter { InboxPress.row(of: $0.value.request) != row }
        for failed in actions where failed.state == .failed && InboxPress.row(of: failed) == row {
            dismissRow(failed.id)
        }
        actions.removeAll { $0.state == .failed && InboxPress.row(of: $0) == row }
        // A recipe's artifact decided through its proposal (`a<id>` on the wire, `o<id>` drawn) hides with it:
        // `InboxHiddenRows.isHidden(card:)` resolves the card through its target, feed read or not.
        if InboxPress.hides(request) {
            hidden.hideOnOK(row)
            if request.verb == .approval {
                decidedHere.insert(row)
            }
        } else if request.verb == .read, !already, let card = feed?.cards.first(where: { $0.id == request.target }), card.unread,
                  card.contentHash == request.params.contentHash {
            // Only on the version it marked: a card redrawn before the answer is a new row, not this press's.
            awaitingFeed[row] = AwaitingRead(request: request, contentHash: card.contentHash)
        }
    }

    // MARK: - The replica

    /// Observes the replica's Inbox kinds and `inbox_act` rows for the session's lifetime: a publish reaches the
    /// watch, a failed row settles its press. `outbox` retries a Not delivered action (the same call as the Not
    /// delivered list's Retry).
    func observe(store: ReplicaStore, outbox: ActionOutbox?, gate: ReplicaObservationGate? = nil) {
        guard observation == nil else { return }
        dismissRow = { id in
            do {
                _ = try store.dismissAction(id: id)
            } catch {
                Self.logger.warning("inbox action not dismissed: \(String(describing: type(of: error)), privacy: .public)")
            }
        }
        if let outbox {
            retryUndelivered = { id in _ = try await outbox.retry(id: id) }
        }
        observation = ResilientObservation(
            name: "inbox",
            reader: store.reader,
            gate: gate,
            observation: {
                ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion, ReplicaStore.pendingActionsRegion]) { db in
                    try InboxReplicaSnapshot.read(from: db, store: store)
                }
                .removeDuplicates()
            },
            onChange: { [weak self] value in self?.receive(value) }
        )
    }

    /// One replica snapshot (the observation's, or a test's).
    func receive(_ value: InboxReplicaSnapshot) {
        let previous = replica
        replica = value
        if value.cardVersion != previous.cardVersion {
            cardsPublished()
        } else if value.folderVersion != previous.folderVersion {
            transport.published()
        }
        if value.briefDayVersion != previous.briefDayVersion {
            Task { [weak self] in await self?.reloadBriefDays() }
        }
        actions = value.actions
        outbox = InboxOutboxModel(
            queued: value.actions.filter { $0.state == .pending },
            undelivered: value.actions.filter(InboxActSettlement.isUndelivered), hubName: hubName()
        )
        for row in value.actions where !settled.contains(row.id) {
            guard let settlement = InboxActSettlement.of(row, hubName: hubName()) else { continue }
            settled.insert(row.id)
            transport.settle(actionID: row.id, settlement)
            guard case .refused(code: .notHolder, _) = settlement else { continue }
            if let request = InboxPress.request(of: row), resentRequestIDs.contains(request.requestID) {
                forget(row.id)
            } else {
                reroute(row)
            }
        }
    }

    /// An applied echo of any action (the session's one applied observer): the press waiting for it answers; with
    /// none waiting (the client gave up, a relaunch) its row still hides.
    func receiveApplied(_ action: ActionRequestPayload) {
        guard action.kind == .inboxAct else { return }
        let result = action.result.flatMap { try? JSONEncoder().encode($0) }
        transport.settle(actionID: action.id, .applied(result: result))
        if let request = InboxPress.request(params: action.params),
           !inflight.values.contains(where: { $0.requestID == request.requestID }) {
            succeeded(request, already: InboxPress.already(result))
            if let note = InboxPress.note(result) { notice = note }
        }
    }

    /// A queued press this hub refused `not_holder` while no press waits on it (the client stopped waiting, or the
    /// app was relaunched; codex #8): the outbox cannot re-target a queued action, so the refusal is the cue. It is
    /// sent once to the holder as `press` sends a live refusal on (`resendNotHolder`: the same card, a free row,
    /// within the overlay's expiry after the row's creation); sent, the failed row here is dismissed. Not sent, it is
    /// dropped visibly: the Inbox on screen says a queued press was not applied (`queuedPressDropped`), and the row
    /// here is dismissed then, so a relaunch does not say it again. Except while the pair's `press_ids` support is not
    /// confirmed (a skew, a heartbeat not heard), or past its time while the other hub holds a resend of it (a
    /// replay after the app was killed): the workspace then keeps the refusal here with its Retry (`keepRefusal`), on
    /// a replay too, never inviting a new press. A press still waiting resends itself (`press`).
    /// An approval is never sent on (`carries`): its refusal stays on this hub's row, with Retry.
    /// The resend's request_id is the original's (`InboxPress.resent`): an app killed after the holder applied it but
    /// before the row here was dismissed sends it again on relaunch, and the holder's tower ledger answers that send
    /// from its stored result instead of acting twice.
    private func reroute(_ row: PendingAction) {
        guard let resend = resendNotHolder, let request = InboxPress.request(of: row), request.verb != .approval else { return }
        let pressedRow = InboxPress.row(of: request)
        guard !inflight.values.contains(where: { InboxPress.row(of: $0) == pressedRow }), rerouting[row.id] == nil else { return }
        // The row's own press id; a row queued before press ids has none, and its request id stands in (the same on
        // every relaunch, so a reroute sent twice is one press).
        let press = InboxPress.withPressID(request, request.pressID ?? request.requestID)
        rerouting[row.id] = press
        Task { [weak self] in
            let sent = await resend(InboxPress.resent(press, requestID: request.requestID), row.createdAt)
            guard let self else { return }
            // Let go by `forgetPress` (the press applied on the other hub): its row is already gone, nothing to say.
            guard rerouting.removeValue(forKey: row.id) != nil else { return }
            // Not sent because the workspace keeps the refusal (a hub without `press_ids`, a heartbeat that never
            // came): the row stays with its Retry, never dropped with the "not applied" line.
            let kept = press.pressID.map { keptRefusals.remove($0) != nil } ?? false
            if sent || (!kept && queuedPressDropped()) { forget(row.id) }
        }
    }

    /// The workspace did not send `pressID` on and its refusal must stay here with Retry (spec §2 skew, §5 heartbeat
    /// that never came): a queued reroute then keeps the row instead of dropping it (`reroute`).
    func keepRefusal(_ pressID: String) {
        keptRefusals.insert(pressID)
    }

    /// Says the line `queuedPressDropped` asks for (the Inbox on screen is this hub's).
    func noteQueuedPressDropped(hub: String) {
        notice = InboxPhoneText.queuedPressDropped(hub: hub)
    }

    /// The notice's Close.
    func dismissNotice() {
        notice = nil
    }

    /// The test seam for `observe`'s outbox and dismiss.
    func use(dismiss: @escaping (String) -> Void, retryUndelivered: @escaping (String) async throws -> Void) {
        dismissRow = dismiss
        self.retryUndelivered = retryUndelivered
    }

    /// The root list back at All with Older and the folded group closed: a hub switch, which before the iPhone Duo
    /// also rebuilt the list's own state (review M1).
    func resetList() {
        listFilter = .all
        listOlderOpen = false
        listFoldedOpen = false
        briefFolds = [:]
    }

    private func closeOlderWithNothingInIt() {
        guard listOlderOpen, let feed else { return }
        let now = Date()
        // The filter as the screen shows it (`InboxRootScreen`): All once the chosen folder is gone (review round 3).
        let filter = InboxFilterMenu(feed: feed, hidden: hidden, now: now).shown(listFilter)
        let list = InboxPhoneList(
            feed: feed, filter: filter, hidden: hidden, now: now, expanding: [], earlierFolded: true, olderOpen: false
        )
        if !list.hasOlderFold { listOlderOpen = false }
    }

    /// Asks All whatever the filter: no other filter has the group, so its list says nothing about it.
    private func closeFoldedOnceAllHasNone() {
        guard listFoldedOpen, let feed else { return }
        if InboxListModel(feed: feed, filter: .all, platform: .phone, hidden: hidden, now: Date()).folded == nil {
            listFoldedOpen = false
        }
    }

    /// The owner closed the clearing line that names the clearing of `at` (`InboxFreshStartNotice.closes`): it stays
    /// closed on this phone, for this hub, until a later clearing.
    func closeFreshStart(_ at: Int64) {
        keepFreshStartClosed(at)
        freshStartLineClosed?(at)
    }

    /// `closeFreshStart` as the workspace's other hub takes it over: kept here, told to nobody.
    func keepFreshStartClosed(_ at: Int64) {
        guard freshStartClosedAt != at else { return }
        freshStartClosed?.close(at)
        freshStartClosedAt = at
    }

    // MARK: - The screenshot tour

    /// A feed and row states as the tour shows them, with no hub behind them.
    func showForTour(
        feed: Feed?, rows: [String: InboxRowState] = [:], outbox: InboxOutboxModel = InboxOutboxModel(), briefDays: [String: InboxCard] = [:]
    ) {
        self.feed = feed
        tourRows = rows
        self.outbox = outbox
        self.briefDays = briefDays
    }

    /// A center over nothing: the tour's and the previews'.
    static func detached() -> InboxCenter {
        InboxCenter(transport: HubTransport(records: { InboxRecords() }, enqueue: { _ in throw CancellationError() }))
    }
}

/// A press as the screens and the client name it, all read off its `ActRequest`: its key (`TowerClient`'s, the
/// drawn version included, so a changed card is a new press, and a Reply's text), its row (where its state shows:
/// a ref row's `kind:id`, a card's id, a card button's `id#index`), and whether an `ok` hides that row.
enum InboxPress {
    static func key(of request: ActRequest) -> String {
        let p = request.params
        let parts: [String?] = [
            request.verb.rawValue, request.target, p.refKind.map { "\($0.rawValue):\(p.refID ?? 0)" }, p.refVerb?.rawValue,
            p.approvalVerb?.rawValue, p.always == true ? "always" : nil, p.index.map(String.init), p.contentHash,
            p.argsSHA256, p.until, p.text, p.input.map(inputDigest)
        ]
        return parts.compactMap { $0 }.joined(separator: "|")
    }

    /// Run Now's start form values (#2683), by the digest of their canonical (sorted-key) JSON: other values are
    /// another press, never answered by an earlier one's settlement.
    static func inputDigest(_ input: RawJSON) -> String {
        "input:" + SHA256.hash(data: input.data).map { String(format: "%02x", $0) }.joined()
    }

    static func row(of request: ActRequest) -> String {
        let p = request.params
        switch request.verb {
        case .ref: return "\(p.refKind?.rawValue ?? ""):\(p.refID ?? 0)"
        case .replyPropose: return "\(RefKind.inboxItem.rawValue):\(p.refID ?? 0)"
        case .press: return buttonRow(request.target, p.index ?? 0)
        // Opening marks it read in the background: never the card's state.
        case .read: return "\(request.target)@read"
        default: return request.target
        }
    }

    /// A card button's row.
    static func buttonRow(_ cardID: String, _ index: Int) -> String {
        "\(cardID)#\(index)"
    }

    static func row(of action: PendingAction) -> String? {
        request(of: action).map(row(of:))
    }

    /// The act's result says it was so already (`ActResult.already`): nothing changed, nothing to wait for.
    static func already(_ result: Data?) -> Bool {
        guard let result else { return false }
        return (try? JSONDecoder().decode(ActResult.self, from: result))?.already == true
    }

    /// The act's line about what it did not do (`ActResult.note`); nil when none.
    static func note(_ result: Data?) -> String? {
        guard let result, let note = (try? JSONDecoder().decode(ActResult.self, from: result))?.note, !note.isEmpty
        else { return nil }
        return note
    }

    /// A `not_holder` press sent on to the holder (`InboxCenter.resendNotHolder`): the same press under a request_id
    /// derived from the refused one's, never a fresh one, so every send of it (the live resend, a relaunch's
    /// `reroute` of the refused row) is one request in the holder's tower ledger, which applies it once.
    /// It carries the press's id (the original request id when the press has none), the key the towers dedupe by.
    static func resent(_ press: ActRequest, requestID: String) -> @Sendable (String) -> ActRequest {
        let resendID = "\(requestID):resend"
        let pressID = press.pressID ?? requestID
        return { _ in ActRequest(requestID: resendID, pressID: pressID, target: press.target, verb: press.verb, params: press.params) }
    }

    /// `request` under `pressID` (nil: none).
    static func withPressID(_ request: ActRequest, _ pressID: String?) -> ActRequest {
        var request = request
        request.pressID = pressID
        return request
    }

    static func hides(_ request: ActRequest) -> Bool {
        switch request.verb {
        case .ref: request.params.refVerb.map(InboxRefVerbs.hides) ?? false
        case .approval: request.params.approvalVerb != .retry
        case .done, .dismiss: true
        default: false
        }
    }

    /// The press an `inbox_act` row carries.
    static func request(of action: PendingAction) -> ActRequest? {
        request(params: action.action.params)
    }

    static func request(params: [String: JSONValue]) -> ActRequest? {
        guard let data = try? JSONEncoder().encode(params) else { return nil }
        return try? JSONDecoder().decode(ActRequest.self, from: data)
    }
}

/// Where the phone keeps the clearing line it closed (quiet start spec §1.5): the `fresh_start_at` of that clearing,
/// per hub, in the phone's own defaults. Closing on the Mac does not close it here, and each linked hub has its own;
/// the two hubs of an always-on workspace show one Inbox, so each keeps the pair's under its own key
/// (`AppEnvironment.shareFreshStartClosed`), and unlinking one deletes only that one's.
struct InboxFreshStartClosed {
    let defaults: UserDefaults
    let hubID: String

    static func key(hubID: String) -> String {
        "inbox.freshStartClosedAt.\(hubID)"
    }

    /// 0 while nothing was closed.
    var closedAt: Int64 {
        Int64(defaults.integer(forKey: Self.key(hubID: hubID)))
    }

    func close(_ at: Int64) {
        defaults.set(at, forKey: Self.key(hubID: hubID))
    }
}

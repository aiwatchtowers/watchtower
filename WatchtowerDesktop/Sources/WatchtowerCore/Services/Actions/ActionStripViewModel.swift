import Foundation
import GRDB
import WatchtowerInterface

/// The card the Inbox reading pane shows.
package enum InboxSelection: Hashable, Sendable {
    case proposal(Int64)
    case reminder(Int64)
    case output(Int64)
    case day(String) // "YYYY-MM-DD"
    case track(Int)
    case idea(Int)
    case message(Int)
    /// A built-in's failed move to Automations, by its built-in id.
    case builtinNotice(String)
}

/// The Inbox — every kind of card (C1 §5): pending agent-action proposals,
/// due reminders and open automation inbox outputs (STRIP-01 amended, spec
/// §14.4), the day cards, tracks, ideas and open messages, read as one
/// `InboxRecords.read` (the records the tower's feed names). AppState-owned so it
/// survives navigation away from the Dashboard (the `SlackAccountsViewModel`
/// house pattern): `refresh()` on appear / after a mutation, not live GRDB
/// observation — cross-process daemon/CLI writes don't fire `ValueObservation`
/// (`AgentActionFeed`'s doc comment explains why).
///
/// Composes `AgentActionFeed` rather than reimplementing its CLI plumbing —
/// approve/reject/retry route through it, so `Registry.Apply`'s exactly-once
/// claim and the envelope-error surfacing stay in one place. Every other
/// press is one `inbox.act` call (`InboxTowerWrites`, #1170): a reminder's
/// Done/Snooze, an output's opening, Done and Dismiss, a day card's and a
/// message's read mark, a track's Done, Stop watching and Restore, a
/// message's Done / Hide / Snooze. Go writes the rows; the Desktop writes
/// none of the Inbox's tables. One press per card at a time, and the card
/// leaves the strip only once its write landed. A row already gone at the
/// press is quiet: it leaves on the refresh.
@MainActor
@Observable
package final class ActionStripViewModel {
    /// Everything the list can show, as the last `refresh()` read it.
    package private(set) var feed = InboxFeedSnapshot()
    package var actionRows: [AgentAction] { feed.proposals }
    package var reminderRows: [Reminder] { feed.reminders }
    /// Open `kind='inbox'` automation outputs (read or not; neither done nor
    /// dismissed), newest first.
    package var outputRows: [AutomationOutputCard] { feed.outputs }
    /// The card the reading pane shows; set through `select(_:)`.
    package var selection: InboxSelection?
    /// Track my threads' Stopped fold is open (per session).
    package var showsStopped = false {
        didSet { rebuildSections() }
    }
    /// Days a route opened that the feed does not list (a day read
    /// already): their records are read too, so the pane can show them.
    /// The Morning brief day a route opened that the feed did not list (an
    /// older, read day): the feed requests it (`FeedRequest.day`) and Go
    /// lists it while it has a briefing or a plan. Cleared when another
    /// folder or entry is chosen.
    package internal(set) var openDay: String?
    /// Action id → "⚙ <automation> · run #<n>" for the rows an automation
    /// run proposed (`context_type='automation_run'`).
    package private(set) var actionLabels: [Int64: String] = [:]
    /// Workbench names by id, read with the feed: a chat's workbench-tool proposal pins `workbench_id` in its args,
    /// which its row and card name by the workbench's name (#2595).
    package private(set) var workbenchNames: [Int64: String] = [:]
    /// `finished_at` of the latest successful `reaction-commands` daemon run
    /// — the cheat sheet's "last check". Nil until the phase has run once.
    package private(set) var lastReactionCheck: String?
    package var lastError: String?
    /// The newest proposal of each Inbox target button the list can show
    /// (its outputs' and its proposals' `automation_output` contexts), by
    /// context id, as the last `refresh()` read it.
    package private(set) var targetProposals: [String: AgentAction] = [:]
    /// Of those, the applied rows whose task still exists.
    package private(set) var targetTasks: [Int64: Int64] = [:]
    /// The target buttons whose propose is running (one per context).
    package private(set) var proposingTargets: Set<String> = []
    /// Why a target button's last propose failed, by context id; survives
    /// navigation, cleared by the next propose that lands or exits 3 and by
    /// a read that finds a row newer than the one seen at the press.
    private var targetPressErrors: [String: TargetPressFailure] = [:]
    /// A failed press on a row with a `ref` (spec "Native row actions",
    /// Failure), by the row's record: the row keeps it with **Retry** until
    /// its next press or until the record leaves. `refresh()` keeps it
    /// (it clears only `lastError`). A proposal's failures live in
    /// `actionFeed.rowErrors`.
    package private(set) var rowErrors: [InboxSelection: InboxRowFailure] = [:]
    /// The open Reply composers by `inbox_items` id (Reply from a row): the
    /// text typed and the last refusal. Kept across refresh and navigation,
    /// dropped once the reply is proposed, on Cancel, or with its row.
    package private(set) var replyDrafts: [Int: InboxReplyDraft] = [:]
    /// Called once a `refresh()` read is done (the 30 s poll and every
    /// press included): the sidebar's Inbox badge counts the same rows, and
    /// its observation never sees the daemon's writes, so AppState refreshes
    /// the counts here (the `onRecapsChanged` precedent).
    @ObservationIgnored package var onFeedRefreshed: (@MainActor () async -> Void)?
    /// The feature registry ids turned off (AppState's feature visibility);
    /// a change re-reads, since the read gates today's placeholder on them.
    package var disabledFeatures: Set<String> = [] {
        didSet {
            folderMenu.approvalsEnabled = !disabledFeatures.contains(Self.approvalsFeatureID)
            folderMenu.disabledFeatures = disabledFeatures
            if disabledFeatures != oldValue { Task { await refresh() } }
        }
    }
    /// The Inbox's folder menu (inbox builder B): here so a folder write
    /// still running when the Inbox leaves the screen lands in the state it
    /// finds on return. Every `refresh()` re-reads it.
    package let folderMenu: InboxFolderMenuModel
    /// Needs approval's feature (`approval-cards`).
    package static let approvalsFeatureID = "approval-cards"

    private let dbPool: DatabasePool
    /// nil = the installed CLI, found at press time.
    private let cliRunner: CLIRunnerProtocol?
    private let defaults: UserDefaults
    /// The moment the list is read and laid out at (Today, Earlier, due
    /// reminders); the design shots fix it.
    package let clock: @Sendable () -> Date
    /// One write per card (board #670).
    private let pendingWrites = PendingWrites()
    private var refreshGate = ForegroundRefreshGate()
    private var pollTask: Task<Void, Never>?
    /// The refresh under way; a call meanwhile waits for it and asks for one more read.
    private var refreshTask: Task<Void, Never>?
    private var refreshAgain = false

    /// The folder the owner last picked in the menu, remembered per viewer;
    /// one that no longer exists opens the root.
    package static let folderKey = "inbox.folder"
    /// Earlier's fold (Inbox redesign: folded until the owner opens it).
    package static let earlierFoldedKey = "inbox.earlierFolded"
    /// The cards whose "▸ N more threads" fold is open (P3a).
    package static let threadFoldsKey = "inbox.expandedThreadFolds"
    /// The safety-net poll while on screen (board #731): daemon and CLI
    /// writes come from other processes, which GRDB observation cannot see.
    private static let pollInterval: Duration = .seconds(30)
    /// Exposed so a view can reuse its `inFlight`/card helpers if it ever
    /// needs to render one of these rows the way a chat surface does.
    package let actionFeed: AgentActionFeed

    /// `findCLI` is how the folder menu (and so the rows' writes) finds the
    /// binary when `cliRunner` is nil; tests pass `{ nil }` for a missing one.
    package init(
        dbPool: DatabasePool,
        cliRunner: CLIRunnerProtocol? = nil,
        defaults: UserDefaults = .standard,
        automationsWake: (() async throws -> Void)? = nil,
        clock: @escaping @Sendable () -> Date = { Date() },
        findCLI: @escaping @MainActor () -> (any CLIRunnerProtocol)? = { ProcessCLIRunner.makeDefault() }
    ) {
        self.dbPool = dbPool
        self.clock = clock
        self.cliRunner = cliRunner
        self.defaults = defaults
        self.actionFeed = AgentActionFeed(dbPool: dbPool, cliRunner: cliRunner, automationsWake: automationsWake)
        self.folderMenu = InboxFolderMenuModel(
            dbPool: dbPool, runner: { cliRunner ?? findCLI() }, clock: clock)
        self.earlierFolded = defaults.object(forKey: Self.earlierFoldedKey) as? Bool ?? true
        self.expandedThreadFolds = Set(defaults.stringArray(forKey: Self.threadFoldsKey) ?? [])
        self.listPanelHidden = defaults.bool(forKey: Self.listPanelHiddenKey)
    }

    /// `count()`, or 0 when its table does not exist yet (an older schema).
    nonisolated package static func zeroIfTableMissing(_ count: () throws -> Int) throws -> Int {
        do {
            return try count()
        } catch let error as DatabaseError where isMissingTable(error) {
            return 0
        }
    }

    /// An older schema's missing table ("no such table"), the only error the readers fold into "empty".
    nonisolated package static func isMissingTable(_ error: DatabaseError) -> Bool {
        error.resultCode == .SQLITE_ERROR && (error.message ?? "").hasPrefix("no such table")
    }

    /// The card labels for `rows`: an automation run's row gets its run's
    /// label, or "⚙ automation · run #<n>" when the run (and with it the
    /// automation) is gone. Other rows get none.
    nonisolated package static func labels(for rows: [AgentAction], runLabels: [Int64: String]) -> [Int64: String] {
        var out: [Int64: String] = [:]
        for row in rows {
            guard let runID = automationRunID(row) else { continue }
            out[row.id] = runLabels[runID] ?? "⚙ automation · run #\(runID)"
        }
        return out
    }

    /// The run an automation row was proposed by; nil for any other row.
    nonisolated package static func automationRunID(_ row: AgentAction) -> Int64? {
        guard row.contextType == AgentActionFeed.automationRunContext else { return nil }
        return Int64(row.contextID)
    }

    /// One-shot refetch of every kind (plus the automation labels and the
    /// reaction phase's last check), inside one read off the main thread. The
    /// only thing that can surface a row a subprocess (CLI action commands,
    /// the daemon's phases, an automation run) wrote. Reads only (STRIP-02).
    /// A selected card that is gone now gives way to the next row still listed;
    /// a selected folder entry to the next entry, shown in the pane but never
    /// marked read (only the owner's gesture writes a read mark).
    ///
    /// Calls never overlap: a call while a read is under way waits for it and
    /// then for one more read, so every caller returns after a read that
    /// started after its call (several waiting calls share that one read).
    package func refresh() async {
        if let running = refreshTask {
            refreshAgain = true
            await running.value
            return
        }
        let task = Task { @MainActor in
            repeat {
                refreshAgain = false
                await readFeed()
            } while refreshAgain
            refreshTask = nil
        }
        refreshTask = task
        await task.value
        await onFeedRefreshed?()
    }

    private func readFeed() async {
        lastError = nil
        let now = clock()
        let nowUTC = AutomationDates.format(now)
        let ids = towerFeed.map(InboxRecords.IDs.init(feed:)) ?? InboxRecords.IDs()
        let disabledFeatures = disabledFeatures
        do {
            // The feed, the labels and the folders in one read: the folder
            // menu, its counts and every folder's entries see the same
            // moment as the cards (the render-time check, spec "What 'open'
            // means").
            let snapshot = try await dbPool.read { db in
                let feed = try InboxRecords.read(
                    db, ids: ids, disabledFeatures: disabledFeatures, now: now)
                let runLabels = try AutomationQueries.runLabels(
                    db, runIDs: feed.proposals.compactMap(Self.automationRunID))
                let buttons = try AgentActionQueries.newestButtonProposals(
                    db, outputIDs: feed.outputs.map(\.id),
                    contextIDs: feed.proposals.filter { $0.contextType == AgentActionQueries.buttonContextType }
                        .map(\.contextID))
                let tasks = try AgentActionQueries.actionsWithTask(
                    db, actionIDs: buttons.values.filter { $0.status == "applied" }.map(\.id))
                return (
                    feed: feed,
                    buttons: buttons,
                    tasks: tasks,
                    labels: Self.labels(for: feed.proposals, runLabels: runLabels),
                    workbenches: try WorkbenchQueries.fetchAll(db),
                    lastCheck: try PipelineRunQueries.lastSuccessfulFinish(db, pipeline: "reaction-commands"),
                    folders: try InboxFolderMenuSnapshot.read(db, nowUTC: nowUTC, disabledFeatures: disabledFeatures)
                )
            }
            let before = sections
            let entriesBefore = folderEntries.map(\.id)
            feed = snapshot.feed
            actionLabels = snapshot.labels
            workbenchNames = Dictionary(snapshot.workbenches.map { ($0.id, $0.name) }) { first, _ in first }
            lastReactionCheck = snapshot.lastCheck
            targetProposals = snapshot.buttons
            targetTasks = snapshot.tasks
            targetPressErrors = targetPressErrors.filter { context, failure in
                snapshot.buttons[context]?.id == failure.seenRowID
            }
            folderMenu.receive(snapshot.folders)
            if !hasRead { restoreSavedFolder() }
            hasRead = true
            dropLeftRowErrors()
            firstReadError = nil
            rebuildSections()
            keepSelectionListed(was: before)
            keepEntryListed(was: entriesBefore)
            autoSelect()
            settleHomeOpen()
        } catch {
            // The previous feed, tree and entries stay under the error line.
            lastError = error.localizedDescription
            folderMenu.receiveFailure(error.localizedDescription)
            if !hasRead { firstReadError = error.localizedDescription }
        }
    }

    // MARK: - Folders (inbox builder B)

    /// A read has landed: before it the folders show nothing (not even
    /// today's placeholder day, which waits on the read's owner check),
    /// and the Inbox a spinner rather than its empty state.
    package private(set) var hasRead = false

    /// Why no read has landed yet: the Inbox shows an error state with
    /// Try Again in place of its spinner. Cleared by the first read that lands.
    package private(set) var firstReadError: String?

    /// The selected folder's entries: the tower's feed decides them
    /// (`towerFeed`); with no feed yet there are none.
    package var folderEntries: [InboxFolderEntry] {
        towerListed?.map(\.entry) ?? []
    }

    // MARK: - The tower (mobile Inbox spec §5.1)

    /// The pool the panes' records are read from (tests list its rows).
    package var databasePool: DatabasePool { dbPool }

    /// The tower's last feed: with one, the folders' lists, their order,
    /// counts, row texts, ref states and the badge are Go's
    /// (`InboxTowerEntries`); the GRDB read only supplies the records the
    /// panes draw. Nil until a loader is attached and has answered.
    package private(set) var towerFeed: Feed?

    /// The loader the Inbox window opens and closes (`InboxFeedLoader`).
    @ObservationIgnored package private(set) var feedLoader: InboxFeedLoader?

    /// Reads the Inbox from the tower from now on: every feed the loader
    /// gets is laid over the folders and re-reads the panes' records.
    package func attach(_ loader: InboxFeedLoader) {
        feedLoader = loader
        loader.request = { [weak self] in self?.feedRequest() ?? FeedRequest(tz: TimeZone.current.identifier) }
        loader.onFeed = { [weak self] feed in self?.receiveTowerFeed(feed) }
        if let feed = loader.feed { receiveTowerFeed(feed) }
        syncFeedWatch()
    }

    /// Every feed read's params: the whole tree (the list filters on the
    /// client, `InboxListModel`), the day a route opened, and the owner's
    /// zone, which Go's groups and brief count read (`FeedRequest.TZ`).
    package func feedRequest() -> FeedRequest {
        FeedRequest(day: openDay, tz: TimeZone.current.identifier, historyBefore: historyBefore)
    }

    /// Takes a feed: the lists switch to it at once over the records already
    /// read, and a records read follows so a new card's record arrives.
    package func receiveTowerFeed(_ feed: Feed) {
        openOlderFoldOnSelection { takeTowerFeed(feed) }
        // A feed with no older row: the fold and its open state go.
        if olderOpen, listFilter == .all, waitingGroup?.olderFold == nil { olderOpen = false }
        Task { await refresh() }
    }

    private func takeTowerFeed(_ feed: Feed) {
        let before = sections
        let entriesBefore = folderEntries.map(\.id)
        towerFeed = feed
        feedRevision += 1
        // A read that answered with the History day open: that day's answer.
        if historyDayOpen, let openDay, feedLoader?.failure == nil {
            dayAnswered = openDay
            if !retryPreviousPage { dayReadFailure = nil }
        }
        // A later page read that lands clears "‹ Previous Day"'s failed one.
        if retryPreviousPage, dayReadFailure != nil, historyBefore != nil, feedLoader?.failure == nil {
            dayReadFailure = nil
            retryPreviousPage = false
        }
        feedDay = HomeFeedBuilder.dayString(clock(), calendar: .current)
        folderMenu.towerFeed = feed
        rebuildSections()
        keepSelectionListed(was: before)
        keepEntryListed(was: entriesBefore)
        keepListFilterShown(feed)
        dropLeftThreadFolds(feed)
        autoSelect()
    }

    /// The Inbox's line about its feed (mockup §7): first load, a failed
    /// read, reconnecting, another version; nil while the list is current
    /// and when no loader is attached (the Inbox reads only the database).
    package func feedStatus(now: Date) -> InboxMacFeedStatus? {
        guard let feedLoader else { return nil }
        return InboxMacFeedStatus.resolve(
            hasList: feedLoader.feed != nil, shownAt: feedLoader.answeredAt, failure: feedLoader.failure,
            state: feedLoader.state, showsReconnectingLine: feedLoader.showsReconnectingLine, now: now)
    }

    /// The feed line's Retry or Restart: the client's retry, then a read.
    package func retryFeed() async {
        await feedLoader?.retry()
    }

    /// The feed's card `id` ("o12", "a7"); nil without a feed or such a card.
    package func feedCard(_ id: String) -> Card? {
        towerFeed?.cards.first { $0.id == id }
    }

    /// Proposal `id`'s approval card as the feed words it; nil when the
    /// feed does not list it.
    package func feedApproval(_ id: Int64) -> Approval? {
        feedCard("a\(id)")?.approval
    }

    /// What the feed says about a row's record (`Card.ref_facts`): the facts
    /// Go sends for an artifact's rows and for the Messages card's items.
    package func refFacts(_ ref: InboxRef) -> RefFacts? {
        guard let towerFeed else { return nil }
        let kind = RefKind(rawValue: ref.kind.rawValue)
        for card in towerFeed.cards where card.cardKind == .artifact || card.legacy?.kind == .messages {
            if let facts = card.refFacts.first(where: { $0.kind == kind && $0.id == ref.id }) { return facts }
        }
        return nil
    }

    /// Reads the feed now and lists it (a route asked for a day the last
    /// feed did not list), then reads the records it names.
    func rereadFeed() async {
        guard let feedLoader else { return }
        feedLoader.reload()
        while let read = feedLoader.pendingRead { await read.value }
        if let feed = feedLoader.feed { receiveTowerFeed(feed) }
        await refresh()
    }

    /// The sidebar's Inbox badge from the tower (`sidebarBadge`); nil without a feed.
    package var towerBadge: Int? {
        towerFeed.map(Self.sidebarBadge)
    }

    /// The open Inbox's badge (`towerBadge`), its feed read again first
    /// when the last answer is `maxAge` old or more: a quiet database sends
    /// no `changed` event, yet a row that ages past 7 days must leave the
    /// badge and the list (Home switches C6). A failed re-read keeps the
    /// last feed's badge. Nil while the Inbox is closed or before an answer.
    package func openFeedBadge(maxAge: TimeInterval) async -> Int? {
        guard let feedLoader, feedLoader.isOpen else { return nil }
        if let answeredAt = feedLoader.answeredAt, feedLoader.clock().timeIntervalSince(answeredAt) >= maxAge {
            feedLoader.reload()
            while let read = feedLoader.pendingRead { await read.value }
        }
        return towerBadge
    }

    /// The sidebar's Inbox badge in `feed`: only what waits on the owner
    /// and is New, the visible folders' `waiting − waitingOlder` summed
    /// (`InboxRootModel.newBadge`, Home switches spec D7: Go decides what
    /// is Older), never the unread plain cards a folder's `count` also holds.
    nonisolated package static func sidebarBadge(_ feed: Feed) -> Int {
        InboxRootModel(feed: feed, platform: .mac).newBadge
    }

    /// The tower's writer: every Inbox write is one `inbox.act` call; the
    /// Desktop writes none of the Inbox's tables itself. The app always
    /// attaches one (`attachTowerInbox`, outside XCTest). Without one — a
    /// test only — three presses keep their `watchtower` CLI verb (Propose
    /// Reply, a Reply button, a target button: each a verb Go runs, never a
    /// Swift write), the path their AUTO-09 / reply-policy tests pin; any
    /// other press fails with the daemon's sentence.
    @ObservationIgnored package private(set) var towerWrites: InboxTowerWrites?

    /// Writes the Inbox through the tower from now on, the approvals'
    /// decisions included (`AgentActionFeed.towerDecide`).
    package func attachWrites(_ writes: InboxTowerWrites) {
        towerWrites = writes
        actionFeed.towerDecide = { [weak self] decision, id in await self?.decide(decision, id) }
    }

    /// An approval's decision as `inbox.act approval` on its card `a<id>`:
    /// Approve pinned to the arguments drawn, Edit…'s changes as `patch`.
    private func decide(_ decision: AgentActionFeed.TowerDecision, _ id: Int64) async -> String? {
        guard let towerWrites else { return nil }
        let pressed = markPressed(.proposal(id))
        let params: ActParams
        switch decision {
        case let .approve(sha, patch):
            var json: WatchtowerInterface.RawJSON?
            if let patch {
                // Never approve without the owner's edits: an edit that does not encode fails the press.
                guard let encoded = try? WatchtowerInterface.RawJSON(data: Data(patch.utf8)) else {
                    settlePress(pressed, landed: false)
                    return TowerText.couldNotSend
                }
                json = encoded
            }
            params = ActParams(approvalVerb: .approve, argsSHA256: sha, patch: json)
        case let .approveAlways(sha):
            params = ActParams(approvalVerb: .approve, argsSHA256: sha, always: true)
        case .reject: params = ActParams(approvalVerb: .reject)
        case .retry: params = ActParams(approvalVerb: .retry)
        case .dismiss: params = ActParams(approvalVerb: .dismiss)
        }
        if case let .failed(sentence, _) = await towerWrites.act(target: "a\(id)", verb: .approval, params: params) {
            settlePress(pressed, landed: false)
            return sentence
        }
        settlePress(pressed, landed: true)
        return nil
    }

    /// One `inbox.act` write per card at a time, then a read. A failure stays
    /// on its row (`press`) with **Retry**, which re-sends the same request;
    /// a record gone meanwhile leaves quietly. Nil when a press on the card
    /// was already under way.
    @discardableResult
    private func towerWrite(
        _ key: CardKey,
        press: InboxRowPress? = nil,
        target: String,
        verb: ActVerb,
        params: ActParams
    ) async -> InboxTowerWrites.Outcome? {
        let towerWrites = towerWrites
        let pressed: Set<String> = if case let .card(item) = key { markPressed(item) } else { [] }
        let result = await pendingWrites.run(key) {
            lastError = nil
            let item: InboxSelection? = if press != nil, case let .card(item) = key { item } else { nil }
            if let item {
                rowErrors[item] = nil
                failedRequests[item] = nil
            }
            let outcome = await towerWrites?.act(target: target, verb: verb, params: params)
                ?? .failed(TowerText.daemonDown)
            // Landed: its row leaving is this Mac's doing; failed: another hand's, later.
            if case .failed = outcome { settlePress(pressed, landed: false) } else { settlePress(pressed, landed: true) }
            await refresh()
            if case let .failed(sentence, mayHaveLanded) = outcome {
                let gone = item.map { !isOpenRecord($0) } ?? false
                // A row's failure stays on its row only (mockup §7); a press
                // with no row says it in the Inbox-wide line.
                if let item, let press {
                    if !gone {
                        rowErrors[item] = InboxRowFailure(message: sentence, press: press)
                        // Retry sends this request again, from the list or the
                        // card (`replayFailure`).
                        failedRequests[item] = FailedRequest(key: key, press: press, target: target, verb: verb,
                                                             params: params, mayHaveLanded: mayHaveLanded)
                    }
                } else if !gone {
                    lastError = sentence
                }
            }
            return outcome
        }
        // Another press on the card was under way: this one never ran.
        if result == nil { settlePress(pressed, landed: false) }
        return result
    }

    /// The selected folder's entries and rows from the tower's feed; nil
    /// without one (or before the first local read, which brings the records).
    private var towerListed: [InboxTowerEntries.Listed]? {
        guard let towerFeed, hasRead else { return nil }
        return InboxTowerEntries.listed(
            folder: folderMenu.selectedFolderID, feed: towerFeed, records: feed,
            now: clock())
    }

    /// The selected folder's list column.
    package var folderList: InboxFolderListContent {
        let folder = folderMenu.tree.folder(folderMenu.selectedFolderID) ?? folderMenu.tree.root
        let rows = towerListed?.map(\.row) ?? []
        return InboxFolderListContent(
            folderKind: folder.kind, folderTitle: folder.title, rows: rows, selection: entrySelection)
    }

    /// The entry the reading pane shows (`InboxFolderEntry.id`); nil = none.
    package private(set) var entrySelection: String?

    /// The legacy list opened from the root (Track my threads, Idea finder,
    /// Messages): today's list for it, with its own reading pane.
    package internal(set) var legacyList: InboxLegacyList? {
        didSet { if legacyList != oldValue { rebuildSections() } }
    }

    package var selectedEntry: InboxFolderEntry? {
        guard let entrySelection else { return nil }
        return folderEntries.first { $0.id == entrySelection }
    }

    /// The menu picked a folder: its list, nothing selected yet. The pick
    /// is remembered (`inbox.folder`); a route's folder never is.
    package func selectFolder(_ id: Int64) {
        setListFilter(listFilter(forFolder: id))
    }

    /// Opens an entry: an artifact or a day writes its read mark on opening
    /// (`select`); a legacy list opens today's list for it.
    package func selectEntry(_ id: String?) async {
        if let openDay, id != "day:\(openDay)" { self.openDay = nil }
        guard let opening = showEntry(id) else { return }
        await select(opening)
    }

    /// `selectEntry` without its read mark: selects the entry, opens a
    /// legacy entry's list, and returns the card whose opening `select`
    /// still has to write (an artifact or a day), else nil.
    private func showEntry(_ id: String?) -> InboxSelection? {
        entrySelection = id
        guard let entry = selectedEntry else { return nil }
        return show(entry)
    }

    /// Shows `entry` in the pane (a legacy entry opens its list) and returns
    /// the card whose opening `select` still has to write, else nil.
    private func show(_ entry: InboxFolderEntry) -> InboxSelection? {
        if let list = entry.legacyList {
            openLegacy(list)
            return nil
        }
        switch entry {
        case let .artifact(card):
            selection = .output(card.id)
            return .output(card.id)
        case let .legacyDay(card):
            selection = .day(card.date)
            return .day(card.date)
        case let .brief(action):
            // Its agent-action card; a brief has no read mark to write.
            selection = .proposal(action.id)
            return nil
        case .legacyTracks, .legacyIdeas, .legacyMessages, .watchman, .approval, .builtinNotice:
            selection = nil
            return nil
        }
    }

    /// Opens today's list for a legacy entry, with its own reading pane.
    package func openLegacy(_ list: InboxLegacyList) {
        legacyList = list
        selection = nil
    }

    /// The first read: the folder the owner last picked, or the root when
    /// it no longer exists (or none was saved).
    private func restoreSavedFolder() {
        // Home opened the Inbox on All before its first read: All wins, and
        // the owner's saved pick stays saved for the next launch.
        listFilter = homeShowsAll ? .all : Self.storedFilter(defaults.object(forKey: Self.folderKey), tree: folderMenu.tree)
        folderMenu.select(folderID(for: listFilter))
    }

    /// Back from a legacy list to its folder.
    package func closeLegacy() {
        legacyList = nil
        selection = nil
        selectedEntryID = nil
    }

    /// The selected entry left the folder (done elsewhere, auto-resolved,
    /// closed): the next entry of the old list still listed, else the one
    /// above it, else none — as `keepSelectionListed` does for cards.
    private func keepEntryListed(was before: [String]) {
        guard let current = entrySelection else { return }
        let listed = folderEntries.map(\.id)
        guard !listed.contains(current) else { return }
        guard let index = before.firstIndex(of: current) else {
            entrySelection = nil
            return
        }
        let below = before[(index + 1)...].first(where: listed.contains)
        // A click's path without its write: a legacy entry's list opens, an
        // artifact or a day is selected, and no read mark is written — a
        // poll or refresh never marks anything read (STRIP-02).
        _ = showEntry(below ?? before[..<index].last(where: listed.contains))
    }

    // MARK: - The list panel (Inbox redesign Task 9)

    /// What the list shows ("Inbox ⌄ <filter>"), kept per viewer under
    /// `folderKey` (`storedValue`); All until the first read restores it.
    package internal(set) var listFilter: InboxListFilter = .all
    /// The list row selected (`InboxListEntry.id`); its card is in the pane.
    package private(set) var selectedEntryID: String?
    /// A route (`open(folder:select:)`) is under way: the reads it makes
    /// select nothing by themselves.
    @ObservationIgnored private var routing = false
    /// Earlier's fold ("Earlier ▸ N"), remembered; folded by default.
    package var earlierFolded: Bool {
        didSet { defaults.set(earlierFolded, forKey: Self.earlierFoldedKey) }
    }
    /// A route opened Earlier for its row: for this showing only, never saved.
    package internal(set) var earlierOpenedByRoute = false
    /// Earlier's rows are drawn: the owner unfolded it, or a route did.
    package var showsEarlier: Bool { !earlierFolded || earlierOpenedByRoute }
    /// The "Older than 7 days · M" fold is open (All only, Home switches §8):
    /// view state, never saved; a selected older row opens it, a feed without one closes it.
    package internal(set) var olderOpen = false
    /// Bumped when the fold opened for the selected row: the panel scrolls to it (never on the owner's own open).
    package internal(set) var olderScrollRequests = 0

    /// Leaving the Inbox folds back an Earlier a route opened; a row
    /// selected in it gives way to the first waiting row (no read mark), so
    /// the pane never shows a card whose row is folded away.
    private func refoldEarlier() {
        guard earlierOpenedByRoute else { return }
        earlierOpenedByRoute = false
        guard !showsEarlier, let selected = selectedEntryID,
              listModel?.groups.first(where: { $0.group == .earlier })?.entries.contains(where: { $0.id == selected })
                == true else { return }
        entrySelection = nil
        // The routed past day goes with its row: the next read (on the
        // watch's open) leaves it out, with no read while off screen.
        if let openDay, listEntries.first(where: { $0.id == selected })?.cardID == "brief-\(openDay)" {
            self.openDay = nil
        }
        _ = showListEntry(firstShownWaitingID)
    }

    /// The three filters' waiting counts (the "Inbox ⌄" menu), once per feed.
    package var switcherCounts: (all: Int, needsApproval: Int, waitingForMe: Int) {
        if let counts = switcherCache, counts.feed == feedRevision { return counts.value }
        let value: (all: Int, needsApproval: Int, waitingForMe: Int) = towerFeed.map { feed in
            (InboxRootModel(feed: feed, platform: .mac).badge,
             feed.folders.first { $0.kind == .approvals }?.waiting ?? 0,
             InboxListModel(feed: feed, filter: .waitingForMe, platform: .mac, hidden: InboxHiddenRows(), now: clock())
                .groups.first { $0.group == .waiting }?.count ?? 0)
        } ?? (0, 0, 0)
        switcherCache = (feedRevision, value)
        return value
    }
    @ObservationIgnored private var switcherCache: (feed: Int, value: (all: Int, needsApproval: Int, waitingForMe: Int))?
    /// The cards whose "▸ N more threads" fold is open (P3a), remembered;
    /// a card that leaves the feed drops out.
    package private(set) var expandedThreadFolds: Set<String>

    /// Counts the feeds received: the list's cache key.
    package private(set) var feedRevision = 0
    /// Bumped by every pick of the owner in the list (a row, a filter): the
    /// view closes what the header opened in the pane.
    package private(set) var ownerPicks = 0

    // MARK: The card pane (Inbox redesign Task 10; `ActionStripViewModel+CardPane.swift`)

    /// The card pane's segment; a card without it shows its first (`shownSegment`).
    package var cardSegment: InboxCardSegment = .card
    /// History's page: nil is the newest days, else the days before this date (`FeedRequest.historyBefore`).
    package internal(set) var historyBefore: String?
    /// A History day is being read (`openHistoryDay`): no "Nothing for this day" meanwhile.
    package internal(set) var openingDay = false
    /// The list panel is hidden (the header's toggle, ⌥⌘S), remembered per viewer.
    package var listPanelHidden: Bool {
        didSet { defaults.set(listPanelHidden, forKey: Self.listPanelHiddenKey) }
    }
    package static let listPanelHiddenKey = "inbox.listPanelHidden"
    /// The selected row as last listed: the gone pane's title once its card left.
    package internal(set) var lastSelectedEntry: InboxListEntry?
    /// The owner picked the selected row: when its card leaves the feed the
    /// pane says so and the selection stays (spec failure table, Review Focus 4).
    @ObservationIgnored var selectionIsOwners = false
    /// The rows a press made here acts on (`markPressed`): their card
    /// leaving is this Mac's doing, so the next waiting row opens instead
    /// of "This card is gone". A failed press takes its rows back out.
    @ObservationIgnored package internal(set) var pressedEntryIDs: Set<String> = []
    /// The rows this Mac's own Move Automation to Folder took out of this
    /// filter: the next row opens, though the card is still in the feed.
    @ObservationIgnored var movedEntryIDs: Set<String> = []
    /// The History day whose read answered (`openHistoryDay`): only then can it be missing.
    package internal(set) var dayAnswered: String?
    /// Why the read of a History day, or of the page before it, failed (Retry reads it again).
    package internal(set) var dayReadFailure: String?
    /// The failed read was "‹ Previous Day"'s page before the day (`openPreviousDay`).
    @ObservationIgnored var retryPreviousPage = false
    /// `filterListing`'s answer for one row, per feed, filter and folds.
    @ObservationIgnored var listingCache: (key: String, value: ListingAnswer?)?
    /// History has a past day open beside the brief's row (`openHistoryDay`):
    /// that day's own card is kept out of the list.
    @ObservationIgnored var historyDayOpen = false
    /// The primary buttons on screen, as drawn (`ShownPrimary`): ⌘↩ runs one of these, never a press rebuilt from a newer feed.
    @ObservationIgnored package var shownPrimaries: [String: ShownPrimary] = [:]
    /// The list panel took the keyboard on its first appearance: later
    /// appearances leave it where it is (a composer a route opened keeps it).
    @ObservationIgnored package var listTookKeyboard = false
    private struct ListKey: Equatable {
        let feed: Int
        let filter: InboxListFilter
        /// A card kept out of the list (the History day open, `historyHiddenCard`).
        let hiddenCard: String?
        let folds: Set<String>
        let olderOpen: Bool
        /// The minute the rows' ages and day groups are told at.
        let minute: Int
    }
    @ObservationIgnored private var listCache: (key: ListKey, model: InboxListModel?)?

    /// The list over the tower's feed: Go's groups, counts and order
    /// (`InboxListModel`), filtered here; nil without a feed. Built once per
    /// feed, filter, open folds and minute.
    package var listModel: InboxListModel? {
        let now = clock()
        let hiddenCard = historyHiddenCard
        let key = ListKey(feed: feedRevision, filter: listFilter, hiddenCard: hiddenCard, folds: expandedThreadFolds,
                          olderOpen: olderOpen, minute: Int(now.timeIntervalSince1970 / 60))
        if let listCache, listCache.key == key { return listCache.model }
        let model = towerFeed.map { feed in
            var feed = feed
            if let hiddenCard { feed.cards.removeAll { $0.id == hiddenCard } }
            return InboxListModel(feed: feed, filter: listFilter, platform: .mac, hidden: InboxHiddenRows(), now: now,
                                  expanding: expandedThreadFolds, olderOpen: olderOpen)
        }
        listCache = (key, model)
        return model
    }

    /// Every listed row, in the list's order (folded Earlier rows and the
    /// Older fold's rows included, open or not).
    package var listEntries: [InboxListEntry] {
        listModel?.groups.flatMap(\.listedEntries) ?? []
    }

    package var selectedListEntry: InboxListEntry? {
        guard let selectedEntryID else { return nil }
        return listEntries.first { $0.id == selectedEntryID }
    }

    /// The selected row's card as the pane draws it (its record from the last
    /// GRDB read); nil while nothing is selected or the record is not read yet.
    package var selectedCardEntry: InboxFolderEntry? {
        guard let entry = paneEntry, let towerFeed, hasRead else { return nil }
        return InboxTowerEntries.entry(cardID: entry.cardID, feed: towerFeed, records: feed, now: clock())
    }

    /// The menu picked a filter: the list shows it, the first waiting row
    /// selected (never marked read). The pick is remembered (`folderKey`).
    package func setListFilter(_ filter: InboxListFilter) {
        cancelHomeOpen()
        // A route's day leaves with `navigate`'s read below.
        openDay = nil
        listFilter = filter
        defaults.set(Self.storedValue(filter), forKey: Self.folderKey)
        folderMenu.select(folderID(for: filter))
        feedLoader?.navigate(to: folderMenu.selectedFolderID)
        entrySelection = nil
        legacyList = nil
        selection = nil
        resetCardPane()
        selectedEntryID = nil
        ownerPicks += 1
        autoSelect()
    }

    /// Selects row `id` and shows its card. Only the owner's own click or
    /// key (`byOwner`) writes the card's read mark (STRIP-02).
    package func selectListEntry(_ id: String?, byOwner: Bool) async {
        await selectListEntryNow(id, byOwner: byOwner)?.value
    }

    /// `selectListEntry`, the selection moved before it returns; the owner's
    /// read mark is written by the task returned (nil: nothing to write).
    @discardableResult
    package func selectListEntryNow(_ id: String?, byOwner: Bool) -> Task<Void, Never>? {
        // A route's older day stays requested only while its brief is shown.
        if let openDay, listEntries.first(where: { $0.id == id })?.cardID != "brief-\(openDay)" {
            // The route's older day leaves the feed with the next read.
            self.openDay = nil
            feedLoader?.reload()
        }
        if byOwner {
            ownerPicks += 1
            cancelHomeOpen()
        }
        // A row another filter lists (a route, Home): that filter, so its card shows.
        if byOwner, let id, !isListed(entryID: id), let listing = filterListing(id) { showFilter(listing.filter) }
        let opening = showListEntry(id)
        if byOwner { selectionIsOwners = id != nil }
        guard let opening, byOwner else { return nil }
        return Task { await self.select(opening) }
    }

    // MARK: - Opened from Home (Task 15; the functions: `ActionStripViewModel+HomeOpen.swift`)

    /// Home's Reply whose composer opens after a read holds its item.
    package internal(set) var pendingReply: Int?
    /// The card Home opened, waiting for a read that lists it.
    @ObservationIgnored var pendingHomeCard: String?
    /// The loader's `requested` at Home's press: only a read asked for after it settles the open.
    @ObservationIgnored var homeOpenRequest = 0
    /// A cold Inbox's first read keeps Home's All (`restoreSavedFolder`).
    @ObservationIgnored var homeShowsAll = false

    /// The automatic selection (entering the Inbox, a filter picked, the
    /// selected row gone): the first waiting row drawn, or none (never a row
    /// inside a closed Older fold). It writes nothing.
    /// A row still listed stays selected; a card a route or a legacy list
    /// put in the pane stays there while no row is selected.
    package func autoSelect() {
        guard !routing else { return }
        if isListed(entryID: selectedEntryID) {
            lastSelectedEntry = selectedListEntry
            // Its card's record arrived after the row was selected: show it
            // now (a route's own selection is left as it is).
            if selection == nil, legacyList == nil, entrySelection == nil { _ = showListEntry(selectedEntryID) }
            return
        }
        // The owner's row: shown under a filter that lists it, or, once it
        // left the feed by another hand, "This card is gone" — the
        // selection does not jump by itself.
        if keepsOwnersSelection() { return }
        if selectedEntryID == nil, selection != nil || legacyList != nil || entrySelection != nil { return }
        _ = showListEntry(firstShownWaitingID)
    }

    /// Opens or closes card `cardID`'s "▸ N more threads" fold (P3a).
    /// Folding a selected thread row away selects the card's first shown
    /// row instead, without a read mark.
    package func toggleThreadFold(_ cardID: String) {
        if expandedThreadFolds.contains(cardID) {
            expandedThreadFolds.remove(cardID)
        } else {
            expandedThreadFolds.insert(cardID)
        }
        defaults.set(expandedThreadFolds.sorted(), forKey: Self.threadFoldsKey)
        if let selected = selectedEntryID, !isListed(entryID: selected),
           let row = listEntries.first(where: { $0.cardID == cardID }) {
            _ = showListEntry(row.id)
        }
    }

    /// A press on an exploded row (P3b): one `inbox.act ref` on that row's
    /// ref (`InboxListEntry.refRequest`), never on the card.
    /// The press is keyed by the row's record, as the card's own row
    /// actions are: the card pane's buttons for it wait meanwhile, and a
    /// failure stays on the row (`rowErrors`) with Retry, in the list and in the card.
    package func pressThread(_ entryID: String, verb: RefVerb, until: String? = nil) async {
        guard let entry = entry(entryID),
              let request = entry.refRequest(verb, requestID: "", until: until),
              let record = threadRecord(entryID) else { return }
        await towerWrite(.card(record), press: Self.rowPress(verb, until: until), target: request.target,
                         verb: request.verb, params: request.params)
    }

    /// Retry under a list row: the failed request its record holds, sent
    /// again exactly (`replayFailure`).
    package func retryThread(_ entryID: String) async {
        guard let record = threadRecord(entryID) else { return }
        _ = await replayFailure(record)
    }

    /// Row `entryID`'s failure can be sent again from the list: a request
    /// the strip made is kept with it. A press only the card's own handler
    /// makes (an idea verdict, Make a Task) shows its message alone there.
    package func canRetryEntry(_ entryID: String) -> Bool {
        guard let record = threadRecord(entryID) else { return false }
        return rowErrors[record] != nil && failedRequests[record] != nil
    }

    /// Sends `record`'s failed request again (`replayed`); false when none
    /// is kept (the caller repeats its own press).
    package func replayFailure(_ record: InboxSelection) async -> Bool {
        guard rowErrors[record] != nil, let failed = failedRequests[record] else { return false }
        await towerWrite(failed.key, press: failed.press, target: failed.target, verb: failed.verb,
                         params: Self.replayed(failed.params, press: failed.press,
                                               mayHaveLanded: failed.mayHaveLanded, now: clock()))
        return true
    }

    /// A row's failed `inbox.act` request, kept with its `rowErrors` entry.
    private struct FailedRequest {
        let key: CardKey
        let press: InboxRowPress
        let target: String
        let verb: ActVerb
        let params: ActParams
        /// Sent with no final answer (`Outcome.failed`): it may have landed.
        let mayHaveLanded: Bool
    }

    @ObservationIgnored private var failedRequests: [InboxSelection: FailedRequest] = [:]

    /// A press on row `entryID`'s record is under way: its buttons wait.
    package func isWritingEntry(_ entryID: String) -> Bool {
        threadRecord(entryID).map(isWriting) ?? false
    }

    /// Why the last press on row `entryID`'s record failed, while it stays.
    package func entryFailure(_ entryID: String) -> String? {
        threadRecord(entryID).flatMap { rowErrors[$0]?.message }
    }

    /// The record an exploded row stands for, from its ref key ("idea:5").
    private func threadRecord(_ entryID: String) -> InboxSelection? {
        guard let ref = threadRef(entryID) else { return nil }
        return InboxRef(kind: ref.kind, id: ref.id).selection
    }

    /// The ref an exploded row's requests name (any verb names the same ref).
    private func threadRef(_ entryID: String) -> (kind: InboxRef.Kind, id: Int64)? {
        guard let params = entry(entryID)?.refRequest(.resolve, requestID: "")?.params,
              let kind = params.refKind.flatMap({ InboxRef.Kind(rawValue: $0.rawValue) }),
              let id = params.refID else { return nil }
        return (kind, id)
    }

    /// A list press as its record's row press (what Retry repeats).
    nonisolated static func rowPress(_ verb: RefVerb, until: String? = nil) -> InboxRowPress {
        switch verb {
        case .dismiss: .hide
        case .snooze: .snoozeHour
        case .approve: .approve
        case .reject: .reject
        case .stop: .stopWatching
        case .notNow: .notNow(until: until ?? "")
        default: .done
        }
    }

    /// Move Automation to Folder ▸ (the row's context menu): the
    /// card's automation routes to `folderID` (`InboxFoldersCLI.route` at
    /// the menu's revision, through `folderMenu`), which moves all its cards.
    /// Never retried: a lost race says so (`InboxFolderMenuModel.routeMenuChanged`).
    package func moveCard(_ cardID: String, to folderID: Int64) async {
        guard let card = feedCard(cardID), Self.isMovable(card), let automation = card.automation else { return }
        // The rows of every card of the automation leave this filter by this Mac's own move.
        let moved = Set(listEntries.filter { feedCard($0.cardID)?.automation?.id == automation.id }.map(\.id))
        movedEntryIDs.formUnion(moved)
        if let reason = await folderMenu.route(automation.id, to: .folder(folderID)) {
            movedEntryIDs.subtract(moved)
            lastError = Self.moveFailure(reason)
            return
        }
        feedLoader?.reload()
        await refresh()
    }

    /// An artifact with an automation behind it; approvals and legacy cards never move.
    nonisolated package static func isMovable(_ card: Card) -> Bool {
        card.automation != nil && card.approval == nil && card.legacy == nil && !isReserved(card)
            && (card.cardKind == .artifact || card.cardKind == .notice) && card.id.hasPrefix("o")
    }

    /// Needs approval's own recipe card (a view of an approval or a reminder,
    /// STRIP-01): never moved, marked read or closed from the list.
    nonisolated package static func isReserved(_ card: Card) -> Bool {
        card.automation?.builtinID == approvalsBuiltinID
    }

    nonisolated package static let approvalsBuiltinID = "needs-approval"

    /// A due reminder: native, or Needs approval's recipe card with no
    /// proposal (Task 6's `InboxCardClass`).
    nonisolated package static func isReminder(_ card: Card) -> Bool {
        card.approval == nil && card.cardKind != .approvalNative
            && (card.cardKind == .reminder || isReserved(card))
    }

    /// The reminder a reminder card acts on: its own (`r<id>`), or the
    /// recipe card's reminder ref; nil when it carries none.
    nonisolated package static func reminderID(_ card: Card) -> Int64? {
        if card.cardKind == .reminder, card.id.first == "r" { return Int64(card.id.dropFirst()) }
        return card.refFacts.first { $0.kind == .reminder }?.id
    }

    nonisolated package static func moveFailure(_ reason: String) -> String {
        "Couldn't move it: \(reason)"
    }

    /// Mark as Read: an unread artifact's or day's read mark (the opening's
    /// `inbox.act read`). Go has no unread verb, so nothing marks unread.
    /// `card` is the card as its row showed it: an output is marked at that
    /// version (`contentHash`), never at one rewritten since.
    package func markCardRead(_ card: Card) async {
        guard let item = Self.readSelection(card.id) else { return }
        if case let .output(id) = item {
            await towerWrite(.opening(item), target: card.id, verb: .read, params: ActParams(contentHash: card.contentHash))
            return
        }
        guard let opening = towerOpening(item) else { return }
        await towerWrite(.opening(item), target: opening.target, verb: .read, params: opening.params)
    }

    /// The card can be marked read from the list: it is unread, has a read
    /// mark, and is not Needs approval's own.
    package func canMarkRead(_ card: Card) -> Bool {
        card.unread && !Self.isReserved(card) && Self.readSelection(card.id) != nil
    }

    nonisolated static func readSelection(_ cardID: String) -> InboxSelection? {
        if cardID.hasPrefix("brief-") { return .day(String(cardID.dropFirst("brief-".count))) }
        guard cardID.first == "o", let id = Int64(cardID.dropFirst()) else { return nil }
        return .output(id)
    }

    /// The filter a folder id reads as: the root is All, Needs approval its own.
    package func listFilter(forFolder id: Int64) -> InboxListFilter {
        let tree = folderMenu.tree
        if id == tree.approvals?.id { return .needsApproval }
        if id == tree.root.id || tree.folder(id) == nil { return .all }
        return .folder(id)
    }

    /// The folder whose entries back `filter` (the folder menu's selection).
    func folderID(for filter: InboxListFilter) -> Int64 {
        let tree = folderMenu.tree
        switch filter {
        case let .folder(id): return tree.folder(id) == nil ? tree.root.id : id
        case .needsApproval: return (tree.approvals ?? tree.root).id
        case .all, .waitingForMe: return tree.root.id
        }
    }

    func isListed(entryID: String?) -> Bool {
        guard let entryID else { return false }
        return listEntries.contains { $0.id == entryID }
    }

    /// `selectListEntry` without its read mark.
    func showListEntry(_ id: String?) -> InboxSelection? {
        if id != selectedEntryID { resetCardPane() }
        openOlderFoldOnSelection { selectedEntryID = id }
        // Never blank: the gone pane's title is the row as last seen.
        if let shown = paneEntry { lastSelectedEntry = shown } else if id == nil { lastSelectedEntry = nil }
        entrySelection = nil
        guard let entry = selectedCardEntry else {
            legacyList = nil
            selection = nil
            return nil
        }
        if entry.legacyList == nil { legacyList = nil }
        return show(entry)
    }

    /// A folder the filter names was hidden or deleted: the list shows All.
    private func keepListFilterShown(_ feed: Feed) {
        guard case let .folder(id) = listFilter,
              !Self.folderIDs(InboxRootModel(feed: feed, platform: .mac).rows).contains(id) else { return }
        // All of it at once: the list, the stored pick and the menu's folder
        // (which "+" routes a new automation to).
        listFilter = .all
        folderMenu.select(folderMenu.tree.root.id)
        // The saved pick changes only when it named that folder (a route's
        // folder is never saved, and the owner's own pick stays).
        if let saved = defaults.object(forKey: Self.folderKey), !(saved is String),
           (saved as? NSNumber)?.int64Value == id {
            defaults.set(Self.storedValue(.all), forKey: Self.folderKey)
        }
    }

    /// The folders a card can move to: the root and every shown folder
    /// (none under a hidden one), as the menu's rows.
    package var moveDestinations: [InboxFolderRow] {
        guard let towerFeed else { return [] }
        let shown = Self.folderIDs(InboxRootModel(feed: towerFeed, platform: .mac).rows)
        return folderMenu.content.rows.filter { $0.kind == .root || ($0.kind == .owner && shown.contains($0.id)) }
    }

    /// The menu's folders, every level.
    nonisolated package static func folderIDs(_ rows: [WatchtowerInterface.InboxFolderRow]) -> Set<Int64> {
        rows.reduce(into: Set<Int64>()) { ids, row in
            ids.insert(row.folder.id)
            ids.formUnion(folderIDs(row.children))
        }
    }

    private func dropLeftThreadFolds(_ feed: Feed) {
        let kept = expandedThreadFolds.filter { id in feed.cards.contains { $0.id == id } }
        guard kept != expandedThreadFolds else { return }
        expandedThreadFolds = kept
        defaults.set(kept.sorted(), forKey: Self.threadFoldsKey)
    }

    /// A route (`open(folder:select:)`) ends in the list: its folder as the
    /// filter (not remembered) and the row of the card it opened.
    private func showRouteInList() {
        listFilter = listFilter(forFolder: folderMenu.selectedFolderID)
        let target = entrySelection ?? legacyList.map { InboxFolderEntry.legacy($0).id }
        guard let target, let towerFeed else {
            if selectedEntryID != nil { resetCardPane() }
            selectedEntryID = nil
            return
        }
        let now = clock()
        let routed = listEntries.first { entry in
            InboxTowerEntries.entry(cardID: entry.cardID, feed: towerFeed, records: feed, now: now)?.id == target
        }
        if routed?.id != selectedEntryID { resetCardPane() }
        openOlderFoldOnSelection { selectedEntryID = routed?.id }
        lastSelectedEntry = routed
        // A row in folded Earlier: the fold opens, so the row shows.
        let earlier = listModel?.groups.first { $0.group == .earlier }?.entries ?? []
        if let selectedEntryID, earlier.contains(where: { $0.id == selectedEntryID }) { earlierOpenedByRoute = true }
    }

    /// `filter` as `folderKey` keeps it: a folder as its id (the old build's
    /// form, so it still opens that folder), the rest as a word.
    nonisolated package static func storedValue(_ filter: InboxListFilter) -> Any {
        switch filter {
        case .all: "all"
        case .needsApproval: "needs-approval"
        case .waitingForMe: "waiting-for-me"
        case let .folder(id): NSNumber(value: id)
        }
    }

    /// What `folderKey` holds, as a filter over `tree` (N3): nothing → All;
    /// an old build's folder id → Needs approval, the root's → All, an owner
    /// folder's → that folder, one gone since → All; a word → its filter.
    nonisolated package static func storedFilter(_ value: Any?, tree: InboxFolderTree) -> InboxListFilter {
        if let number = value as? NSNumber, !(value is String) {
            let id = number.int64Value
            if id == tree.approvals?.id { return .needsApproval }
            guard let folder = tree.folder(id), folder.kind == .owner else { return .all }
            return .folder(id)
        }
        switch value as? String {
        case "needs-approval"?: return .needsApproval
        case "waiting-for-me"?: return .waitingForMe
        default: return .all
        }
    }

    // MARK: - Needs approval's note

    /// The note's press state (Turn On under way, its failure).
    package let approvalsNote = NeedsApprovalNoteModel()

    /// The note Needs approval shows (off, stopped, last run failed), or nil.
    package var approvalsNoteState: NeedsApprovalNoteContent.State? {
        folderMenu.snapshot.needsApproval.noteState(featureOn: !disabledFeatures.contains(Self.approvalsFeatureID))
    }

    package var approvalsNoteContent: NeedsApprovalNoteContent? {
        approvalsNote.content(approvalsNoteState)
    }

    /// The note's button: Turn On (off, stopped) through `turnOn` — the
    /// built-in card's own `AppState.setBuiltinEnabled(["approval-cards"],
    /// on: true)` — or Run History through `runHistory(automation, run)`.
    package func pressApprovalsNote(
        turnOn: () async -> String?,
        runHistory: (Int64, Int64?) -> Void
    ) async {
        guard let state = approvalsNoteState else { return }
        switch state {
        case .off, .stopped:
            await approvalsNote.turnOn(on: state, turnOn) { await refresh() }
        case .lastRunFailed:
            guard let target = NeedsApprovalNoteModel.runHistory(folderMenu.snapshot.needsApproval) else { return }
            runHistory(target.automationID, target.runID)
        }
    }

    /// The open legacy list as the feed lists it (`InboxTowerEntries.sections`); empty while
    /// none is open. Rebuilt on each read and when the list or its Stopped
    /// fold changes.
    package private(set) var sections: [InboxSection] = []

    private func rebuildSections() {
        guard let legacyList else {
            sections = []
            return
        }
        sections = towerFeed.map {
            InboxTowerEntries.sections(
                legacyList, feed: $0, records: feed, now: clock(), calendar: .current, showsStopped: showsStopped)
        } ?? []
    }

    /// The selected card left the list (resolved elsewhere, auto-resolved,
    /// dismissed): the next row of the old list still listed, else the one
    /// above it, else none. Outside a legacy list the card stays open while
    /// the read still holds it (a folder's entries follow `keepEntryListed`).
    private func keepSelectionListed(was before: [InboxSection]) {
        guard let current = selection else { return }
        guard legacyList != nil else {
            if !feedHolds(current) { selection = nil }
            return
        }
        let listed = sections.flatMap(\.items).map(\.id)
        guard !listed.contains(current) else { return }
        let old = before.flatMap(\.items).map(\.id)
        guard let index = old.firstIndex(of: current) else {
            selection = nil
            return
        }
        let below = old[(index + 1)...].first(where: listed.contains)
        selection = below ?? old[..<index].last(where: listed.contains)
    }

    /// Routing entry (old links, Home, a built-in's Show in Inbox): opens
    /// `folder` (nil = the folder that lists `entry`, else the root; a
    /// folder that no longer exists opens the root) and `entry` in it.
    /// - A track, an idea or a message opens its legacy list (Track my
    ///   threads, Idea finder, Messages) over the root with its card
    ///   selected when listed: a stopped track opens the Stopped fold, a
    ///   merged idea the idea it was merged into.
    /// - A day opens its Morning brief entry in the root; a day the feed
    ///   does not list is asked for (`openDay`), and Go lists it only while
    ///   it has a briefing or a plan: otherwise nothing is selected.
    /// - A thread brief applied in the last 24 hours opens its root entry.
    /// - An automation card opens the folder that lists it; a proposal, a
    ///   reminder, a notice or one of Needs approval's cards opens Needs
    ///   approval.
    /// Anything not listed selects nothing, so the pane never opens on a
    /// card the next refresh would drop. The route's folder is not
    /// remembered (`inbox.folder` keeps the owner's own pick).
    package func open(folder: Int64?, select entry: InboxRoute.Entry?) async {
        routing = true
        defer { routing = false }
        await refresh()
        closeLegacy()
        entrySelection = nil
        if let folder { folderMenu.select(folderMenu.tree.folder(folder) == nil ? folderMenu.tree.root.id : folder) }
        switch entry {
        case nil:
            if folder == nil { folderMenu.select(folderMenu.tree.root.id) }
        case let .legacy(list):
            showLegacy(list)
        case .watchman:
            folderMenu.select(folderMenu.tree.root.id)
            let id = InboxFolderEntry.watchman.id
            entrySelection = folderEntries.contains { $0.id == id } ? id : nil
        case let .card(item):
            await openCard(item, keepFolder: folder != nil)
        }
        showRouteInList()
    }

    /// A legacy entry's list over the root, its entry selected.
    private func showLegacy(_ list: InboxLegacyList) {
        folderMenu.select(folderMenu.tree.root.id)
        entrySelection = InboxFolderEntry.legacy(list).id
        openLegacy(list)
    }

    /// The card `item` in the folder or legacy list that lists it
    /// (`keepFolder`: the route named the folder, which stays selected).
    private func openCard(_ item: InboxSelection, keepFolder: Bool) async {
        let tree = folderMenu.tree
        func show(_ folder: Int64, _ entry: String?) {
            if !keepFolder { folderMenu.select(folder) }
            entrySelection = entry
            if let entry, !folderEntries.contains(where: { $0.id == entry }) { entrySelection = nil }
        }
        switch item {
        case .track(let id):
            showLegacy(.tracks)
            if !isListed(item), feed.stoppedTracks.contains(where: { $0.track.id == id }) {
                showsStopped = true
            }
            await select(isListed(item) ? item : nil)
        case .idea(let id):
            showLegacy(.ideas)
            let listed = isListed(item) ? id : await mergeTarget(of: id)
            await select(listed.map(InboxSelection.idea))
        case .message:
            showLegacy(.messages)
            await select(isListed(item) ? item : nil)
        case .day(let date):
            // A day the feed does not list (read, not today) is asked for:
            // Go lists it while it has a briefing or a plan; a day with
            // neither stays unlisted and nothing is selected.
            if !folderEntries.contains(where: { $0.id == "day:\(date)" }) {
                openDay = date
                await rereadFeed()
            }
            show(tree.root.id, "day:\(date)")
            if entrySelection != nil { await select(item) }
        case .output(let id):
            let folder = towerFeed?.cards.first { $0.id == "o\(id)" }?.folderID ?? tree.root.id
            if folder == tree.approvals?.id {
                // The recipe's card for an approval is drawn only through its approval.
                show(folder, nil)
                return
            }
            show(folder, "artifact:\(id)")
            if entrySelection != nil { await select(item) }
        case let .proposal(id):
            openProposal(id, show: show)
        case let .reminder(id):
            show((tree.approvals ?? tree.root).id, "approval:reminder:\(id)")
        case .builtinNotice(let builtinID):
            show((tree.approvals ?? tree.root).id, "notice:\(builtinID)")
        }
    }

    /// A proposal's card through `openCard`'s `show`: a thread brief applied
    /// in the last 24 hours is a root entry of its own (ask #609); any other
    /// proposal is selected in Needs approval's stack, so the stack scrolls to it.
    private func openProposal(_ id: Int64, show: (Int64, String?) -> Void) {
        let tree = folderMenu.tree
        guard feed.briefs.contains(where: { $0.id == id }) else {
            show((tree.approvals ?? tree.root).id, "approval:action:\(id)")
            return
        }
        show(tree.root.id, "brief:\(id)")
        if entrySelection != nil { selection = .proposal(id) }
    }

    /// The listed idea a merged one ended up in (merges can chain), or nil.
    private func mergeTarget(of id: Int) async -> Int? {
        do {
            let ids = try await dbPool.read { db -> [Int] in
                var chain: [Int] = []
                var next = try IdeaQueries.fetchOne(db, id: id)?.mergedIntoID
                while let current = next, chain.count < Self.mergeHops, !chain.contains(current) {
                    chain.append(current)
                    next = try IdeaQueries.fetchOne(db, id: current)?.mergedIntoID
                }
                return chain
            }
            return ids.first { isListed(.idea($0)) }
        } catch {
            lastError = error.localizedDescription
            return nil
        }
    }

    private static let mergeHops = 8

    /// The last read still holds `item` as an open card (today's day is
    /// always held: its placeholder stands in for it).
    private func feedHolds(_ item: InboxSelection) -> Bool {
        switch item {
        case let .output(id): feed.outputs.contains { $0.id == id }
        case let .proposal(id): (feed.proposals + feed.briefs).contains { $0.id == id }
        case let .reminder(id): feed.reminders.contains { $0.id == id }
        case let .builtinNotice(id): feed.builtinNotices.contains { $0.builtinID == id }
        case let .day(date):
            date == HomeFeedBuilder.dayString(clock(), calendar: .current) || feed.days.contains { $0.date == date }
        case let .track(id): (feed.tracks + feed.stoppedTracks).contains { $0.track.id == id }
        case let .idea(id): feed.ideas.contains { $0.id == id }
        case let .message(id): feed.messages.contains { $0.item.id == id }
        }
    }

    private func isListed(_ item: InboxSelection) -> Bool {
        sections.contains { $0.items.contains { $0.id == item } }
    }

    // MARK: - Polling (board #731)

    /// The Inbox went on or off screen: off screen the poll skips; back on
    /// screen after a skipped tick, one refresh at once. On screen starts the
    /// 30 s poll the first time.
    package func setOnScreen(_ onScreen: Bool) {
        if !onScreen { refoldEarlier() }
        if !onScreen, inboxShown { cancelHomeOpen() }
        if refreshGate.setOnScreen(onScreen) { onScreenRefresh = Task { await refresh() } }
        if onScreen { startPolling() }
        inboxShown = onScreen
        syncFeedWatch()
    }

    /// The app's windows went on or off screen (`AppState.applyUIVisibility`):
    /// the tower's change watch stays open only while the Inbox is shown in
    /// a window on screen, never while the app sits in the tray.
    package func setWindowOnScreen(_ onScreen: Bool) {
        windowShown = onScreen
        syncFeedWatch()
        // Back after midnight passed off screen: the feed of the new day
        // (once; the watch's own read, if it opened, already is one).
        // With the Inbox hidden, opening it reads anyway (`InboxFeedLoader.open`).
        if onScreen, inboxShown, feedLoader?.pendingRead == nil { reloadFeedOnNewDay() }
    }

    @ObservationIgnored private var inboxShown = false
    @ObservationIgnored private var windowShown = true

    private func syncFeedWatch() {
        guard let feedLoader else { return }
        if inboxShown && windowShown { feedLoader.open() } else { feedLoader.close() }
    }

    /// The refresh `setOnScreen` started — held so tests can await it.
    package private(set) var onScreenRefresh: Task<Void, Never>?

    /// One tick of the 30 s poll (its loop's body; tests call it directly).
    package func pollTick() async {
        guard refreshGate.tick() else { return }
        if windowShown { reloadFeedOnNewDay() }
        await refresh()
    }

    /// The local day the last feed was read on: past midnight with no write
    /// anywhere, Go's groups (Today, Earlier) are a day old until a read.
    @ObservationIgnored private var feedDay: String?

    /// A poll past local midnight reads the feed again (with the zone).
    private func reloadFeedOnNewDay() {
        let today = HomeFeedBuilder.dayString(clock(), calendar: .current)
        // `feedDay` moves only when a feed lands (`receiveTowerFeed`): a
        // failed read is tried again on the next poll.
        guard let feedDay, feedDay != today else { return }
        feedLoader?.reload()
    }

    private func startPolling() {
        guard pollTask == nil else { return }
        let interval = Self.pollInterval
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: interval)
                guard !Task.isCancelled, let self else { break }
                await self.pollTick()
            }
        }
    }

    /// A reminder's Done or Snooze is being written: its buttons wait.
    package func isWriting(reminder id: Int64) -> Bool {
        isWriting(.reminder(id))
    }

    /// An output's Done, Dismiss or Reply press is under way: its buttons
    /// wait (its opening does not hold them).
    package func isWriting(output id: Int64) -> Bool {
        isWriting(.output(id))
    }

    /// A press on `item`'s card is under way: its buttons wait (an opening does not hold them).
    package func isWriting(_ item: InboxSelection) -> Bool {
        pendingWrites.isPending(CardKey.card(item))
    }

    /// Done on a reminder: `inbox.act ref` (STRIP-02); Go runs the
    /// reminder's approval hook (`inbox approvals changed`) in the same call.
    package func markReminderDone(_ id: Int64) async {
        await towerWrite(.card(.reminder(id)), press: .done, target: "r\(id)", verb: .ref,
                         params: ActParams(refKind: .reminder, refID: id, refVerb: .done))
    }

    /// Snooze on a reminder (Snooze 1h is the only one the cards offer).
    package func snoozeReminder(_ id: Int64, until: String) async {
        await towerWrite(.card(.reminder(id)), press: .snoozeHour, target: "r\(id)", verb: .ref,
                         params: ActParams(refKind: .reminder, refID: id, refVerb: .snooze, until: until))
    }

    /// Shows `item` in the reading pane. Opening an unread card writes its
    /// read mark only: an output its `read_at`, a day card its briefing's
    /// `read_at` (CATCHUP-01's surface), a message its `read_at`; a track,
    /// idea, proposal, reminder or built-in notice writes nothing. The card stays listed, now
    /// read. The opening has a key of its own: the card's buttons do not wait
    /// for it, and a Done or Dismiss pressed meanwhile still lands.
    package func select(_ item: InboxSelection?) async {
        selection = item
        guard let item, let opening = towerOpening(item) else { return }
        await towerWrite(.opening(item), target: opening.target, verb: .read, params: opening.params)
    }

    /// The opening's `inbox.act read` on the card drawn, only while it is unread.
    private func towerOpening(_ item: InboxSelection) -> (target: String, params: ActParams)? {
        switch item {
        case .output(let id):
            guard let card = outputRows.first(where: { $0.id == id }), card.isUnread else { return nil }
            return ("o\(id)", ActParams(contentHash: card.contentHash))
        case .day(let date):
            guard let briefing = feed.days.first(where: { $0.date == date })?.briefing, !briefing.isRead else { return nil }
            return ("brief-\(date)", ActParams())
        case .message(let id):
            guard feed.messages.first(where: { $0.item.id == id })?.item.isUnread == true else { return nil }
            return ("messages", ActParams(refKind: .inboxItem, refID: Int64(id)))
        case .proposal, .reminder, .track, .idea, .builtinNotice:
            return nil
        }
    }

    // MARK: - Tracks

    /// Done on a track card (R4): the track read (TRACKS-04, with its digests)
    /// and every event of it read, in one write (`inbox.act ref`).
    package func markTrackDone(_ id: Int) async {
        await trackRef(id, .done, press: .done)
    }

    /// Stop watching (R4): an auto track is dismissed (TRACKS-07); a custom
    /// track's collection goes off too, through its recipe when one is bound
    /// (Go, in the same write). A track deleted meanwhile is quiet.
    package func stopWatching(_ track: Track) async {
        await trackRef(track.id, .stop, press: .stopWatching)
    }

    /// Restore on a stopped card (the undo of Stop watching, TRACKS-07's
    /// `RestoreTrack`): the track restored and a custom track's collection
    /// back on (Go). The card moves from the Stopped fold back to the
    /// tracks. A track deleted meanwhile is quiet.
    package func restoreTrack(_ track: Track) async {
        await trackRef(track.id, .restore, press: nil)
    }

    private func trackRef(_ id: Int, _ verb: RefVerb, press: InboxRowPress?) async {
        await towerWrite(.card(.track(id)), press: press, target: "tracks", verb: .ref,
                         params: ActParams(refKind: .track, refID: Int64(id), refVerb: verb))
    }

    // MARK: - Messages

    /// Done on a message card: `watchtower inbox resolve <id>`.
    package func messageDone(_ id: Int) async {
        await messageRef(id, .resolve, press: .done)
    }

    /// Hide on a message card: `watchtower inbox dismiss <id>`.
    package func hideMessage(_ id: Int) async {
        await messageRef(id, .dismiss, press: .hide)
    }

    /// Snooze on a message card: `watchtower inbox snooze <id> <duration>`, `duration` "1d", "3d" or "1w".
    package func snoozeMessage(_ id: Int, duration: String) async {
        guard let until = Self.snoozeDate(duration, now: clock()) else { return }
        await messageRef(id, .snooze, press: .snooze(duration: duration), until: until)
    }

    private func messageRef(_ id: Int, _ verb: RefVerb, press: InboxRowPress, until: String? = nil) async {
        await towerWrite(.card(.message(id)), press: press, target: "messages", verb: .ref,
                         params: ActParams(refKind: .inboxItem, refID: Int64(id), refVerb: verb, until: until))
    }

    /// A message snooze's end as `watchtower inbox snooze` writes it: the
    /// local date `duration` ("1d", "3d", "1w") from `now`; nil for another form.
    nonisolated static func snoozeDate(_ duration: String, now: Date, calendar: Calendar = .current) -> String? {
        let text = duration.trimmingCharacters(in: .whitespaces).lowercased()
        guard let unit = text.last, let count = Int(text.dropLast()), count > 0 else { return nil }
        let days: Int
        switch unit {
        case "d": days = count
        case "w": days = count * 7
        default: return nil
        }
        guard let date = calendar.date(byAdding: .day, value: days, to: now) else { return nil }
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        formatter.dateFormat = "yyyy-MM-dd"
        return formatter.string(from: date)
    }

    // MARK: - Reply from a row

    /// What sits under item `itemID`'s row for Reply: "Reply waiting for
    /// approval" while its reply is open in Needs approval, else its
    /// composer while one is open, else nothing.
    package func replyState(_ itemID: Int) -> InboxRowActionsContent.Reply? {
        if replyWaiting(itemID) { return .waiting }
        return replyDrafts[itemID].map { .composing(text: $0.text, error: $0.error) }
    }

    /// Item `itemID` has a Reply open (pending, approved or executing): one
    /// reply per item at a time. Go's `reply_waiting`; false when the feed
    /// has no facts for it.
    package func replyWaiting(_ itemID: Int) -> Bool {
        refFacts(InboxRef(kind: .inboxItem, id: Int64(itemID)))?.replyWaiting ?? false
    }

    /// Whether item `itemID`'s row has **Reply…**: Go's `reply` (a Slack,
    /// Jira or Linear item with its place); false when the feed has no
    /// facts for it.
    package func canReply(_ itemID: Int64) -> Bool {
        refFacts(InboxRef(kind: .inboxItem, id: itemID))?.reply ?? false
    }

    /// **Reply…**: opens the composer under the row (nothing written).
    package func startReply(_ itemID: Int) {
        // The composer is in the card: off the Automation segment.
        cardSegment = .card
        guard replyDrafts[itemID] == nil, !replyWaiting(itemID) else { return }
        replyDrafts[itemID] = InboxReplyDraft()
    }

    /// Typing in the composer; held still while its propose runs, so the
    /// text that goes to Needs approval is the text on screen.
    package func editReply(_ itemID: Int, text: String) {
        guard !isWriting(.message(itemID)) else { return }
        replyDrafts[itemID]?.text = text
    }

    /// Cancel or Esc: the composer closes, nothing proposed. Not while its
    /// propose runs: the proposal would land with the composer gone.
    package func cancelReply(_ itemID: Int) {
        guard !isWriting(.message(itemID)) else { return }
        replyDrafts[itemID] = nil
    }

    /// **Propose Reply**: `watchtower actions propose --tool <reply tool>
    /// --surface inbox --context inbox_item:<id>` without `--approve` — a
    /// pending proposal that waits for the owner's Approve in Needs
    /// approval; the Desktop writes nothing and sends nothing. `host` is the
    /// title of what the row is on, for the reason ("Reply from <host>").
    /// One press per row at a time (the row is busy meanwhile). A refusal
    /// keeps the composer open with the CLI's message; never retried.
    package func proposeReply(_ itemID: Int, text: String, host: String) async {
        let body = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !body.isEmpty, replyDrafts[itemID] != nil else { return }
        // The tower path first: Go decides whether the row has a reply and
        // builds its tool and args, so Swift's policy copy never gates it.
        if towerWrites != nil { return await towerProposeReply(itemID, text: body) }
        // The no-tower test path (`towerWrites`): the CLI verb Go runs.
        guard let item = feed.messages.first(where: { $0.item.id == itemID })?.item,
              let tool = InboxReplyPolicy.tool(for: item) else { return }
        guard let args = InboxReplyPolicy.args(for: item, text: body, host: host) else {
            // The args could not be encoded (not expected): say so on the draft, never a silent no-op.
            replyDrafts[itemID]?.error = Self.replyNotBuilt
            return
        }
        let runner = cliRunner
        let sent = replyDrafts[itemID]?.text
        await pendingWrites.run(CardKey.card(.message(itemID))) {
            replyDrafts[itemID]?.error = nil
            guard let runner = runner ?? ProcessCLIRunner.makeDefault() else {
                replyDrafts[itemID]?.error = InboxCLIError.cliUnavailable.localizedDescription
                return
            }
            let failure: String?
            do {
                let data = try await runner.run(
                    args: InboxReplyPolicy.arguments(itemID: itemID, tool: tool, args: args),
                    timeout: InboxCLIError.cliTimeout)
                failure = Self.proposeFailure(data)
            } catch {
                failure = Self.replyRefusal(AutomationsViewModel.message(for: error))
            }
            // Only the text that was sent: a newer one is never dropped without a word.
            if failure == nil, replyDrafts[itemID]?.text == sent { replyDrafts[itemID] = nil }
            await refresh()
            if let failure { replyDrafts[itemID]?.error = failure }
        }
    }

    /// Propose Reply through the tower: `inbox.act reply_propose` on the card
    /// the row is on (the open artifact, else Messages); Go builds the
    /// reply's tool and arguments. A refusal keeps the composer with Go's
    /// sentence; never retried.
    private func towerProposeReply(_ itemID: Int, text: String) async {
        guard let towerWrites else { return }
        let target = if case let .output(id)? = selection { "o\(id)" } else { "messages" }
        let sent = replyDrafts[itemID]?.text
        await pendingWrites.run(CardKey.card(.message(itemID))) {
            replyDrafts[itemID]?.error = nil
            let outcome = await towerWrites.act(
                target: target, verb: .replyPropose, params: ActParams(text: text, refKind: .inboxItem, refID: Int64(itemID)))
            if case .done = outcome, replyDrafts[itemID]?.text == sent { replyDrafts[itemID] = nil }
            await refresh()
            if case let .failed(sentence, _) = outcome { replyDrafts[itemID]?.error = sentence }
        }
    }

    /// The draft's error when its reply's args could not be built.
    nonisolated static let replyNotBuilt = "Couldn't prepare this reply. Try again, or reply in Slack."

    /// The failure an exit-0 `actions propose --json` answer carries: an
    /// envelope `error`, `ok` false, or an answer without the proposal's
    /// pinned `action.id` (`{}` included) — never taken for success.
    nonisolated static func proposeFailure(_ data: Data) -> String? {
        let unexpected = "Unexpected answer from watchtower"
        guard let env = try? JSONDecoder().decode(AgentActionFeed.Envelope.self, from: data) else {
            return unexpected
        }
        if let error = env.error, !error.isEmpty { return error }
        guard env.ok else { return "The reply was not proposed." }
        return (try? JSONDecoder().decode(ProposedAction.self, from: data)) == nil ? unexpected : nil
    }

    /// The one key a proposal's answer must carry: its row's id.
    private struct ProposedAction: Decodable {
        struct Action: Decodable { let id: Int64 }
        let action: Action
    }

    /// Done on an output card: writes `done_at` only, at the version drawn.
    /// The card leaves the strip only once the write landed; a card
    /// rewritten under the view (its hash moved) changes nothing and is
    /// read again, so the new version shows; a failure keeps it and says why.
    package func markOutputDone(_ id: Int64) async {
        let hash = drawnHash(id)
        await closeOutput(id, .done, hash: hash)
    }

    /// Done on an output at the version a list row showed (`Card.contentHash`):
    /// a card rewritten since is refused by Go's hash check, never closed unseen.
    package func markOutputDone(_ id: Int64, contentHash: String) async {
        await closeOutput(id, .done, hash: contentHash)
    }

    /// Dismiss on an output card: writes `dismissed_at` only, at the version drawn.
    package func dismissOutput(_ id: Int64) async {
        let hash = drawnHash(id)
        await closeOutput(id, .dismiss, hash: hash)
    }

    /// Done or Dismiss through the tower, at the version drawn: the card is
    /// deselected only when its row changed.
    private func closeOutput(_ id: Int64, _ verb: ActVerb, hash: String) async {
        let outcome = await towerWrite(.card(.output(id)), target: "o\(id)", verb: verb, params: ActParams(contentHash: hash))
        if outcome == .done(already: false) { deselect(.output(id)) }
    }

    /// The content hash of output `id` as the list drew it; `""` (a row from
    /// before the blocks migration, or one no longer listed) otherwise.
    private func drawnHash(_ id: Int64) -> String {
        outputRows.first { $0.id == id }?.contentHash ?? ""
    }

    /// A Reply button: `watchtower automations reply` records the press and
    /// queues one run, then wakes the daemon (AUTO-09); the Desktop writes
    /// nothing for it (STRIP-02). One press per card at a time; the card then
    /// shows its sent state, and a refusal ("Sent — run #7", a recipe that
    /// cannot run) keeps it and says why.
    /// `action` is the press's index in the card's flattened action list and
    /// `contentHash` the version drawn: a card rewritten since is refused by
    /// the CLI ("This card changed — look again") and nothing is queued.
    package func pressReply(outputID: Int64, action: Int, contentHash: String) async {
        if towerWrites != nil {
            await towerWrite(.card(.output(outputID)), target: "o\(outputID)", verb: .press,
                             params: ActParams(contentHash: contentHash, index: action, actionKind: InboxActionKind.reply))
            return
        }
        // The no-tower test path (`towerWrites`): the CLI verb Go runs.
        let runner = cliRunner
        await pendingWrites.run(CardKey.card(.output(outputID))) {
            lastError = nil
            guard let runner = runner ?? ProcessCLIRunner.makeDefault() else {
                lastError = CLIRunnerError.binaryNotFound.localizedDescription
                return
            }
            do {
                _ = try await AutomationsCLI(runner: runner)
                    .reply(outputID: outputID, action: action, contentHash: contentHash)
                await refresh()
            } catch {
                await refresh()
                lastError = Self.replyRefusal(AutomationsViewModel.message(for: error))
            }
        }
    }

    /// **Retry** on a built-in's failed move: `automations upgrade-builtins`
    /// runs every pending move again, then — when one landed — the daemon
    /// restarts so it stops the old phase for that producer. The Desktop
    /// writes nothing (STRIP-02); the card leaves once the next read has no
    /// `failed` row for it, and a move that failed again shows its new error.
    package func retryBuiltinUpgrade(_ builtinID: String, restart: @MainActor () async throws -> Void) async {
        let runner = cliRunner
        await pendingWrites.run(CardKey.card(.builtinNotice(builtinID))) {
            lastError = nil
            guard let runner = runner ?? ProcessCLIRunner.makeDefault() else {
                lastError = CLIRunnerError.binaryNotFound.localizedDescription
                return
            }
            do {
                let results = try await AutomationsCLI(runner: runner).upgradeBuiltins()
                if results.contains(where: { $0.status == "done" }) { try await restart() }
                await refresh()
            } catch {
                await refresh()
                lastError = AutomationsViewModel.message(for: error)
            }
        }
    }

    /// The CLI's refusal without cobra's "Error: " lead ("Sent — run #7").
    nonisolated static func replyRefusal(_ message: String) -> String {
        let lead = "Error: "
        return message.hasPrefix(lead) ? String(message.dropFirst(lead.count)) : message
    }

    /// A card that left the Inbox is no longer shown.
    private func deselect(_ item: InboxSelection) {
        if selection == item { selection = nil }
    }

    private enum CardKey: Hashable {
        /// A press on the card (Done, Dismiss, Snooze, Reply, Stop watching).
        case card(InboxSelection)
        /// A target button's propose, by its context id.
        case targetPress(String)
        /// The card's read mark on opening.
        case opening(InboxSelection)
        /// A press on one exploded list row (P3b), by its entry id.
        case ref(String)
    }

    /// A row's press whose write lives outside the strip (an idea verdict
    /// through `IdeasViewModel`, a track's Make a Task): one per row at a
    /// time, the row busy meanwhile (`isWriting`); `body` returns the
    /// failure's message, which stays on the row with **Retry**, or nil.
    /// Then the Inbox reads again.
    package func runRowPress(
        _ item: InboxSelection, press: InboxRowPress, _ body: @escaping @MainActor () async -> String?
    ) async {
        await pendingWrites.run(CardKey.card(item)) {
            rowErrors[item] = nil
            failedRequests[item] = nil
            let failure = await body()
            await refresh()
            // A record gone meanwhile leaves quietly, as `RowNotFoundError` does.
            if let failure, isOpenRecord(item) {
                rowErrors[item] = InboxRowFailure(message: failure, press: press)
            }
        }
    }

    /// A row error or Reply draft whose record is no longer shown goes with its row.
    private func dropLeftRowErrors() {
        if !rowErrors.isEmpty {
            rowErrors = rowErrors.filter { item, _ in isOpenRecord(item) }
        }
        failedRequests = failedRequests.filter { item, _ in rowErrors[item] != nil }
        if !replyDrafts.isEmpty {
            // A draft whose reply now waits in Needs approval goes too (a
            // propose that timed out may have landed): it never comes back
            // with its old error once that reply is decided.
            replyDrafts = replyDrafts.filter { id, _ in isOpenRecord(.message(id)) && !replyWaiting(id) }
        }
    }

    /// The last read holds `item`'s record and Go has not closed it: a row
    /// whose ref facts say closed (a record read by id for an artifact's
    /// row) is gone for its failures too.
    func isOpenRecord(_ item: InboxSelection) -> Bool {
        let held = switch item {
        case let .message(id): feed.messages.contains { $0.item.id == id }
        case let .track(id): feed.tracks.contains { $0.track.id == id }
        case let .idea(id): feed.ideas.contains { $0.id == id }
        case let .reminder(id): feed.reminders.contains { $0.id == id }
        case .proposal, .output, .day, .builtinNotice: false
        }
        guard held, let ref = InboxRef(item) else { return held }
        return refFacts(ref)?.open ?? true
    }

    // MARK: - Inbox target buttons (Inbox builder A)

    /// A failed propose and the newest row of its context when it was pressed.
    private struct TargetPressFailure {
        let message: String
        let seenRowID: Int64?
    }

    /// The target button of `contextID` as drawn: Go's state of the feed's
    /// `action` (nil: idle) with the press addresses of its newest proposal
    /// and this Desktop's own processes on it.
    package func targetButton(contextID: String, action: CardAction?) -> InboxTargetButton {
        var button = InboxTargetButton(action: action)
        let row = targetProposals[contextID]
        button.proposalID = row?.id
        button.taskID = row.flatMap { targetTasks[$0.id] }
        button.inFlight = row.map { actionFeed.inFlight.contains($0.id) } ?? false
        button.pressError = targetPressErrors[contextID]?.message
        button.applyError = row.flatMap { actionFeed.rowErrors[$0.id]?.message }
        return button
    }

    /// The target button a proposal's approval card draws, when the feed
    /// says the proposal is its button's newest row (`Approval.target`);
    /// nil for any other row (an older row of a button is never offered
    /// Try again).
    package func targetButton(forApproval action: AgentAction) -> InboxTargetButton? {
        guard var button = InboxTargetButton(approval: feedApproval(action.id)) else { return nil }
        button.proposalID = action.id
        button.taskID = targetTasks[action.id]
        button.inFlight = actionFeed.inFlight.contains(action.id)
        button.applyError = actionFeed.rowErrors[action.id]?.message
        return button
    }

    /// A button's row with a newer row of the same button (the feed's
    /// `Approval.superseded`): nothing on its card may retry it (Go refuses it).
    package func isSupersededButtonRow(_ action: AgentAction) -> Bool {
        feedApproval(action.id)?.superseded ?? false
    }

    /// The press of an idle target button: one `actions propose`, never
    /// `--approve` (AUTO-02). One press per button at a time. Exit 3 means
    /// the button's state moved (an open proposal, its task exists): no
    /// banner, the read draws it. Any other failure is kept for the button.
    package func proposeTarget(_ press: InboxTargetPress) async {
        if let towerWrites { return await towerProposeTarget(press, towerWrites) }
        // The no-tower test path (`towerWrites`): the CLI verb Go runs.
        let runner = cliRunner
        let context = press.contextID
        await pendingWrites.run(CardKey.targetPress(context)) {
            proposingTargets.insert(context)
            defer { proposingTargets.remove(context) }
            let seen = targetProposals[context]?.id
            guard let runner = runner ?? ProcessCLIRunner.makeDefault() else {
                targetPressErrors[context] = TargetPressFailure(
                    message: CLIRunnerError.binaryNotFound.localizedDescription, seenRowID: seen)
                return
            }
            do {
                _ = try await runner.run(args: press.arguments)
                targetPressErrors[context] = nil
            } catch CLIRunnerError.nonZeroExit(AgentActionFeed.stateMovedExit, _) {
                targetPressErrors[context] = nil
            } catch {
                targetPressErrors[context] = TargetPressFailure(message: Self.pressRefusal(error), seenRowID: seen)
            }
            await refresh()
        }
    }

    /// A target button through the tower: `inbox.act press` of the drawn
    /// `target` action at the card's drawn version; Go proposes the
    /// `create_target` (never approved). A refusal is kept for the button.
    private func towerProposeTarget(_ press: InboxTargetPress, _ towerWrites: InboxTowerWrites) async {
        let context = press.contextID
        let (outputID, index) = (press.outputID, press.index)
        let hash = drawnHash(outputID)
        await pendingWrites.run(CardKey.targetPress(context)) {
            proposingTargets.insert(context)
            defer { proposingTargets.remove(context) }
            let seen = targetProposals[context]?.id
            let outcome = await towerWrites.act(
                target: "o\(outputID)", verb: .press, params: ActParams(contentHash: hash, index: index, actionKind: InboxActionKind.target))
            if case let .failed(sentence, _) = outcome {
                targetPressErrors[context] = TargetPressFailure(message: sentence, seenRowID: seen)
            } else {
                targetPressErrors[context] = nil
            }
            await refresh()
        }
    }

    /// **Try again** on a target button's stuck or failed row, or on its
    /// approval card: the same row, never a new proposal — `actions apply`
    /// for an approved or failed row, `actions apply --force` for one
    /// stranded in `executing`.
    package func tryAgainTarget(_ id: Int64) async {
        let row = targetProposals.values.first { $0.id == id } ?? actionRows.first { $0.id == id }
        await actionFeed.retry(id, force: row?.isExecuting == true)
        await refresh()
        adoptFeedError()
    }

    /// A waiting button's click: Needs approval, its approval card selected
    /// and scrolled to. When the read has no such row, the shown card stays
    /// and a short notice says why; the button keeps its waiting state.
    package func openProposal(_ id: Int64) async {
        if actionRows.contains(where: { $0.id == id }) {
            await open(folder: nil, select: .card(.proposal(id)))
        } else {
            lastError = Self.proposalNotListed(id)
        }
    }

    /// The notice of a waiting button whose approval card the list does not show.
    nonisolated static func proposalNotListed(_ id: Int64) -> String {
        "The approval for this task (#\(id)) isn't in the Inbox list yet."
    }

    /// A CLI refusal's own text (stderr's last line, `InboxFoldersCLI.lastLine`,
    /// without cobra's "Error: "), else the error's.
    nonisolated static func pressRefusal(_ error: Error) -> String {
        if case let CLIRunnerError.nonZeroExit(code, stderr) = error {
            let text = InboxFoldersCLI.lastLine(stderr)
            return text.isEmpty ? "watchtower exited with code \(code)" : replyRefusal(text)
        }
        return error.localizedDescription
    }

    package func approve(_ id: Int64, shownArgs: String, patch: String? = nil) async {
        await actionFeed.approve(id, shownArgs: shownArgs, patch: patch)
        await refresh()
        adoptFeedError()
    }

    /// Approve at the digest of the arguments the owner saw (the feed's
    /// `Approval.argsSHA256`): arguments changed since are refused `args_changed`.
    package func approve(_ id: Int64, digest: String) async {
        await actionFeed.approve(id, digest: digest)
        await refresh()
        adoptFeedError()
    }

    /// Allow always on a chat's built-in call, at the digest of the arguments the card drew.
    package func approveAlways(_ id: Int64, shownArgs: String) async {
        await actionFeed.approveAlways(id, digest: AgentActionFeed.argsSHA256(shownArgs))
        await refresh()
        adoptFeedError()
    }

    package func reject(_ id: Int64) async {
        await actionFeed.reject(id)
        await refresh()
        adoptFeedError()
    }

    package func retry(_ id: Int64) async {
        await actionFeed.retry(id)
        await refresh()
        adoptFeedError()
    }

    package func dismiss(_ id: Int64) async {
        await actionFeed.dismiss(id)
        await refresh()
        adoptFeedError()
    }

    /// `actionFeed.lastError` carries only feed-wide failures (a row's own
    /// failure lives in `rowErrors`, on its card); a bare "call it and move
    /// on" would swallow that from anything observing only the strip's own
    /// `lastError`. Runs AFTER
    /// `refresh()`, which clears `lastError` on entry — otherwise refresh's
    /// own reset would immediately wipe the error this just adopted. Synced
    /// unconditionally when `refresh()` itself succeeded (not just when
    /// non-nil): a later successful call where the feed's own error cleared
    /// back to nil must clear the strip's copy too, not leave it stuck on a
    /// stale failure. Guarded on `lastError == nil` so a genuine `refresh()`
    /// read failure (the strip's own DB read, unrelated to the feed) is never
    /// overwritten by a stale/absent feed error.
    private func adoptFeedError() {
        guard lastError == nil else { return }
        lastError = actionFeed.lastError
    }
}

/// The installed CLI, found at each call: the scan runner when no other is given.
package struct InstalledCLIRunner: CLIRunnerProtocol {
    package init() {}

    package func run(args: [String]) async throws -> Data {
        guard let runner = ProcessCLIRunner.makeDefault() else { throw CLIRunnerError.binaryNotFound }
        return try await runner.run(args: args)
    }

    package func runModel(
        args: [String], origin: CLIOrigin, timeout: TimeInterval?, stdin: Data?
    ) async throws -> Data {
        guard let runner = ProcessCLIRunner.makeDefault() else { throw CLIRunnerError.binaryNotFound }
        return try await runner.runModel(args: args, origin: origin, timeout: timeout, stdin: stdin)
    }
}

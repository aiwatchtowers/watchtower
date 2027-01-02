import Foundation
import GRDB
import Observation

/// What one write on an automation came to, for a caller that shows it as
/// its own press's result (the Inbox's artifact ⋯): it landed, another call
/// on the same automation was running (nothing was sent), or it failed with
/// the CLI's text. The tab-wide `lastError` is still set on a failure.
package enum AutomationCallResult: Equatable, Sendable {
    case done, busy, failed(String)

    /// "Another change to this automation is running — try again".
    nonisolated package static let busyText = "Another change to this automation is running — try again"
}

/// The Automations tab and its sidebar badge (spec §12.1). Owned by
/// `AppState`, so a run, a dry run or a delete started on the tab survives
/// navigating away. Reads go through `AutomationQueries`; every write goes
/// through `AutomationsCLI` (spec §9.6). The daemon writes the tables from
/// another process, which `ValueObservation` never sees, so one stored poll
/// re-reads them at `AutomationsPollPolicy`'s cadence, plus a refresh on
/// appear and after every CLI call.
@MainActor
@Observable
package final class AutomationsViewModel {
    /// A dry run's outcome on the card, kept per automation id.
    package enum DryRunState: Equatable, Sendable {
        case running
        case done(runID: Int64, lines: [String], tokens: Int64, status: String)
        case failed(String)
    }

    /// The CLI call in flight for an automation; at most one at a time.
    package enum Operation: Equatable, Sendable {
        case running, dryRunning, enabling, deleting, cancelling
    }

    /// How many runs the card's history shows.
    nonisolated package static let runHistoryLimit = 20
    /// How many latest reports the card shows.
    nonisolated package static let reportLimit = 5

    package private(set) var items: [AutomationListItem] = []
    /// Automations needing confirmation + runs waiting on the owner.
    package private(set) var attentionCount = 0
    /// Automations whose newest run failed and whose card was not opened
    /// since (`AutomationFailureWatch`); 0 without a watch.
    package private(set) var unseenFailureCount = 0
    /// The sidebar badge.
    package var badgeCount: Int { attentionCount + unseenFailureCount }
    /// Unread inbox outputs — the Inbox badge's automation share. The daemon
    /// writes them from another process, so this poll is what notices them.
    package private(set) var inboxOutputCount = 0
    /// The workbench headers' `trigger.button` recipes, keyed by workbench
    /// id (spec §12.4); read with the list, so the poll keeps them current.
    private var headerButtonsByProject: [Int64: [AutomationHeaderButton]] = [:]
    /// Runs when `inboxOutputCount` changes, so the Inbox sidebar badge
    /// (`SidebarCountsViewModel`, which sees only this process's writes)
    /// re-reads.
    @ObservationIgnored package var onInboxOutputCountChanged: (() -> Void)?
    /// The list groups the owner folded, stored under `collapsedSectionsKey`.
    package private(set) var collapse: AutomationListCollapse
    /// A selection made before its row was loaded; the next refresh reveals its group.
    private var pendingRevealID: Int64?
    nonisolated package static let collapsedSectionsKey = "automations.collapsedSections"
    /// `<workspace>|<automation id>` → the chat entry
    /// (`AutomationDraftEntry.suggestionKey`) whose folder suggestion a
    /// landed save already carried out; the defaults are shared across
    /// workspaces, whose automation ids overlap.
    nonisolated package static let spentSuggestionsKey = "automations.spentFolderSuggestions"
    /// The automation whose card is open. Set it through `select(_:)` to load the card.
    package var selectedID: Int64?
    /// What the right panel shows: the empty state, a card, the New flow, a
    /// template, or the editor. `select(_:)` and `showCard(_:)` set a card,
    /// `showNew(_:)` the New flow, `showEditor(_:composerPrefill:)` the editor.
    package var panel: AutomationsPanel = .empty
    /// The New flow's composer text for the editor it continues to: put into
    /// an empty chat once; any other panel drops it.
    package private(set) var composerPrefill: String?
    /// New automation chats with a draft on disk or open in the editor
    /// (`AutomationDraftRows`), read with the list.
    package private(set) var draftRows: [AutomationDraftRow] = []
    /// The new drafts the editor holds, by conversation id → name
    /// (`AutomationEditorCenter.openNewDraftNames`), read with the list.
    @ObservationIgnored package var openNewDrafts: @MainActor () -> [Int64: String] = { [:] }
    /// The embedded chats' engines: a saved draft's engine is let go of
    /// before its conversation moves to the automation (`draftSaved`).
    @ObservationIgnored package weak var embeddedChats: EmbeddedChatCenter?
    /// By automation: how many times a saved draft's chat replaced its open, still empty one. The editor opens its
    /// chat again on a change.
    package private(set) var movedChats: [Int64: Int] = [:]
    /// The chat writes (the tower): the saved draft's chat moves with them.
    @ObservationIgnored package var chatWrites: ChatWrites = .notReady
    /// Drops the editor's draft by key (`AutomationEditorCenter.discard`):
    /// a saved draft's buffer is never listed or saved again.
    @ObservationIgnored package var discardEditorDraft: @MainActor (Int64) -> Void = { _ in }
    /// Routes a just-saved automation into an Inbox folder (`inbox folders
    /// route`, through the Inbox menu's model at its read revision); nil when
    /// it landed, else the reason. **+ New Automation** from a folder sets the
    /// folder; the save sets the route.
    @ObservationIgnored package var routeSavedAutomation: @MainActor (
        _ automationID: Int64, _ destination: InboxFoldersCLI.RouteDestination, _ reread: Bool
    ) async -> String? = { _, _, _ in nil }
    /// The Inbox menu's tree as last read (nil before its first read):
    /// the editor resolves its chat's folder suggestion against it.
    @ObservationIgnored package var inboxFolderTree: @MainActor () -> InboxFolderTree? = { nil }
    /// The folder each new draft started from **+ New Automation** goes to on
    /// save, by the draft's context id (`showEditor` takes it from the New flow).
    /// v1 limit: memory only — a draft saved after an app restart is filed
    /// with no route (and no failure line).
    package private(set) var newDraftRoutes: [String: InboxNewArtifactRoute] = [:]
    /// The folder the editor's save press showed for a new draft (its
    /// Changed row's folder line), by context id: `draftSaved` routes it,
    /// in place of the New flow's.
    @ObservationIgnored private var pressRoutes: [String: InboxNewArtifactRoute] = [:]
    /// The folder a template's install from **+ New Automation** goes to, by
    /// `AutomationTemplatePanels.key` (`showTemplate` takes it from the New flow).
    package private(set) var templateRoutes: [String: InboxNewArtifactRoute] = [:]
    /// A save landed but its route did not, by automation id: "Saved. The
    /// folder was not created: <reason>" with **Try Again**.
    package private(set) var routeFailures: [Int64: InboxRouteFailure] = [:]
    /// The automations whose Try Again is running.
    package private(set) var routeRetrying: Set<Int64> = []
    /// Saved drafts whose conversation is not re-keyed yet (`draftSaved`
    /// waits for the chat to go idle): never a row meanwhile.
    @ObservationIgnored private var savedDraftConversations: Set<Int64> = []
    /// Run ids whose steps are shown in the history.
    package private(set) var expandedRuns: Set<Int64> = []
    /// Keyed by automation id.
    package private(set) var runs: [Int64: [AutomationRun]] = [:]
    /// Keyed by run id.
    package private(set) var steps: [Int64: [AutomationRunStep]] = [:]
    /// Keyed by automation id.
    package private(set) var reports: [Int64: [AutomationOutput]] = [:]
    /// Keyed by automation id.
    package private(set) var grants: [Int64: [AutomationToolGrant]] = [:]
    /// `show --json` of an opened card (description, `widening`, `changes`), keyed by automation id.
    package private(set) var details: [Int64: AutomationDetail] = [:]
    /// Why the last `show --json` failed, keyed by automation id.
    package private(set) var detailErrors: [Int64: String] = [:]
    /// Each card's dry run: "running" while any of its dry-run calls is on
    /// its way (steps loading included), else the last one that ended.
    /// Keyed by automation id.
    package var dryRuns: [Int64: DryRunState] {
        var out = dryRunResults
        for (id, count) in dryRunCalls where count > 0 { out[id] = .running }
        return out
    }
    /// The last ended dry run per automation (its result or failure).
    private var dryRunResults: [Int64: DryRunState] = [:]
    /// What the card is busy with: a change (exclusive), else a dry run or
    /// a run while any such CLI call is on its way. Keyed by automation id.
    package var busy: [Int64: Operation] {
        var out: [Int64: Operation] = [:]
        for (id, count) in runCalls where count > 0 { out[id] = .running }
        for (id, count) in dryRunCalls where count > 0 { out[id] = .dryRunning }
        for (id, reservation) in reservations { out[id] = reservation.operation }
        out.merge(changes) { _, change in change }
        return out
    }
    /// A card or Inbox press that is still reading its automation: taken at
    /// once, so a second press finds the card busy; let go when the form
    /// opens (the form gate takes over) or the press ends, handed to the
    /// call count when its call is sent.
    private var reservations: [Int64: Reservation] = [:]
    private struct Reservation { let operation: Operation; let token: Int }
    private var nextReservation = 0
    /// The change (turn on/off, delete, cancel) on its way per automation:
    /// one at a time, never beside a run's call.
    private var changes: [Int64: Operation] = [:]
    /// How many run calls are on their way per automation (card, Inbox,
    /// palette and tray alike); runs overlap and the CLI coalesces them.
    private var runCalls: [Int64: Int] = [:]
    /// How many dry-run calls are on their way per automation, each until
    /// its steps are read.
    private var dryRunCalls: [Int64: Int] = [:]
    /// The last failed CLI call's stderr, or a failed read.
    package var lastError: String?
    /// `lastError` came from the list's own read: the next read that works
    /// clears it (a CLI failure stays until dismissed).
    @ObservationIgnored private var lastErrorIsRead = false
    /// The last list read's failure; nil when it worked (the key launcher shows it).
    package var readError: String? { lastErrorIsRead ? lastError : nil }
    // MARK: Templates

    /// `automations templates --json`; empty while the CLI has none (or P6's
    /// subcommand does not exist yet).
    package private(set) var templates: [AutomationTemplate] = []
    package private(set) var templatesLoading = false
    /// Why the template list could not be read; nil for "no templates".
    package private(set) var templatesError: String?
    /// An unconfirmed recipe picked in the "Run Automation…" palette or a
    /// header button: the tab opens its card (whose banner leads to the
    /// editor) through `consumePendingConfirm()`; held here so it opens when
    /// the tab appears.
    package var pendingConfirmID: Int64?
    /// A click on an "Automation not pushed" notice: taken by the page when
    /// it opens (`consumePendingPushRequest()`), held until then.
    package var pendingPushRequest: AutomationPushRequest?
    /// Quick run's finish watch (`QuickRunCenter` registers itself): each
    /// poll tick checks it, and the poll stays fast while it watches a run.
    @ObservationIgnored package weak var runWatcher: QuickRunCenter?
    /// The one gate of every manual run (spec §3.1): a recipe with a start
    /// form shows it first. `AppState` sets the one with the floating panel,
    /// shared with quick run; without a panel a recipe with a form is refused.
    @ObservationIgnored package var launcher: AutomationRunLauncher
    /// Awaited before a card launch reads its automation and before a dry
    /// run reads its steps: a test holds a read there; the app never sets it.
    @ObservationIgnored package var beforeRead: @MainActor (Read) async -> Void = { _ in }
    package enum Read: Sendable { case automation, steps }

    @ObservationIgnored private let dbPool: DatabasePool
    @ObservationIgnored private let cli: AutomationsCLI
    @ObservationIgnored private let failureWatch: AutomationFailureWatch?
    /// The key launcher's sequences (set with the leader), pruned on each read to the
    /// automation rows: a deleted row loses its keys, a removed (`removed_at`) one keeps them inactive.
    /// Attached before `start()`, so the first read already sets removed rows inactive.
    @ObservationIgnored package var keySequences: AutomationKeySequences?
    @ObservationIgnored private let defaults: UserDefaults
    /// Scopes the per-workspace state in `defaults` (the database path).
    @ObservationIgnored private let workspace: String
    /// The app is active with a visible key window: only then does an open
    /// card count as seen.
    @ObservationIgnored private let isOwnerLooking: () -> Bool
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let sleep: (Duration) async -> Void
    @ObservationIgnored private var pollTask: Task<Void, Never>?
    @ObservationIgnored private var tabVisible = false
    /// Bumped by every read and by `stop()`: the poll's off-main read applies
    /// only while it is still the newest, so a slower older read never
    /// overwrites a newer one, and nothing lands after `stop()`.
    @ObservationIgnored private var readGeneration = 0
    /// Test seam: runs after the poll's off-main read returns and before its
    /// result is applied (or dropped as stale).
    @ObservationIgnored package var pollReadFinished: (@MainActor () async -> Void)?
    /// The run last opened as the newest, per automation id: it opens once.
    @ObservationIgnored private var expandedAsNewest: [Int64: Int64] = [:]
    /// The built-ins' cards by automation id, kept with this AppState-owned
    /// view model so a Reset or Run Now under way outlives the panel.
    @ObservationIgnored private var builtinCards: [Int64: BuiltinAutomationCardModel] = [:]

    package init(
        dbPool: DatabasePool,
        cli: AutomationsCLI,
        failureWatch: AutomationFailureWatch? = nil,
        defaults: UserDefaults = .standard,
        workspace: String? = nil,
        isOwnerLooking: @escaping () -> Bool = { true },
        now: @escaping () -> Date = Date.init,
        sleep: @escaping (Duration) async -> Void = { try? await Task.sleep(for: $0) }
    ) {
        self.dbPool = dbPool
        self.cli = cli
        self.failureWatch = failureWatch
        self.defaults = defaults
        self.workspace = workspace ?? dbPool.path
        collapse = AutomationListCollapse(collapsed: Set(defaults.stringArray(forKey: Self.collapsedSectionsKey) ?? []))
        self.isOwnerLooking = isOwnerLooking
        self.now = now
        self.sleep = sleep
        launcher = AutomationRunLauncher(cli: cli, presenter: nil)
    }

    /// Built-in `automation`'s card, made on first use and kept after; its
    /// view hands it the newest row (`automation`).
    package func builtinCard(_ automation: Automation) -> BuiltinAutomationCardModel {
        if let card = builtinCards[automation.id] { return card }
        let card = BuiltinAutomationCardModel(automation: automation, cli: cli) { [weak self] in
            self?.launcher.bringOpenFormForward() ?? false
        }
        builtinCards[automation.id] = card
        return card
    }

    // MARK: - Poll

    /// Reads once and starts the poll. Idempotent.
    package func start() {
        guard pollTask == nil else { return }
        refresh()
        schedulePoll()
    }

    /// Stops the poll (app quit). In-flight CLI calls finish on their own.
    package func stop() {
        pollTask?.cancel()
        pollTask = nil
        readGeneration += 1
    }

    /// The tab appeared or disappeared: the poll's cadence follows (10 s
    /// while visible, 60 s for the badge only), and an appearing tab reads now.
    package func setTabVisible(_ visible: Bool) {
        guard visible != tabVisible else { return }
        tabVisible = visible
        if visible { refresh() }
        if pollTask != nil { schedulePoll() }
    }

    private var hasActiveRuns: Bool {
        items.contains { $0.activeRun != nil }
    }

    private var pollInterval: Duration {
        AutomationsPollPolicy.interval(
            hasActiveRuns: hasActiveRuns,
            hasWatchedRuns: runWatcher?.hasWatchedRuns ?? false,
            tabVisible: tabVisible
        )
    }

    /// (Re)starts the loop: sleep for the interval the current state calls
    /// for, then read and check quick run's watched runs. Restarting makes
    /// a new cadence take effect at once.
    private func schedulePoll() {
        pollTask?.cancel()
        let sleep = self.sleep
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                guard let interval = self?.pollInterval else { return }
                await sleep(interval)
                guard !Task.isCancelled, let self else { return }
                // A hidden tab's tick is for the badge: the draft rows wait.
                await self.refreshOffMain(drafts: self.tabVisible)
                // The read suspends: a loop restarted meanwhile ends here,
                // before a watched-runs read that would only throw its
                // own cancellation.
                guard !Task.isCancelled else { return }
                await self.runWatcher?.checkWatched()
            }
        }
    }

    // MARK: - Reads

    /// Re-reads the list, the badge and the open card, and with `drafts`
    /// the draft rows (with their newest cached draft, in the same read).
    package func refresh(drafts: Bool = true) {
        readGeneration += 1
        let request = snapshotRequest(drafts: drafts)
        finishRead(Result { try dbPool.read(request) })
    }

    /// The poll's read: the same snapshot as `refresh(drafts:)`, read on a
    /// GRDB reader off the main actor (the daemon's writes make it a disk
    /// read) and applied back here — unless a newer read or `stop()` came
    /// meanwhile. A read that finished is applied even when its task was
    /// cancelled since (hiding the tab restarts the poll without reading);
    /// only a read the cancellation itself ended is no result.
    package func refreshOffMain(drafts: Bool) async {
        readGeneration += 1
        let generation = readGeneration
        let request = snapshotRequest(drafts: drafts)
        let result: Result<Snapshot, Error>
        do {
            result = .success(try await dbPool.read(request))
        } catch {
            result = .failure(error)
        }
        await pollReadFinished?()
        guard generation == readGeneration else { return }
        if case .failure(let error) = result, error is CancellationError { return }
        finishRead(result)
    }

    /// One snapshot read with the state it depends on captured now, on the main actor.
    private func snapshotRequest(drafts: Bool) -> @Sendable (Database) throws -> Snapshot {
        let selected = selectedID
        let expanded = expandedRuns
        let date = now()
        let failures = failureWatch != nil
        let ids = keySequences != nil
        return { db in
            try Snapshot.read(db, now: date, selected: selected, expanded: expanded, failures: failures,
                              ids: ids, drafts: drafts)
        }
    }

    private func finishRead(_ result: Result<Snapshot, Error>) {
        do {
            let snapshot = try result.get()
            apply(snapshot)
            if let conversations = snapshot.draftConversations {
                let rows = AutomationDraftRows.rows(conversations,
                                                    liveWorkbenchIDs: snapshot.workbenchIDs,
                                                    openDrafts: openNewDrafts())
                    .filter { !savedDraftConversations.contains($0.conversationID) }
                if draftRows != rows { draftRows = rows }
            }
            if lastErrorIsRead {
                lastError = nil
                lastErrorIsRead = false
            }
        } catch {
            lastError = "Could not read automations: \(error.localizedDescription)"
            lastErrorIsRead = true
        }
    }

    private struct Snapshot: Sendable {
        var items: [AutomationListItem]
        var attentionCount: Int
        var inboxOutputCount: Int
        var headerButtons: [Int64: [AutomationHeaderButton]]
        /// `AutomationQueries.newestEndedRuns`, read only with a failure watch; `allIDs`
        /// with a failure watch or key sequences (nil when not read).
        var endedRuns: [Int64: AutomationRun]
        var allIDs: Set<Int64>?
        var card: Card?
        var steps: [Int64: [AutomationRunStep]]
        /// Read only with `drafts`, with each newest cached draft.
        var draftConversations: [AutomationDraftRows.Conversation]?
        var workbenchIDs: Set<Int64>

        struct Card: Sendable {
            let automationID: Int64
            let runs: [AutomationRun]
            let reports: [AutomationOutput]
            let grants: [AutomationToolGrant]
        }

        static func read(
            _ db: Database,
            now: Date,
            selected: Int64?,
            expanded: Set<Int64>,
            failures: Bool,
            ids: Bool,
            drafts: Bool
        ) throws -> Self {
            var card: Card?
            if let selected {
                card = Card(
                    automationID: selected,
                    runs: try AutomationQueries.fetchRuns(db, automationID: selected, limit: runHistoryLimit),
                    reports: try AutomationQueries.fetchReports(db, automationID: selected, limit: reportLimit),
                    grants: try AutomationQueries.fetchGrants(db, automationID: selected)
                )
            }
            var steps: [Int64: [AutomationRunStep]] = [:]
            for runID in expanded {
                steps[runID] = try AutomationQueries.fetchSteps(db, runID: runID)
            }
            let items = try AutomationQueries.fetchList(db, now: now)
            let workbenchIDs = try WorkbenchQueries.allIDs(db)
            return Self(
                items: items,
                attentionCount: try AutomationQueries.attentionCount(db),
                inboxOutputCount: try AutomationQueries.inboxOutputCount(db),
                headerButtons: AutomationQueries.headerButtonsByProject(items),
                endedRuns: failures ? try AutomationQueries.newestEndedRuns(db) : [:],
                allIDs: failures || ids ? try AutomationQueries.allIDs(db) : nil,
                card: card,
                steps: steps,
                draftConversations: drafts ? try AutomationDraftRows.conversations(db) : nil,
                workbenchIDs: workbenchIDs
            )
        }
    }

    private func apply(_ snapshot: Snapshot) {
        items = snapshot.items
        if let pending = pendingRevealID {
            pendingRevealID = nil
            if pending == selectedID { revealSection(ofAutomation: pending) }
        }
        attentionCount = snapshot.attentionCount
        headerButtonsByProject = snapshot.headerButtons
        if snapshot.inboxOutputCount != inboxOutputCount {
            inboxOutputCount = snapshot.inboxOutputCount
            onInboxOutputCountChanged?()
        }
        for (runID, runSteps) in snapshot.steps { steps[runID] = runSteps }
        applyFailures(snapshot.endedRuns, existing: snapshot.allIDs ?? [])
        if let ids = snapshot.allIDs { keySequences?.prune(keeping: ids, listed: Set(items.map(\.id))) }
        // The selection may have moved while the read ran; keep only what matches it.
        if let card = snapshot.card, card.automationID == selectedID {
            runs[card.automationID] = card.runs
            reports[card.automationID] = card.reports
            grants[card.automationID] = card.grants
        }
    }

    /// The open card on a visible tab of an active app is seen; then new
    /// failures notify and the badge's failure share is counted.
    private func applyFailures(_ runs: [Int64: AutomationRun], existing: Set<Int64>) {
        guard let failureWatch else { return }
        if tabVisible, let selectedID, isOwnerLooking() {
            failureWatch.markSeen(selectedID, runs: runs)
        }
        failureWatch.notify(items, runs: runs, existing: existing, now: now())
        unseenFailureCount = failureWatch.unseenCount(items, runs: runs)
    }

    /// Workbench `projectID`'s header buttons, in slug order.
    package func headerButtons(projectID: Int64) -> [AutomationHeaderButton] {
        headerButtonsByProject[projectID] ?? []
    }

    // MARK: - Selection

    /// Opens an automation's card (nil closes it) and reads it.
    package func select(_ id: Int64?) {
        if id != selectedID { expandedRuns = [] }
        selectedID = id
        panel = id.map(AutomationsPanel.card) ?? .empty
        composerPrefill = nil
        if id != nil { refresh() }
        revealSection(ofAutomation: id)
    }

    /// Shows an automation's card in the panel and selects its row.
    package func showCard(_ id: Int64) {
        select(id)
    }

    /// Shows the card of a recipe deleted here, in its workbench's group; the
    /// automation's own card when the recipe lives again.
    package func showDeletedRecipe(path: String, workbenchID: Int64) {
        refresh()
        if openLiveRecipe(path) { return }
        select(nil)
        panel = .deletedRecipe(path)
        reveal(AutomationListSections.workbenchID(workbenchID))
    }

    /// Opens the card of the listed automation whose recipe is at `path`;
    /// false when the list has none.
    private func openLiveRecipe(_ path: String) -> Bool {
        guard let item = items.first(where: { $0.automation.path == path }) else { return false }
        showCard(item.id)
        return true
    }

    /// **Compare…**: both versions of a recipe, in its workbench's group. No
    /// card is selected, so a failed run is not marked seen meanwhile.
    package func showCompare(path: String, workbenchID: Int64) {
        refresh()
        select(nil)
        panel = .compare(path: path, workbenchID: workbenchID)
        reveal(AutomationListSections.workbenchID(workbenchID))
    }

    /// Leaves the compare panel of `path` for what the recipe is now: its
    /// card, the deleted one's while it waits, else the first row. Nothing
    /// when the owner has opened something else.
    package func closeCompare(path: String, first: Int64?, deleted: [String]?) {
        guard case let .compare(shown, workbenchID) = panel, shown == path else { return }
        showDeletedRecipe(path: path, workbenchID: workbenchID)
        autoSelect(first: first, deleted: deleted)
    }

    /// Opens the New automation flow; no row stays selected meanwhile.
    package func showNew(_ flow: AutomationNewFlow) {
        if selectedID != nil { expandedRuns = [] }
        selectedID = nil
        panel = .new(flow)
        composerPrefill = nil
    }

    /// Opens a template's panel; no row stays selected meanwhile. A New
    /// flow passes its `route` (nil clears an earlier one): the copies the
    /// install makes, or a draft its Adjust in Chat saves, are routed there.
    package func showTemplate(name: String, scope: AutomationScopeChoice, route: InboxNewArtifactRoute? = nil) {
        templateRoutes[AutomationTemplatePanels.key(template: name, scope: scope)] = route
        if selectedID != nil { expandedRuns = [] }
        selectedID = nil
        panel = .template(name: name, scope: scope)
        composerPrefill = nil
    }

    /// A template panel's install finished with `firstID` as its first copy:
    /// that card opens, but only while this template's panel is the one
    /// shown — a finished panel seen again opens it once, never from elsewhere.
    package func templateFinished(name: String, scope: AutomationScopeChoice, firstID: Int64) {
        guard panel == .template(name: name, scope: scope) else { return }
        showCard(firstID)
    }

    /// Opens the editor: an edit keeps its row selected, a new draft selects
    /// none (its draft row, if any, shows as selected). `composerPrefill`
    /// goes into the editor chat's empty composer once. `route` is the
    /// Inbox folder of the fresh draft a New flow just started (its save
    /// routes it there); a resumed draft is opened without one.
    package func showEditor(
        _ target: AutomationEditorTarget, composerPrefill: String? = nil, route: InboxNewArtifactRoute? = nil
    ) {
        let id: Int64? = if case let .existing(id, _) = target { id } else { nil }
        if let route, case let .newDraft(contextID, _, _) = target { newDraftRoutes[contextID] = route }
        if id != selectedID { expandedRuns = [] }
        selectedID = id
        panel = .editor(target)
        self.composerPrefill = composerPrefill
        if id != nil { refresh() }
        if case let .newDraft(_, scope, _) = target {
            reveal(scope.workbenchID.map(AutomationListSections.workbenchID) ?? AutomationListSections.personalID)
        } else {
            revealSection(ofAutomation: id)
        }
    }

    // MARK: - Group collapse

    /// The list section `id` is listed in; nil while it is not in the list.
    package func sectionID(forAutomation id: Int64) -> String? {
        items.first { $0.id == id }.flatMap { AutomationListSections.sectionID(of: $0.automation) }
    }

    /// A group shows open when the owner left it open, or, while `query`
    /// searches, when it has a match (a listed section always has one). A
    /// search never changes the stored set.
    package func isExpanded(_ section: AutomationListSection, query: String) -> Bool {
        let searching = !query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        return collapse.isExpanded(section.id, searching: searching, hasMatch: !section.isEmpty)
    }

    /// A click on a group's header folds or opens it, remembered.
    package func toggleSection(_ id: String) {
        collapse.toggle(id)
        storeCollapse()
    }

    /// A row opened in a folded group (the Inbox, a notification,
    /// auto-select) opens that group, remembered.
    private func revealSection(ofAutomation id: Int64?) {
        guard let id else { return }
        if let section = sectionID(forAutomation: id) {
            pendingRevealID = nil
            reveal(section)
        } else {
            // A cold tab: the list has not loaded yet; the first refresh finishes this.
            pendingRevealID = id
        }
    }

    private func reveal(_ section: String) {
        guard collapse.collapsed.contains(section) else { return }
        collapse.reveal(section)
        storeCollapse()
    }

    private func storeCollapse() {
        defaults.set(collapse.collapsed.sorted(), forKey: Self.collapsedSectionsKey)
    }

    /// The list's first row (`first`) is shown while the panel is empty, or
    /// in place of a card whose automation, or whose deletion, is gone; New, a
    /// template and the editor are never replaced by a list change. `deleted`:
    /// the deleted recipes that wait for the owner, by path; nil until the
    /// statuses are read. A deleted recipe that is back (Restore) opens its
    /// automation's card.
    package func autoSelect(first: Int64?, deleted: [String]? = nil) {
        switch panel {
        case .empty:
            if let first { select(first) }
        case let .card(id) where !items.map(\.id).contains(id):
            select(first)
        case let .deletedRecipe(path):
            replaceDeleted(path, first: first, isGone: deleted?.contains(path) == false)
        case .card, .new, .template, .editor, .compare:
            break
        }
    }

    /// `isGone`: the statuses no longer have the deletion. The list on screen
    /// may be older than they are, so it is read again before the first row
    /// is taken; a read that fails proves nothing, and the panel waits for
    /// the next one.
    private func replaceDeleted(_ path: String, first: Int64?, isGone: Bool) {
        if openLiveRecipe(path) { return }
        guard isGone else { return }
        refresh()
        if openLiveRecipe(path) || lastErrorIsRead { return }
        select(first)
    }

    /// `pendingConfirmID` opens that automation's card and is cleared.
    package func consumePendingConfirm() {
        guard let id = pendingConfirmID else { return }
        pendingConfirmID = nil
        showCard(id)
    }

    /// Opens what `pendingPushRequest` names and clears it: the compare panel
    /// for a conflict, else the recipe's card, a deleted one's too. `first`
    /// and `deleted` as for
    /// `autoSelect(first:deleted:)`: with the statuses already read, nothing
    /// changes later that would settle a recipe that is gone.
    package func consumePendingPushRequest(first: Int64? = nil, deleted: [String]? = nil) {
        guard let request = pendingPushRequest else { return }
        pendingPushRequest = nil
        if request.place == .compare {
            showCompare(path: request.path, workbenchID: request.workbenchID)
        } else if request.automationID > 0 {
            showCard(request.automationID)
        } else {
            showDeletedRecipe(path: request.path, workbenchID: request.workbenchID)
            autoSelect(first: first, deleted: deleted)
        }
    }

    /// **Discard Draft** of a new draft: its cached drafts go (so it is no
    /// longer a row) and the panel empties. A draft never drafted by the
    /// assistant has no cached draft; its in-memory draft is the editor center's.
    package func discardDraft(contextID: String) async {
        newDraftRoutes[contextID] = nil
        if case let .editor(.newDraft(current, _, _)) = panel, current == contextID { select(nil) }
        pressRoutes[contextID] = nil
        guard let row = draftRows.first(where: { $0.contextID == contextID }) else { return }
        draftRows.removeAll { $0.contextID == contextID }
        // A poll read in flight took its snapshot before the delete: it
        // would put the row back until the next tick.
        readGeneration += 1
        do {
            try await dbPool.write { try AutomationDraftCacheQueries.delete($0, conversationID: row.conversationID) }
        } catch {
            lastError = "Could not remove the draft: \(error.localizedDescription)"
            lastErrorIsRead = false
        }
    }

    /// A new draft's save landed as automation `automationID` (spec
    /// 2026-10-24 §4): its row leaves the list and its cached drafts go at
    /// once, with the editor's draft; once the draft's chat engine is idle
    /// and let go of, its conversation becomes the automation's editor chat
    /// (ask #528), with the words it did not send (`carryWords`). The selection is the caller's: this never empties the
    /// panel; `opened` (the caller opening the saved card) runs once the
    /// draft is gone and its chat moved. A **+ New Automation** draft's route
    /// is sent last, so it never holds the save up.
    package func draftSaved(
        contextID: String, conversationID: Int64, automationID: Int64, opened: @MainActor () -> Void = {}
    ) async {
        savedDraftConversations.insert(conversationID)
        defer { savedDraftConversations.remove(conversationID) }
        discardEditorDraft(AutomationEditorCenter.newDraftKey(conversationID: conversationID))
        let route = takeDraftRoute(contextID)
        await removeDraftCache(conversationID)
        draftRows.removeAll { $0.conversationID == conversationID }
        let key = EmbeddedChatKey(contextType: AutomationDraftRows.contextType, contextID: contextID,
                                  conversationID: conversationID)
        let released = await embeddedChats?.releaseWhenIdle(key)
        var moved = false
        do {
            moved = try await DatabaseEmbeddedChatStore.rekeyConversation(
                writes: chatWrites, conversationID: conversationID, toContextType: "automation",
                contextID: String(automationID))
        } catch {
            lastError = "Saved, but the draft's chat could not move to the automation: \(error.localizedDescription)"
            lastErrorIsRead = false
        }
        let home = moved || released == nil ? conversationID : await automationChat(automationID)
        // The turn waited for may have drafted again.
        await removeDraftCache(conversationID)
        // Last, with no await before `opened`: words typed until the panel switches go along.
        if let released {
            let target = home.map {
                EmbeddedChatKey(contextType: "automation", contextID: String(automationID), conversationID: $0)
            }
            if embeddedChats?.carryWords(of: released, to: target ?? key) == true {
                movedChats[automationID, default: 0] += 1
            }
        }
        opened()
        if let route { await routeSaved(automationID, route, reread: false) }
    }

    /// The conversation `automationID`'s editor chat opens; nil when it has none or the read failed.
    private func automationChat(_ automationID: Int64) async -> Int64? {
        try? await dbPool.read {
            try ChatConversationQueries.fetchByContext($0, type: "automation", id: String(automationID))?.id
        }
    }

    // MARK: - The editor's folder line

    /// The folder the editor's save puts the cards in (its Changed row's
    /// last line): the chat's newest suggestion, resolved against the Inbox
    /// menu (nothing before the menu's first read: a root-only tree would
    /// call an existing folder "New folder"), else the folder a new
    /// draft's **+ New Automation** started from; nil for none. For a saved
    /// automation (`automationID`) a suggestion an earlier save carried out
    /// (`suggestionKey` spent) counts no more — the owner may have moved it
    /// since — and none is shown for the folder it is already routed to,
    /// nor for the needs-approval built-in (Go refuses to move it).
    package func editorPlacement(
        suggestion: AutomationFolderSuggestion?,
        draftContextID: String?,
        automationID: Int64? = nil,
        suggestionKey: String? = nil
    ) -> InboxNewArtifactRoute? {
        guard let suggestion else { return draftContextID.flatMap { newDraftRoutes[$0] } }
        guard let tree = inboxFolderTree() else { return nil }
        guard let automationID else { return suggestion.route(in: tree) }
        if let suggestionKey, spentSuggestions[spentKey(automationID)] == suggestionKey { return nil }
        // Go keeps the needs-approval built-in in Needs approval: no move to promise.
        if items.first(where: { $0.id == automationID })?.automation.builtinID
            == InboxFolderQueries.needsApprovalBuiltinID { return nil }
        let route = suggestion.route(in: tree)
        if case let .existing(folderID) = route.destination, tree.routes[automationID] == folderID { return nil }
        return route
    }

    /// The chat entry a save press spends: the newest entry whenever it
    /// names a folder, the press saves and the Inbox menu has been read —
    /// also when its line was hidden because the automation already sits
    /// there, so the owner's later Move to Folder is never undone by a save
    /// with no new draft. Before the menu's first read the line is hidden
    /// and the save moves nothing (`editorPlacement`), so nothing is spent.
    package func suggestionSpentBySave(
        saves: Bool, suggestion: AutomationFolderSuggestion?, suggestionKey: String?
    ) -> String? {
        guard saves, suggestion != nil, inboxFolderTree() != nil else { return nil }
        return suggestionKey
    }

    private var spentSuggestions: [String: String] {
        defaults.dictionary(forKey: Self.spentSuggestionsKey) as? [String: String] ?? [:]
    }

    private func spentKey(_ automationID: Int64) -> String { "\(workspace)|\(automationID)" }

    /// Records the spent entry and drops this workspace's entries for
    /// automations no longer in the list (none dropped before it is read).
    private func spend(_ suggestionKey: String, for automationID: Int64) {
        var spent = spentSuggestions
        if !items.isEmpty {
            let live = Set(items.map { spentKey($0.id) })
            let prefix = workspace + "|"
            spent = spent.filter { !$0.key.hasPrefix(prefix) || live.contains($0.key) }
        }
        spent[spentKey(automationID)] = suggestionKey
        defaults.set(spent, forKey: Self.spentSuggestionsKey)
    }

    /// Before a new draft's save press: the folder its line shows goes with
    /// the save (`draftSaved` routes it); nil keeps the New flow's.
    package func setPressRoute(_ route: InboxNewArtifactRoute?, forDraft contextID: String) {
        pressRoutes[contextID] = route
    }

    /// After the editor's save press: `landed` is the automation this
    /// press's save wrote (`AutomationEditorCenter.commit`), nil when it
    /// saved nothing — then nothing is routed, whatever an earlier press
    /// left behind. A saved automation goes to the folder its line showed,
    /// and the chat entry it came from (`suggestionKey`) is spent.
    /// A new draft's route (the press's, else its New flow's) waits for
    /// `draftSaved` when the save finished (`.done`); a save that landed
    /// short of that (not turned on, auto not kept) is routed now, so a
    /// panel closed on the failure never loses it.
    package func routeEditorSave(
        key: Int64,
        landed: Int64?,
        draftContextID: String?,
        editor: AutomationEditorCenter,
        route: InboxNewArtifactRoute?,
        spending suggestionKey: String? = nil
    ) async {
        guard let landed else { return }
        guard let draftContextID else {
            // Spent even when the route fails: Try Again keeps it.
            if let suggestionKey { spend(suggestionKey, for: landed) }
            if let route { await routeSaved(landed, route, reread: false) }
            return
        }
        guard editor.saving[key] != .done, let draftRoute = takeDraftRoute(draftContextID) else { return }
        await routeSaved(landed, draftRoute, reread: false)
    }

    /// A new draft's route, taken once: the save press's folder, else the
    /// New flow's.
    private func takeDraftRoute(_ contextID: String) -> InboxNewArtifactRoute? {
        let pressRoute = pressRoutes.removeValue(forKey: contextID)
        let newFlowRoute = newDraftRoutes.removeValue(forKey: contextID)
        return pressRoute ?? newFlowRoute
    }

    /// Sends the saved automation's route; a failure keeps the folder for
    /// **Try Again** and never touches the saved recipe.
    private func routeSaved(_ automationID: Int64, _ route: InboxNewArtifactRoute, reread: Bool) async {
        if let reason = await routeSavedAutomation(automationID, route.cliDestination, reread) {
            routeFailures[automationID] = InboxRouteFailure(route: route, reason: reason)
        } else {
            routeFailures[automationID] = nil
        }
    }

    /// The folder template `name`'s panel in `scope` routes to, if any.
    package func templateRoute(name: String, scope: AutomationScopeChoice) -> InboxNewArtifactRoute? {
        templateRoutes[AutomationTemplatePanels.key(template: name, scope: scope)]
    }

    /// A template's install starts: its folder is the New flow's route as
    /// it is now — the template opened again mid-install (a plain New, or
    /// a New from another folder) never changes it. The returned hook
    /// routes each copy the install made there, one call each (a failure
    /// keeps **Try Again** on that copy's card like a save's), and forgets
    /// the panel's route unless a newer flow has set another since.
    package func templateInstallStarted(
        name: String, scope: AutomationScopeChoice
    ) -> @MainActor ([Int64]) async -> Void {
        let key = AutomationTemplatePanels.key(template: name, scope: scope)
        let route = templateRoutes[key]
        return { [weak self] ids in
            guard let self, let route else { return }
            if templateRoutes[key] == route { templateRoutes[key] = nil }
            for id in ids { await routeSaved(id, route, reread: false) }
        }
    }

    /// **Try Again** on "Saved. The folder was not created": re-reads the
    /// menu, then sends the route once more. A press while one runs is ignored.
    package func retryRoute(_ automationID: Int64) async {
        guard let failure = routeFailures[automationID], !routeRetrying.contains(automationID) else { return }
        routeRetrying.insert(automationID)
        defer { routeRetrying.remove(automationID) }
        await routeSaved(automationID, failure.route, reread: true)
    }

    private func removeDraftCache(_ conversationID: Int64) async {
        do {
            try await dbPool.write { try AutomationDraftCacheQueries.delete($0, conversationID: conversationID) }
        } catch {
            lastError = "Could not remove the saved draft: \(error.localizedDescription)"
            lastErrorIsRead = false
        }
    }

    /// Shows or hides a run's steps in the history.
    package func toggleRun(_ runID: Int64) {
        if expandedRuns.remove(runID) == nil {
            expandedRuns.insert(runID)
            refresh()
        }
    }

    /// The card's newest run opens expanded (mockup 1) the first time it is
    /// the newest; the owner's collapse then sticks across card appearances.
    package func expandNewestRun(_ id: Int64) {
        guard let newest = runs[id]?.first?.id, expandedAsNewest[id] != newest else { return }
        expandedAsNewest[id] = newest
        if !expandedRuns.contains(newest) { toggleRun(newest) }
    }

    /// Navigation into a card, optionally with one run's steps open (a
    /// notification, an Inbox card's label).
    package func open(automationID: Int64, runID: Int64?) {
        if automationID != selectedID { expandedRuns = [] }
        selectedID = automationID
        panel = .card(automationID)
        composerPrefill = nil
        if let runID { expandedRuns.insert(runID) }
        refresh()
        revealSection(ofAutomation: automationID)
    }

    /// Reads the card's `show --json`. The card calls it on open and whenever
    /// the recipe's hashes change; a failure keeps the previous detail. A
    /// cancelled read (a fast row switch, leaving the tab) is not a failure.
    package func loadDetail(_ id: Int64) async {
        do {
            details[id] = try await cli.show(id)
            detailErrors[id] = nil
        } catch is CancellationError {
            return
        } catch {
            if Task.isCancelled { return }
            detailErrors[id] = Self.message(for: error)
        }
    }

    // MARK: - Templates

    /// Reads the gallery's templates. A CLI without the subcommand (older than
    /// P6 part 2) is the empty gallery, not an error: cobra answers
    /// `automations templates --json` there with "unknown flag: --json" (the
    /// parent takes any word, not the flag).
    package func loadTemplates() async {
        templatesLoading = true
        defer { templatesLoading = false }
        do {
            templates = try await cli.templates()
            templatesError = nil
        } catch {
            templates = []
            let message = Self.message(for: error)
            let unknown = ["unknown command", "unknown flag"].contains { message.localizedCaseInsensitiveContains($0) }
            templatesError = unknown ? nil : message
        }
    }

    // MARK: - CLI operations

    /// `.failed` when the call failed (`lastError` says why too), `.busy`
    /// when another call on `id` is in flight (nothing sent). A recipe with
    /// a start form shows it first (`launcher`): the card's Run now and the
    /// Inbox's Run Now come here. A form closed without Run is `.done` with
    /// nothing queued; a form already up comes forward instead (D15).
    @discardableResult
    package func runNow(_ id: Int64) async -> AutomationCallResult {
        if launcher.bringOpenFormForward() { return .done }
        return await launchRun(id, snapshot: nil, rerunOf: nil)
    }

    /// Run now of `automation` as its caller read it: the workbench ⚡ menu
    /// decides "ask first" from this snapshot, and the run uses the same one.
    @discardableResult
    package func runNow(_ automation: Automation) async -> AutomationCallResult {
        if launcher.bringOpenFormForward() { return .done }
        return await launchRun(automation.id, snapshot: automation, rerunOf: nil)
    }

    /// Repeats a failed (or interrupted) run: `automations run <id> --rerun-of <run>`;
    /// a recipe with a start form opens it prefilled from that run's values (D8).
    package func rerun(_ id: Int64, runID: Int64) async {
        if launcher.bringOpenFormForward() { return }
        await launchRun(id, snapshot: nil, rerunOf: runID)
    }

    /// Quick run's start (palette, tray, keys, deck) of `subject` through the launcher,
    /// counted like the card's (`callHooks`): a change on its way holds it
    /// (a form says to wait, a run without one throws `Held`); a run on its
    /// way does not — a run without a form coalesces in the CLI (AUTO-09),
    /// one with a form queues its own (D5). `logNote`: see the launcher's `run`.
    package func quickRun(
        _ subject: StartFormSubject, logNote: String? = nil
    ) async throws -> AutomationRunLauncher.Outcome {
        let hooks = callHooks(subject.id, dry: false) // a quick run is a run (QuickRunCatalog)
        return try await launcher.run(subject, logNote: logNote, onSubmit: hooks.start, onAttemptEnd: hooks.end)
    }

    /// One start's bookkeeping: `start` counts its CLI call (or answers the
    /// wait message while a change is on its way), `end` uncounts it. A
    /// dry run the CLI took stays counted until its steps are read
    /// (`dryRun` lets it go).
    private func callHooks(
        _ id: Int64,
        dry: Bool,
        reservation: Int? = nil
    ) -> (start: @MainActor () -> String?, end: @MainActor (Bool) -> Void) {
        var counted = false
        let start: @MainActor () -> String? = { [weak self] in
            guard let self else { return nil }
            if let change = changes[id] { return Self.waitMessage(change) }
            if let reservation { unreserve(id, reservation) } // the count takes over
            if dry { dryRunCalls[id, default: 0] += 1 } else { runCalls[id, default: 0] += 1 }
            counted = true
            return nil
        }
        let end: @MainActor (Bool) -> Void = { [weak self] queued in
            guard counted, !(dry && queued) else { return }
            counted = false
            self?.endCall(id, dry: dry)
        }
        return (start, end)
    }

    private func reserve(_ id: Int64, _ operation: Operation) -> Int {
        nextReservation += 1
        reservations[id] = Reservation(operation: operation, token: nextReservation)
        return nextReservation
    }

    private func unreserve(_ id: Int64, _ token: Int) {
        if reservations[id]?.token == token { reservations[id] = nil }
    }

    private func endCall(_ id: Int64, dry: Bool) {
        if dry {
            dryRunCalls[id] = max(0, (dryRunCalls[id] ?? 0) - 1)
            if dryRunCalls[id] == 0 { dryRunCalls[id] = nil }
        } else {
            runCalls[id] = max(0, (runCalls[id] ?? 0) - 1)
            if runCalls[id] == 0 { runCalls[id] = nil }
        }
    }

    /// A start form's Run while `other` is on its way on the same automation.
    nonisolated package static func waitMessage(_ other: Operation) -> String {
        let what = switch other {
        case .running: "run"
        case .dryRunning: "dry run"
        case .enabling: "turn on or off"
        case .deleting: "delete"
        case .cancelling: "cancel"
        }
        return "Wait for the \(what) to finish, then Run again."
    }

    /// The automation as it is now; nil when the database does not know it.
    package func currentAutomation(_ id: Int64) async throws -> Automation? {
        try await dbPool.read { db in try AutomationQueries.fetchAutomation(db, id: id) }
    }

    /// `.busy` (nothing sent) while anything is on its way on `id`, as the
    /// card's disabled buttons show; a quick run is the one that may join a
    /// run on its way (the CLI coalesces).
    private func launchRun(_ id: Int64, snapshot: Automation?, rerunOf: Int64?) async -> AutomationCallResult {
        guard busy[id] == nil else { return .busy }
        let token = reserve(id, .running)
        defer { unreserve(id, token) }
        return await call { _ in
            _ = try await self.launch(id, snapshot: snapshot, mode: .run, rerunOf: rerunOf, reservation: token)
        }
    }

    /// Runs `automations dry-run` (the owner's click; it works for an
    /// unconfirmed recipe too), after its start form when it has one, and
    /// renders the returned run's steps. The card shows "Dry run…" only
    /// while a dry-run call is on its way: a form closed without Run, or a
    /// call that ends while another is still on its way, never leaves it
    /// stuck or overwrites a newer result.
    package func dryRun(_ id: Int64) async {
        if launcher.bringOpenFormForward() { return }
        guard busy[id] == nil else { return }
        let token = reserve(id, .dryRunning)
        defer { unreserve(id, token) }
        do {
            if case let .dryRan(result) = try await launch(id, snapshot: nil, mode: .dryRun, rerunOf: nil,
                                                           reservation: token) {
                await showDryRun(result, of: id)
                endCall(id, dry: true) // counted until its steps were read
            }
        } catch {
            dryRunResults[id] = .failed(Self.message(for: error))
        }
        afterCLICall()
    }

    /// The run already happened (and spent its tokens): a failed read of
    /// its steps says so, so the owner does not pay for a retry.
    private func showDryRun(_ result: AutomationsCLI.DryRunResult, of id: Int64) async {
        await beforeRead(.steps)
        do {
            let runSteps = try await dbPool.read { db in try AutomationQueries.fetchSteps(db, runID: result.runID) }
            dryRunResults[id] = .done(
                runID: result.runID,
                lines: DryRunPresentation.lines(steps: runSteps),
                tokens: result.inputTokens + result.outputTokens,
                status: result.status
            )
        } catch {
            dryRunResults[id] = .failed(Self.stepsUnreadable(status: result.status,
                                                             tokens: result.inputTokens + result.outputTokens,
                                                             error: error))
        }
    }

    /// Runs `id` in `mode` through the launcher: its start form first when
    /// the recipe has one (`snapshot`, else read now, never from a stale
    /// list), a rerun's form prefilled from run `rerunOf`'s values. The
    /// press's `reservation` holds the card through these reads; each CLI
    /// call is then counted while on its way (`callHooks`), so the card is
    /// never busy while only the form is up. An id the database does
    /// not know runs without a form, and the CLI answers for it as before.
    private func launch(
        _ id: Int64,
        snapshot: Automation?,
        mode: StartFormSubject.Mode,
        rerunOf: Int64?,
        reservation: Int
    ) async throws -> AutomationRunLauncher.Outcome {
        await beforeRead(.automation)
        let automation: Automation? = if let snapshot { snapshot } else { try await currentAutomation(id) }
        let subject = automation.map { StartFormSubject(automation: $0, mode: mode) }
            ?? StartFormSubject(id: id, name: "", lead: "", inputs: [], mode: mode)
        var remembered: [String: StartFormValue]?
        if let rerunOf, !subject.inputs.isEmpty {
            remembered = try await dbPool.read { db in try AutomationQueries.fetchRuns(db, ids: [rerunOf]) }.first?.input
        }
        // A form up frees the card (the form gate holds further presses).
        if !subject.inputs.isEmpty { unreserve(id, reservation) }
        let hooks = callHooks(id, dry: mode == .dryRun, reservation: reservation)
        return try await launcher.run(subject, rerunOf: rerunOf, remembered: remembered,
                                      onSubmit: hooks.start, onAttemptEnd: hooks.end)
    }

    @discardableResult
    package func setEnabled(_ id: Int64, _ on: Bool) async -> AutomationCallResult {
        await perform(.enabling, on: id) { cli in try await cli.setEnabled(id, on) }
    }

    /// Deletes the recipe the owner was shown (`contentHash` is its text's as
    /// the confirmation opened); the card's state, and an open editor's draft of
    /// it, go only once the CLI succeeded (from the tab or the Inbox alike).
    @discardableResult
    package func delete(_ id: Int64, contentHash: String) async -> AutomationCallResult {
        let result = await perform(.deleting, on: id) { cli in try await cli.delete(id, contentHash: contentHash) }
        guard result == .done else { return result }
        if selectedID == id { select(nil) }
        discardEditorDraft(id)
        routeFailures[id] = nil
        runs[id] = nil
        reports[id] = nil
        grants[id] = nil
        details[id] = nil
        detailErrors[id] = nil
        dryRunResults[id] = nil
        expandedAsNewest[id] = nil
        return result
    }

    package func cancel(runID: Int64) async {
        let owner = items.first { $0.activeRun?.id == runID }?.id
            ?? runs.first { $0.value.contains { $0.id == runID } }?.key
        guard let owner else {
            await call { cli in try await cli.cancel(runID: runID) }
            return
        }
        await perform(.cancelling, on: owner) { cli in try await cli.cancel(runID: runID) }
    }

    /// One change (turn on/off, delete, cancel) on `id`, exclusive: `.busy`
    /// (nothing sent) while another change or any run or dry-run call on
    /// `id` is on its way. A failure leaves the list as it was and puts the
    /// CLI's stderr in `lastError` and in `.failed`.
    @discardableResult
    private func perform(
        _ operation: Operation, on id: Int64, _ body: (AutomationsCLI) async throws -> Void
    ) async -> AutomationCallResult {
        guard busy[id] == nil else { return .busy }
        changes[id] = operation
        defer { changes[id] = nil }
        return await call(body)
    }

    @discardableResult
    private func call(_ body: (AutomationsCLI) async throws -> Void) async -> AutomationCallResult {
        var result = AutomationCallResult.done
        do {
            try await body(cli)
        } catch {
            let message = Self.message(for: error)
            lastError = message
            lastErrorIsRead = false
            result = .failed(message)
        }
        afterCLICall()
        return result
    }

    /// Quick run started a run through its own CLI call: read now and take
    /// the fast cadence at once.
    package func noteRunStarted() {
        afterCLICall()
    }

    /// A CLI call may have started a run: read now, and restart the poll so
    /// an active run gets the fast cadence at once.
    private func afterCLICall() {
        refresh()
        if pollTask != nil { schedulePoll() }
    }

    /// A dry run that finished but whose steps could not be read.
    package static func stepsUnreadable(status: String, tokens: Int64, error: Error) -> String {
        "Dry run finished (\(status), \(AutomationCardPresentation.number(tokens)) tokens); could not load its steps: "
            + error.localizedDescription
    }

    /// A failed CLI call in words: its stderr, else the exit code.
    package static func message(for error: Error) -> String {
        if case let CLIRunnerError.nonZeroExit(code, stderr) = error {
            let text = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
            return text.isEmpty ? "watchtower exited with code \(code)" : text
        }
        return error.localizedDescription
    }
}

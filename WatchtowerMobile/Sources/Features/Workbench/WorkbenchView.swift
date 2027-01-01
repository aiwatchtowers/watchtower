import SwiftUI
import WatchtowerKit
import WatchtowerSync

/// The Workbench tab, level 2: a title switcher over the workbenches, New
/// session (the start sheet with a target picker), the branch (the board counts
/// beside it on Board only, #1788) and the Sessions | Board segment. Sessions lists
/// the workbench's sessions split as Now splits them, the Watchman's merge cards on
/// top and the closed asks folded at the end (#3058). On Board, + opens New target;
/// the switcher's Project Setup… opens the project's setup.
/// A session row's long press offers Close Session… (phone session close,
/// mockup screen 6); a close the tower kept or refused opens its session to
/// show the kept card or the refusal.
/// Its pushes go on the tab's path (iPhone Duo spec §4): a started session, Project setup and a close result land in
/// the detail column in two columns and on top of the stack on an iPhone.
struct WorkbenchView: View {
    enum Segment: String, CaseIterable, Identifiable {
        case sessions = "Sessions"
        case board = "Board"
        /// Only when the workbench has automations (ask #692).
        case automations = "Automations"

        var id: Self { self }
    }

    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnMode) private var mode
    let replica: WorkbenchReplicaModel
    let writer: BoardWriter
    @State private var workbenchID: Int64
    @State private var segment: Segment
    @State private var showClosed = false
    @State private var showOlder = false
    /// The opened row inside a fold the list was taken to; the fold's content scrolls on to it once built.
    @State private var pendingRow: OpenedScroll.Pending?
    /// The folds whose content is built now (its `onAppear` without its `onDisappear`): only a row in one of them can
    /// be scrolled to straight away.
    @State private var builtFolds: Set<RowFold> = []
    /// The session whose Close Session… waits for the confirmation, and the confirmation shown.
    @State private var closingSession: Int64?
    @State private var closeShown: SessionActionsModel.CloseConfirmation?
    @State private var sendError: String?
    /// The workbench's `orchestrator_feed` record: its merge cards stand on top of Sessions.
    @State private var feed: WatchmanFeedSource?

    /// A feed record in hand instead of the replica's (the shots and the tests).
    private let givenFeed: WatchmanFeedSource?
    /// The switcher's items drawn on the screen as well as in the title menu (tests only: a hosted `Menu` never shows
    /// its items, so a test taps them here, wired to this view's own selection and Project setup).
    private let inlineSwitcher: Bool
    /// The same, for the `WorkbenchView` the Workbench tab builds on its path (`\.inlineWorkbenchSwitcher`).
    @Environment(\.inlineWorkbenchSwitcher) private var inlineFromEnvironment
    /// Opened on the Workbench path (`WorkbenchScreenView`): picking another workbench in the title switcher opens it
    /// on the path, so a fold, the tab's close queue and the detail all follow the new one.
    private let onPath: Bool

    /// `segment` and `feed` are for the screenshot tour and the tests; the app always opens Sessions over the replica.
    init(
        replica: WorkbenchReplicaModel,
        writer: BoardWriter,
        workbenchID: Int64,
        segment: Segment = .sessions,
        feed: WatchmanFeedSource? = nil,
        inlineSwitcher: Bool = false,
        onPath: Bool = false
    ) {
        self.replica = replica
        self.writer = writer
        _workbenchID = State(initialValue: workbenchID)
        _segment = State(initialValue: segment)
        givenFeed = feed
        self.inlineSwitcher = inlineSwitcher
        self.onPath = onPath
        _feed = State(initialValue: feed)
    }

    var body: some View {
        TimelineView(.periodic(from: .now, by: 60)) { context in
            if let menu = menu(at: context.date) {
                content(menu, now: context.date)
            } else {
                ContentUnavailableView(
                    "Workbench not found",
                    systemImage: "hammer",
                    description: Text("It was removed on your tower.")
                )
            }
        }
        .safeAreaInset(edge: .top) {
            if inlineSwitcher || inlineFromEnvironment {
                VStack(alignment: .leading) { switcherItems.inline() }
            }
        }
        .navigationBarTitleDisplayMode(.inline)
        // Another workbench, or the last automation removed, leaves no Automations segment.
        .onChange(of: segments) { if !segments.contains(segment) { segment = .sessions } }
        // The segment outlives a fold, which builds this view again (in memory only); the memory goes with the
        // workbench leaving the path, so a reopened workbench opens on Sessions (`AppNavigation.workbenchSegments`).
        .onAppear { restoreSegment() }
        .onChange(of: segment) { old, _ in
            // The owner leaving the Board segment: the board opens as before next time (its filter and search are
            // kept only while Board stays chosen, `BoardView.restoreMemory`).
            if old == .board, onPath { env.navigation.workbenchBoards[workbenchID] = nil }
            rememberSegment()
        }
        // A pick in the switcher: the segment shown now is the new workbench's.
        .onChange(of: workbenchID) { rememberSegment() }
        // Show sessions from a Watchman start: a workbench screen already on the stack goes to its Sessions.
        .onChange(of: env.navigation.sessionsAsked) { segment = .sessions }
        .toolbar {
            ToolbarItem(placement: .principal) { switcher }
            // Automations only runs what the Mac has: nothing to add there.
            if segment != .automations {
                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        // Both open on the tab's host (`TabSheet`), so a fold keeps them and their text.
                        let tab = AppTab.workbench
                        if segment == .board {
                            env.navigation.present(.newTarget(workbenchID: workbenchID, parentID: nil), in: tab)
                        } else {
                            let request = StartSessionRequest(workbenchID: workbenchID, target: nil, fixed: false, opens: .workbench)
                            env.navigation.present(.startSession(request), in: tab)
                        }
                    } label: {
                        Label(segment == .board ? "New target" : "New session", systemImage: "plus")
                    }
                    .disabled(replica.snapshot.workbench(workbenchID) == nil)
                }
            }
        }
        .task(id: workbenchID) { feed = givenFeed ?? WatchmanFeedSource(store: env.store, workbenchID: workbenchID) }
        .closeConfirmation(
            $closeShown,
            current: { [closingSession] in closeConfirmation(closingSession) },
            onConfirm: { [closingSession] item in close(closingSession, stop: item.stopsAgent) }
        )
        .alert("Couldn't send", isPresented: Binding(get: { sendError != nil }, set: { if !$0 { sendError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(sendError ?? "")
        }
        .closeQueue(workbenchID: workbenchID, replica: replica)
    }

    private func restoreSegment() {
        guard onPath else { return }
        if let kept = env.navigation.workbenchSegments[workbenchID], segments.contains(kept), kept != segment {
            segment = kept
        } else {
            rememberSegment()
        }
    }

    private func rememberSegment() {
        guard onPath, env.navigation.workbenchSegments[workbenchID] != segment else { return }
        env.navigation.workbenchSegments[workbenchID] = segment
    }

    /// A session New session started: the detail's screen (the right column in two columns, on top of the list on an
    /// iPhone), in place of what the detail showed.
    static func openStarted(_ sessionID: Int64, navigation: AppNavigation) {
        navigation.open(WorkbenchScreen.session(SessionRoute(id: sessionID)), in: .workbench)
    }

    /// One step of the list's close opens: the session to push for the next close result `workbenchID`'s list sent,
    /// marking it handled. While another session is on top of the path (`open`), the next result stays queued; the
    /// list asks again once that screen goes.
    static func nextCloseOpen(
        _ starter: SessionStarter, pending: [PendingAction], workbenchID: Int64, open: SessionRoute?, onScreen: AlertDestination?
    ) -> SessionRoute? {
        guard let id = starter.sessionToOpen(pending: pending, workbenchID: workbenchID) else { return nil }
        // Its own screen on top already shows the result: handled, so backing out to the list does not push it again.
        if case let .session(_, onScreenID)? = onScreen, onScreenID == id {
            starter.opened(id)
            return nil
        }
        if let open, open.id != id { return nil }
        let pushes = opensForClose(id, open: open, onScreen: onScreen)
        starter.opened(id)
        return pushes ? SessionRoute(id: id) : nil
    }

    /// Whether the list pushes `sessionID` to show how its close ended (kept, refused): not when that session is
    /// already on screen, or a second copy would stack on it.
    static func opensForClose(_ sessionID: Int64, open: SessionRoute?, onScreen: AlertDestination?) -> Bool {
        if open?.id == sessionID { return false }
        if case let .session(_, id)? = onScreen, id == sessionID { return false }
        return true
    }

    /// A session row's actions, as its workchat builds them; nil once the session is gone.
    private func actions(_ sessionID: Int64, now: Date) -> SessionActionsModel? {
        SessionActionsModel.current(sessionID, snapshot: replica.snapshot, env: env, now: now)
    }

    private func closeConfirmation(_ sessionID: Int64?) -> SessionActionsModel.CloseConfirmation? {
        sessionID.flatMap { actions($0, now: .now)?.closeConfirmation }
    }

    /// The long press on a session row.
    private func listMenu(_ sessionID: Int64) -> [WorkchatMenuItem] {
        actions(sessionID, now: .now).map(WorkchatModel.listMenu) ?? []
    }

    /// Close Session… on a row's long press: the confirmation as the session reads now.
    private func askClose(_ sessionID: Int64) {
        closingSession = sessionID
        closeShown = closeConfirmation(sessionID)
    }

    /// The id comes from the render that showed the dialog; `stop` from the confirmation the owner tapped.
    private func close(_ sessionID: Int64?, stop: Bool) {
        guard let id = sessionID else { return }
        Task {
            do {
                try await env.sessionStarts.close(sessionID: id, stop: stop, listWorkbenchID: workbenchID)
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
    }

    /// Automations shows only when the workbench has some.
    private var segments: [Segment] {
        let automations = replica.snapshot.workbench(workbenchID)?.automations ?? []
        return automations.isEmpty ? [.sessions, .board] : Segment.allCases
    }

    private func menu(at date: Date) -> WorkbenchMenuModel? {
        WorkbenchMenuModel(
            workbenchID: workbenchID, snapshot: replica.snapshot, now: date, asOf: env.macReachability(now: date).asOf,
            typing: replica.typing
        )
    }

    private var switcherItems: WorkbenchSwitcherItems {
        let navigation = env.navigation
        let id = workbenchID
        return WorkbenchSwitcherItems(
            workbenches: replica.snapshot.orderedWorkbenches, selection: selection,
            openSetup: { navigation.open(WorkbenchScreen.setup(workbenchID: id), in: .workbench) },
            hasWorkbench: replica.snapshot.workbench(workbenchID) != nil)
    }

    /// The switcher's pick. On the path it opens the workbench there: the list column shows it and the detail of the
    /// one switched from empties (`AppNavigation.workbenchListPath`).
    private var selection: Binding<Int64> {
        Binding(get: { workbenchID }, set: { [onPath, navigation = env.navigation] id in
            workbenchID = id
            // The same workbench again keeps the detail (`workbenchListPath`).
            if onPath { navigation.open(WorkbenchRoute(id: id), in: .workbench) }
        })
    }

    private var switcher: some View {
        Menu {
            switcherItems
        } label: {
            HStack(spacing: Spacing.small) {
                Text(replica.snapshot.workbench(workbenchID)?.name ?? "Workbench")
                    .font(.headline)
                    .foregroundStyle(.primary)
                Image(systemName: "chevron.down")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
            }
        }
        .accessibilityLabel("Switch workbench")
    }

    private func content(_ menu: WorkbenchMenuModel, now: Date) -> some View {
        VStack(spacing: Spacing.regular) {
            // How old the data is when the tower's updates stopped (#1873); nothing while fresh.
            ReplicaFreshnessLine(now: now, inset: Spacing.large)
            HStack(spacing: Spacing.regular) {
                if let branch = menu.branch {
                    Pill(text: branch, style: .neutral, monospaced: true)
                }
                // The board's numbers belong to the board (#1788).
                if segment == .board {
                    MetaLine(items: menu.boardCounts).font(TypeScale.meta)
                }
                Spacer(minLength: 0)
            }
            .padding(.horizontal, Spacing.large)
            Picker("View", selection: $segment) {
                ForEach(segments) { Text($0.rawValue).tag($0) }
            }
            .pickerStyle(.segmented)
            .padding(.horizontal, Spacing.large)
            switch segment {
            // The working timers tick each second; the rest follows the
            // minute timeline.
            case .sessions:
                TimelineView(.periodic(from: .now, by: 1)) { context in
                    sessions(self.menu(at: context.date) ?? menu)
                }
            case .board: BoardView(replica: replica, writer: writer, workbenchID: menu.id, now: now, remembers: onPath)
            case .automations: WorkbenchAutomationsView(replica: replica, writer: writer, workbenchID: menu.id, now: now)
            }
        }
    }

    /// Sessions (spec §5.5, mockup 2; #1788): the Watchman's merge cards, the
    /// asks, With Watchman (#3675), one card per section, the older fold, then the closed asks. A `ScrollView`,
    /// so each row is its own link.
    private func sessions(_ menu: WorkbenchMenuModel) -> some View {
        ScrollViewReader { proxy in
            sessionsScroll(menu, proxy)
                // A fold builds this list again: it opens at the row the detail shows (iPhone Duo spec §5).
                .onAppear { scrollToOpened(menu, proxy) }
                // A fold closed before its content took the list on: a later open must not jump to that row.
                .onChange(of: showOlder) { _, shown in if !shown, pendingRow?.fold == .older { pendingRow = nil } }
                .onChange(of: showClosed) { _, shown in if !shown, pendingRow?.fold == .closed { pendingRow = nil } }
        }
    }

    /// The session or ask the detail column shows, when its row is in this list and the list is beside the detail:
    /// the fold that holds it (older sessions, closed asks) opens and the list scrolls to it. A lazy stack has no frame
    /// for a row it has not built yet, and a row inside a fold may sit below the built rows (a long list): the list goes
    /// to the fold first, and the fold's content, once built, takes it on to the row (`foldBuilt`).
    private func scrollToOpened(_ menu: WorkbenchMenuModel, _ proxy: ScrollViewProxy) {
        guard mode != .stack, let anchor = Self.openedAnchor(menu, detail: env.navigation.workbenchDetailPath.first) else {
            pendingRow = nil
            return
        }
        let scroll = OpenedScroll(anchor) { builtFolds.contains($0) }
        pendingRow = scroll.pending
        switch scroll.pending?.fold {
        case .older?: showOlder = true
        case .closed?: showClosed = true
        case nil: break
        }
        // After the rows are laid out.
        Task { proxy.scrollTo(scroll.target, anchor: scroll.atTop ? .top : .center) }
    }

    /// `fold`'s content was built: the row the list was taken to that fold for is now there to scroll to.
    private func foldBuilt(_ fold: RowFold, _ proxy: ScrollViewProxy) {
        builtFolds.insert(fold)
        guard let row = OpenedScroll.consume(&pendingRow, built: fold) else { return }
        Task { proxy.scrollTo(row, anchor: .center) }
    }

    /// Where the list goes for the opened row (final review F6, rounds 2 and 3): straight to a row outside the folds
    /// or in a fold whose content is built; otherwise to the fold first, open or not (a list built again, a switch back
    /// to Sessions, has not built a fold below the screen yet), and the fold's content takes it on to the row once built.
    struct OpenedScroll: Equatable {
        /// The row a fold's content scrolls on to once built.
        struct Pending: Equatable {
            let fold: RowFold
            let row: String
        }

        let target: String
        let atTop: Bool
        let pending: Pending?

        init(_ anchor: (fold: RowFold?, row: String), built: (RowFold) -> Bool) {
            if let fold = anchor.fold, !built(fold) {
                (target, atTop, pending) = (fold.scrollID, true, Pending(fold: fold, row: anchor.row))
            } else {
                (target, atTop, pending) = (anchor.row, false, nil)
            }
        }

        /// `fold`'s content was built: the row waiting for it, once; nil for another fold's or none.
        static func consume(_ pending: inout Pending?, built fold: RowFold) -> String? {
            guard let waiting = pending, waiting.fold == fold else { return nil }
            pending = nil
            return waiting.row
        }
    }

    /// The fold of Sessions that holds a row.
    enum RowFold: Hashable {
        case older, closed

        var scrollID: String {
            switch self {
            case .older: WorkbenchRowAnchor.olderFold
            case .closed: WorkbenchRowAnchor.closedFold
            }
        }
    }

    /// Where the row for `detail` (what the detail column shows) sits in `menu`: its scroll id and the fold that holds
    /// it, nil for a row outside the folds; nil when the list has no row for it (final review F6: one pure function).
    static func openedAnchor(_ menu: WorkbenchMenuModel, detail: WorkbenchScreen?) -> (fold: RowFold?, row: String)? {
        switch detail {
        case let .session(route)?:
            let row = WorkbenchRowAnchor.session(route.id)
            if menu.older.contains(where: { $0.id == route.id }) { return (.older, row) }
            let listed = menu.sections.contains { $0.rows.contains { $0.id == route.id } }
                || menu.watchman.contains { $0.id == route.id || $0.folded.contains { $0.id == route.id } }
            return listed ? (nil, row) : nil
        case let .ask(route)?:
            let row = WorkbenchRowAnchor.ask(route.id)
            if menu.closedAsks.contains(where: { $0.id == route.id }) { return (.closed, row) }
            return menu.unattachedAsks.contains { $0.destination == .ask(route.id) } ? (nil, row) : nil
        default:
            return nil
        }
    }

    private func sessionsScroll(_ menu: WorkbenchMenuModel, _ proxy: ScrollViewProxy) -> some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: 0) {
                // A record of the workbench switched from never shows on this one.
                let record = feed?.record.flatMap { $0.workbenchID == menu.id ? $0 : nil }
                let merges = WatchmanMergeRow.rows(record, taps: env.watchmanChat.taps)
                if !merges.isEmpty {
                    let client = env.watchmanChat
                    WatchmanMergeCards(rows: merges) { params in Task { await client.tap(params) } }
                }
                if !menu.unattachedAsks.isEmpty {
                    SectionHeader("Asks", count: menu.unattachedAsks.count, tone: .waitingForYou, style: .title)
                    WaitingStack(asks: menu.unattachedAsks)
                }
                if !menu.watchman.isEmpty {
                    SectionHeader(WatchmanPhoneText.withWatchman, count: menu.watchman.count, tone: .purple, style: .title)
                    WatchmanListBlock(rows: menu.watchman, menu: listMenu) { askClose($0) }
                }
                if let empty = menu.sessionsEmptyText {
                    Text(empty).foregroundStyle(.secondary).padding(.top, Spacing.large)
                }
                ForEach(menu.sections) { section in
                    SectionHeader(section.title, count: section.rows.count, tone: section.tone, style: .title)
                    SessionCard(rows: section.rows, menu: listMenu) { askClose($0) }
                }
                if let older = menu.olderLabel {
                    DisclosureGroup(older, isExpanded: $showOlder) {
                        SessionCard(rows: menu.older, menu: listMenu) { askClose($0) }
                            .onAppear { foldBuilt(.older, proxy) }
                            .onDisappear { builtFolds.remove(.older) }
                    }
                    .id(WorkbenchRowAnchor.olderFold)
                    .font(.footnote)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.small)
                    .padding(.top, Spacing.medium)
                }
                if let closed = menu.closedLabel {
                    DisclosureGroup(closed, isExpanded: $showClosed) {
                        VStack(alignment: .leading) {
                            ForEach(menu.closedAsks) { ask in
                                RouteLink(AskRoute(id: ask.id)) {
                                    VStack(alignment: .leading, spacing: Spacing.tight) {
                                        Text(ask.title).font(TypeScale.rowTitle).foregroundStyle(.primary)
                                        Text(AskText.status(ask)).font(TypeScale.meta).foregroundStyle(.secondary)
                                    }
                                    .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
                                    .contentShape(Rectangle())
                                }
                                .buttonStyle(.plain)
                                .openedRow(AskRoute(id: ask.id), in: .workbench, scrollID: WorkbenchRowAnchor.ask(ask.id))
                            }
                        }
                        .onAppear { foldBuilt(.closed, proxy) }
                        .onDisappear { builtFolds.remove(.closed) }
                    }
                    .id(WorkbenchRowAnchor.closedFold)
                    .font(.footnote)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.small)
                    .padding(.top, Spacing.medium)
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.large)
        }
        .background(Color(.systemBackground))
    }
}

/// A section's sessions on one card (mockup 2): the state mark, the title,
/// the Mac's caption and the time, rows split by hairlines; each opens its
/// workchat; a long press offers what `menu` gives the row (Close Session…).
private struct SessionCard: View {
    let rows: [SessionRowModel]
    let menu: (Int64) -> [WorkchatMenuItem]
    let onClose: (Int64) -> Void

    var body: some View {
        VStack(spacing: 0) {
            ForEach(Array(rows.enumerated()), id: \.element.id) { index, row in
                if index > 0 {
                    CardRowDivider()
                }
                RouteLink(SessionRoute(id: row.id)) {
                    PhoneStateRow(icon: row.icon, title: row.title, metaItems: row.panelMetaItems, time: row.time)
                }
                .buttonStyle(.plain)
                // The row whose session the detail column shows (iPhone Duo spec §5).
                .openedRow(SessionRoute(id: row.id), in: .workbench, scrollID: WorkbenchRowAnchor.session(row.id))
                .contextMenu { SessionRowMenu(id: row.id, menu: menu, onClose: onClose) }
            }
        }
        .card(padding: PhoneStateRow.plateInsets)
    }
}

/// The switcher menu's items: the workbench list, then Project Setup… for the current workbench (the gear on the
/// Watchman segment went with the segment, #3058).
struct WorkbenchSwitcherItems: View {
    static let projectSetupItem = "Project Setup…"

    let workbenches: [Workbench]
    @Binding var selection: Int64
    let openSetup: () -> Void
    let hasWorkbench: Bool
    /// Drawn on a screen (tests only): each workbench a button, as a `Picker` outside a `Menu` is a menu button
    /// whose items a hosted test cannot reach.
    private var isInline = false

    init(workbenches: [Workbench], selection: Binding<Int64>, openSetup: @escaping () -> Void, hasWorkbench: Bool) {
        self.workbenches = workbenches
        _selection = selection
        self.openSetup = openSetup
        self.hasWorkbench = hasWorkbench
    }

    func inline() -> Self {
        var items = self
        items.isInline = true
        return items
    }

    var body: some View {
        if isInline {
            ForEach(workbenches) { workbench in
                Button(workbench.name) { selection = workbench.id }
            }
        } else {
            Picker("Workbench", selection: $selection) {
                ForEach(workbenches) { workbench in
                    Text(workbench.name).tag(workbench.id)
                }
            }
        }
        Divider()
        Button(Self.projectSetupItem, systemImage: "gearshape", action: openSetup)
            .disabled(!hasWorkbench)
    }
}

extension View {
    /// The list's close opens for `workbenchID` (none when nil): each close result its list sent is pushed on top of
    /// the Workbench path. `WorkbenchView` carries it, and so does the Workbench tab for the workbench its path opens:
    /// a view a pushed screen covers gets no updates, and a result arriving while a target covers the list still
    /// lands on top of it. Both ask the same queue on the main actor and the first marks the result handled, so it is
    /// pushed once.
    func closeQueue(workbenchID: Int64?, replica: WorkbenchReplicaModel) -> some View {
        modifier(CloseQueueModifier(workbenchID: workbenchID, replica: replica))
    }
}

private struct CloseQueueModifier: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    let workbenchID: Int64?
    let replica: WorkbenchReplicaModel

    /// One structure whether or not a workbench is open: a branch on the id would rebuild the whole tab, its detail
    /// stack included, each time Back empties the list column.
    func body(content: Content) -> some View {
        content
            .onChange(of: queued, initial: true) { openNextClose() }
            // The next queued close result waits for the session on top to go.
            .onChange(of: env.navigation.workbenchPath.last) { if sessionOnTop == nil { openNextClose() } }
    }

    private var queued: Int64? {
        workbenchID.flatMap { env.sessionStarts.sessionToOpen(pending: replica.snapshot.pending, workbenchID: $0) }
    }

    /// The session on top of the tab's path, however it was opened: a close result for another session waits for it.
    private var sessionOnTop: SessionRoute? {
        if case let .session(route)? = env.navigation.workbenchPath.last { return route }
        return nil
    }

    /// A close result is pushed on top of whatever the path shows (a target, an ask), never in its place.
    /// The list overlay closes with the push: the result would land behind it, unseen.
    private func openNextClose() {
        guard let workbenchID else { return }
        if let route = WorkbenchView.nextCloseOpen(
            env.sessionStarts, pending: replica.snapshot.pending, workbenchID: workbenchID,
            open: sessionOnTop, onScreen: env.navigation.sessionScreenOnTop
        ) {
            env.navigation.listOverlay.remove(.workbench)
            env.navigation.workbenchPath.append(.session(route))
        }
    }
}

/// The scroll ids of the Workbench's rows, so a list built again by a fold scrolls to the row the detail shows.
enum WorkbenchRowAnchor {
    static func session(_ id: Int64) -> String { "session-\(id)" }
    static func target(_ id: Int64) -> String { "target-\(id)" }
    static func ask(_ id: Int64) -> String { "ask-\(id)" }
    static let olderFold = "fold-older"
    static let closedFold = "fold-closed"
}

extension View {
    /// Closes the screens this view pushed itself (a local `navigationDestination` with an item or a flag) on an alert tap
    /// (`AppNavigation.ownPushDismissals`) while it is on the Workbench tab, so the alert's screen is the one on top.
    func dismissesOwnPushes(_ dismiss: @escaping () -> Void) -> some View {
        modifier(OwnPushDismissal(dismiss: dismiss))
    }
}

private struct OwnPushDismissal: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnTab) private var tab
    let dismiss: () -> Void

    func body(content: Content) -> some View {
        content.onChange(of: env.navigation.ownPushDismissals) { if tab == .workbench { dismiss() } }
    }
}

extension EnvironmentValues {
    /// Tests only: the Workbench tab's `WorkbenchView` draws its switcher's items on the screen (`inlineSwitcher`).
    @Entry var inlineWorkbenchSwitcher = false
}

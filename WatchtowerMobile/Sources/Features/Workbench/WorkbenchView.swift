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
struct WorkbenchView: View {
    enum Segment: String, CaseIterable, Identifiable {
        case sessions = "Sessions"
        case board = "Board"
        /// Only when the workbench has automations (ask #692).
        case automations = "Automations"

        var id: Self { self }
    }

    @Environment(AppEnvironment.self) private var env
    let replica: WorkbenchReplicaModel
    let writer: BoardWriter
    @State private var workbenchID: Int64
    @State private var segment: Segment
    @State private var showClosed = false
    @State private var showOlder = false
    @State private var addingTarget = false
    @State private var startingSession = false
    @State private var openSession: SessionRoute?
    @State private var openSetup = false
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

    /// `segment` and `feed` are for the screenshot tour and the tests; the app always opens Sessions over the replica.
    init(
        replica: WorkbenchReplicaModel,
        writer: BoardWriter,
        workbenchID: Int64,
        segment: Segment = .sessions,
        feed: WatchmanFeedSource? = nil,
        inlineSwitcher: Bool = false
    ) {
        self.replica = replica
        self.writer = writer
        _workbenchID = State(initialValue: workbenchID)
        _segment = State(initialValue: segment)
        givenFeed = feed
        self.inlineSwitcher = inlineSwitcher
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
            if inlineSwitcher { VStack(alignment: .leading) { switcherItems } }
        }
        .navigationBarTitleDisplayMode(.inline)
        // Another workbench, or the last automation removed, leaves no Automations segment.
        .onChange(of: segments) { if !segments.contains(segment) { segment = .sessions } }
        .onChange(of: env.navigation.sessionsAsked) { segment = .sessions }
        .toolbar {
            ToolbarItem(placement: .principal) { switcher }
            // Automations only runs what the Mac has: nothing to add there.
            if segment != .automations {
                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        if segment == .board {
                            addingTarget = true
                        } else {
                            startingSession = true
                        }
                    } label: {
                        Label(segment == .board ? "New target" : "New session", systemImage: "plus")
                    }
                    .disabled(replica.snapshot.workbench(workbenchID) == nil)
                }
            }
        }
        .sheet(isPresented: $addingTarget) {
            NewBoardTargetSheet(replica: replica, writer: writer, images: env.activeSession.stagedImages(workbenchID: workbenchID))
        }
        .sheet(isPresented: $startingSession) {
            StartSessionSheet(workbenchID: workbenchID, target: nil, fixed: false) { openSession = SessionRoute(id: $0) }
        }
        .navigationDestination(item: $openSession) { route in
            SessionScreen(replica: replica, sessionID: route.id, store: env.store, requester: env.chatRequests)
        }
        .navigationDestination(isPresented: $openSetup) {
            ProjectSetupScreen(replica: replica, workbenchID: workbenchID)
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
        .onChange(of: env.sessionStarts.sessionToOpen(pending: replica.snapshot.pending, workbenchID: workbenchID), initial: true) {
            openNextClose()
        }
        // The next queued close result waits for the screen on top to go.
        .onChange(of: openSession) { if openSession == nil { openNextClose() } }
    }

    private func openNextClose() {
        if let route = Self.nextCloseOpen(
            env.sessionStarts, pending: replica.snapshot.pending, workbenchID: workbenchID,
            open: openSession, onScreen: env.navigation.sessionScreenOnTop
        ) {
            openSession = route
        }
    }

    /// One step of the list's close opens: the session to push for the next close result `workbenchID`'s list sent,
    /// marking it handled. While the list's own push shows another session, the next result stays queued (pushing it
    /// would replace that screen and its card); the list asks again once that screen goes.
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
        WorkbenchSwitcherItems(
            workbenches: replica.snapshot.orderedWorkbenches, selection: $workbenchID, openSetup: $openSetup,
            hasWorkbench: replica.snapshot.workbench(workbenchID) != nil)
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
            case .board: BoardView(replica: replica, writer: writer, workbenchID: menu.id, now: now)
            case .automations: WorkbenchAutomationsView(replica: replica, writer: writer, workbenchID: menu.id, now: now)
            }
        }
    }

    /// Sessions (spec §5.5, mockup 2; #1788): the Watchman's merge cards, the
    /// asks, With Watchman (#3675), one card per section, the older fold, then the closed asks. A `ScrollView`,
    /// so each row is its own link.
    private func sessions(_ menu: WorkbenchMenuModel) -> some View {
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
                    }
                    .font(.footnote)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.small)
                    .padding(.top, Spacing.medium)
                }
                if let closed = menu.closedLabel {
                    DisclosureGroup(closed, isExpanded: $showClosed) {
                        ForEach(menu.closedAsks) { ask in
                            NavigationLink(value: AskRoute(id: ask.id)) {
                                VStack(alignment: .leading, spacing: Spacing.tight) {
                                    Text(ask.title).font(TypeScale.rowTitle).foregroundStyle(.primary)
                                    Text(AskText.status(ask)).font(TypeScale.meta).foregroundStyle(.secondary)
                                }
                                .frame(maxWidth: .infinity, minHeight: PhoneMetrics.minTouch, alignment: .leading)
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                        }
                    }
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
                NavigationLink(value: SessionRoute(id: row.id)) {
                    PhoneStateRow(icon: row.icon, title: row.title, metaItems: row.panelMetaItems, time: row.time)
                }
                .buttonStyle(.plain)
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
    @Binding var openSetup: Bool
    let hasWorkbench: Bool

    var body: some View {
        Picker("Workbench", selection: $selection) {
            ForEach(workbenches) { workbench in
                Text(workbench.name).tag(workbench.id)
            }
        }
        Divider()
        Button(Self.projectSetupItem, systemImage: "gearshape") { openSetup = true }
            .disabled(!hasWorkbench)
    }
}

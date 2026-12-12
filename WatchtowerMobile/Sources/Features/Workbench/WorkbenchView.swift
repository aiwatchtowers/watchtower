import SwiftUI

/// The Workbench tab, level 2: a title switcher over the workbenches, New
/// session (the start sheet with a target picker), the branch (the board counts
/// beside it on Board only, #1788) and the Sessions | Board segment. Sessions lists
/// the workbench's sessions split as Now splits them, with the closed asks folded at
/// the end. On Board, + opens New target; on Watchman, ⚙ opens Project setup.
/// A session row's long press offers Close Session… (phone session close,
/// mockup screen 6); "Session closed" shows here after a close, and a close
/// the tower kept opens its session to show the kept card.
struct WorkbenchView: View {
    enum Segment: String, CaseIterable, Identifiable {
        case sessions = "Sessions"
        case board = "Board"
        /// The Watchman's feed and chat on this project (orchestrator spec §5); always there.
        case watchman = "Watchman"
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
    /// The session whose Close Session… waits for the confirmation.
    @State private var closingSession: Int64?
    @State private var sendError: String?

    /// `segment` is for the screenshot tour; the app always opens Sessions.
    init(replica: WorkbenchReplicaModel, writer: BoardWriter, workbenchID: Int64, segment: Segment = .sessions) {
        self.replica = replica
        self.writer = writer
        _workbenchID = State(initialValue: workbenchID)
        _segment = State(initialValue: segment)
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
        .navigationBarTitleDisplayMode(.inline)
        // Another workbench, or the last automation removed, leaves no Automations segment.
        .onChange(of: segments) { if !segments.contains(segment) { segment = .sessions } }
        .toolbar {
            ToolbarItem(placement: .principal) { switcher }
            // Automations only runs what the Mac has: nothing to add there.
            if segment == .watchman {
                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        openSetup = true
                    } label: {
                        Label(ProjectSetupText.title, systemImage: "gearshape")
                    }
                    .disabled(replica.snapshot.workbench(workbenchID) == nil)
                }
            } else if segment != .automations {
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
        .closeConfirmation(
            closingSession.flatMap { actions($0, now: .now)?.closeConfirmation },
            isPresented: Binding(get: { closingSession != nil }, set: { if !$0 { closingSession = nil } })
        ) { [closingSession] in close(closingSession) }
        .alert("Couldn't send", isPresented: Binding(get: { sendError != nil }, set: { if !$0 { sendError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(sendError ?? "")
        }
        .overlay(alignment: .bottom) {
            if let toast = env.sessionStarts.closedToast {
                // The timeline only draws it again when the toast ends (no timer); an explicit schedule hands its
                // content the entry's date, not the clock, so the clock is read here.
                TimelineView(.explicit([toast.until])) { _ in
                    if toast.isShown(at: Date()) { CloseToastView(toast: toast) }
                }
            }
        }
        .onChange(of: env.sessionStarts.keptToOpen, initial: true) { _, id in
            guard let id else { return }
            openSession = SessionRoute(id: id)
            env.sessionStarts.openedKept()
        }
    }

    /// A session row's actions, as its workchat builds them; nil once the session is gone.
    private func actions(_ sessionID: Int64, now: Date) -> SessionActionsModel? {
        replica.snapshot.session(sessionID).map { session in
            SessionActionsModel(
                session: session, snapshot: replica.snapshot, inFlight: env.sessionStarts.inFlight, now: now,
                grant: replica.snapshot.grant(for: env.linkedDevice?.deviceID),
                typingRequested: env.deviceSettings.typingRequested, closeResult: env.sessionStarts.closeResults[sessionID]
            )
        }
    }

    /// The long press on a session row.
    private func listMenu(_ sessionID: Int64) -> [WorkchatMenuItem] {
        actions(sessionID, now: .now).map(WorkchatModel.listMenu) ?? []
    }

    /// The id comes from the render that showed the dialog: the dialog clears `closingSession` as it goes.
    private func close(_ sessionID: Int64?) {
        guard let id = sessionID else { return }
        Task {
            do {
                try await env.sessionStarts.close(sessionID: id, fromList: true)
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
    }

    /// Automations shows only when the workbench has some.
    private var segments: [Segment] {
        let automations = replica.snapshot.workbench(workbenchID)?.automations ?? []
        return automations.isEmpty ? [.sessions, .board, .watchman] : Segment.allCases
    }

    private func menu(at date: Date) -> WorkbenchMenuModel? {
        WorkbenchMenuModel(
            workbenchID: workbenchID, snapshot: replica.snapshot, now: date, asOf: env.macReachability(now: date).asOf,
            typing: replica.typing
        )
    }

    private var switcher: some View {
        Menu {
            Picker("Workbench", selection: $workbenchID) {
                ForEach(replica.snapshot.orderedWorkbenches) { workbench in
                    Text(workbench.name).tag(workbench.id)
                }
            }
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
            case .watchman:
                WatchmanSegmentView(
                    replica: replica, workbenchID: menu.id,
                    workbenchName: replica.snapshot.workbench(menu.id)?.name ?? "", now: now,
                    openSession: { openSession = SessionRoute(id: $0) }, openSetup: { openSetup = true })
                // One project's folds and dialogs never carry into another's.
                .id(menu.id)
            case .automations: WorkbenchAutomationsView(replica: replica, writer: writer, workbenchID: menu.id, now: now)
            }
        }
    }

    /// Sessions (spec §5.5, mockup 2; #1788): one card per section, the
    /// older fold, then the closed asks. A `ScrollView`, so each row is its own
    /// link.
    private func sessions(_ menu: WorkbenchMenuModel) -> some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: 0) {
                if !menu.unattachedAsks.isEmpty {
                    SectionHeader("Asks", count: menu.unattachedAsks.count, tone: .waitingForYou)
                    WaitingStack(asks: menu.unattachedAsks)
                }
                if let empty = menu.sessionsEmptyText {
                    Text(empty).foregroundStyle(.secondary).padding(.top, Spacing.large)
                }
                ForEach(menu.sections) { section in
                    SectionHeader(section.title, count: section.rows.count, tone: section.tone)
                    SessionCard(rows: section.rows, menu: listMenu) { closingSession = $0 }
                }
                if let older = menu.olderLabel {
                    DisclosureGroup(older, isExpanded: $showOlder) {
                        SessionCard(rows: menu.older, menu: listMenu) { closingSession = $0 }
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
                .contextMenu {
                    ForEach(menu(row.id), id: \.self) { item in
                        Button(item.title, systemImage: item.systemImage, role: item.isDestructive ? .destructive : nil) {
                            if item == .close { onClose(row.id) }
                        }
                    }
                }
            }
        }
        .card(padding: PhoneStateRow.plateInsets)
    }
}

/// "Session closed" and the cleanup's summary over the workbench (mockup screen 4).
struct CloseToastView: View {
    let toast: CloseToast

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(toast.title).font(.subheadline.weight(.semibold))
            if !toast.summary.isEmpty {
                Text(toast.summary).font(TypeScale.meta).foregroundStyle(.secondary)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.vertical, Spacing.medium)
        .padding(.horizontal, Spacing.large)
        .background(.regularMaterial, in: Capsule())
        .padding(.horizontal, Spacing.large)
        .padding(.bottom, Spacing.wide * 3)
        .accessibilityElement(children: .combine)
    }
}

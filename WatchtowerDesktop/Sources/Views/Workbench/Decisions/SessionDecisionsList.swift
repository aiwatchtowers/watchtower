import GRDB
import SwiftUI
import WatchtowerCore

/// Owns one decisions list's model for as long as its place is on screen
/// and hands it to `content`: the Session tab needs it twice (the line and
/// the section). A new `scope` (another session or target in the same
/// place) moves the model. `hiddenSessions` is the sessions in a delete's
/// Undo window or write (`WorkbenchesViewModel.deletingSessionIDs`) and
/// `deletedSessions` those whose delete write succeeded (`committedDeletes`),
/// read by the caller's body: a delete, its Undo or its write moves the model
/// at once. Wrap a view
/// that is never empty — a list hidden for having no rows draws nothing,
/// and an empty view gets no `onAppear` to start the model.
struct SessionDecisionsHost<Content: View>: View {
    @StateObject private var vm: SessionDecisionsViewModel
    private let scope: SessionDecisionScope
    private let hiddenSessions: Set<Int64>
    private let deletedSessions: Set<Int64>
    private let content: (SessionDecisionsViewModel) -> Content

    init(
        dbPool: DatabasePool,
        scope: SessionDecisionScope,
        hiddenSessions: Set<Int64>,
        deletedSessions: Set<Int64>,
        @ViewBuilder content: @escaping (SessionDecisionsViewModel) -> Content
    ) {
        _vm = StateObject(wrappedValue: SessionDecisionsViewModel(dbPool: dbPool, scope: scope))
        self.scope = scope
        self.hiddenSessions = hiddenSessions
        self.deletedSessions = deletedSessions
        self.content = content
    }

    var body: some View {
        content(vm)
            .onAppear {
                vm.hide(deleting: hiddenSessions, deleted: deletedSessions)
                vm.show(scope)
                vm.start()
            }
            .onDisappear { vm.stop() }
            .onChange(of: scope) { _, new in vm.show(new) }
            .onChange(of: [hiddenSessions, deletedSessions]) { _, _ in
                vm.hide(deleting: hiddenSessions, deleted: deletedSessions)
            }
    }
}

/// A decisions list from its model: header (with the session picker on the
/// workbench page), the who-decided chips with counts, then the rows.
struct SessionDecisionsList: View {
    /// The Session tab's line scrolls here.
    static let anchorID = "session-decisions"

    @ObservedObject var vm: SessionDecisionsViewModel
    let actions: SessionDecisionActions
    /// No decisions at all: nothing (the Session tab, a target panel)
    /// rather than the empty card (the workbench page).
    var hidesWhenEmpty = false

    var body: some View {
        if vm.loadError != nil || vm.total > 0 || (vm.loaded && !hidesWhenEmpty) {
            SessionDecisionsListContent(
                scope: vm.scope,
                rows: vm.rows,
                counts: vm.counts,
                loadError: vm.loadError,
                filter: $vm.filter,
                sessions: vm.sessions,
                sessionFilter: $vm.sessionFilter,
                actions: actions,
                hasRead: vm.loaded
            )
            .id(Self.anchorID)
        } else if !vm.loaded, !hidesWhenEmpty {
            ProgressView().controlSize(.small)
        }
    }
}

/// The list itself, from plain values (the shots render it on fixtures).
struct SessionDecisionsListContent: View {
    let scope: SessionDecisionScope
    let rows: [SessionDecision]
    let counts: [SessionDecision.DecidedBy: Int]
    var loadError: String?
    @Binding var filter: SessionDecision.DecidedBy?
    var sessions: [SessionDecisionSessionOption] = []
    @Binding var sessionFilter: Int64?
    let actions: SessionDecisionActions
    /// No read has succeeded yet: a failed first read shows only its error,
    /// never "No decisions yet".
    var hasRead = true
    var now = Date()

    private var total: Int { counts.values.reduce(0, +) }
    private var isWorkbench: Bool { if case .workbench = scope { true } else { false } }
    private var isTarget: Bool { if case .target = scope { true } else { false } }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            HStack(spacing: Spacing.regular) {
                SectionHeader(title: SessionDecisionCopy.title, systemImage: SessionDecisionCopy.icon,
                              count: total)
                Spacer(minLength: Spacing.compact)
                if isWorkbench, !sessions.isEmpty { sessionPicker }
            }
            if let loadError {
                Label(loadError, systemImage: "exclamationmark.triangle")
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
            }
            if !hasRead {
                EmptyView()
            } else if total == 0, sessionFilter == nil {
                emptyState
            } else {
                filterChips
                if rows.isEmpty {
                    Text(SessionDecisionCopy.noneOfKind).font(.caption).foregroundStyle(.secondary)
                } else {
                    VStack(alignment: .leading, spacing: Spacing.small) {
                        ForEach(rows) { row in
                            SessionDecisionRow(decision: row, showSession: isWorkbench, showTarget: !isTarget,
                                               actions: actions, now: now)
                        }
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var filterChips: some View {
        KitSegmentedPicker(
            title: "Who decided",
            selection: $filter,
            segments: [
                KitSegment(value: nil, title: "\(SessionDecisionCopy.allFilter) \(total)"),
                KitSegment(value: .owner, title: "\(SessionDecisionCopy.withYouFilter) \(counts[.owner] ?? 0)"),
                KitSegment(value: .watchman, title: "\(SessionDecisionCopy.watchmanFilter) \(counts[.watchman] ?? 0)"),
                KitSegment(value: .agent, title: "\(SessionDecisionCopy.agentFilter) \(counts[.agent] ?? 0)")
            ]
        )
        .fixedSize()
    }

    private var sessionPicker: some View {
        let picked = sessions.first { $0.id == sessionFilter }
        return Menu {
            Toggle(SessionDecisionCopy.allSessions, isOn: Binding(
                get: { sessionFilter == nil }, set: { if $0 { sessionFilter = nil } }
            ))
            ForEach(sessions) { session in
                Toggle(session.title, isOn: Binding(
                    get: { sessionFilter == session.id }, set: { if $0 { sessionFilter = session.id } }
                ))
            }
        } label: {
            MenuLabel(text: picked?.title ?? SessionDecisionCopy.allSessions, systemImage: "terminal",
                      color: Tone.status("gray"))
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .help("Show one session's decisions")
    }

    private var emptyState: some View {
        VStack(spacing: Spacing.regular) {
            Image(systemName: SessionDecisionCopy.icon)
                .font(.system(size: IconSize.tile))
                .foregroundStyle(.tertiary)
            Text(SessionDecisionCopy.emptyTitle).font(.headline)
            Text(SessionDecisionCopy.emptyDetail)
                .font(.caption)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: PaneWidth.narrowPage)
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, Spacing.hero)
        .card()
    }
}

/// The Session tab's "Decisions: 3 — agent 2" line above On you; it takes
/// the report down to the session's list. Nothing when there is none.
struct SessionDecisionsLine: View {
    let total: Int
    let agent: Int
    let open: () -> Void

    var body: some View {
        if total > 0 {
            Button(action: open) {
                HStack(spacing: Spacing.compact) {
                    Image(systemName: SessionDecisionCopy.icon).foregroundStyle(.secondary)
                    Text(SessionDecisionCopy.line(total: total, agent: agent))
                        .fontWeight(.medium)
                        .monospacedDigit()
                    Spacer(minLength: Spacing.compact)
                    Image(systemName: "chevron.right").font(.caption).foregroundStyle(.tertiary)
                }
                .padding(Spacing.medium)
                .contentShape(Rectangle())
                .card()
            }
            .buttonStyle(.plain)
            .help("Show this session's decisions")
        }
    }
}

/// The workbench page's Decisions screen (board #2640): every decision of
/// the workbench, narrowed by session and by who decided. A page screen
/// over the workspace like Agent Settings, closed by its title-row crumb
/// or Esc.
struct SessionDecisionsScreen: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    @FocusState private var focused: Bool

    var body: some View {
        SessionDecisionsHost(dbPool: vm.dbPool, scope: .workbench(project.id),
                             hiddenSessions: vm.deletingSessionIDs,
                             deletedSessions: vm.committedDeletes) { decisions in
            // Discuss shows its chat in the page's place (board #2640).
            SessionDecisionDiscussLayer(decisions: decisions, center: vm.decisionDiscuss, actions: actions) {
                ScrollView {
                    SessionDecisionsList(vm: decisions,
                                         actions: actions.discussing(in: decisions, center: vm.decisionDiscuss))
                        .frame(maxWidth: ReadableColumn.maxLineWidth, alignment: .leading)
                        .padding(.horizontal, Spacing.page)
                        .padding(.vertical, Spacing.large)
                        .frame(maxWidth: .infinity)
                }
            }
            .background(Surface.detail)
            .focusable()
            .focusEffectDisabled()
            .focused($focused)
            .onAppear { focused = true }
            // Back from a chat gives the page the keys again, so Esc closes it.
            .onChange(of: decisions.discussing == nil) { _, isList in
                if isList { focused = true }
            }
            // Esc leaves an open chat first, then the screen.
            .onExitCommand {
                if decisions.discussing != nil {
                    decisions.discussing = nil
                } else {
                    vm.closePageScreen(projectID: project.id)
                }
            }
        }
    }

    private var actions: SessionDecisionActions {
        let projectID = project.id
        return SessionDecisionActions(
            openAsk: { [vm] id in
                vm.closePageScreen(projectID: projectID)
                Task { await vm.showAsk(id, projectID: projectID) }
            },
            openTarget: { [vm] id in
                vm.closePageScreen(projectID: projectID)
                vm.showTargetOnBoard(id, projectID: projectID)
            }
        )
    }
}

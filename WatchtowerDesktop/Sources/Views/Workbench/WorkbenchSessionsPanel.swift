import SwiftUI
import WatchtowerCore

/// The left panel's level 2 (spec 2026-09-30-project-workspace-sessions §3):
/// one header row (the workbench switcher, New session), the owner asks
/// waiting (`OwnerAskStackSection`, spec 2026-10-03 Part 8), a SESSIONS label
/// in the app sidebar's style, then the project's sessions. The session on
/// screen is a tab of the workspace: filled with its backdrop, it runs on
/// into the page beside it (`panelTab(isSelected:)`, `panelSurface()`).
/// Board and Files are picked in a pane's own header (`WorkspacePaneView`).
struct WorkbenchSessionsPanel: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    let actions: SessionRowActions
    let switcherActions: WorkbenchSwitcherActions
    /// The Go to… palette is up: the swipe back is off, as ⌘[ is.
    var paletteOpen = false
    /// View-local: it is only this list's scroll. The view keeps its identity
    /// when another workbench is opened, so `project.id` resets it.
    @State private var scroll = PanelSelectionScrollPolicy<Int64>()
    /// The panel holds the keyboard (`SessionsPanelKeyView`, board #480).
    @State private var hasKeyboard = false
    /// The row under the mouse: its ✕ shows.
    @State private var hoveredRow: Int64?
    /// The goal whose fold the owner just opened: the list shows its rows.
    @State private var openedGoal: Int64?

    var body: some View {
        let sections = vm.panelSections(projectID: project.id)
        let scrollIDs = sections.panelScrollIDs
        VStack(alignment: .leading, spacing: 0) {
            header
            OwnerAskStackSection(vm: vm, project: project)
            SessionStartNotice(vm: vm, projectID: project.id)
            HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
                SessionsPanelSectionLabel(vm: vm, projectID: project.id)
                // The workbench's Decisions screen (board #2640), beside its sessions.
                SessionsPanelDecisionsButton(vm: vm, projectID: project.id)
            }
                .padding(.horizontal, 12)
                .padding(.top, 4)
                .padding(.bottom, 2)
                .contentShape(Rectangle())
                .onTapGesture { vm.requestPanelKeyboard() }
            // No List selection: its highlight would draw over the tab. The
            // tab follows `vm.panelSelection` (the session on screen) and a
            // row opens on its own click (`SessionRowActions.open`), which
            // also reaches the row already highlighted but not running
            // (VoiceOver has the row's action).
            // The list follows the session on screen, never the asks stack
            // above it (board #561): a new session is selected before its row
            // loads, so the policy keeps it pending until the row appears. A
            // row under the finished group's header brings the header in too.
            ScrollViewReader { proxy in
                List {
                    sessionList(sections)
                }
                .clearPlainList()
                // ↑ ↓ Return Esc ⌘⌫ ⌘Z once a click on the list's empty
                // space, the label, the group header, a ✕ or Undo gave the
                // panel the keyboard; a row click still sends it into the
                // terminal (ask #195).
                .sessionsPanelKeys(vm: vm, projectID: project.id, actions: actions, hasKeyboard: $hasKeyboard)
                .onChange(of: vm.panelCursor) { _, id in
                    guard hasKeyboard else { return }
                    proxy.followSelection(along: sections.panelScrollPath(to: id))
                }
                .onChange(of: selectedSessionID, initial: true) { _, id in
                    let target = scroll.panelScrollTarget(selecting: id, rows: scrollIDs)
                    proxy.followSelection(along: sections.panelScrollPath(to: target))
                }
                .onChange(of: scrollIDs) { _, ids in
                    proxy.followSelection(along: sections.panelScrollPath(to: scroll.panelScrollTarget(rows: ids)))
                }
                // The selected row moved between the group and the main list
                // with no new selection (a pinned row resumed): follow it.
                .onChange(of: sections.panelScrollPath(to: selectedSessionID)) { old, new in
                    guard PanelSelectionScrollPolicy<Int64>.movedSelection(from: old, to: new) != nil else { return }
                    proxy.followSelection(along: new)
                }
                // An opened group shows from its header down, as far as it fits.
                .onChange(of: sections.expanded) { _, expanded in
                    guard expanded, let last = sections.finished.last else { return }
                    proxy.followSelection(along: [last.id, SessionPanelSections.groupHeaderScrollID])
                }
                // So does a goal's fold, from its umbrella down.
                .onChange(of: openedGoal) { _, goal in
                    guard let goal else { return }
                    openedGoal = nil
                    guard let fold = sections.folds.values.first(where: { $0.goalTarget == goal }),
                          let last = fold.shown.last else { return }
                    proxy.followSelection(along: [last.id, fold.umbrella])
                }
                // Same view, another workbench: start the policy afresh.
                .onChange(of: project.id) {
                    scroll = PanelSelectionScrollPolicy()
                    let target = scroll.panelScrollTarget(selecting: selectedSessionID, rows: scrollIDs)
                    proxy.followSelection(along: sections.panelScrollPath(to: target))
                }
            }
            // The delete's Undo in its own bar under the list: it covers no
            // row and no FILES tree, and a click on it is not a click on
            // the list's empty space (only Undo hands the panel the keyboard).
            if let watchman = vm.watchman { WatchmanTakeBackBar(center: watchman) }
            SessionDeleteToast(vm: vm)
            WorkbenchFilesSection(vm: vm, project: project, root: vm.activeCodeRoot(project: project)) {
                switcherActions.putOnBench(project.id)
            }
        }
        // A swipe right over the panel goes back to the list (board #743).
        .background(WorkbenchBackSwipeCatcher(isEnabled: !paletteOpen, onBack: switcherActions.showAll))
        .task(id: project.id) { await vm.sessionRowsAppeared(projectID: project.id) }
        .alert(
            SessionTargetMenu.title,
            isPresented: Binding(
                get: { vm.sessionTargetError != nil },
                set: { if !$0 { vm.sessionTargetError = nil } }
            )
        ) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(vm.sessionTargetError ?? "")
        }
    }

    /// The main list (drag to reorder) with Watchman's goals folded in it,
    /// then the "▸ N finished" header and the open group's rows or the
    /// on-screen row pinned under a folded header (board #480). Rows drag
    /// within the main list, and a goal's within its fold.
    @ViewBuilder
    private func sessionList(_ sections: SessionPanelSections) -> some View {
        let stack = vm.asks.stack(projectID: project.id)
        let closed = vm.asks.closedCounts[project.id] ?? [:]
        let mainSessions = sections.main.map(\.session)
        ForEach(sections.mainLines) { line in
            switch line {
            case let .session(row):
                sessionRow(row, stack: stack, closed: closed).sessionRowDrag(
                    session: row.session, listID: project.id, displayed: mainSessions
                ) {
                    vm.moveSessions(mainSessions, projectID: project.id, from: $0, to: $1)
                }
            case let .fold(fold):
                SessionsPanelGoalFold(fold: fold) { toggle(fold) }
            case let .folded(row, fold):
                let shown = fold.shown.map(\.session)
                sessionRow(row, stack: stack, closed: closed).sessionRowDrag(
                    session: row.session, listID: project.id, displayed: shown
                ) {
                    vm.moveSessions(shown, projectID: project.id, from: $0, to: $1)
                }
            }
        }
        let marked = vm.notFullyCleanedRows[project.id] ?? []
        let groupCount = sections.finishedCount + marked.count
        if groupCount > 0 {
            PanelFoldHeader(
                count: groupCount, label: "finished", itemName: "session",
                expanded: sections.expanded
            ) {
                vm.setFinishedGroupExpanded(!sections.expanded, projectID: project.id)
                vm.requestPanelKeyboard()
            }
            .id(SessionPanelSections.groupHeaderScrollID)
            // Not fully cleaned rows (board #1716) wait for the owner: shown
            // folded or not, first in the group, never numbered.
            ForEach(marked) { session in
                NotFullyCleanedSessionRow(vm: vm, projectID: project.id, session: session, hoveredRow: $hoveredRow)
            }
            ForEach(sections.finished + (sections.pinned.map { [$0] } ?? [])) { row in
                sessionRow(row, stack: stack, closed: closed)
            }
        }
    }

    private func sessionRow(
        _ row: SessionSwitcherPresentation.Row, stack: OwnerAskStack, closed: [Int64?: Int]
    ) -> SessionsPanelSessionRow {
        SessionsPanelSessionRow(
            vm: vm, projectID: project.id, row: row, actions: actions,
            openAsks: stack.count(session: row.id), closedAsks: closed[row.id] ?? 0,
            hoveredRow: $hoveredRow, panelHasKeyboard: hasKeyboard
        )
    }

    private func toggle(_ fold: GoalFold) {
        vm.setGoalFoldExpanded(!fold.expanded, goalTarget: fold.goalTarget, projectID: project.id)
        if !fold.expanded { openedGoal = fold.goalTarget }
        vm.requestPanelKeyboard()
    }

    /// The session on screen, if the panel lists it (`.session` only).
    private var selectedSessionID: Int64? {
        if case let .session(id)? = vm.panelSelection { id } else { nil }
    }

    /// The chat history's header shape ("Chats" + New Chat), the title being
    /// the workbench switcher (board #250): it fills the width. `‹` before
    /// it, ⌘[, a swipe and the popover's "All Workbenches" go back to
    /// level 1 (board #743).
    private var header: some View {
        HStack(spacing: 6) {
            WorkbenchBackButton(action: switcherActions.showAll)
            WorkbenchSwitcher(vm: vm, project: project, actions: switcherActions)
            // A click starts the default agent; the menu offers each agent.
            Menu {
                NewSessionMenuItems(vm: vm, projectID: project.id) { agent, worktree, folder in
                    Task { await vm.newSessionOnPage(agent: agent, worktree: worktree, folder: folder) }
                } startShell: { folder in
                    Task { await vm.newShell(projectID: project.id, folder: folder) }
                }
            } label: {
                Image(systemName: "plus")
            } primaryAction: {
                Task { await vm.newSessionOnPage() }
            }
            .menuStyle(.borderlessButton)
            .menuIndicator(.hidden)
            .fixedSize()
            .help("New \(vm.defaultAgent.displayName) session — hold for the other agents")
            .accessibilityLabel("New session")
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
    }
}

/// What a session row's click, Rename…, Delete… and Clean Up… do; the page
/// owns the sheets and the confirmation (`sessionActionDialogs`).
struct SessionRowActions {
    let open: (TerminalSession) -> Void
    let rename: (TerminalSession) -> Void
    let delete: (TerminalSession) -> Void
    /// A workbench session's Clean Up… (board #535); nil = no menu item.
    var cleanUp: ((TerminalSession) -> Void)?
    /// A workbench session's Review Branch (board #328, #712); nil = no menu item.
    var reviewChanges: ((TerminalSession) -> Void)?
    /// A workbench agent session's Open in Terminal (false) / Open in
    /// Workchat (true), #711; nil = no menu items.
    var openIn: ((TerminalSession, Bool) -> Void)?
    /// The session shows its goal's Watchman view: it opens there only, so it
    /// gets no Open in items. The goal's other sessions get them.
    var isWithWatchman: (TerminalSession) -> Bool = { _ in false }
    /// A workbench agent session's Session Target ▸ (board #1352): the
    /// chosen target, nil = None; nil closure = no submenu.
    var setTarget: ((TerminalSession, Int64?) -> Void)?
    /// The board tree the submenu is built from, per workbench.
    var targetRoots: (Int64) -> [WorkbenchBoardNode] = { _ in [] }
}

/// **Decisions** by the SESSIONS label: the workbench's decisions journal
/// as a page screen over the workspace (board #2640); lit while it is open,
/// a second click closes it.
private struct SessionsPanelDecisionsButton: View {
    @Bindable var vm: WorkbenchesViewModel
    let projectID: Int64

    var body: some View {
        let isOpen = vm.pageScreen(projectID: projectID) == .decisions
        Button {
            if isOpen {
                vm.closePageScreen(projectID: projectID)
            } else {
                vm.openDecisionsScreen(projectID: projectID)
            }
        } label: {
            Label(SessionDecisionCopy.title, systemImage: SessionDecisionCopy.icon)
                .font(.caption)
                .foregroundStyle(isOpen ? Color.accentColor : .secondary)
        }
        .buttonStyle(.kitQuiet)
        .fixedSize()
        .help(isOpen ? "Close the decisions and show the workspace"
                     : "The decisions this workbench's sessions made, and who made them")
    }
}

/// The last start's one line (board #229): why a session started in the
/// folder, or what its worktree did not carry over. Stays until dismissed.
private struct SessionStartNotice: View {
    @Bindable var vm: WorkbenchesViewModel
    let projectID: Int64

    var body: some View {
        if let notice = vm.startNotice[projectID] {
            HStack(alignment: .top, spacing: 6) {
                Text(notice)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 4)
                Button {
                    vm.startNotice[projectID] = nil
                } label: {
                    Image(systemName: "xmark")
                }
                .buttonStyle(.borderless)
                .controlSize(.small)
                .accessibilityLabel("Dismiss")
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 4)
            .accessibilityElement(children: .contain)
        }
    }
}

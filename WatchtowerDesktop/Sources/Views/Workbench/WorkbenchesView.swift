import AppKit
import SwiftUI
import WatchtowerCore

/// A level-1 row of the Workbench panel: a project, or a standalone terminal.
enum WorkbenchesPanelItem: Hashable {
    case project(Int64)
    case terminal(Int64)
}

/// A folder the owner picked, held while the TCC warning is on screen.
private enum PendingFolder {
    case project(URL)
    case terminal(TerminalSession.Kind, URL)
    /// Put on the Bench… into workbench `Int64` (#2003).
    case bench(Int64, URL)
}

/// Workbench tab: the collapsible, resizable two-level panel on the left
/// (projects and standalone terminals, or one project's sessions) and the
/// selected project's page — or standalone terminal — on the right
/// (spec 2026-09-30-project-workspace-sessions §3).
struct WorkbenchesView: View {
    @Bindable var vm: WorkbenchesViewModel
    @Environment(AppState.self) private var appState
    // The `projects.` keys predate the Workbench rename; persisted, so kept
    // (spec 2026-10-02 A1). The panel's visibility is the VM's (`panelVisible`).
    @AppStorage("projects.panelWidth") private var panelWidth = PanelResizeHandle.defaultWidth
    @State private var dragPanelWidth: Double?
    @State private var pendingFolder: PendingFolder?
    @State private var sensitiveLocation: String?
    @State private var renamingSession: TerminalSession?
    @State private var deletingSession: TerminalSession?
    /// The ⌘K palette (board #252). View state: it closes with the tab.
    @State private var goToOpen = false

    /// Nothing selected: the explanation while there is no workbench, the
    /// tab's hint while one waits to be picked, and nothing about workbenches
    /// before the list was read.
    @ViewBuilder
    static func emptyState(
        vm: WorkbenchesViewModel, modules: ModuleStateStore?, chooseFolder: @escaping () -> Void
    ) -> some View {
        if vm.explainsFirstWorkbench {
            FirstWorkbenchView(vm: vm, modules: modules, chooseFolder: chooseFolder)
        } else if vm.listWasRead {
            VStack(spacing: 8) {
                Image(systemName: "folder.badge.gearshape").font(.largeTitle).foregroundStyle(.secondary)
                Text("Pick a folder to start a workbench. \(vm.defaultAgent.displayName) sets it up from there.")
                    .foregroundStyle(.secondary)
            }
        } else if let error = vm.errorMessage {
            VStack(spacing: Spacing.medium) {
                Text(error).foregroundStyle(.red).multilineTextAlignment(.center)
                Button("Try Again") { Task { await vm.reload() } }.buttonStyle(.kitSecondary)
            }
            .padding()
        } else {
            Color.clear
        }
    }

    var body: some View {
        HStack(spacing: 0) {
            if vm.panelVisible {
                panel
                    .frame(width: dragPanelWidth ?? PanelResizeHandle.clamp(panelWidth))
                    .panelSurface()
                PanelResizeHandle(width: $panelWidth, liveWidth: $dragPanelWidth)
            }
            VStack(spacing: 0) {
                // A workbench page draws its own title row: the workbench's
                // controls are its (spec 2026-10-20 call 14).
                if let project = vm.selectedWorkbench, vm.selectedStandalone == nil {
                    WorkbenchPageView(
                        vm: vm, project: project, switcherActions: switcherActions, paletteOpen: goToOpen
                    ) { goToOpen = true }
                } else {
                    WorkbenchTitleRow(vm: vm, switcherActions: switcherActions, paletteOpen: goToOpen) { goToOpen = true }
                    Divider()
                    Group {
                        if let standalone = vm.selectedStandalone {
                            StandaloneTerminalView(session: standalone, actions: sessionActions)
                                .id(standalone.id)
                        } else {
                            emptyState
                        }
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                }
            }
            .frame(minWidth: 480, maxWidth: .infinity, maxHeight: .infinity)
            // With the panel hidden, the delete's Undo shows over the page.
            .overlay(alignment: .bottomLeading) {
                if !vm.panelVisible {
                    VStack(spacing: 0) {
                        if let watchman = vm.watchman { WatchmanTakeBackBar(center: watchman) }
                        SessionDeleteToast(vm: vm)
                    }
                    .frame(maxWidth: 320)
                }
            }
        }
        .animation(.easeInOut(duration: 0.2), value: vm.pendingDeleteToast)
        .animation(.easeInOut(duration: 0.2), value: vm.cleanupNotice)
        .animation(.easeInOut(duration: 0.2), value: vm.watchman?.takeBackToast)
        // ⌥⌘S, the title row's toggle, "All Workbenches" and the switchers' "Show
        // Sessions Panel" all slide the panel the same way.
        .animation(.easeInOut(duration: 0.2), value: vm.panelVisible)
        // The workspace — title row, the terminal (transparent
        // under dark), Board and Files — on the detail backdrop, as AI
        // Chat's conversation is; the panel paints its own lighter surface.
        .detailBackground()
        // Go to…'s field centres inside some pane; its keyboard is not that pane's.
        .environment(\.workchatFocusProbeSuppressed, goToOpen)
        .overlay {
            if goToOpen {
                GoToPaletteOverlay(vm: vm) { goToOpen = false }
            }
        }
        .sessionActionDialogs(vm: vm, renaming: $renamingSession, deleting: $deletingSession)
        // The Workbench menu (issue #288): on while this tab is in the key window.
        .focusedSceneValue(\.workbenchMenu, WorkbenchMenuContext(vm: vm, paletteOpen: goToOpen) { goToOpen = true })
        .onAppear {
            consumeRoute()
            Task { await vm.tabAppeared() }
        }
        .onDisappear { vm.tabDisappeared() }
        .onChange(of: appState.pendingWorkbenchRoute) { _, _ in consumeRoute() }
        .sensitiveLocationAlert($sensitiveLocation, onConfirm: startPending) { pendingFolder = nil }
        .benchMergeDialogs(vm: vm)
    }

    @ViewBuilder
    private var panel: some View {
        if let project = vm.drilledWorkbench {
            WorkbenchSessionsPanel(
                vm: vm, project: project, actions: sessionActions,
                switcherActions: switcherActions, paletteOpen: goToOpen
            )
        } else {
            workbenchList
        }
    }

    private var switcherActions: WorkbenchSwitcherActions {
        WorkbenchSwitcherActions(openFolder: { addWorkbench(from: .openFolder) }, showAll: vm.showAllWorkbenches, putOnBench: putOnBench)
    }

    private var sessionActions: SessionRowActions {
        SessionRowActions(
            open: { session in
                // The click's keyboard mark: what the owner does after it wins.
                let click = TerminalContainerView.keyboardEventCount
                Task {
                    if session.projectID == nil {
                        await vm.openStandaloneRow(session, since: click)
                    } else {
                        await vm.openSessionRow(id: session.id, since: click)
                    }
                }
            },
            rename: { renamingSession = $0 },
            delete: { deletingSession = $0 },
            cleanUp: { session in
                guard let projectID = session.projectID else { return }
                vm.openCleanupScreen(projectID: projectID, sessionID: session.id)
            },
            reviewChanges: { session in
                guard let projectID = session.projectID else { return }
                vm.showChanges(sessionID: session.id, projectID: projectID)
            },
            openIn: { session, workchat in
                guard let projectID = session.projectID else { return }
                Task {
                    if workchat {
                        await vm.showWorkchat(sessionID: session.id, projectID: projectID)
                    } else {
                        await vm.showTerminal(sessionID: session.id, projectID: projectID)
                    }
                }
            },
            isWithWatchman: { vm.watchman?.heldSessions?.contains($0.id) == true },
            setTarget: { session, targetID in
                Task { await vm.setSessionTarget(session, targetID: targetID) }
            },
            targetRoots: { vm.sessionTargetRoots[$0] ?? [] }
        )
    }

    private var workbenchList: some View {
        VStack(spacing: 0) {
            workbenchListHeader
            List(selection: listSelection) {
                Section {
                    ForEach(vm.summaries) { summary in
                        row(summary)
                            .tag(WorkbenchesPanelItem.project(summary.id))
                            .listRowSeparator(.hidden)
                            // A click on the already-selected project (after
                            // Back) changes no selection: drill in anyway.
                            .simultaneousGesture(TapGesture().onEnded { vm.drill(into: summary.id) })
                    }
                }
                TerminalsSection(vm: vm, actions: sessionActions, chooseFolder: chooseTerminalFolder)
            }
            .clearPlainList()
            // The Undo of a session delete (board #480) in its own bar, as
            // under the sessions list at level 2.
            if let watchman = vm.watchman { WatchmanTakeBackBar(center: watchman) }
            SessionDeleteToast(vm: vm)
            WorkbenchDeleteNotice(vm: vm)
            if let error = vm.errorMessage, !pageShowsError {
                Text(error).font(.caption).foregroundStyle(.red).padding(8)
            }
        }
    }

    /// The chat history's header shape ("Chats" + New Chat).
    private var workbenchListHeader: some View {
        HStack(spacing: 6) {
            Text("Workbenches").font(.headline)
            Spacer(minLength: 4)
            if vm.isCreating { ProgressView().controlSize(.small) }
            Button { addWorkbench(from: .openFolder) } label: {
                Image(systemName: "folder.badge.plus")
            }
            .buttonStyle(.borderless)
            // The explanation, already on screen, has the button.
            .disabled(vm.isCreating || pageShowsError)
            .help("Open Folder…")
            .accessibilityLabel("Open Folder…")
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
    }

    private var listSelection: Binding<WorkbenchesPanelItem?> {
        Binding(
            get: {
                if let id = vm.selectedStandaloneID { return .terminal(id) }
                return vm.selectedWorkbenchID.map(WorkbenchesPanelItem.project)
            },
            set: { item in
                // A terminal row opens on its own click (`SessionRowActions.open`);
                // arrow keys only move the highlight (VoiceOver has the row's action).
                if case let .project(id)? = item { vm.drill(into: id) }
            }
        )
    }

    private func row(_ summary: WorkbenchSummary) -> some View {
        let badge = vm.badgeCount(for: summary)
        return HStack {
            VStack(alignment: .leading, spacing: 2) {
                Text(summary.project.name).font(.body)
                Text(summary.project.folderPath)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                Text("\(summary.openTargets) open · \(summary.inProgressTargets) in progress")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            }
            Spacer()
            if badge > 0 {
                CountBadge(text: "\(badge)")
            }
        }
        .padding(.vertical, 2)
        .contentShape(Rectangle())
    }

    private var emptyState: some View {
        Self.emptyState(vm: vm, modules: appState.modules) { addWorkbench(from: .chooseFolderButton) }
    }

    /// The one way from a button to the panel of a new workbench.
    private func addWorkbench(from entry: WorkbenchesViewModel.WorkbenchEntry) {
        if vm.addWorkbench(from: entry) == .openPanel { chooseFolder() }
    }

    /// The page says why itself, so the list does not repeat it.
    private var pageShowsError: Bool { vm.summaries.isEmpty && vm.selectedStandalone == nil }

    /// Open Folder… (board #778), the one way to a workbench: any folder —
    /// the panel's New Folder makes a new one — becomes the workbench, or
    /// opens the one already bound to it. `WorkbenchesViewModel.openFolder`
    /// decides on a fresh list; only a new workbench in a TCC-sensitive
    /// location asks first (a bound folder opens without the warning, owner
    /// decision #778).
    private func chooseFolder() {
        guard let url = runFolderPanel(title: "Open Folder", prompt: "Open", canCreate: true) else { return }
        Task {
            if case let .confirmLocation(location) = await vm.openFolder(url) {
                pendingFolder = .project(url)
                sensitiveLocation = location
            }
        }
    }

    /// Put on the Bench… (#2003, spec §6.1): the folder panel, Open
    /// Folder…'s TCC warning unchanged, then `workbench folder add`.
    private func putOnBench(_ projectID: Int64) {
        guard let url = runFolderPanel(
            title: WorkbenchFolderPresentation.panelTitle, prompt: WorkbenchFolderPresentation.panelPrompt, canCreate: false
        ) else { return }
        Task {
            if case let .confirmLocation(location) = await vm.putOnBench(url, projectID: projectID) {
                pendingFolder = .bench(projectID, url)
                sensitiveLocation = location
            }
        }
    }

    /// New terminal → "… in Folder…": the same TCC warning as a project.
    private func chooseTerminalFolder(_ kind: TerminalSession.Kind) {
        guard let url = runFolderPanel(title: nil, prompt: "Open Terminal", canCreate: false) else { return }
        confirmLocation(of: .terminal(kind, url), path: url.path)
    }

    private func runFolderPanel(title: String?, prompt: String, canCreate: Bool) -> URL? {
        Self.runFolderPanel(title: title, prompt: prompt, canCreate: canCreate)
    }

    /// The folder panel of Open Folder…, Put on the Bench… and Locate…: one
    /// directory, symlinks resolved; nil when cancelled.
    static func runFolderPanel(title: String?, prompt: String, canCreate: Bool) -> URL? {
        let panel = NSOpenPanel()
        if let title { panel.title = title }
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.canCreateDirectories = canCreate
        panel.allowsMultipleSelection = false
        panel.prompt = prompt
        guard panel.runModal() == .OK else { return nil }
        return panel.url?.resolvingSymlinksInPath()
    }

    private func confirmLocation(of pending: PendingFolder, path: String) {
        pendingFolder = pending
        let home = FileManager.default.homeDirectoryForCurrentUser.resolvingSymlinksInPath().path
        if let location = WorkbenchFolderPolicy.tccSensitiveLocation(path: path, home: home) {
            sensitiveLocation = location
        } else {
            startPending()
        }
    }

    private func startPending() {
        guard let pending = pendingFolder else { return }
        pendingFolder = nil
        sensitiveLocation = nil
        switch pending {
        case let .project(folder):
            Task { await vm.createFromOpenedFolder(folder) }
        case let .terminal(kind, folder):
            Task { await vm.newStandalone(kind: kind, folder: folder) }
        case let .bench(projectID, folder):
            Task { await vm.addFolderToBench(folder, projectID: projectID) }
        }
    }

    private func consumeRoute() {
        guard let route = appState.pendingWorkbenchRoute else { return }
        appState.pendingWorkbenchRoute = nil
        vm.reveal(route)
    }
}

/// The chat's inline title row (`ChatSplitView.toolbar`) instead of a
/// window toolbar, which would add a tall title-bar strip above the tab.
/// It stays visible with the panel hidden: its toggle is the way back, and
/// then on a workbench page it carries `▦ <workbench> ▾` (board #251) instead
/// of the plain title. A workbench page passes its `controls` — the install
/// status and the workbench row's tabs and icons (spec 2026-10-20 §1) —
/// drawn after the name; the standalone terminal and the empty state pass
/// none. At its right, Go to… opens the go-to palette (⌘K, board #252).
/// The tab's chords are the Workbench menu's (`WorkbenchCommands`, issue
/// #288), on through the scene value `WorkbenchesView` publishes.
struct WorkbenchTitleRow<Controls: View>: View {
    @Bindable var vm: WorkbenchesViewModel
    let switcherActions: WorkbenchSwitcherActions
    var paletteOpen = false
    let openGoTo: () -> Void
    @ViewBuilder let controls: () -> Controls

    var body: some View {
        KitPaneHeader {
            Button { vm.panelVisible.toggle() } label: {
                Image(systemName: "sidebar.leading")
            }
            .disabled(paletteOpen)
            .help(vm.panelVisible ? "Hide Sessions Panel (⌥⌘S)" : "Show Sessions Panel (⌥⌘S)")
            .accessibilityLabel(vm.panelVisible ? "Hide Sessions Panel" : "Show Sessions Panel")
            // The panel hidden: the list is one click away here (board #743).
            if !vm.panelVisible {
                WorkbenchBackButton(action: switcherActions.showAll)
            }
            if let project = vm.headerSwitcherWorkbench {
                // The panel is hidden here: the switcher's tooltip also names the folder.
                WorkbenchSwitcher(vm: vm, project: project, actions: switcherActions, fillsWidth: false,
                                  folderPath: project.folderPath)
            } else {
                let title = Text(vm.selectedStandalone?.title ?? vm.selectedWorkbench?.name ?? "Workbench")
                    .font(.headline)
                    .lineLimit(1)
                if vm.selectedStandalone == nil, let path = vm.selectedWorkbench?.folderPath {
                    title.help(path)
                } else {
                    title
                }
            }
        } center: {
            // The rest of the row, at a lower priority than the name (the
            // header's center slot): the name takes what it needs of what
            // the controls leave, and only then do they spread. Their tabs
            // are fixed in size, so a narrow window truncates the name first
            // and never a tab.
            controls()
        } trailing: {
            Button(action: openGoTo) {
                HStack(spacing: Spacing.small) {
                    Image(systemName: "magnifyingglass")
                    Text("Go to…")
                    Text("⌘K").foregroundStyle(.secondary)
                }
            }
            .help("Go to… (⌘K)")
            .accessibilityLabel("Go to…")
            .fixedSize()
        }
        .buttonStyle(.borderless)
        // A, with no field focused: "Waiting for you" takes the keyboard
        // (board #412); never under the open palette. Labelled: a trailing
        // closure would be `onKey`.
        // swiftlint:disable:next trailing_closure
        .background(OwnerAskKeyCatcher(onPress: { [vm, paletteOpen] press in
            WorkbenchTitleRowKeys.pressOnPage(press, vm: vm, paletteOpen: paletteOpen)
        }))
    }
}

extension WorkbenchTitleRow where Controls == EmptyView {
    /// The plain row: the standalone terminal's and the empty state's.
    init(
        vm: WorkbenchesViewModel,
        switcherActions: WorkbenchSwitcherActions,
        paletteOpen: Bool = false,
        openGoTo: @escaping () -> Void
    ) {
        self.init(vm: vm, switcherActions: switcherActions, paletteOpen: paletteOpen, openGoTo: openGoTo) { EmptyView() }
    }
}

/// The title row's key handling (a static on the generic row would need its
/// parameter spelled at every call).
@MainActor
enum WorkbenchTitleRowKeys {
    /// A bare key the page's catcher offers (board #412): A opens the stack,
    /// never under the open palette; anything else stays the window's.
    static func pressOnPage(_ press: OwnerAskKeyMap.Press, vm: WorkbenchesViewModel, paletteOpen: Bool) -> Bool {
        !paletteOpen && OwnerAskKeyMap.mappedAction(for: press, at: .page) == .openStack && vm.openStackFromKeyboard()
    }
}

/// The worktrees a workbench delete kept because work was in them: a
/// neutral line under the list (not the red error), until dismissed.
private struct WorkbenchDeleteNotice: View {
    @Bindable var vm: WorkbenchesViewModel

    var body: some View {
        if let notice = vm.deleteNotice {
            HStack(alignment: .top, spacing: 6) {
                Text(notice)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer(minLength: 4)
                Button {
                    vm.deleteNotice = nil
                } label: {
                    Image(systemName: "xmark")
                }
                .buttonStyle(.borderless)
                .controlSize(.small)
                .accessibilityLabel("Dismiss")
            }
            .padding(8)
            .accessibilityElement(children: .contain)
        }
    }
}

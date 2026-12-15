import AppKit
import SwiftUI
import WatchtowerCore

/// The workbench row's controls in the window's title row (spec
/// 2026-10-20-workbench-header §1): the place and branch crumbs while no
/// session strip carries them, the `Session | Board | Watchman` tabs and
/// the open file's tab, then
/// at the trailing edge the ⚡ automations menu, the Analytics icon, split
/// and ⋯. What belongs to one session — Terminal | Workchat, report,
/// Changes, the sessions menu — is that session pane's strip
/// (`WorkbenchSessionStrip`).
struct WorkbenchHeaderControls: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    /// The workbench's ⚡ automations menu, built by the page (nil: none —
    /// the Automations view model is not up yet).
    var automations: WorkbenchAutomationsMenu?
    /// The ⋯ menu's Delete…: the page reads the counts and confirms.
    let onDelete: () -> Void
    /// The ⋯ menu's Clean Up Old Worktrees…: the page opens the Clean Up
    /// screen on the whole workbench.
    let onCleanUpOldWorktrees: () -> Void
    @State private var showsWorktreeSetup = false

    var body: some View {
        HStack(spacing: Spacing.regular) {
            // No session strip on screen carries the place and branch
            // crumbs (a Board, Files or Analytics page, a lone Changes
            // pane): they sit here, after the install icons, so the main
            // folder's branch switcher is always one click away — and on
            // screen once.
            if vm.crumbsPane(projectID: project.id) == nil {
                WorkbenchPlaceCrumb(vm: vm, project: project)
                WorkbenchBranchCrumb(vm: vm, project: project)
            }
            tabs
                // The tabs never truncate; the name before them does.
                .fixedSize()
                .layoutPriority(1)
            if let screen = vm.pageScreen(projectID: project.id), screen != .projectSetup {
                screenCrumb(screen)
            }
            Spacer(minLength: Spacing.regular)
            if let automations { automations }
            analyticsToggle
            splitToggle
            moreMenu
        }
        .sheet(isPresented: $showsWorktreeSetup) {
            WorktreeSetupSheet(vm: vm, project: project)
        }
    }

    /// Session / Board / Watchman, then the open file's tab: on = on
    /// screen (call 7). On a single pane they pick — an unlit tab replaces
    /// the pane, the lit one does nothing (`hideView` / `hideSessionViews`
    /// keep a single pane); in a split they toggle: on shows the view beside
    /// the other pane, off closes its pane. Session stands for every view of
    /// a session (terminal, Workchat, report, Changes, its Watchman view)
    /// and comes back in the mode it was last shown in. Watchman is the
    /// project's (#2731) and stays lit under Project setup, its screen;
    /// clicking it there goes back to the feed. While another page screen
    /// (Clean Up, Decisions) covers the workspace no tab is on, and clicking
    /// one closes the screen and shows that view (spec 2026-10-26 §3.1).
    private var tabs: some View {
        let layout = vm.layout(projectID: project.id)
        let screen = vm.pageScreen(projectID: project.id)
        let covered = screen != nil
        return HStack(spacing: Spacing.tight) {
            tab("Session", systemImage: WorkspaceView.terminal.icon, isOn: !covered && layout.isShowingSessionView,
                help: "Show the session — its terminal or Workchat, as last shown; in a split, beside the other pane") { on in
                if covered { vm.closePageScreen(projectID: project.id) }
                if on {
                    Task { await vm.showSessionTab(project: project) }
                } else {
                    vm.hideSessionViews(projectID: project.id)
                }
            }
            viewTab(.board, isOn: !covered && layout.isShowing(.board))
            if screen == .projectSetup {
                tab(WorkspaceView.console.title, systemImage: WorkspaceView.console.icon, isOn: true,
                    help: WorkspaceView.console.help) { _ in
                    vm.backToTheFeed(projectID: project.id)
                }
            } else {
                viewTab(.console, isOn: !covered && layout.isShowing(.console))
            }
            fileTab(isOn: !covered && layout.isShowing(.files))
        }
        .segmentCapsule()
    }

    private func viewTab(
        _ view: WorkspaceView, title: String? = nil, systemImage: String? = nil, isOn: Bool, help: String? = nil
    ) -> some View {
        tab(title ?? view.title, systemImage: systemImage ?? view.icon, isOn: isOn, help: help ?? view.help) { on in
            if vm.pageCovered(projectID: project.id) { vm.closePageScreen(projectID: project.id) }
            if on {
                Task { await vm.showView(view, project: project) }
            } else {
                vm.hideView(view, projectID: project.id)
            }
        }
    }

    /// The open file's tab (#2731 §4.1): there only while a file is open,
    /// titled with the active one (shortened in the middle, the path in its
    /// help, so a narrow window keeps the header's controls); it shows
    /// Files, its ✕ closes every open file. A file whose save is refused
    /// stays open, on screen, with the Files pane's refusal dialog.
    @ViewBuilder private func fileTab(isOn: Bool) -> some View {
        let tabs = vm.codeFiles.tabs(for: vm.activeCodeRoot(project: project))
        let shown = vm.pendingFileCloseRefusals(project: project)
        if let path = tabs.active ?? tabs.paths.last {
            HStack(spacing: 0) {
                viewTab(.files, title: Self.fileTabTitle(path), systemImage: "doc.text", isOn: isOn, help: path)
                Button {
                    Task { await vm.closeOpenFiles(project: project) }
                } label: {
                    Image(systemName: "xmark")
                }
                .buttonStyle(.kitIcon(isOn: false))
                .controlSize(.small)
                .help("Close the open files")
                .accessibilityLabel("Close the open files")
            }
            .codeCloseRefusals(refusalsBinding(shown)) { _ in
                if let shown { vm.discardFileCloseRefusals(shown, project: project) }
            }
        }
    }

    /// The dialog bound to the refusal it shows (`shown`): its Cancel
    /// dismisses that refusal only, never a newer one.
    private func refusalsBinding(_ shown: FileCloseRefusals?) -> Binding<[CodeFilesCenter.Refusal]> {
        Binding(get: { shown?.refusals ?? [] },
                set: { if $0.isEmpty, let shown { vm.dismissFileCloseRefusals(shown, project: project) } })
    }

    static let fileTabMaxLength = 24

    /// The file tab's title: the file's name, its middle cut past
    /// `fileTabMaxLength` characters (the tabs never truncate themselves).
    static func fileTabTitle(_ path: String) -> String {
        let name = CodeFilesPaneView.name(path)
        guard name.count > fileTabMaxLength else { return name }
        let tail = (fileTabMaxLength - 1) / 2
        return "\(name.prefix(fileTabMaxLength - 1 - tail))…\(name.suffix(tail))"
    }

    private func tab(
        _ title: String, systemImage: String, isOn: Bool, help: String, set: @escaping (Bool) -> Void
    ) -> some View {
        KitStripToggle(title, systemImage: systemImage, isOn: Binding(get: { isOn }, set: set), help: help)
    }

    /// **Clean Up ✕** / **Decisions ✕** beside the tabs while that page
    /// screen is open: ✕ closes it and the workspace shows as it was.
    /// Project setup has its own strip and none.
    private func screenCrumb(_ screen: WorkbenchPageScreen) -> some View {
        KitStripToggle("\(screen.title) ✕",
                       isOn: Binding(get: { true }, set: { if !$0 { vm.closePageScreen(projectID: project.id) } }),
                       help: "Close \(screen.title) and show the workspace")
            .fixedSize()
    }

    /// Analytics as a quiet icon (spec §1): on while the
    /// Analytics view is on screen; the same show / hide as a tab. Off
    /// while a page screen covers the workspace; a click closes it.
    private var analyticsToggle: some View {
        let covered = vm.pageCovered(projectID: project.id)
        let isOn = !covered && vm.layout(projectID: project.id).isShowing(.analytics)
        return Button {
            if covered { vm.closePageScreen(projectID: project.id) }
            if isOn {
                vm.hideView(.analytics, projectID: project.id)
            } else {
                Task { await vm.showView(.analytics, project: project) }
            }
        } label: {
            Image(systemName: WorkspaceView.analytics.icon)
        }
        .buttonStyle(.kitIcon(isOn: isOn))
        .help(WorkspaceView.analytics.help)
        .accessibilityLabel("Analytics")
    }

    private var splitToggle: some View {
        let isSplit = vm.layout(projectID: project.id).isSplit
        return Button {
            vm.toggleSplit(projectID: project.id)
        } label: {
            // One symbol in both states: the accent highlight says "split on".
            Image(systemName: "rectangle.split.2x1")
        }
        .buttonStyle(.kitIcon(isOn: isSplit))
        .help(isSplit ? "Show one pane" : "Split: show two panes side by side")
        .accessibilityLabel(isSplit ? "Single Pane" : "Split")
    }

    /// Show in Finder (the folder path is the name's help, call 2), Repair
    /// install, Re-run Setup, the archive items, Project Setup…, Clean Up
    /// Old Worktrees… and Delete…, out of the row. New Automation… is the
    /// ⚡ menu's.
    private var moreMenu: some View {
        let status = vm.installStatus[project.id]
        let installing = vm.isInstalling(projectID: project.id)
        return Menu {
            Button {
                NSWorkspace.shared.activateFileViewerSelecting([project.folderURL])
            } label: {
                Label("Show in Finder", systemImage: "folder")
            }
            .help("\(project.folderPath)\nShow in Finder")
            Divider()
            Button {
                Task { await vm.repairInstall(projectID: project.id) }
            } label: {
                Label("Repair install", systemImage: "wrench.and.screwdriver")
            }
            .disabled(installing || status?.needsRepair != true)
            .help(status?.repairHelp ?? "Re-install what is missing in the folder")
            if status?.codexNeedsSetup == true {
                Button {
                    Task { await vm.setUpCodex(projectID: project.id) }
                } label: {
                    Label("Set up Codex", systemImage: "plus.circle")
                }
                .disabled(installing || status?.canSetUpCodex != true)
                .help("Set this folder up for Codex sessions: the skill for Codex and the trust of Watchtower's hooks")
            }
            Button {
                Task { await vm.resync(projectID: project.id) }
            } label: {
                Label("Re-run Setup", systemImage: "arrow.triangle.2.circlepath")
            }
            .disabled(installing)
            .help("Re-index the folder for search and re-install what is missing. Never changes the board, comments or sources.")
            archiveMenu
            archiveNowItems
            Button {
                showsWorktreeSetup = true
            } label: {
                Label("Worktree Setup Command…", systemImage: "terminal")
            }
            .help("A command a new session's worktree runs before the agent starts")
            Button {
                vm.openProjectSetup(projectID: project.id)
            } label: {
                Label("Project Setup…", systemImage: "gearshape")
            }
            .help("The project's workflow, board columns and Watchman")
            Divider()
            Button {
                onCleanUpOldWorktrees()
            } label: {
                Label("Clean Up Old Worktrees…", systemImage: "sparkles")
            }
            .disabled(vm.sessionCleanup == nil)
            .help("Pick worktrees and branches older sessions left behind to remove; nothing in use or unsaved goes")
            Divider()
            Button(role: .destructive) {
                onDelete()
            } label: {
                Label("Delete…", systemImage: "trash")
            }
            .disabled(vm.deletingWorkbenchID != nil)
        } label: {
            // Plain dots: the square is the button's outline, a circle
            // inside it would be a second one.
            Image(systemName: "ellipsis")
        }
        .menuStyle(.button)
        .buttonStyle(.kitIcon(isOn: false))
        .menuIndicator(.hidden)
        .fixedSize()
        .help("Workbench actions")
        .accessibilityLabel("Workbench actions")
    }
}

private extension WorkbenchHeaderControls {
    /// "Archive Closed Targets After ▸ Never / 3 / … / 90 days" (board #301):
    /// a closed target leaves the board after that long; the board's
    /// "Archive" toggle shows it again. Applies at once, both ways.
    var archiveMenu: some View {
        Menu {
            ForEach(Workbench.archiveAfterDaysChoices, id: \.self) { days in
                Toggle(Workbench.archiveAfterDaysLabel(days), isOn: Binding(
                    get: { project.archiveAfterDays == days },
                    set: { on in
                        guard on else { return }
                        Task { await vm.setArchiveAfterDays(days, projectID: project.id) }
                    }
                ))
            }
        } label: {
            Label("Archive Closed Targets After", systemImage: "archivebox")
        }
        .help("How long a done or dismissed target stays on the board before it is archived")
    }

    /// "Archive Closed Targets Now" and, while its moment is remembered,
    /// "Undo Archive Now" (board #415): every target closed by the click
    /// leaves the board at once, whatever the setting above. Undo forgets
    /// the moment, so it also brings back what earlier presses archived
    /// (except what the setting archives anyway). No confirmation — nothing
    /// is deleted.
    @ViewBuilder var archiveNowItems: some View {
        Button {
            Task { await vm.archiveClosedTargetsNow(projectID: project.id) }
        } label: {
            Label("Archive Closed Targets Now", systemImage: "archivebox.fill")
        }
        .help("Archive every done or dismissed target now; one with an open sub-target stays, and so does work closed later")
        if project.archivedThrough != nil {
            Button {
                Task { await vm.undoArchiveNow(projectID: project.id) }
            } label: {
                Label("Undo Archive Now", systemImage: "arrow.uturn.backward")
            }
            .help("Bring back what Archive Now archived, except targets the setting above archives anyway")
        }
    }
}

extension WorkbenchInstallStatus {
    /// What is installed and what is missing, for the install icons' and
    /// Repair install's help. A folder set up before the Workbench rename
    /// gets a line of its own: its old hooks and registration read as on.
    /// Each other agent's line (its `agents[]` summary and notice; from an
    /// older CLI, the `codex` object's) shows only once the agent is found
    /// (D5: without it the agent is skipped quietly) or when the CLI could
    /// not tell which binary to use (a trust error). A broken part Repair
    /// cannot run says so.
    var repairHelp: String {
        "Skill \(skill) · hook \(hook ? "on" : "missing") · "
            + "drift hook \(stopHook ? "on" : "missing") · "
            + "state hooks \(stateHooks ? "on" : "missing") · "
            + "ask guard \(askGuard && askToolBlock ? "on" : "missing") · "
            + "permission wait \(permissionWait ? "on" : "missing") · "
            + "cleanup permission \(cleanupPermission ? "on" : "missing") · "
            + "outside-bench hook \(outsideTouch ? "on" : "missing") · "
            + "Watchman guard \(watchmanGuard ? "on" : "missing") · MCP \(mcp ? "on" : "missing")"
            + (legacy ? "\nSet up under the old Projects name — it no longer runs; Repair install migrates it" : "")
            + otherAgentLines
            + (groupRulesNote.map { "\n" + $0 } ?? "")
    }

    private var otherAgentLines: String {
        guard hasAgentRows else {
            return codex.flatMap { $0.found || $0.trustError != nil ? "\n" + $0.summary : nil } ?? ""
        }
        let unrepairable = Set(unrepairableParts.map(\.id))
        let lines = agents.enumerated().map { index, part in
            let cannotRepair = unrepairable.contains(part.id)
            let name = AgentKind(registryID: part.id).displayName
            let why = cannotRepair ? "\n\(name) needs a fix Repair install cannot run from here — set it up again from a terminal" : ""
            // The top part's state is the fields above; only its why line.
            guard index > 0 else { return why }
            guard part.found || part.trustError != nil || cannotRepair else { return "" }
            return (part.summary.isEmpty ? "" : "\n" + part.summary) + (part.notice.map { "\n" + $0 } ?? "") + why
        }
        return lines.joined()
    }

    /// Board #476: a skill without the group rules gets a group's Work on It
    /// as a single target's; nil when every set-up skill has them.
    var groupRulesNote: String? {
        let claudeLacks = (skill != "missing" || (legacy && !legacySkill.isEmpty)) && !groupPrompt
        let codexLacks = codex.map { $0.skill && !$0.groupPrompt } ?? false
        let lacking = [claudeLacks ? "Claude Code" : nil, codexLacks ? "Codex" : nil].compactMap { $0 }
        guard !lacking.isEmpty else { return nil }
        return "The \(lacking.joined(separator: " and ")) skill here has no group rules, "
            + "so Work on It starts a group as a single target"
    }
}

extension WorkspaceView {
    /// The session strip's Review button label; the pane itself is `title` (Branch review).
    var reviewButtonTitle: String { "Review" }

    var help: String {
        switch self {
        case .board: "Show the Board (in a split, beside the terminal)"
        case .files: "Show the open files (in a split, beside the terminal)"
        case .console: "Show the Watchman's feed for this project (in a split, beside the terminal)"
        case .analytics: "Agent time, cost and hints for this workbench"
        case .changes: "Review this session's branch"
        // The other session views are the strip's and the Session tab's, with help of their own.
        case .terminal, .report, .chat, .watchman: title
        }
    }
}

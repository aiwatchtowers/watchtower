import SwiftUI
import WatchtowerCore

/// The slim bar on top of every pane of a session — its terminal, Workchat,
/// report or Branch review (spec 2026-10-20-workbench-header §2, compacted by
/// spec 2026-12-09-workbench-header-compact): `session ▾`, the status chip,
/// the folder chip, Watchman, one Terminal/Workchat button, Report, Review,
/// and in a split expand and close. While Watchman has the session its
/// button covers the mode button's place too (spec 2026-12-09-watchman-mode §4);
/// a session whose goal another one shows keeps its mode button and names that
/// one (`WithWatchmanLink`). Each strip acts on its own pane and session
/// (call 8); the folder chip opens the branch popover only on the strip
/// whose session sets the page's code root (call 9); no pane picker
/// (call 10).
struct WorkbenchSessionStrip: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    let pane: WorkspacePane
    let sessionID: Int64
    let isSplit: Bool
    let isExpanded: Bool

    var body: some View {
        KitPaneStrip {
            // The name gets the room first and truncates last (spec
            // 2026-12-09 workbench-header-compact §1).
            WorkbenchSessionsMenu(vm: vm, project: project, slot: pane)
                .layoutPriority(2)
            if let session = vm.session(sessionID, projectID: project.id) {
                SessionStatusChip(vm: vm, project: project, session: session, pane: pane)
                    .layoutPriority(1)
            }
            // Every strip names its folder; the strip whose session sets
            // the page's code root opens the branch popover from it (§2).
            WorkbenchFolderChip(vm: vm, project: project, sessionID: sessionID,
                                ownsCodeRoot: vm.crumbsPane(projectID: project.id) == pane)
            if let browser = vm.browserPanel(sessionID, projectID: project.id) {
                BrowserChip(model: browser) { vm.openBrowserPanel(sessionID, projectID: project.id) }
            }
        } trailing: {
            let umbrella = vm.umbrellaSession(of: sessionID, projectID: project.id)
            // Another session shows this one's goal: the line names it, once.
            if umbrella == nil || umbrella?.id != vm.parentSession(of: sessionID, projectID: project.id)?.id {
                SessionFromParentLink(vm: vm, projectID: project.id, sessionID: sessionID)
                    .layoutPriority(-1)
            }
            let arming = vm.watchman?.armedState(sessionID: sessionID)
            if let umbrella, arming?.ownRow != true {
                WithWatchmanLink(line: line(to: umbrella), takeBackHelp: arming.flatMap(WatchmanArmingCopy.throughHelp),
                                 isCompact: isSplit)
                    .layoutPriority(-1)
            } else if let watchman = vm.watchman, vm.offersWatchman(sessionID, projectID: project.id) {
                // Only what the CLI does not refuse can be handed over (a shell, an unguarded agent).
                // In a split the control is its icon (§4). It holds Take back, so a session handed over itself keeps it,
                // with the line in its menu.
                WatchmanArmControl(center: watchman, scope: .session(sessionID), workbench: project.name,
                                   style: isSplit ? .stripCompact : .strip, workbenchID: project.id,
                                   umbrella: umbrella.map(line(to:)))
            }
            // A shell has no Workchat, report or branch of its own: no mode
            // button, Report or Review (spec 2026-11-27-workbench-shell-session rule 6).
            if vm.offersSessionViews(sessionID, projectID: project.id) {
                if !vm.layout(projectID: project.id).isWithWatchman(sessionID) { modeButton() }
                viewToggle("Report", view: .report)
                // Review only while this session has something to review or its
                // Branch review pane is on screen (board #712, spec §5).
                if vm.showsReviewButton(sessionID: sessionID, projectID: project.id) {
                    viewToggle(WorkspaceView.changes.reviewButtonTitle, view: .changes)
                }
            }
            if isSplit {
                WorkspacePaneButtons(vm: vm, project: project, pane: pane, isExpanded: isExpanded)
            }
        }
    }

    private func line(to umbrella: TerminalSession) -> WatchmanUmbrellaLine {
        WatchmanUmbrellaLine(words: SessionNestingPresentation.withWatchman(title: SessionNestingPresentation.lineName(umbrella))) {
            Task { await vm.openUmbrella(umbrella.id, of: sessionID, projectID: project.id) }
        }
    }

    /// What the mode button of a pane shows for a session: the mode it
    /// switches to and that mode's pane. A terminal names Workchat, a
    /// Workchat names Terminal; over the session's report or Branch review it
    /// names the session's remembered mode.
    static func modeButton(pane: WorkspacePane, sessionID: Int64, layout: WorkspaceLayout) -> (label: String, target: WorkspacePane) {
        let target: WorkspacePane
        switch pane {
        case .session(let id) where id == sessionID: target = .sessionChat(sessionID)
        case .sessionChat(let id) where id == sessionID: target = .session(sessionID)
        default: target = layout.pane(forSession: sessionID)
        }
        return (target.isWorkchat ? "Workchat" : "Terminal", target)
    }

    /// One button for this strip's session that names the mode it switches
    /// to. On the session's own pane it swaps this pane in place (the other
    /// pane of a split stays); over its report or Branch review this pane
    /// shows the session in the remembered mode. A mode already on screen in
    /// the other pane is disabled, not a click that does nothing; one under a
    /// split's drawer there shows, the drawer closing. It is never
    /// lit: it is an action, not a state.
    private func modeButton() -> some View {
        let layout = vm.layout(projectID: project.id)
        let (label, target) = Self.modeButton(pane: pane, sessionID: sessionID, layout: layout)
        let shownElsewhere = pane != target && vm.uncoveredPanes(projectID: project.id).contains(target)
        return KitStripToggle(label, isOn: Binding(
            get: { false },
            set: { _ in
                if WorkspaceLayout.sessionID(of: pane) == sessionID {
                    vm.toggleMode(sessionID: sessionID, projectID: project.id)
                } else {
                    Task {
                        await vm.showSession(sessionID, workchat: target.isWorkchat, inPane: pane, projectID: project.id)
                    }
                }
            }
        ), help: "Show this session's \(target.isWorkchat ? "Workchat" : "terminal") in this pane (⌃`)", width: StripButton.width)
        .segmentCapsule()
        .disabled(shownElsewhere)
    }

    /// Report or Review (its Branch review pane) of this strip's session: lit while it is on
    /// screen, not under a split's drawer; on puts it beside its session's
    /// terminal (a single pane splits) and closes that drawer, off closes it in a split — a single pane is never removed.
    private func viewToggle(_ label: String, view: WorkspaceView) -> some View {
        let target: WorkspacePane = view == .report ? .sessionReport(sessionID) : .changes(sessionID)
        let visible = vm.layout(projectID: project.id).visiblePanes
        let shown = vm.uncoveredPanes(projectID: project.id)
        let isOn = Binding(
            get: { shown.contains(target) },
            set: { on in
                if on {
                    vm.showBesideItsSession(target, sessionID: sessionID, projectID: project.id)
                } else if visible.count == 2 {
                    vm.closePane(target, projectID: project.id)
                }
            }
        )
        let help = view == .report ? "Show this session's report beside its terminal" : WorkspaceView.changes.help
        return KitStripToggle(label, isOn: isOn, help: help, width: StripButton.width)
            .segmentCapsule()
    }
}

/// `● session ▾`: which session a pane shows — in the mode it was last
/// shown in — or a new one there. The session strip's menu, the only session
/// switcher on the page (spec 2026-10-20 call 5); its label carries the
/// session's live dot, its state is the strip's status chip (spec
/// 2026-12-09 workbench-header-compact §3). The
/// sessions are listed in the panel's order (PROJ-11(b)): the main list,
/// then every finished one, folded in the panel or not — as Go to… lists them.
struct WorkbenchSessionsMenu: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    let slot: WorkspacePane

    var body: some View {
        // The pane's own session, whatever it shows of it: named and ticked off.
        let current = WorkspaceLayout.sessionID(ofAny: slot)
        let session = current.flatMap { vm.session($0, projectID: project.id) }
        Menu {
            ForEach(vm.panelOrderedSessions(projectID: project.id)) { row in
                Button(row.title) {
                    Task { await vm.showInPane(slot, item: .session(row.id), projectID: project.id) }
                }
                .disabled(current == row.id)
            }
            Divider()
            NewSessionMenuItems(vm: vm, projectID: project.id) { agent, worktree, folder in
                Task {
                    await vm.newSession(inPane: slot, projectID: project.id, agent: agent, worktree: worktree, folder: folder)
                }
            } startShell: { folder in
                Task { await vm.newShell(inPane: slot, projectID: project.id, folder: folder) }
            }
        } label: {
            HStack(spacing: Spacing.small) {
                if let session {
                    SessionLiveDot(state: vm.sessionState(session))
                }
                Text(session?.title ?? "Session").lineLimit(1).truncationMode(.middle)
                Image(systemName: "chevron.down").imageScale(.small)
            }
            .font(.caption)
            .foregroundStyle(.secondary)
        }
        .menuStyle(.button)
        .buttonStyle(.plain)
        .menuIndicator(.hidden)
        .help("Show another session in this pane, or start a new one")
        .accessibilityLabel("Sessions")
    }
}

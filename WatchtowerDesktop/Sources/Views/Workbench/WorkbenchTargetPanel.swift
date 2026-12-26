import SwiftUI
import WatchtowerCore

/// The open board target in a panel on the board's trailing side (spec
/// 2026-10-06 Part 3, board #255): one view, two shapes. A target without
/// children is a task (status menu, Work on It); one with children is a
/// group (its status follows its sub-tasks, an "N of M done" summary and a
/// SUB-TASKS tree). The mode is derived from the node, never stored. The
/// header stays put; the body scrolls; the comment composer is pinned under
/// it.
struct WorkbenchTargetPanel: View {
    let vm: WorkbenchBoardViewModel
    let node: WorkbenchBoardNode
    /// The board drift findings on this target (PROJ-07), shown as chips.
    let findings: [WorkbenchDriftFinding]
    /// Owned by the board view; reset to the open target's title on every
    /// switch. Comment drafts are per target in the view model.
    @Binding var titleDraft: String
    /// `WorkbenchesViewModel.showAsk`: an Asks row opens the ask drawer.
    let onShowAsk: (Int64, Int64) async -> Bool
    /// Why an ask did not open (the asks' `loadErrors`), a full sentence
    /// shown as is in the error row; nil = it is gone.
    let askOpenFailure: () -> String?
    /// Open group: enters the group as the board scope (spec 2026-10-06
    /// Part 4).
    let onOpenGroup: (Int) -> Void
    let onClose: () -> Void
    /// Watchman (#1823): Watchman / Take back for the target's
    /// whole subtree; nil = no Watchman block.
    var watchman: WatchmanCenter?
    /// The workbench the arm sheet's title names.
    var workbenchName = ""
    /// The decisions' Discuss chats (board #2640); nil: Discuss shows disabled.
    var decisionDiscuss: SessionDecisionDiscussCenter?
    /// The sessions in a delete's Undo window
    /// (`WorkbenchesViewModel.deletingSessionIDs`): their decisions read as
    /// "session removed".
    var hiddenSessions: Set<Int64> = []
    /// Those whose delete write succeeded (`committedDeletes`).
    var deletedSessions: Set<Int64> = []
    /// What holds the target (#1397), read while the panel is open.
    @State var hold = WorkbenchTargetHold()
    @Environment(AppState.self) private var appState

    private enum Mode {
        case task
        case group
    }

    private var target: Target { node.target }
    private var mode: Mode { node.children.isEmpty ? .task : .group }

    var body: some View {
        // The target's decisions (board #2640), live while the panel is
        // open; Discuss shows its chat in place of the body and the comment
        // field (the panel's error row stays).
        SessionDecisionsHost(dbPool: vm.dbPool, scope: .target(Int64(target.id)),
                             hiddenSessions: hiddenSessions,
                             deletedSessions: deletedSessions) { decisions in
            let discussing = decisions.discussing != nil && decisionDiscuss != nil
            VStack(alignment: .leading, spacing: 0) {
                header
                Divider()
                SessionDecisionDiscussLayer(decisions: decisions, center: decisionDiscuss, actions: decisionActions) {
                    ScrollView {
                        content(decisions)
                    }
                }
                if !discussing { Divider() }
                WorkbenchPanelComposer(vm: vm, showsField: !discussing)
            }
        }
        .task(id: HoldRead(target)) { await hold.watch(Int64(target.id), holdDeps) }
        .onAppear { titleDraft = target.text }
        .onDisappear { watchman?.blocks.dismissNotice(task: Int64(target.id)) }
        .onChange(of: target.id) { old, _ in
            titleDraft = target.text
            watchman?.blocks.dismissNotice(task: Int64(old))
        }
        .onChange(of: target.text) { titleDraft = target.text }
    }

    // MARK: - Header

    private var header: some View {
        VStack(alignment: .leading, spacing: 10) {
            topBar
            if let parent = vm.selectedParent {
                parentLink(parent)
            }
            // A wrapping field: a long title shows whole. Return renames.
            TextField("Title", text: $titleDraft, axis: .vertical)
                .font(.title3.weight(.semibold))
                .textFieldStyle(.plain)
                .lineLimit(1...6)
                .onSubmit { vm.rename(titleDraft) }
                .help("Edit the title; Return saves it")
            FlowLayout(spacing: 6) {
                switch mode {
                case .task: statusMenu
                case .group: groupStatus
                }
                priorityMenu
                folderMenu
                ForEach(findings) { finding in
                    Chip(
                        text: finding.kindLabel,
                        color: finding.isConflict ? .orange : .secondary,
                        dot: true
                    )
                    .help(finding.detail)
                }
            }
            // The question comes right under the title and status, and may be long: the rest scrolls with it.
            if !showsHold { facts }
        }
        .padding(16)
    }

    @ViewBuilder private var facts: some View {
        if mode == .group {
            WorkbenchGroupProgress(summary: WorkbenchGroupSummary(node, showArchived: vm.showArchived))
        } else if target.progress > 0 {
            progress
        }
        if let watchman {
            WatchmanArmControl(center: watchman, scope: .target(Int64(target.id)), workbench: workbenchName, style: .panel,
                               title: WorkbenchBoardCard.title(target.text))
        }
        gitLinks
    }

    // MARK: - What holds it

    private struct HoldRead: Hashable {
        let id: Int
        let status: String
        let updatedAt: String

        init(_ target: Target) { (id, status, updatedAt) = (target.id, target.status, target.updatedAt) }
    }

    private var shownHold: WorkbenchTargetHold.Shown { hold.shown(Int64(target.id)) }
    private var showsHold: Bool {
        guard let watchman else { return false }
        return shownHold != .nothing || watchman.blocks.notice(task: Int64(target.id)) != nil
    }

    private var holdDeps: WorkbenchTargetHold.Deps {
        .init(mayBeBlocked: { [pool = vm.dbPool] id in
            do {
                return try await pool.read { try WorkbenchQueries.mayBeBlocked($0, target: id) }
            } catch {
                NSLog("WorkbenchTargetPanel: reading whether target %lld is blocked: %@", id, error.localizedDescription)
                return true // Go says
            }
        }, read: { [weak watchman] in await watchman?.taskBlock($0) ?? .success(nil) })
    }

    private func holdLinks(_ watchman: WatchmanCenter) -> WatchmanBlockLinks {
        let (vm, target, hold, deps) = (vm, target, hold, holdDeps)
        return WatchmanBlockLinks(
            answer: { decisionActions.openAsk?($0) },
            decide: { watchman.openJournalItem?($0) },
            startAgain: { [vm = appState.workbenchesViewModel] in
                guard let vm else { return WatchmanJournalViewModel.workbenchesNotLoaded }
                return await vm.tryWorkOn(targetID: Int64(target.id), targetText: target.text, projectID: target.workbenchID)
            },
            reread: {
                await watchman.journal?()?.load()
                vm.load()
                return await hold.refresh(Int64(target.id), deps)
            })
    }

    private var topBar: some View {
        HStack(spacing: 8) {
            if vm.canGoBack {
                Button { vm.back() } label: {
                    Image(systemName: "chevron.left")
                        .font(.system(size: 12, weight: .semibold))
                        .frame(width: 22, height: 22)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
                .help("Back")
                .accessibilityLabel("Back")
            }
            numberButton
            if mode == .group {
                Chip(text: "GROUP", color: .secondary)
            }
            Spacer(minLength: 0)
            WorkOnTargetButton(target: target, compact: false, isVisible: true, isMain: !shownHold.hasMainButton)
                .fixedSize()
            if mode == .group {
                // Icon only: with the labelled Work on It beside it, a label
                // would overflow the panel's minimum width.
                Button { onOpenGroup(target.id) } label: {
                    Image(systemName: "arrow.down.right.square")
                }
                .buttonStyle(.bordered)
                .fixedSize()
                .disabled(vm.scopeNode?.target.id == target.id)
                .help("Show only this group on the board")
                .accessibilityLabel("Open group")
            }
            moreMenu
            closeButton
        }
    }

    /// "▦ #249 Title ›": the nearest parent, opened on top of the path.
    private func parentLink(_ parent: WorkbenchBoardNode) -> some View {
        let title = WorkbenchBoardCard.title(parent.target.text)
        return Button { vm.push(parent.id) } label: {
            HStack(spacing: 4) {
                Image(systemName: "square.grid.2x2")
                Text(WorkbenchTargetNumber.label(parent.id))
                    .monospacedDigit()
                Text(title.isEmpty ? "Untitled" : title)
                    .lineLimit(1)
                    .truncationMode(.tail)
                Image(systemName: "chevron.right")
                    .font(.system(size: 8, weight: .semibold))
            }
            .font(.caption)
            .foregroundStyle(.secondary)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .help("Open the parent \(WorkbenchTargetNumber.label(parent.id)) in the panel")
    }

    private var moreMenu: some View {
        Menu {
            WorkbenchTargetMenu(target: target, vm: vm, showsWorkOn: false)
        } label: {
            Image(systemName: "ellipsis")
                .font(.system(size: 12, weight: .semibold))
                .foregroundStyle(.secondary)
                .frame(width: 22, height: 22)
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .help("More")
        .accessibilityLabel("More")
    }

    private var closeButton: some View {
        Button(action: onClose) {
            Image(systemName: "xmark")
                .font(.system(size: 10, weight: .bold))
                .foregroundStyle(.secondary)
                .frame(width: 22, height: 22)
                .background(Color.secondary.opacity(0.15), in: Circle())
        }
        .buttonStyle(.plain)
        .help("Close (Esc)")
        .accessibilityLabel("Close")
    }

    /// The target's `#id` (board #207); a click copies it.
    private var numberButton: some View {
        Button { WorkbenchTargetNumber.copy(target.id) } label: {
            Chip(text: WorkbenchTargetNumber.label(target.id), color: .secondary)
                .monospacedDigit()
        }
        .buttonStyle(.plain)
        .fixedSize()
        .help("Copy the target number")
    }

    /// Read-only: the agent's tools set a task's progress.
    private var progress: some View {
        let value = min(max(target.progress, 0), 1)
        return WorkbenchCompactProgress(fraction: value,
                                        label: value.formatted(.percent.precision(.fractionLength(0))))
        .accessibilityElement(children: .combine)
        .accessibilityLabel("Progress")
    }

    /// Branch and PR, read-only (the agent links them); an empty one hides.
    @ViewBuilder
    private var gitLinks: some View {
        if !target.branch.isEmpty || !target.pr.isEmpty {
            VStack(alignment: .leading, spacing: 4) {
                if !target.branch.isEmpty {
                    Label(target.branch, systemImage: "arrow.triangle.branch")
                }
                if !target.pr.isEmpty {
                    Label("PR \(target.pr)", systemImage: "arrow.triangle.pull")
                }
            }
            .font(.caption.monospaced())
            .foregroundStyle(.secondary)
            .lineLimit(1)
            .truncationMode(.middle)
            .textSelection(.enabled)
        }
    }

    /// The statuses, or with board columns defined (board #267) the
    /// columns grouped by status — a status without columns its one
    /// implicit column.
    private var statusMenu: some View {
        let columns = vm.boardColumns
        let shown = vm.shownColumn(of: node)
        return Menu {
            if columns.columns.isEmpty {
                ForEach(WorkbenchBoardCard.editableStatuses, id: \.self) { status in
                    Toggle(WorkbenchBoardCard.statusLabel(status), isOn: Binding(
                        get: { target.status == status },
                        set: { if $0 { vm.setStatus(status) } }
                    ))
                }
            } else {
                ForEach(WorkbenchBoardCard.editableStatuses, id: \.self) { status in
                    let defined = columns.columns(of: status)
                    if defined.isEmpty {
                        Toggle(WorkbenchBoardCard.statusLabel(status), isOn: Binding(
                            get: { target.status == status },
                            set: { if $0 { vm.setStatus(status) } }
                        ))
                    } else {
                        Section(WorkbenchBoardCard.statusLabel(status)) {
                            ForEach(defined) { column in
                                Toggle(column.title, isOn: Binding(
                                    get: { target.status == status && shown?.id == column.id },
                                    set: { if $0 { Task { await vm.moveCard(target.id, status: status, columnID: column.id) } } }
                                ))
                                .help(column.description)
                            }
                        }
                    }
                }
            }
        } label: {
            MenuLabel(
                text: shown?.title ?? WorkbenchBoardCard.statusLabel(target.status),
                systemImage: target.statusIcon,
                color: Tone.status(target.statusColor)
            )
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .help("Status")
    }

    /// A group's status follows its children (PROJ-05): never a menu here.
    private var groupStatus: some View {
        MenuLabel(
            text: "\(WorkbenchBoardCard.statusLabel(target.status)) · from sub-tasks",
            systemImage: target.statusIcon,
            color: Tone.status(target.statusColor),
            isMenu: false
        )
        .fixedSize()
        .help("A group's status follows its sub-tasks")
    }

    /// The target's folder (spec 2026-11-18 §6.10), only on a bench of
    /// several: the owner moves the work to another one, or back home. A
    /// removed folder keeps showing as `folder removed` until another is picked.
    @ViewBuilder
    private var folderMenu: some View {
        if let folders = vm.folders,
           WorkbenchBoardCard.showsFolderMenu(folderID: target.workbenchFolderID, folders: folders) {
            let current = folders.folder(target.workbenchFolderID)
            Menu {
                ForEach(folders.live) { folder in
                    Toggle(folder.name, isOn: Binding(
                        get: { current?.id == folder.id },
                        set: { if $0 { vm.setFolder(folder.id == folders.homeID ? nil : folder.id) } }
                    ))
                }
            } label: {
                MenuLabel(
                    text: WorkbenchBoardCard.folderMenuTitle(current),
                    systemImage: "folder",
                    color: current?.isRemoved == true ? Tone.warning : .secondary
                )
            }
            .menuStyle(.borderlessButton)
            .menuIndicator(.hidden)
            .fixedSize()
            .help("Folder")
        }
    }

    private var priorityMenu: some View {
        Menu {
            ForEach(WorkbenchBoardCard.editablePriorities, id: \.self) { priority in
                Toggle(priority.capitalized, isOn: Binding(
                    get: { target.priority == priority },
                    set: { if $0 { vm.setPriority(priority) } }
                ))
            }
        } label: {
            MenuLabel(
                text: target.priority.capitalized,
                systemImage: "flag.fill",
                color: Tone.priority(target.priority)
            )
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .help("Priority")
    }

    // MARK: - Body

    private func content(_ decisions: SessionDecisionsViewModel) -> some View {
        VStack(alignment: .leading, spacing: Spacing.page) {
            if showsHold, let watchman {
                WorkbenchTargetHoldView(shown: shownHold, target: Int64(target.id), desk: watchman.blocks,
                                        links: holdLinks(watchman))
                VStack(alignment: .leading, spacing: Spacing.regular) { facts }
            }
            WorkbenchPanelDescription(vm: vm, targetID: target.id, intent: target.intent)
            if mode == .group {
                WorkbenchGroupSubtasks(group: node, showArchived: vm.showArchived) { vm.push($0) }
                    // Its folds are this group's own: another group starts unfolded.
                    .id(node.id)
            }
            if !vm.selectedImages.isEmpty {
                WorkbenchTargetImagesSection(images: vm.selectedImages)
            }
            if !vm.selectedAsks.isEmpty {
                WorkbenchPanelAsks(vm: vm, onShowAsk: onShowAsk, failure: askOpenFailure)
            }
            SessionDecisionsList(vm: decisions,
                                 actions: decisionActions.discussing(in: decisions, center: decisionDiscuss),
                                 hidesWhenEmpty: true)
            WorkbenchPanelActivity(vm: vm)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Spacing.large)
    }

    /// A decision's "ask #N" opens the ask the way an Asks row does; no
    /// target chip here (the panel is the target).
    private var decisionActions: SessionDecisionActions {
        var actions = SessionDecisionActions()
        actions.openAsk = { [vm, onShowAsk, askOpenFailure] id in
            Task { await vm.openAsk(id, show: onShowAsk, failure: askOpenFailure) }
        }
        return actions
    }
}

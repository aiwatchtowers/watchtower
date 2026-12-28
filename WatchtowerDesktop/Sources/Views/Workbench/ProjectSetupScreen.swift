import AppKit
import SwiftUI
import WatchtowerCore

/// Project setup (#2731 §4.3), behind the ⋯ menu's Project Setup… and the
/// Board's Columns…: a page screen over the workspace, with its own strip
/// and ✕ Close. Four sections: Workflow — what Agent Settings was (board #266,
/// #1150): the methodology preset, ask guard and finish check, the
/// automations, the owner's instructions for this workbench and the
/// folder's workflow.md; Board — the column editor that left the kanban;
/// Worktrees — what cleanup does to a finished session's worktree (#2987);
/// Watchman — #2730's section as is. Every change runs a `watchtower`
/// command; the screen writes nothing itself.
struct ProjectSetupScreen: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    @Environment(AppState.self) private var appState
    @State private var busy = false
    @State private var showPreview = false
    /// `projects.agent_analytics` of this workbench; read on appear.
    @State private var analyticsOn = false
    @State private var analyticsKnown = false
    @FocusState private var focused: Bool
    /// The Automations section's folder states (#2596).
    @State private var automations: FolderAutomationsViewModel

    /// `automations` is the section's model when one is already loaded (the
    /// design shots); the screen makes its own otherwise.
    init(vm: WorkbenchesViewModel, project: Workbench, automations: FolderAutomationsViewModel? = nil) {
        self.vm = vm
        self.project = project
        _automations = State(initialValue: automations ?? FolderAutomationsViewModel(cli: vm.cli))
    }

    static let workflowSubtitle = "How this project's agents work: their methodology, the ask guard, the finish check, "
        + "your instructions and where its automations live."
    static let worktreesSubtitle = "What happens to a session's worktree after it ends. "
        + "Only folders git ignores are ever deleted."
    static let maxWidth: CGFloat = 680

    var body: some View {
        VStack(spacing: 0) {
            strip
            Divider()
            ScrollViewReader { proxy in
                ScrollView {
                    VStack(alignment: .leading, spacing: Spacing.wide) {
                        sectionHeading(.workflow)
                        methodologySection
                        automationsSection
                        instructionsSection
                        sectionHeading(.board)
                        ProjectSetupBoardSection(vm: vm, projectID: project.id)
                        sectionHeading(.worktrees)
                        ProjectSetupWorktreesSection(vm: vm, projectID: project.id)
                        WatchmanProjectSettingsSection(workbenchID: project.id)
                            .id(ProjectSetupSection.watchman)
                    }
                    .frame(maxWidth: Self.maxWidth, alignment: .leading)
                    .padding(.horizontal, Spacing.page)
                    .padding(.vertical, Spacing.large)
                    .frame(maxWidth: .infinity)
                }
                .task(id: vm.projectSetupSections[project.id]) {
                    guard let section = vm.takeProjectSetupSection(projectID: project.id) else { return }
                    proxy.scrollTo(section, anchor: .top)
                }
            }
        }
        .background(Surface.detail)
        // Keys go to the screen, not to the hidden terminal behind it; Esc closes.
        .focusable()
        .focusEffectDisabled()
        .focused($focused)
        .onAppear { focused = true }
        .onExitCommand { vm.closePageScreen(projectID: project.id) }
        .task(id: project.id) {
            async let methodology: Void = vm.loadMethodology(projectID: project.id)
            async let instructions: Void = vm.loadInstructions(projectID: project.id)
            _ = await (methodology, instructions)
        }
        .task(id: project.id) {
            let id = project.id
            analyticsOn = (try? await vm.dbPool.read { try HomeQueries.analyticsOnWorkbenches($0) })?.contains(id) ?? false
            analyticsKnown = true
        }
        .sheet(isPresented: $showPreview) { InstructionsPreviewSheet(workbenchID: project.id) }
    }

    /// The screen's strip, at the panes' height and look: its title and its
    /// ✕, which shows the workspace again.
    private var strip: some View {
        KitPaneStrip {
            Text("Project setup").font(.callout.weight(.semibold))
        } trailing: {
            Button {
                vm.closePageScreen(projectID: project.id)
            } label: {
                Label("Close", systemImage: "xmark")
            }
            .buttonStyle(.kitStrip(width: StripButton.width + Spacing.hero))
            .help("Close Project setup and show the workspace (Esc)")
        }
    }

    /// Workflow's and Board's headings; Watchman's section has its own.
    private func sectionHeading(_ section: ProjectSetupSection) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(section.title).font(.title3.weight(.semibold))
            if section == .workflow || section == .worktrees {
                Text(section == .workflow ? Self.workflowSubtitle : Self.worktreesSubtitle)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .id(section)
    }

    // MARK: Methodology

    @ViewBuilder
    private var methodologySection: some View {
        SettingsSection(title: "Agent") {
            if let state = vm.methodology[project.id] {
                VStack(alignment: .leading, spacing: Spacing.large) {
                    ForEach(WorkbenchMethodologyKey.allCases, id: \.self) { key in
                        setting(key, state: state)
                    }
                }
                if let note = state.installNote {
                    caption(note, color: Tone.warning)
                }
            } else if vm.methodologyErrors[project.id] == nil {
                ProgressView().controlSize(.small)
            }
            if let error = vm.methodologyErrors[project.id] {
                caption(error, color: Tone.error)
            }
            ProjectSetupBrowserSection(model: vm.browserSwitch(projectID: project.id))
        }
        if let state = vm.methodology[project.id] {
            SettingsSection(
                title: "Folder rules",
                footer: "The team's rules for agents in this folder, committed with the code. Your settings above win over it."
            ) {
                fileRow(state)
            }
        }
    }

    // MARK: Automations

    private var automationsSection: some View {
        AgentSettingsAutomationsSection(
            model: automations,
            workbenchID: project.id,
            folders: vm.benchFolders[project.id],
            foldersError: vm.benchFolderErrors[project.id],
            loadFolders: { [vm, id = project.id] in await vm.loadBenchFolders(projectID: id) },
            pushes: appState.automationPushCenter
        )
    }

    private func setting(_ key: WorkbenchMethodologyKey, state: WorkbenchMethodologyState) -> some View {
        let choice = state.choice(key)
        let shown = choice == WorkbenchMethodologyKey.fromFile ? state.effective[key] : choice
        return VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
                Text(key.title)
                Spacer(minLength: Spacing.medium)
                Picker(key.title, selection: Binding(
                    get: { choice },
                    set: { change(key, to: $0) }
                )) {
                    ForEach(key.choices, id: \.self) { Text(key.choiceLabel($0)).tag($0) }
                }
                .labelsHidden()
                .fixedSize()
                .controlSize(.small)
                .disabled(busy)
            }
            if let line = state.effectiveLine(key) ?? state.carriedLine(key) {
                caption(line)
            }
            if choice == WorkbenchMethodologyKey.fromFile {
                caption(key.choiceHelp(choice))
            }
            caption(key.choiceHelp(shown))
        }
        .accessibilityElement(children: .contain)
    }

    private func fileRow(_ state: WorkbenchMethodologyState) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.medium) {
                Text(".watchtower/workflow.md (team, committed)")
                Spacer(minLength: Spacing.medium)
                Button(state.fileButtonTitle) { openOrCreateFile(state) }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .disabled(busy)
            }
            if let note = state.fileNote {
                caption(note, color: Tone.warning)
            }
        }
        .accessibilityElement(children: .contain)
    }

    // MARK: Instructions

    /// Outside the methodology state: a failed methodology load must not
    /// hide the owner's instructions, which load on their own.
    private var instructionsSection: some View {
        SettingsSection(title: "Your instructions — this workbench") {
            if let state = vm.instructions[project.id] {
                instructionField(.session, title: "Session instructions",
                                 caption: "Added after your global text in every new session here.", state: state)
                instructionField(.procedure, title: "Target procedure",
                                 caption: "Added after your global procedure when a target here goes In progress.", state: state)
                Button("Preview what the agent gets…") { showPreview = true }.buttonStyle(.link)
            } else if let error = vm.instructionErrors[project.id]?[.session] {
                caption(error, color: Tone.error)
            } else {
                ProgressView().controlSize(.small)
            }
        }
    }

    private func instructionField(_ field: InstructionField, title: String, caption: String, state: OwnerInstructionsState) -> some View {
        InstructionFieldBlock(
            title: title, caption: caption, stored: state.workbench?.text(field) ?? "", limit: state.limit,
            error: vm.instructionErrors[project.id]?[field], busy: busy,
            draft: Binding(
                get: { vm.agentSettingsDrafts[project.id]?[field] },
                set: { vm.agentSettingsDrafts[project.id, default: [:]][field] = $0 }
            ),
            onSave: { body in
                run {
                    if await vm.saveInstruction(projectID: project.id, field: field, body: body) {
                        vm.agentSettingsDrafts[project.id]?[field] = nil
                    }
                }
            },
            coachPointer: coachPointer,
            globalText: state.global.text(field),
            onEditGlobal: openGlobalSettings
        )
    }

    static func coachPointerText(analyticsOn: Bool) -> String {
        analyticsOn ? "Suggestions for this workbench come from the coach." : "Turn on Analytics to get the coach's suggestions."
    }

    /// Nothing until the Analytics state is read, so an off workbench never
    /// flashes the "come from the coach" line.
    private var coachPointer: CoachPointer? {
        guard analyticsKnown else { return nil }
        return CoachPointer(text: Self.coachPointerText(analyticsOn: analyticsOn)) {
            appState.openCoachInAnalytics(workbench: project.id)
        }
    }

    private func caption(_ text: String, color: Color = .secondary) -> some View {
        Text(text)
            .font(.caption)
            .foregroundStyle(color)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func openGlobalSettings() {
        appState.settingsTab = .system
        appState.openSettingsWindow?()
    }

    private func openOrCreateFile(_ state: WorkbenchMethodologyState) {
        if state.file.present {
            NSWorkspace.shared.open(project.folderURL.appending(path: ".watchtower/workflow.md"))
        } else {
            run { await vm.createWorkflowFile(projectID: project.id) }
        }
    }

    private func change(_ key: WorkbenchMethodologyKey, to choice: String) {
        run { await vm.setMethodology(key, to: choice, projectID: project.id) }
    }

    private func run(_ work: @escaping () async -> Void) {
        guard !busy else { return }
        busy = true
        Task {
            await work()
            busy = false
        }
    }
}

/// Project setup's Board section (#2731 §4.3): the board's columns, one row
/// each, edited as the kanban's headers were (#713 AI-14 §1) — rename,
/// description, move, delete, hide — then Add a column and a refused edit.
struct ProjectSetupBoardSection: View {
    let vm: WorkbenchesViewModel
    let projectID: Int64
    @Environment(AppState.self) private var appState
    @State private var board: WorkbenchBoardViewModel?

    var body: some View {
        Group {
            if let board {
                ProjectSetupBoardColumns(board: board)
            } else {
                ProgressView().controlSize(.small)
            }
        }
        .task(id: projectID) {
            let model = WorkbenchBoardViewModel(dbPool: vm.dbPool, projectID: projectID, tower: appState.screenTower)
            model.saveColumns = { [weak vm, projectID] def in
                guard let vm else { throw WorkbenchBoardColumnsError.cliUnavailable }
                return try await vm.saveBoardColumns(def, projectID: projectID)
            }
            model.load()
            board = model
        }
    }
}

/// The Board section over a loaded board, so the design shots draw it.
struct ProjectSetupBoardColumns: View {
    let board: WorkbenchBoardViewModel

    var body: some View {
        SettingsSection(
            title: "Columns",
            footer: "Each column belongs to a status; cards move between columns on the Board."
        ) {
            ForEach(board.editorColumns) { column in
                row(column)
            }
            HStack(spacing: Spacing.small) {
                WorkbenchBoardAddColumnMenu(vm: board)
                Text("Add a column").font(.caption).foregroundStyle(.secondary)
            }
            if let message = board.columnsError {
                WorkbenchBoardColumnsRefusal(message: message) { board.columnsError = nil }
            }
        }
    }

    /// A defined column drags by its ⋮⋮ handle onto another of its status
    /// (#2731 §4.3 drag order); Move Left / Right in its menu stay as the
    /// keyboard and VoiceOver path. A status's implicit column has no order
    /// to change.
    @ViewBuilder private func row(_ column: WorkbenchBoardKanban.Column) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.compact) {
            Image(systemName: "line.3.horizontal")
                .font(.caption)
                .foregroundStyle(.tertiary)
                .opacity(column.columnID == nil ? 0 : 1)
                .accessibilityHidden(true)
            WorkbenchBoardColumnHeader(column: column, count: nil, vm: board)
        }
        .modifier(ColumnDrag(board: board, columnID: column.columnID))
    }
}

/// A column row's drag payload: tagged, so a Board card (its bare id) is
/// never taken for a column, and a column is never taken for a card.
enum BoardColumnDrag {
    private static let prefix = "watchtower-board-column:"

    static func payload(_ id: Int64) -> String { prefix + String(id) }

    static func columnID(_ payload: String) -> Int64? {
        guard payload.hasPrefix(prefix) else { return nil }
        return Int64(payload.dropFirst(prefix.count))
    }
}

/// Drag and drop of one defined column row: its tagged id as the payload, a drop
/// takes the target's place (`WorkbenchBoardViewModel.dropColumn`).
private struct ColumnDrag: ViewModifier {
    let board: WorkbenchBoardViewModel
    let columnID: Int64?

    func body(content: Content) -> some View {
        if let columnID {
            content
                .draggable(BoardColumnDrag.payload(columnID))
                .dropDestination(for: String.self) { items, _ in
                    guard let dragged = items.first.flatMap(BoardColumnDrag.columnID), dragged != columnID else {
                        return false
                    }
                    Task { await board.dropColumn(dragged, onto: columnID) }
                    return true
                }
        } else {
            content
        }
    }
}

import SwiftUI
import WatchtowerCore

/// What the tab hands to other surfaces: a run step's links.
struct AutomationsTabActions {
    /// A step's proposal → the Inbox.
    var onOpenInbox: ((Int64) -> Void)?
    /// A workbench run's step session → that session on its workbench page.
    var onOpenSession: ((_ projectID: Int64, _ sessionID: Int64) -> Void)?
    /// A workbench run's step ask → that ask's drawer on its workbench page.
    var onOpenAsk: ((_ projectID: Int64, _ askID: Int64) -> Void)?
    /// A recipe whose folder refuses the push → its workbench's Project Setup.
    var onOpenProjectSetup: ((RecipeGitStatus) -> Void)?
    /// A built-in's on/off and When fields (the feature keys and config).
    var builtin = BuiltinCardActions()
}

/// What the panel needs from `AppState`: the scopes a new automation can
/// have, the editor chats (built on `embeddedChatCenter`) and the template
/// panels (`AutomationTemplatePanels`, so an install outlives the panel).
struct AutomationEditorChatHooks {
    /// Personal first, then one per workbench (its folder as the full path).
    let scopes: [AutomationScopeChoice]
    /// The workspace directory: a personal draft's recipe goes to its
    /// `automations` folder.
    let workspaceDir: String
    /// A fresh new draft's conversation key for a scope.
    let draftContextID: (AutomationScopeChoice) -> String
    let makeNewChat: (_ contextID: String, _ scope: AutomationScopeChoice) async throws -> AutomationEditorChat?
    let makeEditChat: (Int64) async throws -> AutomationEditorChat?
    /// The open panel of a template in a scope (made on first use).
    let templatePanel: (_ name: String, _ scope: AutomationScopeChoice) -> AutomationTemplatePanelModel?
    /// **Continue** on a template: its panel, a fresh one when the last
    /// install of it in that scope finished.
    let startTemplate: (_ name: String, _ scope: AutomationScopeChoice) -> AutomationTemplatePanelModel?
}

/// The Automations tab (spec A1): a list of sections — Personal, then one
/// per workbench, drafts first — with the detail panel on the right. Every
/// flow (a card, New, a template, the editor) happens in that panel; none is
/// a sheet. State lives in the
/// `AppState`-owned `AutomationsViewModel`, `AutomationEditorCenter` and
/// template panels; only the search text is local.
struct AutomationsView: View {
    @Bindable var vm: AutomationsViewModel
    var actions = AutomationsTabActions()
    var emptyStateContext: EmptyStateContext = .neutral
    var editor: AutomationEditorCenter?
    /// The recipes' git statuses, read more often while the page is shown.
    var pushCenter: AutomationPushCenter?
    let hooks: AutomationEditorChatHooks
    /// The Reactions built-in's emoji table, edited on its card.
    var reactionDictionary: ReactionDictionaryViewModel?
    /// The feature manager is applying a change: a built-in's Turn On/Off waits.
    var isApplyingFeatures = false
    /// Background AI consent (#1886): while paused, the recipes it holds
    /// read Waiting and a notice sits above the list.
    let backgroundAI: BackgroundAIConsent.State
    /// The notice's "Allow background AI…": the one consent screen.
    let onAllowBackgroundAI: () -> Void
    /// Whether the organization's policy blocks an automation (#608).
    var policyBlocked: (Automation) -> Bool = { _ in false }

    @State private var searchText = ""
    /// The push error the owner closed; another one shows again.
    @State private var closedPushError: String?

    /// **Watch for something**: the editor chat starts on a watch recipe.
    static let watchPrefill = "Watch for "
    /// **New reaction automation**'s template (Go `templates/on-reaction.md`).
    static let reactionTemplate = "on-reaction"
    static let reactionTemplateMissing = "The reaction template is not available."

    private var workbenches: [(id: Int64, name: String)] {
        hooks.scopes.compactMap {
            if case let .workbench(id, name, _) = $0 { return (id, name) }
            return nil
        }
    }

    private var sections: [AutomationListSection] {
        AutomationListSections.make(items: vm.items, drafts: vm.draftRows, deleted: deletedRecipes,
                                    workbenches: workbenches, query: searchText)
    }

    private var deletedRecipes: [RecipeGitStatus] {
        RecipeGitPresentation.deletedRows(pushCenter.map { Array($0.statuses.values) } ?? [])
    }

    /// The deleted recipes whose card may stay open; nil until the statuses
    /// are read. One pressed on stays while its press lasts.
    private var openableDeleted: [String]? {
        guard let pushCenter, pushCenter.hasRead else { return nil }
        return deletedRecipes.map(\.path) + pushCenter.acting.sorted()
    }

    /// No automation, no draft and no deleted recipe at all.
    private var isEmpty: Bool { vm.items.isEmpty && vm.draftRows.isEmpty && deletedRecipes.isEmpty }

    var body: some View {
        PanelSplit(
            isPanelShown: true,
            width: PanelSplitWidth(key: "automations.detailWidth", range: 720...1600, ideal: 900),
            showsEdgeLine: false
        ) {
            listColumn
        } panel: {
            panel
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .detailBackground()
        .navigationTitle("Automations")
        .onAppear {
            vm.setTabVisible(true)
            pushCenter?.setPageVisible(true)
            autoSelect()
        }
        .onDisappear {
            vm.setTabVisible(false)
            pushCenter?.setPageVisible(false)
        }
        .onChange(of: vm.items.map(\.id)) { _, _ in autoSelect() }
        .onChange(of: openableDeleted) { _, _ in autoSelect() }
        .onChange(of: vm.lastError) { _, _ in
            // The list could not be read when a deleted recipe was gone.
            if case .deletedRecipe = vm.panel { autoSelect() }
        }
        .onChange(of: pushCenter?.pageError) { _, _ in closedPushError = nil }
        .onChange(of: vm.pendingConfirmID, initial: true) { _, _ in
            vm.consumePendingConfirm()
        }
        .onChange(of: vm.pendingPushRequest, initial: true) { _, _ in
            vm.consumePendingPushRequest(first: firstRow, deleted: openableDeleted)
        }
    }

    /// The first listed automation; an
    /// automation whose row is not listed (its workbench not loaded yet) is
    /// never picked. A row in an open group comes first, so a folded group
    /// opens only when every group with an automation is folded.
    private var firstRow: Int64? {
        let open = sections.lazy.filter { vm.isExpanded($0, query: searchText) }.flatMap(\.items).first
        return (open ?? sections.lazy.flatMap(\.items).first)?.id
    }

    private func autoSelect() {
        vm.autoSelect(first: firstRow, deleted: openableDeleted)
    }

    // MARK: - List

    /// Shaped like the AI Chat history and the Workbench sessions panel:
    /// a plain list of tabs on `panelSurface()`, the open row running on
    /// into the detail. No List selection, whose highlight would draw over
    /// the tab; a row selects on its own click.
    private var listColumn: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: Spacing.regular) {
                Text("Automations")
                    .font(.headline)
                Spacer()
                Button {
                    vm.showNew(AutomationNewFlow())
                } label: {
                    Image(systemName: "plus")
                }
                .buttonStyle(.kitIcon(isOn: false))
                .help("New automation")
                .accessibilityLabel("New automation")
            }
            .padding(.horizontal, Spacing.medium)
            .padding(.vertical, Spacing.regular)

            HStack(spacing: Spacing.compact) {
                Image(systemName: "magnifyingglass")
                    .foregroundStyle(.secondary)
                SearchField(text: $searchText, placeholder: "Search automations")
            }
            .padding(.horizontal, Spacing.medium)
            .padding(.bottom, Spacing.small)

            if let message = vm.lastError {
                WriteErrorBanner(message: message) { vm.lastError = nil }
                    .padding(.bottom, Spacing.regular)
            }
            if let message = pushCenter?.pageError, message != closedPushError {
                WriteErrorBanner(message: message) { closedPushError = message }
                    .padding(.bottom, Spacing.regular)
            }

            if let notice = AutomationsBackgroundAINotice.make(
                state: backgroundAI, items: vm.items, isPolicyBlocked: policyBlocked
            ) {
                AutomationsBackgroundAINoticeCard(notice: notice, onAllow: onAllowBackgroundAI)
                    .padding(.horizontal, Spacing.medium)
                    .padding(.bottom, Spacing.regular)
            }

            List {
                let now = Date()
                ForEach(sections) { section in
                    let expanded = vm.isExpanded(section, query: searchText)
                    AutomationSectionHeader(section: section, expanded: expanded) {
                        vm.toggleSection(section.id)
                    }
                    if expanded {
                        // Draft rows are keyed by their context id: a
                        // conversation id may equal an automation's id.
                        ForEach(section.drafts, id: \.contextID) { row in
                            AutomationDraftListRow(row: row, isSelected: isOpen(row), now: now) { open(row) }
                        }
                        ForEach(section.items) { item in
                            AutomationListRow(
                                item: item,
                                changes: vm.details[item.id]?.changes,
                                isSelected: vm.selectedID == item.id || isComparing(item.automation.path),
                                now: now,
                                policyBlocked: policyBlocked(item.automation),
                                backgroundAI: backgroundAI,
                                gitStatus: pushCenter?.shown(item.automation.path)
                            ) { vm.select(item.id) }
                        }
                        ForEach(section.deleted) { status in
                            DeletedRecipeListRow(
                                status: status,
                                isSelected: vm.panel == .deletedRecipe(status.path) || isComparing(status.path)
                            ) {
                                vm.showDeletedRecipe(path: status.path, workbenchID: status.workbenchID)
                            }
                        }
                    }
                }
            }
            .clearPlainList()
            .overlay {
                if sections.isEmpty, !isEmpty, !searchText.trimmingCharacters(in: .whitespaces).isEmpty {
                    Text("No automation matches “\(searchText)”.")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        // Its edge line lies under the tabs (`PanelSplit` draws none here).
        .panelSurface()
    }

    private func isOpen(_ row: AutomationDraftRow) -> Bool {
        if case let .editor(.newDraft(contextID, _, _)) = vm.panel { return contextID == row.contextID }
        return false
    }

    /// A draft row opens the editor on its chat, in the scope it was started in.
    /// A workbench draft whose workbench is not listed opens nothing: it
    /// never opens as a personal chat (ask #469).
    private func open(_ row: AutomationDraftRow) {
        let scope: AutomationScopeChoice
        if let id = row.workbenchID {
            guard let workbench = hooks.scopes.first(where: { $0.workbenchID == id }) else { return }
            scope = workbench
        } else {
            scope = .personal
        }
        vm.showEditor(.newDraft(contextID: row.contextID, scope: scope, startText: nil))
    }

    // MARK: - Panel

    @ViewBuilder private var panel: some View {
        switch vm.panel {
        case .empty:
            emptyPanel
        case let .card(id):
            VStack(alignment: .leading, spacing: 0) {
                if let failure = vm.routeFailures[id] {
                    InboxFolderSaveFailureLine(reason: failure.reason, isRetrying: vm.routeRetrying.contains(id)) {
                        Task { await vm.retryRoute(id) }
                    }
                    .padding(.horizontal, Spacing.page)
                    .padding(.vertical, Spacing.regular)
                }
                if let item = vm.items.first(where: { $0.id == id }), item.automation.isBuiltin {
                    builtinCard(item)
                } else if let item = vm.items.first(where: { $0.id == id }) {
                    AutomationCardView(
                        vm: vm,
                        item: item,
                        actions: actions,
                        workbenchName: item.automation.projectID.flatMap(workbenchName),
                        now: Date(),
                        git: gitState(item.automation.path)
                    ) { vm.showEditor(.existing(id)) }
                    .id(id)
                } else {
                    emptyPanel
                }
            }
        case let .deletedRecipe(path):
            deletedCard(path)
        case let .compare(path, _):
            comparePanel(path)
        case let .new(flow):
            AutomationNewPanel(flow: flow, scopes: hooks.scopes, templates: vm.templates,
                               templatesLoading: vm.templatesLoading) { scope, start in
                continueNew(flow, scope: scope, start: start)
            }
            .task { await vm.loadTemplates() }
        case let .template(name, scope):
            if let model = hooks.templatePanel(name, scope) {
                AutomationTemplatePanel(
                    model: model,
                    onAdjustInChat: { text in
                        vm.showEditor(.newDraft(contextID: hooks.draftContextID(scope), scope: scope, startText: text),
                                      route: vm.templateRoute(name: name, scope: scope))
                    },
                    onDone: { id in vm.templateFinished(name: name, scope: scope, firstID: id) }
                )
                .id(AutomationTemplatePanels.key(template: name, scope: scope))
            } else {
                placeholder("This template is not available any more.")
            }
        case let .editor(target):
            if let editor {
                AutomationEditorPanel(
                    target: target,
                    editor: editor,
                    vm: vm,
                    makeChat: { try await makeChat(target) },
                    scopeTitle: scopeTitle(target),
                    workspaceDir: hooks.workspaceDir,
                    composerPrefill: vm.composerPrefill,
                    turnOnBuiltin: turnOnBuiltin(target),
                    workbenchName: workbenchName,
                    confirmPushes: confirmPushes(target),
                    onSaved: { vm.showCard($0) },
                    onDiscardDraft: discardHandler(target)
                )
                .id(editorPanelID(target))
            } else {
                placeholder("The editor is not available yet.")
            }
        }
    }

    /// The panel opens its chat once, so it is made anew when a saved draft's chat replaced that one.
    private func editorPanelID(_ target: AutomationEditorTarget) -> [AnyHashable] {
        guard case let .existing(id, _) = target else { return [target] }
        return [target, vm.movedChats[id] ?? 0]
    }

    // MARK: - The recipe in git

    @ViewBuilder private func comparePanel(_ path: String) -> some View {
        if let pushCenter {
            RecipeCompareHost(pushCenter: pushCenter, path: path) {
                vm.closeCompare(path: path, first: firstRow, deleted: openableDeleted)
            }
            .id(path)
        } else {
            emptyPanel
        }
    }

    /// The row whose two versions the panel shows stays marked.
    private func isComparing(_ path: String) -> Bool {
        if case .compare(path, _) = vm.panel { true } else { false }
    }

    @ViewBuilder private func deletedCard(_ path: String) -> some View {
        if let status = deletedRecipes.first(where: { $0.path == path }) {
            let git = gitState(path)
            DeletedRecipeCard(status: status, workbenchName: workbenchName(status.workbenchID),
                              isActing: git.isActing, error: git.error, onPress: git.onPress)
                .id(path)
        } else if pushCenter?.awaitsRecipe(path) == true {
            ProgressView()
                .controlSize(.small)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
        } else {
            emptyPanel
        }
    }

    private func gitState(_ path: String) -> RecipeGitCardState {
        guard let pushCenter else { return RecipeGitCardState() }
        let status = pushCenter.shown(path)
        return RecipeGitCardState(
            status: status, isActing: pushCenter.acting.contains(path), error: pushCenter.pressError(for: path)
        ) { button in
            switch button {
            case .tryAgain: Task { await pushCenter.tryAgain(path) }
            case .restore: Task { await pushCenter.resolve(path, .restore) }
            case .projectSetup: if let status { actions.onOpenProjectSetup?(status) }
            case .compare:
                if let status { vm.showCompare(path: path, workbenchID: status.workbenchID) }
            // The card's own (the editor).
            case .edit, .review: break
            }
        }
    }

    private func confirmPushes(_ target: AutomationEditorTarget) -> Bool {
        guard case let .existing(id, _) = target,
              let path = vm.items.first(where: { $0.id == id })?.automation.path else { return false }
        return RecipeGitPresentation.confirmQueuesText(pushCenter?.shown(path))
    }

    /// A built-in's card, kept by the view model; it reads the newest row.
    private func builtinCard(_ item: AutomationListItem) -> some View {
        let automation = item.automation
        let card = vm.builtinCard(automation)
        return BuiltinAutomationCard(
            model: card,
            isApplyingFeatures: isApplyingFeatures,
            actions: actions.builtin,
            onEdit: { vm.showEditor(.existing(automation.id)) },
            onChanged: { vm.refresh(drafts: false) },
            onNewReactionAutomation: { Task { await Self.openReactionTemplate(vm: vm, hooks: hooks) } },
            reactionDictionary: reactionDictionary
        )
        .onChange(of: item, initial: true) { _, row in card.observe(row) }
        .id(automation.id)
    }

    /// **Save and Turn On** under a built-in's draft: its feature ids on,
    /// through the same path as the card's Turn On; nil for any other draft.
    private func turnOnBuiltin(_ target: AutomationEditorTarget) -> (() async -> Void)? {
        guard case let .existing(id, _) = target,
              let automation = vm.items.first(where: { $0.id == id })?.automation, automation.isBuiltin
        else { return nil }
        let card = vm.builtinCard(automation)
        let setEnabled = actions.builtin.setEnabled
        return { await card.setEnabled(true, setEnabled) }
    }

    @ViewBuilder private var emptyPanel: some View {
        if isEmpty {
            TabEmptyState(.automations, context: emptyStateContext, onTabAction: {
                vm.showNew(AutomationNewFlow())
            }, extra: { EmptyView() })
        } else {
            placeholder("Select an automation")
        }
    }

    private func placeholder(_ text: String) -> some View {
        Text(text)
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    /// **New reaction automation**: the `on-reaction` template's panel in
    /// Personal (the gallery read first when it is not yet).
    static func openReactionTemplate(vm: AutomationsViewModel, hooks: AutomationEditorChatHooks) async {
        if !vm.templates.contains(where: { $0.name == reactionTemplate }) { await vm.loadTemplates() }
        guard hooks.startTemplate(reactionTemplate, .personal) != nil else {
            vm.lastError = vm.templatesError ?? reactionTemplateMissing
            return
        }
        vm.showTemplate(name: reactionTemplate, scope: .personal)
    }

    /// **Continue** in the New panel: the editor chat on a fresh draft (the
    /// composer prefill carried; **Watch for something** prefills "Watch
    /// for "), or the template's panel — started afresh when its last
    /// install in that scope finished.
    private func continueNew(_ flow: AutomationNewFlow, scope: AutomationScopeChoice, start: AutomationStart) {
        Self.continueNew(flow, scope: scope, start: start, vm: vm, hooks: hooks)
    }

    static func continueNew(
        _ flow: AutomationNewFlow,
        scope: AutomationScopeChoice,
        start: AutomationStart,
        vm: AutomationsViewModel,
        hooks: AutomationEditorChatHooks
    ) {
        switch start {
        case .words:
            vm.showEditor(.newDraft(contextID: hooks.draftContextID(scope), scope: scope, startText: nil),
                          composerPrefill: flow.composerPrefill, route: flow.route)
        case .watch:
            vm.showEditor(.newDraft(contextID: hooks.draftContextID(scope), scope: scope, startText: nil),
                          composerPrefill: watchPrefill, route: flow.route)
        case let .template(name):
            guard hooks.startTemplate(name, scope) != nil else { return }
            vm.showTemplate(name: name, scope: scope, route: flow.route)
        }
    }

    private func makeChat(_ target: AutomationEditorTarget) async throws -> AutomationEditorChat? {
        switch target {
        case let .existing(id, _): try await hooks.makeEditChat(id)
        case let .newDraft(contextID, scope, _): try await hooks.makeNewChat(contextID, scope)
        }
    }

    private func discardHandler(_ target: AutomationEditorTarget) -> (() -> Void)? {
        guard case let .newDraft(contextID, _, _) = target else { return nil }
        return { Task { await vm.discardDraft(contextID: contextID) } }
    }

    private func workbenchName(_ id: Int64) -> String? {
        workbenches.first { $0.id == id }?.name
    }

    private func scopeTitle(_ target: AutomationEditorTarget) -> String {
        switch target {
        case let .existing(id, _):
            guard let automation = vm.items.first(where: { $0.id == id })?.automation else {
                return AutomationListSections.personalTitle
            }
            if automation.isBuiltin { return AutomationListSections.builtinTitle }
            guard automation.scope == .workbench else { return AutomationListSections.personalTitle }
            return automation.projectID.flatMap(workbenchName) ?? "Workbench"
        case let .newDraft(_, scope, _):
            if case let .workbench(_, name, _) = scope { return name }
            return AutomationListSections.personalTitle
        }
    }
}

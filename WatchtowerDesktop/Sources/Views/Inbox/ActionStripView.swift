import ChatWire
import GRDB
import SwiftUI
import WatchtowerCore
import WatchtowerInterface
import ChatUI

/// The Inbox tab's content: the folder menu and the selected folder
/// (`ActionStripActionsView`) over every kind that needs the owner — the
/// day card, messages, tracks, ideas, proposals, due reminders and
/// automation artifacts. The learned-rules
/// manager still feeds the digest/tracks/briefing/catch-up prompts
/// (`ListLearnedRulesByPipeline`) and the assistant profile editor still
/// feeds Catch-Up compose and the idea chat, so they keep their door here:
/// the root's ⋯ in the folder menu opens them in the reading pane (R7).
/// Reads `appState.actionStripViewModel` (AppState-owned so it survives
/// navigation, the `SlackAccountsViewModel` house pattern), re-`refresh()`es
/// on every appear — cross-process daemon/CLI writes don't fire
/// `ValueObservation` (see the view model's own doc comment) — and tells it
/// when the Inbox is on screen, which drives its 30 s poll.
struct ActionStripView: View {
    @Environment(AppState.self) private var appState

    var body: some View {
        Group {
            if let vm = appState.actionStripViewModel {
                ActionStripActionsView(
                    vm: vm,
                    cheatSheetRows: cheatSheetRows,
                    feature: ReactionCheatSheetView.FeatureState.from(
                        features: appState.featureManager.features,
                        lastCheck: vm.lastReactionCheck
                    ),
                    isEnabling: appState.featureManager.isApplying,
                    featureError: appState.featureManager.loadError,
                    onEnable: enableReactionCommands,
                    onOpenSettings: openReactionDictionary,
                    onOpen: open,
                    makeTuneChat: { folderID in try await appState.makeInboxTuningChat(folderID: folderID) },
                    onOpenAutomationRun: { runID in appState.openAutomationRun(runID: runID) },
                    onOpenAutomation: { id in appState.openAutomationRun(automationID: id, runID: nil) },
                    onOpenBrowserPanel: { appState.openBrowserPanel(for: $0) },
                    onCardAction: { command in Task { await appState.perform(command) } },
                    dayPane: { dayPane($0, vm: vm) },
                    ideas: appState.ideasViewModel,
                    ideaPane: { ideaPane($0, vm: vm) },
                    onOpenSaveDraft: { appState.openSaveProposalDraft($0) },
                    workbenches: appState.inboxWorkbenches,
                    onRetryBuiltin: { id in
                        Task {
                            await vm.retryBuiltinUpgrade(id) { try await appState.restartOnChain(appState.daemonControl) }
                        }
                    },
                    onReconnectSlack: { id in await appState.reconnectSlack(accountID: id) },
                    reconnectSlackWait: { appState.cardSlackSignInWait(accountID: $0) },
                    sessionHoldsCall: { appState.chatHoldsSessionCall($0) },
                    emptyState: appState.emptyStateContext,
                    onOpenConnections: { appState.openConnections() },
                    ownerKnown: appState.owner.isKnown,
                    learnedRulesDB: appState.databaseManager?.dbPool,
                    inboxRulesTower: appState.inboxSetup.rulesTower,
                    profile: appState.secretaryProfileViewModel,
                    tracks: appState.tracksViewModel,
                    trackControls: appState.customTrackControls,
                    onTurnOnApprovals: { await appState.turnOnNeedsApproval() },
                    onRunHistory: { automationID, runID in
                        appState.openAutomationRun(automationID: automationID, runID: runID)
                    },
                    onNewArtifact: { appState.newInboxArtifact() },
                    onMakeTaskFromTrack: { await appState.makeTask(fromTrack: $0) },
                    onGoToTarget: { appState.navigateToTarget($0) },
                    artifactMenu: appState.inboxArtifactMenu,
                    onReadWatchmanStatus: { await appState.watchmanCenter?.load() },
                    watchmanJournal: appState.watchmanJournal,
                    watchmanPullRequestURL: { [weak workbenches = appState.workbenchesViewModel] folder, number in
                        workbenches?.pullRequestURL(folder: folder, number: number)
                    },
                    onLoadMergeRepositories: { [weak workbenches = appState.workbenchesViewModel] merges in
                        await workbenches?.loadMergeRepositories(merges)
                    },
                    watchmanDaemon: appState.watchmanCenter?.daemon ?? .unknown,
                    watchmanLearning: appState.watchmanCenter?.lastStatus?.learningPercents ?? [:],
                    onOpenAISettings: {
                        appState.settingsTab = .system
                        appState.openSettingsWindow?()
                    },
                    backgroundAIPaused: !appState.backgroundAI.isAllowed,
                    cheatSheetRequests: appState.screenHelp.cheatSheetRequests,
                    setup: appState.inboxSetup.model,
                    showsSetup: appState.inboxSetup.showsSetup(vm.towerFeed),
                    onSetUp: { appState.openInboxByItself() },
                    onShowInbox: { appState.selectedDestination = .inbox },
                    tuneRequests: appState.inboxSetup.tuneRequests,
                    takeTuneRequest: appState.inboxSetup.takeTuneRequest
                )
                // ⌥⌘S (the Workbench menu's panel item) hides or shows the list here.
                .focusedSceneValue(\.inboxMenu, InboxMenuContext(vm: vm))
            } else {
                ProgressView()
            }
        }
        .navigationTitle("Inbox")
        .task {
            await appState.actionStripViewModel?.refresh()
            // The cheat sheet reads the dictionary through this VM, so a
            // Settings edit made while the Inbox was out of view shows up.
            appState.reactionDictionaryViewModel?.refresh()
            await appState.refreshOwner()
        }
        // The briefing and day-plan switches gate today's placeholder card.
        .onChange(of: appState.featureVisibility.disabledFeatureIDs, initial: true) { _, ids in
            appState.actionStripViewModel?.disabledFeatures = ids
        }
        .onAppear { appState.actionStripViewModel?.setOnScreen(true) }
        .onDisappear { appState.actionStripViewModel?.setOnScreen(false) }
    }

    /// The Your day card over the AppState-owned plan; nil without a CLI.
    private func dayPane(_ day: InboxDayCard, vm: ActionStripViewModel) -> InboxDayPane? {
        guard let plan = appState.dayPlanViewModel else { return nil }
        let makeTask: (BriefingTaskSource) async -> String? = { source in
            guard let briefing = day.briefing else { return nil }
            return await appState.makeTask(from: source, briefing: briefing)
        }
        return InboxDayPane(
            card: day,
            today: HomeFeedBuilder.dayString(Date(), calendar: .current),
            plan: plan,
            owner: appState.owner,
            onCommand: { command in Task { await appState.perform(command) } },
            onOpenSource: appState.openDayPlanItemSource,
            onOpenBriefingLink: appState.openBriefingLink,
            onMakeTask: makeTask,
            briefing: appState.briefingViewModel,
            emptyState: appState.emptyStateContext,
            onOpenConnections: { appState.openConnections() },
            onMade: { await vm.refresh() },
            briefingOn: vm.feed.briefingOn,
            dayPlanOn: vm.feed.dayPlanOn,
            short: vm.shortBrief(of: day.date),
            restOpen: Binding(get: { vm.isBriefRestOpen(day.date) }, set: { vm.setBriefRestOpen($0, of: day.date) }),
            onRestShown: { vm.briefRestShown(of: day.date) },
            onOpenLine: { appState.openBriefLine($0) },
            onMeetingStart: { await vm.rereadBrief() }
        )
    }

    /// The idea card over the AppState-owned ideas view model; nil before it exists.
    private func ideaPane(_ idea: Idea, vm: ActionStripViewModel) -> InboxIdeaPane? {
        guard let ideas = appState.ideasViewModel else { return nil }
        return InboxIdeaPane(
            idea: idea,
            ideas: ideas,
            allIdeas: vm.feed.ideas,
            onChange: { await vm.refresh() },
            onMadeTask: { appState.navigateToTarget($0) },
            onDeleted: { id in
                // Its Discuss chat went with it: stop a reply still streaming.
                appState.embeddedChatCenter.dropContext(type: IdeaChatSurface.contextType, id: String(id))
            }
        )
    }

    /// The live dictionary (`reaction_command_map` + `tool_trust`) through
    /// the same AppState-owned VM the Settings editor edits — one source.
    private var cheatSheetRows: [ReactionCheatSheet.Row] {
        appState.reactionDictionaryViewModel?.cheatSheetRows ?? []
    }

    /// The same Feature Manager path Settings → Features uses (`features
    /// enable` + daemon restart), minus the rest of whatever is staged there.
    /// In-flight/error state lives on the AppState-owned service, so it
    /// survives navigating away mid-enable.
    private func enableReactionCommands() {
        let manager = appState.featureManager
        Task {
            await manager.enableNow(ReactionCheatSheetView.reactionCommandsFeatureID) {
                try await appState.restartOnChain(appState.daemonControl)
            }
        }
    }

    /// A card's "Open": the row the action created, or the screen it touched.
    private func open(_ destination: AgentActionDestination) {
        appState.openAgentActionDestination(destination)
    }

    /// The dictionary is edited on the Reactions built-in's card (C3).
    private func openReactionDictionary() {
        appState.openBuiltinAutomation(BuiltinAutomationCard.reactionsID)
    }
}

/// The Inbox (Inbox redesign): the list panel on the leading side (hidden
/// from the card pane's header), then the card pane (`InboxCardPane`): the
/// Workbench's header and status bar over the selected row's card — an
/// approval alone on its card, any other card in today's reading pane, the
/// brief's History, the automation behind it, a legacy card's items
/// (`InboxLegacyListPane`: Track my threads, Idea finder, Messages), or
/// "This card is no longer in the Inbox". An empty root says so and keeps the reaction cheat
/// sheet inline while nothing in the Inbox waits on the owner (B); otherwise
/// the "?" card's "Which reactions are commands?" opens it in the card pane,
/// never among the cards (a card-shaped help block there would read as
/// something waiting on the owner).
/// Split out of `ActionStripView` so it takes plain inputs and can be tested
/// without an `AppState`.
struct ActionStripActionsView: View {
    let vm: ActionStripViewModel
    let cheatSheetRows: [ReactionCheatSheet.Row]
    let feature: ReactionCheatSheetView.FeatureState
    let isEnabling: Bool
    let featureError: String?
    let onEnable: () -> Void
    let onOpenSettings: () -> Void
    let onOpen: (AgentActionDestination) -> Void
    /// Builds the Tune panel's chat for the folder open (`AppState.makeInboxTuningChat`);
    /// nil (tests, shots) draws no Tune icon.
    var makeTuneChat: InboxTuningPanelHost.MakeChat?
    /// An automation row's label (run id) and an output card's automation
    /// line: open that automation's card with the run expanded. Nil (tests)
    /// renders them as plain text.
    var onOpenAutomationRun: ((Int64) -> Void)?
    /// The Automation segment's **Open in Automations** (an automation id); nil (tests) hides it.
    var onOpenAutomation: ((Int64) -> Void)?
    /// A `browser_signin` card's **Open the panel**; nil (tests) hides it.
    var onOpenBrowserPanel: ((AgentAction) -> Void)?
    /// A press on a card's buttons (`InboxCardCommand`).
    var onCardAction: (InboxCardCommand) -> Void = { _ in }
    /// The Your day card's pane (`ActionStripView.dayPane`); nil shows its title.
    var dayPane: ((InboxDayCard) -> InboxDayPane?)?
    /// The Idea finder's New idea and Find Ideas rows; nil leaves them out.
    var ideas: IdeasViewModel?
    /// The idea card (`ActionStripView.ideaPane`); nil shows its title.
    var ideaPane: ((Idea) -> InboxIdeaPane?)?
    /// A `save_automation` proposal's **Open Draft** (`AppState.openSaveProposalDraft`).
    var onOpenSaveDraft: (SaveAutomationCardModel) -> Void = { _ in }
    /// The workbenches a card's agent press can go to (and that name a
    /// workbench proposal's scope).
    var workbenches: [Workbench] = []
    /// A built-in notice's **Retry** (its built-in id).
    var onRetryBuiltin: ((String) -> Void)?
    /// A failed Slack send's Reconnect Slack button (`AppState.reconnectSlack`).
    var onReconnectSlack: ((Int64) async -> SlackReconnectOutcome)?
    /// Its waiting line while a card's sign-in runs (`AppState.cardSlackSignInWait`).
    var reconnectSlackWait: ((Int64) -> MacAgentActionCard.SlackSignInWait?)?
    /// `MacAgentActionCard.sessionHoldsCall` for a row (a connector call).
    var sessionHoldsCall: ((AgentAction) -> Bool)?
    /// The empty list's readiness and actions (`AppState.emptyStateContext`).
    var emptyState: EmptyStateContext = .neutral
    /// With no owner identity the daemon skips the inbox, briefing and day
    /// plan (OWNER-02), so the empty All and Day lists say why and point at
    /// Connections, as Briefings and Day Plan did.
    var onOpenConnections: () -> Void = {}
    var ownerKnown = true
    /// Learned Rules' database and Assistant Profile's view model (the ⋯ menu).
    var learnedRulesDB: DatabasePool?
    /// Learned Rules' Inbox section (`InboxSetupCenter.rulesTower`); nil draws none.
    var inboxRulesTower: (any InboxSetupTower)?
    var profile: SecretaryProfileViewModel?
    /// The track card's view model and a custom track's controls.
    var tracks: TracksViewModel?
    var trackControls: (any CustomTrackControlling)?
    /// The moment the list's times are told from; nil is now (design shots fix it).
    var now: Date?
    /// Needs approval's **Turn On** (off and stopped notes): the built-in
    /// card's own `AppState.setBuiltinEnabled(["approval-cards"], on: true)`.
    var onTurnOnApprovals: () async -> String? = { nil }
    /// Needs approval's **Run History**: the automation's card, the run open.
    var onRunHistory: (Int64, Int64?) -> Void = { _, _ in }
    /// **+ New Automation** and the empty folders' **New Automation…**: the
    /// Automations tab's New flow, the selected owner folder as its route.
    var onNewArtifact: () -> Void = {}
    /// A track row's **Make a Task** (`AppState.makeTask(fromTrack:)`): why it failed, or nil.
    var onMakeTaskFromTrack: (Track) async -> String? = { _ in nil }
    /// A track row's **Go to Target**, an idea made into a task.
    var onGoToTarget: (Int) -> Void = { _ in }
    /// The artifact ⋯ (reading pane, list rows) and Needs approval's ⋯;
    /// nil (tests, shots) draws neither.
    var artifactMenu: InboxArtifactMenuModel?
    /// Rereads `watchman status` (the daemon line) while the journal is open.
    var onReadWatchmanStatus: () async -> Void = {}
    /// The Watchman entry's journal (spec 2026-11-16 §10); nil before the database opens.
    var watchmanJournal: WatchmanJournalViewModel?
    /// A merge card's Open PR from its checkout's `origin` (#3058).
    var watchmanPullRequestURL: (_ folder: String, _ number: Int) -> URL? = { _, _ in nil }
    /// Reads the `origin` of each merge card's folder once.
    var onLoadMergeRepositories: ([WatchmanOwnerMerge]) async -> Void = { _ in }
    /// `watchman status`'s `daemon_running`.
    var watchmanDaemon: WatchmanDaemonState = .unknown
    /// `watchman status`'s learning percent of each workbench still learning.
    var watchmanLearning: [Int64: Int] = [:]
    /// The Tune panel's Open Settings (no tools): Settings → System → AI.
    var onOpenAISettings: () -> Void = {}
    /// `AppState.backgroundAI` reads paused (Home's "Background AI is paused").
    var backgroundAIPaused = false
    /// Counts the presses of "Which reactions are commands?" in the "?" card: each opens the cheat sheet in the pane.
    var cheatSheetRequests = 0
    /// The owner's Inbox setup; nil (tests, shots) draws none of its lines.
    var setup: InboxSetupViewModel?
    /// The setup takes the whole tab (`InboxSetupCenter.showsSetup`).
    var showsSetup = false
    /// **Set Up** in the "not set up yet" line.
    var onSetUp: () -> Void = {}
    /// The usual Inbox from here on: leaves the setup, and a feed that says
    /// "new" only later does not bring it.
    var onShowInbox: () -> Void = {}
    /// Counts the requests to open the setup in Tune; each is taken once.
    var tuneRequests = 0
    var takeTuneRequest: () -> Bool = { false }

    /// What the header or the "?" card opened in the reading pane, and the Idea finder's
    /// open row; settable at init so a design shot can open one.
    @State var aux: InboxAuxPane?
    @State var ideasRow: InboxIdeasRow?
    /// The Tune panel is open in the card pane's place (spec §2, §4);
    /// settable at init so a design shot can open it.
    @State var tuneOpen = false
    /// Tune shows the Inbox's setup in its chat's place.
    @State var tuneSetupOpen = false
    @State private var newIdea = InboxNewIdeaDraft()
    @Environment(\.inboxCardNavScreens) private var navScreens
    @State private var backfillRange = InboxIdeaBackfillRange(from: Date(), to: Date())
    /// Proposals whose recipe card's **Edit…** was pressed: Needs approval
    /// draws their native card, with its argument editor, in its place.
    @State private var editingActions: Set<Int64> = []
    /// The clearing whose line was closed while this view is up; before that, the stored one.
    @State private var closedClearing: Int64?

    /// The list panel's width (Inbox redesign: the Workbench's sessions panel's place and look).
    static let listPanelWidth = PanelSplitWidth(key: "inbox.listPanelWidth", range: 280...480, ideal: 340)
    @AppStorage(Self.listPanelWidth.key) private var listWidth = Self.listPanelWidth.ideal
    @State private var liveListWidth: Double?
    /// The list panel has the keyboard (`InboxListKeys`): a row click and
    /// the list's first appearance give it; a click into a field takes it away.
    @FocusState private var listHasKeyboard: Bool

    /// The strip's error line over the whole Inbox (b-01), then the list
    /// panel on the leading side (the sessions panel's surface and resize
    /// handle) and the card pane.
    var body: some View {
        VStack(spacing: 0) {
            if let message = vm.lastError {
                errorBanner(message)
            }
            if showsSetup, let setup {
                setupScreen(setup)
            } else {
                setupLines
                listAndPane
            }
        }
        // The owner picked a row or a filter (a click, Open, Reply…): the
        // card replaces what the header (or Tune) opened in the pane.
        .onChange(of: vm.ownerPicks) { _, _ in
            aux = nil
            ideasRow = nil
            tuneOpen = false
            // Home's card can land under a setup the owner has asked for since.
            if !showsSetup { onShowInbox() }
        }
        .onChange(of: cheatSheetRequests) { _, _ in
            openAux(.reactionCommands)
        }
        .onChange(of: tuneOpen) { _, isOpen in
            if isOpen { onShowInbox() } else { tuneSetupOpen = false }
        }
        .onChange(of: tuneRequests, initial: true) { _, _ in openTuneOnWords() }
        .task(id: setupRead) { if setupRead != nil { await setup?.load() } }
    }

    private var listAndPane: some View {
        HStack(spacing: 0) {
            if !vm.listPanelHidden {
                listPanel
                    .frame(width: liveListWidth ?? Self.listPanelWidth.clamped(listWidth))
                    .frame(maxHeight: .infinity)
                    .panelSurface()
                PanelResizeHandle(width: $listWidth, liveWidth: $liveListWidth, range: Self.listPanelWidth.range)
            }
            Group {
                // Tune takes the card pane's place while open; the
                // selection stays, so closing it shows the card again.
                if tuneOpen, let makeTuneChat {
                    tunePanel(makeTuneChat)
                } else {
                    inbox
                }
            }
            .frame(minWidth: PaneWidth.detailMin, maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    // MARK: - The Inbox's setup

    /// When the setup is read: as the tab or its screen opens, and when the
    /// feed says it changed. What waits is only on its screen.
    private struct SetupRead: Equatable {
        let state: String
        let freshStart: String
        let isShown: Bool
        let waiting: Int
    }

    private var setupRead: SetupRead? {
        vm.towerFeed?.setup.map {
            SetupRead(state: $0.state, freshStart: $0.freshStart, isShown: showsSetup, waiting: showsSetup ? $0.waiting : 0)
        }
    }

    /// A chat has added words: Tune shows them in the setup's field. One that
    /// is open already just has them.
    private func openTuneOnWords() {
        guard let setup, makeTuneChat != nil, takeTuneRequest() else { return }
        guard !(tuneOpen && tuneSetupOpen && setup.screen == .words) else { return }
        Task {
            // The setup takes the chat's field away.
            ComposedText.commit()
            (tuneOpen, tuneSetupOpen) = (true, true)
            await setup.openWords()
        }
    }

    /// The setup over the whole tab, the feed's line and the approvals above it.
    @ViewBuilder
    private func setupScreen(_ setup: InboxSetupViewModel) -> some View {
        if let status = vm.feedStatus(now: now ?? Date()) {
            InboxFeedStatusLine(status: status) { Task { await vm.retryFeed() } }
        }
        InboxSetupView(model: setup, place: .first, approvals: vm.switcherCounts.needsApproval, onOpenApprovals: {
            vm.setListFilter(.needsApproval)
            onShowInbox()
        }, notice: clearing, onSaved: setupSaved)
    }

    /// On top of the usual Inbox: "not set up yet", then the clearing.
    @ViewBuilder
    private var setupLines: some View {
        if let setup, !setup.isDone, vm.towerFeed?.setup?.isNew == true {
            InboxSetupLine(text: InboxSetupLine.notSetUp, button: "Set Up", isBar: true, onPress: onSetUp)
        }
        if let clearing {
            InboxFreshStartLine(notice: clearing, isBar: true, onClose: closeClearing)
        }
    }

    private var clearing: InboxFreshStartNotice? {
        guard setup != nil, let state = vm.towerFeed?.setup else { return nil }
        return .line(setup: state, closedAt: closedClearing ?? InboxFreshStartClosed.at(dbPath: vm.databasePool.path))
    }

    private func closeClearing() {
        guard let closes = clearing?.closes else { return }
        InboxFreshStartClosed.close(closes, dbPath: vm.databasePool.path)
        closedClearing = closes
    }

    /// Looks Right, here or in Tune, or Just show what waits for me went
    /// through. The setup may have been open in Tune under the one here.
    private func setupSaved() {
        tuneSetupOpen = false
        closeClearing()
        vm.feedLoader?.reload()
    }

    /// The list panel, with its keys (`InboxListKeys`: ↑/↓, ⌘↩, Space)
    /// while it has the keyboard.
    private var listPanel: some View {
        InboxListPanel(
            vm: vm, now: now, onNewAutomation: onNewArtifact, onOpenAux: openAux,
            onCardAction: onCardAction,
            onApprovalsNote: { Task { await vm.pressApprovalsNote(turnOn: onTurnOnApprovals, runHistory: onRunHistory) } },
            onRowClick: { listHasKeyboard = true },
            artifactMenu: artifactMenu)
        .focusable()
        .focused($listHasKeyboard)
        .focusEffectDisabled()
        .onKeyPress(phases: [.down, .repeat]) { press in
            guard let key = InboxListKeys.key(press.key, modifiers: press.modifiers, isRepeat: press.phase == .repeat),
                  InboxListKeys(vm: vm).press(key) != nil else { return .ignored }
            return .handled
        }
        .onAppear {
            // Only the first time: a later entry may open a composer that keeps the keyboard.
            guard !vm.listTookKeyboard else { return }
            vm.listTookKeyboard = true
            listHasKeyboard = true
        }
    }

    /// The Tune panel (spec §4) on the session view's dark surface, for the
    /// folder open when it opened.
    private func tunePanel(_ make: @escaping InboxTuningPanelHost.MakeChat) -> some View {
        InboxTuningPanelHost(folderID: vm.folderMenu.selectedFolderID, makeChat: make, vm: vm,
                             onClose: { tuneOpen = false }, onOpenSaveDraft: onOpenSaveDraft,
                             onOpenSettings: onOpenAISettings,
                             sharedCardHooks: .init(onOpen: onOpen, onReconnectSlack: onReconnectSlack,
                                                    reconnectSlackWait: reconnectSlackWait),
                             setup: setup, isSetupOpen: $tuneSetupOpen, onSetupSaved: setupSaved)
            .detailBackground()
    }

    private var inbox: some View {
        InboxCardPane(vm: vm, title: paneTitle, showsStatusBar: aux == nil && (vm.selectedCard != nil || vm.selectedCardGone),
                      showsCardControls: aux == nil,
                      tune: makeTuneChat == nil ? nil : (isOpen: tuneOpen, toggle: { tuneOpen.toggle() }),
                      onCardAction: onCardAction, statusExtra: statusExtra) {
            VStack(spacing: 0) {
                // The feed's line (mockup §7): over the kept list, or alone before
                // the first list, where "Loading the Inbox…" stands in for it.
                if let status = vm.feedStatus(now: now ?? Date()) {
                    InboxFeedStatusLine(status: status) { Task { await vm.retryFeed() } }
                    if vm.towerFeed == nil, aux == nil {
                        Spacer(minLength: 0)
                    }
                }
                // What the header or the "?" card opened needs no list.
                if aux != nil || vm.towerFeed != nil || vm.feedLoader == nil {
                    feedContent
                }
            }
        }
        .environment(\.inboxShownPrimaries, vm)
        .confirmationDialog(deleteTitle, isPresented: deleteConfirming,
                            presenting: artifactMenu?.pendingDelete) { pending in
            Button("Delete", role: .destructive) {
                guard let artifactMenu else { return }
                Task { await artifactMenu.confirmDelete(pending) }
            }
            Button("Cancel", role: .cancel) { artifactMenu?.cancelDelete() }
        } message: { _ in
            Text("This removes the recipe file with its runs, state and outputs.")
        }
    }

    /// The card pane's body: Idea finder's open New idea or Find Ideas row,
    /// then the shown card.
    @ViewBuilder
    private var feedContent: some View {
        if aux == nil, vm.legacyList == .ideas, let ideas, let ideasRow {
            self.ideasRow(ideasRow, ideas: ideas)
                .padding(.horizontal, Spacing.medium)
                .padding(.vertical, Spacing.regular)
        }
        content
    }

    /// The header's title: the shown card's (the gone card's as it was
    /// listed, if it was), else the list's.
    private var paneTitle: String {
        if aux == nil, vm.selectedCardGone, let last = vm.lastSelectedEntry { return last.title }
        if aux == nil, let entry = vm.paneEntry { return entry.title }
        return vm.listModel?.title ?? vm.folderMenu.tree.root.title
    }

    /// Idea finder's New Idea and Mining… at the status bar's trailing edge.
    private var statusExtra: AnyView? {
        guard aux == nil, vm.legacyList == .ideas, let ideas else { return nil }
        return AnyView(InboxIdeasHeader(isMining: ideas.isBackfilling,
                                        row: Binding(get: { ideasRow }, set: openIdeasRow)))
    }

    // MARK: - The ⋯ menus

    /// The artifact ⋯'s Delete…, behind the Automations tab's own confirmation.
    private var deleteConfirming: Binding<Bool> {
        Binding(get: { artifactMenu?.pendingDelete != nil }, set: { shown in
            if !shown { artifactMenu?.cancelDelete() }
        })
    }

    private var deleteTitle: String {
        "Delete “\(artifactMenu?.pendingDelete?.name ?? "")”?"
    }

    /// `card`'s ⋯ in the reading pane.
    private func artifactMenuState(_ card: AutomationOutputCard) -> InboxArtifactMenuState? {
        guard let artifactMenu else { return nil }
        return InboxArtifactMenuState(
            entries: artifactMenu.content(for: card).entries,
            isDisabled: artifactMenu.isDisabled(card),
            isWorking: artifactMenu.isWorking(card),
            error: artifactMenu.headerErrors[card.id]
        ) { command in Task { await artifactMenu.perform(command, on: card) } }
    }

    /// The empty Inbox keeps the cheat sheet inline while nothing in it
    /// waits (every folder's count is 0).
    private var showsInlineCheatSheet: Bool {
        vm.hasRead && vm.legacyList == nil && aux == nil && vm.listEntries.isEmpty && vm.listFilter == .all
            && vm.folderMenu.snapshot.counts.values.allSatisfy { $0 == 0 }
    }

    /// The card pane's body: what the list's header or the "?" card opened,
    /// the first read's failure or spinner, the gone card, the shown segment (Automation,
    /// History; a past day or its "Nothing for this day."), a legacy card's
    /// items, the selected card, or the empty Inbox's state.
    @ViewBuilder
    private var content: some View {
        if let aux {
            auxPane(aux)
        } else if !vm.hasRead, let reason = vm.firstReadError {
            // The first read failed: say so, never a spinner that never ends.
            Self.firstReadFailure(reason) { Task { await vm.refresh() } }
        } else if !vm.hasRead {
            // Nothing read yet: no "empty" or cheat sheet for a moment.
            ProgressView()
                .controlSize(.small)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .accessibilityIdentifier("inbox.loading")
        } else if vm.selectedCardGone {
            InboxCardGoneView(listHidden: vm.listPanelHidden) { vm.listPanelHidden = false }
        } else if let card = vm.selectedCard, vm.shownSegment == .automation, let automation = card.automation {
            InboxAutomationSegment(automation: automation, onOpen: onOpenAutomation.map { open in { open(automation.id) } })
        } else if let card = vm.selectedCard, vm.shownSegment == .history {
            InboxBriefHistoryList(
                history: card.legacy?.history ?? [], hasOlder: card.legacy?.historyMore ?? false,
                isPaged: vm.historyBefore != nil,
                onOpen: { date in Task { await vm.openHistoryDay(date) } },
                onOlder: { Task { await vm.loadOlderHistory() } },
                onNewest: { Task { await vm.loadNewestHistory() } })
        } else if let reason = vm.dayReadFailure {
            InboxDayReadFailure(reason: reason) { Task { await vm.retryDayRead() } }
        } else if vm.historyDayMissing {
            InboxNothingForThisDay { Task { await vm.closeHistoryDay() } }
        } else if let day = vm.shownPastDayEntry {
            readingPane(day)
        } else if let list = vm.legacyList {
            legacyPane(list)
        } else if let entry = vm.selectedCardEntry {
            cardPane(entry)
        } else if vm.listEntries.isEmpty {
            emptyPane
        } else {
            readingPane(nil)
        }
    }

    /// The selected card: an approval alone on its card (as Needs approval's
    /// stack drew each), anything else in today's reading pane.
    @ViewBuilder
    private func cardPane(_ entry: InboxFolderEntry) -> some View {
        switch entry {
        case .approval, .builtinNotice:
            ScrollView {
                groupedApprovalCard(entry)
                    .padding(Spacing.page)
                    .frame(maxWidth: .infinity, alignment: .topLeading)
            }
        default:
            readingPane(entry)
        }
    }

    /// The empty list's card pane: the filter's empty state, then why the
    /// Inbox is empty without an owner (OWNER-02) and the reaction cheat
    /// sheet while nothing waits.
    private var emptyPane: some View {
        let folder = vm.folderMenu.tree.folder(vm.folderMenu.selectedFolderID) ?? vm.folderMenu.tree.root
        return ScrollView {
            TabEmptyState(copyKey: Self.emptyCopyKey(vm.listFilter), folderTitle: folder.title, context: emptyState,
                          onTabAction: onNewArtifact) {
                rootEmptyExtra
            }
            .padding(.top, Spacing.wide)
            .frame(maxWidth: .infinity)
        }
        .accessibilityIdentifier(showsInlineCheatSheet ? "actionStrip.cheatSheet" : "inbox.emptyFolder")
    }

    /// The empty list's words by its filter: Waiting for me is Messages'
    /// "No messages waiting", never "Your Inbox is empty".
    static func emptyCopyKey(_ filter: InboxListFilter) -> String {
        switch filter {
        case .all: InboxFolderListContent(folderKind: .root, folderTitle: "", rows: [], selection: nil).emptyCopyKey
        case .needsApproval:
            InboxFolderListContent(folderKind: .approvals, folderTitle: "", rows: [], selection: nil).emptyCopyKey
        case .folder: InboxFolderListContent(folderKind: .owner, folderTitle: "", rows: [], selection: nil).emptyCopyKey
        case .waitingForMe: InboxLegacyList.messages.emptyCopyKey
        }
    }

    /// Under the empty list: why it is empty without an owner (OWNER-02),
    /// and the reaction cheat sheet while nothing in the Inbox waits.
    @ViewBuilder
    private var rootEmptyExtra: some View {
        if vm.listFilter == .all {
            if !ownerKnown {
                NoOwnerEmptyState(openConnections: onOpenConnections)
            }
            if showsInlineCheatSheet {
                cheatSheet.frame(maxWidth: .infinity)
            }
        }
    }

    /// The entry's pane: an artifact (with its ⋯) or a day card in today's reading pane.
    @ViewBuilder
    private func readingPane(_ entry: InboxFolderEntry?) -> some View {
        switch entry {
        case let .artifact(card)?:
            pane(.output(card), menu: artifactMenuState(card))
                .task(id: card.automationID) { await artifactMenu?.prepare(card) }
        case let .legacyDay(card)?: pane(.day(card))
        case let .brief(action)?: pane(.proposal(action))
        case let .approval(item)?: pane(Self.listItem(item))
        case let .builtinNotice(notice)?: pane(.builtinNotice(notice))
        case let .message(row)?: pane(.message(row))
        case .watchman?:
            if let watchmanJournal {
                WatchmanJournalView(model: watchmanJournal, readStatus: onReadWatchmanStatus,
                                    pullRequestURL: watchmanPullRequestURL,
                                    loadRepositories: onLoadMergeRepositories)
                    .onChange(of: watchmanDaemon, initial: true) { _, daemon in
                        watchmanJournal.daemon = daemon
                    }
                    .onChange(of: watchmanLearning, initial: true) { _, learning in
                        watchmanJournal.learningPercents = learning
                    }
                    .onChange(of: backgroundAIPaused, initial: true) { _, paused in
                        watchmanJournal.backgroundAIPaused = paused
                    }
            } else {
                pane(nil)
            }
        case .legacyTracks?, .legacyIdeas?, .legacyMessages?, nil: pane(nil)
        }
    }

    /// An approval as today's card: the recipe's card when it is current, else native.
    private static func listItem(_ item: NeedsApprovalItem) -> InboxListItem {
        if let recipe = item.recipe { return .output(recipe) }
        switch item.record {
        case let .action(action): return .proposal(action)
        case let .reminder(reminder): return .reminder(reminder)
        }
    }

    /// Today's reading pane over one card, its presses on the strip's writes.
    /// The reading pane for `item`; `inApprovals` draws it as one card of
    /// Needs approval's stack (`InboxReadingPane.stackedInApprovals()`).
    private func pane(
        _ item: InboxListItem?, inApprovals: Bool = false, menu: InboxArtifactMenuState? = nil
    ) -> some View {
        let now = now ?? Date()
        let pane = InboxReadingPane(
            item: item,
            navScreens: navScreens,
            targets: vm.targetButtons(now: now),
            now: now,
            isWriting: item.map { vm.isWriting($0.id) } ?? false,
            onCommand: onCardAction,
            onOpenAutomationRun: onOpenAutomationRun,
            onDone: { item.map { done($0.id) } },
            onDismiss: { item.map { dismiss($0.id) } },
            onSnooze: { duration in item.map { snooze($0.id, duration) } },
            proposalCard: card,
            saveProposal: saveProposal,
            onRetryBuiltin: onRetryBuiltin,
            workbenches: workbenches,
            artifactPeople: vm.feed.artifactPeople,
            dayCard: { card in
                if let pane = dayPane?(card) {
                    pane
                } else {
                    InboxCardPlaceholder(day: card)
                }
            },
            trackCard: { track in InboxCardColumn { InboxCardPlaceholder(track: track, now: now) } },
            ideaCard: { InboxCardPlaceholder(idea: $0).padding(Spacing.page) }
        )
        let handler = rowHandler(replyHost: InboxRefHooks.replyHost(item))
        let refHooks = refHooks(handler, cardID: InboxRefHooks.cardID(item))
        let withHooks = pane
            .refHooks(refHooks.hooks)
            .messageReply({ refHooks.messageReply($0) }, onPress: Self.messageReplyPress(handler))
            .withArtifactMenu(menu)
        return inApprovals ? withHooks.stackedInApprovals() : withHooks
    }

    // MARK: - Native row actions

    /// The native actions on an artifact's rows with a `ref`.
    private func refHooks(_ handler: InboxRowActionHandler, cardID: Int64? = nil) -> InboxRefHooks {
        // Labeled: with several closures a trailing one would be ambiguous.
        // swiftlint:disable trailing_closure
        InboxRefHooks(vm: vm, navScreens: navScreens, workbenches: workbenches, cardID: cardID,
                      sessionHoldsCall: { sessionHoldsCall?($0) ?? false }, ideasAvailable: ideas != nil,
                      onCommand: onCardAction,
                      onPress: { ref, press in Self.dispatch(press, on: ref, handler) })
        // swiftlint:enable trailing_closure
    }

    /// A message card's Reply presses, by `inbox_items` id.
    private static func messageReplyPress(_ handler: InboxRowActionHandler) -> (Int, InboxRowPress) -> Void {
        { id, press in dispatch(press, on: InboxRef(kind: .inboxItem, id: Int64(id)), handler) }
    }

    /// The Reply composer's own presses at once (keystrokes keep their
    /// order); every other press in a task.
    private static func dispatch(_ press: InboxRowPress, on ref: InboxRef, _ handler: InboxRowActionHandler) {
        guard !handler.pressNow(press, on: ref) else { return }
        Task { await handler.press(press, on: ref) }
    }

    private func rowHandler(replyHost: String) -> InboxRowActionHandler {
        InboxRowActionHandler(
            vm: vm,
            ideas: ideas,
            onCommand: onCardAction,
            onMakeTaskFromTrack: onMakeTaskFromTrack,
            onGoToTarget: onGoToTarget,
            onIdeaMadeTask: onGoToTarget,
            onEditAction: { editingActions.insert($0) },
            onOpenSaveDraft: onOpenSaveDraft,
            sessionHoldsCall: { sessionHoldsCall?($0) ?? false },
            navScreens: navScreens,
            now: { now ?? Date() },
            replyHost: replyHost
        )
    }

    private func done(_ id: InboxSelection) {
        Task {
            switch id {
            case .output(let output): await vm.markOutputDone(output)
            case .reminder(let reminder): await vm.markReminderDone(reminder)
            case .message(let message): await vm.messageDone(message)
            case .proposal, .day, .track, .idea, .builtinNotice: break
            }
        }
    }

    /// An output's Dismiss, a folded message's Hide.
    private func dismiss(_ id: InboxSelection) {
        Task {
            switch id {
            case .output(let output): await vm.dismissOutput(output)
            case .message(let message): await vm.hideMessage(message)
            case .proposal, .reminder, .day, .track, .idea, .builtinNotice: break
            }
        }
    }

    /// A reminder's Snooze 1h; a folded message for its chosen duration.
    private func snooze(_ id: InboxSelection, _ duration: String) {
        if case .message(let message) = id {
            Task { await vm.snoozeMessage(message, duration: duration) }
            return
        }
        guard case .reminder(let reminder) = id, duration == "1h" else { return }
        let until = ISO8601DateFormatter().string(from: Date().addingTimeInterval(3600))
        Task { await vm.snoozeReminder(reminder, until: until) }
    }

    // MARK: - Needs approval

    /// One Needs approval card: a native proposal is today's card; a
    /// reminder, a notice and the recipe's card are today's reading pane on
    /// a card fill.
    @ViewBuilder
    private func approvalCard(_ entry: InboxFolderEntry) -> some View {
        switch entry {
        case let .approval(item) where item.recipe == nil || isEditing(item):
            if case let .action(action) = item.record {
                if action.tool == SaveAutomationCardModel.tool, action.isPending {
                    saveProposal(action)
                } else {
                    card(action)
                }
            } else {
                filled(Self.listItem(item))
            }
        case let .approval(item):
            // The recipe's card: no Done/Dismiss (they would close the
            // artifact, not the approval); its row's native actions act on it.
            filled(Self.listItem(item))
        case let .builtinNotice(notice):
            filled(.builtinNotice(notice))
        case .artifact, .brief, .legacyDay, .legacyTracks, .legacyIdeas, .legacyMessages, .watchman, .message:
            EmptyView()
        }
    }

    /// An approval of an external agent's group (`watchtower mcp --targets`)
    /// under its group's header with Approve all; any other entry alone.
    @ViewBuilder
    private func groupedApprovalCard(_ entry: InboxFolderEntry) -> some View {
        if case let .approval(item) = entry, case let .action(action) = item.record,
           let header = vm.approvalGroupHeader(for: action.id) {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                let isApproving = vm.approveAllState.running.contains(header.key)
                InboxApprovalGroupHeaderView(header: header, isApproving: isApproving) {
                    Task { await vm.approveAll(header) }
                }
                if let reason = header.rowError(for: action.id) {
                    // Approve all could not approve this one: why, above
                    // its own Approve.
                    Label(reason, systemImage: "exclamationmark.triangle")
                        .font(.caption)
                        .foregroundStyle(Tone.error)
                        .accessibilityIdentifier("inbox.approvalGroupRowError")
                }
                approvalCard(entry)
            }
        } else {
            approvalCard(entry)
        }
    }

    /// **Edit…** was pressed on this proposal's recipe card.
    private func isEditing(_ item: NeedsApprovalItem) -> Bool {
        guard case let .action(action) = item.record else { return false }
        return editingActions.contains(action.id)
    }

    private func filled(_ item: InboxListItem) -> some View {
        pane(item, inApprovals: true)
            .padding(Spacing.medium)
            .frame(maxWidth: .infinity, alignment: .leading)
            .card()
    }

    // MARK: - A legacy list

    /// A legacy card's items in the card pane, an item opening in their place (P6).
    private func legacyPane(_ list: InboxLegacyList) -> some View {
        // The Messages entry's card has Reply while it stands in for Waiting for me.
        let handler = rowHandler(replyHost: InboxRefHooks.replyHost(nil))
        let refHooks = refHooks(handler)
        return InboxLegacyListPane(
            vm: vm,
            proposalCard: card,
            saveProposal: saveProposal,
            workbenches: workbenches,
            onRetryBuiltin: onRetryBuiltin,
            onCardAction: onCardAction,
            dayPane: dayPane,
            ideaPane: ideaPane.map { make in
                { idea in
                    // One prominent action: the open New idea row's Create.
                    make(idea).map { pane in
                        var pane = pane
                        pane.approveIsPrimary = !(list == .ideas && ideasRow == .newIdea)
                        return pane
                    }
                }
            },
            onOpenAutomationRun: onOpenAutomationRun,
            now: now,
            tracks: tracks,
            trackControls: trackControls
        ) {
            TabEmptyState(copyKey: list.emptyCopyKey, context: emptyState)
                .accessibilityIdentifier("inbox.emptyLegacyList")
        }
        .messageReply({ refHooks.messageReply($0) }, onPress: Self.messageReplyPress(handler))
    }

    // MARK: - The panes the header and the menu open

    private func auxPane(_ pane: InboxAuxPane) -> some View {
        InboxAuxPaneView(pane: pane, cheatSheet: cheatSheet, learnedRulesDB: learnedRulesDB,
                         inboxRulesTower: inboxRulesTower, setup: setup, profile: profile) { aux = nil }
    }

    /// The reaction cheat sheet with the feature's enable/status line.
    private var cheatSheet: ReactionCheatSheetView {
        ReactionCheatSheetView(
            rows: cheatSheetRows,
            feature: feature,
            isEnabling: isEnabling,
            error: featureError,
            onEnable: onEnable,
            onOpenSettings: onOpenSettings
        )
    }

    /// Opens (or closes, nil) the Idea finder's row; Find Ideas starts from
    /// the range that is mining, or the last two weeks.
    private func openIdeasRow(_ row: InboxIdeasRow?) {
        if row == .findIdeas, ideasRow != .findIdeas, let ideas {
            backfillRange = .initial(ideas)
        }
        ideasRow = row
    }

    @ViewBuilder
    private func ideasRow(_ row: InboxIdeasRow, ideas: IdeasViewModel) -> some View {
        switch row {
        case .newIdea:
            InboxNewIdeaRow(ideas: ideas, draft: $newIdea, onCreated: { id in
                ideasRow = nil
                await vm.open(folder: nil, select: .card(.idea(id)))
            }, onCancel: { ideasRow = nil })
        case .findIdeas:
            InboxIdeaBackfillRow(ideas: ideas, range: $backfillRange) { ideasRow = nil }
        }
    }

    /// The menu's and the "?" card's pane opens in the reading pane in place of the selected card.
    private func openAux(_ pane: InboxAuxPane) {
        onShowInbox()
        aux = pane
        // It shows in the card pane, which Tune would cover.
        tuneOpen = false
        Task { await vm.select(nil) }
    }

    private func card(_ action: AgentAction) -> MacAgentActionCard {
        // An Inbox target button's newest proposal: the button's state, so a
        // stuck row (Needs approval keeps approved and executing rows on their
        // native card) offers Try again (apply, or apply --force on the same row).
        let targetState = vm.targetButton(forApproval: action).map {
            TargetButtonStateResolver.state($0, now: now ?? Date())
        }
        return MacAgentActionCard(
            action: action,
            inFlight: vm.actionFeed.inFlight.contains(action.id),
            onApprove: { Task { await vm.approve(action.id, shownArgs: action.argsJSON) } },
            onReject: { Task { await vm.reject(action.id) } },
            onRetry: {
                Task {
                    if targetState != nil { await vm.tryAgainTarget(action.id) } else { await vm.retry(action.id) }
                }
            },
            gestureError: vm.actionFeed.rowErrors[action.id],
            onOpen: onOpen,
            onApproveEdited: { patch in Task { await vm.approve(action.id, shownArgs: action.argsJSON, patch: patch) } },
            onApproveAlways: { Task { await vm.approveAlways(action.id, shownArgs: action.argsJSON) } },
            onOpenBrowserPanel: onOpenBrowserPanel,
            workbenchName: { [names = vm.workbenchNames] in names[$0] },
            onReconnectSlack: onReconnectSlack,
            reconnectSlackWait: reconnectSlackWait,
            contextLabel: vm.actionLabels[action.id],
            onOpenContext: openContext(action),
            onDismiss: { Task { await vm.dismiss(action.id) } },
            sessionHoldsCall: sessionHoldsCall?(action) ?? false,
            targetButtonState: targetState,
            // The pane offers what the row's step says (Task 6's `failedStep`).
            offersRetry: !vm.isSupersededButtonRow(action) && vm.paneOffersRetry(action.id)
        )
    }

    private func saveProposal(_ action: AgentAction) -> SaveAutomationProposalPane {
        SaveAutomationProposalPane(
            action: action,
            approval: vm.feedApproval(action.id),
            contextLabel: vm.actionLabels[action.id],
            inFlight: vm.actionFeed.inFlight.contains(action.id),
            gestureError: vm.actionFeed.rowErrors[action.id]?.message,
            onOpenDraft: { onOpenSaveDraft($0) },
            onReject: { Task { await vm.reject(action.id) } }
        )
    }

    /// Only a row whose label names a run gets a clickable label.
    private func openContext(_ action: AgentAction) -> (() -> Void)? {
        guard let onOpenAutomationRun, let runID = ActionStripViewModel.automationRunID(action) else { return nil }
        return { onOpenAutomationRun(runID) }
    }

    /// The Inbox when its first read failed: the reason and Try Again.
    static func firstReadFailure(_ reason: String, onTryAgain: @escaping () -> Void) -> some View {
        FeatureEmptyState(
            copy: EmptyStateCopy(
                icon: "exclamationmark.triangle", title: "The Inbox could not be read", landsHere: reason,
                feature: nil, primaryAction: .tabAction(label: "Try Again")),
            readiness: nil, syncLine: nil, turnOnError: nil, isTurningOn: false,
            onAction: { _ in onTryAgain() },
            extra: { EmptyView() }
        )
        .accessibilityIdentifier("inbox.readFailed")
    }

    /// The `IdeasView` house pattern: a write failure
    /// otherwise vanishes into `vm.lastError` with nothing rendering it.
    private func errorBanner(_ message: String) -> some View {
        HStack(spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill")
                .foregroundStyle(.orange)
            Text(message)
                .font(.callout)
                .textSelection(.enabled)
            Spacer()
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
        .background(Color.orange.opacity(0.12))
    }
}

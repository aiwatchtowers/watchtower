import ChatUI
import ChatWire
import SwiftUI
import WatchtowerCore

/// The Inbox's Tune panel (Inbox redesign spec §4, mockup `final.html` §4):
/// the Analytics tuning panel's pieces — its title row, empty state with
/// the figures and starters, the quiet tool lines and the composer — over
/// an `InboxTuningChat`, with the conversation's proposals as cards under
/// the reply that filed them.
///
/// A proposal of a tool the Tune chat shares with the main chat (spec 2026-12-03 §1) draws the shared
/// `MacAgentActionCard`; only the chat's own tools (`InboxTuningCard.ownTools`) draw `InboxTuningProposalCard`.
///
/// Every decision is the Inbox's own (STRIP-03): Accept on a route is
/// `ActionStripViewModel.approve` pinned to the args the card drew, Decline
/// is `reject`, a failed row's Retry is `retry` where the tool may run again
/// and Dismiss is `dismiss` for a NoRetry route. A pending `save_automation`
/// is never approved here (STRIP-01/03): its one press, Open Draft, is the
/// Inbox's Open Draft (`AppState.openSaveProposalDraft`), the recipe is
/// read and saved in the automation editor. The same rows wait in Needs
/// approval.
struct InboxTuningPanel: View {
    /// The Inbox's hooks for a shared tool's card (`sharedCard`), as Needs approval's card gets them: the in-app Open
    /// of an applied row, and Reconnect Slack for a send whose token lacks the grant. Nil members hide the buttons.
    struct SharedCardHooks {
        var onOpen: ((AgentActionDestination) -> Void)?
        var onReconnectSlack: ((Int64) async -> SlackReconnectOutcome)?
        var reconnectSlackWait: ((Int64) -> MacAgentActionCard.SlackSignInWait?)?
    }

    let chat: InboxTuningChat
    let vm: ActionStripViewModel
    let onClose: () -> Void
    /// A save proposal's **Open Draft**: the Inbox's own
    /// (`AppState.openSaveProposalDraft`).
    var onOpenSaveDraft: (SaveAutomationCardModel) -> Void = { _ in }
    var onOpenSettings: () -> Void = {}
    var sharedCardHooks = SharedCardHooks()
    var catalog: AIModelCatalog = .shared
    /// The Inbox's setup, for its row under the title; nil draws none.
    var setup: InboxSetupViewModel?
    /// The row's Edit or Set Up.
    var onOpenSetup: () -> Void = {}
    /// The artifact a reply's card opened, in the embedded chats' sheet.
    @State private var artifact: ChatArtifactContent?
    @State private var isInSight = true
    @Environment(AppState.self) private var appState: AppState?

    private var engine: EmbeddedChatEngine { chat.engine }
    private var toolsState: InboxTuningToolsState { .of(toolsAvailable: chat.toolsAvailable, catalog: catalog) }
    private var isEmpty: Bool { engine.messages.isEmpty && !engine.isQueued }

    var body: some View {
        VStack(spacing: 0) {
            InboxTuningTitleRow(title: InboxTuningTexts.title, newChatTitle: InboxTuningTexts.newChat,
                                recent: chat.recent, conversationID: chat.conversationID,
                                onSwitch: { chat.switchTo($0) }, onNew: { Task { await chat.startNew() } },
                                onClose: onClose, leading: listToggle)
            if let setup { InboxTuneSetupRow(model: setup, onOpen: onOpenSetup) }
            Divider()
            ChatUI.ChatFeedView(messages: feed.messages, context: feedContext, reader: engine.readerSignals)
                .feedInSight($isInSight)
            if !isEmpty, toolsState == .off { noToolsCard.padding(.horizontal, Spacing.medium) }
            if let error = chat.loadError {
                Label(error, systemImage: "exclamationmark.triangle")
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, Spacing.medium)
                    .padding(.bottom, Spacing.compact)
            }
            EmbeddedChatComposer(engine: engine, placeholder: InboxTuningTexts.placeholder, density: .compact,
                                 onEscape: onClose)
        }
        .embeddedArtifactSheet($artifact)
        .macChatStyle(hooks: .app, look: .embedded)
        .task(id: ObjectIdentifier(chat)) { await chat.refreshCards() }
    }

    /// The list panel's toggle, where the card pane's header has it.
    private var listToggle: some View {
        Button { vm.listPanelHidden.toggle() } label: { Image(systemName: "sidebar.leading") }
            .buttonStyle(.kitIcon(isOn: false))
            .help(vm.listPanelHidden ? "Show List Panel (⌥⌘S)" : "Hide List Panel (⌥⌘S)")
            .accessibilityLabel(vm.listPanelHidden ? "Show List Panel" : "Hide List Panel")
    }

    private var noToolsCard: InboxTuningNoToolsCard {
        InboxTuningNoToolsCard(headline: InboxTuningChatSurface.unavailableHelp(catalog: catalog),
                               onOpenSettings: onOpenSettings)
    }

    // MARK: - Feed

    /// The chat's rows through ChatUI's feed, each reply followed by the
    /// proposals its turn filed.
    private var feed: EmbeddedChatFeed<AnyView> {
        let byTurn = chat.byTurn
        var feed = EmbeddedChatFeed(engine: engine, density: .compact, accessory: { item in
            AnyView(cards(item.message.isAssistant && !item.message.turnID.isEmpty
                              ? byTurn[item.message.turnID] ?? [] : []))
        }, openArtifact: { artifact = $0 })
        feed.showsEmptyState = false
        feed.runningElsewhereLine = InboxTuningTexts.answeringFromIPhone
        feed.readingPlaces = appState?.readingPlaceStore
        feed.isInSight = isInSight
        return feed
    }

    private var feedContext: ChatFeedContext {
        var context = feed.context(follows: true)
        context.header = AnyView(header)
        let rows = context.footer
        // Each of them is an item of the feed: a stack of all would be taken for the reply being written, its first.
        context.footer = AnyView(Group {
            rows
            // A turn that stored no reply still shows what it proposed.
            cards(orphans)
            ForEach(chat.gone) { action in
                InboxTuningProposalCard(card: .gone(action), inFlight: false, error: nil) { _ in }
            }
        })
        return context
    }

    /// Before the rows: the figures and the starters of a new conversation.
    @ViewBuilder private var header: some View {
        if isEmpty {
            InboxTuningEmptyState(figures: chat.figures.map(InboxTuningTexts.figures),
                                  starters: toolsState == .on && engine.waiting.isEmpty ? chat.figures.map(InboxTuningTexts.starters) ?? [] : []) {
                chat.send(starter: $0)
            }
            if toolsState == .off { noToolsCard }
        }
    }

    /// Proposals of turns with no assistant row on show, oldest first.
    private var orphans: [AgentAction] {
        let turns = Set(engine.messages.filter(\.message.isAssistant).map(\.message.turnID))
        return chat.actions.filter { !turns.contains($0.turnID) }
    }

    @ViewBuilder private func cards(_ actions: [AgentAction]) -> some View {
        ForEach(actions) { action in
            if InboxTuningCard.drawsOwnCard(action.tool) {
                InboxTuningProposalCard(card: InboxTuningCard(action), inFlight: vm.actionFeed.inFlight.contains(action.id),
                                        error: vm.actionFeed.rowErrors[action.id]?.message) { press(action, $0) }
            } else {
                sharedCard(action)
            }
        }
    }

    /// A proposal of a tool the Tune chat shares with the main chat (spec 2026-12-03 §1) draws the same card the main
    /// chat and Needs approval do — the Confluence diff, the Slack workspace picker and the patched approve included
    /// — never a second copy of it. Its decisions go through the Inbox's feed like the Tune chat's own.
    private func sharedCard(_ action: AgentAction) -> MacAgentActionCard {
        let dismiss: () -> Void = { decide { await vm.dismiss(action.id) } }
        return MacAgentActionCard(
            action: action,
            inFlight: vm.actionFeed.inFlight.contains(action.id),
            onApprove: { decide { await vm.approve(action.id, shownArgs: action.argsJSON) } },
            onReject: { decide { await vm.reject(action.id) } },
            onRetry: { decide { await vm.retry(action.id) } },
            gestureError: vm.actionFeed.rowErrors[action.id],
            onOpen: sharedCardHooks.onOpen,
            onApproveEdited: { patch in decide { await vm.approve(action.id, shownArgs: action.argsJSON, patch: patch) } },
            onApproveAlways: { decide { await vm.approveAlways(action.id, shownArgs: action.argsJSON) } },
            workbenchName: { [names = vm.workbenchNames] in names[$0] },
            onReconnectSlack: sharedCardHooks.onReconnectSlack,
            reconnectSlackWait: sharedCardHooks.reconnectSlackWait,
            onDismiss: dismiss
        )
    }

    private func press(_ action: AgentAction, _ press: InboxTuningCard.Press) {
        switch press {
        case .openDraft:
            onOpenSaveDraft(SaveAutomationCardModel(action: action))
        case .accept:
            decide { await vm.approve(action.id, shownArgs: action.argsJSON) }
        case .decline:
            decide { await vm.reject(action.id) }
        case .retry:
            decide { await vm.retry(action.id) }
        case .dismiss:
            decide { await vm.dismiss(action.id) }
        }
    }

    /// A decision through the Inbox, then this chat's cards read again.
    private func decide(_ run: @escaping @MainActor () async -> Void) {
        Task {
            await run()
            await chat.refreshCards()
        }
    }
}

// MARK: - Host

/// Builds the panel's `InboxTuningChat` (`InboxTuningPanelHost`'s state):
/// the chat, or why it could not be made, and the attempt Retry bumps.
@MainActor
@Observable
final class InboxTuningPanelLoader {
    typealias MakeChat = @MainActor (Int64) async throws -> InboxTuningChat?

    private(set) var chat: InboxTuningChat?
    private(set) var error: String?
    /// Bumped by Retry: the host's task builds the chat again.
    private(set) var attempt = 0

    func retry() { attempt += 1 }

    /// Builds the chat for `folderID`: a throw says why (`openFailed`), nil
    /// says the database is not open yet (`notReady`). A chat made after the
    /// task was cancelled (the panel went) is closed at once.
    func load(folderID: Int64, makeChat: MakeChat) async {
        close()
        error = nil
        let made: InboxTuningChat?
        do {
            made = try await makeChat(folderID)
        } catch is CancellationError {
            return
        } catch {
            if !Task.isCancelled { self.error = InboxTuningTexts.openFailed(error.localizedDescription) }
            return
        }
        guard !Task.isCancelled else {
            made?.close()
            return
        }
        guard let made else {
            error = InboxTuningTexts.notReady
            return
        }
        chat = made
    }

    func close() {
        chat?.close()
        chat = nil
    }
}

/// The panel once its chat is built (`InboxTuningPanelLoader`); a chat that
/// could not be made says why, with Retry and Close.
struct InboxTuningPanelHost: View {
    typealias MakeChat = InboxTuningPanelLoader.MakeChat

    /// The folder open when the panel opened.
    let folderID: Int64
    let makeChat: MakeChat
    let vm: ActionStripViewModel
    let onClose: () -> Void
    var onOpenSaveDraft: (SaveAutomationCardModel) -> Void = { _ in }
    var onOpenSettings: () -> Void = {}
    var sharedCardHooks = InboxTuningPanel.SharedCardHooks()
    /// The Inbox's setup (spec 2026-12-30-inbox-setup-mac, C102): its row in
    /// the panel, and its screens in the chat's place. Nil draws neither.
    var setup: InboxSetupViewModel?
    var isSetupOpen: Binding<Bool> = .constant(false)
    /// Looks Right went through.
    var onSetupSaved: () -> Void = {}
    @State var loader = InboxTuningPanelLoader()

    var body: some View {
        // The chat's model lives in `loader`, so it stays behind the setup.
        VStack(spacing: 0) {
            if let setup, isSetupOpen.wrappedValue {
                InboxTuneSetupPane(model: setup, onBack: { isSetupOpen.wrappedValue = false }, onClose: onClose,
                                   onSaved: setupSaved)
            } else {
                // One reading of the setup, however the chat's opening goes.
                VStack(spacing: 0) { chatPanel }
                    .task(id: setup.map(ObjectIdentifier.init)) { await setup?.load() }
            }
        }
        .task(id: loader.attempt) { await loader.load(folderID: folderID, makeChat: makeChat) }
        .onDisappear { loader.close() }
        .onExitCommand(perform: onClose)
    }

    /// Opened in the turn that begins the reading: a line told before does not
    /// flash up as if it were new. The chat's field goes with the chat, so what
    /// is still being composed or dictated there is written first.
    private func openSetup() {
        guard let setup else { return }
        ComposedText.commit()
        Task {
            isSetupOpen.wrappedValue = true
            await setup.openEdit()
        }
    }

    private func setupSaved() {
        isSetupOpen.wrappedValue = false
        onSetupSaved()
    }

    @ViewBuilder private var chatPanel: some View {
        if let chat = loader.chat {
            InboxTuningPanel(chat: chat, vm: vm, onClose: onClose, onOpenSaveDraft: onOpenSaveDraft,
                             onOpenSettings: onOpenSettings, sharedCardHooks: sharedCardHooks, setup: setup,
                             onOpenSetup: openSetup)
        } else {
            // The setup does not depend on the chat.
            if let setup {
                InboxTuneSetupRow(model: setup, onOpen: openSetup).padding(.top, Spacing.regular)
                Divider()
            }
            noChat
        }
    }

    /// The chat is being made, or why it could not be.
    private var noChat: some View {
        Group {
            if let error = loader.error {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    Label(error, systemImage: "exclamationmark.triangle")
                        .font(.caption)
                        .foregroundStyle(Tone.warning)
                    HStack(spacing: Spacing.regular) {
                        Button(InboxTuningTexts.retry) { loader.retry() }
                            .buttonStyle(.kitSecondary)
                        Button("Close", action: onClose)
                            .buttonStyle(.kitQuiet)
                    }
                    .controlSize(.small)
                }
                .padding(Spacing.medium)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            } else {
                ProgressView().controlSize(.small)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
    }
}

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
/// Every decision is the Inbox's own (STRIP-03): Accept on a route is
/// `ActionStripViewModel.approve` pinned to the args the card drew, Decline
/// is `reject`, a failed route's Dismiss is `dismiss` (no Retry: the tool is
/// NoRetry). A `save_automation` is never approved from its compact card:
/// Accept opens its native card (`MacAgentActionCard`, the whole recipe
/// and diff), whose own Approve decides it, and Edit… opens the automation
/// editor on the draft (`AppState.openSaveProposalDraft`). The same rows wait
/// in Needs approval.
struct InboxTuningPanel: View {
    let chat: InboxTuningChat
    let vm: ActionStripViewModel
    let onClose: () -> Void
    /// A save proposal's **Edit…** (`AppState.openSaveProposalDraft`).
    var onOpenSaveDraft: (SaveAutomationCardModel) -> Void = { _ in }
    var onOpenSettings: () -> Void = {}
    var catalog: AIModelCatalog = .shared
    /// Save proposals whose **Accept** opened their review.
    @State var reviewing: Set<Int64> = []

    private var engine: EmbeddedChatEngine { chat.engine }
    private var toolsState: TuningToolsState { .of(toolsAvailable: chat.toolsAvailable, catalog: catalog) }
    private var isEmpty: Bool { engine.messages.isEmpty && !engine.isQueued }

    /// Whether Accept on a proposal of `tool` opens its review instead of
    /// approving: a save is read whole before it is approved.
    static func acceptOpensReview(_ tool: String) -> Bool { tool == SaveAutomationCardModel.tool }

    var body: some View {
        VStack(spacing: 0) {
            TuningTitleRow(title: InboxTuningTexts.title, newChatTitle: InboxTuningTexts.newChat, recent: chat.recent,
                           conversationID: chat.conversationID, onSwitch: { chat.switchTo($0) },
                           onNew: { Task { await chat.startNew() } }, onClose: onClose, leading: listToggle)
            Divider()
            ChatUI.ChatFeedView(messages: feed.messages, context: feedContext)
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

    private var noToolsCard: TuningNoToolsCard {
        TuningNoToolsCard(headline: TuningChatSurface.unavailableHelp(catalog: catalog),
                          detail: InboxTuningTexts.noToolsDetail, onOpenSettings: onOpenSettings)
    }

    // MARK: - Feed

    /// The chat's rows through ChatUI's feed, each reply followed by the
    /// proposals its turn filed.
    private var feed: EmbeddedChatFeed<AnyView> {
        let byTurn = chat.byTurn
        var feed = EmbeddedChatFeed(engine: engine, density: .compact, accessory: { item in
            AnyView(cards(item.message.isAssistant && !item.message.turnID.isEmpty
                              ? byTurn[item.message.turnID] ?? [] : []))
        }, openArtifact: { _ in })
        feed.showsEmptyState = false
        return feed
    }

    private var feedContext: ChatFeedContext {
        var context = feed.context(follows: true)
        context.header = AnyView(header)
        let rows = context.footer
        context.footer = AnyView(VStack(alignment: .leading, spacing: Spacing.cozy) {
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
            TuningEmptyState(figures: chat.figures.map(InboxTuningTexts.figures),
                             starters: toolsState == .on ? chat.figures.map(InboxTuningTexts.starters) ?? [] : [],
                             loading: false) { chat.send(starter: $0) }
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
            if reviewing.contains(action.id), action.isPending {
                review(action)
            } else {
                InboxTuningProposalCard(card: InboxTuningCard(action), inFlight: vm.actionFeed.inFlight.contains(action.id),
                                        error: vm.actionFeed.rowErrors[action.id]?.message) { press(action, $0) }
            }
        }
    }

    /// A save proposal's review: its native card, whose Approve and Reject
    /// are the Inbox's own.
    private func review(_ action: AgentAction) -> some View {
        VStack(alignment: .trailing, spacing: Spacing.compact) {
            Button(InboxTuningTexts.hideReview) { reviewing.remove(action.id) }
                .buttonStyle(.kitQuiet)
                .controlSize(.small)
            MacAgentActionCard(
                action: action,
                inFlight: vm.actionFeed.inFlight.contains(action.id),
                onApprove: { decide { await vm.approve(action.id, shownArgs: action.argsJSON) } },
                onReject: { decide { await vm.reject(action.id) } },
                onRetry: { decide { await vm.retry(action.id) } },
                gestureError: vm.actionFeed.rowErrors[action.id],
                onDismiss: { decide { await vm.dismiss(action.id) } },
                sessionHoldsCall: false
            )
        }
    }

    private func press(_ action: AgentAction, _ press: InboxTuningCard.Press) {
        switch press {
        case .accept where Self.acceptOpensReview(action.tool):
            reviewing.insert(action.id)
        case .accept:
            decide { await vm.approve(action.id, shownArgs: action.argsJSON) }
        case .edit:
            onOpenSaveDraft(SaveAutomationCardModel(action: action))
        case .decline:
            decide { await vm.reject(action.id) }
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

/// Builds the panel's `InboxTuningChat` once and closes its view of it when
/// the panel goes — also a chat that was still being built then. A chat
/// that could not be made says why, with Retry.
struct InboxTuningPanelHost: View {
    typealias MakeChat = @MainActor (Int64) async throws -> InboxTuningChat?

    /// The folder open when the panel opened.
    let folderID: Int64
    let makeChat: MakeChat
    let vm: ActionStripViewModel
    let onClose: () -> Void
    var onOpenSaveDraft: (SaveAutomationCardModel) -> Void = { _ in }
    var onOpenSettings: () -> Void = {}
    @State private var chat: InboxTuningChat?
    @State private var error: String?
    /// Bumped by Retry: the task builds the chat again.
    @State private var attempt = 0

    static func failure(_ error: Error) -> String { InboxTuningTexts.openFailed(error.localizedDescription) }

    var body: some View {
        Group {
            if let chat {
                InboxTuningPanel(chat: chat, vm: vm, onClose: onClose, onOpenSaveDraft: onOpenSaveDraft,
                                 onOpenSettings: onOpenSettings)
            } else if let error {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    Label(error, systemImage: "exclamationmark.triangle")
                        .font(.caption)
                        .foregroundStyle(Tone.warning)
                    HStack(spacing: Spacing.regular) {
                        Button(TuningChatTexts.retry) { attempt += 1 }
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
        .task(id: attempt) { await load() }
        .onDisappear {
            chat?.close()
            chat = nil
        }
        .onExitCommand(perform: onClose)
    }

    private func load() async {
        chat?.close()
        chat = nil
        error = nil
        let made: InboxTuningChat?
        do {
            made = try await makeChat(folderID)
        } catch is CancellationError {
            return
        } catch {
            if !Task.isCancelled { self.error = Self.failure(error) }
            return
        }
        // The panel went while the chat was built: nothing shows it.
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
}

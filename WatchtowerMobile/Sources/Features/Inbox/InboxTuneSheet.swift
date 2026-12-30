import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerChatText
import WatchtowerDesign
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

/// The Tune sheet's words.
enum TuneText {
    static let title = "Tune Inbox"
    static let button = "Tune"
    static let close = "Close"
    static let placeholder = "Tell me what to change…"
    /// The quiet line at the top of a chat whose record holds only its newest messages (`TuneFeed.more`).
    static let earlierOnTower = "Earlier messages are on your tower"

    /// A proposal's kind, as its status line names it.
    static func tool(_ tool: String) -> String {
        switch tool {
        case "propose_inbox_route": "Route rule"
        case "save_automation": "Automation"
        case BuiltinCallProposal.tool: "Built-in call"
        default: ActionToolCatalog.title(for: tool)
        }
    }

    /// A proposal's status, in the approval card's words (`AgentActionCard.statusLabel`).
    static func status(_ status: String) -> String {
        switch status {
        case "pending": "Awaiting your approval"
        case "approved": "Approved"
        case "executing": "Executing…"
        case "applied": "Done"
        case "rejected": "Rejected"
        case "failed": "Failed"
        default: status
        }
    }

    /// "Route rule · Done"; a goal chat row's outcome line under it, then what a goal or instruction write replaced
    /// as the Mac card's "Was:" row (`ActionSummaryLines`). A line to an agent shows what became of it for its status.
    static func proposalLine(_ proposal: TuneFeed.Proposal) -> String {
        let state = proposal.stateText.isEmpty ? status(proposal.status) : proposal.stateText
        let head = "\(tool(proposal.tool)) · \(state)"
        let was = proposal.previous.isEmpty ? "" : "Was: \(proposal.previous)"
        return [head, proposal.line, was].filter { !$0.isEmpty }.joined(separator: "\n")
    }
}

/// Where the Tune button shows and what the sheet may show (inbox redesign spec, "Grant"): only from a hub that serves
/// the Tune kinds (`inbox_tune` "on"; an older Mac has none) and only to a phone whose grant record allows chat — a
/// missing record hides Tune, stricter than the Chats tab.
enum InboxTune {
    static func showsButton(heartbeat: HeartbeatPayload?, grant: DeviceGrant?) -> Bool {
        heartbeat?.capabilities?.inboxTuneOn == true && contentAllowed(grant: grant)
    }

    /// The sheet's content: a revoke while it is open replaces it with the not-allowed state.
    static func contentAllowed(grant: DeviceGrant?) -> Bool {
        grant?.chatAllowed == true
    }

    /// The root's Tune button's folder: whenever the Inbox is read, an empty one included (Tune is how it gets
    /// cards); none before the first read.
    static func buttonFolderID(feed: Feed?, filter: InboxListFilter) -> Int64? {
        feed.flatMap { folderID(filter: filter, feed: $0) }
    }

    /// The folder the root's filter shows: a folder's own id, Needs approval's, else the root folder's.
    static func folderID(filter: InboxListFilter, feed: Feed) -> Int64? {
        switch filter {
        case let .folder(id): id
        case .needsApproval: feed.folders.first { $0.kind == .approvals }?.id
        case .all, .waitingForMe: InboxRootModel(feed: feed, platform: .phone).rootFolderID
        }
    }
}

/// The proposals strip above the composer, oldest first: a proposal on the phone's Inbox is its Needs approval card
/// (`InboxApprovalCard`, so Approve and Decline are `inbox.act` with the Inbox's own rules: `save_automation` says to
/// open its draft on the Mac, no `permissions` grant says Approve on the Mac); a pending one the Inbox does not hold
/// yet (its `inbox_card` record lags the `tune_feed` one, #2985) is the card the proposal carries; any other (decided
/// on the Mac, or past the carried cards) shows its status line only.
enum InboxTuneProposals {
    enum Row: Equatable {
        case card(InboxCard)
        case status(String)
    }

    @MainActor
    static func rows(_ proposals: [TuneFeed.Proposal], inbox: InboxCenter) -> [Row] {
        proposals.map { proposal in
            (inbox.approvalCard(actionID: proposal.actionID) ?? carried(proposal, inbox: inbox)).map(Row.card)
                ?? .status(TuneText.proposalLine(proposal))
        }
    }

    /// The proposal's own card while it is pending and this phone has not decided it.
    @MainActor
    private static func carried(_ proposal: TuneFeed.Proposal, inbox: InboxCenter) -> InboxCard? {
        guard proposal.status == "pending", let card = proposal.carriedCard, !inbox.hidden.isHidden(card: card),
              !inbox.decidedHere.contains("a\(proposal.actionID)") else {
            return nil
        }
        return card
    }
}

/// A chat that carries proposals (the Inbox Tune sheet, a Watchman goal chat) and the hub its proposals' cards are
/// looked up and decided on: the hub whose chats made it, the tower on screen (`AppEnvironment.proposalChat`). Never
/// the Inbox the tab follows (`AppEnvironment.inboxSession`), which is the always-on host's while it holds the lease
/// (codex #7): the chat and workbench `agent_actions` behind the proposals never ship to the host (they are the
/// Mac's, as the phone's grants are), and the host numbers its own actions, so a lookup there misses or finds another
/// action under the same id. Taken once, when the sheet or the chat opens, and kept for its life: a hub switched or
/// a lease moved while it is open never splits the proposals from their cards.
struct ProposalChat: Identifiable {
    let session: InboxTuneSession
    let chats: ChatsCenter
    let inbox: InboxCenter
    var id: UUID { session.id }
}

extension AppEnvironment {
    /// A chat with proposals on the hub on screen (`ProposalChat`): `make` opens it on that hub's chats.
    func proposalChat(_ make: (ChatsCenter) -> InboxTuneSession) -> ProposalChat {
        let hub = activeSession
        return ProposalChat(session: make(hub.chats), chats: hub.chats, inbox: hub.inbox)
    }
}

/// The screenshot tour's Tune sheet: its gate and Inbox inputs (no hub behind it).
struct InboxTuneShot {
    let gate: ChatsGateInputs
    let inbox: InboxInputs
}

/// The Tune sheet (inbox redesign spec, "Phone Tune over the hub"): `ChatUI`'s feed and composer over
/// `TuneChatClient` — "Tune Inbox", Close leading, "Tell me what to change…"; no paperclip, routing pill, pickers,
/// regenerate or edit; Stop only on this phone's own turn; the proposals strip; Send held with "Waiting for your Mac…"
/// while the Mac is away (the Watchman goal chat has the paperclip, and its
/// models in the title). A reply that ends after the
/// sheet closed is in the record when it opens again (no push).
struct InboxTuneSheet: View {
    @Environment(\.dismiss) private var dismiss
    let session: InboxTuneSession
    let chats: ChatsCenter
    let inbox: InboxCenter
    var shot: InboxTuneShot?

    var body: some View {
        NavigationStack {
            TuneChatPane(session: session, chats: chats, inbox: inbox, shot: shot)
                .navigationTitle(TuneText.title)
                .navigationBarTitleDisplayMode(.inline)
                .toolbar {
                    ToolbarItem(placement: .topBarLeading) {
                        Button(TuneText.close) { dismiss() }
                    }
                }
        }
    }
}

/// The Tune chat's feed, notices, proposals and composer, inside the Tune sheet or under the Watchman chat's goal
/// line (`header`). It marks the session visible while it is on screen.
struct TuneChatPane<Header: View>: View {
    private var style: any ChatUIStyle { PhoneChatStyle(look: look) }

    @Environment(AppEnvironment.self) private var env
    @Environment(\.openURL) private var openURL
    let session: InboxTuneSession
    let chats: ChatsCenter
    let inbox: InboxCenter
    var shot: InboxTuneShot?
    /// What a message is drawn in (the Watchman chat's shield, name and time beside its text, OK / Correct… under a
    /// decision); nil, or nil for a message, draws the message alone.
    var messageFrame: ((ChatFeed.Message, AnyView) -> AnyView?)?
    /// What stands in the feed's place before the first message (the Watchman chat's hint); nil: the empty feed.
    var intro: AnyView?
    /// `.watchman`: the Watchman chat's Send in its colour, its messages from the top.
    var look = PhoneChatStyle.Look.chat
    /// The Watchman chat's composer takes files (the + menu, paste, the pills), as the main chat's; the Inbox Tune
    /// sheet's takes none (the hub refuses files on any chat but a Watchman goal chat).
    var takesFiles = false
    @ViewBuilder var header: () -> Header
    @State private var attachNotice: String?
    @State private var capRefused = false
    @State private var camera = false

    var body: some View {
        TimelineView(.periodic(from: .now, by: 30)) { context in
            screen(
                gateInputs: shot?.gate ?? ChatsGateInputs.current(env, shot: nil, center: chats, now: context.date),
                inbox: shot?.inbox ?? InboxInputs.current(env, now: context.date)
            )
        }
        .onAppear { session.setVisible(true) }
        .onDisappear {
            // The camera's full-screen cover only pauses the chat: its queued messages stay queued.
            guard !camera else { return }
            session.setVisible(false)
        }
        .sheet(item: Binding(get: { session.artifact }, set: { session.artifact = $0 })) { artifact in
            NavigationStack {
                ScrollView {
                    ArtifactViewer(artifact: artifact, openURL: { openURL($0) }, copy: { UIPasteboard.general.string = $0 })
                        .padding(Spacing.large)
                        .environment(\.chatUIStyle, style)
                }
                .navigationTitle(artifact.title)
                .navigationBarTitleDisplayMode(.inline)
            }
        }
        .coversChat(while: session.artifact != nil)
        .chatCoverScope()
    }

    @ViewBuilder
    private func screen(gateInputs: ChatsGateInputs, inbox inputs: InboxInputs) -> some View {
        // The header is outside the gate: the Watchman chat's goal line stays when the chat is shut.
        VStack(spacing: 0) {
            header()
            content(gateInputs: gateInputs, inbox: inputs)
        }
        .onChange(of: gateInputs, initial: true) { session.follow(gateInputs) }
    }

    @ViewBuilder
    private func content(gateInputs: ChatsGateInputs, inbox inputs: InboxInputs) -> some View {
        Group {
            switch session.content {
            case .chat:
                chat(inputs)
                    .environment(\.chatUIStyle, style)
                    .environment(\.chatHostText, .phone(gateInputs.heartbeat?.macName ?? ""))
            case let .blocked(title, line):
                VStack(spacing: Spacing.regular) {
                    Text(title).font(TypeScale.screenTitle)
                    Text(line).font(TypeScale.rowTitle).foregroundStyle(.secondary)
                }
                .multilineTextAlignment(.center)
                .padding(.horizontal, Spacing.wide)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
    }

    private func chat(_ inputs: InboxInputs) -> some View {
        let conversation = session.conversation
        let tune = conversation.conversationID.flatMap(session.client.tuneFeed)
        var context = session.feedContext(openURL: { openURL($0) }, copy: { UIPasteboard.general.string = $0 })
        context.messageFrame = messageFrame
        if look == .watchman {
            context.follow?.anchorsBottom = false
            context.messageAccessory = { message in
                let notes = WatchmanPhoneText.notes(under: message)
                return notes.isEmpty ? nil : AnyView(WatchmanMessageNotes(notes: notes))
            }
        }
        // The hub that made the chat keeps its place, whichever hub is on screen.
        context.readingPlace = conversation.conversationID.flatMap { chats.readingPlace(ChatReadingPlaceKey.conversation($0)) }
        return VStack(spacing: 0) {
            if let intro, Self.isBlank(context, messages: conversation.messages.count) {
                intro.frame(maxHeight: .infinity)
            } else {
                ChatScreenSight { [context] isInSight in
                    var context = context
                    context.isInSight = isInSight
                    return ChatFeedView(messages: conversation.messages, context: context,
                                        reader: conversation.readerSignals(of: session.composer))
                }
            }
            ForEach([session.notice, tune?.notice, fileLine].compactMap { $0 }.filter { !$0.isEmpty }, id: \.self) { line in
                Text(line)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.large)
            }
            proposals(tune?.proposals ?? [], inputs: inputs)
            // Editing a message (the Watchman chat): Cancel Edit puts back what the field held before, as the Mac's
            // editing line does.
            if session.composer.editing != nil {
                HStack {
                    Text(ChatComposerModel.editingLine)
                    Spacer()
                    Button(InboxTuneSession.cancelEditLabel) { session.cancelEdit() }
                        .disabled(!session.canCancelEdit)
                        .accessibilityIdentifier("tune.composer.cancelEdit")
                }
                .font(TypeScale.meta)
                .foregroundStyle(.secondary)
                .padding(.horizontal, Spacing.large)
            }
            // Labelled: a trailing closure would bind to `onAttach` (the paperclip), not to Send.
            let send = { session.send() }
            if takesFiles {
                ChatComposerView(
                    model: session.composer, field: session.fieldConfig, attachButton: attachButton,
                    routing: session.routing.showsPill ? session.routing : nil,
                    onPasteData: { data, name in stage(data, name) }, shellFiles: draftFiles, onSend: send
                )
            } else {
                ChatComposerView(model: session.composer, field: session.fieldConfig, onSend: send)
            }
        }
        .chatMessageMenuHost(messages: conversation.messages, context: context)
        .onChange(of: session.composer.draft) { session.keepDraft() }
        .onChange(of: session.composer.quotes) { session.keepDraft() }
        .onChange(of: session.currentHold) { session.updateHold() }
        .onChange(of: files.isEmpty, initial: true) { _, empty in session.composer.hasShellAttachments = takesFiles && !empty }
        .onChange(of: ChatConversationView.imageRoom(stagedFiles)) { _, room in if room > 0 { capRefused = false } }
    }

    /// Nothing said, on its way or to report yet: the feed would be blank, so the intro may stand in its place.
    static func isBlank(_ context: ChatFeedContext, messages: Int) -> Bool {
        messages == 0 && !context.isTurnRunning && context.provisional == nil && context.waiting.isEmpty && context.footer == nil
            && context.notice == nil && context.staleLine == nil && !context.hasEarlier && context.earlierLine == nil
    }

    // MARK: - Files (the Watchman chat only)

    /// The files the composer shows. A chat not started yet has no draft to stage into: the + menu waits.
    private var files: [ComposerAttachment] { takesFiles ? session.shownFiles : [] }

    /// Every file of the draft, those on their way included: they count for the room, as they come back on a refusal.
    private var stagedFiles: [ComposerAttachment] {
        guard takesFiles, let id = session.conversation.conversationID else { return [] }
        return chats.drafts.draft(id).attachments
    }

    private var attachButton: AnyView {
        let room = session.conversation.conversationID == nil ? 0 : ChatConversationView.imageRoom(stagedFiles)
        return AnyView(ImageAddMenu(remaining: room, allowsFiles: true, cameraShown: $camera) { pick in
            guard let id = session.conversation.conversationID else { return }
            ChatConversationView.stage(pick, center: chats, conversation: id).forEach(show)
        })
    }

    private var draftFiles: ChatComposerShellFiles? {
        guard let id = session.conversation.conversationID else { return nil }
        return ChatConversationView.draftFiles(files, waiting: session.waitingFiles, center: chats, conversation: id)
    }

    private func stage(_ data: Data, _ name: String) -> Bool {
        guard let id = session.conversation.conversationID else { return false }
        let notice = ChatConversationView.stageImage(data, name: name, center: chats, conversation: id)
        show(notice)
        return notice == nil
    }

    private func show(_ notice: String?) {
        if notice == ComposerAttachment.imageLimitNotice { capRefused = true } else { attachNotice = notice }
    }

    /// A refused pick's line, or "Up to 4 images" while the draft stays full.
    private var fileLine: String? {
        attachNotice ?? ChatConversationView.capNotice(refused: capRefused, files: stagedFiles)
    }

    @ViewBuilder
    private func proposals(_ proposals: [TuneFeed.Proposal], inputs: InboxInputs) -> some View {
        let rows = InboxTuneProposals.rows(proposals, inbox: inbox)
        InboxNoticeLine(center: inbox).padding(.horizontal, Spacing.large)
        if !rows.isEmpty {
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
                        switch row {
                        case let .card(card):
                            InboxApprovalCard(
                                center: inbox,
                                card: InboxCardModel(card: card, platform: .phone, grants: inputs.grants, blocksReadable: true, now: inputs.now),
                                inputs: inputs
                            )
                        case let .status(line):
                            Text(line).font(TypeScale.meta).foregroundStyle(.secondary)
                        }
                    }
                }
                .padding(.horizontal, Spacing.large)
            }
            .frame(maxHeight: PhoneMetrics.tuneProposals)
        }
    }
}

/// The Tune button of the Inbox's root (in its header row: the root hides the navigation bar) and folders (in the
/// toolbar, `inboxTuneButton`): shown only when the hub serves Tune and this phone's grant allows chat, an empty
/// Inbox included. A press makes the sheet's session, which keeps its folder for the sheet's life.
struct InboxTuneInlineButton: View {
    @Environment(AppEnvironment.self) private var env
    let folderID: Int64?
    @Environment(\.columnTab) private var columnTab

    var body: some View {
        let replica = env.workbenchReplica.snapshot
        let grant = replica.grant(for: env.linkedDevice?.deviceID)
        // The sheet hangs off a container that stays, so a grant or folder change while it is open does not close it.
        ZStack {
            if InboxTune.showsButton(heartbeat: replica.heartbeat, grant: grant), let folderID {
                Button {
                    let deviceID = env.linkedDevice?.deviceID
                    // On the tab's host (`TabSheet.tuneChat`), so a grant or folder change, or a fold, keeps it open.
                    let chat = env.proposalChat { $0.tuneSession(folderID: folderID, deviceID: deviceID) }
                    env.navigation.present(.tuneChat(chat), in: columnTab ?? env.navigation.tab)
                } label: {
                    Label(TuneText.button, systemImage: "slider.horizontal.3")
                }
                .frame(minHeight: PhoneMetrics.minTouch)
            }
        }
    }
}

/// The Tune toolbar button of a pushed folder screen (`InboxTuneInlineButton` in the toolbar).
struct InboxTuneButton: ViewModifier {
    let folderID: Int64?

    func body(content: Content) -> some View {
        content.toolbar {
            ToolbarItem(placement: .topBarLeading) {
                InboxTuneInlineButton(folderID: folderID)
            }
        }
    }
}

extension View {
    func inboxTuneButton(folderID: Int64?) -> some View {
        modifier(InboxTuneButton(folderID: folderID))
    }
}

extension TuneChatPane where Header == EmptyView {
    init(session: InboxTuneSession, chats: ChatsCenter, inbox: InboxCenter, shot: InboxTuneShot?) {
        self.init(session: session, chats: chats, inbox: inbox, shot: shot, messageFrame: nil) { EmptyView() }
    }
}

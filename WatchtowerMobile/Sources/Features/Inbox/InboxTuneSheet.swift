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

    /// A proposal's kind, as its status line names it.
    static func tool(_ tool: String) -> String {
        switch tool {
        case "propose_inbox_route": "Route rule"
        case "save_automation": "Automation"
        default: tool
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

    /// "Route rule · Done".
    static func proposalLine(_ proposal: TuneFeed.Proposal) -> String {
        "\(tool(proposal.tool)) · \(status(proposal.status))"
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
/// open its draft on the Mac, no `permissions` grant says Approve on the Mac); one the Inbox does not hold (decided
/// on the Mac, or cut by the card limit) shows its status line only.
enum InboxTuneProposals {
    enum Row: Equatable {
        case card(InboxCard)
        case status(String)
    }

    @MainActor
    static func rows(_ proposals: [TuneFeed.Proposal], inbox: InboxCenter) -> [Row] {
        proposals.map { proposal in
            inbox.approvalCard(actionID: proposal.actionID).map(Row.card) ?? .status(TuneText.proposalLine(proposal))
        }
    }
}

/// The screenshot tour's Tune sheet: its gate and Inbox inputs, and the chat it shows (no hub behind it).
struct InboxTuneShot {
    let gate: ChatsGateInputs
    let inbox: InboxInputs
    let conversationID: Int64
}

/// The Tune sheet (inbox redesign spec, "Phone Tune over the hub"): `ChatUI`'s feed and composer over
/// `TuneChatClient` — "Tune Inbox", Close leading, "Tell me what to change…"; no paperclip, routing pill, pickers,
/// regenerate or edit; Stop only on this phone's own turn; the proposals strip; Send held with "Waiting for your Mac…"
/// while the Mac is away. A reply that ends after the sheet closed is in the record when it opens again (no push).
struct InboxTuneSheet: View {
    private static let style: any ChatUIStyle = PhoneChatStyle()

    @Environment(AppEnvironment.self) private var env
    @Environment(\.dismiss) private var dismiss
    @Environment(\.openURL) private var openURL
    let chats: ChatsCenter
    let inbox: InboxCenter
    @State private var client: TuneChatClient
    @State private var conversation: ChatConversationModel
    @State private var composer: ChatComposerModel
    private let shot: InboxTuneShot?

    init(folderID: Int64, chats: ChatsCenter, inbox: InboxCenter, deviceID: String?, shot: InboxTuneShot? = nil) {
        self.chats = chats
        self.inbox = inbox
        self.shot = shot
        let (client, conversation, composer) = chats.tune(folderID: folderID, deviceID: deviceID)
        if let shot { conversation.adopt(shot.conversationID) }
        _client = State(initialValue: client)
        _conversation = State(initialValue: conversation)
        _composer = State(initialValue: composer)
    }

    /// Send waits while the hub is away ("Waiting for your Mac…"); the text stays.
    static func hold(gate: ChatsGateModel, host: TowerHost) -> String? {
        gate.online ? nil : ChatText.waitingForHub(host)
    }

    var body: some View {
        NavigationStack {
            TimelineView(.periodic(from: .now, by: 30)) { context in
                screen(
                    gateInputs: shot?.gate ?? ChatsGateInputs.current(env, shot: nil, snapshot: chats.snapshot, now: context.date),
                    inbox: shot?.inbox ?? InboxInputs.current(env, now: context.date)
                )
            }
            .navigationTitle(TuneText.title)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarLeading) {
                    Button(TuneText.close) { dismiss() }
                }
            }
        }
    }

    @ViewBuilder
    private func screen(gateInputs: ChatsGateInputs, inbox inputs: InboxInputs) -> some View {
        let gate = ChatsGateModel(gateInputs)
        if InboxTune.contentAllowed(grant: gateInputs.grant) {
            chat(inputs)
                .environment(\.chatUIStyle, Self.style)
                .environment(\.chatHostText, .phone(gateInputs.heartbeat?.macName ?? ""))
                .onAppear { conversation.start() }
                .onDisappear { conversation.stop() }
                .onChange(of: gate, initial: true) { follow(gate, host: gateInputs.host) }
        } else {
            VStack(spacing: Spacing.regular) {
                Text(ChatsGateModel.notAllowedTitle).font(TypeScale.screenTitle)
                Text(ChatsGateModel.notAllowedLine(gateInputs.host, refusal: gateInputs.refusal))
                    .font(TypeScale.rowTitle)
                    .foregroundStyle(.secondary)
            }
            .multilineTextAlignment(.center)
            .padding(.horizontal, Spacing.wide)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }

    /// The gate moved: the client's reachability and Send's hold follow it; once the hub answers, the sheet asks for
    /// its chat if it has none yet.
    private func follow(_ gate: ChatsGateModel, host: TowerHost) {
        client.setGate(gate, host: host)
        composer.hold = Self.hold(gate: gate, host: host)
        if gate.online, conversation.conversationID == nil {
            Task { await composer.prepareConversation() }
        }
    }

    private func chat(_ inputs: InboxInputs) -> some View {
        let tune = conversation.conversationID.flatMap(client.tuneFeed)
        return VStack(spacing: 0) {
            ChatFeedView(messages: conversation.messages, context: feedContext)
            if let notice = tune?.notice, !notice.isEmpty {
                Text(notice)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .padding(.horizontal, Spacing.large)
            }
            proposals(tune?.proposals ?? [], inputs: inputs)
            ChatComposerView(model: composer, field: ChatComposerFieldConfig(placeholder: TuneText.placeholder))
        }
    }

    @ViewBuilder
    private func proposals(_ proposals: [TuneFeed.Proposal], inputs: InboxInputs) -> some View {
        let rows = InboxTuneProposals.rows(proposals, inbox: inbox)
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

    /// The feed's context: copy and links only — no regenerate, edit, quote, retry, continue, sources or branches.
    private var feedContext: ChatFeedContext {
        var actions = ChatPartActions(
            sendFixedText: { text in Task { await composer.sendFixed(text) } },
            openURL: { openURL($0) },
            copy: { UIPasteboard.general.string = $0 }
        )
        actions.canRetry = { _ in false }
        actions.offersContinue = false
        actions.showsSources = false
        var rows = ChatRowActions { UIPasteboard.general.string = $0 }
        rows.allowsEdit = false
        rows.allowsRegenerate = false
        return ChatFeedContext(
            isTurnRunning: conversation.isTurnRunning, partActions: actions, rowActions: rows,
            runningTurnID: conversation.runningTurnID
        )
    }
}

/// The Tune toolbar button of the Inbox's root and folders: shown only when the hub serves Tune and this phone's
/// grant allows chat; it opens the sheet on `folderID`.
struct InboxTuneButton: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    let folderID: Int64?
    @State private var open = false

    func body(content: Content) -> some View {
        let replica = env.workbenchReplica.snapshot
        let grant = replica.grant(for: env.linkedDevice?.deviceID)
        let shows = folderID != nil && InboxTune.showsButton(heartbeat: replica.heartbeat, grant: grant)
        content
            .toolbar {
                if shows {
                    ToolbarItem(placement: .topBarLeading) {
                        Button { open = true } label: {
                            Label(TuneText.button, systemImage: "slider.horizontal.3")
                        }
                    }
                }
            }
            .sheet(isPresented: $open) {
                if let folderID {
                    InboxTuneSheet(folderID: folderID, chats: env.chats, inbox: env.inbox, deviceID: env.linkedDevice?.deviceID)
                }
            }
    }
}

extension View {
    func inboxTuneButton(folderID: Int64?) -> some View {
        modifier(InboxTuneButton(folderID: folderID))
    }
}

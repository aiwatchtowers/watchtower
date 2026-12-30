import ChatUI
import ChatWire
import SwiftUI
import UIKit
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync

/// The conversation screen's shell (unified chat spec §6.3): `ChatUI`'s feed and composer over the hub's
/// `RelayChatClient`, with the phone's own parts around them — the title, the placeholder while no feed is here, the
/// line over the feed (an approval's answer, a send a relaunch gave back, a file that did not attach, a turn waiting
/// for a slot), the + menu and pasted images, the artifact and sources sheets, and the alert routing.
struct ChatConversationView: View {
    static let newChatLine = "It answers with your Slack, mail, Jira, meetings and memory."
    static let newChatTitle = "New chat"
    static let waitingForSlot = "Waiting for a free slot"
    static let photoName = "Photo.jpg"
    static let removeFileLabel = "Remove file"
    /// One style value: a fresh one per render would invalidate the whole feed each time.
    private static let style: any ChatUIStyle = PhoneChatStyle()

    @Environment(AppEnvironment.self) private var env
    @Environment(\.openURL) private var openURL
    let center: ChatsCenter
    let shot: ChatsShot?
    private let route: ChatRoute
    @State private var conversation: ChatConversationModel
    @State private var composer: ChatComposerModel
    @State private var routing: ChatRoutingModel
    @State private var artifact: ChatArtifactContent?
    @State private var sources: [ChatSource]?
    @State private var attachNotice: String?
    /// A pick or paste was refused at the 4-image cap; reset once there is room again.
    @State private var capRefused = false
    @State private var camera = false

    init(route: ChatRoute, center: ChatsCenter, shot: ChatsShot? = nil) {
        self.route = route
        self.center = center
        self.shot = shot
        let (conversation, composer) = center.conversation(route)
        _conversation = State(initialValue: conversation)
        _composer = State(initialValue: composer)
        _routing = State(initialValue: center.routing(composer))
    }

    var body: some View {
        TimelineView(.periodic(from: .now, by: 30)) { context in
            screen(inputs: ChatsGateInputs.current(env, shot: shot, center: center, now: context.date))
        }
        // A readable column on a wide detail (iPhone Duo spec §6); the whole width on a phone.
        .frame(maxWidth: PhoneMetrics.readableColumn)
        .frame(maxWidth: .infinity)
        .pushedTitle(title)
        .sheet(item: $artifact) { artifact in
            NavigationStack {
                ScrollView {
                    ArtifactViewer(artifact: artifact, openURL: { openURL($0) }, copy: { UIPasteboard.general.string = $0 })
                        .padding(Spacing.large)
                        .environment(\.chatUIStyle, Self.style)
                        .environment(\.chatHostText, .phone(hubName))
                }
                .navigationTitle(artifact.title)
                .navigationBarTitleDisplayMode(.inline)
            }
        }
        .sheet(isPresented: Binding(get: { sources != nil }, set: { if !$0 { sources = nil } })) {
            ChatSourcesList(sources: sources ?? []) { openURL($0) }
        }
        .coversChat(while: artifact != nil || sources != nil)
        .chatCoverScope()
        .onChange(of: composer.draft) { keepDraft() }
        .onChange(of: composer.quotes) { keepDraft() }
        // A new chat saved by its first turn: its late returns now come under the conversation's id. Its route is
        // changed by the Chats tab from the send itself (`ChatsCenter.onNewChatCreated`), not from here: a fold
        // rebuilds this screen with models that may never see the id (review round 2).
        .onChange(of: conversation.conversationID) { _, id in
            guard let id else { return }
            center.register(composer, for: id)
        }
        .onChange(of: alertScreen) { old, new in
            if let old { env.navigation.screenDisappeared(old) }
            if let new { env.navigation.screenAppeared(new) }
        }
        .onAppear {
            if let alertScreen { env.navigation.screenAppeared(alertScreen) }
            center.composerAppeared(composer)
            center.register(composer, for: conversation.conversationID ?? route.id)
            composer.rejoin()
        }
        .onDisappear {
            if let alertScreen { env.navigation.screenDisappeared(alertScreen) }
            center.composerDisappeared(composer)
            // Leaving the chat (popped, or another screen pushed over it) puts the queued messages back into the
            // kept draft; the camera's full-screen cover only pauses them (sheets do not fire this).
            guard !camera else { return }
            composer.leave()
            keepDraft()
        }
    }

    private var title: String {
        if let title = conversation.feed?.conversation.title, !title.isEmpty { return title }
        guard let id = conversation.conversationID else { return Self.newChatTitle }
        return listed(id)?.title ?? ""
    }

    /// The chat's row in the list, when it has one.
    private func listed(_ id: Int64) -> ChatList.Conversation? {
        center.snapshot.list?.conversations.first { $0.id == id }
    }

    /// The tower's name for the artifact sheet's lines (the screen reads it from its gate inputs).
    private var hubName: String { (shot?.heartbeat ?? env.workbenchReplica.snapshot.heartbeat)?.macName ?? "" }

    /// The alert routing's screen: a saved conversation on the hub on screen.
    private var alertScreen: AlertDestination? {
        guard let id = conversation.conversationID, let hubID = env.activeHubID else { return nil }
        return .chat(hubID: hubID, conversationID: id)
    }

    @ViewBuilder
    private func screen(inputs: ChatsGateInputs) -> some View {
        let gate = ChatsGateModel(inputs)
        let hold = center.hold(route, conversation.conversationID, composerSending: composer.isSending, host: inputs.host)
        ChatScreenSight { isInSight in
            ChatUI.ChatConversationView(
                conversation: conversation, composer: composer, partActions: partActions(inputs),
                attachButton: AnyView(ImageAddMenu(remaining: imageRoom, allowsFiles: true, cameraShown: $camera, onPick: add)),
                onPasteData: { data, name in attach(data: data, fileName: name) },
                composerFiles: draftFiles, focusMessageID: route.messageID, routing: routing,
                readingPlace: conversation.conversationID.flatMap { center.readingPlace(ChatReadingPlaceKey.conversation($0)) },
                isInSight: isInSight
            )
        }
        .environment(\.chatUIStyle, Self.style)
        .environment(\.chatHostText, .phone(inputs.heartbeat?.macName ?? ""))
        .overlay(alignment: .center) {
            if conversation.messages.isEmpty { placeholder(inputs.host, online: gate.online) }
        }
        .toolbar {
            ChatTitleMenu(routing: routing, composer: composer, offersProject: true,
                          listed: conversation.conversationID.flatMap(listed))
            if let chip = ChatNavChip(mac: inputs.mac, relayUnreachable: inputs.relayUnreachable) {
                ToolbarItem(placement: .topBarTrailing) {
                    HStack(spacing: Spacing.small) {
                        Circle().fill(chip.tone.color).frame(width: PhoneMetrics.macDot, height: PhoneMetrics.macDot)
                        Text(chip.word).font(TypeScale.pill).foregroundStyle(.secondary)
                    }
                    .padding(.horizontal, Spacing.regular)
                    .padding(.vertical, Spacing.small)
                    .background(Fill.rest, in: Capsule())
                    .accessibilityElement(children: .combine)
                }
            }
        }
        // The list came or changed after the chat was opened: its projects too. No list says nothing.
        .onChange(of: center.snapshot.list?.readProjects, initial: true) { _, projects in
            if let projects { composer.offerProjects(projects) }
        }
        .onChange(of: hold, initial: true) { composer.hold = hold }
        .onChange(of: hasFiles, initial: true) { composer.hasShellAttachments = hasFiles }
        .onChange(of: imageRoom) { _, room in if room > 0 { capRefused = false } }
        .safeAreaInset(edge: .top, spacing: 0) {
            if let line = topLine {
                Text(line)
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: .infinity)
                    .padding(.horizontal, Spacing.large)
                    .padding(.vertical, Spacing.small)
                    .background(PhoneSurface.page)
                    .accessibilityIdentifier("chat.phoneLine")
            }
        }
        .onChange(of: gate, initial: true) { center.setGate(gate, host: inputs.host) }
    }

    /// The phone's line over the feed, newest concern first.
    private var topLine: String? {
        if let attachNotice { return attachNotice }
        if let id = conversation.conversationID ?? (route.isNew ? 0 : nil), let notice = center.drafts.draft(id).notice { return notice }
        if conversation.feed?.conversation.lease?.waitingSlot == true { return Self.waitingForSlot }
        if let cap = Self.capNotice(refused: capRefused, files: center.drafts.draft(conversation.conversationID ?? 0).attachments) {
            return cap
        }
        return nil
    }

    @ViewBuilder
    private func placeholder(_ host: TowerHost, online: Bool) -> some View {
        Group {
            if conversation.conversationID == nil {
                VStack(spacing: Spacing.regular) {
                    Text(ChatText.newChatTitle(host)).font(TypeScale.screenTitle)
                    Text(Self.newChatLine).font(TypeScale.meta).foregroundStyle(.secondary)
                }
            } else if let id = conversation.conversationID, conversation.feed == nil {
                if online, center.client.unanswered.contains(id) {
                    // Mockup 2g: no feed within the patience.
                    VStack(spacing: Spacing.regular) {
                        Text(ChatText.noAnswer(host)).font(TypeScale.meta).foregroundStyle(.secondary)
                        Button(ChatsGateModel.retry) { center.client.retryFeed(id) }
                            .buttonStyle(SecondaryActionStyle())
                            .frame(maxWidth: PhoneMetrics.gateButton)
                    }
                } else {
                    Text(online ? ChatText.opening(host) : ChatText.neverLoaded(host))
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                        .allowsHitTesting(false)
                }
            }
        }
        .multilineTextAlignment(.center)
        .padding(.horizontal, Spacing.large)
    }

    private var imageRoom: Int { Self.imageRoom(center.drafts.draft(conversation.conversationID ?? 0).attachments) }

    /// The images the draft still has room for.
    static func imageRoom(_ files: [ComposerAttachment]) -> Int {
        max(0, ComposerAttachment.imageLimit - files.filter(\.isImage).count)
    }

    /// "Up to 4 images" after a refused pick or paste, while the draft is still full (the off + says it otherwise).
    static func capNotice(refused: Bool, files: [ComposerAttachment]) -> String? {
        refused && imageRoom(files) == 0 ? ComposerAttachment.imageLimitNotice : nil
    }

    /// Stages a picked or pasted file into the draft; an image past the 4 is refused with "Up to 4 images", so a
    /// paste over the cap keeps the first ones that fit. The refusal, or nil.
    static func stageImage(_ data: Data, name: String, center: ChatsCenter, conversation key: Int64) -> String? {
        if ChatAttachmentPrep.isImage(data), imageRoom(center.drafts.draft(key).attachments) == 0 {
            return ComposerAttachment.imageLimitNotice
        }
        return center.attach(data: data, fileName: name, conversation: key)
    }

    /// Files wait in the draft: a saved chat may send them with no text.
    private var hasFiles: Bool { !center.drafts.draft(conversation.conversationID ?? 0).attachments.isEmpty }

    /// The files waiting to go with the next send (mockup 2b's pills), as the shared composer's chips.
    private var draftFiles: ChatComposerShellFiles? {
        let key = conversation.conversationID ?? 0
        return Self.draftFiles(center.drafts.draft(key).attachments, center: center, conversation: key)
    }

    /// The draft's files as the shared chips: their upload state (an upload in flight shows progress and cannot be
    /// removed), Retry on a refused one. A chip's id is the file's place in the draft. Nil without files.
    /// `waiting`: the ids of pills on their way with a message, which cannot be removed (`InboxTuneSession.waitingFiles`).
    static func draftFiles(
        _ files: [ComposerAttachment], waiting: Set<String> = [], center: ChatsCenter, conversation key: Int64
    ) -> ChatComposerShellFiles? {
        guard !files.isEmpty else { return nil }
        var uploading: Set<Int64> = []
        var failed: Set<Int64> = []
        var held: Set<Int64> = []
        for (index, file) in files.enumerated() {
            if waiting.contains(file.id) { held.insert(Int64(index)) }
            switch file.state {
            case .uploading: uploading.insert(Int64(index))
            case .failed: failed.insert(Int64(index))
            case .ready, .uploaded: break
            }
        }
        let chips = files.enumerated().map { index, file in
            ChatComposerAttachment(id: Int64(index), name: file.name, mime: file.mime, size: file.size)
        }
        let fileID: (Int64) -> String? = { index in files.indices.contains(Int(index)) ? files[Int(index)].id : nil }
        return ChatComposerShellFiles(
            attachments: chips,
            progress: AttachmentProgress(removing: held, failed: failed, uploading: uploading),
            onRemove: { index in if let id = fileID(index), !waiting.contains(id) { center.removeAttachment(id, conversation: key) } },
            onRetry: { index in if let id = fileID(index) { center.retryAttachment(id, conversation: key) } }
        )
    }

    private func partActions(_ inputs: ChatsGateInputs) -> ChatPartActions {
        let client = center.client
        let permissions = inputs.grant?.permissionsAllowed ?? false
        let host = inputs.host
        let retryDismiss = inputs.heartbeat?.capabilities?.chatRetryAndDismiss == true
        let always = inputs.heartbeat?.capabilities?.builtinAlwaysOn == true
        return ChatPartActions(
            openURL: { openURL($0) },
            copy: { UIPasteboard.general.string = $0 },
            openArtifact: { artifact = $0 },
            openSources: { sources = $0 },
            approvals: approvals(client: client, permissions: permissions, host: host, retryDismiss: retryDismiss,
                                 builtinAlways: always)
        )
    }

    /// The approval card's services on the phone (ask #1411): the hub's `chat_action_answer` and the card's state line
    /// — no editing (the relay answer has no patch), no Approve all. Retry and Dismiss (mobile Inbox spec §12.9, ask
    /// #1553) go as `chat_action_answer` `retry` / `dismiss`; the card says where to do them instead without the grant
    /// or the hub's `chat_actions` (`ChatApprovalCardModel.settledNote`).
    static func approvals(
        client: RelayChatClient,
        permissions: Bool,
        host: TowerHost,
        retryDismiss: Bool,
        runningTurnID: String?,
        builtinAlways: Bool = false
    ) -> ChatApprovalServices {
        var services = ChatApprovalServices(
            decide: { action, answer in
                switch answer {
                case .approve(nil): Task { await client.decide(action, .approve, permissions: permissions) }
                case .answer(let browser): Task { await client.decide(action, .answer(browser), permissions: permissions) }
                case .reject: Task { await client.decide(action, .reject, permissions: permissions, retryDismiss: retryDismiss) }
                // The relay answer carries no patch: an edited approve is never sent as a plain one.
                case .approve(_?): break
                }
            },
            state: { action in client.approvalCard(action, permissions: permissions, host: host, retryDismiss: retryDismiss).state },
            // Allow always (#2595) only to a hub that takes it (`builtin_always`); an older one offers Allow and Deny.
            approveAlways: builtinAlways
                ? { action in Task { await client.decide(action, .approveAlways, permissions: permissions) } } : nil,
            retry: { action in Task { await client.decide(action, .retry, permissions: permissions, retryDismiss: retryDismiss) } },
            dismiss: { action in Task { await client.decide(action, .dismiss, permissions: permissions, retryDismiss: retryDismiss) } },
            sessionHoldsCall: { ConnectorCallProposal.sessionHolds($0, runningTurnID: runningTurnID) }
        )
        // Reject on a failed row only to a hub that takes Retry and Dismiss (`chat_actions`) — an older one never asked.
        services.rejectsFailures = retryDismiss
        services.answersBrowserGrant = true
        return services
    }

    private func approvals(
        client: RelayChatClient, permissions: Bool, host: TowerHost, retryDismiss: Bool, builtinAlways: Bool
    ) -> ChatApprovalServices {
        Self.approvals(client: client, permissions: permissions, host: host, retryDismiss: retryDismiss,
                       runningTurnID: conversation.runningTurnID, builtinAlways: builtinAlways)
    }

    private func keepDraft() {
        center.keepDraft(conversation.conversationID ?? 0, text: composer.draft, quotes: composer.quotes,
                         clientKey: composer.keptDraft.clientKey)
    }

    // MARK: - Files

    /// Prepares and stages a picked or pasted file into the draft: it uploads with the next send (`chat_attachment`
    /// first). False when refused (the reason shows over the feed).
    @discardableResult
    private func attach(data: Data, fileName: String) -> Bool {
        let notice = Self.stageImage(data, name: fileName, center: center, conversation: conversation.conversationID ?? 0)
        show(notice)
        return notice == nil
    }

    private func add(_ pick: ImagePick) {
        Self.stage(pick, center: center, conversation: conversation.conversationID ?? 0).forEach(show)
    }

    /// One staged file's outcome over the feed: "Up to 4 images" while the draft stays full, any other refusal as
    /// the attach line, a staged file clearing it.
    private func show(_ notice: String?) {
        if notice == ComposerAttachment.imageLimitNotice { capRefused = true } else { attachNotice = notice }
    }

    /// Stages what the + menu picked (camera, library, paste, Files) into the draft of `key`: each file's refusal or
    /// nil, in order, plus "photos not loaded" after a library pick that lost some. The main chat and the Watchman
    /// chat share it.
    static func stage(_ pick: ImagePick, center: ChatsCenter, conversation key: Int64) -> [String?] {
        func one(_ data: Data, _ name: String) -> String? { stageImage(data, name: name, center: center, conversation: key) }
        switch pick {
        case let .camera(data):
            return [one(data, photoName)]
        case let .library(images, failed):
            var notices = images.enumerated().map { index, data in
                one(data, "Photo \(index + 1).\((PastedImageName.for(data) as NSString).pathExtension)")
            }
            if failed > 0 { notices.append(ImagePick.photosNotLoaded) }
            return notices
        case let .pasted(images):
            return images.map { one($0, PastedImageName.for($0)) }
        case let .files(urls):
            return urls.map { url in
                let scoped = url.startAccessingSecurityScopedResource()
                defer { if scoped { url.stopAccessingSecurityScopedResource() } }
                guard let data = try? Data(contentsOf: url) else { return ChatSendCoordinator.couldNotSend }
                return one(data, url.lastPathComponent)
            }
        }
    }
}

/// An answer's sources, grouped as on the Mac (`ChatSourceGrouping`); a source with a link opens it.
struct ChatSourcesList: View {
    static let title = "Sources"

    let sources: [ChatSource]
    let open: (URL) -> Void

    var body: some View {
        NavigationStack {
            List {
                ForEach(ChatSourceGrouping.groups(sources)) { group in
                    Section(group.name) {
                        ForEach(Array(group.sources.enumerated()), id: \.offset) { _, source in
                            row(source)
                        }
                    }
                }
            }
            .navigationTitle(Self.title)
            .navigationBarTitleDisplayMode(.inline)
        }
    }

    @ViewBuilder
    private func row(_ source: ChatSource) -> some View {
        let label = VStack(alignment: .leading, spacing: Spacing.tight) {
            Text(ChatSourceGrouping.displayTitle(source)).font(TypeScale.rowTitle).lineLimit(2)
            if let snippet = source.snippet, !snippet.isEmpty {
                Text(snippet).font(TypeScale.meta).foregroundStyle(.secondary).lineLimit(2)
            }
        }
        if let url = SourceLinkResolver.url(for: source, jiraSiteURL: nil) {
            Button { open(url) } label: { label }.buttonStyle(.plain)
        } else {
            label
        }
    }
}

/// The nav-bar chip while the hub does not answer (mockup 2e): "asleep" or "offline", in the Mac status chip's tone.
struct ChatNavChip: Equatable {
    static let asleep = "asleep"
    static let offline = "offline"

    let word: String
    let tone: PhoneTone

    /// Nil while the hub answers.
    init?(mac: MacReachability, relayUnreachable: Bool) {
        switch mac {
        case .online:
            guard relayUnreachable else { return nil }
            (word, tone) = (Self.offline, .secondary)
        case .asleep:
            (word, tone) = (Self.asleep, .gray)
        case .offline:
            (word, tone) = (Self.offline, .secondary)
        }
    }
}

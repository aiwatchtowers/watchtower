import ChatUI
import ChatWire
import Foundation
import GRDB
import Observation
import WatchtowerChatText
import WatchtowerCore

struct ChatMessage: Identifiable, Equatable {
    let id: UUID
    var role: Role
    var text: String
    var timestamp: Date
    var isStreaming: Bool
    var turnID: String?

    enum Role: Equatable {
        case user
        case assistant
        case system
    }
}

/// The main AI Chat's window shell (unified chat spec §6.2): the chat itself runs in the daemon's engine and reaches
/// the app over chat.sock (`SocketChatClient`); its feed, list, composer and turn operations are ChatUI's models
/// (`ChatConversationModel`, `ChatComposerModel`, `ChatListModel`). What stays here is the window: which chat, the
/// landing or a project page is shown, the inspector (artifact panel, sources), the provider pill and the ⌘/ panel's
/// screen context. Nothing here writes a chat row (D3): every write is an engine operation.
@MainActor
@Observable
final class ChatViewModel {
    /// The app's two chats over one client: the work chat (the Chats tab, ⌘/) and the help chat (quiet start spec §4.1).
    /// Each keeps what it remembers between launches under its own keys, so neither discards the other's unsent new chat.
    /// Help has no right panel: its answers' sources show over its feed, and what needs the room opens in Chats
    /// (`onOpenInChats`). It has one box, which goes along from chat to chat (`moveBox`).
    enum Role { case work, help }

    let role: Role
    @ObservationIgnored let client: any ChatClient
    let list: ChatListModel
    /// The conversation on screen (nil id: the landing or a project page, whose first send creates one).
    private(set) var conversation: ChatConversationModel
    private(set) var composer: ChatComposerModel
    /// The draft `composer` shows, for the field's chips and undo stack (#2833 I1): a saved chat's id, or the
    /// landing's own key. It changes only when another draft takes the composer (`show`), never on the landing's first
    /// keystroke making its chat, so the owner keeps typing in the same draft; a landing after that chat is a new one.
    private(set) var composerDraftKey = "new.0"
    @ObservationIgnored private var landingDrafts = 0
    /// The open chat's agent actions (approvals stay on the Mac's `actions approve|reject`, D12).
    let actionFeed: AgentActionFeed
    @ObservationIgnored let artifactWriter: ChatArtifactWriter

    /// The landing (new-chat composer + recent chats) is shown instead of a conversation; a project page is the
    /// landing too, bound to its project.
    private(set) var isOnLanding = true
    private(set) var openProjectID: Int64?
    /// The project the landing's first send makes its chat in (the project page, or `+`/⌘N in the panel's project).
    private(set) var landingProjectID: Int64?
    /// A new value puts the keyboard in the composer.
    private(set) var composerFocusRequest: UUID?
    /// A new value takes the chat's feed to its end.
    private(set) var feedEndJumps = 0
    /// A project New Project… just made: its page opens with the name field focused.
    var projectNameFocusRequest: Int64?
    /// The shell's own error line (a failed project write, an attachment that could not be staged).
    private(set) var shellError: String? {
        didSet { if shellError != nil { wantsExpandedInspector = false } }
    }
    /// What the chat's error strip says: the shell's own error, and that an edit out of sight is not saved. Setting it
    /// sets the shell's error; the other follows from the edits.
    var errorMessage: String? {
        get {
            let lines = [shellError, unsavedEditLine].compactMap { $0 }
            return lines.isEmpty ? nil : lines.joined(separator: "\n")
        }
        set { shellError = newValue }
    }

    // MARK: Routing

    /// The provider/model pill, its lines and fallback card (ChatUI's, shared with the phone): the landing's pick and
    /// an open chat's live with its composer. Its catalog is `ai models` and `ai routing-status`, re-read on a chat
    /// change, on app activation and at a turn's end (`refreshRoutingStatus`).
    let routing: ChatRoutingModel
    @ObservationIgnored private let preferredProviderSource: (() -> AIProvider)?
    @ObservationIgnored private var configuredPreferred: AIProvider
    private var preferredProvider: AIProvider { preferredProviderSource?() ?? configuredPreferred }
    @ObservationIgnored private var readingRoutingStatus = false
    /// Rebuilds the menu when the agent registry is replaced: its providers are the registry's LLM rows.
    @ObservationIgnored private var registryObserver: NotificationObservers?

    // MARK: Helpers

    /// The helper whose feed stands in place of the chat's (spec 2026-12-19-chat-finish §6). In memory only: the app
    /// opens on the chat.
    private(set) var openedHelper: OpenedHelper?
    /// What the owner opened on the live line: the answer's steps, the list's finished part.
    let livePanes = WorkchatPaneMemory()

    // MARK: Inspector

    /// The reply being written that the panel's rows were last read for; nil with none.
    @ObservationIgnored private var panelReplyID: Int64?
    /// The passage edits (`artifact_edit`) of the panel's artifact its rows were last read for, of every reply.
    @ObservationIgnored private var panelEdits: [PanelEdit] = []
    /// What `feedChanged()` last worked from; nil after a chat switch.
    @ObservationIgnored private var seenFeed: SeenFeed?
    /// The edits left open in panels no longer shown.
    @ObservationIgnored private let keptEdits = KeptArtifactEdits()

    /// Every way out of the panel sets this, and the rule lives here: an edit left open is kept for its chat and
    /// artifact, and `openArtifact` brings it back.
    private(set) var artifactPanel: ArtifactPanelModel? {
        didSet {
            if oldValue !== artifactPanel {
                if let oldValue { keptEdits.keep(oldValue) }
                panelEdits = editsOfPanel()
            }
            collapseInspectorIfClosed()
        }
    }
    private(set) var sourcesPanel: ChatSourcesSelection? {
        didSet { collapseInspectorIfClosed() }
    }
    private(set) var preferredInspectorMode: ChatInspectorMode = .artifacts
    /// The right panel is open, in every chat and after a restart. The browser that opened by itself does not set it: that
    /// panel is its own chat's.
    private(set) var isInspectorOpen: Bool {
        didSet {
            guard isInspectorOpen != oldValue else { return }
            if isInspectorOpen {
                defaults.set(true, forKey: inspectorOpenKey)
            } else {
                defaults.removeObject(forKey: inspectorOpenKey)
            }
        }
    }
    private var inspectorOpenKey: String { Self.savedKey("inspectorOpen", role: role, dbPool) }
    /// The key of something this model remembers between launches: per workspace, and never the other model's.
    static func savedKey(_ name: String, role: Role, _ pool: DatabasePool) -> String {
        "chat.\(role == .help ? "help." : "")\(name).\(pool.path)"
    }
    /// What the Artifacts tab shows in each chat (memory only); none is the list.
    private var artifactsPlaces: [Int64: ChatArtifactsPlace] = [:]
    /// The artifacts of the chat on screen.
    let artifactList: ChatArtifactListModel
    /// The open panel takes the conversation's place. Never without a panel: the browser's closes with its
    /// browser too, and another chat has its own.
    var isInspectorExpanded: Bool { wantsExpandedInspector && inspectorMode != nil }
    private var wantsExpandedInspector = false
    /// The agent browser's panels (#3215); a chat's is its own, so it is as it was after another chat.
    @ObservationIgnored var browserPanels = AgentBrowserHome.panels
    private(set) var gmailConnected = false
    private(set) var slackLinks: SlackLinkResolver?
    /// What the owner opened or left in each chat while an answer ran there: that answer does not go against it.
    @ObservationIgnored private var artifactChoices: [Int64: ArtifactAnswerChoice] = [:]

    /// The whole text of a reply the feed cut at its 40 000-character cap (`textCut`): the Mac shows whole answers,
    /// as before the engine. Read from the database once the reply is final.
    private(set) var fullTexts: [Int64: String] = [:]
    /// The reply as it was when its whole text was asked for.
    @ObservationIgnored private var fullTextSources: [Int64: ChatFeed.Message] = [:]
    /// The last read of cut replies' whole texts (tests await it).
    @ObservationIgnored private(set) var fullTextLoad: Task<Void, Never>?
    /// The drafts of the chats left with something in the composer, whole (text, quotes, files, mentions, skill;
    /// memory only): the files stay attached on the engine for the chat's next send.
    @ObservationIgnored private var drafts: [Int64: ChatComposerDraft] = [:]
    @ObservationIgnored private var landingDraftText = ""
    /// The chat the landing made on its first keystroke (so its session warms up) and has not sent in yet: it is
    /// discarded (deleted only while untouched) when the landing leaves it. Kept per workspace, so one abandoned by
    /// quitting goes at the next launch.
    private(set) var landingDraftID: Int64? {
        didSet { if savedLandingDraft?.id != landingDraftID { savedLandingDraft = nil } }
    }
    /// `landingDraftID` as it is saved; nil until the database told when the chat was created (`saveLandingDraft`).
    @ObservationIgnored private var savedLandingDraft: SavedChat? {
        didSet {
            if let savedLandingDraft {
                defaults.set(savedLandingDraft.defaultsValue, forKey: landingDraftKey)
            } else {
                defaults.removeObject(forKey: landingDraftKey)
            }
        }
    }
    /// Landing drafts left before they were saved.
    @ObservationIgnored private var draftsLeftUnsaved: Set<Int64> = []
    @ObservationIgnored private var makingLandingDraft = false
    @ObservationIgnored private var engineCalls: [Task<Void, Never>] = []
    @ObservationIgnored private var turnIDLoad: Task<Void, Never>?
    @ObservationIgnored private let defaults: UserDefaults
    private var landingDraftKey: String { Self.savedKey("landingDraft.engine", role: role, dbPool) }
    /// Draft chats left behind whose discard the engine has not answered yet (kept per workspace, so neither a
    /// quit nor a crash leaves an empty chat): sent again on every `.connected` and at the next start, each only while
    /// it is still the same chat.
    private(set) var draftsToDiscard: Set<SavedChat> {
        get { Set((defaults.array(forKey: draftsToDiscardKey) ?? []).compactMap(SavedChat.init(defaultsValue:))) }
        set {
            if newValue.isEmpty {
                defaults.removeObject(forKey: draftsToDiscardKey)
            } else {
                defaults.set(newValue.map(\.defaultsValue), forKey: draftsToDiscardKey)
            }
        }
    }
    private var draftsToDiscardKey: String { Self.savedKey("landingDraftsToDiscard.engine", role: role, dbPool) }
    /// The latest discard pass; the next one starts after it, so passes never overlap and none is skipped.
    @ObservationIgnored private var discardFlush: Task<Void, Never>?
    @ObservationIgnored private var reachabilityWatch: Task<Void, Never>?

    // MARK: Between Chats and help

    /// What help does not show itself.
    enum OpenInChats {
        /// An artifact, on `version` when an edit card opened it.
        case artifact(key: String, version: Int?)
        /// The browser of the chat whose agent asks for a sign-in.
        case browser(AgentAction)
    }

    /// Help's way to show something in Chats; nil for the work chat.
    @ObservationIgnored var onOpenInChats: ((OpenInChats) -> Void)?
    /// A chat came on screen by a pick or a link, also the one that was there.
    @ObservationIgnored var onSelected: ((Int64) -> Void)?
    /// The guide sections of the ready questions, shared by both models.
    @ObservationIgnored var guides: HelpGuideLinks?
    /// A chat opened from another tab: entering Chats leaves it on screen, however old it is.
    @ObservationIgnored private var openedFromElsewhere: Int64?

    /// The reply whose actions "Review actions" shows, and those actions' ids.
    private(set) var reviewedMessageID: Int64?
    private(set) var reviewedActionIDs: [Int64] = []
    /// The turn ids of the chat's stored messages: a proposal whose turn has none is from an interrupted turn.
    private(set) var messageTurnIDs: Set<String> = []

    @ObservationIgnored let dbPool: DatabasePool
    @ObservationIgnored private let cliRunner: CLIRunnerProtocol?
    @ObservationIgnored private let uiClock: any ChatUIClock
    /// Retry / Start on the state line: the app's start chain.
    @ObservationIgnored var onStartDaemon: (() -> Void)? {
        didSet { conversation.onStartDaemon = onStartDaemon }
    }

    init(
        client: any ChatClient,
        dbPool: DatabasePool,
        provider: AIProvider,
        cliRunner: CLIRunnerProtocol? = nil,
        preferredProviderSource: (() -> AIProvider)? = nil,
        clock: any ChatUIClock = ContinuousChatUIClock(),
        defaults: UserDefaults = .standard,
        role: Role = .work,
        sharedList: ChatListModel? = nil
    ) {
        self.role = role
        self.client = client
        self.defaults = defaults
        self.dbPool = dbPool
        self.cliRunner = cliRunner
        self.uiClock = clock
        self.configuredPreferred = provider
        self.preferredProviderSource = preferredProviderSource
        list = sharedList ?? ChatListModel(client: client, clock: clock)
        let conversation = ChatConversationModel(client: client, conversationID: nil, clock: clock)
        self.conversation = conversation
        let composer = ChatComposerModel(conversation: conversation)
        self.composer = composer
        let owner = ChatViewModelRef()
        routing = ChatRoutingModel(client: client, composer: { owner.vm?.composer ?? composer },
                                   onRefresh: { await owner.vm?.refreshRoutingStatus() })
        actionFeed = AgentActionFeed(dbPool: dbPool, cliRunner: cliRunner)
        artifactWriter = ChatArtifactWriter(client: client)
        artifactList = ChatArtifactListModel(db: dbPool)
        isInspectorOpen = role == .work && defaults.bool(forKey: Self.savedKey("inspectorOpen", role: role, dbPool))
        owner.vm = self
        routing.configuredPreferred = preferredProvider.rawValue
        routing.catalog = routingCatalog(status: nil, statusError: nil)
        registryObserver = NotificationObservers([NotificationCenter.default.addObserver(
            forName: AgentRegistry.didReplace, object: AgentRegistry.shared, queue: nil
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.registryReplaced() }
        }])
        wire(conversation)
        followStartedTurns(composer)
        // A shared list tells its first model; help has no artifact edits.
        if sharedList == nil { list.onDeleted = { [weak self] id in self?.dropEdits(conversationID: id) } }
        actionFeed.onRowsChanged = { [weak self] in self?.feedChanged() }
    }

    // MARK: - Derived state

    var conversationID: Int64? { conversation.conversationID }

    /// The list's row of the chat on screen.
    var currentConversation: ChatList.Conversation? {
        guard let id = conversationID else { return nil }
        return list.store.list?.conversations.first { $0.id == id }
    }

    /// The chat on screen's title: the feed's, else the list's.
    var title: String? {
        let feedTitle = conversation.feed?.conversation.title ?? ""
        return feedTitle.isEmpty ? currentConversation?.title : feedTitle
    }

    var projects: [ChatList.Project] { list.store.list?.projects ?? [] }

    /// A turn runs in the chat on screen (whoever started it), or a send is on its way.
    var isBusy: Bool { conversation.isTurnRunning || composer.isSending }

    /// The feed's messages, a cut reply's whole text put back.
    var messages: [ChatFeed.Message] {
        conversation.messages.map { message in
            guard message.textCut, let full = fullTexts[message.id] else { return message }
            return Self.replacingText(of: message, with: full)
        }
    }

    /// A turn of `id` runs now (the panel's answering state, the Inbox strip's "the session holds it").
    func isAnswering(conversationID id: Int64) -> Bool {
        if id == conversationID, conversation.isTurnRunning { return true }
        return list.store.list?.conversations.first { $0.id == id }?.state == .answering
    }

    /// The running turn's id of `id`'s chat: the feed's for the chat on screen, else the engine's list row (every
    /// main chat with a turn running names it).
    func runningTurnID(conversationID id: Int64) -> String? {
        if id == conversationID, let turn = conversation.runningTurnID { return turn }
        return list.store.list.flatMap { AppState.runningTurns(in: $0)[id] }
    }

    /// Whether the live session that proposed `action` still holds it: its chat runs that very turn.
    func holdsSessionCall(_ action: AgentAction) -> Bool {
        ConnectorCallProposal.sessionHolds(action, runningTurnID: runningTurnID(conversationID: action.conversationID))
    }

    /// The conversation is the one on screen: shown, not the landing or a project page.
    func isShowing(conversationID id: Int64) -> Bool {
        !isOnLanding && openProjectID == nil && conversationID == id
    }

    /// Text, quotes or attachments typed but not sent.
    var hasUnsentInput: Bool {
        !composer.draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || !composer.attachments.isEmpty
            || !composer.quotes.isEmpty
    }

    // MARK: - Lifecycle

    /// Starts the list and the open chat's subscriptions (the window opened).
    func start() {
        list.start()
        conversation.start()
        // A landing draft left by a quit or a crash: discarded first (the engine deletes it only while it has no
        // message and no attachment); it is dropped only once the engine answered. The bare ids an earlier version saved
        // are dropped, from both keys: their chats stay.
        draftsToDiscard = draftsToDiscard
        if let left = SavedChat(defaultsValue: defaults.object(forKey: landingDraftKey)) { draftsToDiscard.insert(left) }
        defaults.removeObject(forKey: landingDraftKey)
        let reachability = client.reachability
        reachabilityWatch?.cancel()
        reachabilityWatch = Task { [weak self] in
            for await state in reachability where state == .connected {
                guard let self else { return }
                await self.flushDiscards()
            }
        }
        // Only a leftover from an earlier run: a discard queued later starts its own pass.
        if !draftsToDiscard.isEmpty {
            engineCalls.append(Task { [weak self] in await self?.flushDiscards() })
        }
    }

    /// The first keystroke (or an open chat): the landing makes its chat now and the engine starts its session, so
    /// the first answer does not wait for a spawn; an open chat's session is warmed too. Never evicts anything.
    func draftStarted() async {
        if let id = conversationID {
            if !isOnLanding || id == landingDraftID { warm(id) }
            return
        }
        guard isOnLanding, !makingLandingDraft else { return }
        makingLandingDraft = true
        defer { makingLandingDraft = false }
        composer.projectID = landingProjectID
        composer.routing = routing.request
        guard let id = await composer.prepareConversation() else { return }
        landingMade(draft: id)
        warm(id)
    }

    private func landingMade(draft id: Int64) {
        landingDraftID = id
        engineCalls.append(Task { [weak self] in await self?.saveLandingDraft(id) })
    }

    /// Saves the landing's new draft with when it was created. One that cannot be read now is read again when the landing
    /// leaves it; failing that too, it is never discarded, only left empty.
    private func saveLandingDraft(_ id: Int64) async {
        let saved: SavedChat?
        do {
            saved = try await dbPool.read { try SavedChat.read($0, id: id) }
        } catch {
            NSLog("[Watchtower] the new chat's draft was not saved: %@", error.localizedDescription)
            return
        }
        let wasLeft = draftsLeftUnsaved.remove(id) != nil
        guard let saved else { return }
        if landingDraftID == id {
            savedLandingDraft = saved
        } else if wasLeft {
            draftsToDiscard.insert(saved)
            await flushDiscards()
        }
    }

    private func warm(_ id: Int64) {
        let request = conversationID == nil || id == landingDraftID ? routing.request : nil
        fireAndForget(.warm(conversationID: id, routing: request))
    }

    /// The landing's draft chat, left without a send: discarded by the engine while it is untouched.
    private func discardLandingDraft(except keep: Int64? = nil) {
        guard let draft = landingDraftID, draft != keep else { return }
        if let savedLandingDraft {
            draftsToDiscard.insert(savedLandingDraft)
        } else {
            draftsLeftUnsaved.insert(draft)
            engineCalls.append(Task { [weak self] in await self?.saveLandingDraft(draft) })
        }
        landingDraftID = nil
        engineCalls.append(Task { [weak self] in await self?.flushDiscards() })
    }

    /// Sends every pending discard; a chat leaves the list once the engine answered it (applied, or the chat is
    /// gone already), or the database has another chat or none under its id. A lost connection, or a database that
    /// cannot be read now, keeps it for the next `.connected`. A pass already under way is awaited
    /// first, then this one runs over what is still pending: returning means every earlier pass has finished.
    func flushDiscards() async {
        let previous = discardFlush
        let pass = Task { [weak self] in
            await previous?.value
            await self?.sendDiscards()
        }
        discardFlush = pass
        await pass.value
    }

    private func sendDiscards() async {
        for draft in draftsToDiscard.sorted(by: { $0.id < $1.id }) {
            guard let isCurrent = try? await dbPool.read({ try draft.isCurrent($0) }) else { continue }
            guard isCurrent else {
                draftsToDiscard.remove(draft)
                continue
            }
            switch try? await client.send(.manage(conversationID: draft.id, op: .discard, title: nil, projectID: nil)) {
            case .applied?, .refused("not_found", _)?:
                draftsToDiscard.remove(draft)
            case .refused?, nil:
                continue
            }
        }
    }

    /// An engine operation nobody waits for (a warm-up, a draft's discard); a failure changes nothing on screen.
    private func fireAndForget(_ op: ChatOperation) {
        let client = client
        engineCalls.append(Task { _ = try? await client.send(op) })
    }

    /// Returns once every fire-and-forget operation so far was answered (tests).
    func engineCallsSettled() async {
        let calls = engineCalls
        engineCalls = []
        for call in calls { await call.value }
        await turnIDLoad?.value
        if !engineCalls.isEmpty { await engineCallsSettled() }
    }

    // MARK: - Conversations

    /// Shows `id`; the composer's draft of the chat left behind is kept for it.
    func select(conversationID id: Int64) {
        defer { onSelected?(id) }
        discardLandingDraft(except: id)
        openProjectID = nil
        isOnLanding = false
        landingProjectID = nil
        guard id != conversationID else { return }
        show(id)
        warm(id)
    }

    /// `select` from another tab, which goes to Chats next.
    func selectFromElsewhere(conversationID id: Int64) {
        openedFromElsewhere = id
        select(conversationID: id)
    }

    /// A new chat now (the Inbox's Discuss): created by the engine, then shown.
    @discardableResult
    func newConversation(projectID: Int64? = nil) async -> Int64? {
        do {
            switch try await client.send(.new(projectID: projectID, routing: routing.request)) {
            case .applied(.conversation(let id)):
                select(conversationID: id)
                return id
            case let .refused(_, message):
                errorMessage = "Couldn't start a new chat: \(message)"
            case .applied:
                errorMessage = "Couldn't start a new chat."
            }
        } catch {
            errorMessage = "Couldn't start a new chat: \(error.localizedDescription)"
        }
        return nil
    }

    /// The landing: ⌘N, New Chat, and a tab entry outside the resume window. `projectID` is where its first send
    /// makes the chat.
    func showLanding(inProject projectID: Int64? = nil) {
        if let draft = landingDraftID, conversationID == draft, composer.projectID == projectID {
            closeHelper()
            // The landing's own draft in this project stays its draft.
            openProjectID = nil
            isOnLanding = true
            return
        }
        discardLandingDraft()
        openProjectID = nil
        isOnLanding = true
        landingProjectID = projectID
        guard conversationID != nil else {
            composer.projectID = projectID
            return
        }
        show(nil)
    }

    /// A project page; its composer is the landing's, in this project.
    func openProject(_ id: Int64) {
        closeHelper()
        let keepsDraft = conversationID != nil && conversationID == landingDraftID && composer.projectID == id
        if !keepsDraft {
            discardLandingDraft()
            if conversationID != nil { show(nil) }
        }
        openProjectID = id
        isOnLanding = true
        landingProjectID = id
        composer.projectID = id
        artifactPanel = nil
        sourcesPanel = nil
    }

    /// The Chats panel's level changed: a landing or project page in another project gives way to the plain landing.
    func panelLevelChanged(to projectID: Int64?) {
        guard let landing = landingProjectID, landing != projectID else { return }
        if isOnLanding {
            showLanding(inProject: nil)
        } else {
            landingProjectID = nil
        }
    }

    /// Entering the Chat tab (owner decision 2026-09-28): reopen the last conversation when `ChatLandingPolicy` says
    /// so, otherwise the landing. An open project page, and a landing with unsent input, stay.
    /// `rememberedCreatedAt` is when the remembered chat was created, if that was saved.
    func enterTab(rememberedConversationID: Int64?, rememberedCreatedAt: Double? = nil, lastViewedAt: Date?, now: Date) {
        defer { openedFromElsewhere = nil }
        if let opened = openedFromElsewhere, isShowing(conversationID: opened) { return }
        guard openProjectID == nil else { return }
        let unsent = hasUnsentInput
        if isOnLanding, unsent { return }
        let id = conversationID ?? rememberedConversationID.flatMap {
            isRemembered($0, createdAt: rememberedCreatedAt, viewedAt: lastViewedAt) ? $0 : nil
        }
        let viewedAt = id == rememberedConversationID ? lastViewedAt : nil
        let last = id.flatMap { id in
            list.store.list?.conversations.first { $0.id == id }.map {
                ChatLandingPolicy.LastConversation($0, isStreaming: isAnswering(conversationID: id))
            }
        }
        switch ChatLandingPolicy.decide(last: last, lastViewedAt: viewedAt, hasUnsentInput: unsent, now: now) {
        case .resume(let id): select(conversationID: id)
        case .landing: showLanding(inProject: landingProjectID)
        }
    }

    /// Whether chat `id` is still the remembered one: another database at this path has another chat under that id. Without
    /// a saved creation time (an earlier version's note) it must at least be older than its last view, which no chat made
    /// after Start fresh is. One that cannot be read is not opened.
    private func isRemembered(_ id: Int64, createdAt: Double?, viewedAt: Date?) -> Bool {
        guard let chat = try? dbPool.read({ try SavedChat.read($0, id: id) }) else { return false }
        if let createdAt { return chat.createdAt == createdAt }
        return viewedAt.map { chat.createdAt <= $0.timeIntervalSince1970 } ?? false
    }

    /// The chat on screen, to be remembered with when it was created; nil on the landing, or when it cannot be read.
    func shownChat() async -> SavedChat? {
        guard !isOnLanding, let id = conversationID else { return nil }
        return try? await dbPool.read { try SavedChat.read($0, id: id) }
    }

    /// The ⌘/ popup opens over this chat: outside any project, then the tab's resume decision.
    func enterHelpPopup(rememberedConversationID: Int64?, rememberedCreatedAt: Double? = nil, lastViewedAt: Date?, now: Date) {
        if isOnLanding, landingProjectID != nil { showLanding(inProject: nil) }
        guard conversationID == nil else { return }
        enterTab(rememberedConversationID: rememberedConversationID, rememberedCreatedAt: rememberedCreatedAt,
                 lastViewedAt: lastViewedAt, now: now)
    }

    /// A conversation was deleted or archived: stop showing it (the landing takes its place).
    func forget(conversationID id: Int64) {
        drafts[id] = nil
        guard id == conversationID else { return }
        isOnLanding = true
        show(nil)
    }

    /// Opens a search hit's chat and brings its message into view: the conversation's focus (ChatUI's
    /// `followFocus`, run by the thread view whenever the loaded messages change) pages back until it is loaded.
    func open(_ hit: ChatSearch.Hit) {
        select(conversationID: hit.conversationID)
        closeHelper()
        conversation.focusMessageID = hit.messageID
    }

    // MARK: - Turns

    /// Sends the composer (its model sends the picked mentions still in the text and the `/` skill); the ⌘/ panel's
    /// `screen` is prefixed to the provider text only and never stored.
    func sendDraft(screen: ScreenContext? = nil) async {
        let wasLanding = isOnLanding
        if conversationID == nil { composer.routing = routing.request }
        let before = conversation
        let sent = await composer.send(screenContext: screen?.block)
        guard sent else { return }
        sendApplied(wasLanding: wasLanding, before: before)
    }

    /// Sends a question asked outside the chat (the "?" card) as its own message; the box stays as it is. One that does
    /// not go joins the box. `guide`: a ready question's section, offered under its reply when the provider could not
    /// answer (`guideSection(under:)`).
    func ask(_ question: String, guide: GuideSection?, screen: ScreenContext?) async {
        // Its answer is in the feed.
        closeHelper()
        if role == .help { sourcesPanel = nil }
        // An expanded right panel covers the chat in Chats: neither the answer nor an unsent question would be seen.
        wantsExpandedInspector = false
        let key = UUID().uuidString
        if let guide { guides?.expect(guide, key: key) }
        let wasLanding = isOnLanding
        if conversationID == nil { composer.routing = routing.request }
        let before = conversation
        if await composer.ask(question, screenContext: screen?.block, clientKey: key) {
            sendApplied(wasLanding: wasLanding, before: before)
        } else if wasLanding, before === conversation, landingDraftID == nil, !composer.isSending, composer.queued.isEmpty,
                  let id = conversationID {
            // A chat made for a question that did not go is a new chat's draft like any other.
            landingMade(draft: id)
        }
    }

    /// Chat `id` as this model shows it, ahead of the list: when it saw its last message, and whether an answer runs or
    /// is about to (a send on its way, a turn the feed does not show yet). Nil while another chat is on screen.
    func activity(in id: Int64) -> (lastMessageAt: Date?, isAnswering: Bool)? {
        guard isShowing(conversationID: id) else { return nil }
        return (conversation.messages.last?.createdAt, isBusy || composer.awaitsStartedReply)
    }

    /// The engine took a message. `before`: the conversation it was sent in.
    private func sendApplied(wasLanding: Bool, before: ChatConversationModel) {
        if conversationID == landingDraftID { landingDraftID = nil }
        if wasLanding, before === conversation, let id = conversationID {
            // The landing's first send made the chat: it is the one on screen now.
            isOnLanding = false
            openProjectID = nil
            landingProjectID = nil
            // Its answer may have begun before the send was over, while the landing still had no list.
            readArtifactList()
            onConversationCreated?(id)
        }
    }

    /// The guide section offered under `reply`: it answers a ready question of this launch, and its provider is not
    /// signed in or did not start.
    func guideSection(under reply: ChatFeed.Message) -> GuideSection? {
        guard reply.status == ChatMessageStatus.error, ["auth", "provider_unavailable"].contains(reply.errorCode),
              let index = conversation.messages.firstIndex(where: { $0.id == reply.id }) else { return nil }
        return conversation.messages[..<index].last { $0.role == "user" }.flatMap { guides?.section(ofMessage: $0.id) }
    }

    /// The chat on screen was made by the landing's first send (the panel selects it).
    @ObservationIgnored var onConversationCreated: ((Int64) -> Void)?

    /// The composer's Stop.
    func stop() {
        Task { await conversation.cancelTurn() }
    }

    /// ↑ in an empty field: edits the last owner message.
    func beginEditingLast() {
        composer.beginEditingLast()
    }

    /// Puts the keyboard in the composer: an open helper, which covers it, closes first.
    func requestComposerFocus() {
        closeHelper()
        composerFocusRequest = UUID()
    }

    /// `prefill` joins the draft from outside the chat (a hint's Discuss); text the owner typed is kept. An open helper
    /// closes, so the composer that holds the draft is on screen.
    func prefillComposer(_ prefill: String) {
        composer.draft = HelpChatPrefill.merge(draft: composer.draft, prefill: prefill)
        requestComposerFocus()
    }

    /// "Ask about this" on a selected passage: it joins the next message's quotes.
    func addQuote(_ quote: String) {
        composer.addQuote(quote)
        requestComposerFocus()
    }

    /// Files from the open panel or a drop: the engine copies each one it takes.
    func attachFiles(_ urls: [URL]) {
        Task {
            for url in urls { await composer.attach(.path(url.path)) }
        }
    }

    /// A paste (or an Inbox card) as a file (`ChatAttachmentTray.attachPasted`). Whether the engine took it.
    func attachPasted(_ data: Data, name: String) async -> Bool {
        do {
            return try await composer.tray.attachPasted(data, name: name)
        } catch {
            errorMessage = ChatAttachmentTray.pasteFailedLine(error)
            return false
        }
    }

    // MARK: - Projects

    @discardableResult
    func createProject(name: String) async -> Int64? {
        do {
            switch try await client.send(.project(ChatProjectRequest(op: .create, name: name))) {
            case .applied(.id(let id)):
                projectNameFocusRequest = id
                openProject(id)
                return id
            case let .refused(_, message):
                errorMessage = "Couldn't create the project: \(message)"
            case .applied:
                errorMessage = "Couldn't create the project."
            }
        } catch {
            errorMessage = "Couldn't create the project: \(error.localizedDescription)"
        }
        return nil
    }

    /// The project page deleted its project: a landing in it leaves it.
    func projectDeleted(_ id: Int64) {
        if landingProjectID == id { landingProjectID = nil }
        if composer.projectID == id { composer.projectID = nil }
        if openProjectID == id { showLanding() }
    }

    func moveConversation(_ conversationID: Int64, toProject projectID: Int64?) async {
        await list.move(conversationID, toProject: projectID)
        if let notice = list.notice { errorMessage = notice }
    }

    // MARK: - Routing

    /// Why the composer cannot attach a file to the provider the chat runs (or would run) on; nil before `ai models`
    /// is read.
    var attachUnavailableReason: String? { routing.capabilities?.attachUnavailableReason }
    var pdfUnavailableReason: String? { routing.capabilities?.pdfUnavailableReason }

    /// Reads the local provider availability (`ai routing-status`; never an upstream probe) and puts it, with the
    /// `ai models` catalog, under the routing pill.
    func refreshRoutingStatus() async {
        var status = routing.catalog?.status
        var statusError = routing.catalog?.statusError
        if let cliRunner, !readingRoutingStatus {
            readingRoutingStatus = true
            defer { readingRoutingStatus = false }
            do {
                let data = try await cliRunner.run(args: ["ai", "routing-status"], timeout: 5)
                let read = try ChatRoutingStatus.parse(data)
                if !read.preferredProvider.isEmpty { configuredPreferred = AIProvider.fromConfig(read.preferredProvider) }
                status = read
                statusError = nil
            } catch {
                status = nil
                statusError = "Couldn't read provider availability: \(error.localizedDescription)"
            }
        }
        routing.configuredPreferred = preferredProvider.rawValue
        routing.catalog = routingCatalog(status: status, statusError: statusError)
    }

    /// The registry changed its rows: the menu is rebuilt from the catalog and status already read.
    private func registryReplaced() {
        routing.catalog = routingCatalog(status: routing.catalog?.status, statusError: routing.catalog?.statusError)
    }

    /// The Mac's routing catalog: the providers the chat's menu offers, from `ai models`.
    private func routingCatalog(status: ChatRoutingStatus?, statusError: String?) -> ChatRoutingCatalog {
        let models = AIModelCatalog.shared
        // A stored provider no LLM row has stays itself, never the preferred one (spec P1).
        let current = routing.provider.isEmpty ? preferredProvider : AIProvider(registryID: routing.provider)
        return ChatRoutingCatalog(models: models, offered: AIProvider.offered(by: models, current: current).map(\.rawValue),
                                  status: status, statusError: statusError)
    }

    // MARK: - Artifacts

    /// The owner opens `key` in the chat on screen: with the edit they left open there, else following the latest
    /// version, or on `version` (an edit card's). An open edit is only brought forward. The running answer opens nothing
    /// over it.
    func openArtifact(key: String, version: Int? = nil) {
        if let onOpenInChats {
            onOpenInChats(.artifact(key: key, version: version))
            return
        }
        placeArtifact(key: key, version: version)
        guard let conversationID, let answer = runningAnswer else { return }
        var choice = artifactChoice() ?? ArtifactAnswerChoice(answer: answer)
        let writing = runningReply()?.drafts.last { !$0.isComplete }?.key
        choice.open(key, isBeingWritten: key == writing && artifactPanel?.selectedVersion == nil)
        artifactChoices[conversationID] = choice.isEmpty ? nil : choice
    }

    private func placeArtifact(key: String, version: Int? = nil) {
        guard let conversationID else { return }
        artifactsPlaces[conversationID] = .artifact(key: key)
        showInspector(.artifacts)
        if let version { artifactPanel?.show(version: version) }
    }

    /// Puts the artifact the chat was left on into the tab; one that is not on this branch gives way to the list.
    private func restoreArtifact() {
        guard let conversationID, case .artifact(let key)? = artifactsPlaces[conversationID], artifactPanel?.key != key else { return }
        let panel = keptEdits.take(conversationID: conversationID, key: key)
            ?? ArtifactPanelModel(db: dbPool, writer: artifactWriter, conversationID: conversationID, key: key)
        panel.onSaved = { [weak self] in self?.readArtifactList() }
        panel.onSaveEnded = { [weak self] in self?.leaveArtifactNotOnBranch() }
        artifactPanel = panel
        // Opened mid-write (the card, or the auto-open): the panel shows the draft at once, not at the next update.
        if let reply = runningReply() { streamToPanel(reply) }
        leaveArtifactNotOnBranch()
    }

    /// The one rule for an artifact the branch on screen does not have: the list takes its place. Never from under an open
    /// edit while an answer runs: it may be writing this artifact's next version.
    private func leaveArtifactNotOnBranch() {
        guard let panel = artifactPanel else { return }
        let isAnswerRunning = conversation.runningReply != nil
        // Before the chat's first read nobody knows whether an answer is writing it.
        let isStoredNowhere = panel.isStoredNowhere && !isAnswerRunning && !conversation.messages.isEmpty
        if isStoredNowhere || (panel.hasLeftTheBranch && !(isAnswerRunning && panel.isEditing)) { leaveArtifact() }
    }

    /// Back to the list, an open edit kept (`artifactPanel`).
    private func leaveArtifact() {
        if let conversationID { artifactsPlaces[conversationID] = .list }
        artifactPanel = nil
    }

    /// "‹ All N": the list in place of the artifact; a still-streaming turn does not bring it back.
    func showArtifactsList() {
        dismissArtifacts()
        leaveArtifact()
        showInspector(.artifacts)
    }

    /// The owner left the artifact on screen, and with it what the running answer writes.
    private func dismissArtifacts() {
        guard let conversationID, let answer = runningAnswer else { return }
        let keys = Set([artifactPanel?.key].compactMap { $0 } + (runningReply()?.drafts.map(\.key) ?? []))
        guard !keys.isEmpty else { return }
        var choice = artifactChoice() ?? ArtifactAnswerChoice(answer: answer)
        choice.dismiss(keys)
        artifactChoices[conversationID] = choice
    }

    /// The answer that runs in the chat on screen; nil with none.
    private var runningAnswer: ArtifactAnswerChoice.Answer? {
        if let reply = conversation.runningReply { return .reply(reply.id) }
        if conversation.isTurnRunning { return .turn(conversation.runningTurnID ?? "") }
        return conversation.messages.isEmpty ? .unread : nil
    }

    /// The owner's choice over the answer that runs now. What was chosen over another one is over.
    private func artifactChoice() -> ArtifactAnswerChoice? {
        guard let conversationID, let choice = artifactChoices[conversationID] else { return nil }
        guard let answer = runningAnswer else {
            // The lease may come after its messages: only what was chosen before the first read has no answer now.
            if choice.answer == .unread { artifactChoices[conversationID] = nil }
            return nil
        }
        let current = choice.about(answer, turnID: conversation.runningTurnID ?? "")
        artifactChoices[conversationID] = current
        return current
    }

    /// The chat header's button: the list, or the panel closed where the Artifacts tab shows.
    func toggleArtifactsList() {
        if ChatInspectorPolicy.headerButtonCloses(showing: inspectorMode) {
            closeInspector()
        } else {
            showArtifactsList()
        }
    }

    /// What the Artifacts tab shows in the chat on screen.
    var artifactsPlace: ChatArtifactsPlace { conversationID.flatMap { artifactsPlaces[$0] } ?? .list }

    func readArtifactList() {
        artifactList.load(conversationID: isChatOnScreen ? conversationID : nil)
    }

    /// The chat was deleted: an edit of its artifacts goes with it, on screen or kept.
    private func dropEdits(conversationID id: Int64) {
        if artifactPanel?.conversationID == id { artifactPanel?.cancelEdit() }
        artifactsPlaces[id] = nil
        artifactChoices[id] = nil
        keptEdits.forget(conversationID: id)
    }

    /// An edit of the chat on screen whose save failed, in a panel the owner does not see (left, or behind the sources):
    /// one line however many there are; the panel itself says why.
    private var unsavedEditLine: String? {
        guard let id = conversationID else { return nil }
        let hidden = inspectorMode == .artifacts ? nil : artifactPanel.flatMap { $0.hasFailedSave ? $0 : nil }
        guard let panel = hidden ?? keptEdits.failedSave(conversationID: id) else { return nil }
        return ArtifactListPresentation.unsavedEditLine(title: panel.title, place: editPlace(panel))
    }

    /// The edits of the chat on screen kept with answers that are not: the list's line; nil when there is none.
    var keptEditLine: String? {
        guard let id = conversationID else { return nil }
        let edits = keptEdits.edits(conversationID: id).map { (title: $0.title, place: editPlace($0)) }
        let away = edits.filter { $0.place != .thisAnswer }
        return away.first.map {
            ArtifactListPresentation.keptEditLine(title: $0.title, others: away.count - 1, isPlaced: $0.place != .unknown)
        }
    }

    /// Whether the list offers the panel's artifact; taken so while the chat's first read runs. Unknown when the
    /// rows are another answer's (the read for this one did not end yet, or failed), or there are none.
    private func editPlace(_ panel: ArtifactPanelModel) -> ArtifactListPresentation.EditPlace {
        guard let rows = artifactList.rows else { return artifactList.failure == nil ? .thisAnswer : .unknown }
        let messages = conversation.messages
        if let leaf = artifactList.leafID, !messages.isEmpty, !messages.contains(where: { $0.id == leaf }) { return .unknown }
        return rows.contains { $0.key == panel.key } ? .thisAnswer : .otherAnswer
    }

    private struct SeenFeed: Equatable {
        let messages: [ChatFeed.Message]
        let replyID: Int64?
        let rows: [AgentAction]
        let panelKey: String?
        let isEditing: Bool
    }

    private struct PanelEdit: Equatable {
        let messageID: Int64
        let artifact: ChatFeed.EditedArtifact
    }

    /// The passage edits of the panel's artifact in the loaded replies: an earlier reply's edit may run long after it
    /// ended (the owner approves its card), also while a new reply is being written.
    private func editsOfPanel() -> [PanelEdit] {
        guard let key = artifactPanel?.key else { return [] }
        return conversation.messages.flatMap { message in
            message.editedArtifacts.filter { $0.key == key }.map { PanelEdit(messageID: message.id, artifact: $0) }
        }
    }

    /// The reply being written in the chat on screen, with its artifact drafts so far.
    private func runningReply() -> (message: ChatFeed.Message, drafts: [ArtifactDraft])? {
        guard let live = conversation.runningReply else { return nil }
        return (live, ArtifactParser.parse(live.text, final: false).artifacts)
    }

    /// Feeds the open panel the reply's drafts and whether its live text stopped at the feed's cap.
    private func streamToPanel(_ reply: (message: ChatFeed.Message, drafts: [ArtifactDraft])) {
        artifactPanel?.applyStreaming(reply.drafts, liveTextCut: reply.message.textCut, messageID: reply.message.id)
    }

    /// "Send N comments": the unsent comments go as the owner's message (CHAT-05); the engine composes them and
    /// marks exactly those sent with the owner row. A refused send leaves them unsent.
    func sendArtifactComments() async {
        guard let comments = artifactPanel?.comments, let outgoing = comments.outgoing() else { return }
        wantsExpandedInspector = false
        guard !isBusy else {
            errorMessage = "Wait for the current answer to finish, then send the comments."
            return
        }
        if await composer.sendArtifactComments(outgoing.ids) { comments.reload() }
    }

    // MARK: - Inspector

    /// A chat, not the landing or a project's page: only a chat has the right panel.
    var isChatOnScreen: Bool { !isOnLanding && openProjectID == nil && conversationID != nil }

    /// The tab on screen; nil with the panel closed.
    var inspectorMode: ChatInspectorMode? {
        guard isChatOnScreen, role == .work else { return nil }
        let browser = browserPanel
        let showsBrowser = browser?.isOpen == true && browser?.isInFront == true
        return ChatInspectorPolicy.visibleMode(isOpen: isInspectorOpen || showsBrowser,
                                               preferred: showsBrowser ? .browser : preferredInspectorMode,
                                               offersBrowser: browser?.isOffered == true)
    }

    /// The tabs of the right panel.
    var inspectorModes: [ChatInspectorMode] {
        ChatInspectorPolicy.modes(offersBrowser: browserPanel?.isOffered == true)
    }

    /// Opens the right panel on a tab: the one way to bring a tab forward.
    func showInspector(_ mode: ChatInspectorMode) {
        guard role == .work else { return }
        if mode == .browser {
            browserPanel?.open()
            return
        }
        browserPanel?.showBehind()
        preferredInspectorMode = mode
        isInspectorOpen = true
        if mode == .artifacts {
            restoreArtifact()
            readArtifactList()
        }
    }

    /// The agent browser of the chat on screen; nil on the landing, on a project's page and in help.
    var browserPanel: BrowserPanelModel? {
        guard role == .work, !isOnLanding, openProjectID == nil, let conversationID else { return nil }
        let panel = browserPanels.model(for: .chat(conversationID))
        panel?.answer = { [weak self] ref, end in
            guard let self else { return "the chat was closed" }
            return await answerSignin(ref, end, chat: conversationID)
        }
        panel?.opensBehind = { [weak self] in self?.isEditingArtifact(chat: conversationID) == true }
        // Closed by its host as well: the next panel must not come expanded.
        panel?.onClose = { [weak self] in self?.collapseInspectorIfClosed() }
        return panel
    }

    /// An artifact's edit is open where the owner left it in this chat's panel: nothing comes in front of it by itself.
    private func isEditingArtifact(chat id: Int64) -> Bool {
        guard isInspectorOpen else { return false }
        if let artifactPanel, artifactPanel.conversationID == id { return artifactPanel.isEditing }
        guard case .artifact(let key)? = artifactsPlaces[id] else { return false }
        return keptEdits.hasEdit(conversationID: id, key: key)
    }

    /// What the browser's start page calls this chat.
    var browserTitle: String { title.flatMap { $0.isEmpty ? nil : $0 } ?? "New Chat" }

    func closeBrowserPanel() { browserPanel?.close() }

    func openSources(messageID: Int64, sources: [ChatSource]) {
        guard !sources.isEmpty else { return }
        sourcesPanel = ChatSourcesSelection(messageID: messageID, sources: sources)
        showInspector(.sources)
    }

    /// Help lists an answer's sources over its feed.
    var showsSourcesOverFeed: Bool { role == .help && sourcesPanel != nil }

    /// The panels' Esc and Close: the sources over the feed, else the open helper or the live steps. False when nothing
    /// was open.
    @discardableResult
    func closeTopmost() -> Bool {
        guard showsSourcesOverFeed else { return closeHelperOrSteps() }
        sourcesPanel = nil
        return true
    }

    /// Hides the right panel and ends nothing: the browser goes on, an open edit is kept. A still-streaming turn does not
    /// open it again.
    func closeInspector() {
        dismissArtifacts()
        isInspectorOpen = false
        artifactPanel = nil
        sourcesPanel = nil
        closeBrowserPanel()
    }

    func toggleInspectorExpanded() {
        wantsExpandedInspector = inspectorMode != nil && !isInspectorExpanded
    }

    var showsInspectorColumn: Bool { inspectorMode != nil && !isInspectorExpanded }

    /// The owner dragged the column shut. SwiftUI says the same for a column that went with its chat: that is no choice.
    func inspectorColumnDismissed() {
        guard showsInspectorColumn else { return }
        closeInspector()
    }

    private func collapseInspectorIfClosed() {
        if inspectorMode == nil { wantsExpandedInspector = false }
    }

    /// The feed changed: a streaming reply's artifact opens the panel and feeds it its draft; a reply that ended
    /// shows the stored version; a cut reply's whole text is read; the sources panel follows the active branch. The
    /// models call it (`wire`), whichever view is on screen; a second call for the same change does nothing.
    func feedChanged() {
        let messages = conversation.messages
        followOpenHelper(in: messages)
        let feed = SeenFeed(messages: messages, replyID: conversation.runningReply?.id, rows: actionFeed.rows,
                            panelKey: artifactPanel?.key, isEditing: artifactPanel?.isEditing == true)
        guard feed != seenFeed else {
            // Only a read that failed is tried again.
            loadFullTexts(messages)
            return
        }
        let hasNewRows = seenFeed.map { $0.rows != feed.rows } ?? false
        let hasNewMessages = messages != seenFeed?.messages ?? []
        let hasNewArtifactEdits = messages.map(\.editedArtifacts) != (seenFeed?.messages ?? []).map(\.editedArtifacts)
        seenFeed = feed
        let reply = runningReply()
        let choice = artifactChoice()
        let endedTurn = endArtifactTurnIfOver(reply, messages: messages)
        // A new reply may stand on another branch (Regenerate): the panel's rows are read once for it, not per update.
        let isNewReply = panelReplyID != reply?.message.id
        panelReplyID = reply?.message.id
        // A passage edit stores its version mid-answer, with no draft in the text to stream.
        let edits = editsOfPanel()
        let hasNewEdits = edits != panelEdits
        panelEdits = edits
        let readsRows = reply == nil || isNewReply || hasNewEdits || hasNewRows
        if readsRows, !endedTurn { artifactPanel?.reload() }
        if readsRows || hasNewArtifactEdits { readArtifactList() }
        leaveArtifactNotOnBranch()
        if readsRows, let id = conversationID { keptEdits.recheckFailedSaves(conversationID: id) }
        if let reply {
            // Never over an open edit, also one behind "See v5": the owner is at work in that panel.
            if role == .work, artifactPanel?.isEditing != true, choice?.keepsOpened != true,
               let key = ArtifactPanelModel.keyToAutoOpen(drafts: reply.drafts, currentKey: artifactPanel?.key,
                                                          dismissedKeys: choice?.dismissed ?? []) {
                placeArtifact(key: key)
            }
            streamToPanel(reply)
        }
        // Only the thread takes an answer's sources away: the rows of the chat's actions come on their own.
        if hasNewMessages, let selection = sourcesPanel, !messages.contains(where: { $0.id == selection.messageID }) {
            sourcesPanel = nil
        }
        loadFullTexts(messages)
        loadMessageTurnIDs()
    }

    /// Ends the panel's turn when its draft's reply is no longer the one being written (it finished, or a new turn
    /// started, or the running reply no longer writes the key), with that reply's status. True when it did. The lease
    /// may go before the final status is here (the reply then looks stopped): that status corrects the end.
    private func endArtifactTurnIfOver(_ reply: (message: ChatFeed.Message, drafts: [ArtifactDraft])?,
                                       messages: [ChatFeed.Message]) -> Bool {
        guard let panel = artifactPanel else { return false }
        // A reply that writes on is not stopped, whatever its status says.
        func outcome(of id: Int64?) -> ArtifactTurnOutcome {
            let status = messages.first { $0.id == id }?.status
            return id != nil && id == reply?.message.id ? .complete : Self.artifactOutcome(status: status)
        }
        if panel.draftOutlivedItsTurn(pendingMessageID: reply?.message.id, drafts: reply?.drafts ?? []) {
            panel.turnFinished(outcome(of: panel.liveMessageID))
            return true
        }
        guard let ended = panel.endedMessageID, messages.contains(where: { $0.id == ended }) else { return false }
        return panel.correctEnd(outcome(of: ended))
    }

    /// How the reply that wrote an artifact ended, from its message status (partial: stopped; error: nothing stored).
    nonisolated static func artifactOutcome(status: String?) -> ArtifactTurnOutcome {
        switch status {
        case ChatMessageStatus.partial: .stopped
        case ChatMessageStatus.error: .failed
        default: .complete
        }
    }

    /// Once per reply as it is now: a reply being written is not read, and what was read of it before the feed told it
    /// was running goes; one that changed since (its final status came) is read again.
    private func loadFullTexts(_ messages: [ChatFeed.Message]) {
        let running = conversation.runningReply?.id
        if let running {
            fullTexts[running] = nil
            fullTextSources[running] = nil
        }
        let cut = messages.filter { $0.textCut && $0.id != running && fullTextSources[$0.id] != $0 }
        guard !cut.isEmpty else { return }
        for message in cut { fullTextSources[message.id] = message }
        let ids = cut.map(\.id)
        let pool = dbPool
        fullTextLoad = Task { [weak self] in
            let rows = try? await pool.read { db in
                try Row.fetchAll(db, sql: "SELECT id, text FROM chat_messages WHERE id IN (\(ids.map { _ in "?" }.joined(separator: ",")))",
                                 arguments: StatementArguments(ids))
            }
            guard let self else { return }
            // Not for a reply that changed, or went on running, while this read was on its way.
            let current = Set(cut.filter { self.fullTextSources[$0.id] == $0 }.map(\.id))
            guard let rows else {
                for id in current { self.fullTextSources[id] = nil }
                return
            }
            for row in rows where current.contains(row["id"]) { self.fullTexts[row["id"]] = row["text"] }
        }
    }

    /// Re-reads the Gmail and Slack facts the artifact actions need.
    func loadArtifactContext() async {
        let read = try? await dbPool.read { db in
            (try GoogleAccountQueries.hasConnectedGmailAccount(db), try SlackLinkResolver.load(db))
        }
        if let read {
            gmailConnected = read.0
            slackLinks = read.1
        }
    }

    // MARK: - Helpers and the live line

    var openHelperID: Int64? { openedHelper?.helper.id }

    /// Shows the feed of a helper the loaded messages hold, from its step or from the live line's list.
    func openHelper(_ id: Int64) {
        guard let conversationID, openHelperID != id, let (message, helper) = Self.helper(id, in: conversation.messages) else { return }
        closeHelper()
        let client = client
        let feed = ChatHelperFeedModel(conversationID: conversationID, helperID: id) { after in
            let op = ChatOperation.chatHelper(conversationID: conversationID, helperID: id, afterSeq: after)
            guard case .applied(.helper(let page)) = try await client.send(op) else { throw HelperReadRefused() }
            return page
        }
        openedHelper = OpenedHelper(helper: helper, messageID: message.id, feed: feed)
        Task { await feed.refresh(rev: helper.rev) }
    }

    func closeHelper() {
        guard let openedHelper else { return }
        openedHelper.feed.close()
        self.openedHelper = nil
    }

    /// **Show** on a helper that waits for the owner: back to the chat, at its end, where the running answer's approval
    /// card is. A search hit's place is let go, so the feed follows the answer from there.
    func showHelperApproval() {
        guard openedHelper != nil else { return }
        conversation.focusMessageID = nil
        feedEndJumps += 1
        requestComposerFocus()
    }

    /// Esc and ‹: closes the open helper, else the steps above the live line. False when neither was open.
    @discardableResult
    func closeHelperOrSteps() -> Bool {
        if openedHelper != nil {
            requestComposerFocus()
            return true
        }
        guard showsLiveSteps else { return false }
        livePanes.toggleSteps(livePaneKey)
        return true
    }

    /// Opening a helper or the steps is this answer's: the next one starts closed.
    var livePaneKey: String { "chat-\(conversationID ?? 0)-\(liveMessages.last?.id ?? 0)" }

    var showsLiveSteps: Bool { conversation.isTurnRunning && livePanes.stepsOpen(livePaneKey) }

    /// The messages the live line speaks for. A turn's lease arrives before its messages: the newest answer is then
    /// the one before it, and is over.
    var liveMessages: [ChatFeed.Message] {
        conversation.isTurnRunning && conversation.runningReply == nil && ChatLiveWork.reply(in: conversation.messages) != nil
            ? [] : conversation.messages
    }

    /// Follows the open helper in the feed: a new `rev` reads its events, and its feed closes with its answer (the chat
    /// or the answer is gone, or the answer was written again). An answer that only left the loaded page keeps it.
    private func followOpenHelper(in messages: [ChatFeed.Message]) {
        guard let opened = openedHelper else { return }
        if conversation.isGone { return closeHelper() }
        guard conversation.feed != nil else { return }
        guard let (message, helper) = Self.helper(opened.helper.id, in: messages) else {
            let slidOff = conversation.hasEarlier && (messages.first?.id ?? 0) > opened.messageID
            if !slidOff { closeHelper() }
            return
        }
        guard helper != opened.helper else { return }
        openedHelper = OpenedHelper(helper: helper, messageID: message.id, feed: opened.feed)
        Task { await opened.feed.refresh(rev: helper.rev) }
    }

    private static func helper(_ id: Int64, in messages: [ChatFeed.Message]) -> (ChatFeed.Message, ChatFeed.Helper)? {
        for message in messages.reversed() {
            if let helper = message.helpers.first(where: { $0.id == id }) { return (message, helper) }
        }
        return nil
    }

    // MARK: - Private

    /// A queued message of chat `id` that came back after the chat was left: into its field when it is on screen
    /// again, else ahead of its kept draft.
    private func keep(_ returned: ChatComposerDraft, for id: Int64) {
        if role == .help {
            composer.absorb(returned.forAnotherChat)
        } else if conversationID == id {
            composer.absorb(returned)
        } else {
            drafts[id] = returned.followed(by: drafts[id] ?? ChatComposerDraft())
        }
    }

    /// A Send of chat `id` applied after the chat was left: out of its field when it is on screen again, else out of
    /// its kept draft (its files are the engine's now; what was typed after it stays).
    private func dropApplied(_ sent: ChatComposerDraft, for id: Int64) {
        if role == .help || conversationID == id { composer.dropApplied(sent) }
        if conversationID != id, let kept = drafts[id] {
            drafts[id] = kept.removing(sent)
        }
    }

    /// Help shows chat `id` (nil: a new one). Its box, with the messages still queued, goes along: the owner sees one
    /// help box, whichever chat it sends to. Files belong to the chat they were attached in and stay in its box: in
    /// `chats`, where the owner finds that chat, else here for when help shows it again.
    func moveBox(to id: Int64?, filesTo chats: ChatViewModel? = nil) {
        if let id { guard !isShowing(conversationID: id) else { return } } else if isOnLanding { return }
        let (left, old) = (composer, conversationID)
        left.leave()
        let box = left.keptDraft
        var files = drafts
        if let old, !box.attachments.isEmpty, old != landingDraftID {
            let draft = ChatComposerDraft(attachments: box.attachments)
            if let chats { chats.receive(draft, for: old) } else { files[old] = draft }
        }
        if let id { select(conversationID: id) } else { showLanding() }
        if let id { files[id] = nil }
        (drafts, landingDraftText) = (files, "")
        composer.absorb(box.forAnotherChat)
    }

    /// Help's chat goes on screen in `chats`: what was not sent goes into its box there, after the text in it.
    func handOver(to chats: ChatViewModel) {
        guard let id = conversationID else { return }
        let left = composer
        left.leave()
        let box = left.keptDraft
        // A Send on its way is taken out of that box once applied, from its beginning.
        let isSending = left.isSending
        left.dropApplied(box)
        show(id)
        drafts[id] = nil
        left.onLateReturn = { [weak chats] returned in chats?.receive(returned, for: id) }
        left.onLateApplied = { [weak chats] sent in chats?.dropApplied(sent, for: id) }
        chats.receive(box, for: id, ahead: isSending)
    }

    private func receive(_ box: ChatComposerDraft, for id: Int64, ahead: Bool = false) {
        guard !box.isEmpty else { return }
        if conversationID == id {
            if ahead { composer.absorb(box) } else { composer.append(box) }
        } else {
            let kept = drafts[id] ?? ChatComposerDraft()
            drafts[id] = ahead ? box.followed(by: kept) : kept.followed(by: box)
        }
    }

    /// The ready questions' turns are told to `guides`. A queued message that goes on the landing (it waited for the feed
    /// of the landing's draft chat) makes that chat the one on screen, as a Send does.
    private func followStartedTurns(_ composer: ChatComposerModel) {
        composer.onTurnStarted = { [weak self, weak composer] key, turn in
            guard let self else { return }
            guides?.started(key, messageID: turn.userMessageID)
            guard isOnLanding, let composer, composer === self.composer, composer.queued.first?.isSending == true else { return }
            sendApplied(wasLanding: true, before: conversation)
        }
    }

    /// Puts `id` (nil: the landing) on screen with its own models; the left chat's draft is kept for it.
    private func show(_ id: Int64?) {
        // Messages queued behind the left chat's running turn go back into its kept draft, never into this chat.
        composer.leave()
        if let old = conversationID {
            drafts[old] = composer.keptDraft
            composer.onLateReturn = { [weak self] returned in self?.keep(returned, for: old) }
            composer.onLateApplied = { [weak self] sent in self?.dropApplied(sent, for: old) }
        } else {
            landingDraftText = composer.draft
        }
        let routing = composer.routing
        // The landing's draft became a chat (its first keystroke): the next landing is another draft.
        if conversationID != nil, composerDraftKey.hasPrefix("new.") { landingDrafts += 1 }
        composerDraftKey = id.map(String.init) ?? "new.\(landingDrafts)"
        conversation.stop()
        let next = ChatConversationModel(client: client, conversationID: id, clock: uiClock)
        // Known already: a question asked before the new stream's first state is not sent into a chat out of reach.
        next.reachability = conversation.reachability
        conversation = next
        composer = ChatComposerModel(conversation: next)
        followStartedTurns(composer)
        if let id {
            composer.absorb(drafts[id] ?? ChatComposerDraft())
        } else {
            composer.draft = landingDraftText
        }
        composer.projectID = id == nil ? landingProjectID : nil
        composer.routing = id == nil ? routing : nil
        wire(next)
        next.start()
        closeHelper()
        artifactPanel = nil
        sourcesPanel = nil
        wantsExpandedInspector = false
        preferredInspectorMode = .artifacts
        // Chosen before the chat was read: which answer it was about nobody can tell later.
        artifactChoices = artifactChoices.filter { $0.value.answer != .unread }
        errorMessage = nil
        fullTexts = [:]
        fullTextSources = [:]
        reviewedMessageID = nil
        reviewedActionIDs = []
        messageTurnIDs = []
        seenFeed = nil
        if let id { actionFeed.start(conversationID: id) } else { actionFeed.stop() }
        if isInspectorOpen, isChatOnScreen { restoreArtifact() }
        readArtifactList()
    }

    // MARK: - Agent actions (the Mac's cards, D12)

    /// "Review actions" on a reply the quota stopped: its turn's actions show under it.
    func reviewActions(messageID: Int64) async {
        let turn = try? await dbPool.read { db in
            try String.fetchOne(db, sql: "SELECT turn_id FROM chat_messages WHERE id = ?", arguments: [messageID])
        }
        guard let turn else { return }
        actionFeed.refresh()
        reviewedMessageID = messageID
        reviewedActionIDs = actionFeed.rows.filter { $0.turnID == turn }.map(\.id)
        wantsExpandedInspector = false
        closeHelper()
        conversation.focusMessageID = messageID
    }

    /// The proposals of a turn that stored no message (an interrupted turn): no approval part shows them.
    var unattachedActions: [AgentAction] {
        AgentActionFeed.unattached(rows: actionFeed.rows, messageTurnIDs: messageTurnIDs)
    }

    /// A card a running turn waits on (its action is pending in the turn that runs): outlined.
    func isAwaited(_ action: AgentAction) -> Bool {
        (action.isPending && !action.turnID.isEmpty && action.turnID == conversation.runningTurnID)
            || reviewedActionIDs.contains(action.id)
    }

    private func loadMessageTurnIDs() {
        guard let id = conversationID else { return }
        let pool = dbPool
        turnIDLoad = Task { [weak self] in
            let turns = try? await pool.read { db in
                try String.fetchSet(db, sql: "SELECT DISTINCT turn_id FROM chat_messages WHERE conversation_id = ? AND turn_id != ''",
                                    arguments: [id])
            }
            guard let self, let turns, self.conversationID == id else { return }
            if turns != self.messageTurnIDs { self.messageTurnIDs = turns }
        }
    }

    private func wire(_ model: ChatConversationModel) {
        model.onStartDaemon = onStartDaemon
        // Not from the thread view: the expanded inspector takes it away. A lease that comes or goes alone changes no
        // message. A chat left behind tells nothing more.
        let changed: () -> Void = { [weak self, weak model] in
            guard let self, let model, self.conversation === model else { return }
            self.feedChanged()
        }
        model.onRunningReplyChanged = changed
        model.onMessagesChanged = changed
        model.onConversationCreated = { [weak self, weak model] id in
            guard let self else { return }
            // The answer may come after the owner went to another chat, whose own actions are on screen.
            if let model, self.conversation === model { self.actionFeed.start(conversationID: id) }
            self.landingDraftText = ""
        }
    }

    static func replacingText(of message: ChatFeed.Message, with text: String) -> ChatFeed.Message {
        let parts = message.parts?.map { part -> ChatPart in
            guard part.kind == ChatPartKind.text else { return part }
            return ChatPart(kind: ChatPartKind.text,
                            payload: .object(["text": .string(text), "text_cut": .bool(false)]),
                            fallback: ChatPartFallback(text: text))
        }
        return ChatFeed.Message(
            id: message.id, role: message.role, text: text, textCut: false, status: message.status,
            errorCode: message.errorCode, errorMessage: message.errorMessage, createdAt: message.createdAt,
            siblings: message.siblings, attachments: message.attachments, steps: message.steps, parts: parts,
            editedArtifacts: message.editedArtifacts, helpers: message.helpers, helpersMore: message.helpersMore
        )
    }
}

extension ChatViewModel {
    /// A helper on screen: as the feed last gave it, the message it belongs to, and its own feed.
    struct OpenedHelper {
        let helper: ChatFeed.Helper
        let messageID: Int64
        let feed: ChatHelperFeedModel
    }

    private struct HelperReadRefused: Error {}
}

private extension ChatComposerDraft {
    /// What another chat can take: files are attached to their own chat, and a send's key names a turn there.
    var forAnotherChat: Self {
        var draft = self
        draft.attachments = []
        draft.clientKey = nil
        return draft
    }
}

/// The routing model's way back to the chat's current composer and refresh, without a strong cycle.
@MainActor
private final class ChatViewModelRef {
    weak var vm: ChatViewModel?
}

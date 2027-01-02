import AppKit
import ChatUI
import ChatWire
import Observation
import OSLog
import WatchtowerChatText
import WatchtowerCore
import WebKit

private let helpChatLog = Logger(subsystem: Constants.bundleID, category: "chat")

/// The chat panel over the current tab: the work chat (⌘/, "Ask Watchtower") or the help chat ("Help").
enum ChatPanelKind { case ask, help }

/// What the app's two chat models are made with; tests pass their own.
struct ChatEnvironment {
    /// nil: the workspace's `chat.sock` client.
    var client: (any ChatClient)?
    var clock: any ChatUIClock = ContinuousChatUIClock()
    /// Where the models keep what they remember between launches, and the app the last help chat.
    var defaults: UserDefaults = .standard
    var now: () -> Date = Date.init
}

/// The help chat beside the work chat (quiet start spec §4.1).
@MainActor
@Observable
final class HelpChatState {
    fileprivate(set) var model: ChatViewModel?
    /// The help chat asked last; its note survives a restart (`AppState.rememberHelpChat`).
    @ObservationIgnored fileprivate var lastID: Int64?
    /// This launch knows the last help chat: it read the note, or made or left one itself.
    @ObservationIgnored fileprivate var knowsLast = false
    /// The help chat the engine's list has shown: once it is off the list, it was deleted or archived.
    @ObservationIgnored fileprivate var listedID: Int64?
    /// Ends when the last question goes to its chat: the next one chooses after it.
    @ObservationIgnored fileprivate var asking: AsyncStream<Never>?
    /// Which owner messages are ready questions, with their guide sections. In memory only.
    @ObservationIgnored let guides = HelpGuideLinks()
    /// The window with the keyboard; a test's window is never key.
    @ObservationIgnored var keyWindow: () -> NSWindow? = { NSApp?.keyWindow }
    /// Opens a guide section in the browser; tests record it.
    @ObservationIgnored var openURL: (URL) -> Void = { NSWorkspace.shared.open($0) }
}

/// The ready questions sent this launch: the guide section of each, by the owner message it became.
@MainActor
@Observable
final class HelpGuideLinks {
    /// By the client key of a question that has not started its turn.
    @ObservationIgnored private var expected: [String: GuideSection] = [:]
    private var sections: [Int64: GuideSection] = [:]

    func expect(_ section: GuideSection, key: String) { expected[key] = section }

    func started(_ key: String, messageID: Int64) {
        if let section = expected.removeValue(forKey: key) { sections[messageID] = section }
    }

    func section(ofMessage id: Int64) -> GuideSection? { sections[id] }
}

extension AppState {
    /// ⌘/'s panel is on screen.
    var isHelpChatShown: Bool {
        get { chatPanel == .ask }
        set {
            if newValue { chatPanel = .ask } else if chatPanel == .ask { chatPanel = nil }
        }
    }

    /// The help chat's own model, beside `chatViewModel`: the same client and list, its own saved keys.
    var helpViewModel: ChatViewModel? { helpChat.model }

    /// Where the app keeps the note of the last help chat, for each database path.
    static func lastHelpChatKey(_ db: DatabaseManager) -> String { "chat.help.lastConversationID.\(db.dbPool.path)" }

    func makeHelpChatViewModel(_ db: DatabaseManager, client: any ChatClient, beside work: ChatViewModel) -> ChatViewModel {
        let help = makeMainChatViewModel(db, client: client, role: .help, sharedList: work.list)
        (work.guides, help.guides) = (helpChat.guides, helpChat.guides)
        help.onStartDaemon = { [weak self] in self?.startChatDaemon() }
        help.onConversationCreated = { [weak self] id in
            self?.rememberHelpChat(id)
            self?.helpChatListChanged()
        }
        help.onOpenInChats = { [weak self] what in
            guard let self else { return }
            openHelpInChats()
            switch what {
            case let .artifact(key, version): chatViewModel?.openArtifact(key: key, version: version)
            case let .browser(action): chatViewModel?.openBrowserPanel(for: action)
            }
        }
        work.onSelected = { [weak self] _ in self?.helpChatCameUpInChats() }
        work.list.onChange = { [weak self] in self?.helpChatListChanged() }
        helpChat.model = help
        (helpChat.lastID, helpChat.knowsLast) = (nil, false)
        return help
    }

    /// `id` is the last help chat from now on (nil: there is none). It is noted with when it was created: Start fresh puts
    /// a new database at the same path, where the id would soon name a work chat.
    private func rememberHelpChat(_ id: Int64?) {
        (helpChat.lastID, helpChat.knowsLast) = (id, true)
        guard let databaseManager else { return }
        let (key, defaults) = (Self.lastHelpChatKey(databaseManager), chatEnvironment.defaults)
        defaults.removeObject(forKey: key)
        guard let id else { return }
        Task {
            let chat = try? await databaseManager.dbPool.read { try SavedChat.read($0, id: id) }
            guard let chat, helpChat.lastID == id else { return }
            defaults.set(chat.defaultsValue, forKey: key)
        }
    }

    /// The first question of a launch: the noted chat, while the database still has it under its id.
    private func readHelpChatNote() async {
        guard !helpChat.knowsLast, let databaseManager else { return }
        let key = Self.lastHelpChatKey(databaseManager)
        guard let note = SavedChat(defaultsValue: chatEnvironment.defaults.object(forKey: key)) else {
            helpChat.knowsLast = true
            return
        }
        do {
            let isCurrent = try await databaseManager.dbPool.read { try note.isCurrent($0) }
            guard !helpChat.knowsLast else { return }
            helpChat.knowsLast = true
            if isCurrent { helpChat.lastID = note.id } else { chatEnvironment.defaults.removeObject(forKey: key) }
        } catch {
            // Nobody knows: this question starts a new chat.
            helpChatLog.error("reading the noted help chat \(note.id): \(error.localizedDescription, privacy: .public)")
        }
    }

    /// A question about the screen goes to the help chat at once and its panel opens; with that chat open in Chats, it goes
    /// there. The work chat is not touched. `guide` is a ready question's section; nil for a typed one.
    func askHelp(_ text: String, guide: GuideSection?) async {
        let question = text.trimmingCharacters(in: .whitespacesAndNewlines)
        // The welcome tour covers the main window: nothing opens behind it.
        guard mainCommandsEnabled, !question.isEmpty else { return }
        ensureChatViewModels()
        let screen = currentScreenContext()
        let (previous, panel) = (helpChat.asking, chatPanel)
        let (asking, goes) = AsyncStream.makeStream(of: Never.self)
        helpChat.asking = asking
        defer { goes.finish() }
        if let previous { for await _ in previous {} }
        var asked = await chatForHelp(panelAtPress: panel)
        // Chats shows another chat by now: chosen again, never sent there.
        while let work = asked, work.role == .work, work.conversationID != helpChat.lastID || !work.isChatOnScreen {
            asked = await chatForHelp(panelAtPress: panel)
        }
        // The next press goes on only once this send has begun: nothing suspends in between, so it never overtakes, and
        // behind a send on its way it queues there: two presses never make two chats.
        goes.finish()
        await asked?.ask(question, guide: guide, screen: screen)
    }

    /// Puts the help chat the next question goes to on screen: in its panel, or it is in Chats already. The model that
    /// shows it.
    private func chatForHelp(panelAtPress: ChatPanelKind?) async -> ChatViewModel? {
        guard let help = helpViewModel, let work = chatViewModel else { return nil }
        switch HelpChatChoice.decide(last: await lastHelpChat(), now: chatEnvironment.now()) {
        case .resume(let id) where selectedDestination == .chat && work.isShowing(conversationID: id):
            chatPanel = nil
            return work
        case .resume(let id):
            if !help.isShowing(conversationID: id) { helpChat.listedID = nil }
            help.moveBox(to: id, filesTo: work)
            helpChatListChanged()
        case .landing:
            help.moveBox(to: nil, filesTo: work)
        }
        // Not over what the owner opened since the press: the tour, or ⌘/'s panel.
        if mainCommandsEnabled, chatPanel != .ask || panelAtPress == .ask { chatPanel = .help }
        return help
    }

    /// The last help chat as it is now; nil when there is none, or it was deleted. The engine's list first; the database
    /// when the list is not read yet, or does not have a chat just made.
    private func lastHelpChat() async -> ChatLandingPolicy.LastConversation? {
        await readHelpChatNote()
        guard let id = helpChat.lastID, let help = helpViewModel, let databaseManager, help.list.pendingDelete != id else { return nil }
        // The list may be half a second behind the turn just started: no title yet, not answering.
        let shown = [help, chatViewModel].compactMap { $0?.activity(in: id) }
        let isAnswering = shown.contains(where: \.isAnswering)
        if let row = help.list.store.list?.conversations.first(where: { $0.id == id }) {
            let messageAt = shown.compactMap(\.lastMessageAt).max()
            return .init(id: id, updatedAt: max(row.updatedAt, messageAt ?? .distantPast), isArchived: false,
                         hasMessages: !row.title.isEmpty || messageAt != nil,
                         isStreaming: isAnswering || row.leaseOwner != nil || row.state == .answering)
        }
        do {
            let chat = try await databaseManager.dbPool.read { try ChatConversationQueries.fetchByID($0, id: id) }
            return chat.map {
                .init(id: id, updatedAt: Date(timeIntervalSince1970: $0.updatedAt), isArchived: $0.archivedAt != nil,
                      hasMessages: !$0.title.isEmpty, isStreaming: isAnswering)
            }
        } catch {
            // Nobody knows: the chat help shows goes on, else a new one.
            helpChatLog.error("reading the help chat \(id): \(error.localizedDescription, privacy: .public)")
            guard help.isShowing(conversationID: id) else { return nil }
            return .init(id: id, updatedAt: chatEnvironment.now(), isArchived: false, hasMessages: true, isStreaming: isAnswering)
        }
    }

    /// **New** in the help panel: the next question starts another help chat, which then is the last one.
    func newHelpChat() {
        rememberHelpChat(nil)
        helpViewModel?.moveBox(to: nil, filesTo: chatViewModel)
    }

    /// **Open in Chats** in the help panel: the help chat in the tab, with what was not sent in its box there. The work
    /// chat is left as when the owner picks another chat.
    func openHelpInChats() {
        guard let help = helpViewModel, help.isChatOnScreen, let id = help.conversationID, let work = chatViewModel else { return }
        help.handOver(to: work)
        chatPanel = nil
        openChatConversation(id)
    }

    /// Chats came on screen. It shows ⌘/'s chat, so that panel closes; the help panel stays over another chat.
    func chatPanelFollowsTab() {
        isHelpChatShown = false
        helpChatCameUpInChats()
    }

    /// One view of a chat at a time: with the help chat on screen in Chats its panel closes, as Open in Chats does.
    private func helpChatCameUpInChats() {
        guard chatPanel == .help, selectedDestination == .chat, let work = chatViewModel, let help = helpViewModel,
              help.isChatOnScreen, let id = help.conversationID, work.isShowing(conversationID: id) else { return }
        help.handOver(to: work)
        chatPanel = nil
    }

    /// The help chat was deleted (also while its Undo waits) or archived, here or on the iPhone: its panel closes and its
    /// box waits for the next help chat. Its id is kept, so an undone delete brings it back. Also read when help begins to
    /// show a chat: the list may have told of it before.
    private func helpChatListChanged() {
        guard let help = helpViewModel, help.isChatOnScreen, let id = help.conversationID else { return }
        let isListed = help.list.store.list?.conversations.contains { $0.id == id } == true
        if isListed { helpChat.listedID = id }
        guard help.list.pendingDelete == id || (!isListed && helpChat.listedID == id) else { return }
        help.moveBox(to: nil)
        if chatPanel == .help { chatPanel = nil }
    }

    /// A guide section in the browser.
    func openGuide(_ section: GuideSection) { helpChat.openURL(section.url) }

    /// ⌘/'s panel: closed when it is on screen, else shown, in place of the help panel too.
    func toggleHelpChat() {
        if isHelpChatShown {
            isHelpChatShown = false
            return
        }
        ensureChatViewModels()
        resumeLastChatIfUnopened()
        guard chatViewModel != nil else { return }
        // From the Settings window or tray-only mode the popup's window
        // comes forward first.
        bringMainWindowForward()
        isHelpChatShown = true
    }

    /// After a relaunch the AI Chat tab has not made its resume decision yet:
    /// the popup runs the same `enterTab` landing policy from the keys the tab
    /// stores, so it continues the last chat too. A landing in a project
    /// leaves it first (`enterHelpPopup`): the popup is outside projects.
    private func resumeLastChatIfUnopened() {
        guard let chatViewModel else { return }
        let last = LastChatNote(defaults: chatEnvironment.defaults, workspace: databaseManager?.dbPool.path ?? "")
        chatViewModel.enterHelpPopup(
            rememberedConversationID: last.id, rememberedCreatedAt: last.createdAt, lastViewedAt: last.viewedAt,
            now: chatEnvironment.now())
    }

    /// Opens the popup with `prefill` in its composer (an analytics hint's Discuss); an existing draft is kept.
    func openHelpChat(prefill: String) {
        ensureChatViewModels()
        guard let chatViewModel else { return }
        resumeLastChatIfUnopened()
        chatViewModel.prefillComposer(prefill)
        isHelpChatShown = true
    }

    /// ⌘/ (Help → Ask Watchtower…).
    func askWatchtower() {
        // The welcome tour covers the main window: nothing opens behind it.
        guard mainCommandsEnabled else { return }
        // The "?" card took the keyboard from the editor, and its popover holds it until it is gone.
        let behindCard = isScreenHelpShown ? screenHelp.webViewBehind : nil
        closeScreenHelp()
        let webView = webViewWithKeyboard() ?? behindCard
        switch HelpChatPolicy.action(destination: selectedDestination, editorHasKeyboard: webView != nil) {
        case .focusChatComposer:
            bringMainWindowForward()
            // The help panel may stand over the chat ⌘/ goes to.
            chatPanel = nil
            chatViewModel?.requestComposerFocus()
        case .editorToggleComment:
            // A web view without a focused Monaco text (a diff, a recipe form)
            // answers false: the popup opens instead.
            Task {
                let script = behindCard == nil ? Self.toggleComment : Self.focusTextAndToggleComment
                let handled = try? await webView?.evaluateJavaScript(script) as? Bool
                if handled != true { toggleHelpChat() }
            }
        case .togglePopup:
            toggleHelpChat()
        }
    }

    private static let toggleComment = "(window.wt && wt.toggleComment) ? wt.toggleComment() : false"
    /// The editor's text is still the page's active element, but may not have the focus back yet: `focus()` gives it
    /// back. Anything else that is active (the find field) stays as it is.
    private static let focusTextAndToggleComment = """
    (function () {
      var active = document.activeElement;
      if (!window.wt || !wt.toggleComment || !active) { return false; }
      if (active.classList.contains("inputarea") || active.classList.contains("native-edit-context")) { wt.focus(); }
      return wt.toggleComment();
    })()
    """

    /// The sidebar destinations shown right now (module, feature and source rules):
    /// the only screens a `watchtower-nav://` link in a chat answer may open.
    /// While the Inbox shows, the old Briefings, Day Plan, Tracks and Ideas
    /// names count too (`InboxRoute.aliasHosts`): they open its filters.
    var visibleHelpScreenIDs: Set<String> {
        let disabled = featureVisibility.disabledFeatureIDs
        let connected = featureVisibility.connectedSources
        let modules = moduleTabs
        let visible = SidebarDestination.allCases.filter {
            $0.isVisible(disabledFeatures: disabled, connected: connected, modules: modules)
        }
        var ids = Set(visible.map(\.rawValue))
        if visible.contains(.inbox) { ids.formUnion(InboxRoute.aliasHosts) }
        return ids
    }

    /// A `watchtower-nav://<screen>` link from AI Chat, the popup or an Inbox
    /// card: opens a visible screen — an old screen name its Inbox entry —
    /// and closes the popup. An unknown or hidden screen is ignored (the link
    /// does nothing), and so is every link while the welcome tour is up
    /// (`openModuleFromTour` closes it first). The tab of a removed module is
    /// taken too: `leaveHiddenTab` then opens Home (quiet start C126).
    /// A chat's Set Up Inbox button comes here too: its words go into the
    /// setup's field, and no rule is saved.
    func openNavLink(_ url: URL) {
        guard mainCommandsEnabled else { return }
        if let words = NavLink.inboxSetupWords(from: url) {
            receiveInboxSetup(words: words)
            chatPanel = nil
            return
        }
        guard let raw = NavLink.destination(from: url, allowed: visibleHelpScreenIDs.union(moduleTabs.hidden.map(\.rawValue)))
        else { return }
        if let route = InboxRoute.fromNavHost(raw, today: Self.inboxToday()) {
            openInbox(route)
        } else if let destination = SidebarDestination(rawValue: raw) {
            // As a sidebar click: Connections opens on its overview, the Inbox
            // by itself (its setup while there is none yet).
            if destination == .connections { openConnections() } else { pickedDestination = destination }
        } else {
            return
        }
        // A link to Chats that shows the help chat takes the box along, as on any way there; then either panel closes.
        helpChatCameUpInChats()
        chatPanel = nil
    }

    /// The web view that is, or contains, the key window's first responder.
    func webViewWithKeyboard() -> WKWebView? {
        var view = helpChat.keyWindow()?.firstResponder as? NSView
        while let current = view {
            if let web = current as? WKWebView { return web }
            view = current.superview
        }
        return nil
    }
}

enum HelpChatPrefill {
    /// The composer shares the AI Chat draft: never overwrite what the owner typed.
    static func merge(draft: String, prefill: String) -> String {
        let trimmed = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty || trimmed == prefill { return prefill }
        return draft + "\n" + prefill
    }
}

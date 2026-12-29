import Observation
import WatchtowerCore
import WebKit

/// The "?" card of the menu's top row (quiet start spec §4.1): whether it is up, for which tab, and whether its
/// questions can be asked at all.
@MainActor
@Observable
final class ScreenHelpState {
    fileprivate(set) var isCardShown = false
    /// The tab the card was opened on: it keeps its words while it fades after a change of tab.
    fileprivate(set) var destination = SidebarDestination.home
    /// The preferred provider's tool is not on this Mac. False while the check runs and after one that failed.
    fileprivate(set) var isToolMissing = false
    /// Counts "Which reactions are commands?": each press opens the cheat sheet in the Inbox.
    fileprivate(set) var cheatSheetRequests = 0
    /// The web view (the Files editor) that had the keyboard when the card opened: ⌘/ over the card is still for it.
    @ObservationIgnored fileprivate(set) weak var webViewBehind: WKWebView?
    @ObservationIgnored fileprivate var check: Task<Void, Never>?
    /// The preferred provider, and where its tool is (Go's own lookup, `ai which`: a file check, no request). Both run
    /// off the main thread; tests pass their own.
    @ObservationIgnored var provider: @Sendable () -> String = { Constants.aiProviderID() }
    @ObservationIgnored var locateTool: @Sendable (String) async -> AgentLookup = { await WatchtowerAIService.which(provider: $0) }

    /// Looks for the tool again; the answer of an earlier look is dropped. `onAvailable` runs when it is there and the
    /// card still up.
    fileprivate func checkTool(onAvailable: @escaping @MainActor () -> Void) {
        check?.cancel()
        isToolMissing = false
        let (provider, locateTool) = (provider, locateTool)
        check = Task { [weak self] in
            let isMissing = await Self.isToolMissing(provider: provider, locateTool: locateTool)
            guard !Task.isCancelled else { return }
            guard let self else { return }
            isToolMissing = isMissing
            if !isMissing, isCardShown { onAvailable() }
        }
    }

    /// Only a clean "not found": a provider without an agent of its own on this Mac (Ollama) needs no tool.
    nonisolated private static func isToolMissing(
        provider: @Sendable () -> String, locateTool: @Sendable (String) async -> AgentLookup
    ) async -> Bool {
        let id = provider()
        guard AgentRegistry.shared.sessionRow(id) != nil else { return false }
        return await locateTool(id) == .notFound
    }
}

extension AppState {
    /// The card is up; what closes the popover (Esc, a click outside) sets it to false.
    var isScreenHelpShown: Bool {
        get { screenHelp.isCardShown }
        set { if newValue { openScreenHelp() } else { closeScreenHelp() } }
    }

    /// The "?" button.
    func toggleScreenHelp() { isScreenHelpShown.toggle() }

    private func openScreenHelp() {
        // The welcome tour covers the main window: nothing opens over it.
        guard mainCommandsEnabled, !screenHelp.isCardShown else { return }
        screenHelp.destination = selectedDestination
        screenHelp.webViewBehind = webViewWithKeyboard()
        screenHelp.isCardShown = true
        // The chat is made once there is a tool to answer with: a starting model already talks to the engine (it discards
        // an earlier run's new chat). It then knows by the press whether the chat can be reached; a press ahead of the
        // check makes it in `askHelp`.
        screenHelp.checkTool { [weak self] in self?.ensureChatViewModels() }
    }

    func closeScreenHelp() {
        if screenHelp.isCardShown { screenHelp.isCardShown = false }
    }

    /// A ready question: to the help chat, or its section of the guide when the provider's tool is missing. A second
    /// press before the card is gone does nothing.
    func press(_ question: ScreenQuestion) async {
        guard screenHelp.isCardShown else { return }
        closeScreenHelp()
        switch question.action {
        case .reactionCheatSheet: screenHelp.cheatSheetRequests += 1
        case .ask where screenHelp.isToolMissing: openGuide(question.guide)
        case .ask: await askHelp(question.text, guide: question.guide)
        }
    }

    /// The card's field.
    func sendFromScreenHelp(_ text: String) async {
        guard screenHelp.isCardShown, !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        closeScreenHelp()
        await askHelp(text, guide: nil)
    }

    /// **Read the guide**: its first page.
    func openGuideFromScreenHelp() {
        closeScreenHelp()
        helpChat.openURL(GuideLinks.readme)
    }

    /// **Set Up AI**: Settings → System, where AI is.
    func setUpAIFromScreenHelp() {
        closeScreenHelp()
        openSettings(.system, anchor: nil)
    }
}

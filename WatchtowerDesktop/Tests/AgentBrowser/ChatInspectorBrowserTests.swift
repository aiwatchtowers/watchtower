import ChatUI
import ChatWire
import WatchtowerChatText
import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The agent browser in the big chat (#3215, spec §9.4): the inspector's third panel
/// and the ways to it.
@MainActor
final class ChatInspectorBrowserTests: XCTestCase {
    private var made: [BoundaryFixture] = []
    private var chats: [ChatViewModel] = []

    override func tearDown() async throws {
        chats.forEach { $0.conversation.stop() }
        made.forEach { $0.end() }
        (made, chats) = ([], [])
    }

    private func fixture() async throws -> (browser: BoundaryFixture, chat: ChatViewModel, id: Int64) {
        let browser = try await BoundaryFixture(chat: true)
        made.append(browser)
        guard case let .chat(id) = browser.key else { throw BrowserWire.Failure(.failed, "no chat") }
        let chat = ChatViewModel(client: RecordingChatClient(), dbPool: browser.space.pool, cliRunner: FakeCLIRunner())
        chats.append(chat)
        chat.browserPanels = BrowserPanelCenter(host: browser.host)
        chat.select(conversationID: id)
        return (browser, chat, id)
    }

    private var sources: [ChatSource] { [ChatSource(kind: "web", title: "One", url: "https://example.com/one", ref: "web:1")] }

    func testInspectorSwitchesToBrowserOnFirstOpen() async throws {
        let (browser, chat, _) = try await fixture()
        chat.openSources(messageID: 1, sources: sources)
        XCTAssertEqual(chat.inspectorMode, .sources)

        try await browser.open(html: "One")
        await eventually("the browser is in front") { chat.inspectorMode == .browser }
        XCTAssertEqual(chat.openInspectorModes, [.sources, .browser])

        // The owner goes back to the sources: the next page does not take them away.
        chat.showInspector(.sources)
        XCTAssertEqual(chat.inspectorMode, .sources)
        try await browser.open(html: "Two", at: "/two")
        XCTAssertEqual(chat.inspectorMode, .sources)

        chat.showInspector(.browser)
        XCTAssertEqual(chat.inspectorMode, .browser)
        chat.closeBrowserPanel()
        XCTAssertEqual(chat.inspectorMode, .sources)
        XCTAssertNotNil(chat.browserPanel?.browser, "closing the panel stops nothing")
    }

    /// The panel is the chat's own: another chat shows none, and it is as it was on return.
    func testPanelBelongsToItsChat() async throws {
        let (browser, chat, id) = try await fixture()
        try await browser.open(html: "One")
        await eventually("the panel opened") { chat.inspectorMode == .browser }
        chat.toggleInspectorExpanded()
        XCTAssertTrue(chat.isInspectorExpanded)
        chat.select(conversationID: try browser.space.chat())
        XCTAssertNil(chat.inspectorMode)
        XCTAssertFalse(chat.isInspectorExpanded)
        chat.select(conversationID: id)
        XCTAssertEqual(chat.inspectorMode, .browser)
        chat.showLanding(inProject: nil)
        XCTAssertNil(chat.browserPanel, "the landing has no chat")
    }

    /// The browser went away under an expanded panel: the conversation is back.
    func testConversationIsBackWhenTheBrowserCloses() async throws {
        let (browser, chat, _) = try await fixture()
        try await browser.open(html: "One")
        await eventually("the panel opened") { chat.inspectorMode == .browser }
        chat.toggleInspectorExpanded()
        try browser.space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
        await browser.host.recheck()
        await eventually("the panel closed") { chat.inspectorMode == nil }
        XCTAssertFalse(chat.isInspectorExpanded)
        XCTAssertFalse(chat.showsInspectorColumn)
    }

    /// No host in this app: nothing of the browser in the chat.
    func testNoHostNoBrowser() async throws {
        let (_, chat, _) = try await fixture()
        chat.browserPanels = BrowserPanelCenter()
        XCTAssertNil(chat.browserPanel)
        chat.openBrowserPanel(for: card("chat:1"))
        XCTAssertNil(chat.inspectorMode)
    }

    // MARK: - The cards

    private func card(_ key: String?, conversation: Int64? = nil) -> AgentAction {
        let args = key.map { #"{"hosts":["app.example.com"],"instance_key":"\#($0)"}"# } ?? "{}"
        return AgentAction(id: 1, tool: "browser_signin", argsJSON: args, conversationID: conversation ?? 0, turnID: "t1")
    }

    func testCardNamesItsChat() {
        XCTAssertEqual(BrowserCardPanel.chatID(of: card("chat:7")), 7)
        XCTAssertEqual(BrowserCardPanel.chatID(of: card("chat:7", conversation: 3)), 7)
        XCTAssertEqual(BrowserCardPanel.chatID(of: card(nil, conversation: 3)), 3)
        XCTAssertNil(BrowserCardPanel.chatID(of: card("session:7", conversation: 3)), "a session's browser is not in a chat")
        XCTAssertNil(BrowserCardPanel.chatID(of: card("chat:x", conversation: 3)))
        XCTAssertNil(BrowserCardPanel.chatID(of: card(nil)))
    }

    /// The card in the thread, over the services the app gives it.
    func testThreadCardOpensThePanel() async throws {
        let (_, chat, id) = try await fixture()
        XCTAssertNil(chat.inspectorMode)
        let card = ChatUI.AgentActionCard(action: card("chat:\(id)"), services: ChatThreadView(chatVM: chat, ownerName: "Alex").approvals)
            .environment(\.chatUIStyle, DesignKitChatStyle())
        try card.inspect().find(button: "Open the panel").tap()
        XCTAssertEqual(chat.inspectorMode, .browser)
        XCTAssertEqual(chat.browserPanel?.state, .start)
    }

    /// The card in the Inbox's Needs approval.
    func testInboxCardOffersThePanel() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        // Go's case of one row per kind of action; the browser's own card differs by its arguments only.
        let tower = try FeedCaseTransport.seeded("desktop_rows_action_kinds", pool: pool)
        let suite = "ChatInspectorBrowserTests.\(UUID().uuidString)"
        defer { UserDefaults.standard.removePersistentDomain(forName: suite) }
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: try XCTUnwrap(UserDefaults(suiteName: suite)))
        await vm.followWriting(tower)
        var opened: [Int64?] = []
        var view = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .off, isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }
        )
        view.onOpenBrowserPanel = { opened.append(BrowserCardPanel.chatID(of: $0)) }
        var shown: MacAgentActionCard?
        for row in vm.listEntries where shown == nil {
            await vm.selectListEntry(row.id, byOwner: true)
            shown = try? view.inspect().find(MacAgentActionCard.self).actualView()
        }
        try XCTUnwrap(shown, "no approval is drawn as a card").onOpenBrowserPanel?(card("chat:7"))
        XCTAssertEqual(opened, [7])
    }
}

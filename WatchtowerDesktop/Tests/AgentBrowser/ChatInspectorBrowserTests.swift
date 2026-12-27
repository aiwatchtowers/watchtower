import ChatUI
import ChatWire
import GRDB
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

    private func fixture(
        _ runner: FakeCLIRunner = FakeCLIRunner(), client: RecordingChatClient = RecordingChatClient()
    ) async throws -> (browser: BoundaryFixture, chat: ChatViewModel, id: Int64) {
        let browser = try await BoundaryFixture(chat: true)
        made.append(browser)
        guard case let .chat(id) = browser.key else { throw BrowserWire.Failure(.failed, "no chat") }
        let chat = ChatViewModel(client: client, dbPool: browser.space.pool, provider: .claude, cliRunner: runner)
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
        XCTAssertEqual(chat.inspectorModes, [.artifacts, .sources, .browser])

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
        XCTAssertFalse(chat.isInspectorExpanded)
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

    /// The browser was the only panel, and expanded: the next panel opens beside the conversation.
    func testNextPanelIsNotExpandedAfterTheBrowserWent() async throws {
        let (browser, chat, _) = try await fixture()
        try await browser.open(html: "One")
        await eventually("the panel opened") { chat.inspectorMode == .browser }
        chat.toggleInspectorExpanded()
        try browser.space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
        await browser.host.recheck()
        await eventually("the panel closed") { chat.inspectorMode == nil }
        chat.openSources(messageID: 1, sources: sources)
        XCTAssertEqual(chat.inspectorMode, .sources)
        XCTAssertFalse(chat.isInspectorExpanded)
    }

    // MARK: - An artifact edit beside the browser

    private static let unsavedLine = "Couldn't save your edit of “plan”. Open the artifact to try again."

    /// An open edit of the chat's artifact, not saved yet.
    private func editing(
        _ client: RecordingChatClient = RecordingChatClient()
    ) async throws -> (browser: BoundaryFixture, chat: ChatViewModel, id: Int64) {
        let (browser, chat, id) = try await fixture(client: client)
        let draft = ArtifactDraft(key: "plan", kind: "document", title: "plan", meta: [:], content: "one", isComplete: true)
        try await browser.space.pool.write { db in
            let reply = try TestDatabase.insertChatMessage(db, conversationID: id, role: "assistant", text: "")
            _ = try ChatArtifactQueries.saveVersion(db, conversationID: id, messageID: reply, draft: draft, edited: false)
        }
        chat.openArtifact(key: "plan")
        let panel = try XCTUnwrap(chat.artifactPanel)
        panel.beginEdit()
        panel.editText = "mine"
        return (browser, chat, id)
    }

    /// The agent's first page, with its edit or behind another tab of the panel: the browser opens behind, with its tab.
    private func openBehind(_ browser: BoundaryFixture, _ chat: ChatViewModel, shows mode: ChatInspectorMode = .artifacts) async throws {
        try await browser.open(html: "One")
        await eventually("the browser opened") { chat.browserPanel?.isOpen == true }
        XCTAssertEqual(chat.inspectorMode, mode, "nothing comes in front of an open edit")
        XCTAssertEqual(chat.inspectorModes, [.artifacts, .sources, .browser])
    }

    func testTheFirstPageOpensBehindAnOpenEdit() async throws {
        let (browser, chat, _) = try await editing()
        try await openBehind(browser, chat)
        XCTAssertEqual(chat.artifactPanel?.editText, "mine")
        chat.artifactPanel?.cancelEdit()
        XCTAssertEqual(chat.inspectorMode, .artifacts, "it does not come forward later by itself")
        chat.showInspector(.browser)
        XCTAssertEqual(chat.inspectorMode, .browser)
    }

    func testTheFirstPageOpensBehindAnEditUnderTheSources() async throws {
        let (browser, chat, _) = try await editing()
        chat.openSources(messageID: 1, sources: sources)
        try await openBehind(browser, chat, shows: .sources)
    }

    /// The owner is in another chat meanwhile: back in this one the edit is in front.
    func testTheFirstPageOpensBehindTheEditOfAnotherChat() async throws {
        let (browser, chat, id) = try await editing()
        chat.select(conversationID: try browser.space.chat())
        try await browser.open(html: "One")
        await eventually("the page is there") { chat.browserPanels.model(for: .chat(id))?.isOpen == true }
        chat.select(conversationID: id)
        XCTAssertEqual(chat.inspectorMode, .artifacts)
        XCTAssertEqual(chat.artifactPanel?.editText, "mine")
        XCTAssertTrue(chat.inspectorModes.contains(.browser))
    }

    /// No edit on screen: an artifact only read, or an edit the owner closed the panel over, holds nothing back.
    func testTheFirstPageComesInFrontWithoutAnEdit() async throws {
        for closes in [false, true] {
            let (browser, chat, _) = try await editing()
            if closes { chat.closeInspector() } else { chat.artifactPanel?.cancelEdit() }
            try await browser.open(html: "One")
            await eventually("the browser is in front") { chat.inspectorMode == .browser }
        }
    }

    /// Another chat is shown as its conversation, also when the panel stays open there (board #3301).
    func testAnotherChatIsNeverShownExpanded() async throws {
        let (browser, chat, id) = try await editing()
        let other = try browser.space.chat()
        chat.toggleInspectorExpanded()
        XCTAssertTrue(chat.isInspectorExpanded)
        chat.select(conversationID: other)
        XCTAssertEqual(chat.inspectorMode, .artifacts)
        XCTAssertFalse(chat.isInspectorExpanded)
        chat.browserPanel?.open()
        XCTAssertFalse(chat.isInspectorExpanded)
        chat.toggleInspectorExpanded()
        chat.select(conversationID: id)
        XCTAssertFalse(chat.isInspectorExpanded)
        chat.select(conversationID: other)
        XCTAssertEqual(chat.inspectorMode, .browser)
        XCTAssertFalse(chat.isInspectorExpanded, "an open browser does not hide this chat's conversation")
    }

    /// The Browser tab: never before this chat's browser, then for the rest of the run; choosing it opens the panel.
    func testTheBrowserTabIsOfferedOnceThisChatHadOne() async throws {
        let (browser, chat, id) = try await fixture()
        chat.select(conversationID: try browser.space.chat())
        chat.showArtifactsList()
        XCTAssertEqual(chat.inspectorModes, [.artifacts, .sources], "this chat has no browser")
        chat.select(conversationID: id)
        XCTAssertEqual(chat.inspectorModes, [.artifacts, .sources, .browser], "a granted browser without a page yet")
        XCTAssertEqual(chat.inspectorMode, .artifacts)
        try await browser.open(html: "One")
        await eventually("the browser is in front") { chat.inspectorMode == .browser }
        chat.closeInspector()
        XCTAssertNil(chat.inspectorMode)
        chat.showArtifactsList()
        XCTAssertEqual(chat.inspectorModes, [.artifacts, .sources, .browser])
        chat.showInspector(.browser)
        XCTAssertEqual(chat.inspectorMode, .browser)
        XCTAssertNotNil(chat.browserPanel?.browser, "closing the panel stopped nothing")
        try browser.space.execute("INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)")
        await browser.host.recheck()
        await eventually("the browser went, the list stays") { chat.inspectorMode == .artifacts }
        XCTAssertTrue(chat.inspectorModes.contains(.browser))
        chat.select(conversationID: try browser.space.chat())
        XCTAssertEqual(chat.inspectorModes, [.artifacts, .sources])
        XCTAssertNotEqual(chat.conversationID, id)
    }

    /// The browser comes in front of an open edit by the owner's choice: the same panel waits behind it with the text,
    /// also after the browser is closed, and an artifact opened meanwhile comes in front of the browser.
    func testTheBrowserInFrontKeepsTheEdit() async throws {
        let (browser, chat, _) = try await editing()
        let panel = try XCTUnwrap(chat.artifactPanel)
        try await openBehind(browser, chat)
        chat.showInspector(.browser)
        XCTAssertEqual(chat.inspectorMode, .browser)
        XCTAssertTrue(chat.artifactPanel === panel)
        chat.openArtifact(key: "plan")
        XCTAssertEqual(chat.inspectorMode, .artifacts)
        XCTAssertEqual(panel.editText, "mine")

        chat.showInspector(.browser)
        chat.closeBrowserPanel()
        XCTAssertEqual(chat.inspectorMode, .artifacts)
        XCTAssertTrue(chat.artifactPanel === panel && panel.showsEditor)
        XCTAssertEqual(panel.editText, "mine")
    }

    /// The whole inspector closed, or another chat opened, with the browser in front of the edit: kept like any other exit.
    func testLeavingWithTheBrowserInFrontKeepsTheEdit() async throws {
        let (browser, chat, id) = try await editing()
        let other = try browser.space.chat()
        try await openBehind(browser, chat)
        for exit in [{ chat.closeInspector() }, { chat.select(conversationID: other) }, { chat.showLanding() }] {
            // closeInspector() closed the browser on the first round: open it again so every exit leaves it in front.
            chat.browserPanel?.open()
            chat.showInspector(.browser)
            XCTAssertEqual(chat.inspectorMode, .browser)
            exit()
            XCTAssertNil(chat.artifactPanel)
            if chat.conversationID != id || chat.isOnLanding { chat.select(conversationID: id) }
            chat.openArtifact(key: "plan")
            XCTAssertEqual(chat.inspectorMode, .artifacts)
            XCTAssertEqual(chat.artifactPanel?.showsEditor, true)
            XCTAssertEqual(chat.artifactPanel?.editText, "mine")
        }
    }

    /// A save that failed behind the browser is told in the chat until the artifact is in front again.
    func testAFailedSaveBehindTheBrowserIsTold() async throws {
        let client = RecordingChatClient()
        let (browser, chat, _) = try await editing(client)
        client.answer = { _ in .refused(code: "closed", message: "") }
        try await openBehind(browser, chat)
        chat.showInspector(.browser)
        await chat.artifactPanel?.saveEdit()
        XCTAssertEqual(chat.errorMessage, Self.unsavedLine)
        chat.showInspector(.artifacts)
        XCTAssertNil(chat.errorMessage, "the panel says it now")
        chat.showInspector(.browser)
        XCTAssertEqual(chat.errorMessage, Self.unsavedLine)
        chat.closeBrowserPanel()
        XCTAssertNil(chat.errorMessage)
        XCTAssertEqual(chat.artifactPanel?.editText, "mine")
    }

    // MARK: - The answer to a sign-in card

    private static let doneArguments = #"{"hosts":["allowed.example.com"],"instance_key":"chat:ID"}"#

    /// A chat whose agent waits with a card of `tool` for the sign-in that is open.
    private func signIn(
        _ runner: FakeCLIRunner, tool: String = "browser_signin"
    ) async throws -> (browser: BoundaryFixture, panel: BrowserPanelModel, card: Int64, args: String) {
        let (browser, chat, id) = try await fixture(runner)
        let args = Self.doneArguments.replacingOccurrences(of: "ID", with: "\(id)")
        let card = try await browser.space.pool.write {
            try TestDatabase.insertAgentAction($0, tool: tool, argsJSON: args, conversationID: id, turnID: "t1")
        }
        browser.host.commands.signinAddress = { URL(string: "http://\($0)/") }
        browser.proxy.serve("allowed.example.com/", .html("Sign in"))
        let panel = try XCTUnwrap(chat.browserPanel)
        let answer = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "action:\(card)"])
        XCTAssertNil(answer.error)
        await browser.shown("http://allowed.example.com/")
        return (browser, panel, card, args)
    }

    /// A CLI that settles the card as `watchtower actions` does.
    private func settling(_ pool: @escaping @Sendable () -> DatabasePool?) -> FakeCLIRunner {
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true}"#.utf8))
        runner.onRun = { args in
            guard args.count > 2, args[0] == "actions", let id = Int64(args[2]) else { return }
            let status = args[1] == "approve" ? "applied" : "rejected"
            try? await pool()?.write { try $0.execute(sql: "UPDATE agent_actions SET status = ? WHERE id = ?", arguments: [status, id]) }
        }
        return runner
    }

    /// Done and Cancel send what the card's own buttons send.
    func testDoneAndCancelAnswerTheCard() async throws {
        for isDone in [true, false] {
            let pool = PoolBox()
            let runner = settling { pool.value }
            let (browser, panel, card, args) = try await signIn(runner)
            pool.value = browser.space.pool
            await (isDone ? panel.signinDone() : panel.signinCancel())?.value
            XCTAssertEqual(browser.instance.signin?.state, isDone ? .done : .cancelled)
            let patch = #"{"answer":{"answers":[{"id":"signin","labels":["Done"],"other":""}]}}"#
            XCTAssertEqual(runner.invocations.filter { $0.first == "actions" }, [isDone
                ? ["actions", "approve", "\(card)", "--args-sha256", AgentActionFeed.argsSHA256(args), "--patch", patch, "--json"]
                : ["actions", "reject", "\(card)", "--json"]])
            XCTAssertNil(panel.problem)
        }
    }

    /// Answered on the phone, or withdrawn: nothing is sent and nothing is said.
    func testASettledCardIsLeftAlone() async throws {
        let runner = FakeCLIRunner()
        let (browser, panel, card, _) = try await signIn(runner)
        try browser.space.execute("UPDATE agent_actions SET status = 'applied' WHERE id = \(card)")
        await panel.signinDone()?.value
        XCTAssertEqual(runner.invocations.filter { $0.first == "actions" }, [])
        XCTAssertNil(panel.problem)
    }

    func testAFailedCardAnswerIsTold() async throws {
        let runner = FakeCLIRunner()
        let (browser, panel, card, _) = try await signIn(runner)
        runner.shouldThrow = CLIRunnerError.binaryNotFound
        await panel.signinDone()?.value
        XCTAssertEqual(browser.instance.signin?.state, .done)
        XCTAssertEqual(try browser.space.string("SELECT status FROM agent_actions WHERE id = \(card)"), "pending")
        let problem = try XCTUnwrap(panel.problem)
        XCTAssertTrue(problem.contains("the card") && problem.contains("allowed.example.com"), problem)
    }

    func testAnotherCardIsNotAnswered() async throws {
        let runner = FakeCLIRunner()
        let (_, panel, _, _) = try await signIn(runner, tool: "create_target")
        await panel.signinDone()?.value
        XCTAssertEqual(runner.invocations.filter { $0.first == "actions" }, [])
        XCTAssertNotNil(panel.problem)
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

/// The workspace's database, known only once the chat that needs the CLI is made.
private final class PoolBox: @unchecked Sendable { var value: DatabasePool? }

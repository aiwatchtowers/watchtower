import ChatWire
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The big chat's live line over a real browser (spec 2026-12-19-chat-finish §9): whose panel it reads, and when that
/// gives a site. The words and the line itself are in `ChatLiveLineTests`.
@MainActor
final class ChatBrowserLiveLineTests: XCTestCase {
    private var made: [BoundaryFixture] = []

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
    }

    /// A chat whose browser shows a page to the agent, and its panel.
    private func fixture(
        page: Bool = true
    ) async throws -> (browser: BoundaryFixture, center: BrowserPanelCenter, panel: BrowserPanelModel, id: Int64) {
        let browser = try await BoundaryFixture(chat: true)
        made.append(browser)
        guard case let .chat(id) = browser.key else { throw BrowserWire.Failure(.failed, "no chat") }
        let center = BrowserPanelCenter(host: browser.host)
        let panel = try XCTUnwrap(center.model(for: browser.key))
        if page {
            try await browser.open(html: "One", at: "/one?token=1")
            await eventually("the page is there") { panel.hasPage }
        }
        return (browser, center, panel, id)
    }

    /// What the line reads while the chat's answer runs `verb`.
    private func activity(_ center: BrowserPanelCenter, _ id: Int64?, verb: String? = "read", running: Bool = true) -> ChatBrowserActivity? {
        let reply = ChatFeed.Message(id: 2, role: "assistant", text: "", status: "pending", createdAt: Date(),
                                     steps: [.init(name: "Bash", browserVerb: verb)])
        return ChatLiveLine.browser(in: center, conversationID: id, messages: [reply], running: running)
    }

    /// The whole way: the chat on screen, its feed and its browser into the line's text.
    func testTheChatsLineNamesItsBrowsersSite() async throws {
        let (browser, center, _, id) = try await fixture()
        let chat = ChatViewModel(client: RecordingChatClient(), dbPool: browser.space.pool, provider: .claude)
        defer { chat.conversation.stop() }
        chat.browserPanels = center
        chat.select(conversationID: id)
        let reply = ChatFeed.Message(id: 2, role: "assistant", text: "", status: "partial", createdAt: Date(),
                                     steps: [.init(name: "Bash", browserVerb: "read")])
        chat.conversation.store.apply(.snapshot(ChatFeed(
            conversation: .init(id: id, title: "Flights", lease: .init(owner: "hub", turnID: "t1")), messages: [reply])))
        chat.feedChanged()
        let work = ChatLiveLine(chatVM: chat).snapshot(of: chat.liveMessages, running: chat.conversation.isTurnRunning, at: Date())
        XCTAssertEqual(work?.current?.summary, "allowed.example.com · reading the page")
    }

    private let reading = ChatBrowserActivity(site: "allowed.example.com", action: "reading the page")

    func testThisChatsPageGivesTheSite() async throws {
        let (_, center, panel, id) = try await fixture()
        XCTAssertEqual(activity(center, id), reading)
        XCTAssertEqual(activity(center, id)?.site, panel.address.map(BrowserPanelModel.host(of:)), "the panel's own form")
        XCTAssertNil(activity(center, id, verb: nil), "no browser step")
        XCTAssertNil(activity(center, id, running: false), "no answer runs")
        XCTAssertNil(activity(center, id, verb: "open"), "the page that shows is the one being left")
    }

    func testAnotherChatsPageGivesNone() async throws {
        let (_, center, _, id) = try await fixture()
        XCTAssertNil(activity(center, id + 1))
        XCTAssertNil(activity(center, nil), "the landing has no chat")
        XCTAssertNil(center.existingModel(for: .chat(id + 1)), "looking makes no panel")
        // A workbench session's browser of the same number is not the chat's.
        XCTAssertNotNil(center.model(for: .session(id + 1)))
        XCTAssertNil(activity(center, id + 1))
    }

    func testTheOwnerAtTheWheelGivesNone() async throws {
        let (_, center, panel, id) = try await fixture()
        panel.takeOver()
        XCTAssertEqual(panel.status, .owner)
        XCTAssertTrue(panel.hasPage)
        XCTAssertNil(activity(center, id))
        panel.giveBack()
        XCTAssertEqual(activity(center, id), reading)
    }

    func testAnOpenSignInGivesNone() async throws {
        let (browser, center, panel, id) = try await fixture()
        let answer = try await browser.command("login_open", ["host": "allowed.example.com", "ref": "ask:1"])
        XCTAssertNil(answer.error)
        XCTAssertEqual(panel.status, .signin("allowed.example.com"))
        XCTAssertTrue(panel.hasPage)
        XCTAssertNil(activity(center, id, verb: "login"))
        XCTAssertNil(activity(center, id))
    }

    func testAStoppedBrowserGivesNone() async throws {
        let (_, center, panel, id) = try await fixture()
        XCTAssertEqual(activity(center, id), reading)
        await panel.stop().value
        XCTAssertNil(activity(center, id))
    }

    func testABrowserWithoutAPageOrWithABlockedOneGivesNone() async throws {
        let (browser, center, panel, id) = try await fixture(page: false)
        XCTAssertNil(activity(center, id))
        let answer = try await browser.command("open", ["url": "http://other.example.net/a"])
        XCTAssertEqual(answer.error?.code, .outsideGrant, answer.line)
        await eventually("the blocked page is there") { panel.state == .blocked("other.example.net") }
        // Only the page's state keeps the host off the line: the panel has its address, and the agent is at the wheel.
        XCTAssertEqual(panel.address?.host(), "other.example.net")
        XCTAssertEqual(panel.status, .agent)
        XCTAssertNil(activity(center, id))
    }
}

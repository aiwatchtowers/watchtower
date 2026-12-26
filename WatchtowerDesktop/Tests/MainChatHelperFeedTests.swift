import AppKit
@testable import ChatUI
import ChatWire
import GRDB
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The helper's feed in the main chat's window: which helper is open, what closes it, Show, and the chat kept under it
/// (spec 2026-12-19-chat-finish §6). What it reads is in `ChatHelperFeedTests`.
@MainActor
final class MainChatHelperFeedTests: XCTestCase {
    private let start = Date(timeIntervalSince1970: 1_790_000_000)
    private var path: String!
    private var client: RecordingChatClient!
    private var vm: ChatViewModel!
    private var window: NSWindow?

    override func setUpWithError() throws {
        let pool: DatabasePool
        (pool, path) = try TestDatabase.createPool()
        client = RecordingChatClient()
        answerHelpers(with: page())
        vm = ChatViewModel(client: client, dbPool: pool, provider: .claude)
        vm.select(conversationID: 4)
    }

    override func tearDown() {
        window?.close()
        window = nil
        vm.conversation.stop()
        TestDatabase.cleanup(path: path)
    }

    private func page(waiting: Bool = false) -> ChatHelperPage {
        ChatHelperPage(task: "Compare the regions", status: "running", events: [
            .init(seq: 0, kind: "tool", name: "search", ok: waiting ? nil : true, isWaiting: waiting, summary: "Reading notes",
                  startedAt: start, endedAt: waiting ? nil : start)
        ], nextSeq: 0)
    }

    private func answerHelpers(with page: ChatHelperPage?) {
        client.answer = { op in
            guard case .chatHelper = op else { return nil }
            return page.map { .applied(.helper($0)) } ?? .refused(code: "not_found", message: "no such helper")
        }
    }

    private static let isRead: @Sendable (ChatOperation) -> Bool = { if case .chatHelper = $0 { true } else { false } }

    private var reads: [ChatOperation] { client.ops.filter(Self.isRead) }

    private func helper(_ id: Int64, status: String = "running", rev: String = "1") -> ChatFeed.Helper {
        .init(id: id, toolID: "tool-\(id)", step: 0, type: "Explore", description: "Helper \(id)", status: status,
              startedAt: start, endedAt: status == "running" ? nil : start + 20, rev: rev)
    }

    private func reply(_ id: Int64, status: String = "complete", helpers: [ChatFeed.Helper] = []) -> ChatFeed.Message {
        .init(id: id, role: "assistant", text: "Answer \(id)", status: status, createdAt: start,
              steps: helpers.map { _ in .init(name: "Agent", outcome: .running, summary: "Agent") }, helpers: helpers)
    }

    private func show(_ messages: [ChatFeed.Message], running: Bool = true, hasEarlier: Bool = false) {
        let lease = running ? ChatFeed.Lease(owner: "hub", turnID: "t1") : nil
        vm.conversation.store.apply(.snapshot(ChatFeed(
            conversation: .init(id: 4, title: "Q4 report", lease: lease), messages: messages, hasMore: hasEarlier
        )))
        vm.feedChanged()
    }

    /// Returns once the open helper's read is in: it runs on a task the test cannot await.
    private func settle(file: StaticString = #filePath, line: UInt = #line) async {
        for _ in 0..<10_000 {
            if let feed = vm.openedHelper?.feed, feed.page != nil || feed.loadFailed { return }
            await Task.yield()
        }
        XCTFail("the helper's feed was never read", file: file, line: line)
    }

    private func openHelper(status: String = "running") async {
        show([reply(2, status: "partial", helpers: [helper(3, status: status)])])
        vm.openHelper(3)
        await settle()
    }

    // MARK: - Open and close

    func testOpeningReadsTheHelperAndClosingLeavesTheChat() async {
        await openHelper()
        XCTAssertEqual(vm.openHelperID, 3)
        XCTAssertEqual(reads, [.chatHelper(conversationID: 4, helperID: 3, afterSeq: -1)])
        XCTAssertEqual(vm.openedHelper?.feed.page, page())
        vm.openHelper(3)
        XCTAssertEqual(reads.count, 1, "a second click on the open one")
        vm.closeHelper()
        XCTAssertNil(vm.openHelperID)
        XCTAssertEqual(vm.conversationID, 4)
        XCTAssertFalse(client.ops.contains { if case .cancel = $0 { true } else { false } }, "closing stops nothing")
    }

    func testAHelperTheChatDoesNotHoldDoesNotOpen() {
        show([reply(2, status: "partial", helpers: [helper(3)])])
        vm.openHelper(99)
        XCTAssertNil(vm.openHelperID)
    }

    func testAHelperOfAnOlderAnswerOpens() async {
        show([reply(2, helpers: [helper(3, status: "done")]), reply(5, helpers: [helper(6, status: "done")])], running: false)
        vm.openHelper(3)
        await settle()
        XCTAssertEqual(vm.openHelperID, 3)
        XCTAssertEqual(reads, [.chatHelper(conversationID: 4, helperID: 3, afterSeq: -1)])
    }

    func testANewRevReadsAgainAndTheSameOneDoesNot() async {
        await openHelper()
        show([reply(2, status: "partial", helpers: [helper(3, status: "done", rev: "2")])])
        await client.sent(2, matching: Self.isRead)
        XCTAssertEqual(vm.openedHelper?.helper.status, "done", "the header follows the feed")
        let reply = ChatFeed.Message(id: 2, role: "assistant", text: "More words", status: "partial", createdAt: start,
                                     helpers: [helper(3, status: "done", rev: "2")])
        show([reply])
        for _ in 0..<50 { await Task.yield() }
        XCTAssertEqual(reads.count, 2)
    }

    func testSwitchingTheChatClosesTheHelper() async {
        await openHelper()
        vm.select(conversationID: 5)
        XCTAssertNil(vm.openHelperID)
    }

    func testTheLandingClosesTheHelper() async {
        await openHelper()
        vm.showLanding()
        XCTAssertNil(vm.openHelperID)
    }

    func testTheAnswerGoneClosesTheHelper() async {
        await openHelper()
        show([reply(7)], running: false)
        XCTAssertNil(vm.openHelperID, "the answer was written again: its helpers went with it")
    }

    func testTheSameAnswerWithoutTheHelperClosesIt() async {
        await openHelper()
        show([reply(2)])
        XCTAssertNil(vm.openHelperID)
    }

    func testTheChatGoneClosesTheHelper() async {
        await openHelper()
        vm.conversation.store.apply(.gone)
        vm.feedChanged()
        XCTAssertNil(vm.openHelperID)
    }

    /// The feed holds the newest messages: an answer that only slid off the page is still there.
    func testAnAnswerThatSlidOffThePageKeepsTheHelper() async {
        await openHelper()
        show([reply(7)], running: false, hasEarlier: true)
        XCTAssertEqual(vm.openHelperID, 3)
    }

    /// An open helper is in memory only: a relaunch opens on the chat.
    func testANewWindowStartsOnTheChat() async throws {
        await openHelper()
        let (pool, other) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: other) }
        let relaunched = ChatViewModel(client: client, dbPool: pool, provider: .claude)
        defer { relaunched.conversation.stop() }
        relaunched.select(conversationID: 4)
        XCTAssertNil(relaunched.openHelperID)
    }

    /// Where the feed then stands is in `MainChatHelperReachTests`.
    func testShowClosesTheHelperAndGoesToTheEndOfTheChat() async {
        answerHelpers(with: page(waiting: true))
        await openHelper()
        XCTAssertEqual(vm.openedHelper?.feed.isWaitingForApproval, true)
        vm.showHelperApproval()
        XCTAssertNil(vm.openHelperID)
        XCTAssertNil(vm.conversation.focusMessageID, "no message holds the feed")
        XCTAssertEqual(vm.feedEndJumps, 1)
    }

    func testARefusedReadShowsTheErrorAndRetryReads() async {
        answerHelpers(with: nil)
        await openHelper()
        XCTAssertEqual(vm.openedHelper?.feed.loadFailed, true)
        answerHelpers(with: page())
        await vm.openedHelper?.feed.retry()
        XCTAssertEqual(vm.openedHelper?.feed.loadFailed, false)
        XCTAssertEqual(vm.openedHelper?.feed.page, page())
    }

    // MARK: - Esc

    func testEscClosesTheHelperThenTheStepsThenIsTheHosts() async {
        await openHelper()
        vm.livePanes.toggleSteps(vm.livePaneKey)
        XCTAssertTrue(vm.showsLiveSteps)
        XCTAssertTrue(vm.closeHelperOrSteps())
        XCTAssertNil(vm.openHelperID)
        XCTAssertTrue(vm.showsLiveSteps)
        XCTAssertTrue(vm.closeHelperOrSteps())
        XCTAssertFalse(vm.showsLiveSteps)
        XCTAssertFalse(vm.closeHelperOrSteps())
    }

    /// In the composer Esc stops the answer; with the steps open it closes them and the answer goes on.
    func testEscInTheComposerClosesTheStepsBeforeItStopsTheAnswer() async throws {
        show([reply(2, status: "partial")])
        vm.livePanes.toggleSteps(vm.livePaneKey)
        let host = hostInWindow(MainChatComposer(chatVM: vm, maxHeight: 120))
        let field = try XCTUnwrap(Self.views(NSTextView.self, in: host).first)
        let isCancel: @Sendable (ChatOperation) -> Bool = { if case .cancel = $0 { true } else { false } }
        field.doCommand(by: #selector(NSResponder.cancelOperation(_:)))
        XCTAssertFalse(vm.showsLiveSteps)
        for _ in 0..<50 { await Task.yield() }
        XCTAssertFalse(client.ops.contains(where: isCancel))
        field.doCommand(by: #selector(NSResponder.cancelOperation(_:)))
        await client.sent(1, matching: isCancel)
    }

    // MARK: - The views

    /// The helper stands over the chat: the chat's composer takes nothing, and the reading place is there afterwards.
    func testClosingTheHelperFindsTheSameReadingPlace() async throws {
        let long = Array(repeating: "A line of the answer.", count: 12).joined(separator: "\n\n")
        let older = (10..<30).map { ChatFeed.Message(id: $0, role: "assistant", text: long, createdAt: start) }
        show(older + [reply(40, helpers: [helper(3, status: "done")])], running: false)
        let chatVM: ChatViewModel = vm
        let root = ChatHelperCover(chatVM: chatVM) { ChatThreadView(chatVM: chatVM, ownerName: "Alex") }
            .environment(AppState()).macChatStyle(hooks: ChatMacArtifactHooks())
        let host = hostInWindow(root)
        func feed() throws -> NSScrollView {
            try XCTUnwrap(Self.views(NSScrollView.self, in: host).max { height($0) < height($1) })
        }
        func height(_ scroll: NSScrollView) -> CGFloat { scroll.documentView?.frame.height ?? 0 }
        let chat = try feed()
        chat.contentView.scroll(to: NSPoint(x: 0, y: 900))
        chat.reflectScrolledClipView(chat.contentView)
        spin(0.3)
        let place = chat.contentView.bounds.origin.y
        XCTAssertGreaterThan(place, 100)
        vm.openHelper(3)
        await settle()
        spin(0.3)
        XCTAssertGreaterThan(Self.views(NSScrollView.self, in: host).filter { $0.documentView != nil }.count, 1, "the helper's own feed")
        vm.closeHelper()
        spin(0.3)
        XCTAssertTrue(try feed() === chat, "the chat stayed mounted")
        XCTAssertEqual(chat.contentView.bounds.origin.y, place, accuracy: 1)
    }

    func testTheChatUnderAHelperIsOutOfReach() async throws {
        await openHelper()
        func chat() throws -> InspectableView<ViewType.VStack> {
            try ChatHelperCover(chatVM: self.vm) { Text("the chat") }.inspect().implicitAnyView().zStack().vStack(0)
        }
        XCTAssertEqual(try chat().opacity(), 0)
        XCTAssertFalse(try chat().allowsHitTesting())
        XCTAssertTrue(try chat().accessibilityHidden())
        XCTAssertTrue(try chat().isDisabled())
        vm.closeHelper()
        XCTAssertEqual(try chat().opacity(), 1)
        XCTAssertTrue(try chat().allowsHitTesting())
        XCTAssertFalse(try chat().isDisabled())
    }

    func testTheHeaderGoesBackAndSaysWhoAndHowLong() throws {
        var closed = 0
        let header = AgentFeedHeader(backTitle: "Q4 report", title: "Explore — last year's numbers", status: "1:12") { closed += 1 }
        XCTAssertNoThrow(try header.inspect().find(text: "Explore — last year's numbers"))
        XCTAssertNoThrow(try header.inspect().find(text: "1:12"))
        let buttons = try header.inspect().findAll(ViewType.Button.self)
        XCTAssertEqual(buttons.count, 1, "only the way back: a helper has no Stop")
        try buttons[0].tap()
        XCTAssertEqual(closed, 1)
    }

    /// A step that started a helper opens it; the step of a denied call, without one, is a plain line.
    func testAStepWithAHelperOpensIt() throws {
        let steps = [ChatFeed.Step(name: "Agent", outcome: .failed, summary: "Denied"),
                     ChatFeed.Step(name: "Agent", outcome: .succeeded, summary: "Explore")]
        let helper = ChatFeed.Helper(id: 3, toolID: "a", step: 1, status: "done", startedAt: start)
        let message = ChatFeed.Message(id: 2, role: "assistant", text: "", createdAt: start, steps: steps, helpers: [helper])
        let payload = try XCTUnwrap(message.resolvedParts.compactMap { try? $0.decodePayload(ChatStepsPayload.self) }.first)
        var opened: [Int64] = []
        var actions = ChatPartActions()
        actions.openHelper = { opened.append($0) }
        actions.showsStepsInFull = true
        let buttons = try StepsPartView(payload: payload, context: ChatPartContext(message: message, actions: actions))
            .inspect().findAll(ViewType.Button.self)
        XCTAssertEqual(buttons.count, 1)
        try buttons.first?.tap()
        XCTAssertEqual(opened, [3])
        // The phone, and every other surface without the action: plain lines.
        actions.openHelper = nil
        XCTAssertTrue(try StepsPartView(payload: payload, context: ChatPartContext(message: message, actions: actions))
            .inspect().findAll(ViewType.Button.self).isEmpty)
    }

    // MARK: - Hosting

    private func hostInWindow(_ view: some View) -> NSView {
        let host = NSHostingView(rootView: view)
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 700, height: 600), styleMask: [.borderless],
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        self.window = window
        spin(0.3)
        return host
    }

    private func spin(_ seconds: TimeInterval) { RunLoop.main.run(until: Date().addingTimeInterval(seconds)) }

    private static func views<V: NSView>(_ type: V.Type, in view: NSView) -> [V] {
        (view as? V).map { [$0] } ?? view.subviews.flatMap { views(type, in: $0) }
    }
}

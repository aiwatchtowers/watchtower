import ChatWire
import DesignKit
import GRDB
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The live line over the main chat's composer (spec 2026-12-19-chat-finish §6): when it stands there and what a click
/// opens. What it says is in `ChatLiveLineTests`.
@MainActor
final class MainChatLiveLineTests: XCTestCase {
    private let start = Date(timeIntervalSince1970: 1_790_000_000)
    private var path: String!
    private var vm: ChatViewModel!

    override func setUpWithError() throws {
        let pool: DatabasePool
        (pool, path) = try TestDatabase.createPool()
        vm = ChatViewModel(client: RecordingChatClient(), dbPool: pool, provider: .claude)
        vm.select(conversationID: 4)
    }

    override func tearDown() {
        vm.conversation.stop()
        TestDatabase.cleanup(path: path)
    }

    private func reply(_ id: Int64, status: String, helper: String? = nil) -> ChatFeed.Message {
        let helpers = helper.map {
            [ChatFeed.Helper(id: 3, toolID: "a", type: "Explore", description: "Last year's numbers", status: $0, startedAt: start,
                             endedAt: $0 == "running" ? nil : start + 20)]
        } ?? []
        return ChatFeed.Message(id: id, role: "assistant", text: "", status: status, createdAt: start,
                                steps: [.init(name: "Read", outcome: status == "partial" ? .running : .succeeded,
                                              summary: "Reading Budget 2026", startedAt: start)], helpers: helpers)
    }

    private func show(_ messages: [ChatFeed.Message], running: Bool) {
        let lease = running ? ChatFeed.Lease(owner: "hub", turnID: "t1") : nil
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: .init(id: 4, title: "Q4 report", lease: lease), messages: messages)))
        vm.feedChanged()
    }

    private var height: CGFloat { ViewRenderProbe.fittingHeight(ChatLiveLine(chatVM: vm, referenceDate: start + 72), width: 600) }

    func testTheLineStandsOnlyWithSomethingToSay() {
        XCTAssertEqual(height, 0, "an unread chat")
        show([reply(2, status: "complete")], running: false)
        XCTAssertEqual(height, 0, "an answer without helpers")
        show([reply(2, status: "partial")], running: true)
        XCTAssertEqual(height, ListLayout.lineMinHeight)
        show([reply(2, status: "complete", helper: "done")], running: false)
        XCTAssertEqual(height, ListLayout.lineMinHeight, "the helpers of the last answer")
    }

    /// The lease of the next answer arrives before its messages: the line is the new answer's from then on.
    func testTheNextAnswersLeaseClearsTheLastAnswersHelpers() {
        show([reply(2, status: "complete", helper: "done")], running: true)
        XCTAssertEqual(vm.liveMessages, [])
        XCTAssertTrue(ChatLiveWork.finishedHelpers(vm.liveMessages).isEmpty)
    }

    /// The steps are the running answer's: they open above the line and are closed for the next one.
    func testTheStepsOpenAboveTheLineAndCloseWithTheAnswer() {
        show([reply(2, status: "partial")], running: true)
        vm.livePanes.toggleSteps(vm.livePaneKey)
        XCTAssertGreaterThan(height, ListLayout.lineMinHeight)
        vm.livePanes.toggleSteps(vm.livePaneKey)
        XCTAssertEqual(height, ListLayout.lineMinHeight, "a second click closes them")
        vm.livePanes.toggleSteps(vm.livePaneKey)
        show([reply(2, status: "complete"), reply(5, status: "partial")], running: true)
        XCTAssertFalse(vm.showsLiveSteps)
    }

    /// The list says why a helper failed, in its own colour, and opens it.
    func testTheListNamesAFailedHelperAndOpensIt() throws {
        let failed = ChatFeed.Helper(id: 3, toolID: "a", type: "Explore", description: "Last year's numbers", status: "failed",
                                     startedAt: start, endedAt: start + 80, error: "the chat stopped before it finished")
        let list = WorkchatLivePresentation.agentsList(
            snapshot: ChatLiveWork.snapshot(messages: [], running: false, now: start), error: nil, feedLoaded: true, feedError: nil,
            done: [ChatLiveWork.reference(failed)], idle: true, now: start)
        var opened: [Int64] = []
        let popover = LiveAgentsList(list: list, finished: ChatLiveWork.finished([failed]), paneKey: "p", memory: WorkchatPaneMemory()) {
            if let id = ChatLiveWork.helperID($0) { opened.append(id) }
        }
        XCTAssertNoThrow(try popover.inspect().find(text: "1 finished"))
        XCTAssertNoThrow(try popover.inspect().find(text: "Failed: the chat stopped before it finished"))
        let row = try popover.inspect().find(ViewType.Button.self) {
            (try? $0.find(text: "Failed: the chat stopped before it finished")) != nil
        }
        try row.tap()
        XCTAssertEqual(opened, [3])
    }

    /// The main chat alone has the line: its tab and its ⌘/ panel. Target chats and embedded chats have none.
    func testOnlyTheMainChatMountsTheLine() throws {
        let sources = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("Sources")
        let found = try XCTUnwrap(FileManager.default.enumerator(at: sources, includingPropertiesForKeys: nil))
        let files = found
            .compactMap { $0 as? URL }
            .filter { $0.pathExtension == "swift" }
        let mounting = try files.filter { try String(contentsOf: $0, encoding: .utf8).contains("ChatLiveLine(") }
        XCTAssertEqual(Set(mounting.map(\.lastPathComponent)), ["ChatView.swift", "HelpChatPanel.swift"])
    }
}

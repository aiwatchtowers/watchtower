import ChatWire
import Foundation
@testable import WatchtowerCore
import XCTest

/// The big chat's live line (spec 2026-12-19-chat-finish §6): what it reads from the feed. The views over it are in
/// `MainChatLiveLineTests`.
final class ChatLiveLineTests: XCTestCase {
    private let start = Date(timeIntervalSince1970: 1_790_000_000)
    private var now: Date { start.addingTimeInterval(72) }

    private func question(_ id: Int64) -> ChatFeed.Message {
        .init(id: id, role: "user", text: "How much is left?", createdAt: start)
    }

    private func answer(
        _ id: Int64 = 2,
        steps: [ChatFeed.Step] = [],
        helpers: [ChatFeed.Helper] = [],
        more: Int = 0
    ) -> ChatFeed.Message {
        .init(id: id, role: "assistant", text: "", status: "pending", createdAt: start, steps: steps, helpers: helpers, helpersMore: more)
    }

    private func helper(
        _ id: Int64,
        _ status: String = "running",
        after: TimeInterval = 0,
        lasted: TimeInterval? = nil,
        action: String = "",
        steps: Int = 0,
        error: String = ""
    ) -> ChatFeed.Helper {
        let begin = start.addingTimeInterval(after)
        return .init(id: id, toolID: "tool-\(id)", type: "Explore", description: "Part \(id)", status: status, startedAt: begin,
                     endedAt: lasted.map { begin.addingTimeInterval($0) }, action: action, steps: steps, rev: "r1", error: error)
    }

    private func row(_ messages: [ChatFeed.Message], running: Bool) -> WorkchatLivePresentation.Row? {
        WorkchatLivePresentation.row(
            snapshot: ChatLiveWork.snapshot(messages: messages, running: running, now: now), error: nil, loaded: true, working: running,
            stateAt: nil, now: now, done: ChatLiveWork.finishedHelpers(messages).map(ChatLiveWork.reference)
        )
    }

    func testWhileTheAnswerRunsTheLineNamesTheCurrentAction() {
        let messages = [question(1), answer(steps: [
            .init(name: "search_knowledge", outcome: .succeeded, summary: "Searched the notes"),
            .init(name: "get_document", summary: "Reading Budget 2026")
        ])]

        let line = row(messages, running: true)
        XCTAssertEqual(line?.stepSummary, "Reading Budget 2026")
        XCTAssertEqual(line?.elapsed, "1:12")
        XCTAssertEqual(line?.chevron, "chevron.right")
        XCTAssertNil(line?.agentsBadge)
        XCTAssertEqual(line?.warning, false)
        let steps = ChatLiveWork.snapshot(messages: messages, running: true, now: now)?.steps
        XCTAssertEqual(steps?.map(\.summary), ["Searched the notes", "Reading Budget 2026"])
        XCTAssertEqual(steps?.map { $0.completedAt == nil }, [false, true])
    }

    func testBeforeTheFirstStepTheLineSaysItWorks() {
        for messages in [[question(1)], [question(1), answer()]] {
            let line = row(messages, running: true)
            XCTAssertEqual(line?.text, WorkchatLivePresentation.working)
            XCTAssertEqual(line?.warning, false)
        }
    }

    func testAfterTheAnswerTheLineStaysOnlyWhenItUsedHelpers() {
        XCTAssertNil(row([question(1), answer(steps: [.init(name: "search", outcome: .succeeded)])], running: false))

        let line = row([question(1), answer(helpers: [helper(7, "done", lasted: 20), helper(8, "failed", lasted: 30)])], running: false)
        XCTAssertEqual(line?.agentsBadge, "2")
        XCTAssertEqual(line?.activity, false)
        XCTAssertNil(line?.elapsed)
        XCTAssertEqual(line?.agentsEnabled, true)
    }

    func testTheNextAnswerClearsTheLine() {
        let first = [question(1), answer(helpers: [helper(7, "done", lasted: 20)])]
        XCTAssertEqual(ChatLiveWork.finishedHelpers(first).map(\.id), [7])
        XCTAssertEqual(ChatLiveWork.finishedHelpers(first + [question(3)]), [])
        XCTAssertNil(row(first + [question(3)], running: false))
        XCTAssertNil(row(first + [question(3), answer(4)], running: true)?.agentsBadge)
    }

    func testAStepStillOpenAfterTheAnswerEndedIsNoWork() {
        XCTAssertNil(ChatLiveWork.snapshot(messages: [question(1), answer(steps: [.init(name: "x")])], running: false, now: now))
    }

    func testWorkingHelpersComeInTheOrderTheyStartedWithActionAndTime() {
        let messages = [question(1), answer(helpers: [
            helper(9, after: 40, action: "Reading plan"), helper(7, "done", lasted: 20), helper(8, after: 24, action: "Searching")
        ], more: 3)]
        let snapshot = ChatLiveWork.snapshot(messages: messages, running: true, now: now)
        let rows = WorkchatLivePresentation.agentRows(snapshot, now: now)

        XCTAssertEqual(rows.map(\.id), ["8", "9"])
        XCTAssertEqual(rows.map(\.heading), ["Explore — Part 8", "Explore — Part 9"])
        XCTAssertEqual(rows.map(\.subtitle), ["Searching", "Reading plan"])
        XCTAssertEqual(rows.map(\.elapsed), ["0:48", "0:32"])
        XCTAssertTrue(rows.allSatisfy(\.agent.canOpen))
        XCTAssertEqual(snapshot?.agentsMore, 3)
        XCTAssertEqual(row(messages, running: true)?.agentsBadge, "5")
        XCTAssertEqual(ChatLiveWork.helperID(rows[0].agent.ref), 8)
    }

    func testFinishedHelpersAreCountedAndAFailedOneSaysWhy() {
        let finished = ChatLiveWork.finished([
            helper(7, "done", lasted: 20, steps: 4),
            helper(8, "failed", lasted: 80, error: "the chat stopped before it finished"),
            helper(9, "stopped", lasted: 5)
        ])
        XCTAssertEqual(finished.title, "3 finished")
        XCTAssertEqual(finished.rows.map(\.outcome), [.done, .failed, .stopped])
        XCTAssertEqual(finished.rows.map(\.subtitle), ["4 steps", "Failed: the chat stopped before it finished", "Stopped"])
        XCTAssertEqual(finished.rows.map(\.time), ["0:20", "1:20", "0:05"])
        XCTAssertEqual(finished.rows.map(\.title), ["Explore — Part 7", "Explore — Part 8", "Explore — Part 9"])
    }

    func testAnOpenHelpersTitleAndStatus() {
        XCTAssertEqual(ChatLiveWork.title(.init(id: 1, toolID: "t", type: "", description: "", status: "running", startedAt: start)), "Helper")
        XCTAssertEqual(ChatLiveWork.status(helper(7), now: now), "1:12")
        XCTAssertEqual(ChatLiveWork.status(helper(7, "done", lasted: 20), now: now), "Done · 0:20")
        XCTAssertEqual(ChatLiveWork.status(helper(7, "failed", lasted: 20), now: now), "Failed · 0:20")
        XCTAssertEqual(ChatLiveWork.status(helper(7, "stopped", lasted: 20), now: now), "Stopped · 0:20")
    }
}

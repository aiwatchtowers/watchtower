import ChatWire
import Foundation
@testable import WatchtowerCore
import XCTest

/// One helper's feed: what it reads, when, and how its events are drawn (spec 2026-12-19-chat-finish §6). The window's
/// part — which helper is open, Show, the steps — is in `MainChatHelperFeedTests`.
@MainActor
final class ChatHelperFeedTests: XCTestCase {
    private let start = Date(timeIntervalSince1970: 1_790_000_000)

    private func text(_ seq: Int64, _ text: String) -> ChatHelperPage.Event {
        .init(seq: seq, kind: "text", text: text, startedAt: start)
    }

    // swiftlint:disable:next discouraged_optional_boolean
    private func tool(_ seq: Int64, ok: Bool? = true, ended: Bool = true, waiting: Bool = false) -> ChatHelperPage.Event {
        .init(seq: seq, kind: "tool", name: "search", ok: ok, isWaiting: waiting, summary: "Step \(seq)", startedAt: start,
              endedAt: ended ? start : nil)
    }

    private func page(
        _ events: [ChatHelperPage.Event],
        status: String = "running",
        result: String = "",
        dropped: Int = 0,
        hasMore: Bool = false
    ) -> ChatHelperPage {
        .init(task: "Compare the regions", status: status, result: result, error: "", dropped: dropped, events: events,
              nextSeq: events.last?.seq ?? -1, hasMore: hasMore)
    }

    /// Answers the reads in order; a missing answer throws. `gate`d reads wait until `release`.
    @MainActor
    private final class Pages {
        var answers: [ChatHelperPage?] = []
        private(set) var asked: [Int64] = []
        private(set) var atOnce = 0
        private(set) var mostAtOnce = 0
        var isGated = false
        private var waiting: [CheckedContinuation<Void, Never>] = []
        var onAsk: (() -> Void)?

        func load(_ after: Int64) async throws -> ChatHelperPage {
            asked.append(after)
            atOnce += 1
            mostAtOnce = max(mostAtOnce, atOnce)
            defer { atOnce -= 1 }
            onAsk?()
            if isGated { await withCheckedContinuation { waiting.append($0) } }
            guard !answers.isEmpty, let next = answers.removeFirst() else { throw URLError(.notConnectedToInternet) }
            return next
        }

        func release() {
            isGated = false
            waiting.forEach { $0.resume() }
            waiting = []
        }
    }

    private func model(_ pages: Pages) -> ChatHelperFeedModel {
        ChatHelperFeedModel(conversationID: 4, helperID: 7) { try await pages.load($0) }
    }

    func testOpeningReadsThePage() async {
        let pages = Pages()
        pages.answers = [page([text(0, "Looking"), tool(1)])]
        let model = model(pages)
        XCTAssertNil(model.page)

        await model.refresh(rev: "a")

        XCTAssertEqual(pages.asked, [-1])
        XCTAssertEqual(model.page?.task, "Compare the regions")
        XCTAssertEqual(model.page?.events.map(\.seq), [0, 1])
    }

    func testANewRevReadsFromTheLowestOpenStepAndReplacesIt() async {
        let pages = Pages()
        pages.answers = [
            page([text(0, "Looking"), tool(1), tool(2, ok: nil, ended: false), tool(3)]),
            page([tool(2), tool(3), text(4, "Found it")])
        ]
        let model = model(pages)
        await model.refresh(rev: "a")
        await model.refresh(rev: "a")
        XCTAssertEqual(pages.asked, [-1], "the same rev is not read twice")

        await model.refresh(rev: "b")

        XCTAssertEqual(pages.asked, [-1, 1])
        XCTAssertEqual(model.page?.events.map(\.seq), [0, 1, 2, 3, 4])
        XCTAssertEqual(model.page?.events[2].ok, true)
    }

    func testWithEveryStepSettledANewRevReadsOnlyWhatIsNew() async {
        let pages = Pages()
        pages.answers = [page([tool(0), text(1, "One")]), page([text(2, "Two")])]
        let model = model(pages)
        await model.refresh(rev: "a")
        await model.refresh(rev: "b")
        XCTAssertEqual(pages.asked, [-1, 1])
        XCTAssertEqual(model.page?.events.map(\.text), ["", "One", "Two"])
    }

    /// The rule of the lowest open step holds for a new read only: applied between the pages of one read it would ask
    /// for the first page forever.
    func testPagesOfOneReadGoOnFromNextSeqPastAnOpenStep() async {
        let pages = Pages()
        pages.answers = [
            page([tool(0, ok: nil, ended: false), tool(1)], hasMore: true), page([tool(2), tool(3)], hasMore: true), page([text(4, "End")])
        ]
        let model = model(pages)
        await model.refresh(rev: "a")
        XCTAssertEqual(pages.asked, [-1, 1, 3])
        XCTAssertEqual(model.page?.events.map(\.seq), [0, 1, 2, 3, 4])
    }

    func testAPageThatDoesNotAdvanceEndsTheRead() async {
        let pages = Pages()
        pages.answers = [page([tool(0)], hasMore: true), .init(task: "", status: "running", nextSeq: 0, hasMore: true)]
        let model = model(pages)
        await model.refresh(rev: "a")
        XCTAssertEqual(pages.asked, [-1, 0])
    }

    func testRefreshesAtOnceMakeOneRequestAtATimeAndTheLastRevWins() async {
        let pages = Pages()
        pages.isGated = true
        pages.answers = [page([text(0, "One")]), page([text(1, "Two")], status: "done")]
        let asked = expectation(description: "the first read is out")
        pages.onAsk = { asked.fulfill(); pages.onAsk = nil }
        let model = model(pages)
        let first = Task { await model.refresh(rev: "a") }
        await fulfillment(of: [asked], timeout: 5)
        let second = Task { await model.refresh(rev: "b") }
        let third = Task { await model.refresh(rev: "c") }
        await Task.yield()
        await Task.yield()
        pages.release()
        await first.value
        await second.value
        await third.value
        await model.refresh(rev: "c")

        XCTAssertEqual(pages.mostAtOnce, 1)
        XCTAssertEqual(pages.asked, [-1, 0], "a, then c; b is passed over")
        XCTAssertEqual(model.page?.status, "done")
    }

    func testTheDroppedLine() async {
        let pages = Pages()
        pages.answers = [page([text(0, "One")]), page([], dropped: 12), page([], dropped: 1)]
        let model = model(pages)
        await model.refresh(rev: "a")
        XCTAssertNil(model.droppedLine)
        await model.refresh(rev: "b")
        XCTAssertEqual(model.droppedLine, "12 events not shown")
        await model.refresh(rev: "c")
        XCTAssertEqual(model.droppedLine, "1 event not shown")
    }

    /// The app lost the hub part-way through a read: the rows read so far stay, and Retry goes on after them.
    func testAReadErrorKeepsTheRowsAndRetryGoesOn() async {
        let pages = Pages()
        pages.answers = [page([tool(0), text(1, "One")], hasMore: true), nil, page([text(2, "Two")])]
        let model = model(pages)
        await model.refresh(rev: "a")
        XCTAssertTrue(model.loadFailed)
        XCTAssertEqual(model.page?.events.map(\.seq), [0, 1])

        await model.retry()

        XCTAssertFalse(model.loadFailed)
        XCTAssertEqual(pages.asked, [-1, 1, 1])
        XCTAssertEqual(model.page?.events.map(\.seq), [0, 1, 2])
    }

    func testAFirstReadThatFailsHasNoPageAndCanBeRetried() async {
        let pages = Pages()
        pages.answers = [nil, page([text(0, "One")])]
        let model = model(pages)
        await model.refresh(rev: "a")
        XCTAssertTrue(model.loadFailed)
        XCTAssertNil(model.page)
        await model.retry()
        XCTAssertEqual(model.page?.events.count, 1)
    }

    func testAClosedFeedTakesNoLateAnswer() async {
        let pages = Pages()
        pages.isGated = true
        pages.answers = [page([text(0, "One")], hasMore: true), page([text(1, "Two")])]
        let asked = expectation(description: "the read is out")
        pages.onAsk = { asked.fulfill(); pages.onAsk = nil }
        let model = model(pages)
        let read = Task { await model.refresh(rev: "a") }
        await fulfillment(of: [asked], timeout: 5)
        model.close()
        pages.release()
        await read.value
        XCTAssertNil(model.page)
        XCTAssertEqual(pages.asked, [-1])
    }

    func testAWaitingStepCountsOnlyWhileTheHelperWorks() async {
        let pages = Pages()
        let waiting = tool(0, ok: nil, ended: false, waiting: true)
        pages.answers = [page([waiting]), page([waiting], status: "stopped")]
        let model = model(pages)
        await model.refresh(rev: "a")
        XCTAssertTrue(model.isWaitingForApproval)
        await model.refresh(rev: "b")
        XCTAssertFalse(model.isWaitingForApproval)
    }

    // MARK: The transcript

    func testTheTranscriptIsTheTaskThenEachTextWithItsSteps() {
        let messages = ChatHelperTranscript.messages(
            page([text(0, "Looking"), tool(1), tool(2, ok: false), text(3, "Found it"), tool(4, ok: nil, ended: false)]), startedAt: start
        )
        XCTAssertEqual(messages.map(\.role), ["user", "assistant", "assistant"])
        XCTAssertEqual(messages.map(\.text), ["Compare the regions", "Looking", "Found it"])
        XCTAssertEqual(messages.map(\.steps.count), [0, 2, 1])
        XCTAssertEqual(messages[1].steps.map(\.outcome), [.succeeded, .failed])
        XCTAssertEqual(messages[2].steps.map(\.outcome), [.running])
        XCTAssertEqual(messages.map(\.status), ["complete", "complete", "pending"])
        XCTAssertEqual(Set(messages.map(\.id)).count, 3)
    }

    func testAMessageKeepsItsIDAsEventsArrive() {
        let before = ChatHelperTranscript.messages(page([tool(0), text(1, "One")]), startedAt: start)
        let after = ChatHelperTranscript.messages(page([tool(0), text(1, "One"), tool(2), text(3, "Two")]), startedAt: start)
        XCTAssertEqual(after.prefix(3).map(\.id), before.map(\.id))
    }

    func testTheResultIsAddedOnlyWhenTheLastTextDoesNotSayIt() {
        let said = page([text(0, "The answer is 4.\n")], status: "done", result: "The answer is 4.")
        XCTAssertEqual(ChatHelperTranscript.messages(said, startedAt: start).map(\.text).count, 2)
        let other = page([text(0, "Looking")], status: "done", result: "The answer is 4.")
        XCTAssertEqual(ChatHelperTranscript.messages(other, startedAt: start).last?.text, "The answer is 4.")
        XCTAssertTrue(ChatHelperTranscript.messages(said, startedAt: start).allSatisfy { $0.status == "complete" })
    }
}

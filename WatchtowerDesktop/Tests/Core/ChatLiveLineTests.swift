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

    // MARK: The browser in the line (spec §9)

    /// A step as the engine's feed says it: Bash, its `browser` mark, and no command.
    private func browserStep(summary: String = "", outcome: ChatFeed.Step.Outcome = .running) -> ChatFeed.Step {
        .init(name: "Bash", outcome: outcome, summary: summary, isBrowser: true)
    }

    private func browserLine(
        _ messages: [ChatFeed.Message],
        running: Bool = true,
        address: String = "https://flights.example.com/results?q=1#top",
        page: Bool = true,
        agent: Bool = true
    ) -> String? {
        let browser = ChatBrowserActivity.make(
            address: URL(string: address), showsPage: page, agentAtWheel: agent,
            action: ChatLiveWork.browserAction(messages: messages, running: running))
        return ChatLiveWork.snapshot(messages: messages, running: running, browser: browser, now: now)?.current?.summary
    }

    /// What the engine encodes while a browser call runs (Go `TestFeed_BrowserStepFixture` writes the file).
    private func engineFeed(_ change: (String) -> String = { $0 }) throws -> ChatFeed {
        var root = URL(fileURLWithPath: #filePath)
        for _ in 0..<4 { root.deleteLastPathComponent() }
        let url = root.appendingPathComponent("internal/chatengine/testdata/browser_step_feed.json")
        return try ChatWireCoder.makeDecoder().decode(ChatFeed.self, from: Data(change(String(contentsOf: url, encoding: .utf8)).utf8))
    }

    /// The running step has no summary, so the line shows its label, "Bash", and the site before it.
    func testTheEnginesOwnFeedPutsTheSiteOnTheLine() throws {
        let feed = try engineFeed()
        XCTAssertEqual(feed.messages.last?.steps.map(\.summary), [""])
        XCTAssertEqual(browserLine(feed.messages, running: feed.conversation.lease != nil), "flights.example.com · Bash")
    }

    /// An engine one version behind sends no `browser`: the line as before, without a site.
    func testAnOlderEnginesFeedHasNoSite() throws {
        let feed = try engineFeed { $0.replacingOccurrences(of: #""browser": true"#, with: #""later": true"#) }
        XCTAssertEqual(feed.messages.last?.steps.count, 1)
        XCTAssertNil(ChatLiveWork.browserAction(messages: feed.messages, running: true))
        XCTAssertEqual(browserLine(feed.messages), "Bash")
        XCTAssertEqual(row(feed.messages, running: true)?.stepSummary, "Bash")
    }

    func testTheLineSaysTheSiteAndTheActionWhileThisChatsBrowserWorks() {
        let messages = [question(1), answer(steps: [browserStep(summary: "Reading the results")])]
        XCTAssertEqual(browserLine(messages), "flights.example.com · Reading the results")
        let line = WorkchatLivePresentation.row(
            snapshot: ChatLiveWork.snapshot(
                messages: messages, running: true,
                browser: .init(site: "flights.example.com", action: "Reading the results"), now: now),
            error: nil, loaded: true, working: true, stateAt: nil, now: now, done: [])
        XCTAssertEqual(line?.stepSummary, "flights.example.com · Reading the results")
        XCTAssertNil(line?.agentsBadge)
    }

    func testTheActionTextIsTheOneTheLineShowsNow() {
        let bare = [question(1), answer(steps: [browserStep()])]
        XCTAssertEqual(browserLine(bare), "flights.example.com · Bash")
        XCTAssertEqual(ChatLiveWork.browserAction(messages: bare, running: true), "Bash")
    }

    func testOnlyTheHostIsShown() {
        let messages = [question(1), answer(steps: [browserStep(summary: "Reading")])]
        for address in ["https://user:secret@Flights.Example.com:8443/a/b?token=1#x", "http://flights.example.com/"] {
            XCTAssertEqual(browserLine(messages, address: address), "flights.example.com · Reading")
        }
        XCTAssertNil(ChatBrowserActivity.site(of: URL(string: "file:///etc/hosts")))
        XCTAssertNil(ChatBrowserActivity.site(of: URL(string: "about:blank")))
        XCTAssertNil(ChatBrowserActivity.site(of: nil))
    }

    func testNoSiteWithoutAnAgentAtTheWheelOnAShownPage() {
        let messages = [question(1), answer(steps: [browserStep(summary: "Reading")])]
        XCTAssertEqual(browserLine(messages, agent: false), "Reading")  // the owner at the wheel, or a sign-in open
        XCTAssertEqual(browserLine(messages, page: false), "Reading")  // a blocked page, an offer, or no page
        XCTAssertEqual(browserLine(messages, address: "about:blank"), "Reading")
        // The browser closed or its app part failed: the panel has no address and no status.
        let none = ChatBrowserActivity.make(address: nil, showsPage: false, agentAtWheel: false, action: "Reading")
        XCTAssertNil(none)
        XCTAssertEqual(ChatLiveWork.snapshot(messages: messages, running: true, browser: none, now: now)?.current?.summary, "Reading")
    }

    func testNoSiteWhenNoAnswerRunsOrTheStepEnded() {
        let ended = [question(1), answer(steps: [browserStep(outcome: .succeeded)])]
        XCTAssertNil(ChatLiveWork.browserAction(messages: ended, running: true))
        let running = [question(1), answer(steps: [browserStep()])]
        XCTAssertNil(ChatLiveWork.browserAction(messages: running, running: false))
        XCTAssertNil(browserLine(running, running: false))
    }

    /// The engine decides (Go `TestIsBrowserCall`): the Mac reads no command, from the arguments or from the summary.
    func testAStepTheEngineDoesNotMarkShowsNoSite() {
        let unmarked = ChatFeed.Step(name: "Bash", summary: "watchtower browser read", argsJSON: #"{"command":"watchtower browser read"}"#)
        let messages = [question(1), answer(steps: [unmarked])]
        XCTAssertNil(ChatLiveWork.browserAction(messages: messages, running: true))
        XCTAssertEqual(browserLine(messages), "watchtower browser read")
        // The newest open step counts, not an older browser step beside it.
        let newer = [question(1), answer(steps: [browserStep(), .init(name: "Read", summary: "Reading notes")])]
        XCTAssertEqual(browserLine(newer), "Reading notes")
        // A waiting step (the owner is asked) puts no site on the line.
        let waiting = ChatFeed.Step(name: "Bash", isWaiting: true, isBrowser: true)
        XCTAssertNil(ChatLiveWork.browserAction(messages: [question(1), answer(steps: [waiting])], running: true))
    }

    func testAHelpersBrowserStepIsNotTheAnswersOwn() {
        let busy = helper(7, action: "watchtower browser read")
        // The answer's own newest step is another tool; the helper's work shows as an agent, not on the line.
        let other = [question(1), answer(steps: [.init(name: "search_knowledge", summary: "Searching")], helpers: [busy])]
        XCTAssertNil(ChatLiveWork.browserAction(messages: other, running: true))
        XCTAssertEqual(browserLine(other), "Searching")
        // Only helpers work: nothing open on the answer itself.
        let helpersOnly = [question(1), answer(helpers: [busy])]
        XCTAssertNil(ChatLiveWork.browserAction(messages: helpersOnly, running: true))
        XCTAssertNil(ChatLiveWork.snapshot(messages: helpersOnly, running: true, browser: nil, now: now)?.current)
        // A forced activity (a stale reader) still cannot land on a step that is not a browser step.
        let forced = ChatBrowserActivity(site: "flights.example.com", action: "Searching")
        XCTAssertEqual(ChatLiveWork.snapshot(messages: other, running: true, browser: forced, now: now)?.current?.summary, "Searching")
        // The line already shows the answer's own browser step, with a helper working beside it: the site stays.
        let both = [question(1), answer(steps: [browserStep(summary: "Reading")], helpers: [busy])]
        XCTAssertEqual(browserLine(both), "flights.example.com · Reading")
    }

    func testTheSiteAddsNoSecondStopAndTheStepsListKeepsItsText() {
        let messages = [question(1), answer(steps: [browserStep(summary: "Reading")])]
        let browser = ChatBrowserActivity(site: "flights.example.com", action: "Reading")
        let snapshot = ChatLiveWork.snapshot(messages: messages, running: true, browser: browser, now: now)
        XCTAssertEqual(snapshot?.steps.map(\.summary), ["Reading"])
        XCTAssertEqual(snapshot?.agents.count, 0)
        XCTAssertEqual(snapshot?.latest?.summary, "Reading")
    }
}

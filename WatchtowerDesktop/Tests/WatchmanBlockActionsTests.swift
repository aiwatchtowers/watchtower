import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The buttons of a blocked task (spec 2026-12-25-watchman-fewer-handoffs, part 3, #1397): what each runs, what asks
/// first, and every row of "When a button fails". The CLI is a fake; its state lives in `WatchmanCenter`.
@MainActor
final class WatchmanBlockActionsTests: XCTestCase {
    /// Answers the block verbs in order (the last answer repeats), each after `gate` when one is set.
    private final class Runner: CLIRunnerProtocol, @unchecked Sendable {
        private let lock = NSLock()
        private var answers: [CLICapturedResult]
        private var calls: [[String]] = []
        let gate: AsyncGate?

        init(_ answers: [String] = [#"{"ok":true,"settled":false,"moved":false,"told":true,"error":""}"#], gate: AsyncGate? = nil) {
            self.answers = answers.map { CLICapturedResult(stdout: Data($0.utf8), exitCode: $0.contains(#""ok":false"#) ? 1 : 0) }
            self.gate = gate
        }

        var invocations: [[String]] { lock.withLock { calls } }

        /// Waits for the first call; false when none came in 5 s, so a press that never runs fails its test and
        /// does not hang the suite.
        func untilCalled() async -> Bool {
            for _ in 0..<1000 where invocations.isEmpty { try? await Task.sleep(for: .milliseconds(5)) }
            return !invocations.isEmpty
        }

        func run(args: [String]) async throws -> Data { try await capture(args: args, timeout: 0).stdout }

        func capture(args: [String], timeout _: TimeInterval) async throws -> CLICapturedResult {
            let answer = lock.withLock {
                calls.append(args)
                return answers.count > 1 ? answers.removeFirst() : answers[0]
            }
            await gate?.wait()
            return answer
        }
    }

    /// The desk calls its center only while that lives, as it does in the app.
    private var centers: [WatchmanCenter] = []

    private func desk(_ runner: Runner) -> WatchmanBlockDesk {
        let center = WatchmanCenter(runner: runner)
        centers.append(center)
        return center.blocks
    }

    private typealias Card = WatchmanBlockDesk.Card
    private let failed = #"{"ok":false,"settled":false,"moved":false,"told":false,"error":"the database is busy"}"#
    private let settled = #"{"ok":true,"settled":true,"moved":false,"told":false,"error":""}"#
    private let moved = #"{"ok":true,"settled":false,"moved":true,"told":false,"error":""}"#
    private let untold = #"{"ok":true,"settled":false,"moved":false,"told":false,"error":""}"#

    private func stop(_ line: String = "Delete trial-export? It is outside the project.",
                      buttons: [WatchmanBlock.Button] = [.allow, .deny]) -> Card {
        Card(block: WatchmanBlock(row: 1, lines: [line], buttons: buttons, itemID: 31, command: "rm -r /srv/trial-export"),
             target: 6)
    }

    private func step(_ buttons: [WatchmanBlock.Button] = [.done, .cant], row: Int = 4) -> Card {
        Card(block: WatchmanBlock(row: row, lines: ["Connect the test share on this Mac."], buttons: buttons), target: 6)
    }

    private let read: () async -> String? = { nil }

    // MARK: - What each button runs

    func testVerbs() async {
        let runner = Runner()
        let desk = desk(runner)
        for button in [WatchmanBlock.Button.done, .goOn, .keep, .ask] { await desk.press(button, on: step(), reread: read) }
        await desk.press(.retry, on: stop(), reread: read)
        desk.setNote("Use the test share", on: step())
        await desk.press(.send, on: step(), reread: read)
        for button in [WatchmanBlock.Button.cant, .unblock] {
            await desk.press(button, on: step(), reread: read)
            await desk.confirm(step(), reread: read)
        }
        await desk.press(.deny, on: stop(), reread: read)
        desk.setNote("-- use the test share ", on: stop())
        await desk.confirm(stop(), reread: read)
        XCTAssertEqual(runner.invocations, [
            ["watchman", "block", "done", "6", "--json"],
            ["watchman", "block", "go-on", "6", "--json"],
            ["watchman", "block", "keep", "6", "--json"],
            ["watchman", "block", "ask", "6", "--json"],
            ["watchman", "guard", "retry", "31", "--json"],
            ["watchman", "block", "send", "6", "--note", "Use the test share", "--json"],
            ["watchman", "block", "cant", "6", "--json"],
            ["watchman", "block", "unblock", "6", "--json"],
            ["watchman", "guard", "deny", "31", "--note", "-- use the test share", "--json"]
        ])
    }

    func testSendNeedsWords() async {
        let runner = Runner()
        let desk = desk(runner)
        desk.setNote("  ", on: step([.send], row: 6))
        await desk.press(.send, on: step([.send], row: 6), reread: read)
        XCTAssertEqual(runner.invocations, [])
    }

    func testAllowNeedsASecondPress() async {
        let runner = Runner()
        let desk = desk(runner)
        await desk.press(.allow, on: stop(), reread: read)
        XCTAssertEqual(runner.invocations, [], "the first press only asks")
        XCTAssertEqual(desk.draft(stop()).step, .allow)
        // The question under the open step changed: the second press would answer another one.
        let other = stop("Send this work to the main branch?")
        XCTAssertNil(desk.draft(other).step)
        await desk.confirm(other, reread: read)
        XCTAssertEqual(runner.invocations, [])
        await desk.confirm(stop(), reread: read)
        XCTAssertEqual(runner.invocations, [["watchman", "guard", "allow", "31", "--json"]])
        XCTAssertEqual(desk.notice(task: 6)?.headline, "Saved.")
        XCTAssertNil(desk.notice(task: 6)?.detail)
        desk.dismissNotice(task: 6)
        XCTAssertNil(desk.notice(task: 6), "leaving the detail puts it away")
    }

    func testCancelPutsTheQuestionBack() async {
        let desk = desk(Runner())
        let unnamed = Card(block: WatchmanBlock(row: 1, lines: ["The agent did not say which pull request."], buttons: [.deny],
                                                prefill: "Name the pull request.", itemID: 32), target: 6)
        await desk.press(.deny, on: unnamed, reread: read)
        XCTAssertEqual(desk.draft(unnamed).note, "Name the pull request.")
        desk.cancel(unnamed)
        XCTAssertNil(desk.draft(unnamed).step)
        XCTAssertEqual(desk.draft(unnamed).note, "")
    }

    // MARK: - When a button fails

    func testNoteIsKeptAfterAFailure() async {
        let runner = Runner([failed, #"{"ok":true,"told":true}"#])
        let desk = desk(runner)
        await desk.press(.deny, on: stop(), reread: read)
        desk.setNote("Use the test share", on: stop())
        var reads = 0
        await desk.confirm(stop()) { reads += 1; return nil }
        XCTAssertEqual(reads, 1, "a failure often means the state changed")
        XCTAssertEqual(desk.draft(stop()).failure, "Could not do it: the database is busy")
        XCTAssertEqual(desk.draft(stop()).note, "Use the test share")
        XCTAssertNil(desk.notice(task: 6, isHeld: true))
        await desk.confirm(stop(), reread: read) // Try again: the question is the same
        XCTAssertEqual(runner.invocations.last, ["watchman", "guard", "deny", "31", "--note", "Use the test share", "--json"])
        XCTAssertNil(desk.draft(stop()).failure)
        XCTAssertEqual(desk.draft(stop()).note, "")
    }

    // MARK: - The commands shared with Go

    /// `cmd/testdata/watchman_press.golden.json`: the Go side (`TestWatchmanPress_ContractWithTheMac`) runs the same commands.
    private struct Presses: Decodable {
        struct Press: Decodable {
            let name: String
            let argv: [String]
            let reply: Reply
        }
        struct Reply: Codable {
            let ok, settled, moved, told: Bool
            let error: String

            func json() throws -> String { try String(bytes: JSONEncoder().encode(self), encoding: .utf8) ?? "" }
        }
        let item, target: Int64
        let seen, note: String
        let presses: [Press]
        let replies: [String: Reply]

        static func read() throws -> Self {
            var url = URL(fileURLWithPath: #filePath)
            for _ in 0..<3 { url.deleteLastPathComponent() }
            url.appendPathComponent("cmd/testdata/watchman_press.golden.json")
            return try JSONDecoder().decode(Self.self, from: Data(contentsOf: url))
        }

        func card(_ button: WatchmanBlock.Button) -> Card {
            let row = [.allow, .deny, .retry].contains(button) ? 1 : 4
            return Card(block: WatchmanBlock(row: row, key: seen, lines: ["Go on?"], buttons: [button], itemID: item), target: target)
        }
    }

    func testEveryPressSendsTheSharedCommand() async throws {
        let shared = try Presses.read()
        // Done has no field on the Mac, so its form with a note is Go's alone.
        let presses = shared.presses.filter { $0.name != "done with a note" }
        var pressed: Set<WatchmanBlock.Button> = []
        for press in presses {
            let name = press.name.replacingOccurrences(of: " with a note", with: "")
            let button = try XCTUnwrap(WatchmanBlock.Button(rawValue: name), press.name)
            pressed.insert(button)
            let runner = Runner([try press.reply.json()])
            let desk = desk(runner)
            let card = shared.card(button)
            if press.argv.contains("--note") { desk.setNote(shared.note, on: card) }
            await desk.press(button, on: card, reread: read)
            if runner.invocations.isEmpty { await desk.confirm(card, reread: read) }
            XCTAssertEqual(runner.invocations, [press.argv], press.name)
            XCTAssertNil(desk.failure(card), press.name)
        }
        XCTAssertEqual(pressed, Set(WatchmanBlock.Button.allCases).subtracting([.answer, .decide, .startAgain]),
                       "every button that runs a command")

        for (name, headline) in [("settled", "Already settled."), ("moved", nil)] {
            let desk = desk(Runner([try XCTUnwrap(shared.replies[name]).json()]))
            await desk.press(.done, on: shared.card(.done), reread: read)
            XCTAssertNil(desk.failure(shared.card(.done)), name)
            XCTAssertEqual(desk.notice(task: shared.target)?.headline, headline, name)
        }
    }

    // MARK: - Start the agent again, where that also ends the block

    private func goOn(_ key: String = "k5") -> Card {
        Card(block: WatchmanBlock(row: 5, key: key, lines: ["#6 is finished. Go on?"], buttons: [.startAgain, .keep],
                                  startVerb: "go-on"), target: 6)
    }

    /// The block ends first; then the agent starts, also when somebody else ended it.
    func testStartAgainEndsTheBlockFirst() async {
        for answer in [#"{"ok":true,"settled":false,"moved":false,"told":false,"error":""}"#, settled] {
            let runner = Runner([answer])
            let desk = desk(runner)
            var order: [String] = []
            await desk.press(.startAgain, on: goOn(), reread: { order.append("read"); return nil }, start: {
                order.append("start after \(runner.invocations.count)")
                return nil
            })
            XCTAssertEqual(runner.invocations, [["watchman", "block", "go-on", "6", "--seen", "k5", "--json"]])
            XCTAssertEqual(order, ["start after 1", "read"])
            XCTAssertNil(desk.notice(task: 6), "the session on screen says it")
        }
    }

    /// Another question, or a failure: nobody starts, and Try again does both.
    func testAStartWhoseBlockStaysStartsNobody() async {
        var started = 0
        let movedDesk = desk(Runner([#"{"ok":false,"settled":false,"moved":true,"told":false,"error":""}"#]))
        await movedDesk.press(.startAgain, on: goOn(), reread: read) {
            started += 1
            return nil
        }
        XCTAssertEqual(started, 0)
        XCTAssertNil(movedDesk.failure(goOn()))

        let runner = Runner([failed, #"{"ok":true,"settled":false,"moved":false,"told":true,"error":""}"#])
        let desk = desk(runner)
        await desk.press(.startAgain, on: goOn(), reread: read) {
            started += 1
            return nil
        }
        XCTAssertEqual(started, 0)
        XCTAssertEqual(desk.failure(goOn()), "Could not do it: the database is busy")
        await desk.confirm(goOn(), reread: read) {
            started += 1
            return nil
        }
        XCTAssertEqual(started, 1)
        XCTAssertEqual(runner.invocations.count, 2)
    }

    /// The block is over and nobody works on the task: the notice has the button until somebody does.
    func testAFailedStartKeepsItsButtonInThePanel() async throws {
        let desk = desk(Runner([#"{"ok":true,"settled":false,"moved":false,"told":false,"error":""}"#]))
        await desk.press(.startAgain, on: goOn(), reread: read) { "claude is not installed" }
        let line = "Could not do it: claude is not installed"
        XCTAssertEqual(desk.notice(task: 6)?.headline, line)
        desk.dismissNotice(task: 6)
        XCTAssertEqual(desk.notice(task: 6)?.headline, line, "leaving the detail would leave the task with no way on")

        let model = try await panel(#"{"target_id":6,"title":"Trial run","stage":"code","blocked":false}"#)
        var answers: [String?] = ["still not installed", nil]
        var started: [String] = []
        var actions = WatchmanSessionActions(blocks: desk)
        actions.startAgain = { task, title in
            started.append("\(task) \(title)")
            return answers.removeFirst()
        }
        let view = WatchmanTaskDetail(model: model, targetID: 6, actions: actions)
        try view.inspect().find(button: "Start the agent again").tap()
        for _ in 0..<1000 where desk.notice(task: 6)?.headline == line { try await Task.sleep(for: .milliseconds(5)) }
        XCTAssertEqual(desk.notice(task: 6)?.headline, "Could not do it: still not installed")
        try view.inspect().find(button: "Start the agent again").tap()
        for _ in 0..<1000 where desk.notice(task: 6) != nil { try await Task.sleep(for: .milliseconds(5)) }
        XCTAssertNil(desk.notice(task: 6))
        XCTAssertEqual(started, ["6 Trial run", "6 Trial run"])
    }

    /// Work on It elsewhere started the agent, or the task is held by something new: the old failure goes.
    func testAFailedStartIsForgottenOnceSomebodyWorks() async {
        let desk = desk(Runner())
        await desk.press(.startAgain, on: goOn(), reread: read) { "claude is not installed" }
        XCTAssertNil(desk.failure(step()))
        XCTAssertNil(desk.earlierFailure(step()))
        desk.started(task: 7)
        XCTAssertNotNil(desk.notice(task: 6))
        desk.started(task: 6)
        XCTAssertNil(desk.notice(task: 6))
    }

    /// The card gives the desk its link, on the press and on Try again.
    func testTheCardStartsTheAgentAfterTheVerb() async throws {
        let desk = desk(Runner([failed, #"{"ok":true,"settled":false,"moved":false,"told":true,"error":""}"#]))
        var started = 0
        var links = WatchmanBlockLinks()
        links.startAgain = {
            started += 1
            return nil
        }
        let card = WatchmanBlockCard(card: goOn(), desk: desk, links: links)
        try card.inspect().find(button: "Start the agent again").tap()
        for _ in 0..<1000 where desk.failure(goOn()) == nil || desk.isRunning(goOn()) { try await Task.sleep(for: .milliseconds(5)) }
        XCTAssertEqual(started, 0)
        try card.inspect().find(button: "Try again").tap()
        for _ in 0..<1000 where started == 0 { try await Task.sleep(for: .milliseconds(5)) }
        XCTAssertEqual(started, 1)
    }

    /// Go says when the agent reads the line; the headline has its "Saved." already.
    func testTheReplySaysWhenTheAgentReadsIt() async {
        for (later, detail) in [
            ("Saved. The agent reads it when Watchtower's background service runs.",
             "The agent reads it when Watchtower's background service runs."),
            ("", WatchmanSessionCopy.readLater)
        ] {
            let reply = #"{"ok":true,"settled":false,"moved":false,"told":false,"later":"\#(later)","error":""}"#
            let desk = desk(Runner([reply]))
            await desk.press(.done, on: step(), reread: read)
            XCTAssertEqual(desk.notice(task: 6), .init(headline: "Saved.", detail: detail))
        }
    }

    /// "You answered" comes under the same key: the card shows it, without the step's buttons or what was begun on them.
    func testTheSameKeyWithOtherWordsIsDrawnAnew() async throws {
        func card(_ line: String, _ buttons: [WatchmanBlock.Button]) -> Card {
            Card(block: WatchmanBlock(row: 4, key: "k4", needsOwner: !buttons.isEmpty, lines: [line], buttons: buttons), target: 6)
        }
        let desk = desk(Runner())
        let before = card("Sign in.", [.done, .cant])
        await desk.press(.cant, on: before, reread: read)
        let after = card("You answered. The agent goes on.", [])
        XCTAssertNotEqual(before, after)
        let view = try WatchmanBlockCard(card: after, desk: desk, links: .init()).inspect()
        XCTAssertNoThrow(try view.find(text: "You answered. The agent goes on."))
        for title in ["Done", "Can't do it…", "Cancel"] { XCTAssertThrowsError(try view.find(button: title), title) }
    }

    /// An answer to a stopped command names the question on screen, as the block verbs do.
    func testAllowAndDenyNameTheQuestion() async {
        let reply = #"{"ok":false,"settled":false,"moved":true,"told":false,"error":""}"#
        let card = Card(block: WatchmanBlock(row: 1, key: "k1", lines: ["Merge pull request #48?"], buttons: [.allow, .deny],
                                             itemID: 31), target: 6)
        for button in [WatchmanBlock.Button.allow, .deny] {
            let runner = Runner([reply])
            let desk = desk(runner)
            await desk.press(button, on: card, reread: read)
            await desk.confirm(card, reread: read)
            XCTAssertEqual(runner.invocations, [["watchman", "guard", button.rawValue, "31", "--seen", "k1", "--json"]])
            XCTAssertNil(desk.failure(card), "a changed question is no failure")
            XCTAssertNil(desk.draft(card).step, "and no yes is left on it")
        }
    }

    /// The session ended under the press: the same question stands there with its other buttons, the note and the reason
    /// kept. A step in the stop's place is another question: the reason stays under the old one's name, the note goes.
    func testAFailureShowsThePresentQuestion() async throws {
        let line = "Could not do it: the database is busy"
        let runner = Runner([failed])
        let desk = desk(runner)
        await desk.press(.deny, on: stop(), reread: read)
        desk.setNote("Use the test share", on: stop())
        await desk.confirm(stop(), reread: read)
        for (next, note) in [(stop(buttons: [.startAgain, .deny]), "Use the test share"), (step(), "")] {
            XCTAssertNil(desk.draft(next).step)
            XCTAssertEqual(desk.draft(next).note, note)
            XCTAssertNil(desk.notice(task: 6, isHeld: true), "the card says it")
            await desk.confirm(next, reread: read)
            XCTAssertEqual(runner.invocations.count, 1, "Try again repeats nothing on another question")
            let view = try WatchmanBlockCard(card: next, desk: desk, links: .init()).inspect()
            XCTAssertNoThrow(try view.find(text: line))
            let question = stop().block.lines[0]
            XCTAssertEqual(view.findAll(ViewType.Text.self).count { (try? $0.string()) == question }, 1, "named once")
            XCTAssertThrowsError(try view.find(button: "Try again"))
            XCTAssertNoThrow(try view.find(button: WatchmanSessionCopy.button(next.block.buttons[0])))
        }
        await desk.press(.cant, on: step(), reread: read)
        XCTAssertNil(desk.failure(step()), "the next press takes it away")
    }

    /// Answer, Decide and Start the agent again are presses too: an old reason does not outlive them.
    func testAButtonThatLeadsElsewhereTakesTheFailureAway() async throws {
        for (button, title) in [(WatchmanBlock.Button.answer, "Answer"), (.decide, "Decide"), (.startAgain, "Start the agent again")] {
            let desk = desk(Runner([failed]))
            await desk.press(.allow, on: stop(), reread: read)
            await desk.confirm(stop(), reread: read)
            let next = step([button])
            XCTAssertNotNil(desk.failure(next))
            try WatchmanBlockCard(card: next, desk: desk, links: .init()).inspect().find(button: title).tap()
            XCTAssertNil(desk.failure(next), title)
            XCTAssertNil(desk.notice(task: 6), title)
        }
    }

    /// An unsent note belongs to its question: a later stop of the task starts with its own.
    func testAnUnsentNoteGoesWithItsQuestion() async {
        let desk = desk(Runner([failed]))
        await desk.press(.cant, on: step(), reread: read)
        desk.setNote("No password", on: step())
        await desk.confirm(step(), reread: read)
        XCTAssertEqual(desk.draft(step()).note, "No password")
        let unnamed = Card(block: WatchmanBlock(row: 1, lines: ["The agent did not say which pull request."], buttons: [.deny],
                                                prefill: "Name the pull request.", itemID: 32), target: 6)
        let other = Card(block: WatchmanBlock(row: 4, lines: ["Sign in."], buttons: [.done, .cant]), target: 6)
        for next in [unnamed, other] { XCTAssertEqual(desk.draft(next).note, "") }
        await desk.press(.deny, on: unnamed, reread: read)
        XCTAssertEqual(desk.draft(unnamed).note, "Name the pull request.")
    }

    /// Nothing holds the task any more: the reason stands in its detail until he leaves.
    func testAFailureStaysWhenTheBlockIsGone() async {
        let desk = desk(Runner([failed]))
        await desk.press(.done, on: step(), reread: read)
        XCTAssertEqual(desk.notice(task: 6), .init(headline: "Could not do it: the database is busy",
                                                   about: "Connect the test share on this Mac.", isFailure: true))
        desk.dismissNotice(task: 6)
        XCTAssertNil(desk.notice(task: 6))
        XCTAssertNil(desk.failure(Card(block: WatchmanBlock(row: 4, lines: ["Sign in."], buttons: [.done]), target: 6)))
    }

    /// In the journal the changed row says it; once the row is gone a notice does, with the question's name.
    func testAJournalFailureStays() async {
        let desk = desk(Runner([failed]))
        func row(_ item: Int64, _ line: String) -> Card {
            Card(block: WatchmanBlock(row: 1, lines: [line], buttons: [.allow, .deny], itemID: item), target: 6, inJournal: true)
        }
        await desk.press(.allow, on: row(31, "Delete trial-export?"), reread: read)
        await desk.confirm(row(31, "Delete trial-export?"), reread: read)
        let changed = row(31, "Publish a release?")
        XCTAssertEqual(desk.failure(changed), "Could not do it: the database is busy")
        XCTAssertNil(desk.failure(row(32, "Send this work?")), "another row did not fail")
        XCTAssertNil(desk.journalNotice(rows: [changed]))
        XCTAssertEqual(desk.journalNotice(rows: [row(32, "Send this work?")]),
                       .init(headline: "Could not do it: the database is busy", about: "Delete trial-export?", isFailure: true))
        desk.dismissJournalNotice()
        XCTAssertNil(desk.journalNotice())
        XCTAssertNil(desk.failure(changed))
    }

    /// A press failed and so did the read after it: Try again reads first, it never repeats a yes unseen.
    func testAFailedReadAfterAFailure() async {
        let runner = Runner([failed])
        let desk = desk(runner)
        await desk.press(.allow, on: stop(), reread: read)
        await desk.confirm(stop()) { "Couldn't read the progress" }
        XCTAssertEqual(desk.draft(stop()).failure, "Could not do it: the database is busy", "the press's own line")
        await desk.confirm(stop(), reread: read)
        XCTAssertEqual(runner.invocations.count, 1, "only read")
        await desk.confirm(stop(), reread: read)
        XCTAssertEqual(runner.invocations.count, 2)
    }

    /// A pull request that cannot be read twice: one red sentence, and Don't allow… stays.
    func testARepeatedReadFailureKeepsTheButtons() async throws {
        let line = "Could not read pull request #48: GitHub does not answer"
        let desk = desk(Runner([#"{"ok":false,"error":"\#(line)"}"#]))
        let card = Card(block: WatchmanBlock(row: 1, lines: ["Merge pull request #48?"], note: line,
                                             buttons: [.retry, .deny], itemID: 31), target: 6)
        await desk.press(.retry, on: card, reread: read)
        let view = try WatchmanBlockCard(card: card, desk: desk, links: .init()).inspect()
        XCTAssertNoThrow(try view.find(button: "Don't allow…"))
        XCTAssertEqual(view.findAll(ViewType.Text.self).count { (try? $0.string()) == line }, 1)
    }

    /// `watchman block` carries the key of the question on screen; when another one holds the task nothing is done.
    func testAStaleStepIsNotDone() async {
        let runner = Runner([#"{"ok":false,"settled":false,"moved":true,"told":false,"error":""}"#])
        let desk = desk(runner)
        func step(_ key: String) -> Card {
            Card(block: WatchmanBlock(row: 4, key: key, lines: ["Connect the share."], buttons: [.done, .cant]), target: 6)
        }
        await desk.press(.cant, on: step("step:1"), reread: read)
        desk.setNote("No password", on: step("step:1"))
        var reads = 0
        await desk.confirm(step("step:1")) { reads += 1; return nil }
        XCTAssertEqual(runner.invocations, [
            ["watchman", "block", "cant", "6", "--note", "No password", "--seen", "step:1", "--json"]
        ])
        XCTAssertEqual(reads, 1)
        XCTAssertNil(desk.notice(task: 6))
        XCTAssertNil(desk.draft(step("step:2")).step)
        XCTAssertNil(desk.draft(step("step:2")).failure)
        XCTAssertEqual(desk.draft(step("step:2")).note, "", "it was for the other question")
    }

    func testSettledShowsTheNewState() async {
        let desk = desk(Runner([settled]))
        await desk.press(.allow, on: stop(), reread: read)
        var reads = 0
        await desk.confirm(stop()) { reads += 1; return nil }
        XCTAssertEqual(reads, 1)
        XCTAssertEqual(desk.notice(task: 6)?.headline, "Already settled.")
        XCTAssertNil(desk.draft(stop()).step)
    }

    func testMovedShowsTheNewQuestion() async {
        let runner = Runner([moved])
        let desk = desk(runner)
        await desk.press(.allow, on: stop(), reread: read)
        var reads = 0
        await desk.confirm(stop()) { reads += 1; return "Couldn't read the progress" }
        XCTAssertEqual(reads, 1, "the progress is read again")
        XCTAssertNil(desk.notice(task: 6), "nothing was saved")
        // The new question is not on screen: nothing may be allowed, only the read tried again.
        XCTAssertTrue(desk.draft(stop()).unread)
        XCTAssertEqual(desk.draft(stop()).failure, "Couldn't read the progress")
        await desk.press(.allow, on: stop(), reread: read)
        XCTAssertNil(desk.draft(stop()).step)
        await desk.confirm(stop(), reread: read)
        XCTAssertEqual(runner.invocations.count, 1)
        XCTAssertFalse(desk.draft(stop()).unread)
        XCTAssertNil(desk.draft(stop()).step, "the second press starts over")
    }

    func testSavedWhenTheAgentCannotBeTold() async {
        let desk = desk(Runner([untold]))
        await desk.press(.done, on: step(), reread: read)
        XCTAssertEqual(desk.notice(task: 6)?.headline, "Saved.")
        XCTAssertEqual(desk.notice(task: 6)?.detail, "The agent reads it when its session runs.")
        // Keep waiting types nothing, so there is nobody to tell.
        await desk.press(.keep, on: step(), reread: read)
        XCTAssertNil(desk.notice(task: 6))
    }

    func testEndedSessionOffersStartAgain() async throws {
        var started = 0
        let desk = desk(Runner())
        var links = WatchmanBlockLinks()
        links.startAgain = {
            started += 1
            return nil
        }
        for ended in [stop(buttons: [.startAgain, .deny]), step([.startAgain, .cant])] {
            let view = WatchmanBlockCard(card: ended, desk: desk, links: links)
            XCTAssertThrowsError(try view.inspect().find(button: "Allow"))
            XCTAssertThrowsError(try view.inspect().find(button: "Done"))
            let before = started
            try view.inspect().find(button: "Start the agent again").tap()
            for _ in 0..<1000 where started == before || desk.isRunning(ended) { try await Task.sleep(for: .milliseconds(5)) }
        }
        XCTAssertEqual(started, 2)
    }

    func testOneActionAtATime() async {
        let gate = AsyncGate()
        let runner = Runner(gate: gate)
        let center = WatchmanCenter(runner: runner)
        let desk = center.blocks
        let first = Task { await desk.press(.done, on: step(), reread: read) }
        guard await runner.untilCalled() else {
            gate.release()
            return XCTFail("Done ran nothing")
        }
        XCTAssertTrue(desk.isRunning(step()))
        await desk.press(.done, on: step(), reread: read)
        await desk.press(.cant, on: step(), reread: read)
        desk.setNote("late", on: step())
        XCTAssertEqual(desk.draft(step()).step, .done)
        XCTAssertEqual(desk.draft(step()).note, "")
        // The detail was left and opened again: the center still has the running press.
        XCTAssertTrue(center.blocks.isRunning(step()))
        gate.release()
        await first.value
        XCTAssertEqual(runner.invocations.count, 1)
        XCTAssertFalse(desk.isRunning(step()))
    }

    // MARK: - The card

    func testCardAsksBeforeItAllows() async throws {
        let desk = desk(Runner([failed]))
        let view = WatchmanBlockCard(card: stop(), desk: desk, links: .init())
        XCTAssertNoThrow(try view.inspect().find(text: "Delete trial-export? It is outside the project."))
        XCTAssertThrowsError(try view.inspect().find(text: "rm -r /srv/trial-export"), "the command is in Details")
        await desk.press(.allow, on: stop(), reread: read)
        XCTAssertNoThrow(try view.inspect().find(text: "The agent may do this once."))
        XCTAssertNoThrow(try view.inspect().find(button: "Allow once"))
        XCTAssertThrowsError(try view.inspect().find(button: "Don't allow…"))
        await desk.confirm(stop(), reread: read)
        XCTAssertNoThrow(try view.inspect().find(text: "Could not do it: the database is busy"))
        XCTAssertNoThrow(try view.inspect().find(button: "Try again"))
        let open = WatchmanBlockCard(card: step(), desk: desk, links: .init(), showsDetails: true)
        XCTAssertNoThrow(try open.inspect().find(button: "Unblock anyway…"))
    }

    /// What the owner judges by hides nothing: a character that turns the text around is shown by its number.
    func testHiddenCharactersAreShown() throws {
        let desk = desk(Runner())
        let block = WatchmanBlock(row: 1, lines: ["Delete a\u{202E}b?"], buttons: [.allow], itemID: 31,
                                  command: "rm a\u{200B}b", showCommand: true, agentWords: "It is\u{202E} old")
        let view = try WatchmanBlockCard(card: Card(block: block, target: 6), desk: desk, links: .init(), showsDetails: true)
            .inspect()
        XCTAssertNoThrow(try view.find(text: #"Delete a\u{202E}b?"#))
        XCTAssertNoThrow(try view.find(text: #"rm a\u{200B}b"#))
        XCTAssertNoThrow(try view.find(text: #"The agent wrote: “It is\u{202E} old”"#))
    }

    /// How a press ended is said aloud: its button is gone by then.
    func testAPressIsAnnounced() async {
        let desk = desk(Runner([failed, settled]))
        var said: [String] = []
        desk.announce = { said.append($0) }
        await desk.press(.done, on: step(), reread: read)
        await desk.confirm(step(), reread: read)
        XCTAssertEqual(said, ["Could not do it: the database is busy", "Already settled."])
    }

    /// Watchman's panel over one task.
    private func panel(_ item: String) async throws -> WatchmanSessionViewModel {
        let progress = try JSONDecoder().decode(WatchmanProgress.self, from: Data("""
            {"target_id":4,"met":0,"total":0,"merged":0,"tasks":1,"running":0,"rounds_today":0,"decisions":0,
            "corrections":0,"timeline":[],"items":[\(item)]}
            """.utf8))
        let snapshot = WatchmanSessionSnapshot(
            panel: WatchmanGoalPanel(session: 42, workbenchID: 1, targetID: 4, goal: "Ship", criteria: []),
            decisions: WatchmanDecisions())
        let model = WatchmanSessionViewModel(sessionID: 42, deps: .init(
            read: { _ in snapshot },
            progress: { _, _, _ in .success(progress) }, ok: { _ in nil }, correct: { _ in }))
        await model.load()
        await model.readProgress()
        return model
    }

    /// A blocked task whose block did not read is no dead end.
    func testAnUnreadBlockCanBeUnblocked() async throws {
        let model = try await panel(
            #"{"target_id":6,"title":"Trial run","stage":"code","blocked":true,"block":{"row":"?"}}"#)
        let view = try WatchmanTaskDetail(model: model, targetID: 6, actions: WatchmanSessionActions(blocks: desk(Runner()))).inspect()
        XCTAssertNoThrow(try view.find(text: "Could not read what this task waits for."), "it does not blame the agent")
        XCTAssertNoThrow(try view.find(button: "Unblock anyway…"))
    }

    // MARK: - The journal's row

    func testJournalShowsHiddenCharacters() async throws {
        var old = guardItem(31, key: false)
        old.question = "delete_outside — Bash: rm a\u{202E}b"
        let view = WatchmanJournalContent(model: await journal([old], runner: Runner()), scrolls: false)
        XCTAssertNoThrow(try view.inspect().find(text: #"Bash: rm a\u{202E}b"#))
        XCTAssertNoThrow(try view.inspect().find(text: "Parked: a delete outside the project"))
    }

    /// One prominent action a screen: the first row that can be answered here has it, the others do not.
    func testOnlyTheFirstJournalRowHasAMainButton() async throws {
        let model = await journal([guardItem(30, key: false), guardItem(31, key: true), guardItem(32, key: true)], runner: Runner())
        // The tree holds both layouts, side by side and one column; one is on screen.
        let cards = try WatchmanJournalContent(model: model, scrolls: false).inspect().findAll(WatchmanBlockCard.self).prefix(2)
        XCTAssertEqual(try cards.map { try $0.actualView().card.block.itemID }, [31, 32])
        XCTAssertEqual(try cards.map { try $0.actualView().isMain }, [true, false])
    }

    /// The session's title says nothing about the question.
    func testARenamedSessionKeepsGosQuestion() async throws {
        var item = guardItem(31, key: true)
        let model = await journal([item], runner: Runner())
        model.readStopQuestions = { _ in [31: WatchmanBlock(row: 1, lines: ["Delete trial-export?"], itemID: 31)] }
        await model.loadStopQuestions()
        item.sessionTitle = "Renamed"
        model.apply(.success(.init(nights: [WatchmanNight(date: Date(timeIntervalSince1970: 1_796_817_600), waiting: [item])],
                                   deciding: [])))
        XCTAssertEqual(model.page?.waiting.first?.stop?.block.lines, ["Delete trial-export?"])
    }

    /// A reread overtaken by the journal's own next read waits for that one: it began after the press too.
    func testAnOvertakenRereadIsNoFailure() async {
        let gates = [AsyncGate(), AsyncGate()]
        let night = WatchmanNight(date: Date(timeIntervalSince1970: 1_796_817_600), waiting: [guardItem(31, key: true)])
        let reads = Counter()
        let model = WatchmanJournalViewModel {
            let index = await reads.next()
            if index < gates.count { await gates[index].wait() }
            return .init(nights: [night], deciding: [])
        }
        let reread = Task { await model.reread() }
        for _ in 0..<1000 where await reads.count < 1 { try? await Task.sleep(for: .milliseconds(5)) }
        let tick = Task { await model.load() }
        for _ in 0..<1000 where await reads.count < 2 { try? await Task.sleep(for: .milliseconds(5)) }
        gates[0].release()
        // The first read has ended, overtaken, and the second is still out.
        for _ in 0..<10_000 where model.loads > 1 { await Task.yield() }
        XCTAssertEqual(model.loads, 1)
        gates[1].release()
        await tick.value
        let line = await reread.value
        XCTAssertNil(line)
    }

    private actor Counter {
        private(set) var count = 0
        func next() -> Int { count += 1; return count - 1 }
    }

    /// Decide opens the journal at the item's session and night.
    func testDecideOpensTheItemsNight() async {
        let appState = AppState.isolated()
        let item = guardItem(31, key: true)
        let other = Date(timeIntervalSince1970: 1_796_817_600 + 86_400)
        let journal = WatchmanJournalViewModel {
            .init(nights: [WatchmanNight(date: other), WatchmanNight(date: WatchmanNight.start(of: item.createdAt, calendar: .current),
                                                                     waiting: [item])], deciding: [])
        }
        let center = WatchmanCenter(runner: Runner())
        center.readItem = { $0 == 31 ? item : nil }
        appState.watchmanCenter = center
        appState.watchmanJournal = journal
        await appState.openWatchmanJournal(item: 31)
        XCTAssertEqual(appState.selectedDestination, .inbox)
        XCTAssertEqual(journal.session?.id, 5)
        XCTAssertEqual(journal.selectedNight, WatchmanNight.start(of: item.createdAt, calendar: .current))
        await appState.openWatchmanJournal(item: 99)
        XCTAssertNil(journal.session, "a gone item opens the whole journal")
        XCTAssertNil(journal.journalActionError)

        center.readItem = { _ in throw WatchmanCenter.EditProblem(line: "the database is busy") }
        await appState.openWatchmanJournal(item: 31)
        XCTAssertEqual(journal.journalActionError, "Could not open the question: the database is busy")
        center.readItem = { $0 == 31 ? item : nil }
        await appState.openWatchmanJournal(item: 31)
        XCTAssertNil(journal.journalActionError, "it opened this time")
    }

    /// The journal's Start the agent again is the board's Work on It for the stop's task.
    func testJournalStartsTheAgentAgain() async throws {
        var ended = guardItem(31, key: true)
        ended.sessionEnded = true
        var started: [Int64] = []
        var actions = WatchmanJournalViewModel.Actions.none
        actions.startAgain = {
            started.append($0.targetID)
            return nil
        }
        let night = WatchmanNight(date: Date(timeIntervalSince1970: 1_796_817_600), waiting: [ended])
        let model = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions)
        model.blocks = desk(Runner())
        await model.load()
        try WatchmanJournalContent(model: model, scrolls: false).inspect().find(button: "Start the agent again").tap()
        for _ in 0..<1000 where started.isEmpty { try await Task.sleep(for: .milliseconds(5)) }
        XCTAssertEqual(started, [6])
    }

    /// The row left the list, and the start failed: the notice above the rows has the button.
    func testAFailedStartKeepsItsButtonInTheJournal() async throws {
        var ended = guardItem(31, key: true)
        ended.sessionEnded = true
        let night = Date(timeIntervalSince1970: 1_796_817_600)
        var answers: [String?] = ["claude is not installed", nil]
        var started: [Int64] = []
        var actions = WatchmanJournalViewModel.Actions.none
        actions.startAgain = {
            started.append($0.targetID)
            return answers.removeFirst()
        }
        let model = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: night, waiting: [ended])], deciding: []) }, actions: actions)
        let desk = desk(Runner())
        model.blocks = desk
        await model.load()
        let card = try XCTUnwrap(model.page?.waiting.first?.stop)
        await desk.startAgain(card) { await model.startAgain(card.block.itemID) }
        XCTAssertEqual(desk.failure(card), "Could not do it: claude is not installed", "its row says it while it is there")

        model.apply(.success(.init(nights: [WatchmanNight(date: night, waiting: [])], deciding: [])))
        let view = WatchmanJournalContent(model: model, scrolls: false)
        XCTAssertNoThrow(try view.inspect().find(text: "Could not do it: claude is not installed"))
        try view.inspect().find(button: "Start the agent again").tap()
        for _ in 0..<1000 where desk.journalNotice() != nil { try await Task.sleep(for: .milliseconds(5)) }
        XCTAssertEqual(started, [6, 6])
        XCTAssertNil(desk.journalNotice())
    }

    private func journal(_ items: [WatchmanItem], runner: Runner) async -> WatchmanJournalViewModel {
        let night = Date(timeIntervalSince1970: 1_796_817_600)
        let model = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: night, waiting: items)], deciding: []) }, now: { night + 3600 })
        model.blocks = desk(runner)
        await model.load()
        return model
    }

    private func guardItem(_ id: Int64, key: Bool) -> WatchmanItem {
        WatchmanItem(id: id, sessionID: 5, targetID: 6, kind: "guard", outcome: "parked",
                     question: "delete_outside — Bash: rm -r /srv/trial-export", parkReason: "delete_outside",
                     createdAt: Date(timeIntervalSince1970: 1_796_817_700), hasGuardKey: key,
                     guardText: "rm -r /srv/trial-export")
    }

    func testJournalRowHasTheSameButtons() async throws {
        let runner = Runner([untold])
        let model = await journal([guardItem(31, key: true)], runner: runner)
        let view = WatchmanJournalContent(model: model, scrolls: false)
        XCTAssertNoThrow(try view.inspect().find(text: "rm -r /srv/trial-export"))
        XCTAssertNoThrow(try view.inspect().find(button: "Allow"))
        XCTAssertNoThrow(try view.inspect().find(button: "Don't allow…"))
        XCTAssertThrowsError(try view.inspect().find(button: "Mark done"), "Don't allow… settles it")
        let desk = try XCTUnwrap(model.blocks)
        let card = try XCTUnwrap(model.page?.waiting.first?.stop)
        await desk.press(.allow, on: card) { await model.reread() }
        await desk.confirm(card) { await model.reread() }
        XCTAssertEqual(runner.invocations, [["watchman", "guard", "allow", "31", "--json"]])
        XCTAssertEqual(desk.journalNotice()?.detail, "The agent reads it when its session runs.")
        XCTAssertEqual(desk.journalNotice()?.about, "rm -r /srv/trial-export", "its row is gone")
        XCTAssertNil(desk.notice(task: 6), "the panel did not press it")
    }

    /// The row asks the panel's own question once Go gave it, and the general one until then and after a failure.
    func testJournalRowAsksGosQuestion() async throws {
        let shown = #"{"blocks":[{"item":31,"block":{"row":1,"needs_owner":true,"lines":["Delete trial-export?"],"#
            + #""buttons":["allow","deny"],"item_id":31,"command":"rm -r /srv/trial-export"}}]}"#
        let runner = Runner([shown, #"{"ok":false,"error":"the database is busy"}"#])
        let center = WatchmanCenter(runner: runner)
        let model = await journal([guardItem(31, key: true), guardItem(32, key: false)], runner: runner)
        model.readStopQuestions = { await center.stopQuestions($0) }
        XCTAssertEqual(model.openStops.map(\.id), [31])
        XCTAssertEqual(model.page?.waiting.first?.stop?.block.lines, ["Run this command?"])
        await model.loadStopQuestions()
        XCTAssertEqual(runner.invocations, [["watchman", "guard", "show", "31", "--json"]])
        XCTAssertEqual(model.page?.waiting.first?.stop?.block.lines, ["Delete trial-export?"])
        await model.loadStopQuestions()
        XCTAssertEqual(model.page?.waiting.first?.stop?.block.lines, ["Delete trial-export?"], "a failed read keeps it")
        // The pull request of the row changed: Go's question was for the old one.
        var changed = guardItem(31, key: true)
        changed.mergePR = #"{"number":48,"head":""}"#
        model.apply(.success(.init(nights: [WatchmanNight(date: Date(timeIntervalSince1970: 1_796_817_600), waiting: [changed])],
                                   deciding: [])))
        XCTAssertEqual(model.page?.waiting.first?.stop?.block.buttons, [.deny])
    }

    /// An ended session's stop with no task: there is nothing to start the agent on.
    func testStopOfNoTaskOffersNoStart() async throws {
        var stray = guardItem(31, key: true)
        stray.targetID = 0
        let model = await journal([stray], runner: Runner())
        model.readStopQuestions = { _ in
            [31: WatchmanBlock(row: 1, lines: ["Publish a release?"], buttons: [.startAgain, .deny], itemID: 31)]
        }
        await model.loadStopQuestions()
        let block = try XCTUnwrap(model.page?.waiting.first?.stop?.block)
        XCTAssertEqual(block.lines, ["Publish a release?"])
        XCTAssertEqual(block.buttons, [.deny])
    }

    /// A failed read of Go's questions is tried again at the journal's next read, not before.
    func testAFailedReadOfQuestionsIsTriedAgain() async throws {
        let model = await journal([guardItem(31, key: true)], runner: Runner())
        let before = model.stopsToRead
        await model.loadStopQuestions()
        XCTAssertEqual(model.stopsToRead, before)
        await model.load()
        XCTAssertNotEqual(model.stopsToRead, before)
        model.readStopQuestions = { _ in [:] }
        await model.loadStopQuestions()
        let read = model.stopsToRead
        await model.load()
        XCTAssertEqual(model.stopsToRead, read)
    }

    func testStopQuestionsAskFiftyAtATime() async {
        let runner = Runner([#"{"blocks":[]}"#])
        let read = await WatchmanCenter(runner: runner).stopQuestions((1...51).map(Int64.init))
        XCTAssertEqual(read?.count, 0)
        XCTAssertEqual(runner.invocations.map(\.count), [54, 5])
    }

    func testJournalRowWithoutAKeyHasNoButtons() async throws {
        let model = await journal([guardItem(31, key: false)], runner: Runner())
        let view = WatchmanJournalContent(model: model, scrolls: false)
        XCTAssertThrowsError(try view.inspect().find(button: "Allow"))
        XCTAssertThrowsError(try view.inspect().find(button: "Don't allow…"))
        XCTAssertNoThrow(try view.inspect().find(button: "Mark done"), "as before")
    }
}

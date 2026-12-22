import AppKit
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// An `eval` of the agent's runs only after the owner's Run once (spec §6): the
/// question, its answers, its time and every end that withdraws it.
@MainActor
final class BrowserQuestionTests: XCTestCase {
    private typealias Failure = BrowserWire.Failure
    private var made: [BoundaryFixture] = []

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
        try await super.tearDown()
    }

    /// A browser on a page of the grant whose questions nobody answers but the test.
    private func fixture(
        _ domains: [String] = [BoundaryFixture.allowed], clock: TowerTestClock = TowerTestClock(), page: Bool = true
    ) async throws -> BoundaryFixture {
        let browser = try await BoundaryFixture(domains, wheelClock: clock)
        made.append(browser)
        browser.host.commands.asked = { _ in }
        if page { try await browser.open(html: "<p>Page</p>") }
        return browser
    }

    private static let marks = "document.title = 'ran'; return 1"

    private static let notAllowed = Failure(.failed, "the owner did not allow this script", notRun: true)
    private static let pageChanged = Failure(.failed, "the page changed while the owner was asked", notRun: true)
    private static let ownersWheel = Failure(.ownerWheel, "the owner is using the browser, try again later", notRun: true)

    /// An eval sent over a connection of its own, once its question is open.
    private func asking(_ browser: BoundaryFixture, _ js: String = marks, line: UInt = #line) async throws -> Asked {
        let client = try await browser.space.client()
        _ = try await client.ensure()
        let args = try BoundaryFixture.json(["js": js])
        let call = Task { CommandAnswer(response: try await client.call("eval", args: args)) }
        await eventually("the owner is asked", line: line) { browser.instance.question != nil }
        return Asked(client: client, call: call, question: try XCTUnwrap(browser.instance.question, line: line))
    }

    private struct Asked {
        let client: BrowserTestClient
        let call: Task<CommandAnswer, Error>
        let question: BrowserQuestion

        func answer() async throws -> CommandAnswer { try await call.value }
    }

    private func assertNothingRan(_ browser: BoundaryFixture, line: UInt = #line) async throws {
        let title = try await browser.text("document.title")
        XCTAssertNotEqual(title, "ran", "the script ran", line: line)
    }

    /// Holds the queue until the gate opens.
    private func holdQueue(_ browser: BoundaryFixture) -> (BrowserGate, Task<Void, Error>) {
        let gate = BrowserGate()
        let held = Task { try await browser.instance.enqueue { await gate.pass() } }
        return (gate, held)
    }

    // MARK: - The question

    func testEvalRunsNothingBeforeTheAnswer() async throws {
        let browser = try await fixture()
        let asked = try await asking(browser)
        XCTAssertEqual(asked.question.script, Self.marks)
        XCTAssertEqual(asked.question.host, BoundaryFixture.allowed)
        XCTAssertEqual(asked.question.grantID, browser.instance.grant?.id)
        // Others go on meanwhile: the question holds no place in the queue.
        let text = try await browser.read("text")
        XCTAssertTrue(text.contains("Page"), text)
        try await assertNothingRan(browser)
        asked.question.give(.runOnce)
        let answer = try await asked.answer()
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(answer.text("json"), "1")
        XCTAssertEqual(browser.view.title, "ran")
        XCTAssertNil(browser.instance.question)
    }

    func testEvalNoAnswerIsNo() async throws {
        let clock = TowerTestClock()
        let browser = try await fixture(clock: clock)
        let asked = try await asking(browser)
        await clock.waitForSleeper(at: .seconds(90))
        clock.advance(by: .seconds(89))
        XCTAssertTrue(browser.instance.question === asked.question, "open at 89 s")
        clock.advance(by: .seconds(1))
        let answer = try await asked.answer()
        XCTAssertEqual(answer.error, Self.notAllowed, answer.line)
        XCTAssertNil(browser.instance.question)

        let refused = try await asking(browser)
        refused.question.give(.doNotRun)
        // The first answer wins.
        refused.question.give(.runOnce)
        let no = try await refused.answer()
        XCTAssertEqual(no.error, Self.notAllowed, no.line)
        try await assertNothingRan(browser)
    }

    func testSecondEvalRefusedWhileAsked() async throws {
        let browser = try await fixture()
        let asked = try await asking(browser)
        let second = try await browser.command("eval", ["js": "document.title = 'second'"])
        XCTAssertEqual(second.error, Failure(.failed, "another script is waiting for the owner", notRun: true), second.line)
        XCTAssertTrue(browser.instance.question === asked.question)
        asked.question.give(.doNotRun)
        _ = try await asked.answer()
        try await assertNothingRan(browser)
        XCTAssertNotEqual(browser.view.title, "second")
    }

    func testEvalRefusalCodes() async throws {
        let ungranted = try await fixture([], page: false)
        let none = try await ungranted.command("eval", ["js": "1"])
        XCTAssertEqual(none.error?.code, .noGrant, none.line)
        XCTAssertEqual(none.error?.notRun, true)

        let empty = try await fixture(page: false)
        let noPage = try await empty.command("eval", ["js": "1"])
        XCTAssertEqual(noPage.error?.code, .failed, noPage.line)
        XCTAssertEqual(noPage.error?.notRun, true)
        XCTAssertNil(empty.instance.question)

        let browser = try await fixture()
        browser.instance.wheel.takeOver()
        let wheel = try await browser.command("eval", ["js": Self.marks])
        XCTAssertEqual(wheel.error, Self.ownersWheel, wheel.line)
        XCTAssertNil(browser.instance.question)
        browser.instance.wheel.giveBack()

        browser.host.commands.asked = { $0.give(.doNotRun) }
        let no = try await browser.command("eval", ["js": Self.marks])
        XCTAssertEqual(no.error, Self.notAllowed, no.line)
        try await assertNothingRan(browser)
    }

    func testLongScriptRefused() async throws {
        let browser = try await fixture()
        let tooLong = Failure(.badArgs, "the script is too long for the owner to read; the limit is 10,000 characters", notRun: true)
        let longest = "1" + String(repeating: " ", count: BrowserQuestion.scriptLimit - 1)
        let asked = try await asking(browser, longest)
        XCTAssertEqual(asked.question.script.unicodeScalars.count, 10_000)
        asked.question.give(.doNotRun)
        _ = try await asked.answer()

        let over = try await browser.command("eval", ["js": longest + " "])
        XCTAssertEqual(over.error, tooLong, over.line)
        XCTAssertNil(browser.instance.question)

        // Counted by scalars: 4,998 accented letters are 5,003 characters, 10,001 scalars.
        let marks = "/*" + String(repeating: "e\u{301}", count: 4998) + "*/1"
        XCTAssertEqual(marks.count, 5003)
        let combining = try await browser.command("eval", ["js": marks])
        XCTAssertEqual(combining.error, tooLong, combining.line)
        XCTAssertNil(browser.instance.question)
    }

    func testAllowedEvalTakesItsPlaceInTheQueue() async throws {
        let browser = try await fixture()
        browser.host.commands.asked = { $0.give(.runOnce) }
        let first = await browser.waitingScript()
        browser.host.commands.asked = { _ in }
        let asked = try await asking(browser, "document.title = 'second'; return 2")
        asked.question.give(.runOnce)
        await eventually("the allowed one waits for its turn") { browser.instance.waitingCalls == 1 }
        XCTAssertEqual(browser.view.title, "started")
        try await browser.endScript()
        let one = try await first.value
        XCTAssertEqual(one.text("json"), "7", one.line)
        let two = try await asked.answer()
        XCTAssertEqual(two.text("json"), "2", two.line)
        XCTAssertEqual(browser.view.title, "second")
    }

    /// The 90 seconds are firm: a Run once that comes when they are over, before the
    /// timer's own wake-up has run, is no.
    func testRunOnceAfterTheTimeIsNo() async throws {
        let clock = TowerTestClock()
        let browser = try await fixture(clock: clock)
        let asked = try await asking(browser)
        await clock.waitForSleeper(at: .seconds(90))
        clock.advance(by: .seconds(90))
        // No suspension since the advance: the timer's task has not run yet.
        asked.question.give(.runOnce)
        let answer = try await asked.answer()
        XCTAssertEqual(answer.error, Self.notAllowed, answer.line)
        try await assertNothingRan(browser)
    }

    /// One deadline: a timer whose task starts late still ends the question when the
    /// 90 seconds from its opening are over, the same moment Run once turns into no.
    func testLateTimerEndsTheQuestionAtTheDeadline() async throws {
        let clock = TowerTestClock()
        let question = BrowserQuestion(script: "1", host: BoundaryFixture.allowed, grantID: 1, clock: clock)
        // No suspension since the question opened: its timer has not started yet.
        clock.advance(by: .seconds(30))
        await eventually("the timer waits") { clock.sleeperCount == 1 }
        clock.advance(by: .seconds(59))
        XCTAssertNil(question.given, "open at 89 s")
        clock.advance(by: .seconds(1))
        await eventually("no answer is no at 90 s") { question.given == .doNotRun }
    }

    // MARK: - What withdraws it

    /// F10.
    func testQuestionWithdrawnWhenClientLeaves() async throws {
        let browser = try await fixture()
        let asked = try await asking(browser)
        asked.client.close()
        await eventually("the question is withdrawn") { browser.instance.question == nil }
        // An answer that comes late does nothing.
        asked.question.give(.runOnce)
        let next = try await browser.read("text")
        XCTAssertTrue(next.contains("Page"), next)
        try await assertNothingRan(browser)
    }

    /// F11.
    func testQuestionWithdrawnByEachEnd() async throws {
        let ends: [(String, BrowserWire.Code, @MainActor (BoundaryFixture) async throws -> Void)] = [
            ("Stop", .closed, { await $0.host.stopBrowser($0.key) }),
            ("a new grant", .noGrant, { try await $0.install([BoundaryFixture.allowed]) }),
            ("a sign-in", .ownerWheel, { browser in
                browser.host.commands.signinAddress = { URL(string: "http://\($0)/") }
                browser.proxy.serve(BoundaryFixture.allowed + "/", .html("Sign in"))
                let opened = try await browser.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"])
                XCTAssertNil(opened.error, opened.line)
            }),
            ("the switch", .off, { browser in
                try browser.space.execute("UPDATE projects SET agent_browser = 0")
                await browser.host.recheck()
            }),
            ("a second crash", .crashed, { browser in
                browser.instance.webContentProcessDidTerminate()
                browser.instance.webContentProcessDidTerminate()
            })
        ]
        for (name, code, end) in ends {
            let browser = try await fixture()
            let asked = try await asking(browser)
            try await end(browser)
            await eventually("\(name) withdraws the question") { browser.instance.question == nil }
            let answer = try await asked.answer()
            XCTAssertEqual(answer.error?.code, code, "\(name): \(answer.line)")
            XCTAssertEqual(answer.error?.notRun, true, name)
            asked.question.give(.runOnce)
            XCTAssertNotEqual(browser.view.title, "ran", name)
        }
    }

    func testQuestionStaysAfterTheFirstCrash() async throws {
        let browser = try await fixture()
        let asked = try await asking(browser)
        browser.instance.webContentProcessDidTerminate()
        await eventually("the page is back") { !browser.view.isLoading }
        XCTAssertTrue(browser.instance.question === asked.question)
        asked.question.give(.runOnce)
        let answer = try await asked.answer()
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(browser.view.title, "ran")
    }

    /// F20.
    func testQuestionWithdrawnWhenThePageLeavesItsHost() async throws {
        let browser = try await fixture([BoundaryFixture.allowed, BoundaryFixture.other])
        let asked = try await asking(browser)
        browser.proxy.serve(BoundaryFixture.other + "/p", .html("Other"))
        try browser.go("http://\(BoundaryFixture.other)/p")
        await browser.shown("http://\(BoundaryFixture.other)/p")
        XCTAssertNil(browser.instance.question)
        let answer = try await asked.answer()
        XCTAssertEqual(answer.error, Self.pageChanged, answer.line)
        try await assertNothingRan(browser)
    }

    func testQuestionStaysOnASameHostChange() async throws {
        let browser = try await fixture()
        let asked = try await asking(browser)
        try await browser.run("history.pushState({}, '', '/pushed')")
        try await browser.run("location.hash = 'h'")
        try await browser.show("/another", "<p>Another</p>")
        XCTAssertTrue(browser.instance.question === asked.question)
        asked.question.give(.runOnce)
        let answer = try await asked.answer()
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(browser.view.title, "ran")
    }

    // MARK: - Between Run once and the turn

    /// F12.
    func testRunOnceOnAnotherPageRunsNothing() async throws {
        let browser = try await fixture([BoundaryFixture.allowed, BoundaryFixture.other])
        let (gate, held) = holdQueue(browser)
        let asked = try await asking(browser)
        asked.question.give(.runOnce)
        await eventually("the allowed one waits for its turn") { browser.instance.waitingCalls == 1 }
        browser.proxy.serve(BoundaryFixture.other + "/p", .html("Other"))
        try browser.go("http://\(BoundaryFixture.other)/p")
        await browser.shown("http://\(BoundaryFixture.other)/p")
        gate.open()
        try await held.value
        let answer = try await asked.answer()
        XCTAssertEqual(answer.error, Self.pageChanged, answer.line)
        try await assertNothingRan(browser)
    }

    /// F17.
    func testAllowedEvalRefusedUnderTheOwnersWheel() async throws {
        let browser = try await fixture()
        let (gate, held) = holdQueue(browser)
        let asked = try await asking(browser)
        asked.question.give(.runOnce)
        await eventually("the allowed one waits for its turn") { browser.instance.waitingCalls == 1 }
        browser.instance.wheel.takeOver()
        gate.open()
        try await held.value
        let answer = try await asked.answer()
        XCTAssertEqual(answer.error, Self.ownersWheel, answer.line)
        try await assertNothingRan(browser)
    }

    /// After Run once, the host and the wheel are checked again at the last moment
    /// before each send of the script, the second try of a function body included:
    /// what changes while the command waits for the page refuses it.
    func testApprovalHoldsUntilTheScriptIsSent() async throws {
        let expression = "(document.title = 'ran', 1)"
        struct Case {
            let name: String, js: String, at: Int, refusal: Failure
            let change: @MainActor (BoundaryFixture) async throws -> Void
        }
        let cases = [
            Case(name: "the wheel, an expression", js: expression, at: 1, refusal: Self.ownersWheel) { $0.instance.wheel.takeOver() },
            Case(name: "the wheel, the second try of a body", js: Self.marks, at: 2, refusal: Self.ownersWheel) {
                $0.instance.wheel.takeOver()
            },
            Case(name: "another host", js: expression, at: 1, refusal: Self.pageChanged) { browser in
                browser.proxy.serve(BoundaryFixture.other + "/p", .html("Other"))
                try browser.go("http://\(BoundaryFixture.other)/p")
                await browser.shown("http://\(BoundaryFixture.other)/p")
            }
        ]
        for item in cases {
            let (name, js, at, refusal, change) = (item.name, item.js, item.at, item.refusal, item.change)
            let browser = try await fixture([BoundaryFixture.allowed, BoundaryFixture.other])
            var sends = 0
            // The hook holds the browser, which holds the hook.
            defer { browser.host.commands.beforeScript = {} }
            browser.host.commands.beforeScript = {
                sends += 1
                guard sends == at else { return }
                do { try await change(browser) } catch { XCTFail("\(name): \(error)") }
            }
            let asked = try await asking(browser, js)
            asked.question.give(.runOnce)
            let answer = try await asked.answer()
            XCTAssertEqual(answer.error, refusal, "\(name): \(answer.line)")
            XCTAssertEqual(sends, at, name)
            try await assertNothingRan(browser)
        }
    }

    /// A function body is first tried as an expression; when that does not parse,
    /// nothing of it ran. A send of the body that is then refused leaves the mark
    /// of an earlier script as it was: a later sign-in does not end the page for it.
    func testRefusedSecondTryKeepsTheMarkOfScripts() async throws {
        for ranBefore in [false, true] {
            let browser = try await fixture()
            if ranBefore {
                let first = try await asking(browser, "1")
                first.question.give(.runOnce)
                let answer = try await first.answer()
                XCTAssertNil(answer.error, answer.line)
            }
            let boundary = try browser.boundary
            XCTAssertEqual(boundary.scriptRan, ranBefore)
            var sends = 0
            defer { browser.host.commands.beforeScript = {} }
            browser.host.commands.beforeScript = { [weak browser] in
                sends += 1
                if sends == 2 { browser?.instance.wheel.takeOver() }
            }
            let asked = try await asking(browser)
            asked.question.give(.runOnce)
            let answer = try await asked.answer()
            XCTAssertEqual(answer.error, Self.ownersWheel, "ran before: \(ranBefore): \(answer.line)")
            XCTAssertEqual(boundary.scriptRan, ranBefore, "ran before: \(ranBefore)")
            try await assertNothingRan(browser)
        }
    }

    /// The run checks its time once more right before the script goes out: a time
    /// up there sends nothing, and the answer says so, for both tries (codex P2).
    func testTimeUpRightBeforeTheScriptGoesOutSaysNotRun() async throws {
        for (js, at) in [("(document.title = 'ran', 1)", 1), (Self.marks, 2)] {
            let browser = try await fixture()
            let boundary = try browser.boundary
            let time = BrowserTestTime()
            browser.host.commands.use(time)
            var sends = 0
            defer { browser.host.commands.beforeScript = {} }
            browser.host.commands.beforeScript = {
                sends += 1
                if sends == at { time.jump(by: .seconds(60)) }
            }
            let asked = try await asking(browser, js)
            asked.question.give(.runOnce)
            let answer = try await asked.answer()
            time.reset()
            XCTAssertEqual(sends, at, js)
            XCTAssertEqual(answer.error?.code, .timeout, "\(js): \(answer.line)")
            XCTAssertEqual(answer.error?.notRun, true, "\(js): \(answer.line)")
            XCTAssertFalse(boundary.scriptRan, js)
            try await assertNothingRan(browser)
        }
    }

    // MARK: - Only the owner answers

    /// BROWSER-04: no command of the socket answers the question, whatever it carries.
    func testNoSocketCommandAnswersTheScriptQuestion() async throws {
        let browser = try await fixture()
        let asked = try await asking(browser)
        typealias Command = BrowserWire.Command
        let commands = [
            Command.ensure, Command.installGrant, Command.open, Command.read, Command.act, Command.eval,
            Command.screenshot, Command.loginOpen, Command.loginState, Command.cookies, Command.status,
            "answer", "run_once", "question", "allow"
        ]
        for (index, cmd) in commands.enumerated() {
            for args in ["null", #"{"answer":"run_once","id":"\#(asked.question.id.uuidString)"}"#] {
                _ = try await browser.client.call(cmd, args: args, id: Int64(index + 10))
                XCTAssertTrue(browser.instance.question === asked.question, "\(cmd) \(args)")
            }
        }
        try await assertNothingRan(browser)
        asked.question.give(.doNotRun)
        let answer = try await asked.answer()
        XCTAssertEqual(answer.error, Self.notAllowed, answer.line)
    }
}

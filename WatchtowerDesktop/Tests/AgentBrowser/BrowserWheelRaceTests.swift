import AppKit
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// A command of the agent's that waits, against a new grant that comes meanwhile.
@MainActor
final class BrowserWheelRaceTests: XCTestCase {
    private var browser: BoundaryFixture!

    override func setUp() async throws { browser = try await BoundaryFixture() }

    override func tearDown() async throws {
        browser?.end()
        browser = nil
    }

    private var wheel: BrowserWheel { browser.instance.wheel }

    /// Sends a command over a connection of its own, which stands at the wheel.
    private func atTheWheel(_ cmd: String, _ args: [String: Any]) async throws -> Task<CommandAnswer, Error> {
        let client = try await browser.space.client()
        _ = try await client.ensure()
        let json = try BoundaryFixture.json(args), before = wheel.waitingCount
        let call = Task { CommandAnswer(response: try await client.call(cmd, args: json, within: 40)) }
        await eventually("the \(cmd) waits") { wheel.waitingCount == before + 1 }
        return call
    }

    private func assertOutdated(_ answer: CommandAnswer, _ cmd: String, line: UInt = #line) {
        XCTAssertEqual(answer.error?.code, .failed, "\(cmd): \(answer.line)", line: line)
        XCTAssertTrue(answer.error?.message.contains("new grant") ?? false, "\(cmd): \(answer.line)", line: line)
    }

    func testOpenThatWaitsForTheWheelDoesNotRunUnderANewGrant() async throws {
        try await browser.open(html: "<title>Page</title>")
        browser.proxy.serve("allowed.example.com/late", .html("<title>Late</title>"))
        wheel.takeOver()
        let late = ["url": "http://allowed.example.com/late"]
        let call = try await atTheWheel("open", late), asked = try browser.boundary.loads.asked.id
        let installed = try await browser.install([BoundaryFixture.allowed])
        XCTAssertNil(installed.error)
        assertOutdated(try await call.value, "open")
        browser.assertNotContacted("/late")
        XCTAssertEqual(try browser.boundary.loads.asked.id, asked, "the new view was asked for nothing")
        let again = try await browser.command("open", late)
        XCTAssertNil(again.error, again.line)
        XCTAssertEqual(again.text("title"), "Late")
    }

    /// Behind a script that runs: the new grant first, then every command there is, sent
    /// under the old one.
    func testCommandThatWaitsItsTurnDoesNotRunUnderANewGrant() async throws {
        try await browser.open(html: "<title>Page</title>")
        browser.proxy.serve("allowed.example.com/late", .html("<title>Late</title>"))
        let late = ["url": "http://allowed.example.com/late"]
        let commands: [(String, [String: Any])] = [
            ("open", late), ("read", ["mode": "text"]), ("act", ["ref": "o1", "action": "click"]), ("eval", ["js": "return 1"]),
            ("screenshot", [:]), ("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"]), ("login_state", [:]),
            ("cookies", ["host": BoundaryFixture.allowed])
        ]
        let script = await browser.waitingScript(), asked = try browser.boundary.loads.asked.id
        let grant = try browser.space.grant(browser.key, instance: browser.instance.id.uuidString, granted: [BoundaryFixture.allowed]).id
        let installing = try await browser.behind("install_grant", ["grant_id": grant, "cookies": [Any]()])
        var calls: [(String, Task<CommandAnswer, Error>)] = []
        for (cmd, args) in commands { calls.append((cmd, try await browser.behind(cmd, args))) }
        try await browser.endScript()
        let ran = try await script.value
        XCTAssertNil(ran.error, "it ended under its own grant: \(ran.line)")
        let installed = try await installing.value
        XCTAssertNil(installed.error, installed.line)
        for (cmd, call) in calls { assertOutdated(try await call.value, cmd) }
        XCTAssertEqual(browser.instance.grant?.id, grant)
        XCTAssertNil(browser.instance.signin)
        browser.assertNotContacted("/late")
        XCTAssertEqual(try browser.boundary.loads.asked.id, asked, "the new view was asked for nothing")
        XCTAssertFalse(try browser.boundary.scriptRan)

        let opened = try await browser.command("open", late)
        XCTAssertNil(opened.error, opened.line)
        for (cmd, args) in commands where ["read", "eval", "login_state", "cookies"].contains(cmd) {
            let again = try await browser.command(cmd, args)
            XCTAssertNil(again.error, "\(cmd): \(again.line)")
        }
    }
}

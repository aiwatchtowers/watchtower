import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Whose sign-in it is, and how long one of a connect run waits for the owner.
@MainActor
final class BrowserSigninTests: XCTestCase {
    private let clock = TowerTestClock()
    private var made: [BoundaryFixture] = []

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
    }

    private func fixture(connect run: Int64? = nil) async throws -> BoundaryFixture {
        let page = try await BoundaryFixture(connect: run, wheelClock: clock)
        made.append(page)
        page.host.commands.signinAddress = { URL(string: "http://\($0)/") }
        page.proxy.serve(BoundaryFixture.allowed + "/", .html("Sign in"))
        return page
    }

    private func login(_ page: BoundaryFixture, _ ref: String) async throws -> CommandAnswer {
        try await page.command("login_open", ["host": BoundaryFixture.allowed, "ref": ref])
    }

    func testConnectRefOnlyFromItsRun() async throws {
        let page = try await fixture(connect: 7)
        for ref in ["", "connect:8", "connect:07", "connect:7 ", "connect:", "ask:1", "action:7"] {
            let answer = try await login(page, ref)
            XCTAssertEqual(answer.error?.code, .badArgs, ref)
            XCTAssertNil(page.instance.signin, ref)
        }
        let answer = try await login(page, "connect:7")
        XCTAssertNil(answer.error, answer.line)
        XCTAssertEqual(page.instance.signin?.ref, "connect:7")
        // Another run cannot open one in the name of this one.
        let other = try await fixture(connect: 8)
        let refused = try await login(other, "connect:7")
        XCTAssertEqual(refused.error?.code, .badArgs)
        XCTAssertNil(other.instance.signin)
    }

    func testConnectSigninExpires() async throws {
        let page = try await fixture(connect: 7)
        let opened = try await login(page, "connect:7")
        XCTAssertNil(opened.error, opened.line)
        await clock.waitForSleeper(at: .seconds(900))
        clock.advance(by: .seconds(800))
        page.instance.wheel.ownerInput(at: page.space.now)
        await clock.waitForSleeper(at: .seconds(1700))
        await eventually("the time before is gone") { clock.sleeperCount == 1 }
        // 900 s after it opened, and one second before 900 s after the input.
        clock.advance(by: .seconds(899))
        XCTAssertEqual(page.instance.signin?.state, .open, "the input moves the end")
        clock.advance(by: .seconds(1))
        await eventually("the sign-in is cancelled") { page.instance.signin?.state == .cancelled }
        XCTAssertEqual(page.instance.wheel.holder, .agent)
        let state = try await page.command("login_state")
        XCTAssertEqual(state.text("state"), "cancelled", state.line)
    }

    /// No time runs on after the sign-in or the browser is over.
    func testSigninTimeEndsWithTheSignin() async throws {
        let page = try await fixture(connect: 7)
        _ = try await login(page, "connect:7")
        await clock.waitForSleeper(at: .seconds(900))
        page.instance.endSignin(.done)
        await eventually("no time runs") { clock.sleeperCount == 0 }
        clock.advance(by: .seconds(1000))
        XCTAssertEqual(page.instance.signin?.state, .done)

        _ = try await page.command("login_state", ["clear": "connect:7"])
        _ = try await login(page, "connect:7")
        await clock.waitForSleepers(1)
        page.host.endConnectRun(7)
        await eventually("no time runs in a closed browser") { clock.sleeperCount == 0 }
    }

    func testSessionRefRulesUnchanged() async throws {
        let page = try await fixture()
        let session = page.space.session
        for ref in ["", "ask:0", "ask:01", "ask:", "Ask:1", "ask:1 ", "session:\(session)", "connect:7", "connect:\(session)"] {
            let answer = try await login(page, ref)
            XCTAssertEqual(answer.error, .init(.badArgs, "ref is ask:N or action:N"), ref)
        }
        for ref in ["ask:1", "action:2"] {
            let answer = try await login(page, ref)
            XCTAssertEqual(answer.text("ref"), ref, answer.line)
            _ = try await page.command("login_state", ["clear": ref])
        }
        // It waits for the owner as long as he likes.
        _ = try await login(page, "ask:3")
        XCTAssertEqual(clock.sleeperCount, 0)
        clock.advance(by: .seconds(5000))
        XCTAssertEqual(page.instance.signin?.state, .open)
    }
}

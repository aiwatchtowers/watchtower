import SwiftUI
import ViewInspector
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The question before a script of the agent's, in the panel (spec §6): what it shows
/// of the script and when Run once may be pressed.
@MainActor
final class BrowserQuestionViewTests: XCTestCase {
    private var made: [BoundaryFixture] = []

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
        try await super.tearDown()
    }

    /// A browser on a page of the grant, its panel, and questions nobody answers but the test.
    private func fixture(clock: TowerTestClock = TowerTestClock()) async throws -> (BoundaryFixture, BrowserPanelModel) {
        let browser = try await BoundaryFixture(wheelClock: clock)
        made.append(browser)
        browser.host.commands.asked = { _ in }
        try await browser.open(html: "<p>Page</p>")
        let panel = try XCTUnwrap(BrowserPanelCenter(host: browser.host).model(for: browser.key))
        return (browser, panel)
    }

    private func ask(_ browser: BoundaryFixture, _ script: String = "document.title") throws -> BrowserQuestion {
        let grant = try XCTUnwrap(browser.instance.grant)
        return browser.instance.ask(script, host: BoundaryFixture.allowed, grantID: grant.id)
    }

    private func view(_ panel: BrowserPanelModel) throws -> BrowserQuestionView {
        BrowserQuestionView(model: panel, question: try XCTUnwrap(panel.question))
    }

    func testQuestionWarnsWhatAScriptCanSend() async throws {
        let (browser, panel) = try await fixture()
        _ = try ask(browser, "return document.title")
        let view = try view(panel)
        XCTAssertNoThrow(try view.inspect().find(text: "Let the agent run this script on \(BoundaryFixture.allowed)?"))
        XCTAssertNoThrow(try view.inspect().find(text: "return document.title"))
        XCTAssertNoThrow(try view.inspect().find(text: "A script can send what is on this page to any site."))
        XCTAssertNoThrow(try view.inspect().find(button: "Run once"))
        XCTAssertNoThrow(try view.inspect().find(button: "Do not run"))
    }

    /// What would hide part of the script or turn it around is shown by its number.
    func testQuestionShowsHiddenCharacters() async throws {
        XCTAssertEqual(BrowserQuestionView.visible("a\u{202E}b"), #"a\u{202E}b"#)
        XCTAssertEqual(BrowserQuestionView.visible("a\u{200B}b\u{0000}c\u{FEFF}d"), #"a\u{200B}b\u{0000}c\u{FEFF}d"#)
        XCTAssertEqual(BrowserQuestionView.visible("one\n\ttwo"), "one\n\ttwo")
        XCTAssertEqual(BrowserQuestionView.visible("plain «text» é"), "plain «text» é")

        let (browser, panel) = try await fixture()
        _ = try ask(browser, "x = 1\u{202E}2")
        XCTAssertNoThrow(try view(panel).inspect().find(text: #"x = 1\u{202E}2"#))
    }

    /// F19: while the owner has the wheel the script cannot run, and the time to answer
    /// goes on.
    func testRunOnceWaitsForGiveBack() async throws {
        let clock = TowerTestClock()
        let (browser, panel) = try await fixture(clock: clock)

        // Run once is shut, Do not run works.
        let refused = try ask(browser)
        XCTAssertTrue(panel.canRunOnce)
        panel.takeOver()
        XCTAssertFalse(panel.canRunOnce)
        XCTAssertTrue(try view(panel).inspect().find(button: "Run once").isDisabled())
        XCTAssertNoThrow(try view(panel).inspect().find(text: "Give the browser back to run this script"))
        panel.runOnce()
        XCTAssertNil(refused.given, "Run once does nothing while the owner has the wheel")
        panel.doNotRun()
        XCTAssertEqual(refused.given, .doNotRun)

        // Active again after Give back.
        let allowed = try ask(browser)
        XCTAssertFalse(panel.canRunOnce)
        panel.giveBack()
        XCTAssertTrue(panel.canRunOnce)
        XCTAssertFalse(try view(panel).inspect().find(button: "Run once").isDisabled())
        XCTAssertThrowsError(try view(panel).inspect().find(text: "Give the browser back to run this script"))
        panel.runOnce()
        XCTAssertEqual(allowed.given, .runOnce)

        // The 90 seconds go on while the owner has the wheel.
        let late = try ask(browser)
        await clock.waitForSleeper(at: .seconds(90))
        panel.takeOver()
        clock.advance(by: .seconds(90))
        await eventually("no answer in time is no") { late.given == .doNotRun }
        XCTAssertNil(panel.question)
    }
}

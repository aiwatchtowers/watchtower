import Foundation
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The tour screen's state: the page has 3 s to say it is ready before the
/// native fallback shows, a `ready` after that still brings the map, an
/// error at any time shows the fallback for good, and the page's messages
/// open a module, switch the toolbar's mode or close the tour. Time moves
/// only through a test clock.
@MainActor
final class WelcomeTourModelTests: XCTestCase {
    private func model(_ clock: TowerTestClock = TowerTestClock()) -> WelcomeTourModel {
        WelcomeTourModel(clock: clock, readyTimeout: .seconds(3))
    }

    /// Lets the timeout task run its last step after the clock fired.
    private func settle(_ model: WelcomeTourModel) async {
        await model.timeout?.value
    }

    func testReadyMessageMovesToReady() {
        let model = model()
        XCTAssertEqual(model.phase, .loading)
        model.start()
        XCTAssertNil(model.handle(.ready))
        XCTAssertEqual(model.phase, .ready)
    }

    func testNoReadyIn3SecondsShowsTheFallback() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        clock.advance(by: .milliseconds(2999))
        XCTAssertEqual(model.phase, .loading, "not before 3 s")
        XCTAssertFalse(model.showsFallback)
        clock.advance(by: .milliseconds(1))
        await settle(model)
        XCTAssertEqual(model.phase, .slow, "a slow page is not a failed one")
        XCTAssertTrue(model.showsFallback)
    }

    func testReadyInTimeStopsTheTimeout() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        model.handle(.ready)
        await settle(model)
        XCTAssertEqual(clock.sleeperCount, 0, "the timeout was cancelled")
        clock.advance(by: .seconds(5))
        XCTAssertEqual(model.phase, .ready)
    }

    func testErrorMessageFails() {
        let model = model()
        model.start()
        XCTAssertNil(model.handle(.error("TypeError: x is undefined")))
        XCTAssertEqual(model.phase, .failed)
    }

    /// A cold launch (after a reboot) can take the page past 3 s: the map
    /// it draws at 4 s replaces the fallback.
    func testLateReadyAfterTimeoutShowsTheMap() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        clock.advance(by: .seconds(3))
        await settle(model)
        XCTAssertEqual(model.phase, .slow)
        XCTAssertNil(model.handle(.ready))
        XCTAssertEqual(model.phase, .ready)
        XCTAssertFalse(model.showsFallback)
    }

    func testErrorAfterTimeoutFailsForGood() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        clock.advance(by: .seconds(3))
        await settle(model)
        XCTAssertEqual(model.phase, .slow)
        model.handle(.error("TypeError: x is undefined"))
        XCTAssertEqual(model.phase, .failed)
        XCTAssertTrue(model.showsFallback)
        model.handle(.ready)
        XCTAssertEqual(model.phase, .failed, "a ready after an error never brings the map back")
    }

    func testTimeoutAfterAnErrorStaysFailed() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        model.handle(.error("TypeError: x is undefined"))
        clock.advance(by: .seconds(3))
        await settle(model)
        XCTAssertEqual(model.phase, .failed, "the deadline never turns a failure into a slow page")
        model.handle(.ready)
        XCTAssertEqual(model.phase, .failed)
    }

    func testProcessCrashWhileSlowFails() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        clock.advance(by: .seconds(3))
        await settle(model)
        XCTAssertEqual(model.phase, .slow)
        model.handle(.error("web content process terminated"))
        XCTAssertEqual(model.phase, .failed)
        model.handle(.ready)
        XCTAssertEqual(model.phase, .failed, "a reload's ready never brings the map back")
    }

    func testLateReadyAfterErrorStaysFailed() {
        let model = model()
        model.start()
        model.handle(.error("The tour could not be prepared"))
        model.handle(.ready)
        XCTAssertEqual(model.phase, .failed)
    }

    func testOpenMessageReturnsModule() {
        let model = model()
        model.start()
        model.handle(.ready)
        XCTAssertEqual(model.handle(.open(module: "inbox")), "inbox")
        XCTAssertEqual(model.phase, .ready)
    }

    func testProcessCrashAfterReadyFails() {
        let model = model()
        model.start()
        model.handle(.ready)
        model.handle(.error("web content process terminated"))
        XCTAssertEqual(model.phase, .failed)
        XCTAssertTrue(model.showsFallback)
        model.handle(.ready)
        XCTAssertEqual(model.phase, .failed, "a reload's ready never brings the map back")
    }

    func testCloseMessageCloses() {
        let ready = model()
        ready.start()
        ready.handle(.ready)
        XCTAssertFalse(ready.closeRequested)
        XCTAssertNil(ready.handle(.close))
        XCTAssertTrue(ready.closeRequested)

        let failed = model()
        failed.start()
        failed.handle(.error("boom"))
        XCTAssertNil(failed.handle(.close))
        XCTAssertTrue(failed.closeRequested)

        let esc = model()
        esc.handle(.error("boom"))
        esc.requestClose() // the fallback's Esc
        XCTAssertTrue(esc.closeRequested)
    }

    func testModeMessageMovesTheToolbar() {
        let model = model()
        model.start()
        model.handle(.ready)
        XCTAssertEqual(model.mode, .explore)
        XCTAssertNil(model.handle(.mode(.flows)))
        XCTAssertEqual(model.mode, .flows)
    }

    func testStartTwiceArmsOneTimeout() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        model.start()
        await clock.waitForSleepers(1)
        XCTAssertEqual(clock.sleeperCount, 1)
        model.handle(.ready)
        await settle(model)
    }
}

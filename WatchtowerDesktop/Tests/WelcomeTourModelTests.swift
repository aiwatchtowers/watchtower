import Foundation
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The tour screen's state: the page has 10 s to say it is ready, an error
/// at any time shows the native fallback for good, and the page's messages
/// open a module, switch the toolbar's mode or close the tour. Time moves
/// only through a test clock.
@MainActor
final class WelcomeTourModelTests: XCTestCase {
    private func model(_ clock: TowerTestClock = TowerTestClock()) -> WelcomeTourModel {
        WelcomeTourModel(clock: clock)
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

    /// A cold WebKit start after a restart missed 3 s; the deadline is 10 s
    /// (ask #1269).
    func testNoReadyIn10SecondsFails() async {
        XCTAssertEqual(WelcomeTourModel.readyDeadline, .seconds(10))
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        clock.advance(by: .milliseconds(9900))
        // The clock drops a sleeper as it wakes it, so one still asleep is a
        // deadline that has not passed (the woken task would run later).
        XCTAssertEqual(clock.sleeperCount, 1, "the deadline has not passed at 9.9 s")
        await Task.yield()
        XCTAssertEqual(model.phase, .loading, "still loading at 9.9 s")
        clock.advance(by: .milliseconds(100))
        await settle(model)
        XCTAssertEqual(model.phase, .failed)
    }

    func testReadyInTimeStopsTheTimeout() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        clock.advance(by: .milliseconds(9900))
        XCTAssertEqual(clock.sleeperCount, 1, "the deadline has not passed at 9.9 s")
        model.handle(.ready)
        XCTAssertEqual(model.phase, .ready, "a ready at 9.9 s shows the map")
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

    func testLateReadyAfterFailureStaysFailed() async {
        let clock = TowerTestClock()
        let model = model(clock)
        model.start()
        await clock.waitForSleepers(1)
        clock.advance(by: WelcomeTourModel.readyDeadline)
        await settle(model)
        XCTAssertEqual(model.phase, .failed)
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

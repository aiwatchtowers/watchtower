@testable import WatchtowerDesktop
import XCTest

final class DictationRepeatRuleTests: XCTestCase {
    private var rule = DictationRepeatRule()

    func testAFirstClickNeverShowsIt() {
        XCTAssertFalse(rule.click(length: 0) { 0 })
    }

    func testARepeatWithoutNewTextShowsItWhenOff() {
        _ = rule.click(length: 5) { 0 }
        XCTAssertTrue(rule.click(length: 5) { 0 })
        XCTAssertTrue(rule.click(length: 3) { 0 }, "deleted text is not new text")
    }

    func testAMissingPreferenceShowsIt() {
        _ = rule.click(length: 5) { nil }
        XCTAssertTrue(rule.click(length: 5) { nil })
    }

    func testOnNeverShowsIt() {
        _ = rule.click(length: 5) { 1 }
        XCTAssertFalse(rule.click(length: 5) { 1 })
        XCTAssertFalse(rule.click(length: 5) { 1 })
    }

    func testGrownTextStartsTheCountAgain() {
        _ = rule.click(length: 5) { 0 }
        XCTAssertFalse(rule.click(length: 9) { 0 })
        XCTAssertTrue(rule.click(length: 9) { 0 })
    }

    func testAResetStartsTheCountAgain() {
        _ = rule.click(length: 5) { 0 }
        rule.reset()
        XCTAssertFalse(rule.click(length: 5) { 0 })
        XCTAssertTrue(rule.click(length: 5) { 0 }, "and counts from there")
    }

    func testThePreferenceIsReadAtEachRepeatClick() {
        var value = 1
        _ = rule.click(length: 5) { value }
        XCTAssertFalse(rule.click(length: 5) { value })
        value = 0
        XCTAssertTrue(rule.click(length: 5) { value })
    }
}

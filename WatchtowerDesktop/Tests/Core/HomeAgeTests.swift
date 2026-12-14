import Foundation
import XCTest
@testable import WatchtowerCore

final class HomeAgeTests: XCTestCase {
    func testShortAges() {
        let now = Date()
        func age(_ seconds: TimeInterval) -> String { HomeAge.short(from: now.addingTimeInterval(-seconds), now: now) }
        XCTAssertEqual(age(25 * 60), "25 min")
        XCTAssertEqual(age(3 * 3_600 + 10 * 60), "3 h")
        XCTAssertEqual(age(2 * 86_400 + 5 * 3_600), "2 d")
        XCTAssertEqual(age(30), "1 min")
        XCTAssertEqual(age(59 * 60 + 59), "59 min", "floored")
        XCTAssertEqual(age(23 * 3_600 + 59 * 60), "23 h", "floored")
        XCTAssertEqual(age(-120), "1 min", "a time ahead of now reads as just now")
    }
}

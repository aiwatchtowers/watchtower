import XCTest
@testable import WatchtowerMobile

/// The one rounding of a tap → shown span (session speed metrics spec §5): whole milliseconds, or nothing.
final class ConfirmIntervalTests: XCTestCase {
    private let start: TimeInterval = 1_000

    private func ms(after seconds: TimeInterval) -> (dates: Int?, uptimes: Int?) {
        (
            ConfirmInterval.ms(
                from: Date(timeIntervalSinceReferenceDate: start), to: Date(timeIntervalSinceReferenceDate: start + seconds)),
            ConfirmInterval.ms(from: start, to: start + seconds)
        )
    }

    func testAMissingStartIsNil() {
        XCTAssertNil(ConfirmInterval.ms(from: nil, to: Date(timeIntervalSinceReferenceDate: start)))
        XCTAssertNil(ConfirmInterval.ms(from: nil, to: start))
    }

    func testANegativeIntervalIsNil() {
        for seconds in [-0.0001, -1] {
            let span = ms(after: seconds)
            XCTAssertNil(span.dates, "\(seconds) s")
            XCTAssertNil(span.uptimes, "\(seconds) s")
        }
    }

    func testAnIntervalIsRoundedToWholeMilliseconds() {
        for (seconds, expected) in [(1.2344, 1234), (1.2346, 1235), (0, 0)] {
            let span = ms(after: seconds)
            XCTAssertEqual(span.dates, expected, "\(seconds) s")
            XCTAssertEqual(span.uptimes, expected, "\(seconds) s")
        }
    }
}

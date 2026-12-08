import XCTest
@testable import WatchtowerCore

/// Pins the self-updater's download bookkeeping: the bar mapping, the
/// publish throttle, the stall watchdog's decision and the byte label.
final class UpdateDownloadProgressTests: XCTestCase {
    private typealias Progress = UpdateDownloadProgress
    private let start = Date(timeIntervalSince1970: 1_000_000)

    // MARK: - Bar

    func testBarMapsTheDownloadOntoItsShare() {
        XCTAssertEqual(Progress.barFraction(received: 50, expected: 100), 0.4, accuracy: 1e-9)
        XCTAssertEqual(Progress.barFraction(received: 100, expected: 100), Progress.downloadShare, accuracy: 1e-9)
    }

    func testBarStaysEmptyWithoutBytesOrSize() {
        XCTAssertEqual(Progress.barFraction(received: 0, expected: 100), 0)
        XCTAssertEqual(Progress.barFraction(received: 50, expected: -1), 0, "unknown size")
        XCTAssertEqual(Progress.barFraction(received: 50, expected: 0), 0, "zero size")
    }

    func testBarClampsWhenMoreArrivesThanAnnounced() {
        XCTAssertEqual(Progress.barFraction(received: 150, expected: 100), Progress.downloadShare, accuracy: 1e-9)
    }

    // MARK: - Throttle

    func testFirstReportPublishes() {
        var progress = Progress(start: start)
        XCTAssertTrue(progress.record(received: 1, expected: 1_000_000, at: start))
    }

    func testSmallQuickMovesAreHeldBack() {
        var progress = Progress(start: start)
        _ = progress.record(received: 1_000, expected: 1_000_000, at: start)
        XCTAssertFalse(progress.record(received: 2_000, expected: 1_000_000, at: start.addingTimeInterval(0.1)))
        XCTAssertEqual(progress.received, 2_000, "held back from the UI, still recorded")
    }

    func testOnePercentOfTheBarPublishes() {
        var progress = Progress(start: start)
        _ = progress.record(received: 0, expected: 1_000, at: start)
        // 13 / 1000 of the download = 0.0104 of the bar.
        XCTAssertTrue(progress.record(received: 13, expected: 1_000, at: start.addingTimeInterval(0.01)))
        XCTAssertFalse(progress.record(received: 14, expected: 1_000, at: start.addingTimeInterval(0.02)))
    }

    /// A slow link moves the bar by less than 1 % for minutes; its bytes
    /// still tick.
    func testElapsedIntervalPublishesASlowMove() {
        var progress = Progress(start: start)
        _ = progress.record(received: 1_000, expected: 120_000_000, at: start)
        XCTAssertTrue(progress.record(received: 2_000, expected: 120_000_000,
                                      at: start.addingTimeInterval(Progress.publishInterval)))
    }

    func testTheLastByteAlwaysPublishes() {
        var progress = Progress(start: start)
        _ = progress.record(received: 995, expected: 1_000, at: start)
        XCTAssertTrue(progress.record(received: 1_000, expected: 1_000, at: start.addingTimeInterval(0.01)))
    }

    func testUnknownSizePublishesOnTheInterval() {
        var progress = Progress(start: start)
        _ = progress.record(received: 10, expected: -1, at: start)
        XCTAssertFalse(progress.record(received: 20, expected: -1, at: start.addingTimeInterval(0.1)))
        XCTAssertTrue(progress.record(received: 30, expected: -1, at: start.addingTimeInterval(0.3)))
    }

    // MARK: - Stall watchdog

    func testNoByteForTheLimitIsAStall() {
        let progress = Progress(start: start)
        XCTAssertFalse(progress.isStalled(at: start.addingTimeInterval(Progress.stallLimit - 1)))
        XCTAssertTrue(progress.isStalled(at: start.addingTimeInterval(Progress.stallLimit)))
    }

    /// A slow but moving download is never a stall, however long it runs.
    func testASlowMovingDownloadNeverStalls() {
        var progress = Progress(start: start)
        var now = start
        for step in 1...100 {
            now = start.addingTimeInterval(Double(step) * (Progress.stallLimit - 1))
            _ = progress.record(received: Int64(step) * 40_000, expected: 120_000_000, at: now)
            XCTAssertFalse(progress.isStalled(at: now.addingTimeInterval(Progress.stallLimit - 1)))
        }
        XCTAssertGreaterThan(now.timeIntervalSince(start), 60 * 60 * 1.5)
    }

    /// A report that brings no new byte (the same total again) is not
    /// activity.
    func testARepeatedTotalIsNotActivity() {
        var progress = Progress(start: start)
        _ = progress.record(received: 500, expected: 1_000, at: start)
        _ = progress.record(received: 500, expected: 1_000, at: start.addingTimeInterval(30))
        XCTAssertTrue(progress.isStalled(at: start.addingTimeInterval(Progress.stallLimit)))
    }

    // MARK: - Byte label

    func testLabelUsesTheTotalsUnit() {
        XCTAssertEqual(Progress.byteLabel(received: 12_300_000, expected: 120_300_000), "12.3 / 120.3 MB")
        XCTAssertEqual(Progress.byteLabel(received: 400_000, expected: 120_300_000), "0.4 / 120.3 MB")
        XCTAssertEqual(Progress.byteLabel(received: 40_000, expected: 500_000), "40.0 / 500.0 KB")
        XCTAssertEqual(Progress.byteLabel(received: 1_200_000_000, expected: 2_500_000_000), "1.2 / 2.5 GB")
    }

    func testLabelIsAbsentBeforeTheFirstByte() {
        XCTAssertNil(Progress.byteLabel(received: 0, expected: 120_300_000))
        XCTAssertNil(Progress.byteLabel(received: 0, expected: -1))
    }

    func testLabelShowsReceivedOnlyWithoutAUsableTotal() {
        XCTAssertEqual(Progress.byteLabel(received: 12_300_000, expected: -1), "12.3 MB")
        XCTAssertEqual(Progress.byteLabel(received: 12_300_000, expected: 0), "12.3 MB")
        XCTAssertEqual(Progress.byteLabel(received: 130_000_000, expected: 120_300_000), "130.0 MB",
                       "more than announced: the total was wrong")
    }
}

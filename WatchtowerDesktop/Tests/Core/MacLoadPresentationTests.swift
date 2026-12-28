import Foundation
import XCTest
@testable import WatchtowerCore
import WatchtowerInterface

/// The texts and chart points of the Mac's load (mac load spec §5).
final class MacLoadPresentationTests: XCTestCase {
    private typealias Text = MacLoadPresentation
    private let gib: Int64 = 1 << 30
    private let gb: Int64 = 1_000_000_000

    private func state() -> MacLoadState {
        MacLoadState(enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 34.2, memUsed: 41 * gib, memTotal: 64 * gib,
                     swapUsed: 2 * gib, memPressure: "normal", diskFree: 212 * gb, diskTotal: 964 * gb)
    }

    // MARK: - Texts

    func testTextsAreAsDrawn() {
        let load = state()
        XCTAssertEqual(Text.trayCPU(load), "CPU 34%")
        XCTAssertEqual(Text.trayMemory(load), "RAM 41 of 64 GB · swap 2 GB")
        XCTAssertEqual(Text.diskFree(load), "212 GB free")
        XCTAssertEqual(Text.cpu(load), "34%")
        XCTAssertEqual(Text.memory(load), "41 of 64 GB · swap 2 GB")
        XCTAssertEqual(Text.disk(load), "212 GB free · 78% used")
        XCTAssertEqual(Text.historyStarts, "History starts now. The first chart appears in a few minutes.")
        XCTAssertEqual(Text.noService, "No live numbers: Watchtower's background service is not running.")
    }

    func testNoSwapInUseHasNoSwapPart() {
        var load = state()
        load.swapUsed = 0
        XCTAssertEqual(Text.trayMemory(load), "RAM 41 of 64 GB")
        load.swapUsed = nil
        XCTAssertEqual(Text.memory(load), "41 of 64 GB")
    }

    /// Little swap is still swap, and never reads "0 GB".
    func testSwapUnderHalfAGigabyteIsInMegabytes() {
        var load = state()
        load.swapUsed = 300 << 20
        XCTAssertEqual(Text.memory(load), "41 of 64 GB · swap 300 MB")
    }

    func testAnAbsentNumberIsADashAndTheOthersStay() {
        var load = state()
        load.cpuPercent = nil
        XCTAssertEqual(Text.trayCPU(load), "CPU –")
        XCTAssertEqual(Text.memory(load), "41 of 64 GB · swap 2 GB")
        load.memUsed = nil
        XCTAssertEqual(Text.trayMemory(load), "RAM – · swap 2 GB")
        load.diskTotal = nil
        XCTAssertEqual(Text.disk(load), "212 GB free")
        XCTAssertNil(Text.diskUsedPercent(load))
        load.diskFree = nil
        XCTAssertEqual(Text.disk(load), "–")
        XCTAssertEqual(Text.diskFree(load), "–")
    }

    func testNoNumbersAtAllAreDashes() {
        for load in [nil, MacLoadState(enabled: true), MacLoadState(enabled: false)] {
            XCTAssertEqual([Text.cpu(load), Text.memory(load), Text.disk(load)], ["–", "–", "–"])
        }
    }

    // MARK: - What the surfaces show

    func testOnlyNoAnswerSaysTheServiceIsNotRunning() {
        XCTAssertEqual(MacLoadLive.noAnswer.note(charts: .empty), Text.noService)
        XCTAssertNil(MacLoadLive.waiting.note(charts: .waiting))
        XCTAssertNil(MacLoadLive.answered(MacLoadState(enabled: false)).note(charts: .waiting))
        XCTAssertNil(MacLoadLive.answered(MacLoadState(enabled: true)).note(charts: .waiting))
        XCTAssertEqual(MacLoadLive.answered(state()).note(charts: .empty), Text.historyStarts)
    }

    func testTheTrayLineNeedsAnAnswerWhileOn() {
        XCTAssertNil(MacLoadLive.waiting.trayState)
        XCTAssertNil(MacLoadLive.noAnswer.trayState)
        XCTAssertNil(MacLoadLive.answered(MacLoadState(enabled: false)).trayState)
        XCTAssertEqual(MacLoadLive.answered(state()).trayState, state())
        XCTAssertNotNil(MacLoadLive.answered(MacLoadState(enabled: true)).trayState, "a failed reading shows dashes")
    }

    // MARK: - Charts

    private func history(start: String, end: String, step: Int, points: [MacLoadPoint]?) -> MacLoadHistory {
        MacLoadHistory(enabled: true, start: start, end: end, stepSeconds: step, points: points)
    }

    func testAMissingStepSplitsTheLine() throws {
        let points = ["10:00", "10:01", "10:03", "10:04"].map { MacLoadPoint(at: "2026-12-27T\($0):00Z", cpuPercent: 30) }
        let data = try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-27T10:00:00Z", end: "2026-12-27T11:00:00Z", step: 60, points: points), period: .hour))
        XCTAssertEqual(data.cpu.map(\.segment), [0, 0, 1, 1])
        XCTAssertEqual(data.cpuAverage, 30)
    }

    /// A number absent from one point breaks its own line only.
    func testAnAbsentValueSplitsOnlyItsOwnLine() throws {
        let points = [
            MacLoadPoint(at: "2026-12-27T10:00:00Z", cpuPercent: 10, memUsed: 4 * gib),
            MacLoadPoint(at: "2026-12-27T10:01:00Z", memUsed: 5 * gib),
            MacLoadPoint(at: "2026-12-27T10:02:00Z", cpuPercent: 20, memUsed: 6 * gib)
        ]
        let data = try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-27T10:00:00Z", end: "2026-12-27T11:00:00Z", step: 60, points: points), period: .hour))
        XCTAssertEqual(data.cpu.map(\.segment), [0, 1])
        XCTAssertEqual(data.memory.map(\.segment), [0, 0, 0])
        XCTAssertEqual(data.memory.map(\.value), [4, 5, 6])
        XCTAssertEqual(data.swap, [])
        XCTAssertEqual(data.cpuAverage, 15)
    }

    func testAYearWithThreeDaysKeepsTheWholeYearsAxis() throws {
        let points = ["24", "26"].map { MacLoadPoint(at: "2026-12-\($0)T12:00:00Z", cpuPercent: 30) }
        let data = try XCTUnwrap(MacLoadChartData(
            history(start: "2025-12-27T12:00:00Z", end: "2026-12-27T12:00:00Z", step: 172_800, points: points), period: .year))
        XCTAssertEqual(data.end.timeIntervalSince(data.start), 365 * 86_400)
        let ticks = data.ticks(timeZone: .gmt)
        XCTAssertEqual(ticks.first?.date, data.start)
        XCTAssertEqual(ticks.last?.date, data.end)
        XCTAssertEqual(ticks.map(\.label), ["Dec", "Mar", "Jun", "Sep", "now"])
    }

    func testTickLabelsFollowThePeriod() throws {
        func labels(_ start: String, _ period: MacLoadPeriod) throws -> [String] {
            try XCTUnwrap(MacLoadChartData(history(start: start, end: "2026-12-27T12:00:00Z", step: 60, points: []),
                                           period: period)).ticks(timeZone: .gmt).map(\.label)
        }
        XCTAssertEqual(try labels("2026-12-27T11:00:00Z", .hour), ["11:00", "11:15", "11:30", "11:45", "now"])
        XCTAssertEqual(try labels("2026-12-26T12:00:00Z", .day), ["12:00", "18:00", "00:00", "06:00", "now"])
        XCTAssertEqual(try labels("2026-12-20T12:00:00Z", .week), ["Sun", "Tue", "Thu", "Fri", "now"])
    }

    /// Charts that wait for a new read end at their own time, not in "now".
    func testOldChartsEndAtTheirOwnTime() throws {
        var data = try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-27T11:00:00Z", end: "2026-12-27T12:00:00Z", step: 60, points: []), period: .hour))
        data.endsNow = false
        XCTAssertEqual(data.ticks(timeZone: .gmt).map(\.label), ["11:00", "11:15", "11:30", "11:45", "12:00"])
    }

    func testAnUnknownDiskShareIsSpokenAsADash() {
        XCTAssertEqual(Text.spokenDisk("78%"), "used, 78%")
        XCTAssertEqual(Text.spokenDisk(nil), "–")
    }

    func testDiskSpeedIsInMegabytesOnARoundScale() throws {
        let points = [MacLoadPoint(at: "2026-12-27T10:00:00Z", readPerSecond: 34_000_000, writtenPerSecond: 1_500_000)]
        let data = try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-27T10:00:00Z", end: "2026-12-27T11:00:00Z", step: 60, points: points), period: .hour))
        XCTAssertEqual(data.read.map(\.value), [34])
        XCTAssertEqual(data.written.map(\.value), [1.5])
        XCTAssertEqual(data.speedTop, 50)
    }

    /// The memory chart's top is the installed memory, unless swap goes above it.
    func testMemoryScale() throws {
        let points = [MacLoadPoint(at: "2026-12-27T10:00:00Z", memUsed: 7 * gib, swapUsed: 11 * gib)]
        let data = try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-27T10:00:00Z", end: "2026-12-27T11:00:00Z", step: 60, points: points), period: .hour))
        XCTAssertEqual(data.memoryTop(installed: 64 * gib), 64)
        XCTAssertEqual(data.memoryTop(installed: 8 * gib), 20)
        XCTAssertEqual(data.memoryTop(installed: nil), 20)
    }

    /// VoiceOver hears the lines' names and last values.
    func testChartsAreSpokenWithTheirLastValues() throws {
        let points = [
            MacLoadPoint(at: "2026-12-27T10:00:00Z", memUsed: 38 * gib, readPerSecond: 1_000_000, writtenPerSecond: 2_000_000),
            MacLoadPoint(at: "2026-12-27T10:01:00Z", memUsed: 41 * gib, swapUsed: 2 * gib, readPerSecond: 34_000_000,
                         writtenPerSecond: 1_500_000)
        ]
        let data = try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-27T10:00:00Z", end: "2026-12-27T11:00:00Z", step: 60, points: points), period: .hour))
        XCTAssertEqual(data.spokenMemory, "last used 41 GB, swap 2 GB")
        XCTAssertEqual(data.spokenSpeed, "last read 34 MB/s, write 1.5 MB/s")
        let empty = try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-27T10:00:00Z", end: "2026-12-27T11:00:00Z", step: 60, points: []), period: .hour))
        XCTAssertEqual(empty.spokenMemory, "no data")
    }

    func testAnAnswerWithoutPointsIsNoChart() {
        XCTAssertNil(MacLoadChartData(MacLoadHistory(enabled: false), period: .day))
        let empty = MacLoadChartData(
            history(start: "2026-12-27T10:00:00Z", end: "2026-12-27T11:00:00Z", step: 60, points: []), period: .hour)
        XCTAssertEqual(empty?.isEmpty, true)
    }
}

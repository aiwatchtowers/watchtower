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
        XCTAssertEqual(empty.spokenMemory, "–")
    }

    func testAnAnswerWithoutPointsIsNoChart() {
        XCTAssertNil(MacLoadChartData(MacLoadHistory(enabled: false), period: .day))
        let empty = MacLoadChartData(
            history(start: "2026-12-27T10:00:00Z", end: "2026-12-27T11:00:00Z", step: 60, points: []), period: .hour)
        XCTAssertEqual(empty?.isEmpty, true)
    }

    // MARK: - Levels and meters

    func testLevelsStartAt70And90() {
        XCTAssertEqual([0, 69, 70, 89, 90, 100].map { Text.level(percent: $0) },
                       [.normal, .normal, .warning, .warning, .critical, .critical])
        XCTAssertEqual(Text.level(percent: nil), .normal)
    }

    func testMemoryTakesTheLevelOfItsPressure() {
        XCTAssertEqual(["normal", "warning", "critical", "other", nil].map { Text.level(pressure: $0) },
                       [.normal, .warning, .critical, .normal, .normal])
    }

    func testMetersOfTheTiles() {
        var load = state()
        load.memPressure = "critical"
        XCTAssertEqual(Text.cpuMeter(load), MacLoadMeter(percent: 34, level: .normal))
        XCTAssertEqual(Text.memoryMeter(load), MacLoadMeter(percent: 64, level: .critical))
        XCTAssertEqual(Text.diskMeter(load), MacLoadMeter(percent: 78, level: .warning))
        XCTAssertEqual(Text.diskMeter(load).fill, 0.78)
    }

    func testAMetersFillStaysInsideTheMeter() {
        XCTAssertEqual(MacLoadMeter(percent: 140, level: .critical).fill, 1)
        XCTAssertEqual(MacLoadMeter(percent: -5, level: .normal).fill, 0)
    }

    /// The colour follows the number as it is shown, as on the Stream Deck.
    func testALevelFollowsTheShownPercent() {
        var load = state()
        load.cpuPercent = 69.4
        XCTAssertEqual(Text.cpuMeter(load), MacLoadMeter(percent: 69, level: .normal))
        load.cpuPercent = 69.6
        XCTAssertEqual(Text.cpuMeter(load), MacLoadMeter(percent: 70, level: .warning))
    }

    func testAMeterWithoutANumberIsEmptyAndHasNoColour() {
        var load = state()
        load.memPressure = "critical"
        load.memUsed = nil
        XCTAssertEqual(Text.memoryMeter(load), .empty)
        XCTAssertEqual(MacLoadMeter.empty.fill, 0)
        XCTAssertEqual(MacLoadMeter.empty.level, .normal)
        load = state()
        load.memTotal = 0
        load.diskTotal = 0
        XCTAssertEqual([Text.memoryMeter(load), Text.diskMeter(load), Text.cpuMeter(nil)], [.empty, .empty, .empty])
    }

    // MARK: - Tiles

    func testSecondLinesOfTheTiles() {
        var load = state()
        XCTAssertEqual(Text.memoryUsed(load), "41 of 64 GB")
        XCTAssertEqual(Text.memoryNote(load), "swap 2 GB · pressure normal")
        XCTAssertEqual(Text.diskNote(load), "78% used of 964 GB")
        load.swapUsed = 0
        XCTAssertEqual(Text.memoryNote(load), "pressure normal")
        load.swapUsed = 300 << 20
        load.memPressure = nil
        XCTAssertEqual(Text.memoryNote(load), "swap 300 MB")
        load.swapUsed = nil
        load.diskFree = nil
        XCTAssertNil(Text.memoryNote(load))
        XCTAssertNil(Text.diskNote(load))
        XCTAssertEqual(Text.memoryUsed(nil), "–")
        XCTAssertNil(Text.memoryNote(nil))
        XCTAssertNil(Text.diskNote(nil))
    }

    // MARK: - Numbers of the period

    /// Points of an hour, a minute apart, from 11:00.
    private func hour(_ points: [MacLoadPoint]) throws -> MacLoadChartData {
        try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-27T11:00:00Z", end: "2026-12-27T12:00:00Z", step: 60, points: points), period: .hour))
    }

    private func date(_ text: String) throws -> Date { try Date(text, strategy: .iso8601) }

    func testCPUAverageAndPeak() throws {
        let data = try hour([
            MacLoadPoint(at: "2026-12-27T11:00:00Z", cpuPercent: 10),
            MacLoadPoint(at: "2026-12-27T11:01:00Z", cpuPercent: 88.2),
            MacLoadPoint(at: "2026-12-27T11:02:00Z", cpuPercent: 88.2),
            MacLoadPoint(at: "2026-12-27T11:03:00Z", cpuPercent: 13.6)
        ])
        XCTAssertEqual(data.cpuPeak?.value, 88.2)
        XCTAssertEqual(data.cpuPeak?.at, try date("2026-12-27T11:01:00Z"), "the first of two equal ones")
        XCTAssertEqual(data.cpuAverageText, "average 50%")
        XCTAssertEqual(data.cpuPeakText(timeZone: .gmt), "peak 88% at 11:01")
        XCTAssertEqual(data.cpuSummary, "average 50% · peak 88%")
    }

    func testAWeeksPeakHasItsDay() throws {
        let points = [MacLoadPoint(at: "2026-12-22T14:20:00Z", cpuPercent: 88)]
        let data = try XCTUnwrap(MacLoadChartData(
            history(start: "2026-12-20T12:00:00Z", end: "2026-12-27T12:00:00Z", step: 3600, points: points), period: .week))
        XCTAssertEqual(data.cpuPeakText(timeZone: .gmt), "peak 88% on Tue 14:20")
    }

    /// A year's point averages days, so its peak is the highest `cpu_peak`.
    func testAYearsPeakIsTheBusiestMinute() throws {
        let points = [
            MacLoadPoint(at: "2026-03-12T12:00:00Z", cpuPercent: 20, cpuPeak: 97),
            MacLoadPoint(at: "2026-03-14T12:00:00Z", cpuPercent: 60, cpuPeak: 70)
        ]
        func year(_ points: [MacLoadPoint]) throws -> MacLoadChartData {
            try XCTUnwrap(MacLoadChartData(
                history(start: "2025-12-27T12:00:00Z", end: "2026-12-27T12:00:00Z", step: 172_800, points: points), period: .year))
        }
        let data = try year(points)
        XCTAssertEqual(data.cpuPeakText(timeZone: .gmt), "peak 97%", "a step of days: its start is not the peak's day")
        XCTAssertEqual(data.cpuSummary, "average 40% · peak 97%")
        let noPeaks = try year([MacLoadPoint(at: "2026-03-12T12:00:00Z", cpuPercent: 20)])
        XCTAssertNil(noPeaks.cpuPeak, "an average is not passed off as the peak")
        XCTAssertEqual(noPeaks.cpuSummary, "average 20%")
    }

    func testNoPointsHaveNoPeriodNumbers() throws {
        let data = try hour([])
        XCTAssertNil(data.cpuPeak)
        XCTAssertNil(data.cpuAverageText)
        XCTAssertNil(data.cpuPeakText(timeZone: .gmt))
        XCTAssertNil(data.cpuSummary)
        XCTAssertEqual(data.spokenCPU(timeZone: .gmt), "–")
    }

    func testTheCPUCardIsSpokenAsItsHeader() throws {
        let data = try hour([MacLoadPoint(at: "2026-12-27T11:01:00Z", cpuPercent: 88.2)])
        XCTAssertEqual(data.spokenCPU(timeZone: .gmt), "average 88%, peak 88% at 11:01")
    }

    /// Spec §4.1: the CPU tile's second line is about the picked period.
    func testTheCPUTileHasNoSecondLineWithoutThePeriodsCharts() throws {
        let data = try hour([MacLoadPoint(at: "2026-12-27T11:01:00Z", cpuPercent: 88.2)])
        XCTAssertEqual(Text.cpuNote(showsPeriods: true, historyFailed: false, charts: data), "average 88% · peak 88%")
        XCTAssertNil(Text.cpuNote(showsPeriods: true, historyFailed: false, charts: nil))
        XCTAssertNil(Text.cpuNote(showsPeriods: true, historyFailed: false, charts: try hour([])))
        XCTAssertNil(Text.cpuNote(showsPeriods: false, historyFailed: false, charts: data), "the tab shows no periods")
    }

    /// Spec §8: the charts of before may still be there.
    func testTheCPUTileHasNoSecondLineAfterAFailedRead() throws {
        let data = try hour([MacLoadPoint(at: "2026-12-27T11:01:00Z", cpuPercent: 88.2)])
        XCTAssertNil(Text.cpuNote(showsPeriods: true, historyFailed: true, charts: data))
    }

    // MARK: - Free space

    private func disk(_ usedPercents: [Double]) throws -> MacLoadChartData {
        try hour(usedPercents.enumerated().map { index, used in
            MacLoadPoint(at: String(format: "2026-12-27T11:%02d:00Z", index), diskUsedPercent: used)
        })
    }

    func testFreeSpaceIsOnAScaleThatFits() throws {
        let free = try XCTUnwrap(disk([77.9, 78.2, 78.8]).freeSpace(diskTotal: 1000 * gb))
        XCTAssertEqual(free.points.map { $0.value.rounded() }, [221, 218, 212])
        XCTAssertEqual(free.points.map(\.segment), [0, 0, 0])
        XCTAssertEqual(free.scale, 205...225, "whole steps of 5 GB, a whole number in the middle, room on the closer side")
        XCTAssertEqual(free.change, "−9 GB")
    }

    /// Data on a step or without any change still has a scale with a height.
    func testAFlatFreeSpaceHasAScale() throws {
        XCTAssertEqual(try disk([50, 50]).freeSpace(diskTotal: 400 * gb)?.scale, 199...201)
        XCTAssertEqual(try disk([100]).freeSpace(diskTotal: 400 * gb)?.scale, 0...2, "never below zero")
        XCTAssertEqual(try disk([50.1]).freeSpace(diskTotal: 1000 * gb)?.scale, 498...500)
    }

    func testTheChangeOfFreeSpace() throws {
        XCTAssertEqual(try disk([50, 60, 49.8]).freeSpace(diskTotal: 1000 * gb)?.change, "+2 GB")
        XCTAssertNil(try XCTUnwrap(disk([50, 50.09]).freeSpace(diskTotal: 1000 * gb)).change, "under 1 GB")
        XCTAssertNil(try XCTUnwrap(disk([50]).freeSpace(diskTotal: 1000 * gb)).change)
    }

    /// History is rounded to 0.1% of the disk: a single such quantum is no change.
    func testAChangeNeedsMoreThanTheRoundingOfTheHistory() throws {
        func change(_ first: Double, _ last: Double, total: Int64) throws -> String? {
            try XCTUnwrap(disk([first, last]).freeSpace(diskTotal: total * gb)).change
        }
        XCTAssertNil(try change(50, 50.1, total: 1000), "one quantum of 1 GB")
        XCTAssertEqual(try change(50, 50.2, total: 1000), "−2 GB")
        XCTAssertNil(try change(50, 50.1, total: 2000), "one quantum of 2 GB")
        XCTAssertEqual(try change(50, 50.2, total: 2000), "−4 GB")
        XCTAssertEqual(try change(16, 16.4, total: 250), "−1 GB", "1 GB, though it computes as a hair less")
        XCTAssertNil(try change(50, 50.39, total: 250), "just under 1 GB")
    }

    func testNoFreeSpaceWithoutASizeOrPoints() throws {
        XCTAssertNil(try disk([50]).freeSpace(diskTotal: nil))
        XCTAssertNil(try disk([50]).freeSpace(diskTotal: 0))
        XCTAssertNil(try disk([]).freeSpace(diskTotal: 1000 * gb))
    }

    // MARK: - Sparklines

    func testSparklines() throws {
        let data = try hour([
            MacLoadPoint(at: "2026-12-27T11:00:00Z", cpuPercent: 30, memUsed: 40 * gib, swapUsed: 90 * gib, diskUsedPercent: 50),
            MacLoadPoint(at: "2026-12-27T11:01:00Z", cpuPercent: 34, memUsed: 41 * gib, diskUsedPercent: 50)
        ])
        XCTAssertEqual(data.cpuSparkline, MacLoadSparkline(points: data.cpu, scale: 0...100))
        XCTAssertEqual(data.memorySparkline(installed: 64 * gib), MacLoadSparkline(points: data.memory, scale: 0...64))
        XCTAssertEqual(data.memorySparkline(installed: nil)?.scale, 0...50)
        let disk = try XCTUnwrap(data.diskSparkline(diskTotal: 400 * gb))
        XCTAssertEqual(disk.points.map(\.value), [200, 200])
        XCTAssertEqual(disk.scale, 199...201)
    }

    /// A filling disk's line falls, with or without its size.
    func testTheDiskSparklineIsFreeSpaceWithoutASizeToo() throws {
        let line = try XCTUnwrap(disk([50, 60]).diskSparkline(diskTotal: nil))
        XCTAssertEqual(line.points.map(\.value), [50, 40])
        XCTAssertEqual(line.scale, 0...100)
    }

    func testMemoryAboveTheInstalledGetsARoundScale() throws {
        let data = try hour([MacLoadPoint(at: "2026-12-27T11:00:00Z", memUsed: 40 * gib)])
        XCTAssertEqual(data.memorySparkline(installed: 32 * gib)?.scale, 0...50)
    }

    func testAnEmptyHourHasNoSparklines() throws {
        let data = try hour([])
        XCTAssertNil(data.cpuSparkline)
        XCTAssertNil(data.memorySparkline(installed: 64 * gib))
        XCTAssertNil(data.diskSparkline(diskTotal: 400 * gb))
        XCTAssertNil(data.diskSparkline(diskTotal: nil))
    }

    // MARK: - Card headers

    func testCardHeaders() {
        XCTAssertEqual(Text.memoryInstalled(64 * gib), "of 64 GB")
        XCTAssertNil(Text.memoryInstalled(nil))
        XCTAssertEqual(Text.diskFreeHeader(state()), "free, 212 GB")
        XCTAssertEqual(Text.diskFreeHeader(nil), "free")
        XCTAssertEqual(Text.diskUsedHeader("78%"), "used, 78%")
        XCTAssertEqual(Text.diskUsedHeader(nil), "used")
        XCTAssertEqual(Text.overTheLast(.day, "−9 GB"), "−9 GB over the last day")
    }

    func testFreeSpaceIsSpokenAsFarAsItIsKnown() {
        XCTAssertEqual(Text.spokenFreeSpace(header: "free, 212 GB", change: "−9 GB over the last day"), "free, 212 GB, −9 GB over the last day")
        XCTAssertEqual(Text.spokenFreeSpace(header: nil, change: "−9 GB over the last day"), "−9 GB over the last day")
        XCTAssertEqual(Text.spokenFreeSpace(header: nil, change: nil), "–")
    }

    /// A large disk's marks keep all their digits; the view has room for five.
    func testScaleMarks() throws {
        XCTAssertEqual(MacLoadChartData.marks(0...100, unit: "%").map(\.label), ["0%", "50%", "100%"])
        XCTAssertEqual(MacLoadChartData.marks(0...5, unit: "").map(\.label), ["0", "2.5", "5"])
        let scale = try XCTUnwrap(disk([69, 70]).freeSpace(diskTotal: 4000 * gb)).scale
        XCTAssertEqual(MacLoadChartData.marks(scale, unit: " GB").map(\.label), ["1190 GB", "1220 GB", "1250 GB"])
    }

    func testTheSpeedUnitFollowsTheHighestPoint() throws {
        func speed(read: Int64?, written: Int64?) throws -> MacLoadSpeed {
            try hour([MacLoadPoint(at: "2026-12-27T11:00:00Z", readPerSecond: read, writtenPerSecond: written)]).speed
        }
        let slow = try speed(read: 340_000, written: 1_500)
        XCTAssertEqual(slow.unit, "KB/s")
        XCTAssertEqual(slow.read.map(\.value), [340])
        XCTAssertEqual(slow.written.map(\.value), [1.5])
        XCTAssertEqual(slow.top, 500)
        let mixed = try speed(read: 1_000_000, written: 340_000)
        XCTAssertEqual(mixed.unit, "MB/s")
        XCTAssertEqual(mixed.read.map(\.value), [1])
        XCTAssertEqual(mixed.written.map(\.value), [0.34])
        XCTAssertEqual(mixed.top, 1)
        XCTAssertEqual(try speed(read: 0, written: 0).unit, "KB/s")
        XCTAssertEqual(try speed(read: nil, written: nil).unit, "MB/s")
    }

    /// VoiceOver names the unit the card shows.
    func testASlowDiskIsSpokenInKilobytes() throws {
        let data = try hour([MacLoadPoint(at: "2026-12-27T11:00:00Z", readPerSecond: 340_000, writtenPerSecond: 1_500)])
        XCTAssertEqual(data.spokenSpeed, "last read 340 KB/s, write 1.5 KB/s")
    }

    // MARK: - Under the pointer

    func testThePointerTakesThePointWhoseStepItIsIn() throws {
        let data = try hour([
            MacLoadPoint(at: "2026-12-27T11:00:00Z", cpuPercent: 30, memUsed: 40 * gib, swapUsed: 0, diskUsedPercent: 50,
                         readPerSecond: 1_000_000, writtenPerSecond: 2_000_000),
            MacLoadPoint(at: "2026-12-27T11:01:00Z", cpuPercent: 34.4, memUsed: 41 * gib, swapUsed: 2 * gib, diskUsedPercent: 47,
                         readPerSecond: 34_000_000, writtenPerSecond: 1_500_000)
        ])
        func text(_ card: MacLoadCard, _ time: String, diskTotal: Int64? = nil) throws -> String? {
            data.pointer(card, diskTotal: diskTotal, timeZone: .gmt).value(at: try date("2026-12-27T\(time)Z"))?.label
        }
        XCTAssertEqual(try text(.cpu, "11:00:00"), "11:00 · 30%")
        XCTAssertEqual(try text(.cpu, "11:00:59"), "11:00 · 30%", "a point stands at the start of its step")
        XCTAssertEqual(try text(.cpu, "11:01:00"), "11:01 · 34%")
        XCTAssertEqual(try text(.memory, "11:00:00"), "11:00 · used 40 GB")
        XCTAssertEqual(try text(.memory, "11:01:00"), "11:01 · used 41 GB, swap 2 GB")
        XCTAssertEqual(try text(.disk, "11:01:00", diskTotal: 400 * gb), "11:01 · 212 GB free")
        XCTAssertEqual(try text(.disk, "11:01:00"), "11:01 · 47% used")
        XCTAssertEqual(try text(.speed, "11:01:00"), "11:01 · read 34 MB/s, write 1.5 MB/s")
        let value = data.pointer(.cpu, diskTotal: nil, timeZone: .gmt).value(at: try date("2026-12-27T11:00:31Z"))
        XCTAssertEqual(value?.at, try date("2026-12-27T11:00:00Z"), "the rule stands on the point")
    }

    /// A year's step is about two days: its second day is not the next step.
    func testThePointerOverAYearStaysInItsStep() throws {
        let points = [
            MacLoadPoint(at: "2026-03-12T12:00:00Z", cpuPercent: 20),
            MacLoadPoint(at: "2026-03-14T12:00:00Z", cpuPercent: 60)
        ]
        let data = try XCTUnwrap(MacLoadChartData(
            history(start: "2025-12-27T12:00:00Z", end: "2026-12-27T12:00:00Z", step: 172_800, points: points), period: .year))
        let pointer = data.pointer(.cpu, diskTotal: nil, timeZone: .gmt)
        XCTAssertEqual(pointer.value(at: try date("2026-03-14T11:00:00Z"))?.label, "12 Mar · 20%")
        XCTAssertEqual(pointer.value(at: try date("2026-03-16T11:00:00Z"))?.label, "14 Mar · 60%")
        XCTAssertNil(pointer.value(at: try date("2026-03-16T12:00:00Z")), "after the last step")
    }

    /// The card is drawn again only for another point.
    func testThePointerKeepsItsTimeOnTheSamePoint() throws {
        let data = try hour(["11:00", "11:01", "11:10"].map { MacLoadPoint(at: "2026-12-27T\($0):00Z", cpuPercent: 30) })
        let pointer = data.pointer(.cpu, diskTotal: nil, timeZone: .gmt)
        let first = try date("2026-12-27T11:00:10Z")
        let second = try date("2026-12-27T11:01:10Z")
        let asleep = try date("2026-12-27T11:05:00Z")
        XCTAssertEqual(pointer.kept(nil, movedTo: first), first)
        XCTAssertEqual(pointer.kept(first, movedTo: try date("2026-12-27T11:00:50Z")), first)
        XCTAssertEqual(pointer.kept(first, movedTo: second), second)
        XCTAssertEqual(pointer.kept(second, movedTo: asleep), asleep)
        XCTAssertEqual(pointer.kept(asleep, movedTo: try date("2026-12-27T11:06:00Z")), asleep)
        XCTAssertEqual(pointer.kept(asleep, movedTo: first), first)
        XCTAssertNil(pointer.kept(first, movedTo: nil))
    }

    /// Whole GB as in the header: the history's 0.1% would show as a decimal.
    func testThePointerNamesFreeSpaceInWholeGigabytes() throws {
        let data = try disk([78.7])
        let value = data.pointer(.disk, diskTotal: 994 * gb, timeZone: .gmt).value(at: try date("2026-12-27T11:00:00Z"))
        XCTAssertEqual(value?.text, "212 GB free")
    }

    /// A line without a value at that time is left out, not carried over.
    func testThePointerLeavesOutAnAbsentLine() throws {
        let data = try hour([
            MacLoadPoint(at: "2026-12-27T11:00:00Z", readPerSecond: 1_000_000, writtenPerSecond: 2_000_000),
            MacLoadPoint(at: "2026-12-27T11:01:00Z", writtenPerSecond: 3_000_000)
        ])
        let value = data.pointer(.speed, diskTotal: nil, timeZone: .gmt).value(at: try date("2026-12-27T11:01:00Z"))
        XCTAssertEqual(value?.text, "write 3 MB/s")
    }

    func testThePointerShowsNothingInAGap() throws {
        let data = try hour(["11:00", "11:02", "11:10"].map { MacLoadPoint(at: "2026-12-27T\($0):00Z", cpuPercent: 30) })
        func at(_ time: String) throws -> Date? {
            data.pointer(.cpu, diskTotal: nil, timeZone: .gmt).value(at: try date("2026-12-27T\(time)Z"))?.at
        }
        XCTAssertNil(try at("10:59:59"), "before the first point")
        XCTAssertEqual(try at("11:00:59"), try date("2026-12-27T11:00:00Z"))
        XCTAssertNil(try at("11:01:00"), "a missing step has no value")
        XCTAssertNil(try at("11:03:00"))
        XCTAssertNil(try at("11:09:59"), "just before the point after the gap")
        XCTAssertEqual(try at("11:10:00"), try date("2026-12-27T11:10:00Z"))
        XCTAssertEqual(try at("11:10:59"), try date("2026-12-27T11:10:00Z"))
        XCTAssertNil(try at("11:11:00"), "after the last step")
    }

    func testThePointerShowsNothingWithoutPoints() throws {
        let data = try hour([])
        for card in [MacLoadCard.cpu, .memory, .disk, .speed] {
            XCTAssertNil(data.pointer(card, diskTotal: 400 * gb, timeZone: .gmt).value(at: try date("2026-12-27T11:00:00Z")))
        }
    }

    // MARK: - The bottom bar

    func testTheBarLine() throws {
        let line = try XCTUnwrap(Text.barLine(saved: true, bar: true, live: .answered(state())))
        XCTAssertEqual(line.items.map(\.caption), ["CPU", "RAM", "SSD"])
        XCTAssertEqual(line.items.map(\.text), ["34%", "64%", "78%"])
        XCTAssertEqual(line.items.map(\.meter.percent), [34, 64, 78])
        XCTAssertEqual(line.items.map(\.meter.level), [.normal, .normal, .warning])
        XCTAssertEqual(line.spoken, "This Mac's load: CPU 34%, memory 64%, disk 78% used")
    }

    func testTheBarLineIsHiddenByEitherSwitchOrTheDaemon() {
        XCTAssertNil(Text.barLine(saved: false, bar: true, live: .answered(state())))
        XCTAssertNil(Text.barLine(saved: true, bar: false, live: .answered(state())))
        XCTAssertNil(Text.barLine(saved: false, bar: true, live: .waiting))
        XCTAssertNil(Text.barLine(saved: true, bar: true, live: .answered(MacLoadState(enabled: false))))
    }

    /// The group stays while there are no numbers, so the bar does not jump.
    func testTheBarLineWithoutNumbersIsDashes() throws {
        for live in [MacLoadLive.waiting, .noAnswer, .answered(MacLoadState(enabled: true))] {
            let line = try XCTUnwrap(Text.barLine(saved: true, bar: true, live: live))
            XCTAssertEqual(line.items.map(\.text), ["–", "–", "–"])
            XCTAssertEqual(line.items.map(\.meter), [.empty, .empty, .empty])
            XCTAssertEqual(line.spoken, "This Mac's load: CPU –, memory –, disk –")
        }
    }

    func testAnAbsentNumberIsADashInItsOwnItemOnly() throws {
        var load = state()
        load.memUsed = nil
        let line = try XCTUnwrap(Text.barLine(saved: true, bar: true, live: .answered(load)))
        XCTAssertEqual(line.items.map(\.text), ["34%", "–", "78%"])
        XCTAssertEqual(line.spoken, "This Mac's load: CPU 34%, memory –, disk 78% used")
    }

    /// The bar is drawn again only for another whole number or level.
    func testTheSameWholeNumbersAreTheSameLine() {
        func line(_ change: (inout MacLoadState) -> Void) -> MacLoadBarLine? {
            var load = state()
            change(&load)
            return Text.barLine(saved: true, bar: true, live: .answered(load))
        }
        let first = line { _ in }
        XCTAssertEqual(first, line {
            $0.at = "2026-12-27T10:00:05Z"
            $0.cpuPercent = 33.6
            $0.memUsed = 41 * gib + 1000
            $0.swapUsed = 5 * gib
            $0.diskFree = 212 * gb - 1000
        })
        XCTAssertNotEqual(first, line { $0.cpuPercent = 35 })
        XCTAssertNotEqual(first, line { $0.memPressure = "warning" })
    }

    // MARK: - The tray popup

    func testTrayColumns() {
        let columns = Text.trayColumns(state())
        XCTAssertEqual(columns.map(\.caption), ["CPU", "RAM", "SSD"])
        XCTAssertEqual(columns.map(\.value), ["34%", "41 of 64 GB", "212 GB free"])
        XCTAssertEqual(columns.map(\.detail), [nil, "swap 2 GB", nil])
        XCTAssertEqual(columns.map(\.meter.percent), [34, 64, 78])
        XCTAssertEqual(columns.map(\.meter.level), [.normal, .normal, .warning])
        XCTAssertEqual(columns.map(\.spoken), [Text.trayCPU(state()), Text.trayMemory(state()), "SSD 212 GB free"])
    }

    func testTrayColumnsWithoutNumbers() {
        var load = state()
        load.swapUsed = 0
        load.diskFree = nil
        let columns = Text.trayColumns(load)
        XCTAssertEqual(columns.map(\.detail), [nil, nil, nil])
        XCTAssertEqual(columns.map(\.value), ["34%", "41 of 64 GB", "–"])
        XCTAssertEqual(columns.map(\.meter.percent), [34, 64, nil])
    }
}

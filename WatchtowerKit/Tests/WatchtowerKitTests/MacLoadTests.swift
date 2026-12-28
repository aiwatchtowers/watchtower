import WatchtowerE2ETesting
import WatchtowerInterface
import WatchtowerSync
import XCTest
@testable import WatchtowerKit

/// The Mac's load on the phone (mac load spec §5): the records as the hub publishes them (its own golden payloads, so Go
/// and Swift cannot drift apart), the texts and the chart lines.
final class MacLoadTests: XCTestCase {
    private typealias Text = MacLoadPresentation
    private static let testdata = URL(fileURLWithPath: #filePath)
        .appendingPathComponent("../../../../internal/hub/slices/sources/testdata")
        .standardizedFileURL
    private let gib: Int64 = 1 << 30
    private let taken = Date(timeIntervalSince1970: 1_798_365_600) // 2026-12-27T10:00:00Z

    private func golden(_ name: String) throws -> Data {
        try Data(contentsOf: Self.testdata.appendingPathComponent("mac_load_\(name).json"))
    }

    private func object(_ name: String) throws -> [String: Any] {
        try XCTUnwrap(JSONSerialization.jsonObject(with: golden(name)) as? [String: Any])
    }

    /// The snapshot a phone reads after the hub published `payloads` (by record id).
    private func snapshot(_ payloads: [String: Data]) async throws -> MacLoadSnapshot {
        let keys = try TestE2E.phoneStore()
        let inner = InMemoryCloudTransport()
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener(store: keys))
        let records = payloads.sorted { $0.key < $1.key }.map { id, payload in
            CloudRecordFactory.record(for: SliceRecord(kind: .macLoad, id: id, modifiedAt: taken, payload: payload))
        }
        try await TestE2E.hubTransport(inner: inner).save(records)
        _ = try await ReplicaHydrator(transport: inner, store: store).hydrateOnce()
        return try await store.reader.read { db in try MacLoadSnapshot.read(from: db, store: store) }
    }

    private func chart(
        _ points: [MacLoadPoint],
        start: String = "2026-12-27T09:00:00Z",
        end: String = "2026-12-27T10:00:00Z",
        period: MacLoadPeriod = .hour
    ) throws -> MacLoadChart {
        try XCTUnwrap(MacLoadChart(MacLoadHistory(enabled: true, start: start, end: end, stepSeconds: 60, points: points), period: period))
    }

    // MARK: - The hub's records

    func testTheHubsOwnRecordsAreRead() async throws {
        let read = try await snapshot([
            "now": golden("now"), "history-hour": golden("history_hour"), "history-year": golden("history_year")
        ])
        XCTAssertEqual(read.skippedRecords, 0)
        XCTAssertEqual(Text.cpu(read.now), "34%")
        XCTAssertEqual(Text.memory(read.now), "41/64 GB")
        XCTAssertEqual(Text.disk(read.now), "228 GB")
        XCTAssertEqual(read.takenAt(.week), taken)

        XCTAssertEqual(Set(read.charts.keys), [.hour, .year])
        let hour = try XCTUnwrap(read.charts[.hour])
        XCTAssertEqual(hour.end.timeIntervalSince(hour.start), 3_600)
        XCTAssertEqual(hour.cpu.map(\.value), [20, 90])
        XCTAssertEqual(hour.memory.map(\.value), [41, 41, 16])
        XCTAssertEqual(hour.memory.map(\.segment), [0, 0, 1], "half an hour without samples is a gap")
        XCTAssertEqual(hour.swap.map(\.value), [0, 0])
        XCTAssertEqual(read.charts[.year]?.cpu.map(\.value), [55])
    }

    func testAnUnknownFieldIsReadAndAMissingNumberIsADash() async throws {
        var now = try object("now")
        now["fan_rpm"] = 1_200
        now["cpu_percent"] = nil
        now["mem_total"] = nil
        now["disk_free"] = nil
        var hour = try object("history_hour")
        hour["zoom"] = ["level": 2]
        let read = try await snapshot([
            "now": JSONSerialization.data(withJSONObject: now), "history-hour": JSONSerialization.data(withJSONObject: hour)
        ])
        XCTAssertEqual(read.skippedRecords, 0)
        XCTAssertNotNil(read.now)
        XCTAssertNotNil(read.charts[.hour])
        XCTAssertEqual([Text.cpu(read.now), Text.memory(read.now), Text.disk(read.now)], ["–", "–", "–"])
        XCTAssertEqual([Text.cpu(nil), Text.memory(nil), Text.disk(nil)], ["–", "–", "–"])
    }

    func testARecordThatDoesNotDecodeIsCountedAndTheOthersStay() async throws {
        let read = try await snapshot(["now": golden("now"), "history-day": Data("[]".utf8)])
        XCTAssertEqual(read.skippedRecords, 1)
        XCTAssertNotNil(read.now)
        XCTAssertTrue(read.charts.isEmpty)
    }

    func testNoRecordsReadAsNothing() async throws {
        let read = try await snapshot([:])
        XCTAssertEqual(read, MacLoadSnapshot())
        XCTAssertNil(read.takenAt(.day))
    }

    func testTheRequestIsAsTheHubReadsIt() throws {
        XCTAssertEqual(MacLoadRequestParams.actionKind.rawValue, "mac_load_request")
        XCTAssertEqual(try MacLoadPeriod.allCases.map { try MacLoadRequestParams(period: $0).wireParams() },
                       ["hour", "day", "week", "year"].map { ["period": .string($0)] })
    }

    // MARK: - When the numbers were taken

    private func status(_ seconds: TimeInterval?, notAnswering: Bool = false) -> String {
        Text.status(takenAt: seconds.map { taken.addingTimeInterval(-$0) }, now: taken, notAnswering: notAnswering)
    }

    func testTheStatusLine() {
        XCTAssertEqual(status(0), "Updated just now")
        XCTAssertEqual(status(59), "Updated just now")
        XCTAssertEqual(status(60), "Updated 1 min ago")
        XCTAssertEqual(status(14 * 60), "Updated 14 min ago")
        XCTAssertEqual(status(14 * 60, notAnswering: true), "Updated 14 min ago. Your Mac is not answering.")
        XCTAssertEqual(status(3 * 3_600), "Updated 3 h ago")
        XCTAssertEqual(status(2 * 86_400), "Updated 2 d ago")
        XCTAssertEqual(status(nil), "Waiting for your Mac…")
        XCTAssertEqual(status(nil, notAnswering: true), "Waiting for your Mac…")
    }

    func testAPhoneClockBehindTheMacsShowsNoNegativeAge() {
        XCTAssertEqual(status(-20), "Updated just now")
        XCTAssertEqual(status(-600), "Updated just now")
    }

    /// The status line tells the age of the live numbers. A chart kept from an earlier look says itself when it ends.
    func testAnOldChartEndsWithItsOwnTime() throws {
        let numbers = taken.addingTimeInterval(90)
        var read = MacLoadSnapshot(now: MacLoadState(enabled: true, at: "2026-12-27T10:01:30Z"))
        read.charts[.week] = try chart([], start: "2026-12-17T10:00:00Z", end: "2026-12-24T10:00:00Z", period: .week)
        XCTAssertEqual(read.takenAt(.week), numbers)
        XCTAssertNil(MacLoadSnapshot().takenAt(.day))

        func end(_ end: String, numbersAt: Date?) throws -> String? {
            try chart([], start: "2026-12-20T10:00:00Z", end: end, period: .week).ticks(numbersAt: numbersAt, calendar: gmt).last?.label
        }
        XCTAssertEqual(try end("2026-12-27T10:00:00Z", numbersAt: numbers), "now")
        XCTAssertEqual(try end("2026-12-27T09:58:30Z", numbersAt: numbers), "now", "3 minutes")
        XCTAssertEqual(try end("2026-12-27T09:58:29Z", numbersAt: numbers), "09:58")
        XCTAssertEqual(try end("2026-12-24T10:00:00Z", numbersAt: numbers), "Dec 24", "another day")
    }

    // MARK: - Charts

    func testAMissingStepOrValueSplitsOnlyItsOwnLine() throws {
        let data = try chart([
            MacLoadPoint(at: "2026-12-27T09:00:00Z", cpuPercent: 10, memUsed: 4 * gib),
            MacLoadPoint(at: "2026-12-27T09:01:00Z", memUsed: 5 * gib),
            MacLoadPoint(at: "2026-12-27T09:02:00Z", cpuPercent: 20, memUsed: 6 * gib),
            MacLoadPoint(at: "2026-12-27T09:04:00Z", cpuPercent: 30, memUsed: 7 * gib)
        ])
        XCTAssertEqual(data.cpu.map(\.segment), [0, 1, 2])
        XCTAssertEqual(data.memory.map(\.segment), [0, 0, 0, 1])
        XCTAssertEqual(data.swap, [])
        XCTAssertEqual(data.cpuAverage, 20)
    }

    func testTheScales() throws {
        let data = try chart([MacLoadPoint(
            at: "2026-12-27T09:00:00Z", memUsed: 7 * gib, swapUsed: 11 * gib, readPerSecond: 34_000_000, writtenPerSecond: 1_500_000)])
        XCTAssertEqual(data.memoryTop(installed: 64 * gib), 64)
        XCTAssertEqual(data.memoryTop(installed: 8 * gib), 20, "swap above the installed memory")
        XCTAssertEqual(data.memoryTop(installed: nil), 20)
        XCTAssertEqual(data.read.map(\.value), [34])
        XCTAssertEqual(data.written.map(\.value), [1.5])
        XCTAssertEqual(data.speedTop, 50)
        XCTAssertEqual(try chart([]).speedTop, 1)
    }

    private var gmt: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }

    private func labels(_ start: String, _ end: String, _ period: MacLoadPeriod, _ calendar: Calendar? = nil) throws -> [String] {
        try chart([], start: start, end: end, period: period).ticks(numbersAt: nil, calendar: calendar ?? gmt).map(\.label)
    }

    /// Round times, none so near an end that its label would run into "now" or out of the card.
    func testTheTimesUnderTheCharts() throws {
        XCTAssertEqual(try labels("2026-12-27T11:08:00Z", "2026-12-27T12:08:00Z", .hour), ["11:15", "11:30", "11:45", "now"])
        XCTAssertEqual(try labels("2026-12-26T12:08:00Z", "2026-12-27T12:08:00Z", .day), ["18:00", "00:00", "06:00", "now"])
        XCTAssertEqual(try labels("2026-12-26T16:00:00Z", "2026-12-27T16:00:00Z", .day), ["18:00", "00:00", "06:00", "12:00", "now"])
        XCTAssertEqual(try labels("2026-12-20T12:08:00Z", "2026-12-27T12:08:00Z", .week), ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "now"])
        XCTAssertEqual(try labels("2025-12-27T12:08:00Z", "2026-12-27T12:08:00Z", .year), ["Apr", "Jul", "Oct", "now"])
        let ticks = try chart([], start: "2026-12-26T12:08:00Z", end: "2026-12-27T12:08:00Z", period: .day).ticks(numbersAt: nil, calendar: gmt)
        XCTAssertEqual(ticks.first?.date, MacLoadChart.date("2026-12-26T18:00:00Z"))
        XCTAssertEqual(ticks.last?.date, MacLoadChart.date("2026-12-27T12:08:00Z"))
    }

    /// Charts without live numbers: the section is as old as the chart on screen, or as the newest one there is.
    func testWithoutLiveNumbersTheChartTellsTheAge() throws {
        var read = MacLoadSnapshot()
        read.charts[.day] = try chart([], end: "2026-12-27T09:46:00Z", period: .day)
        read.charts[.week] = try chart([], start: "2026-12-17T10:00:00Z", end: "2026-12-24T10:00:00Z", period: .week)
        XCTAssertEqual(Text.status(takenAt: read.takenAt(.day), now: taken, notAnswering: false), "Updated 14 min ago")
        XCTAssertEqual(Text.status(takenAt: read.takenAt(.week), now: taken, notAnswering: true), "Updated 3 d ago. Your Mac is not answering.")
        XCTAssertEqual(read.takenAt(.year), MacLoadChart.date("2026-12-27T09:46:00Z"), "no chart of this period yet")
    }

    /// Large text: a label is a larger part of the axis. None passes the start or runs into its neighbour or the end.
    func testWideLabelsKeepTheirDistance() throws {
        let data = try chart([], start: "2026-12-26T16:00:00Z", end: "2026-12-27T16:00:00Z", period: .day)
        func labels(_ share: Double) -> [String] {
            data.ticks(numbersAt: nil, labelShare: share, calendar: gmt).map(\.label)
        }
        XCTAssertEqual(labels(0.108), ["18:00", "00:00", "06:00", "12:00", "now"])
        XCTAssertEqual(labels(0.2), ["00:00", "06:00", "now"], "18:00 is at 8% of the axis, 12:00 at 83%")
        XCTAssertEqual(labels(0.22), ["00:00", "now"], "06:00 is too near 00:00")
        XCTAssertEqual(labels(0.7), ["now"])
    }

    /// The night the clocks change is an hour shorter: the hours stay round.
    func testTheHoursStayRoundWhenTheClocksChange() throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = try XCTUnwrap(TimeZone(identifier: "America/New_York"))
        XCTAssertEqual(try labels("2026-03-07T21:00:00Z", "2026-03-08T21:00:00Z", .day, calendar), ["18:00", "00:00", "06:00", "12:00", "now"])
    }

    func testTheSpokenChartNamesItsHighestValues() throws {
        let data = try chart([
            MacLoadPoint(at: "2026-12-27T09:00:00Z", cpuPercent: 10, memUsed: 44 * gib, readPerSecond: 1_500_000),
            MacLoadPoint(at: "2026-12-27T09:01:00Z", cpuPercent: 52, memUsed: 40 * gib)
        ])
        XCTAssertEqual(Text.spoken("CPU", note: "average 31%", highest: [("", data.cpu)], unit: "%", period: .hour),
                       "CPU, average 31%, highest 52%, over the last hour")
        XCTAssertEqual(Text.spoken("Memory", highest: [("used", data.memory), ("swap", data.swap)], unit: " GB", period: .hour),
                       "Memory, highest used 44 GB, over the last hour", "no swap was read")
        XCTAssertEqual(Text.spoken("Disk speed", highest: [("read", data.read)], unit: " MB/s", period: .hour),
                       "Disk speed, highest read 1.5 MB/s, over the last hour")
    }

    func testTheDiskNoteTakesTheUsedShare() {
        XCTAssertEqual(Text.diskNote(MacLoadState(enabled: true, diskFree: 22, diskTotal: 100)), "used, 78%")
        XCTAssertEqual(Text.diskNote(MacLoadState(enabled: true, diskFree: 22)), "used")
        XCTAssertEqual(Text.diskNote(nil), "used")
    }

    /// Just turned on: no chart has a point yet. An hour without samples in a history that has some is only empty.
    func testHistoryStartsNowOnlyWithoutAnySample() throws {
        var read = MacLoadSnapshot()
        XCTAssertFalse(read.historyStarts(.hour), "not read yet")
        read.charts[.hour] = try chart([])
        XCTAssertTrue(read.historyStarts(.hour))
        read.charts[.day] = try chart([MacLoadPoint(at: "2026-12-27T09:00:00Z", cpuPercent: 1)], period: .day)
        XCTAssertFalse(read.historyStarts(.hour))
        XCTAssertFalse(read.historyStarts(.day))
    }
}

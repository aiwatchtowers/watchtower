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
        XCTAssertEqual(read.takenAt(.hour), taken)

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

    /// The charts come once a minute, the numbers every few seconds: a chart that is only that much behind does not age
    /// the section, one kept from an earlier look does.
    func testAnOldChartAgesTheSection() throws {
        var read = MacLoadSnapshot(now: MacLoadState(enabled: true, at: "2026-12-27T10:01:30Z"))
        read.charts[.hour] = try chart([])
        XCTAssertEqual(read.takenAt(.hour), taken.addingTimeInterval(90))
        XCTAssertEqual(read.takenAt(.week), taken.addingTimeInterval(90))
        read.charts[.week] = try chart([], start: "2026-12-17T10:00:00Z", end: "2026-12-24T10:00:00Z", period: .week)
        XCTAssertEqual(read.takenAt(.week), taken.addingTimeInterval(-3 * 86_400))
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

    func testTheTimesUnderTheCharts() throws {
        func labels(_ start: String, _ period: MacLoadPeriod) throws -> [String] {
            try chart([], start: start, end: "2026-12-27T12:00:00Z", period: period).ticks(timeZone: .gmt).map(\.label)
        }
        XCTAssertEqual(try labels("2026-12-27T11:00:00Z", .hour), ["11:00", "11:15", "11:30", "11:45", "now"])
        XCTAssertEqual(try labels("2026-12-26T12:00:00Z", .day), ["12:00", "18:00", "00:00", "06:00", "now"])
        XCTAssertEqual(try labels("2026-12-20T12:00:00Z", .week), ["Sun", "Tue", "Thu", "Fri", "now"])
        XCTAssertEqual(try labels("2025-12-27T12:00:00Z", .year), ["Dec", "Mar", "Jun", "Sep", "now"])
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

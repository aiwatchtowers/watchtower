import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Settings → Diagnostics (relay client Phase 4 Task 15, mockup S37–S40, S48): the timings' numbers and copy.
@MainActor
final class LatencyDiagnosticsModelTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    private struct Boom: Error {}

    /// 214 samples whose sorted results give p50 310 / p90 700 and answers 120 / 300 (nearest rank).
    private func mockupSamples(_ transport: TransportKind) -> [LatencySample] {
        (0..<214).map { index in
            let (answer, result) = index < 107 ? (120, 310) : index < 193 ? (300, 700) : (500, 900)
            return LatencySample(at: now, transport: transport, answerMs: answer, resultMs: result)
        }
    }

    private enum Query { case samples, confirm, wake }

    private func source(
        _ samples: [LatencySample] = [],
        confirm: [ConfirmSample] = [],
        wake: [WakeSample] = [],
        ordered: Bool = true,
        fails: Query? = nil
    ) -> LatencyHubSource {
        LatencyHubSource(
            samples: { _ in if fails == .samples { throw Boom() } else { return samples } },
            confirm: { _ in if fails == .confirm { throw Boom() } else { return confirm } },
            wake: { _ in if fails == .wake { throw Boom() } else { return wake } },
            ordered: { ordered }
        )
    }

    private func confirms(_ kind: String, _ transport: TransportKind, _ times: [Int]) -> [ConfirmSample] {
        times.map { ConfirmSample(at: now, transport: transport, kind: kind, confirmMs: $0) }
    }

    private func wakes(_ transport: TransportKind, _ times: [Int]) -> [WakeSample] {
        times.map { WakeSample(at: now, transport: transport, wakeMs: $0) }
    }

    private func reader(_ sources: [LatencyHubSource]) -> LatencyDiagnosticsReader {
        LatencyDiagnosticsReader(sources: { sources }, now: { self.now })
    }

    func testRowsForRelayAndICloud() {
        let rows = LatencyDiagnosticsModel.rows(mockupSamples(.cloudKit) + mockupSamples(.relay))
        XCTAssertEqual(rows, [
            .init(title: "Relay", count: "214 actions", result: "p50 0.31 s · p90 0.7 s", answer: "Tower's answer: p50 0.12 s · p90 0.3 s"),
            .init(title: "iCloud", count: "214 actions", result: "p50 0.31 s · p90 0.7 s", answer: "Tower's answer: p50 0.12 s · p90 0.3 s")
        ])
    }

    func testNearestRankPercentiles() {
        let ten = Array(1...10)
        XCTAssertEqual(LatencyDiagnosticsModel.percentile(ten, 50), 5)
        XCTAssertEqual(LatencyDiagnosticsModel.percentile(ten, 90), 9)
        XCTAssertEqual(LatencyDiagnosticsModel.percentile([7], 50), 7)
        XCTAssertEqual(LatencyDiagnosticsModel.percentile([7], 90), 7)
        XCTAssertEqual(LatencyDiagnosticsModel.percentile([1, 2], 50), 1)
        XCTAssertEqual(LatencyDiagnosticsModel.percentile([1, 2], 90), 2)
    }

    func testSecondsFormat() {
        let table: [(Int, String)] = [
            (0, "0"), (5, "0.01"), (120, "0.12"), (300, "0.3"), (310, "0.31"), (700, "0.7"), (994, "0.99"),
            (995, "1.0"), (999, "1.0"), (1000, "1.0"), (1049, "1.0"), (6800, "6.8"), (9949, "9.9"), (9950, "10"),
            (10_000, "10"), (22_400, "22"), (22_500, "23")
        ]
        for (ms, text) in table {
            XCTAssertEqual(LatencyDiagnosticsModel.seconds(ms), text, "\(ms) ms")
        }
    }

    func testOneActionIsSingular() {
        let rows = LatencyDiagnosticsModel.rows([LatencySample(at: now, transport: .relay, answerMs: 100, resultMs: 200)])
        XCTAssertEqual(rows.map(\.count), ["1 action"])
        XCTAssertEqual(rows.first?.result, "p50 0.2 s · p90 0.2 s")
    }

    func testATransportWithNoSamplesHasNoRow() {
        let rows = LatencyDiagnosticsModel.rows(mockupSamples(.cloudKit))
        XCTAssertEqual(rows.map(\.title), ["iCloud"])
        XCTAssertEqual(LatencyDiagnosticsModel.rows([]), [])
    }

    func testEmptyLoadingAndFailedCopy() {
        XCTAssertEqual(LatencyDiagnosticsModel.header, "Action → result on screen · 7 days")
        XCTAssertEqual(LatencyDiagnosticsModel.footer, "Measured on this iPhone only. Nothing is sent anywhere.")
        XCTAssertEqual(LatencyDiagnosticsModel.emptyText, "No timings yet. They appear after your first action.")
        XCTAssertEqual(LatencyDiagnosticsModel.needsMacUpdateText, "Timings need an updated Watchtower on your tower.")
        XCTAssertEqual(LatencyDiagnosticsModel.failedText, "Couldn't read the timings.")
        XCTAssertEqual(LatencyDiagnosticsModel.loadingText, "Reading timings…")
        XCTAssertEqual(LatencyDiagnosticsModel.retryTitle, "Retry")
        XCTAssertEqual(reader([source()]).state, .loading, "before the first read")
    }

    func testNoOrderedHubSaysToUpdateTheMac() async {
        let legacy = reader([source(ordered: false), source(ordered: false)])
        await legacy.load()
        XCTAssertEqual(legacy.state, .needsMacUpdate)
        let mixed = reader([source(ordered: false), source(ordered: true)])
        await mixed.load()
        XCTAssertEqual(mixed.state, .empty, "one hub on the ordered path: timings will come")
        let timed = reader([source(mockupSamples(.cloudKit), ordered: false)])
        await timed.load()
        XCTAssertEqual(timed.state, .rows(LatencyDiagnosticsModel.rows(mockupSamples(.cloudKit)), confirm: [], wake: []), "samples win")
    }

    func testOneFailedReplicaFailsTheRead() async {
        for query in [Query.samples, .confirm, .wake] {
            let model = reader([source(mockupSamples(.cloudKit)), source(fails: query)])
            await model.load()
            XCTAssertEqual(model.state, .failed, "\(query)")
        }
    }

    func testRetryReadsAgain() async {
        let flaky = FlakySource()
        let model = reader([
            LatencyHubSource(samples: { _ in try flaky.read() }, confirm: { _ in [] }, wake: { _ in [] }, ordered: { true })
        ])
        await model.load()
        XCTAssertEqual(model.state, .failed)
        await model.load()
        XCTAssertEqual(model.state, .empty)
        XCTAssertEqual(flaky.calls, 2)
    }

    func testHubsAreMerged() async {
        let relay = mockupSamples(.relay)
        let cloud = Array(mockupSamples(.cloudKit).prefix(3))
        let model = reader([source(relay), source(cloud)])
        await model.load()
        XCTAssertEqual(model.state, .rows(LatencyDiagnosticsModel.rows(relay + cloud), confirm: [], wake: []))
        guard case let .rows(rows, _, _) = model.state else { return XCTFail("rows") }
        XCTAssertEqual(rows.map(\.count), ["214 actions", "3 actions"])
    }

    func testTheWindowIsSevenDays() async {
        let seen = SinceBox()
        let model = reader([
            LatencyHubSource(
                samples: { seen.since.append($0); return [] }, confirm: { seen.since.append($0); return [] },
                wake: { seen.since.append($0); return [] }, ordered: { true })
        ])
        await model.load()
        XCTAssertEqual(seen.since, Array(repeating: now.addingTimeInterval(-604_800), count: 3), "all three queries")
    }

    // MARK: - Tap → shown, return → data read (#4099, docs/design/mockups/session-speed-metrics)

    func testTheNewCardsHeaders() {
        XCTAssertEqual(LatencyDiagnosticsModel.confirmHeader, "Tap → shown on this iPhone · 7 days")
        XCTAssertEqual(LatencyDiagnosticsModel.wakeHeader, "Return to the app → data read · 7 days")
    }

    func testConfirmRowsKeepTheMockupsOrder() {
        let kinds = ["automation_run", "ask_answer", "board_comment_add", "session_chat_request", "session_input", "session_start"]
        let rows = LatencyDiagnosticsModel.confirmRows(kinds.flatMap { confirms($0, .relay, [100, 200]) })
        XCTAssertEqual(rows.map(\.title), [
            "Start a session", "Send to a session", "Open a session chat", "Board change", "Answer an ask", "Run an automation"
        ])
        XCTAssertEqual(rows.map(\.count), Array(repeating: "2 actions", count: 6))
        XCTAssertEqual(LatencyDiagnosticsModel.confirmRows([]), [])
    }

    func testTheFiveBoardKindsAreOneRow() {
        let kinds = [
            "board_target_status", "board_target_priority", "board_comment_add", "board_comment_reply", "board_target_create"
        ]
        let samples = kinds.enumerated().flatMap { confirms($1, .relay, [($0 + 1) * 100]) }
        XCTAssertEqual(LatencyDiagnosticsModel.confirmRows(samples), [
            .init(title: "Board change", count: "5 actions", lines: ["Relay: p50 0.3 s · p90 0.5 s"])
        ])
    }

    func testAnUnknownConfirmKindIsHidden() {
        XCTAssertEqual(LatencyDiagnosticsModel.confirmRows(confirms("future_kind", .relay, [100]) + confirms("session_stop", .relay, [100])), [])
    }

    func testOneConfirmAndOneReturnAreSingular() {
        XCTAssertEqual(LatencyDiagnosticsModel.confirmRows(confirms("session_start", .relay, [100])).map(\.count), ["1 action"])
        XCTAssertEqual(LatencyDiagnosticsModel.wakeRows(wakes(.relay, [100])).map(\.count), ["1 return"])
    }

    func testTheNewRowsPutRelayBeforeICloud() {
        let tens = (1...10).map { $0 * 100 }
        XCTAssertEqual(
            LatencyDiagnosticsModel.confirmRows(confirms("session_start", .cloudKit, tens.map { $0 * 10 }) + confirms("session_start", .relay, tens)),
            [.init(title: "Start a session", count: "20 actions", lines: ["Relay: p50 0.5 s · p90 0.9 s", "iCloud: p50 5.0 s · p90 9.0 s"])]
        )
        XCTAssertEqual(LatencyDiagnosticsModel.wakeRows(wakes(.cloudKit, tens.map { $0 * 10 }) + wakes(.relay, tens)), [
            .init(title: "Relay", count: "10 returns", line: "p50 0.5 s · p90 0.9 s"),
            .init(title: "iCloud", count: "10 returns", line: "p50 5.0 s · p90 9.0 s")
        ])
    }

    func testICloudOnlySamplesNeverSayRelay() {
        let confirm = LatencyDiagnosticsModel.confirmRows(confirms("session_input", .cloudKit, [100]) + confirms("ask_answer", .cloudKit, [200]))
        let wake = LatencyDiagnosticsModel.wakeRows(wakes(.cloudKit, [300]))
        XCTAssertEqual(confirm.map(\.lines), [["iCloud: p50 0.1 s · p90 0.1 s"], ["iCloud: p50 0.2 s · p90 0.2 s"]])
        XCTAssertEqual(wake.map(\.title), ["iCloud"])
        let texts = confirm.flatMap { [$0.title, $0.count] + $0.lines } + wake.flatMap { [$0.title, $0.count, $0.line] }
        XCTAssertFalse(texts.contains { $0.localizedCaseInsensitiveContains("relay") }, "\(texts)")
    }

    func testConfirmAndWakeAloneLeaveThePageEmpty() async {
        let model = reader([source(confirm: confirms("session_start", .relay, [100]), wake: wakes(.relay, [100]))])
        await model.load()
        XCTAssertEqual(model.state, .empty)
    }

    func testEveryHubsConfirmAndWakeSamplesAreMerged() async {
        let answers = mockupSamples(.relay)
        let model = reader([
            source(answers, confirm: confirms("session_start", .relay, [100]), wake: wakes(.relay, [200])),
            source(confirm: confirms("session_start", .relay, [900]) + confirms("ask_answer", .cloudKit, [300]), wake: wakes(.relay, [800]))
        ])
        await model.load()
        XCTAssertEqual(model.state, .rows(
            LatencyDiagnosticsModel.rows(answers),
            confirm: [
                .init(title: "Start a session", count: "2 actions", lines: ["Relay: p50 0.1 s · p90 0.9 s"]),
                .init(title: "Answer an ask", count: "1 action", lines: ["iCloud: p50 0.3 s · p90 0.3 s"])
            ],
            wake: [.init(title: "Relay", count: "2 returns", line: "p50 0.2 s · p90 0.8 s")]
        ))
    }

    func testTheFooterSitsUnderTheLastCardShown() {
        let confirm = LatencyDiagnosticsModel.confirmRows(confirms("session_start", .relay, [100]))
        let wake = LatencyDiagnosticsModel.wakeRows(wakes(.relay, [100]))
        XCTAssertEqual(LatencyDiagnosticsModel.footerPlace(confirm: [], wake: []), .answers)
        XCTAssertEqual(LatencyDiagnosticsModel.footerPlace(confirm: confirm, wake: []), .confirm)
        XCTAssertEqual(LatencyDiagnosticsModel.footerPlace(confirm: confirm, wake: wake), .wake)
        XCTAssertEqual(LatencyDiagnosticsModel.footerPlace(confirm: [], wake: wake), .wake)
    }

    func testTonesAreDeclared() {
        let rows = LatencyDiagnosticsModel(state: .rows(LatencyDiagnosticsModel.rows(mockupSamples(.relay)), confirm: [], wake: []))
        XCTAssertTrue(rows.toneUses.contains { $0.element == "diagnostics rows" && $0.tone == .secondary })
        XCTAssertTrue(LatencyDiagnosticsModel(state: .failed).toneUses.contains { $0.element == "diagnostics line" && $0.tone == .red })
        for state: LatencyDiagnosticsModel.State in [.loading, .empty, .needsMacUpdate, .failed, rows.state] {
            let uses = LatencyDiagnosticsModel(state: state).toneUses
            XCTAssertFalse(uses.isEmpty, "\(state)")
            XCTAssertTrue(uses.allSatisfy { $0.tone != .orange && !$0.isWaitingOrAsk }, "\(state)")
        }
    }
}

private final class FlakySource: @unchecked Sendable {
    private let lock = NSLock()
    private(set) var calls = 0
    func read() throws -> [LatencySample] {
        lock.lock(); defer { lock.unlock() }
        calls += 1
        if calls == 1 { throw NSError(domain: "test", code: 1) }
        return []
    }
}

private final class SinceBox: @unchecked Sendable {
    var since: [Date] = []
}

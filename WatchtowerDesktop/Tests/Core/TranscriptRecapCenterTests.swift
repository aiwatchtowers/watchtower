import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

@MainActor
final class TranscriptRecapCenterTests: XCTestCase {
    private let waiting = RecordingLocalState(recap: .waiting)

    private func answer(_ fields: String) -> FakeCLIRunner {
        FakeCLIRunner(stdout: Data(#"{"transcript_id":5,\#(fields)}"#.utf8))
    }

    private func refused(_ reason: String) -> FakeCLIRunner {
        answer(#""recap_ok":false,"recap_error":"\#(reason)""#)
    }

    /// Runs a retry of recording 5 to its end.
    private func retry(
        _ center: TranscriptRecapCenter, _ runner: FakeCLIRunner, hasOwnRecap: Bool = false, waits: Bool = false
    ) async {
        let before = center.ended[5, default: 0]
        center.retry(transcriptID: 5, service: TranscriptSaveService(runner: runner), hasOwnRecap: hasOwnRecap) { waits }
        await end(center, after: before)
    }

    private func end(_ center: TranscriptRecapCenter, after before: Int) async {
        for _ in 0..<200_000 where center.ended[5, default: 0] == before { await Task.yield() }
        XCTAssertEqual(center.ended[5], before + 1, "the retry ended")
    }

    private func saved(_ fields: String) throws -> TranscriptSaveResult {
        try JSONDecoder().decode(TranscriptSaveResult.self, from: Data(#"{"transcript_id":5,\#(fields)}"#.utf8))
    }

    // MARK: - Retry recap

    func testARetryThatMadeNoRecapKeepsItsReason() async {
        let center = TranscriptRecapCenter()
        await retry(center, refused("Waiting for power"))
        XCTAssertEqual(center.lastError[5], "Waiting for power")
        XCTAssertFalse(center.retrying.contains(5))

        await retry(center, answer(#""recap_ok":true,"recap_error":"""#))
        XCTAssertNil(center.lastError[5])
    }

    func testAReasonIsNeverBlank() async {
        let center = TranscriptRecapCenter()
        await retry(center, refused(""))
        XCTAssertEqual(center.lastError[5], "The recap could not be made")
    }

    func testAFailedCommandKeepsItsError() async {
        let center = TranscriptRecapCenter()
        await retry(center, FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "The local model is busy")))
        XCTAssertEqual(center.lastError[5], "The local model is busy")
        XCTAssertFalse(center.retrying.contains(5))
    }

    /// The run belongs to the center, not to the screen that started it: a
    /// screen opened meanwhile finds it, and a second press starts nothing.
    func testTheRunIsKnownUntilItEnds() async {
        let center = TranscriptRecapCenter()
        let (gate, open) = AsyncStream<Void>.makeStream()
        let runner = refused("Waiting for power")
        runner.onRun = { _ in for await _ in gate { break } }
        let service = TranscriptSaveService(runner: runner)
        center.retry(transcriptID: 5, service: service, hasOwnRecap: false) { false }
        XCTAssertTrue(center.retrying.contains(5))
        center.retry(transcriptID: 5, service: service, hasOwnRecap: false) { false }
        open.yield()
        await end(center, after: 0)
        XCTAssertFalse(center.retrying.contains(5))
        XCTAssertEqual(center.lastError[5], "Waiting for power")
        XCTAssertEqual(runner.invocations.count, 1)
    }

    // MARK: - How long a reason is true

    /// The daemon made the recap after a failed retry: the reason is history.
    func testARecapThatArrivesTakesTheReasonAlong() async {
        let center = TranscriptRecapCenter()
        await retry(center, refused("Waiting for power"))
        center.seen(transcriptID: 5, hasOwnRecap: false, state: nil, isPrivate: false)
        XCTAssertEqual(center.lastError[5], "Waiting for power", "the recap is still missing")
        center.seen(transcriptID: 5, hasOwnRecap: true, state: nil, isPrivate: false)
        XCTAssertNil(center.lastError[5])

        // A failed Re-generate: the old recap is no answer to it.
        await retry(center, refused("Waiting for power"), hasOwnRecap: true)
        center.seen(transcriptID: 5, hasOwnRecap: true, state: nil, isPrivate: false)
        XCTAssertEqual(center.lastError[5], "Waiting for power")
    }

    func testTheEndOfTheWaitTakesTheReasonAlong() async {
        let center = TranscriptRecapCenter()
        await retry(center, refused("Waiting for power"), waits: true)
        center.seen(transcriptID: 5, hasOwnRecap: false, state: waiting, isPrivate: false)
        XCTAssertEqual(center.lastError[5], "Waiting for power")
        center.seen(transcriptID: 5, hasOwnRecap: false, state: RecordingLocalState(recap: .tooLong), isPrivate: false)
        XCTAssertNil(center.lastError[5])
    }

    /// The retry itself found the meeting too long: its reason is news.
    func testARetryThatEndedTheWaitKeepsItsReason() async {
        let center = TranscriptRecapCenter()
        await retry(center, refused(LocalItemText.tooLong), waits: false)
        center.seen(transcriptID: 5, hasOwnRecap: false, state: RecordingLocalState(recap: .tooLong), isPrivate: false)
        XCTAssertEqual(center.lastError[5], LocalItemText.tooLong)
    }

    /// Private on during a run ends it; off again, the old reason is not back.
    func testAPrivateRecordingKeepsNoReason() async {
        let center = TranscriptRecapCenter()
        await retry(center, refused("recording 5 is private"), hasOwnRecap: true)
        center.seen(transcriptID: 5, hasOwnRecap: true, state: nil, isPrivate: true)
        XCTAssertNil(center.lastError[5])
    }

    // MARK: - The save

    /// The recap was made and the database refused it: "waiting" alone would hide that.
    func testASaveErrorShowsWhileTheRecapWaits() async throws {
        let center = TranscriptRecapCenter()
        center.saved(try saved(#""recap_ok":false,"recap_error":"database is locked","recap_waiting":true"#))
        XCTAssertEqual(center.error(5, state: waiting), "database is locked")
        XCTAssertNil(center.error(5, state: nil), "the daemon made the recap since")

        await retry(center, refused("Waiting for power"), waits: true)
        XCTAssertEqual(center.error(5, state: waiting), "Waiting for power")
    }

    func testAPlainWaitAndACloudFailureOfTheSaveAreNotKept() throws {
        let center = TranscriptRecapCenter()
        center.saved(try saved(#""recap_ok":false,"recap_error":"Local server isn't running","recap_waiting":true"#))
        XCTAssertNil(center.error(5, state: waiting), "the line says it")
        center.saved(try saved(#""recap_ok":false,"recap_error":"boom""#))
        XCTAssertNil(center.error(5, state: waiting))
    }

    /// The chapters' own error, unless the recap's holds them up too.
    func testTheChaptersErrorBesideTheirWait() throws {
        let made = #""recap_ok":true,"recap_error":"","chapters_ok":false,"#
        let locked = #""chapters_error":"database is locked","chapters_waiting":true"#
        XCTAssertEqual(try saved(made + locked).chaptersErrorBesideWait, "database is locked")
        XCTAssertNil(try saved(made + #""chapters_error":"Waiting for power","chapters_waiting":true"#).chaptersErrorBesideWait)
        XCTAssertNil(try saved(made + #""chapters_error":"boom""#).chaptersErrorBesideWait)
        XCTAssertNil(try saved(
            #""recap_ok":false,"recap_error":"database is locked","recap_waiting":true,"chapters_ok":false,"# + locked
        ).chaptersErrorBesideWait)
    }
}

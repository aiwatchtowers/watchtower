import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

@MainActor
final class TranscriptRecapCenterTests: XCTestCase {
    private func answer(_ fields: String) -> Data {
        Data(#"{"transcript_id":5,\#(fields)}"#.utf8)
    }

    private func retry(_ center: TranscriptRecapCenter, _ runner: FakeCLIRunner, hasRecap: Bool = false) async {
        let done = expectation(description: "the retry ended")
        center.retry(transcriptID: 5, service: TranscriptSaveService(runner: runner), hasRecap: hasRecap) { done.fulfill() }
        await fulfillment(of: [done], timeout: 5)
    }

    private func saved(_ fields: String) throws -> TranscriptSaveResult {
        try JSONDecoder().decode(TranscriptSaveResult.self, from: answer(fields))
    }

    // MARK: - Retry recap

    func testARetryThatMadeNoRecapKeepsItsReason() async {
        let center = TranscriptRecapCenter()
        await retry(center, FakeCLIRunner(stdout: answer(#""recap_ok":false,"recap_error":"Waiting for power""#)))
        XCTAssertEqual(center.lastError[5], "Waiting for power")
        XCTAssertFalse(center.retrying.contains(5))

        await retry(center, FakeCLIRunner(stdout: answer(#""recap_ok":true,"recap_error":"""#)))
        XCTAssertNil(center.lastError[5])
    }

    func testAReasonIsNeverBlank() async {
        let center = TranscriptRecapCenter()
        await retry(center, FakeCLIRunner(stdout: answer(#""recap_ok":false,"recap_error":"""#)))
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
        let runner = FakeCLIRunner(stdout: answer(#""recap_ok":false,"recap_error":"Waiting for power""#))
        runner.onRun = { _ in for await _ in gate { break } }
        let done = expectation(description: "the retry ended")
        let service = TranscriptSaveService(runner: runner)
        center.retry(transcriptID: 5, service: service, hasRecap: false) { done.fulfill() }
        XCTAssertTrue(center.retrying.contains(5))
        center.retry(transcriptID: 5, service: service, hasRecap: false) { XCTFail("a second run started") }
        open.yield()
        await fulfillment(of: [done], timeout: 5)
        XCTAssertFalse(center.retrying.contains(5))
        XCTAssertEqual(center.lastError[5], "Waiting for power")
        XCTAssertEqual(runner.invocations.count, 1)
    }

    /// The daemon made the recap after a failed retry: the reason is history.
    func testARecapThatArrivesTakesTheReasonAlong() async {
        let center = TranscriptRecapCenter()
        let failing = FakeCLIRunner(stdout: answer(#""recap_ok":false,"recap_error":"Waiting for power""#))
        await retry(center, failing)
        center.recapShown(transcriptID: 5)
        XCTAssertNil(center.lastError[5])

        // A failed Re-generate: the old recap is no answer to it.
        await retry(center, failing, hasRecap: true)
        center.recapShown(transcriptID: 5)
        XCTAssertEqual(center.lastError[5], "Waiting for power")
    }

    // MARK: - The save

    /// The recap was made and the database refused it: "waiting" alone would hide that.
    func testASaveErrorShowsWhileTheRecapWaits() async throws {
        let center = TranscriptRecapCenter()
        center.saved(try saved(#""recap_ok":false,"recap_error":"database is locked","recap_waiting":true"#))
        XCTAssertEqual(center.error(5, state: RecordingLocalState(recap: .waiting)), "database is locked")
        XCTAssertNil(center.error(5, state: nil), "the daemon made the recap since")

        await retry(center, FakeCLIRunner(stdout: answer(#""recap_ok":false,"recap_error":"Waiting for power""#)))
        XCTAssertEqual(center.error(5, state: RecordingLocalState(recap: .waiting)), "Waiting for power")
    }

    func testAPlainWaitAndACloudFailureOfTheSaveAreNotKept() throws {
        let center = TranscriptRecapCenter()
        let waiting = RecordingLocalState(recap: .waiting)
        center.saved(try saved(#""recap_ok":false,"recap_error":"Local server isn't running","recap_waiting":true"#))
        XCTAssertNil(center.error(5, state: waiting), "the line says it")
        center.saved(try saved(#""recap_ok":false,"recap_error":"boom""#))
        XCTAssertNil(center.error(5, state: waiting))
    }

    func testChaptersWaitWhenTheirErrorIsAWaitReason() throws {
        let made = #""recap_ok":true,"recap_error":"""#
        XCTAssertTrue(try saved(made + #","chapters_ok":false,"chapters_error":"Waiting for power""#).chaptersWaiting)
        XCTAssertFalse(try saved(made + #","chapters_ok":false,"chapters_error":"boom""#).chaptersWaiting)
        XCTAssertFalse(try saved(made + #","chapters_ok":true,"chapters_error":"""#).chaptersWaiting)
    }
}

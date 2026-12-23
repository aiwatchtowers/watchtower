import Foundation
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The link sheet (UI spec §2.3, §6) over `aoh accept --code … --json --stream`.
@MainActor
final class AlwaysOnHostLinkTests: XCTestCase {
    typealias Model = AlwaysOnHostLinkModel

    private func sheet(_ streamer: FakeAOHStreamer, linked: @escaping @MainActor () -> Void = {}) -> Model {
        let model = Model(streamer: streamer, onLinked: linked)
        model.code = " K7QM-42XD "
        return model
    }

    func testCodeThenSASThenLinked() async {
        let streamer = FakeAOHStreamer()
        var linked = 0
        let model = sheet(streamer) { linked += 1 }
        XCTAssertTrue(model.canContinue)
        await model.submit()
        XCTAssertEqual(streamer.started, [["aoh", "accept", "--code", "K7QM-42XD", "--json", "--stream"]])
        XCTAssertEqual(model.step, .connecting)
        streamer.last.push(#"{"event":"aoh_code","code":"K7QM-42XD","expires_at":"2027-01-15T08:00:00Z"}"#)
        streamer.last.push(#"{"event":"aoh_sas","sas":"4827"}"#)
        await untilObserved { model.step == .sas("4827") }
        model.confirm(true)
        model.confirm(true)
        XCTAssertEqual(streamer.last.sent, [#"{"confirm":true}"#], "a second click sends nothing")
        XCTAssertEqual(model.step, .connecting)
        streamer.last.push(#"{"event":"aoh_done","ok":true}"#)
        await untilObserved { model.step == .linked }
        XCTAssertEqual(linked, 1)
    }

    func testWrongCodeSaysRunLinkAgain() async {
        let streamer = FakeAOHStreamer()
        let model = sheet(streamer)
        await model.submit()
        streamer.last.push(#"{"event":"aoh_done","ok":false,"error":"bad_code","reason":"the code is not right"}"#)
        await untilObserved { model.step != .connecting }
        XCTAssertEqual(model.step, .refused("The code was wrong or has expired.", hint: "Run watchtower aoh link on the host again."))
        model.tryAgain()
        XCTAssertEqual(model.step, .code)
        XCTAssertEqual(model.code, " K7QM-42XD ", "the code stays for editing")
        XCTAssertTrue(streamer.last.stopped)
    }

    /// Refuse goes to the host through the CLI, which ends with `aoh_done refused`.
    func testRefuseSendsFalseAndShowsTheRefusal() async {
        let streamer = FakeAOHStreamer()
        let model = sheet(streamer)
        await model.submit()
        streamer.last.push(#"{"event":"aoh_sas","sas":"4827"}"#)
        await untilObserved { model.step == .sas("4827") }
        model.confirm(false)
        XCTAssertEqual(streamer.last.sent, [#"{"confirm":false}"#])
        XCTAssertFalse(streamer.last.stopped, "the child passes the refusal on before it ends")
        streamer.last.push(#"{"event":"aoh_done","ok":false,"error":"refused","reason":"refused"}"#)
        await untilObserved { model.step != .connecting }
        XCTAssertEqual(model.step, .refused(Model.hostRefusedByOwner, hint: nil))
    }

    /// §6: the host closes mid-link — the hub ends with its catch-all class
    /// `failed` and the error text as the reason.
    func testHostClosingMidLinkSaysTheHostStopped() async {
        let streamer = FakeAOHStreamer()
        let model = sheet(streamer)
        await model.submit()
        streamer.last.push(#"{"event":"aoh_sas","sas":"4827"}"#)
        await untilObserved { model.step == .sas("4827") }
        streamer.last.push(#"{"event":"aoh_done","ok":false,"error":"failed","reason":"relay: the peer closed"}"#)
        await untilObserved { model.step != .sas("4827") }
        XCTAssertEqual(model.step, .refused("The host stopped answering.",
                                            hint: "Run watchtower aoh link on the host again. Relay: the peer closed."))
    }

    /// The CLI dies without `aoh_done`: its own sentence.
    func testStreamEndingWithoutDoneShowsTheCLIFailure() async {
        let streamer = FakeAOHStreamer()
        let model = sheet(streamer)
        await model.submit()
        streamer.last.failureText = "The CLI stopped."
        streamer.last.end()
        await untilObserved { model.step != .connecting }
        XCTAssertEqual(model.step, .refused("The CLI stopped.", hint: nil))
    }

    func testHostRefusalHasNoHint() {
        XCTAssertEqual(Model.refusal(error: "refused", reason: "refused"), .refused(Model.hostRefused, hint: nil))
    }

    func testStartFailureShowsTheCLISentence() async {
        let streamer = FakeAOHStreamer()
        streamer.startError = CLIRunnerError.nonZeroExit(code: 1, stderr: "Error: the hub is off; turn it on with: watchtower hub enable")
        let model = sheet(streamer)
        await model.submit()
        XCTAssertEqual(model.step, .refused("The hub is off; turn it on with: watchtower hub enable.", hint: nil))
    }

    func testOtherFailureShowsTheCLIReason() async {
        let streamer = FakeAOHStreamer()
        let model = sheet(streamer)
        await model.submit()
        streamer.last.push(#"{"event":"aoh_done","ok":false,"error":"linked_elsewhere","reason":"this host is linked to another workspace"}"#)
        await untilObserved { model.step != .connecting }
        XCTAssertEqual(model.step, .refused("This host is linked to another workspace.", hint: nil))
    }

    func testCancelStopsTheChild() async {
        let streamer = FakeAOHStreamer()
        let model = sheet(streamer)
        await model.submit()
        // A line the child wrote just before Cancel, still in the stream's buffer.
        streamer.last.push(#"{"event":"aoh_done","ok":true}"#)
        model.cancel()
        XCTAssertTrue(streamer.last.stopped)
        for _ in 0..<20 { await Task.yield() }
        XCTAssertNotEqual(model.step, .linked, "a stopped sheet takes no more lines")
    }

    func testEmptyCodeStartsNothing() async {
        let streamer = FakeAOHStreamer()
        let model = Model(streamer: streamer)
        model.code = "   "
        XCTAssertFalse(model.canContinue)
        await model.submit()
        XCTAssertTrue(streamer.started.isEmpty)
    }
}

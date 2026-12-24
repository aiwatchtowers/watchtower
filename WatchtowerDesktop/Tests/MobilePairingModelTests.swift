import CoreImage
import Foundation
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The pairing sheet over `hub pair --json --stream` (go hub plan 3 Task
/// 23). The behaviours of the deleted `MobileLinkSheetViewModelTests` that
/// still hold are pinned here, on the stream.
@MainActor
final class MobilePairingModelTests: XCTestCase {
    typealias Model = MobilePairingModel
    private let url = "watchtower://link?d=eyJ2IjoxfQ"
    private let start = Date(timeIntervalSince1970: 1_800_000_000)
    /// The `grants` key of a yes that leaves a new phone's switches as they were.
    private let startingGrants = #""grants":{"chat":true,"permissions":false,"start_sessions":false,"typing":false}"#

    private final class Clock: @unchecked Sendable {
        var now: Date
        init(_ now: Date) { self.now = now }
    }

    /// Waits, with no deadline, until the model's observable state meets `condition`.
    private func waitUntil(_ what: String, _ condition: @escaping @MainActor () -> Bool) async {
        await untilObserved(condition)
    }

    private func qrLine(expiresIn seconds: Int) -> String {
        let expires = ISO8601DateFormatter().string(from: start.addingTimeInterval(TimeInterval(seconds)))
        return #"{"event":"qr","url":"\#(url)","expires_at":"\#(expires)"}"#
    }

    /// A model whose countdown never runs on its own (the test ticks it).
    private func makeModel(_ streamer: FakePairStreamer, clock: Clock) -> Model {
        Model(streamer: streamer, now: { clock.now }, sleep: { _ in
            withUnsafeCurrentTask { $0?.cancel() }
        })
    }

    /// The code step of a phone not linked before.
    private func asked(_ code: String, phone: String = "Phone A") -> Model.Step {
        .sas(code: code, phone: phone, deviceID: "AAAA0001", typingRequested: false, linkedBefore: false)
    }

    /// The code step stays on screen, locked by `answer`.
    private func assertLocked(_ model: Model, _ answer: Model.Sent, code: String, line: UInt = #line) {
        XCTAssertEqual(model.step, asked(code), line: line)
        XCTAssertEqual(model.sent, answer, line: line)
        XCTAssertTrue(model.isLocked, line: line)
    }

    func testPairingStreamDrivesSteps() async throws {
        let streamer = FakePairStreamer()
        let clock = Clock(start)
        let model = makeModel(streamer, clock: clock)
        XCTAssertEqual(model.step, .starting)
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)

        session.push(qrLine(expiresIn: 600))
        await waitUntil("the QR") { if case .qr = model.step { true } else { false } }
        XCTAssertEqual(model.step, .qr(try XCTUnwrap(URL(string: url)), expires: start.addingTimeInterval(600)))
        XCTAssertNotNil(model.qrImage)
        XCTAssertTrue(model.showsCode)
        model.tick()
        XCTAssertEqual(model.countdownText, "Expires in 10:00")

        session.push(#"{"event":"waiting"}"#)
        await waitUntil("waiting") { model.step == .waiting }
        XCTAssertTrue(model.showsCode, "the QR stays while the phone is awaited")

        session.push(PairLineFixture.sas())
        await waitUntil("the code") { model.step == self.asked("4827") }
        XCTAssertEqual(Model.linkQuestion("Phone A"), "Link \u{201C}Phone A\u{201D}?")

        model.confirm(true, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(
            session.sent, [#"{"code":"4827","confirm":true,\#(startingGrants),"moves_to_relay":false,"request":""}"#],
            "a line without a move or a request"
        )
        XCTAssertFalse(model.showsCode)

        session.push(#"{"event":"linked","device_id":"AAAA0001"}"#)
        await waitUntil("linked") { model.step == .linked(phone: "Phone A", deviceID: "AAAA0001") }
        XCTAssertEqual(Model.linkedTitle("Phone A"), "Linked Phone A")
        XCTAssertEqual(Model.linkedDetail, "It shows this Mac's board and sessions now.")
    }

    func testRefuseWritesConfirmFalse() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        XCTAssertNil(model.question, "no question before a code is on screen")
        model.confirm(false, answering: Model.Question(code: "4827", movesToRelay: false, request: ""))
        XCTAssertTrue(session.sent.isEmpty, "no answer before a code is on screen")
        session.push(PairLineFixture.sas())
        await waitUntil("the code") { if case .sas = model.step { true } else { false } }
        model.confirm(false, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(session.sent, [#"{"code":"4827","confirm":false,"moves_to_relay":false,"request":""}"#])
        session.push(#"{"event":"refused","reason":"not_confirmed"}"#)
        await waitUntil("refused") { model.step == .refused("not_confirmed") }
    }

    func testEveryRefusalHasItsLine() {
        let cases = [
            ("used_code", "This code was already used.", "Show a new code"),
            ("expired_code", "This code expired.", "Show a new code"),
            ("unknown_code", "The phone sent a code this Mac does not know.", "Show a new code"),
            ("not_confirmed", "Not linked: the code was not confirmed.", "Show a new code"),
            ("too_many_requests", "Too many phones tried this code.", "Show a new code"),
            ("something_new", "The phone could not be linked.", "Try again")
        ]
        for (reason, text, action) in cases {
            XCTAssertEqual(Model.refusalText(reason), text, reason)
            XCTAssertEqual(Model.refusalAction(reason), action, reason)
        }
    }

    func testCancelClosesTheStream() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        let reader = try XCTUnwrap(model.reader)
        model.cancel()
        XCTAssertTrue(session.stopped)
        session.push(qrLine(expiresIn: 600))
        await reader.value // the stream's reader has ended
        XCTAssertEqual(model.step, .starting, "nothing shows after the sheet closed")
        await model.start()
        XCTAssertEqual(streamer.sessions.count, 1, "a closed sheet starts no stream")
    }

    /// At 0 the stream stops and the code reads as expired (today's sheet
    /// closed the link at 0); Show a new code starts a new stream.
    func testTheCountdownAtZeroEndsAsExpired() async throws {
        let streamer = FakePairStreamer()
        let clock = Clock(start)
        let model = makeModel(streamer, clock: clock)
        await model.start()
        let first = try XCTUnwrap(streamer.sessions.first)
        first.push(qrLine(expiresIn: 600))
        await waitUntil("the QR") { model.showsCode }
        clock.now = start.addingTimeInterval(599)
        XCTAssertTrue(model.tick())
        XCTAssertEqual(model.countdownText, "Expires in 0:01")
        clock.now = start.addingTimeInterval(600)
        XCTAssertFalse(model.tick())
        XCTAssertEqual(model.step, .refused("expired_code"))
        XCTAssertTrue(first.stopped)

        await model.start()
        XCTAssertEqual(streamer.sessions.count, 2)
        XCTAssertEqual(model.step, .starting)
    }

    /// New code: the old stream stops, a new one starts; a double start keeps one stream open.
    func testNewCodeReplacesTheStream() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        await model.start()
        let oldReader = try XCTUnwrap(model.reader)
        await model.start()
        XCTAssertEqual(streamer.sessions.count, 2)
        XCTAssertTrue(streamer.sessions[0].stopped)
        XCTAssertFalse(streamer.sessions[1].stopped)
        streamer.sessions[0].push(qrLine(expiresIn: 600))
        await oldReader.value // the old stream's reader has ended
        XCTAssertEqual(model.step, .starting, "the old stream's lines are dropped")
    }

    func testAFailedPairingSaysWhy() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        session.failureText = "The hub is not running."
        session.end()
        await waitUntil("failed") { model.step == .failed("The hub is not running.") }

        await model.start()
        streamer.sessions[1].end()
        await waitUntil("ended with nothing") { model.step == .failed(Model.unknownRefusal) }

        streamer.startError = CLIRunnerError.binaryNotFound
        await model.start()
        XCTAssertEqual(model.step, .failed(CLIRunnerError.binaryNotFound.localizedDescription))

        let noBinary = Model(streamer: nil)
        await noBinary.start()
        XCTAssertEqual(noBinary.step, .failed(CLIRunnerError.binaryNotFound.localizedDescription))
    }

    func testCopy() {
        XCTAssertEqual(Model.title, "Use Watchtower on iPhone")
        XCTAssertEqual(Model.startingText, "Making a code…")
        XCTAssertEqual(Model.scanText, "Scan it with the iPhone camera or the Watchtower app.")
        XCTAssertEqual(Model.waitingText, "Waiting for your phone…")
        XCTAssertEqual(Model.checkCodeText, "Check that your iPhone shows the same code")
        XCTAssertEqual(Model.expiresText(581), "Expires in 9:41")
        XCTAssertEqual(HubPairCLIStreamer.args, ["hub", "pair", "--json", "--stream"])
        XCTAssertEqual(
            Model.relayMoveWarning("Work Mac"),
            "Linking this iPhone moves Work Mac to Relay. "
                + "iPhones linked over iCloud without Relay lose their connection until they subscribe."
        )
        for blank in ["", "  "] {
            XCTAssertEqual(
                Model.relayMoveWarning(blank),
                "Linking this iPhone moves this Mac to Relay. "
                    + "iPhones linked over iCloud without Relay lose their connection until they subscribe.",
                "a hub status without a name: \"\(blank)\""
            )
        }
    }

    /// #2191 Task 4 contract: the hub prints a new `sas` line when the phone's
    /// request changes, and reprints the current one before it waits for
    /// another answer. Every new line asks again, also after Link; an answer
    /// names the question the owner saw (`code`, `moves_to_relay`, `request`)
    /// and goes out only while that question is still on screen.
    func testEverySASLineAsksAndTheAnswerCarriesWhatWasShown() async throws {
        let streamer = FakePairStreamer()
        let model = Model(streamer: streamer, macName: "Work Mac", now: { self.start }, sleep: { _ in
            withUnsafeCurrentTask { $0?.cancel() }
        })
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        let first = PairLineFixture.sas(#","moves_to_relay":false,"request":"0123456789abcdef""#)
        let second = PairLineFixture.sas(#","moves_to_relay":true,"request":"fedcba9876543210""#, code: "1093")
        let firstYes = #"{"code":"4827","confirm":true,\#(startingGrants),"moves_to_relay":false,"request":"0123456789abcdef"}"#
        let secondYes = #"{"code":"1093","confirm":true,\#(startingGrants),"moves_to_relay":true,"request":"fedcba9876543210"}"#

        model.receive(first)
        XCTAssertEqual(model.step, asked("4827"))
        XCTAssertEqual(model.question, Model.Question(code: "4827", movesToRelay: false, request: "0123456789abcdef"))
        XCTAssertNil(model.relayMoveWarning)
        let drawnOnFirst = try XCTUnwrap(model.question)

        // A changed request before the answer: the new code and warning replace the shown ones.
        model.receive(second)
        XCTAssertEqual(model.step, asked("1093"))
        XCTAssertEqual(model.relayMoveWarning, Model.relayMoveWarning("Work Mac"))

        // A Link click on the first line that runs after the second arrived answers nothing.
        model.confirm(true, answering: drawnOnFirst)
        XCTAssertTrue(session.sent.isEmpty, "a yes for a request the owner no longer sees")
        XCTAssertEqual(model.step, asked("1093"))

        // An identical reprint while asking changes nothing and sends nothing.
        model.receive(second)
        XCTAssertEqual(model.step, asked("1093"))
        XCTAssertEqual(model.relayMoveWarning, Model.relayMoveWarning("Work Mac"))
        XCTAssertTrue(session.sent.isEmpty)

        // A double click: one answer.
        let drawnOnSecond = try XCTUnwrap(model.question)
        model.confirm(true, answering: drawnOnSecond)
        model.confirm(true, answering: drawnOnSecond)
        XCTAssertEqual(session.sent, [secondYes], "the answer names the line on screen, once")
        assertLocked(model, .link, code: "1093")

        // A reprint of the request just answered: that answer is still on its way, stay locked.
        model.receive(second)
        assertLocked(model, .link, code: "1093")
        XCTAssertEqual(model.relayMoveWarning, Model.relayMoveWarning("Work Mac"))
        XCTAssertEqual(session.sent, [secondYes])

        // The request changed after Link (code_changed): the new line asks
        // again with its own values. Not a failure.
        model.receive(first)
        XCTAssertEqual(model.step, asked("4827"))
        XCTAssertNil(model.relayMoveWarning, "the newest line moves nothing")
        model.confirm(true, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(session.sent, [secondYes, firstYes])

        // Refuse follows the same rule: a stale no sends nothing; the shown one carries the keys.
        model.receive(second)
        let refuseDrawn = try XCTUnwrap(model.question)
        model.receive(first.replacingOccurrences(of: "Phone A", with: "Phone A (renamed)"))
        XCTAssertEqual(model.step, asked("4827", phone: "Phone A (renamed)"), "a new name shows")
        model.confirm(false, answering: refuseDrawn)
        XCTAssertEqual(session.sent.count, 2, "a no for a request the owner no longer sees")
        model.confirm(false, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(
            session.sent.last, #"{"code":"4827","confirm":false,"moves_to_relay":false,"request":"0123456789abcdef"}"#,
            "a no carries the keys too"
        )

        model.receive(#"{"event":"refused","reason":"not_confirmed"}"#)
        XCTAssertEqual(model.step, .refused("not_confirmed"))
        XCTAssertNil(model.question)
        XCTAssertNil(model.relayMoveWarning)
    }

    /// Only a reprint of exactly the answered question stays locked: a new
    /// code or a changed warning under the same request id asks again.
    func testAChangedLineUnderTheAnsweredRequestAsksAgain() async throws {
        let streamer = FakePairStreamer()
        let model = Model(streamer: streamer, macName: "Work Mac", now: { self.start }, sleep: { _ in
            withUnsafeCurrentTask { $0?.cancel() }
        })
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        func line(_ code: String, moves: Bool) -> String {
            PairLineFixture.sas(#","moves_to_relay":\#(moves),"request":"0123456789abcdef""#, code: code)
        }

        model.receive(line("4827", moves: false))
        model.confirm(true, answering: try XCTUnwrap(model.question))
        model.receive(line("4827", moves: false))
        assertLocked(model, .link, code: "4827")

        model.receive(line("5310", moves: false))
        XCTAssertEqual(
            model.step, asked("5310"),
            "a new code under the same id asks again"
        )
        XCTAssertFalse(model.isLocked)
        XCTAssertNil(model.relayMoveWarning)
        model.confirm(true, answering: try XCTUnwrap(model.question))
        assertLocked(model, .link, code: "5310")

        model.receive(line("5310", moves: true))
        XCTAssertEqual(
            model.step, asked("5310"),
            "a changed move under the same id asks again"
        )
        XCTAssertEqual(model.relayMoveWarning, Model.relayMoveWarning("Work Mac"))
        model.confirm(true, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(session.sent, [
            #"{"code":"4827","confirm":true,\#(startingGrants),"moves_to_relay":false,"request":"0123456789abcdef"}"#,
            #"{"code":"5310","confirm":true,\#(startingGrants),"moves_to_relay":false,"request":"0123456789abcdef"}"#,
            #"{"code":"5310","confirm":true,\#(startingGrants),"moves_to_relay":true,"request":"0123456789abcdef"}"#
        ])
    }

    /// A new CLI on an older hub prints `"request":""`. The answer stays a
    /// valid line with an empty `request`; the CLI then refuses every yes
    /// (even with one line) and exits with "the hub is out of date", which
    /// shows as a failure with its text, the warning gone.
    func testAnEmptyRequestStillAnswersAndAnOldHubFailsWithItsText() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        let line = PairLineFixture.sas(#","moves_to_relay":true,"request":"""#)
        let yes = #"{"code":"4827","confirm":true,\#(startingGrants),"moves_to_relay":true,"request":""}"#

        session.push(line)
        await waitUntil("the code") { model.step == self.asked("4827") }
        model.confirm(true, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(session.sent, [yes])
        assertLocked(model, .link, code: "4827")
        let decoded = try JSONSerialization.jsonObject(with: Data(yes.utf8)) as? [String: Any]
        XCTAssertEqual(decoded?["request"] as? String, "", "a valid JSON line")

        let stderr = "Error: the hub is out of date: restart Watchtower, then link again\n"
        session.failureText = MobileHubCLI.reason(CLIRunnerError.nonZeroExit(code: 1, stderr: stderr))
        session.end()
        await waitUntil("failed") { if case .failed = model.step { true } else { false } }
        XCTAssertEqual(model.step, .failed("The hub is out of date: restart Watchtower, then link again."))
        XCTAssertNil(model.relayMoveWarning)
        XCTAssertNil(model.question)
    }

    /// A no can get `code_changed` too: the CLI reprints the current line and
    /// asks again, the same as after a yes.
    func testANoOnAReplacedRequestAsksAgain() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        let old = PairLineFixture.sas(#","moves_to_relay":false,"request":"0123456789abcdef""#)
        let current = PairLineFixture.sas(#","moves_to_relay":true,"request":"fedcba9876543210""#, code: "1093")
        model.receive(old)
        model.confirm(false, answering: try XCTUnwrap(model.question))
        assertLocked(model, .refuse, code: "4827")
        model.receive(current) // printed again after code_changed
        XCTAssertEqual(model.step, asked("1093"))
        model.confirm(false, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(session.sent, [
            #"{"code":"4827","confirm":false,"moves_to_relay":false,"request":"0123456789abcdef"}"#,
            #"{"code":"1093","confirm":false,"moves_to_relay":true,"request":"fedcba9876543210"}"#
        ])
    }

    /// The request moved to another window: the CLI prints `refused`
    /// `expired_code` and exits 0. The sheet ends there, from the code or
    /// while linking, and the clean exit adds nothing.
    func testARequestThatMovedAwayEndsAsExpired() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        let sas = PairLineFixture.sas(#","moves_to_relay":true,"request":"0123456789abcdef""#)
        let expired = #"{"event":"refused","reason":"expired_code"}"#
        for afterLink in [false, true] {
            await model.start()
            let session = try XCTUnwrap(streamer.sessions.last)
            session.push(sas)
            await waitUntil("the code") { model.step == self.asked("4827") }
            if afterLink {
                model.confirm(true, answering: try XCTUnwrap(model.question))
                assertLocked(model, .link, code: "4827")
            }
            session.push(expired)
            session.end()
            await waitUntil("expired") { model.step == .refused("expired_code") }
            XCTAssertNil(model.relayMoveWarning)
            XCTAssertNil(model.question)
            let reader = try XCTUnwrap(model.reader)
            await reader.value // the stream has ended; the exit changed nothing
            XCTAssertEqual(model.step, .refused("expired_code"), "after Link: \(afterLink)")
            XCTAssertEqual(Model.refusalAction("expired_code"), Model.showNewCodeTitle)
        }
    }

    /// Closing the sheet while it is linking stops the child; the lines and
    /// the "no answer" exit that follow show nothing.
    func testDismissingWhileLinkingStopsQuietly() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        await model.start()
        let session = try XCTUnwrap(streamer.sessions.first)
        session.push(PairLineFixture.sas(#","moves_to_relay":true,"request":"0123456789abcdef""#))
        await waitUntil("the code") { if case .sas = model.step { true } else { false } }
        model.confirm(true, answering: try XCTUnwrap(model.question))
        let reader = try XCTUnwrap(model.reader)
        model.cancel()
        XCTAssertTrue(session.stopped)
        session.push(#"{"event":"linked","device_id":"AAAA0001"}"#)
        session.failureText = "No answer: stdin closed."
        session.end()
        await reader.value
        assertLocked(model, .link, code: "4827") // nothing more shows after the sheet closed
        XCTAssertEqual(session.sent.count, 1)
    }

    /// The answer line is built by hand: every string is escaped, so any
    /// code or request still makes one valid JSON line.
    func testTheAnswerLineEscapesItsStrings() throws {
        let odd = Model.Question(code: "12\"3\\4", movesToRelay: false, request: "a\nb\u{1}")
        let text = Model.answerLine(confirm: true, odd, grants: nil)
        XCTAssertFalse(text.contains("\n"), "one line")
        let decoded = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(text.utf8)) as? [String: Any])
        XCTAssertEqual(decoded["code"] as? String, odd.code)
        XCTAssertEqual(decoded["request"] as? String, odd.request)
        XCTAssertEqual(decoded["confirm"] as? Bool, true)
        XCTAssertEqual(decoded["moves_to_relay"] as? Bool, false)
    }

    /// Q6 (#2191): the `sas` line's `moves_to_relay` decides the warning; an
    /// older CLI without the key warns nothing, and every later step clears it.
    func testTheRelayLinkWarningShowsOnlyWithICloudPhones() async throws {
        let streamer = FakePairStreamer()
        let clock = Clock(start)
        let model = Model(streamer: streamer, macName: "Work Mac", now: { clock.now }, sleep: { _ in
            withUnsafeCurrentTask { $0?.cancel() }
        })
        let warning = "Linking this iPhone moves Work Mac to Relay. "
            + "iPhones linked over iCloud without Relay lose their connection until they subscribe."
        let moving = PairLineFixture.sas(#","moves_to_relay":true"#)
        XCTAssertNil(model.relayMoveWarning)

        model.receive(moving)
        XCTAssertEqual(model.relayMoveWarning, warning)
        model.receive(#"{"event":"linked","device_id":"AAAA0001"}"#)
        XCTAssertNil(model.relayMoveWarning, "linked clears it")

        model.receive(moving)
        model.receive(#"{"event":"refused","reason":"not_confirmed"}"#)
        XCTAssertNil(model.relayMoveWarning, "refused clears it")

        model.receive(PairLineFixture.sas(#","moves_to_relay":false"#))
        XCTAssertNil(model.relayMoveWarning)
        model.receive(PairLineFixture.sas())
        XCTAssertNil(model.relayMoveWarning, "an older CLI without the key")

        model.receive(moving)
        XCTAssertEqual(model.relayMoveWarning, warning)
        await model.start()
        XCTAssertNil(model.relayMoveWarning, "a new code clears it")

        model.receive(moving)
        XCTAssertEqual(model.relayMoveWarning, warning)
        model.streamEnded("The hub is not running.")
        XCTAssertNil(model.relayMoveWarning, "a failure clears it")
    }

    /// The hub closes after `sas`, before Link and while linking: the grants go with the code step.
    func testFailedStepShowsNoGrantBox() async throws {
        let streamer = FakePairStreamer()
        let model = makeModel(streamer, clock: Clock(start))
        for afterLink in [false, true] {
            await model.start()
            let session = try XCTUnwrap(streamer.sessions.last)
            session.push(PairLineFixture.sas(#","typing_requested":true"#))
            await waitUntil("the code") { model.choice != nil }
            if afterLink { model.confirm(true, answering: try XCTUnwrap(model.question)) }
            session.end()
            await waitUntil("failed") { if case .failed = model.step { true } else { false } }
            XCTAssertNil(model.choice, "after Link: \(afterLink)")
            XCTAssertNil(model.sent)
            XCTAssertNil(model.linkedPhone)
        }
    }

    // MARK: - The owner's choice (spec 2026-12-24)

    private let request = #","request":"r1""#
    private let newPhone = PairingGrants(chat: true, typing: false, startSessions: false, permissions: false)

    /// A model on the code step of `line`, with its session.
    private func asking(_ line: String, macName: String = "") async throws -> (Model, FakePairStreamer.Session) {
        let streamer = FakePairStreamer()
        let model = Model(streamer: streamer, macName: macName, now: { self.start }, sleep: { _ in
            withUnsafeCurrentTask { $0?.cancel() }
        })
        await model.start()
        model.receive(line)
        return (model, try XCTUnwrap(streamer.sessions.first))
    }

    func testLinkLocksTheStepAndSendsOnce() async throws {
        let (model, session) = try await asking(PairLineFixture.sas(request, code: "0513"))
        XCTAssertEqual(model.choice, newPhone, "the hub's starting grants")
        XCTAssertFalse(model.isLocked)
        let shown = try XCTUnwrap(model.question)
        model.setGrant(.typing, true, answering: shown)
        model.confirm(true, answering: shown)
        model.confirm(true, answering: shown)
        model.confirm(false, answering: shown)
        let yes = #"{"code":"0513","confirm":true,"grants":{"chat":true,"permissions":false,"start_sessions":false,"typing":true},"#
            + #""moves_to_relay":false,"request":"r1"}"#
        XCTAssertEqual(session.sent, [yes])
        assertLocked(model, .link, code: "0513")

        let chosen = model.choice
        for grant in PairingGrants.Kind.allCases {
            model.setGrant(grant, true, answering: shown)
            model.setGrant(grant, false, answering: shown)
        }
        XCTAssertEqual(model.choice, chosen, "the switches are locked")
        XCTAssertEqual(chosen?.typing, true)
    }

    func testRefuseLocksAndSendsNoGrants() async throws {
        let (model, session) = try await asking(PairLineFixture.sas(request))
        let shown = try XCTUnwrap(model.question)
        model.setGrant(.typing, true, answering: shown)
        model.confirm(false, answering: shown)
        model.confirm(true, answering: shown)
        XCTAssertEqual(session.sent, [#"{"code":"4827","confirm":false,"moves_to_relay":false,"request":"r1"}"#])
        assertLocked(model, .refuse, code: "4827")
    }

    func testSetGrantOutsideTheCodeStepDoesNothing() {
        let model = Model(streamer: nil)
        model.setGrant(.typing, true, answering: Model.Question(code: "", movesToRelay: false, request: ""))
        XCTAssertNil(model.choice)
    }

    /// A switch pressed on the old drawing does not change the newer question's choice.
    func testASwitchOfAReplacedQuestionChangesNothing() async throws {
        let (model, _) = try await asking(PairLineFixture.sas(request))
        let old = try XCTUnwrap(model.question)
        model.receive(PairLineFixture.sas(#","request":"r2""#))
        model.setGrant(.typing, true, answering: old)
        XCTAssertEqual(model.choice, newPhone, "the newer question's own values")

        model.setGrant(.typing, true, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(model.choice, PairingGrants(chat: true, typing: true, startSessions: false, permissions: false))
    }

    func testANewQuestionResetsTheChoice() async throws {
        for locked in [false, true] {
            let (model, _) = try await asking(PairLineFixture.sas(request))
            model.setGrant(.permissions, true, answering: try XCTUnwrap(model.question))
            if locked { model.confirm(true, answering: try XCTUnwrap(model.question)) }
            XCTAssertEqual(model.isLocked, locked)

            let stored = #"{"chat":false,"typing":true,"start_sessions":true,"permissions":false}"#
            model.receive(PairLineFixture.sas(#","request":"r2""#, grants: stored, linkedBefore: true))
            XCTAssertEqual(
                model.choice, PairingGrants(chat: false, typing: true, startSessions: true, permissions: false), "locked: \(locked)"
            )
            XCTAssertNil(model.sent, "locked: \(locked)")
            XCTAssertEqual(
                model.step, .sas(code: "4827", phone: "Phone A", deviceID: "AAAA0001", typingRequested: false, linkedBefore: true)
            )
        }
    }

    /// One phone's choice never carries over to another phone, whatever the rest of the line says.
    func testAnotherPhoneResetsTheChoice() async throws {
        let (model, _) = try await asking(PairLineFixture.sas())
        model.setGrant(.typing, true, answering: try XCTUnwrap(model.question))
        model.receive(PairLineFixture.sas(id: "BBBB0002"))
        XCTAssertEqual(model.choice, newPhone)
    }

    func testAReprintKeepsTheChoice() async throws {
        let (model, session) = try await asking(PairLineFixture.sas(request))
        model.setGrant(.typing, true, answering: try XCTUnwrap(model.question))
        let chosen = PairingGrants(chat: true, typing: true, startSessions: false, permissions: false)
        func shows(_ phone: String, line: UInt = #line) {
            XCTAssertEqual(model.step, asked("4827", phone: phone), line: line)
            XCTAssertEqual(model.choice, chosen, line: line)
        }
        model.receive(PairLineFixture.sas(request))
        shows("Phone A")
        model.receive(PairLineFixture.sas(request, name: "Phone A2"))
        shows("Phone A2")

        model.confirm(true, answering: try XCTUnwrap(model.question))
        model.receive(PairLineFixture.sas(request, name: "Phone A3"))
        shows("Phone A3")
        XCTAssertEqual(model.sent, .link, "the answer is still on its way")
        XCTAssertEqual(session.sent.count, 1)
    }

    /// Without a request id a reprint may be a question the hub asks again.
    func testAReprintWithoutARequestUnlocksWithTheChoiceKept() async throws {
        let (model, session) = try await asking(PairLineFixture.sas(#","request":"""#))
        model.setGrant(.typing, true, answering: try XCTUnwrap(model.question))
        let chosen = model.choice
        model.confirm(true, answering: try XCTUnwrap(model.question))
        model.receive(PairLineFixture.sas(#","request":"""#))
        XCTAssertNil(model.sent)
        XCTAssertEqual(model.choice, chosen)
        model.confirm(true, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(session.sent.count, 2)
    }

    /// A hub that does not say what the phone starts with would ignore the
    /// owner's choice: the sheet does not link through it.
    func testASASWithoutGrantsSaysTheHubIsOld() async throws {
        let cases = [
            ("no key", #"{"event":"sas","device_id":"AAAA0001","name":"Phone A","code":"4827","request":"r1"}"#),
            ("null", PairLineFixture.sas(request, grants: "null")),
            ("a key missing", PairLineFixture.sas(request, grants: #"{"chat":true,"typing":false,"start_sessions":false}"#)),
            ("a text value", PairLineFixture.sas(
                request, grants: #"{"chat":true,"typing":"false","start_sessions":false,"permissions":false}"#
            )),
            ("a number value", PairLineFixture.sas(
                request, grants: #"{"chat":1,"typing":false,"start_sessions":false,"permissions":false}"#
            )),
            ("a text", PairLineFixture.sas(request, grants: #""all""#)),
            ("a list", PairLineFixture.sas(request, grants: "[true]"))
        ]
        for (name, sas) in cases {
            let streamer = FakePairStreamer()
            var refreshes = 0
            let model = Model(
                streamer: streamer, onLinked: { refreshes += 1 }, now: { self.start }, sleep: { _ in withUnsafeCurrentTask { $0?.cancel() } }
            )
            await model.start()
            let session = try XCTUnwrap(streamer.sessions.first)
            let reader = try XCTUnwrap(model.reader)
            // The lines after it are queued already when the sheet fails.
            let later = [#"{"event":"refused","reason":"expired_code"}"#, #"{"event":"linked","device_id":"AAAA0001"}"#]
            for line in [sas] + later { session.push(line) }
            session.end() // so the reader ends even when the sheet does not fail
            await reader.value
            for line in later { model.receive(line) } // and fed directly
            await model.linkedRefresh?.value
            XCTAssertEqual(model.step, .failed("The hub is out of date: restart Watchtower, then link again."), name)
            XCTAssertEqual(Model.hubTooOldText, "The hub is out of date: restart Watchtower, then link again.")
            XCTAssertTrue(session.stopped, name)
            XCTAssertEqual(session.sent, [], name)
            XCTAssertEqual(refreshes, 0, name)
            XCTAssertNil(model.choice, name)
        }
    }

    /// The hub refuses starting sessions without typing, so the choice never starts there.
    func testStartingGrantsDropStartSessionsWithoutTyping() async throws {
        let grants = #"{"chat":true,"typing":false,"start_sessions":true,"permissions":true}"#
        let (model, session) = try await asking(PairLineFixture.sas(request, grants: grants))
        XCTAssertEqual(model.choice, PairingGrants(chat: true, typing: false, startSessions: false, permissions: true))
        model.confirm(true, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(session.sent.count, 1)
        let answer = try XCTUnwrap(session.sent.first)
        XCTAssertTrue(answer.contains(#""start_sessions":false"#), answer)
    }

    func testAFailedLinkShowsTheErrorAndNoGrants() async throws {
        let (model, session) = try await asking(PairLineFixture.sas(request))
        model.confirm(true, answering: try XCTUnwrap(model.question))
        let stderr = "Error: the hub refused the request (failed)\n"
        session.failureText = MobileHubCLI.reason(CLIRunnerError.nonZeroExit(code: 1, stderr: stderr))
        session.end()
        await waitUntil("failed") { if case .failed = model.step { true } else { false } }
        XCTAssertEqual(model.step, .failed("The hub refused the request (failed)."))
        XCTAssertNil(model.choice)
        XCTAssertNil(model.sent)
    }

    func testTheRelayWarningStaysWhileLinking() async throws {
        let (model, _) = try await asking(PairLineFixture.sas(#","moves_to_relay":true,"request":"r1""#), macName: "Work Mac")
        let warning = Model.relayMoveWarning("Work Mac")
        XCTAssertEqual(model.relayMoveWarning, warning)
        model.confirm(true, answering: try XCTUnwrap(model.question))
        XCTAssertEqual(model.relayMoveWarning, warning, "it says what this Link does")
        model.receive(#"{"event":"linked","device_id":"AAAA0001"}"#)
        XCTAssertNil(model.relayMoveWarning)
    }

    func testTheQRImageScansBackToTheLinkURL() throws {
        let image = try XCTUnwrap(LinkQRCode.cgImage(for: url))
        let detector = try XCTUnwrap(CIDetector(ofType: CIDetectorTypeQRCode, context: nil, options: nil))
        let features = detector.features(in: CIImage(cgImage: image)).compactMap { $0 as? CIQRCodeFeature }
        XCTAssertEqual(features.first?.messageString, url)
    }
}

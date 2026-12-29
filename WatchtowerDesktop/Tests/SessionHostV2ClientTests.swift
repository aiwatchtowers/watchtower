import XCTest
import AppKit
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Desktop on `session-host` v2 (Go hub phase 3, Task 7; spec §8 p. 4b,
/// §11): the app's lines go through the host's `Deliver` on a connection of
/// their own, the app answers its re-check, the host's delivery events drive
/// the pane's bars, and the owner's close is the host's `Stop`. The host
/// side is fake frames (`FakeSessionHostTransport`); the host's algorithm is
/// pinned by its Go tests (`internal/sessionhost/deliver_test.go`).
@MainActor
final class SessionHostV2ClientTests: XCTestCase {
    private var transports: [FakeSessionHostTransport] = []
    /// The Hello version the next transports answer with.
    private var hostVersion = SessionHostHello.protocolVersion
    /// The next transports answer as a v1 host does (an Error frame to
    /// Hello v2, then a closed connection).
    private var v1Host = false
    /// The features the next transports' HelloOK names (nil = none).
    private var hostFeatures: [String]?
    private var lastClient: SessionHostClient?
    private var folder: URL!
    private var queue: DatabaseQueue!

    override func setUpWithError() throws {
        transports = []
        hostVersion = SessionHostHello.protocolVersion
        v1Host = false
        hostFeatures = nil
        lastClient = nil
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt v2 \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        queue = try TestDatabase.create()
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: folder)
        super.tearDown()
    }

    private static let inertSignaller = ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })

    private func makeClient() -> SessionHostClient {
        let client = SessionHostClient(socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { [weak self] _ in
            let transport = FakeSessionHostTransport()
            transport.helloVersion = self?.hostVersion ?? SessionHostHello.protocolVersion
            transport.v1Host = self?.v1Host ?? false
            transport.helloFeatures = self?.hostFeatures
            self?.transports.append(transport)
            return transport
        })
        lastClient = client
        return client
    }

    private func row(kind: TerminalSession.Kind = .claude) throws -> TerminalSession {
        try queue.write { d in
            try d.execute(sql: "INSERT OR IGNORE INTO projects (id, name, folder_path) VALUES (1, 'acme', ?)", arguments: [folder.path])
            return try TerminalSessionQueries.create(d, .init(
                projectID: 1, kind: kind, title: "s", folderPath: folder.path,
                agentSessionID: kind.agent?.session.caps.appSessionID == true ? kind.agent?.session.newSessionID() : nil
            ))
        }
    }

    /// A center whose session runs in the (fake) host, launched as launch 3.
    private func hostedSession(
        kind: TerminalSession.Kind = .claude,
        launchArgs: AgentLaunchArgs? = nil
    ) async throws -> (TerminalCenter, TerminalSession, HostedTerminalSession, FakeSessionHostTransport) {
        let client = makeClient()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        let center = TerminalCenter(signaller: Self.inertSignaller)
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in false }
        center.sessionHost = client
        let s = try row(kind: kind)
        center.start(s, fresh: true, launchArgs: launchArgs)
        let hosted = try XCTUnwrap(center.process(for: s.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        let transport = try XCTUnwrap(transports.last)
        let key = try XCTUnwrap(hosted.key)
        transport.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil, launch: 3
        )))
        return (center, s, hosted, transport)
    }

    private func waitUntil(_ condition: () -> Bool) async {
        while !condition() { await Task.yield() }
    }

    /// The transport a delivery opened, once its Deliver went out.
    private func deliverTransport() async throws -> FakeSessionHostTransport {
        await waitUntil { transports.contains { !$0.sent(.deliver).isEmpty } }
        return try XCTUnwrap(transports.first { !$0.sent(.deliver).isEmpty })
    }

    private func deliverID(_ transport: FakeSessionHostTransport) throws -> String {
        try XCTUnwrap(transport.sent(.deliver).first).decoded(DeliverRequest.self).id
    }

    // MARK: - Hello

    /// Every connection says Hello v2: the control one, a session's and a
    /// delivery's. A delivery to a v1 host — it has no Deliver — types
    /// nothing and reads as no session.
    func testHelloV2() async throws {
        XCTAssertEqual(SessionHostHello.protocolVersion, 2)
        let (_, _, _, transport) = try await hostedSession()
        let control = try XCTUnwrap(transports.first)
        for connection in [control, transport] {
            let hello = try XCTUnwrap(connection.sent(.hello).first).decoded(SessionHostHello.self)
            XCTAssertEqual(hello.version, 2)
        }
    }

    // MARK: - A v1 host (one an app update left running)

    /// A center on a v1-only host: its control connection refused Hello v2
    /// with the v1 host's real reply (an Error frame, then a closed
    /// connection) and said Hello v1 on a new one.
    private func v1HostedSession() async throws -> (TerminalCenter, TerminalSession, HostedTerminalSession, FakeSessionHostTransport) {
        v1Host = true
        let (center, s, hosted, transport) = try await hostedSession()
        // The pane's program turned bracketed paste on.
        transport.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[?2004h".utf8)))
        return (center, s, hosted, transport)
    }

    /// The v1 host refuses Hello v2 with an Error frame and closes; the
    /// client says Hello v1 on a new connection and is v1-only, so the
    /// launch, the list and the session's own connection speak v1 — no
    /// spawn of another host (it could not claim the socket).
    func testAV1HostIsSpokenToInV1() async throws {
        let (_, _, hosted, transport) = try await v1HostedSession()
        let refused = try XCTUnwrap(transports.first)
        XCTAssertEqual(try XCTUnwrap(refused.sent(.hello).first).decoded(SessionHostHello.self).version, 2)
        let control = try XCTUnwrap(transports.dropFirst().first)
        XCTAssertEqual(try XCTUnwrap(control.sent(.hello).first).decoded(SessionHostHello.self).version, 1)
        XCTAssertEqual(try XCTUnwrap(transport.sent(.hello).first).decoded(SessionHostHello.self).version, 1)
        XCTAssertEqual(transport.sent.map(\.type).prefix(2), [.hello, .launch])
        XCTAssertFalse(hosted.hostDelivers)

        let client = try XCTUnwrap(lastClient)
        XCTAssertFalse(client.speaksV2)
        let listed = try await client.list()
        XCTAssertEqual(listed, [], "list works on the v1 connection")
    }

    /// With a v1 host the composer's and an answer's lines are typed by the
    /// app into the run, as before v2: one bracketed paste as Input frames,
    /// then the app's own Return — never a Deliver.
    func testAV1HostKeepsTodaysTyping() async throws {
        let (center, s, _, transport) = try await v1HostedSession()
        let lines = SessionLineDelivery(terminalCenter: center)
        lines.refreshStates = { true }
        lines.hasHookState = { _ in true }

        let delivery = await lines.deliverLine("Fix the flaky test", key: .workchat(UUID()), sessionID: s.id) { _ in }

        XCTAssertEqual(delivery, .submitted)
        let typed = transport.sent(.input).flatMap(\.payload)
        let paste = [0x1B, 0x5B, 0x32, 0x30, 0x30, 0x7E] + Array("Fix the flaky test".utf8) + [0x1B, 0x5B, 0x32, 0x30, 0x31, 0x7E]
        XCTAssertEqual(typed, paste + [0x0D], "the paste, then the app's Return")
        XCTAssertTrue(transports.allSatisfy { $0.sent(.deliver).isEmpty }, "no Deliver to a v1 host")
    }

    /// With a v1 host the owner's close is the app's hang-up, as today: no
    /// Stop frame (a v1 host would skip it and never answer).
    func testAV1HostIsStoppedByTheHangUp() async throws {
        var signals: [(pid_t, Int32)] = []
        v1Host = true
        let client = makeClient()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        let center = TerminalCenter(signaller: ProcessGroupSignaller(
            signal: { signals.append(($0, $1)) }, isAlive: { _ in false }, sleep: { _ in }
        ))
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in false }
        center.sessionHost = client
        let s = try row()
        center.start(s, fresh: true)
        let hosted = try XCTUnwrap(center.process(for: s.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        let key = try XCTUnwrap(hosted.key)
        try XCTUnwrap(transports.last).push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil
        )))
        center.inputAnswersDialog = { _ in true }
        center.syncPromptHints()

        await center.close(sessionID: s.id)

        XCTAssertTrue(transports.allSatisfy { $0.sent(.stop).isEmpty && $0.sent(.promptHint).isEmpty })
        XCTAssertEqual(signals.map(\.1), [SIGHUP])
        XCTAssertEqual(signals.first?.0, 5150)
    }

    /// A v2 host that later replaced the v1 one is used as v2 again: the
    /// next control connection settles the version afresh.
    func testTheVersionIsSettledOnEachControlConnection() async throws {
        v1Host = true
        let client = makeClient()
        let first = await client.ensureRunning()
        XCTAssertTrue(first)
        XCTAssertFalse(client.speaksV2)

        v1Host = false
        try XCTUnwrap(transports.last).hangUp()
        _ = try await client.list()
        XCTAssertTrue(client.speaksV2)
    }

    // MARK: - An interrupted delivery

    /// The host took the Deliver, then its connection ended before the
    /// Delivered: the line may be in the prompt, so the answer reads as
    /// typed — never no session, which would also hand it to the brief.
    func testADroppedDeliveryConnectionMayHaveTyped() async throws {
        let (center, s, _, _) = try await hostedSession()
        let lines = SessionLineDelivery(terminalCenter: center)
        lines.refreshStates = { true }
        lines.hasHookState = { _ in true }

        let sending = Task { await lines.deliverLine("Ask #7 answered", key: .ask(7), sessionID: s.id) { _ in } }
        let connection = try await deliverTransport()
        connection.hangUp()
        let delivery = await sending.value

        XCTAssertEqual(delivery, .typed)
        XCTAssertTrue(center.pasteHints.contains(s.id), "the bar asks the owner to look and press Return")
    }

    /// A host that refuses the request (an Error frame) typed nothing: no
    /// session, the brief has it.
    func testARefusedDeliveryTypedNothing() async throws {
        let (center, s, _, _) = try await hostedSession()
        let sending = Task { await center.deliver("x", sessionID: s.id) { true } }
        let connection = try await deliverTransport()
        connection.push(.json(.error, SessionHostErrorMessage(message: "deliver: empty text")))
        let delivery = await sending.value
        XCTAssertEqual(delivery, .noSession)
    }

    // MARK: - Native lines (P25)

    /// A client whose control connection read the host's features.
    private func nativeClient(native: Bool) async -> SessionHostClient {
        hostFeatures = native ? [SessionHostHello.nativeLineFeature] : []
        let client = makeClient()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        XCTAssertEqual(client.hostSendsNative, native)
        return client
    }

    private func request(native: Bool) -> DeliverRequest {
        DeliverRequest(row: 1, run: "r", launch: 3, text: "Ask #7 answered", submitIf: true,
                       allowNative: native, conversation: native ? "conv-1" : "")
    }

    private static func idle() -> DeliverCheckReply { DeliverCheckReply(fresh: true, canSubmit: true) }

    /// A host that does not announce `native_line` gets today's paste
    /// request: no allow_native, no conversation.
    func testDeliverDropsAllowNativeForAnOldHost() async throws {
        let old = await nativeClient(native: false)
        let pasting = Task { try await old.deliver(self.request(native: true)) { Self.idle() } }
        let connection = try await deliverTransport()
        let sent = try XCTUnwrap(connection.sent(.deliver).first).decoded(DeliverRequest.self)
        XCTAssertFalse(sent.allowNative)
        XCTAssertEqual(sent.conversation, "")
        connection.push(.json(.delivered, DeliveredMessage(id: sent.id, outcome: "submitted")))
        let outcome = try await pasting.value
        XCTAssertEqual(outcome, .submitted)

        transports = []
        let current = await nativeClient(native: true)
        let native = Task { try await current.deliver(self.request(native: true)) { Self.idle() } }
        let nativeConnection = try await deliverTransport()
        let nativeSent = try XCTUnwrap(nativeConnection.sent(.deliver).first).decoded(DeliverRequest.self)
        XCTAssertTrue(nativeSent.allowNative)
        XCTAssertEqual(nativeSent.conversation, "conv-1")
        nativeConnection.push(.json(.delivered, DeliveredMessage(id: nativeSent.id, outcome: "submitted")))
        let nativeOutcome = try await native.value
        XCTAssertEqual(nativeOutcome, .submitted)
    }

    func testNativeDeliverWaits30Seconds() async throws {
        let client = await nativeClient(native: true)
        let clock = DeliverTestClock()
        client.deliverSleep = { await clock.sleep($0) }
        let sending = Task { try await client.deliver(self.request(native: true)) { Self.idle() } }
        let connection = try await deliverTransport()
        await waitUntil { !clock.slept.isEmpty }
        XCTAssertEqual(clock.slept, [.seconds(30)])
        connection.push(.json(.delivered, DeliveredMessage(id: try deliverID(connection), outcome: "submitted")))
        let outcome = try await sending.value
        XCTAssertEqual(outcome, .submitted)
        clock.fire()
    }

    func testPasteDeliverStillWaits15Seconds() async throws {
        let client = await nativeClient(native: true)
        let clock = DeliverTestClock()
        client.deliverSleep = { await clock.sleep($0) }
        let sending = Task { try await client.deliver(self.request(native: false)) { Self.idle() } }
        let connection = try await deliverTransport()
        await waitUntil { !clock.slept.isEmpty }
        XCTAssertEqual(clock.slept, [.seconds(15)])
        connection.push(.json(.delivered, DeliveredMessage(id: try deliverID(connection), outcome: "typed")))
        let outcome = try await sending.value
        XCTAssertEqual(outcome, .typed)
        clock.fire()
    }

    /// A native request that went out and then lost its connection, or got
    /// no answer in 30 s, may have reached the session: `.unknown`.
    func testBrokenNativeDeliverIsUnknown() async throws {
        let client = await nativeClient(native: true)
        let clock = DeliverTestClock()
        client.deliverSleep = { await clock.sleep($0) }

        let dropped = Task { try await client.deliver(self.request(native: true)) { Self.idle() } }
        let first = try await deliverTransport()
        first.hangUp()
        let droppedOutcome = try await dropped.value
        XCTAssertEqual(droppedOutcome, .unknown, "a closed connection")

        transports = []
        let silent = Task { try await client.deliver(self.request(native: true)) { Self.idle() } }
        _ = try await deliverTransport()
        await waitUntil { clock.waiting == 2 }
        clock.fire()
        let silentOutcome = try await silent.value
        XCTAssertEqual(silentOutcome, .unknown, "no answer within the 30 s limit")
    }

    /// A paste request keeps today's `deliveryInterrupted`, and so does a
    /// native one sent to a host without `native_line` (it went as a paste).
    func testBrokenPasteDeliverIsInterrupted() async throws {
        for (native, hostNative) in [(false, true), (true, false)] {
            transports = []
            let client = await nativeClient(native: hostNative)
            let sending = Task { try await client.deliver(self.request(native: native)) { Self.idle() } }
            let connection = try await deliverTransport()
            connection.hangUp()
            do {
                _ = try await sending.value
                XCTFail("allow_native \(native), host native_line \(hostNative): want deliveryInterrupted")
            } catch SessionHostError.deliveryInterrupted {
            } catch {
                XCTFail("allow_native \(native), host native_line \(hostNative): \(error)")
            }
        }
    }

    // MARK: - Deliver

    /// The host's re-check is answered from the app's state: `fresh` from
    /// the re-read, `can_submit` from the hooks and the permission prompt
    /// (`SessionLineDelivery`'s gates, PROJ-12), `answers_dialog` from the
    /// dialog the states show. The request names the run's row, run and
    /// launch and carries the pre-check; its Delivered decides the outcome.
    func testDeliverAnswersTheRecheckWithSessionControlState() async throws {
        let (center, s, hosted, _) = try await hostedSession()
        let lines = SessionLineDelivery(terminalCenter: center)
        lines.hasHookState = { _ in true }
        lines.needsApproval = { _ in false }
        var reads = 0
        lines.refreshStates = {
            reads += 1
            return reads == 1 // the read after the pause fails
        }
        var dialog = false
        center.inputAnswersDialog = { _ in dialog }

        let sending = Task { await lines.deliverLine("Ask #7 answered", key: .ask(7), sessionID: s.id) { _ in } }
        let connection = try await deliverTransport()
        let request = try XCTUnwrap(connection.sent(.deliver).first).decoded(DeliverRequest.self)
        let key = try XCTUnwrap(hosted.key)
        XCTAssertEqual(request.row, key.row)
        XCTAssertEqual(request.run, key.run)
        XCTAssertEqual(request.launch, 3)
        XCTAssertEqual(request.text, "Ask #7 answered")
        XCTAssertTrue(request.submitIf, "the hooks vouch for this run before the paste")
        XCTAssertFalse(request.holdIfPromptText)
        XCTAssertFalse(request.keepLineBreaks)
        XCTAssertEqual(request.settleMs, 500, "an answer's pause")

        dialog = true
        connection.push(.json(.deliverCheck, DeliverCheck(id: request.id)))
        await waitUntil { !connection.sent(.deliverCheckReply).isEmpty }
        let reply = try XCTUnwrap(connection.sent(.deliverCheckReply).first).decoded(DeliverCheckReply.self)
        XCTAssertEqual(reply, DeliverCheckReply(id: request.id, fresh: false, canSubmit: true, answersDialog: true))

        connection.push(.json(.delivered, DeliveredMessage(id: request.id, outcome: "typed", reason: "check_failed")))
        let delivery = await sending.value
        XCTAssertEqual(delivery, .typed)
        XCTAssertTrue(connection.closed)
    }

    /// #3700: a call that may be drawing its own dialog answers
    /// `answers_dialog` though the state still says working (Go
    /// `sessionstate.DialogUp`).
    func testDeliverCheckNamesATerminalDialog() async throws {
        let (center, s, _, _) = try await hostedSession()
        let lines = SessionLineDelivery(terminalCenter: center)
        lines.hasHookState = { _ in true }
        lines.refreshStates = { true }
        var dialog = false
        lines.needsApproval = { _ in dialog }
        center.terminalDialogMayBeUp = { _ in dialog }

        let sending = Task { await lines.deliverLine("line", key: .review(1), sessionID: s.id) { _ in } }
        let connection = try await deliverTransport()
        let id = try deliverID(connection)
        dialog = true
        connection.push(.json(.deliverCheck, DeliverCheck(id: id)))
        await waitUntil { !connection.sent(.deliverCheckReply).isEmpty }
        let reply = try XCTUnwrap(connection.sent(.deliverCheckReply).first).decoded(DeliverCheckReply.self)
        XCTAssertEqual(reply, DeliverCheckReply(id: id, fresh: true, canSubmit: false, answersDialog: true))
        connection.push(.json(.delivered, DeliveredMessage(id: id, outcome: "typed", reason: "cannot_submit")))
        let delivery = await sending.value
        XCTAssertEqual(delivery, .typed)
    }

    /// A DeliverCheck or a Delivered of another request on the connection
    /// is not this delivery's; a permission prompt the states show makes
    /// `can_submit` false.
    func testOnlyItsOwnCheckAndAnswerCount() async throws {
        let (center, s, _, _) = try await hostedSession()
        let lines = SessionLineDelivery(terminalCenter: center)
        lines.hasHookState = { _ in true }
        var approval = false
        lines.needsApproval = { _ in approval }
        lines.refreshStates = { true }

        let sending = Task { await lines.deliverLine("line", key: .review(1), sessionID: s.id) { _ in } }
        let connection = try await deliverTransport()
        let id = try deliverID(connection)
        connection.push(.json(.deliverCheck, DeliverCheck(id: "other")))
        connection.push(.json(.delivered, DeliveredMessage(id: "other", outcome: "submitted")))
        await Task.yield()
        XCTAssertTrue(connection.sent(.deliverCheckReply).isEmpty)

        approval = true
        connection.push(.json(.deliverCheck, DeliverCheck(id: id)))
        await waitUntil { !connection.sent(.deliverCheckReply).isEmpty }
        let reply = try XCTUnwrap(connection.sent(.deliverCheckReply).first).decoded(DeliverCheckReply.self)
        XCTAssertTrue(reply.fresh)
        XCTAssertFalse(reply.canSubmit, "a permission prompt after the pause")
        connection.push(.json(.delivered, DeliveredMessage(id: id, outcome: "submitted")))
        let delivery = await sending.value
        XCTAssertEqual(delivery, .submitted)
    }

    /// The host's `no_paste_mode`: nothing was typed, so the line goes to
    /// the clipboard — Desktop is a desktop host — with today's hint.
    func testNoPasteModeCopiesToThePasteboard() async throws {
        let (center, s, _, _) = try await hostedSession()
        var copied: [String] = []
        center.copyToClipboard = { copied.append($0) }

        let sending = Task { await center.deliver("Address it\nplease", sessionID: s.id, keepingLineBreaks: false) { true } }
        let connection = try await deliverTransport()
        connection.push(.json(.delivered, DeliveredMessage(id: try deliverID(connection), outcome: "no_paste_mode")))
        let delivery = await sending.value

        XCTAssertEqual(delivery, .copied)
        XCTAssertEqual(copied, ["Address itplease"], "cleaned as the paste would have been")
        XCTAssertTrue(center.clipboardHints.contains(s.id))
    }

    /// A phone line asks the host to hold it over text in the prompt
    /// (PROJ-16); the host's `held` is a held line, nothing typed.
    func testAPhoneLineIsHeldByTheHostOverPromptText() async throws {
        let (center, s, _, _) = try await hostedSession()
        let lines = SessionLineDelivery(terminalCenter: center)
        lines.refreshStates = { true }

        let sending = Task { await lines.deliverLine("from the phone", key: .input("a-1"), sessionID: s.id) { _ in } }
        let connection = try await deliverTransport()
        let request = try XCTUnwrap(connection.sent(.deliver).first).decoded(DeliverRequest.self)
        XCTAssertTrue(request.holdIfPromptText)
        XCTAssertTrue(request.keepFormat)
        connection.push(.json(.delivered, DeliveredMessage(id: request.id, outcome: "held", reason: "prompt_has_text")))
        let delivery = await sending.value

        XCTAssertEqual(delivery, .held)
        XCTAssertEqual(lines.heldKeys(sessionID: s.id), [.input("a-1")], "tried again on the next read")
    }

    // MARK: - Delivery events

    /// The host's events on the pane's connection drive its bars: a line
    /// left typed shows "press Return" (sharing the prompt when beside
    /// text); the next paste clears the bars. Another run's events change
    /// nothing.
    func testDeliveryEventsShowPaneHints() async throws {
        let (center, s, hosted, transport) = try await hostedSession()
        let key = try XCTUnwrap(hosted.key)

        transport.push(.json(.deliveryEvent, SessionHostDeliveryEvent(row: key.row, run: "another", kind: .leftTyped)))
        XCTAssertFalse(center.pasteHints.contains(s.id), "another run's event")

        transport.push(.json(.deliveryEvent, SessionHostDeliveryEvent(row: key.row, run: key.run, kind: .pasted)))
        transport.push(.json(.deliveryEvent, SessionHostDeliveryEvent(row: key.row, run: key.run, kind: .leftTyped, besideText: true)))
        XCTAssertTrue(center.pasteHints.contains(s.id))
        XCTAssertTrue(center.sharedPrompts.contains(s.id))
        XCTAssertTrue(center.promptHoldsText(s.id), "the phone's pre-check sees the line left typed")

        transport.push(.json(.deliveryEvent, SessionHostDeliveryEvent(row: key.row, run: key.run, kind: .pasted)))
        XCTAssertFalse(center.pasteHints.contains(s.id))
        XCTAssertFalse(center.sharedPrompts.contains(s.id))

        // An ask's answer shows its own bar, not the paste one.
        center.showAnswerHint(.typed, sessionID: s.id)
        transport.push(.json(.deliveryEvent, SessionHostDeliveryEvent(row: key.row, run: key.run, kind: .leftTyped)))
        XCTAssertFalse(center.pasteHints.contains(s.id))
        XCTAssertEqual(center.answerHints[s.id], .typed)
    }

    // MARK: - Stop and exit

    /// PROJ-18: an exit that followed the host's Stop — the owner stopped
    /// the session — is the app's, so no cleanup follows; a natural exit is
    /// the session's own.
    func testRequestedExitIsClosedByAppAndCleansNothing() async throws {
        for requested in [true, false] {
            transports = []
            let (center, s, _, transport) = try await hostedSession()
            var exits: [(Int64, Int32?, Bool)] = []
            center.onSessionExit = { exits.append(($0, $1, $2)) }

            transport.push(.json(.exit, SessionHostExit(code: 0, requested: requested)))

            XCTAssertEqual(exits.count, 1)
            XCTAssertEqual(exits.first?.0, s.id)
            XCTAssertEqual(exits.first?.2, requested, requested ? "the owner's stop" : "a natural exit")
        }
    }

    /// The owner's close is the host's Stop for the run's row, run and
    /// launch; the app signals nothing.
    func testCloseSendsTheHostsStop() async throws {
        var signals: [(pid_t, Int32)] = []
        let client = makeClient()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        let center = TerminalCenter(signaller: ProcessGroupSignaller(
            signal: { signals.append(($0, $1)) }, isAlive: { _ in true }, sleep: { _ in }
        ))
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in false }
        center.sessionHost = client
        let s = try row()
        center.start(s, fresh: true)
        let hosted = try XCTUnwrap(center.process(for: s.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        let key = try XCTUnwrap(hosted.key)
        let session = try XCTUnwrap(transports.last)
        session.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil, launch: 3
        )))
        let control = try XCTUnwrap(transports.first)
        var exits: [(Int64, Bool)] = []
        center.onSessionExit = { exits.append(($0, $2)) }

        var closed = false
        let closing = Task {
            await center.close(sessionID: s.id)
            closed = true
        }
        await waitUntil { !control.sent(.stop).isEmpty }
        let stop = try XCTUnwrap(control.sent(.stop).first).decoded(SessionHostStopRequest.self)
        XCTAssertEqual(stop, SessionHostStopRequest(row: key.row, run: key.run, launch: 3))
        await Task.yield()
        XCTAssertFalse(closed, "the close waits for the run's exit")
        session.push(.json(.exit, SessionHostExit(code: nil, requested: true)))
        await closing.value

        XCTAssertTrue(signals.isEmpty, "the host signals, not the app")
        XCTAssertEqual(exits.map(\.1), [true], "the owner's stop: closed by the app")
        XCTAssertNil(center.states[s.id])
    }

    /// The host types with the run's agent profile: a Codex row's launch
    /// says so, a shell's names none.
    func testALaunchNamesItsAgent() async throws {
        let (_, _, _, codex) = try await hostedSession(
            kind: .codex, launchArgs: AgentLaunchArgs(binary: "/Users/example/bin/codex", pathPrepend: "", args: [])
        )
        let codexLaunch = try XCTUnwrap(codex.sent(.launch).first).decoded(SessionHostLaunchRequest.self)
        XCTAssertEqual(codexLaunch.agent, "codex")

        transports = []
        let (_, _, _, shell) = try await hostedSession(kind: .shell)
        let shellLaunch = try XCTUnwrap(shell.sent(.launch).first).decoded(SessionHostLaunchRequest.self)
        XCTAssertEqual(shellLaunch.agent, "")
    }

    private struct RefusedFresh {
        let first: [String]
        let retry: [String]
        let asked: Int
        let hosted: HostedTerminalSession
        let undos: () -> Int
    }

    /// Start fresh of `kind`, launched through the CLI and refused as
    /// `row_running`: the environment of the first launch and of the retry,
    /// how often `launch-args` was asked, and the session with its undo count.
    private func refusedFresh(_ kind: TerminalSession.Kind) async throws -> RefusedFresh {
        transports = []
        let client = makeClient()
        let running = await client.ensureRunning()
        XCTAssertTrue(running)
        let center = TerminalCenter(signaller: Self.inertSignaller)
        center.shell = { "/bin/zsh" }
        center.sessionHost = client
        let s = try row(kind: kind)
        var asked: [Int64] = []
        center.agentLaunchArgs = { _, _, session in
            asked.append(session.rowID)
            return AgentLaunchArgs(binary: "/Users/example/bin/agent", pathPrepend: "", args: [], env: ["PREPARED=\(asked.count)"])
        }
        var undos = 0
        center.runMark = { _ in "100" } // an older run's, never this one's
        center.freshStartHooks[s.id] = .init(stillOwns: { true }, reclaim: { true }, undo: { undos += 1 })
        await center.launch(s, fresh: true)
        let hosted = try XCTUnwrap(center.process(for: s.id) as? HostedTerminalSession)
        await hosted.connecting?.value
        let first = try XCTUnwrap(transports.last)
        let firstEnv = try XCTUnwrap(first.sent(.launch).first).decoded(SessionHostLaunchRequest.self).env

        first.push(.json(.error, SessionHostErrorMessage(
            message: "launch: session row already running", code: SessionHostErrorMessage.rowRunning, run: "wake-run"
        )))
        await waitUntil { self.transports.last !== first && self.transports.last?.sent(.launch).isEmpty == false }
        let retry = try XCTUnwrap(transports.last?.sent(.launch).first).decoded(SessionHostLaunchRequest.self)
        XCTAssertEqual(Set(asked), [s.id])
        XCTAssertEqual(undos, 0)
        return RefusedFresh(first: firstEnv, retry: retry.env, asked: asked.count, hosted: hosted) { undos }
    }

    /// An agent the CLI prepares per session: the center asks `launch-args`
    /// for the row again, and the retry runs with that answer's environment,
    /// not the refused launch's. A run that then ends without its mark
    /// gives the replaced conversation back.
    func testAStartFreshRetryAsksForItsLaunchArgsAgain() async throws {
        let preparing = try XCTUnwrap(AgentKind.allCases.first { $0.row?.caps.preparesSession == true })
        let run = try await refusedFresh(XCTUnwrap(TerminalSession.Kind(rawValue: preparing.rawValue)))
        XCTAssertTrue(run.first.contains("PREPARED=1"))
        XCTAssertTrue(run.retry.contains("PREPARED=2"), "\(run.retry)")
        XCTAssertFalse(run.retry.contains("PREPARED=1"))
        XCTAssertEqual(run.asked, 2)

        let key = try XCTUnwrap(run.hosted.key)
        transports.last?.push(.json(.launched, SessionHostSessionInfo(
            row: key.row, run: key.run, pid: 5150, startedAtMs: 1, exited: false, code: nil, launch: 3
        )))
        transports.last?.push(.json(.exit, SessionHostExit(code: Int(GoSessionStartContract.runNotMarkedExit))))
        await waitUntil { run.undos() == 1 }
        XCTAssertTrue(run.hosted.neverStarted)
    }

    /// Only a hook plugin writes a run's mark. An agent that is prepared but
    /// has no plugin leaves none, so its run is never taken for a failed one.
    func testAPreparedAgentWithoutAHookPluginHasNoRunMark() async throws {
        XCTAssertEqual(AgentKind.agy.row?.caps.preparesSession, true)
        let agy = try await refusedFresh(.agy)
        XCTAssertNil(agy.hosted.runMark)
        let plugin = try await refusedFresh(.opencode)
        XCTAssertNotNil(plugin.hosted.runMark)
        agy.hosted.detachFromHost()
        plugin.hosted.detachFromHost()
    }

    /// Codex's arguments are the same for every conversation: its retry goes
    /// again as it is, with no second question that could newly fail.
    func testACodexStartFreshRetryAsksNothingAgain() async throws {
        let run = try await refusedFresh(.codex)
        XCTAssertEqual(run.asked, 1)
        XCTAssertTrue(run.retry.contains("PREPARED=1"))
        run.hosted.detachFromHost()
    }

    // MARK: - Input that is not the owner's (#1743)

    /// The app's input (the Interrupt's Esc) and the terminal's own replies
    /// (a device-attributes answer; focus reports go the same way) go as
    /// `inputTo` naming the run, so the host never counts them as the
    /// owner's draft and an ask's answer still gets its Return. The owner's
    /// keystrokes stay `input`, on the same connection.
    func testInputThatIsNotTheOwnersGoesAsInputTo() async throws {
        let (center, s, hosted, transport) = try await hostedSession()
        let key = try XCTUnwrap(hosted.key)
        let view = try XCTUnwrap(hosted.view as? PalettedTerminalView)

        XCTAssertTrue(center.sendInterrupt(sessionID: s.id))
        transport.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[c".utf8)))
        view.send(source: view, data: Array("y".utf8)[...])
        await drainMainQueueTurn()

        let inputTo = try transport.sent(.inputTo).map { try $0.decoded(SessionHostInputTo.self) }
        XCTAssertEqual(inputTo.count, 2)
        XCTAssertEqual(inputTo.first, SessionHostInputTo(row: key.row, run: key.run, launch: 3, data: Data([0x1B])))
        XCTAssertTrue(inputTo.allSatisfy { $0.row == s.id && $0.run == key.run && $0.launch == 3 })
        XCTAssertTrue(inputTo.last?.data.starts(with: Array("\u{1b}[?".utf8)) == true, "the DA reply")
        XCTAssertEqual(transport.sent(.input).map(\.payload), [Array("y".utf8)], "only the owner's key is input")
    }

    /// The bug's own trigger: with focus reporting on (DECSET 1004, as
    /// Claude Code sets it) a window focus change's reports go as `inputTo`.
    func testFocusReportsGoAsInputTo() async throws {
        let (_, _, hosted, transport) = try await hostedSession()
        let view = try XCTUnwrap(hosted.view as? PalettedTerminalView)
        transport.push(SessionHostFrame(type: .output, payload: Array("\u{1b}[?1004h".utf8)))

        let window = AlwaysKeyWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 500),
                                     styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        defer { window.close() }
        window.contentView?.addSubview(view)
        XCTAssertTrue(window.makeFirstResponder(view))
        XCTAssertTrue(window.makeFirstResponder(nil))
        XCTAssertTrue(window.makeFirstResponder(view))
        await drainMainQueueTurn()

        let sent = try transport.sent(.inputTo).flatMap { try Array($0.decoded(SessionHostInputTo.self).data) }
        XCTAssertTrue(String(bytes: sent, encoding: .utf8)?.hasSuffix("\u{1b}[O\u{1b}[I") == true, "the focus-out and focus-in reports")
        XCTAssertTrue(transport.sent(.input).isEmpty, "no report reads as the owner's typing")
    }

    /// The dialog hint goes on the pane's own (bound) connection.
    func testPromptHintsGoToTheRunsHost() async throws {
        let (center, s, hosted, transport) = try await hostedSession()
        center.inputAnswersDialog = { _ in true }

        center.syncPromptHints()

        let hint = try XCTUnwrap(transport.sent(.promptHint).first).decoded(SessionHostPromptHint.self)
        XCTAssertEqual(hint, SessionHostPromptHint(row: s.id, run: try XCTUnwrap(hosted.key).run, dialog: true))
    }
}

/// The delivery watchdog's clock: records each limit and suspends until
/// `fire` (no wall-clock wait).
@MainActor
private final class DeliverTestClock {
    private(set) var slept: [Duration] = []
    private var waiters: [CheckedContinuation<Void, Never>] = []
    /// Sleeps begun, fired or not.
    var waiting: Int { slept.count }

    func sleep(_ duration: Duration) async {
        slept.append(duration)
        await withCheckedContinuation { waiters.append($0) }
    }

    /// Every pending sleep ends.
    func fire() {
        let woken = waiters
        waiters = []
        woken.forEach { $0.resume() }
    }
}

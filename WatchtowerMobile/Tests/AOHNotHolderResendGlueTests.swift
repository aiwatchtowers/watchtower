import Foundation
import WatchtowerInterface
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile
@testable import WatchtowerSync

/// AOH Task 31: a press the hub refused `not_holder` (it wrote nothing) is sent once to the hub that holds the
/// lease now; a lease still naming the refusing hub is read again until it moves or the press's time is up, then
/// the refusal stands with its Retry. Writers of the press: only the hub the resend reaches; the refusing hub has
/// nothing to undo, so no race between the two.
@MainActor
final class AOHNotHolderResendGlueTests: XCTestCase {
    private let request = ActRequest(
        requestID: "req-aoh", target: DemoSeed.Inbox.waitingForMe, verb: .ref,
        params: ActParams(refKind: .inboxItem, refID: 301, refVerb: .resolve)
    )

    private func workspace() async throws -> AOHWorkspaceFixture {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats()
        return fixture
    }

    /// The holder's feed as drawn: a resend goes only to a hub whose feed shows the pressed card.
    private func showCards(on session: HubSession) {
        session.inbox.apply(DemoSeed.Inbox.feed(now: Date()))
    }

    private func queuedInboxActs(_ session: HubSession) -> Int {
        ((try? session.store.pendingActions()) ?? []).filter { $0.action.kind == .inboxAct }.count
    }

    /// Refuses the queued press `not_holder` and dismisses its row, each step once the Inbox's observation has shown
    /// the one before: a snapshot with the row still pending, delivered late, would read busy and swallow a Retry.
    private func refuseNotHolder(_ queued: PendingAction, on session: HubSession, press: Task<Void, Never>) async throws {
        try await pollBounded({ session.inbox.actions.contains { $0.id == queued.id } }, "the Inbox shows the queued row")
        session.inbox.transport.settle(actionID: queued.id, notHolder)
        await press.value
        _ = try session.store.dismissAction(id: queued.id)
        try await pollBounded({ !session.inbox.actions.contains { $0.id == queued.id } }, "the Inbox shows the row gone")
    }

    func testARefusalOnTheTowerIsSentToTheHostHoldingTheLease() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        let request = request
        let resend = Task { await fixture.env.resendNotHolder(from: AOHWorkspaceFixture.tower, { _ in request }, createdAt: fixture.now) }
        addTeardownBlock { resend.cancel() }
        try await poll({ self.queuedInboxActs(fixture.host) == 1 }, "the press queued on the host")
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0, "the refusing tower gets nothing")
    }

    /// The lease read still names the tower (the move is on its way): read again, then send to the new holder.
    func testALeaseStillOnTheRefusingHubIsReadAgainUntilItMoves() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.towerHost, lastWriter: AOHWorkspaceFixture.towerHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        var pauses = 0
        fixture.env.aohRecheckPause = { @MainActor in
            pauses += 1
            fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        }
        let request = request
        let resend = Task { await fixture.env.resendNotHolder(from: AOHWorkspaceFixture.tower, { _ in request }, createdAt: fixture.now) }
        addTeardownBlock { resend.cancel() }
        try await poll({ self.queuedInboxActs(fixture.host) == 1 }, "sent once the lease moved")
        XCTAssertEqual(pauses, 1)
    }

    /// The lease never moves and the press's time is up: the refusal stands (no write anywhere).
    func testALeaseThatNeverMovesSettlesTheRefusal() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.towerHost, lastWriter: AOHWorkspaceFixture.towerHost)
        await fixture.env.refreshWorkspace()
        let created = fixture.now
        fixture.now = created.addingTimeInterval(AOHOverlayMatcher.expiry + 1)
        fixture.lease(holder: AOHWorkspaceFixture.towerHost, lastWriter: AOHWorkspaceFixture.towerHost)
        let resent = await fixture.env.resendNotHolder(from: AOHWorkspaceFixture.tower, { [request] _ in request }, createdAt: created)
        XCTAssertFalse(resent)
        XCTAssertEqual(queuedInboxActs(fixture.host), 0)
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0)
    }

    /// Card ids are each host's own: a holder whose feed lacks the pressed card (or shows it as another content)
    /// gets nothing, and the refusal stands with its Retry where it was pressed.
    func testAHolderWithoutThePressedCardGetsNothing() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        let resent = await fixture.env.resendNotHolder(from: AOHWorkspaceFixture.tower, { [request] _ in request }, createdAt: fixture.now)
        XCTAssertFalse(resent, "no card on the holder")

        showCards(on: fixture.host)
        let other = ActRequest(
            requestID: "req-other", target: DemoSeed.Inbox.waitingForMe, verb: .ref,
            params: ActParams(contentHash: "another-content", refKind: .inboxItem, refID: 301, refVerb: .resolve)
        )
        let resentOther = await fixture.env.resendNotHolder(from: AOHWorkspaceFixture.tower, { _ in other }, createdAt: fixture.now)
        XCTAssertFalse(resentOther, "the same id drawn as other content is another card")
        XCTAssertEqual(queuedInboxActs(fixture.host), 0)
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0)
    }

    /// A row press carries no content hash: it goes only to a holder whose card holds the same ref (inbox item ids
    /// are the same on both hosts), and a press naming nothing it acts on is never sent.
    func testARowPressGoesOnlyToAHolderWhoseCardHoldsTheRef() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        let center = fixture.host.inbox
        XCTAssertTrue(center.carries(request))
        let otherRef = ActRequest(
            requestID: "req-ref", target: DemoSeed.Inbox.waitingForMe, verb: .ref,
            params: ActParams(refKind: .inboxItem, refID: 999_999, refVerb: .resolve)
        )
        XCTAssertFalse(center.carries(otherRef), "another item under the same card id")
        let bare = ActRequest(requestID: "req-bare", target: DemoSeed.Inbox.waitingForMe, verb: .ref, params: ActParams())
        XCTAssertFalse(center.carries(bare), "a press naming nothing is never sent on")
        let approval = ActRequest(
            requestID: "req-appr", target: DemoSeed.Inbox.waitingForMe, verb: .approval,
            params: ActParams(approvalVerb: .approve, argsSHA256: "other-args")
        )
        XCTAssertFalse(center.carries(approval), "a card with no such approval")

        // Agent actions are each host's own (`(host, origin_id)`): the holder's `a<id>` with the same arguments' hash
        // is still another action, so an approval is never carried.
        let sameArgs = ActRequest(
            requestID: "req-appr-2", target: DemoSeed.Inbox.slackProposal, verb: .approval,
            params: ActParams(approvalVerb: .approve, argsSHA256: "args-101")
        )
        XCTAssertNotNil(center.feed?.cards.first { $0.id == DemoSeed.Inbox.slackProposal }, "the demo feed holds the approval card")
        XCTAssertFalse(center.carries(sameArgs), "an approval is never sent to another hub")
    }

    /// A live approval press refused `not_holder` is never handed to the resend: its refusal shows here, with Retry.
    func testTheCenterNeverHandsAnApprovalToTheHook() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        var hooked = 0
        center.resendNotHolder = { _, _ in
            hooked += 1
            return true
        }
        let approval = ActRequest(
            requestID: "", target: DemoSeed.Inbox.slackProposal, verb: .approval,
            params: ActParams(approvalVerb: .approve, argsSHA256: "args-101")
        )
        let press = Task { await center.press { ActRequest(requestID: $0, target: approval.target, verb: approval.verb, params: approval.params) } }
        try await poll({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        _ = await press.value
        XCTAssertEqual(hooked, 0)
        guard case .refused? = center.rowState(InboxPress.row(of: approval)) else {
            return XCTFail("the refusal stands on the card")
        }
    }

    /// The resend carries a request_id derived from the refused press's, never a fresh one: a second send of it (a
    /// relaunch's reroute of the same refused row) is the same request in the holder's tower ledger.
    func testTheResendKeepsTheRefusedPressRequestID() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        var resent: ActRequest?
        center.resendNotHolder = { build, _ in
            resent = build("fresh-id-from-the-holder-client")
            return true
        }
        let request = request
        let press = Task { await center.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) } }
        try await poll({ hub.requests.count == 1 }, "pressed")
        let original = try XCTUnwrap(hub.requests.first?.requestID)
        hub.transport.settle(actionID: "act-1", .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        _ = await press.value
        XCTAssertEqual(resent?.requestID, "\(original):resend")
        XCTAssertEqual(resent?.params, request.params)
        XCTAssertEqual(InboxPress.resent(request, requestID: original)("x").requestID, resent?.requestID, "the reroute's id is the same")
    }

    /// A live press sent on to the holder dismisses this hub's failed `not_holder` row for it, whether the row
    /// landed while the resend ran or after it: a relaunch then finds no row and sends nothing on again.
    func testALiveResendDismissesTheRefusedRowSoARelaunchSendsNothing() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        var dismissed: [String] = []
        center.use(dismiss: { dismissed.append($0) }, retryUndelivered: { _ in })
        let request = request
        var hooked = 0
        var duringResend: PendingAction?
        center.resendNotHolder = { _, _ in
            hooked += 1
            // The refused row lands while the resend runs: `reroute` skips it, the press's row being in flight.
            if let row = duringResend { center.receive(InboxReplicaSnapshot(actions: [row])) }
            return true
        }
        let press = Task { await center.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) } }
        try await poll({ hub.requests.count == 1 }, "pressed")
        let original = try XCTUnwrap(hub.requests.first?.requestID)
        duringResend = try refusedRow(id: "act-1", requestID: original)
        hub.transport.settle(actionID: "act-1", .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        _ = await press.value
        XCTAssertEqual(hooked, 1)
        XCTAssertEqual(dismissed, ["act-1"], "the row that landed during the resend goes")
        XCTAssertTrue(center.actions.isEmpty)

        // The same row read again (an observation that ran before the dismiss): dismissed, never sent on.
        let late = try refusedRow(id: "act-late", requestID: original)
        center.receive(InboxReplicaSnapshot(actions: [late]))
        XCTAssertEqual(dismissed, ["act-1", "act-late"])
        XCTAssertEqual(hooked, 1, "a row of a press already sent on is not sent again")

        // A relaunch: a fresh center over the replica with the dismissed rows gone sends nothing.
        let relaunched = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
        var relaunchHooked = 0
        relaunched.resendNotHolder = { _, _ in
            relaunchHooked += 1
            return true
        }
        relaunched.receive(InboxReplicaSnapshot(actions: [duringResend, late].compactMap { $0 }.filter { !dismissed.contains($0.id) }))
        XCTAssertEqual(relaunchHooked, 0)
    }

    /// The holder's outbox could not queue the resend (a local write failure there): nothing reached the holder, so
    /// the refusing hub's failed row stays, with its refusal and Retry, never dismissed.
    func testAResendTheHolderCouldNotQueueKeepsTheRefusedRow() async throws {
        let source = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let holder = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(source)
        let holderCenter = try await startedInboxCenter(holder)
        holder.fail(true)
        var dismissed: [String] = []
        center.use(dismiss: { dismissed.append($0) }, retryUndelivered: { _ in })
        var duringResend: PendingAction?
        var resent: [Bool] = []
        center.resendNotHolder = { build, _ in
            if let row = duringResend { center.receive(InboxReplicaSnapshot(actions: [row])) }
            let sent = await holderCenter.press(build, isResend: true)
            resent.append(sent)
            return sent
        }
        let request = request
        let press = Task { await center.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) } }
        try await poll({ source.requests.count == 1 }, "pressed")
        duringResend = try refusedRow(id: "act-1", requestID: try XCTUnwrap(source.requests.first?.requestID))
        source.transport.settle(actionID: "act-1", .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        _ = await press.value
        XCTAssertEqual(resent, [false], "nothing was queued on the holder")
        XCTAssertTrue(holder.requests.isEmpty)
        XCTAssertEqual(dismissed, [], "the refusing hub's row is the only record of the press: it stays")
        XCTAssertEqual(center.actions.map(\.id), ["act-1"])
        guard case .refused? = center.rowState(InboxPress.row(of: request)) else {
            return XCTFail("the refusal stands on the refusing hub's row")
        }
    }

    /// A live press this hub refused, sent on to a holder that queued it and settled it with `settlement`.
    private struct Resent {
        let center: InboxCenter
        let holder: InboxCenter
        let original: String
        let sent: [Bool]
        let dismissed: [String]
    }

    private func resentAndSettled(_ settlement: InboxActSettlement) async throws -> Resent {
        let source = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let holder = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(source)
        let holderCenter = try await startedInboxCenter(holder)
        var dismissed: [String] = []
        center.use(dismiss: { dismissed.append($0) }, retryUndelivered: { _ in })
        var duringResend: PendingAction?
        var resent: [Bool] = []
        center.resendNotHolder = { build, _ in
            if let row = duringResend { center.receive(InboxReplicaSnapshot(actions: [row])) }
            let sent = await holderCenter.press(build, isResend: true)
            resent.append(sent)
            return sent
        }
        let request = request
        let press = Task { await center.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) } }
        try await pollBounded({ source.requests.count == 1 }, "pressed")
        let original = try XCTUnwrap(source.requests.first?.requestID)
        duringResend = try refusedRow(id: "act-1", requestID: original)
        source.transport.settle(actionID: "act-1", .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        try await pollBounded({ holder.requests.count == 1 }, "sent to the holder")
        holder.transport.settle(actionID: "act-1", settlement)
        _ = await press.value
        return Resent(center: center, holder: holderCenter, original: original, sent: resent, dismissed: dismissed)
    }

    /// The holder queued and applied the resend: it counts as sent, so the refusing hub shows no refusal (a Retry
    /// there would send the press a second time) and its failed row goes.
    func testAResendTheHolderAppliedLeavesNoRefusal() async throws {
        let run = try await resentAndSettled(.applied(result: nil))
        XCTAssertEqual(run.sent, [true], "the holder queued it")
        XCTAssertEqual(run.dismissed, ["act-1"])
        XCTAssertNil(run.center.rowState(InboxPress.row(of: request)), "no refusal and no Retry: the holder applied it")
    }

    /// The lease moved again while the resend ran (the Mac came back) and the holder refused it `not_holder` too: it
    /// wrote nothing there, so it does not count as sent. The refusing hub keeps its row with Retry; the holder's own
    /// failed row goes when it lands, so a relaunch does not send the press on from there as well.
    func testAResendRefusedNotHolderKeepsTheRefusedRow() async throws {
        let run = try await resentAndSettled(.refused(code: .notHolder, sentence: "Another host holds the workspace."))
        XCTAssertEqual(run.sent, [false], "the holder wrote nothing")
        XCTAssertEqual(run.dismissed, [], "the press's record stays")
        guard case .refused? = run.center.rowState(InboxPress.row(of: request)) else {
            return XCTFail("the refusal stands where it was pressed")
        }

        var dismissed: [String] = []
        var sentOn = 0
        run.holder.use(dismiss: { dismissed.append($0) }, retryUndelivered: { _ in })
        run.holder.resendNotHolder = { _, _ in
            sentOn += 1
            return true
        }
        run.holder.receive(InboxReplicaSnapshot(actions: [try refusedRow(id: "act-resend", requestID: "\(run.original):resend")]))
        XCTAssertEqual(dismissed, ["act-resend"])
        for _ in 0 ..< 20 { await Task.yield() }
        XCTAssertEqual(sentOn, 0, "never sent on from the holder")
    }

    private func refusedRow(id: String, requestID: String) throws -> PendingAction {
        let pressed = ActRequest(requestID: requestID, target: request.target, verb: request.verb, params: request.params)
        let at = Date()
        return PendingAction(
            id: id,
            action: ActionRequestPayload(
                id: id, kind: .inboxAct, entityID: nil, params: try HubTransport.wireParams(pressed),
                createdAt: at, deviceID: "phone"
            ),
            entityRecordName: nil, createdAt: at, state: .failed, errorMessage: "Another host holds the workspace.",
            reason: .notSupported, result: ["code": .string("not_holder")], echoStatus: nil, actionSeq: nil, epoch: nil,
            delivery: nil, undeliveredReason: nil
        )
    }

    /// The tap's time bounds the lease recheck: the center passes the time the owner pressed, not the refusal's.
    func testTheCenterPassesThePressTime() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        let pressed = Date(timeIntervalSince1970: 1_000)
        center.pressClock = { pressed }
        var passed: Date?
        center.resendNotHolder = { _, at in
            passed = at
            return true
        }
        let request = request
        let press = Task { await center.press { _ in request } }
        try await poll({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        _ = await press.value
        XCTAssertEqual(passed, pressed)
    }

    /// A hub outside any workspace never resends: its refusal shows as it is.
    func testNoWorkspaceNoResend() async throws {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats(towerLinked: false, hostLinked: false)
        let resent = await fixture.env.resendNotHolder(from: AOHWorkspaceFixture.tower, { [request] _ in request }, createdAt: fixture.now)
        XCTAssertFalse(resent)
    }

    /// The center's hook: a `not_holder` refusal goes to `resendNotHolder` and the row stays busy, never refused;
    /// a resent press refused again settles where it is (one resend per press).
    func testTheCenterHandsNotHolderToTheHookOnce() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        var hooked = 0
        center.resendNotHolder = { _, _ in
            hooked += 1
            return true
        }
        let request = request
        let press = Task { await center.press { _ in request } }
        try await poll({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        _ = await press.value
        XCTAssertEqual(hooked, 1)
        XCTAssertNil(center.rowState(InboxPress.row(of: request)), "the resend owns the outcome: no refusal here")

        let again = Task { await center.press({ _ in request }, isResend: true) }
        try await poll({ hub.requests.count == 2 }, "the resent press")
        hub.transport.settle(actionID: "act-2", .refused(code: .notHolder, sentence: "Another host holds the workspace."))
        _ = await again.value
        XCTAssertEqual(hooked, 1, "a resend is never sent on")
        guard case .refused? = center.rowState(InboxPress.row(of: request)) else {
            return XCTFail("the second refusal stands on the row")
        }
    }

    // MARK: - One press id per tap (shared press key spec §4.1, §5)

    private let notHolder = InboxActSettlement.refused(code: .notHolder, sentence: "Another host holds the workspace.")

    /// The resend carries the tap's press id (one press on both hubs), under its own `<original>:resend` delivery.
    func testTheResendCarriesTheTapsPressID() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        var resent: ActRequest?
        center.resendNotHolder = { build, _ in
            resent = build("fresh-id-from-the-holder-client")
            return true
        }
        let request = request
        let press = Task { await center.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) } }
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        let original = hub.requests[0]
        let pressID = try XCTUnwrap(original.pressID, "the tap mints a press id")
        hub.transport.settle(actionID: "act-1", notHolder)
        _ = await press.value
        XCTAssertEqual(resent?.pressID, pressID)
        XCTAssertEqual(resent?.requestID, "\(original.requestID):resend")
    }

    /// The resend's answer is lost (the holder applied it, the phone saw no queue), the refusal stays with Retry, and
    /// the lease is back on the refusing hub: its Retry carries the same press id, so the towers' lookup answers it
    /// from the record and the press runs once.
    func testALostResendAnswerAndARetryApplyThePressOnce() async throws {
        let source = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(source)
        let ledger = FakePressLedger()
        center.resendNotHolder = { build, _ in
            _ = ledger.answer(build("holder-delivery"), holder: true)
            return false
        }
        let request = request
        let press = Task { await center.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) } }
        try await pollBounded({ source.requests.count == 1 }, "pressed")
        ledger.settle(source, actionID: "act-1", source.requests[0], holder: false)
        _ = await press.value
        let pressID = try XCTUnwrap(source.requests[0].pressID)
        XCTAssertEqual(ledger.applies(pressID), 1, "the holder applied it")

        guard case let .refused(_, retry)? = center.rowState(InboxPress.row(of: request)) else {
            return XCTFail("the refusal stays with its Retry")
        }
        let again = Task { await center.retry(retry) }
        try await pollBounded({ source.requests.count == 2 }, "the Retry sent")
        XCTAssertEqual(source.requests[1].pressID, pressID)
        ledger.settle(source, actionID: "act-2", source.requests[1], holder: true)
        _ = await again.value
        XCTAssertEqual(ledger.applies(pressID), 1, "answered from the record, never applied twice")
        XCTAssertNil(center.rowState(InboxPress.row(of: request)))
    }

    /// A skewed pair (the host does not announce `press_ids`): the tower's live press is refused `not_holder` and
    /// left there, kept with its Retry.
    private func skewRefusal() async throws -> (AOHWorkspaceFixture, String) {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats(hostCapabilities: HeartbeatCapabilities(inbox: "on"))
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        XCTAssertEqual(fixture.env.pressIDsGate(), .skew)
        let tower = fixture.tower
        let request = request
        let press = Task {
            _ = await tower.inbox.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) }
        }
        try await pollBounded({ self.queuedInboxActs(tower) == 1 }, "queued on the tower")
        let queued = try XCTUnwrap(try tower.store.pendingActions().first { $0.action.kind == .inboxAct })
        try await refuseNotHolder(queued, on: tower, press: press)
        try await pollBounded({ self.retry(tower, InboxPress.row(of: request)) != nil }, "the refusal stays with its Retry")
        return (fixture, try XCTUnwrap(InboxPress.request(of: queued)?.pressID))
    }

    private func retry(_ session: HubSession, _ row: String) -> InboxRetry? {
        if case let .refused(_, retry)? = session.inbox.rowState(row) { return retry }
        return nil
    }

    /// A hub that does not announce `press_ids` (an older build) could apply the press a second time: no resend to
    /// it; the refusal stands where it was pressed, with its Retry.
    func testNoResendWhenAHubLacksPressIDs() async throws {
        let (fixture, _) = try await skewRefusal()
        XCTAssertEqual(queuedInboxActs(fixture.host), 0, "the host gets nothing")
        guard case .resend? = retry(fixture.tower, InboxPress.row(of: request)) else { return XCTFail("a resend Retry") }
    }

    /// During the skew the Retry goes to the refusing hub only; the other hub never sees the press.
    func testAPressDuringSkewGoesToOneHostOnly() async throws {
        let (fixture, pressID) = try await skewRefusal()
        let tower = fixture.tower
        let rowRetry = try XCTUnwrap(retry(tower, InboxPress.row(of: request)))
        let again = Task { await tower.inbox.retry(rowRetry) }
        try await pollBounded({ self.queuedInboxActs(tower) == 1 }, "the Retry queued on the tower")
        let queued = try XCTUnwrap(try tower.store.pendingActions().first { $0.action.kind == .inboxAct })
        XCTAssertEqual(InboxPress.request(of: queued)?.pressID, pressID, "the same press")
        tower.inbox.transport.settle(actionID: queued.id, .applied(result: nil))
        _ = await again.value
        XCTAssertEqual(queuedInboxActs(fixture.host), 0, "the host never got the press")
    }

    /// A queued press refused `not_holder` on the tower while the pair is skewed, the host's Inbox on screen: the
    /// reroute does not send it, and the tower's row keeps the refusal with its Retry (spec §2), no "not applied"
    /// line on the host.
    func testAQueuedPressDuringSkewKeepsItsRefusal() async throws {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats(hostCapabilities: HeartbeatCapabilities(inbox: "on"))
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host's Inbox on screen")
        try await assertQueuedRefusalKept(fixture, at: fixture.now)
    }

    /// The same with the host's heartbeat never arriving within the press's time (spec §5).
    func testAQueuedPressWhoseHeartbeatNeverArrivesKeepsItsRefusal() async throws {
        let defaults = try makeDefaults()
        AOHWorkspaceFixture.remember(in: defaults)
        let fixture = try AOHWorkspaceFixture(self, defaults: defaults)
        try await fixture.publishHeartbeat(AOHWorkspaceFixture.tower)
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host's Inbox on screen")
        let created = fixture.now
        fixture.env.aohRecheckPause = { @MainActor in
            fixture.now = fixture.now.addingTimeInterval(AOHOverlayMatcher.expiry + 1)
        }
        try await assertQueuedRefusalKept(fixture, at: created)
    }

    /// The row kept by skew (or a heartbeat that never came) is replayed by a relaunched app after the press's time
    /// ran out, the host's Inbox on screen: the policy settles at once, nothing goes to either hub, and the tower's row
    /// keeps the refusal with its Retry; no "not applied" line (spec §2, §5).
    func testAKeptQueuedRefusalReplayedAfterTheExpiryStaysWithRetry() async throws {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats(hostCapabilities: HeartbeatCapabilities(inbox: "on"))
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host's Inbox on screen")
        try await assertQueuedRefusalKept(fixture, at: fixture.now.addingTimeInterval(-AOHOverlayMatcher.expiry - 1))
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0, "nothing sent from the tower either")
    }

    /// A press that sat in the outbox past its time and only now gets its first `not_holder`, on a pair where both
    /// hubs announce `press_ids`: nothing keeps it, so it is dropped visibly as main does — the "not applied" line on
    /// the host's Inbox on screen, the tower's row dismissed, nothing sent to either hub.
    func testAQueuedPressPastItsTimeOnAConfirmedPairIsDroppedVisibly() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        XCTAssertEqual(fixture.env.pressIDsGate(), .on)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host's Inbox on screen")
        let pressed = ActRequest(requestID: "req-late", pressID: "press-late", target: request.target, verb: request.verb, params: request.params)
        let tower = fixture.tower
        let created = fixture.now.addingTimeInterval(-AOHOverlayMatcher.expiry - 1)
        tower.inbox.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-late", at: created)]))
        try await pollBounded({ fixture.host.inbox.notice != nil }, "the Inbox on screen says so")
        XCTAssertEqual(fixture.host.inbox.notice, InboxPhoneText.queuedPressDropped(hub: tower.hubName ?? ""))
        try await pollBounded({ tower.inbox.actions.isEmpty }, "the tower's row dismissed")
        XCTAssertEqual(queuedInboxActs(fixture.host), 0)
        XCTAssertEqual(queuedInboxActs(tower), 0)
    }

    /// A relaunch replays a refused row past its time, on a pair where both hubs announce `press_ids`, while the host
    /// still holds the resend of the same press (sent before the app was killed, its applied echo not in yet): the
    /// press may apply there, so no "not applied" line invites a new press; the tower keeps the refusal with its Retry
    /// under the same press id, and nothing more is sent to either hub.
    func testAReplayedRefusalWhoseResendTheHolderHoldsIsNotDroppedAsNotApplied() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        XCTAssertEqual(fixture.env.pressIDsGate(), .on)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host's Inbox on screen")
        let pressed = ActRequest(requestID: "req-queued", pressID: "press-queued", target: request.target, verb: request.verb, params: request.params)
        let host = fixture.host
        let resend = Task { await host.inbox.press(InboxPress.resent(pressed, requestID: "req-queued"), isResend: true) }
        addTeardownBlock { resend.cancel() }
        try await pollBounded({ self.queuedInboxActs(host) == 1 }, "the earlier resend held by the host")
        try await assertQueuedRefusalKept(fixture, at: fixture.now.addingTimeInterval(-AOHOverlayMatcher.expiry - 1), hostActs: 1)
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0, "nothing sent from the tower either")
        // The host's answer comes in: the press applied there, so the tower's kept refusal goes (spec §5 case 2).
        let held = try XCTUnwrap(try host.store.pendingActions().first { $0.action.kind == .inboxAct })
        host.inbox.transport.settle(actionID: held.id, .applied(result: nil))
        _ = await resend.value
        try await pollBounded({ fixture.tower.inbox.rowState(InboxPress.row(of: self.request)) == nil }, "the refusal goes")
        XCTAssertNil(fixture.host.inbox.notice)
    }

    /// The host holds a resend of the queued press (`press-queued`, sent before the app was killed): `resend` ends it.
    private func holdResendOnHost(_ fixture: AOHWorkspaceFixture) async throws -> Task<Bool, Never> {
        let pressed = ActRequest(requestID: "req-queued", pressID: "press-queued", target: request.target, verb: request.verb, params: request.params)
        let host = fixture.host
        let resend = Task { await host.inbox.press(InboxPress.resent(pressed, requestID: "req-queued"), isResend: true) }
        addTeardownBlock { resend.cancel() }
        try await pollBounded({ self.queuedInboxActs(host) == 1 }, "the earlier resend held by the host")
        return resend
    }

    /// A relaunch inside the press's time, the host's feed not read yet (no cards, so `carries` is false), while the host holds a
    /// resend of the press: no "not applied" line, the refusal kept with its same-id Retry, nothing sent.
    func testARerouteTheHolderCannotCarryYetKeepsTheRefusalWhileItHoldsTheResend() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.pressIDsGate(), .on)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host's Inbox on screen")
        XCTAssertEqual(fixture.host.inbox.feed?.cards.isEmpty ?? true, true, "the host's feed not read yet")
        _ = try await holdResendOnHost(fixture)
        try await assertQueuedRefusalKept(fixture, at: fixture.now, hostActs: 1)
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0)
    }

    /// The lease names the tower, then moves to the host while the recheck crosses the press's time (`.settle`), the
    /// host's Inbox on screen by then.
    private func settleAfterTheLeaseWait(_ fixture: AOHWorkspaceFixture) async {
        fixture.lease(holder: AOHWorkspaceFixture.towerHost, lastWriter: AOHWorkspaceFixture.towerHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        fixture.env.aohRecheckPause = { @MainActor in
            fixture.now = fixture.now.addingTimeInterval(AOHOverlayMatcher.expiry + 1)
            fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        }
    }

    /// The lease wait settles (its time crossed) while the host holds a resend of the press: kept with its Retry.
    func testALeaseWaitThatSettlesKeepsTheRefusalWhileTheHolderHoldsTheResend() async throws {
        let fixture = try await workspace()
        _ = try await holdResendOnHost(fixture)
        let created = fixture.now
        await settleAfterTheLeaseWait(fixture)
        try await assertQueuedRefusalKept(fixture, at: created, hostActs: 1)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host's Inbox on screen")
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0)
    }

    /// The same settle with no resend anywhere: dropped visibly, as main does.
    func testALeaseWaitThatSettlesWithNoResendIsDroppedVisibly() async throws {
        let fixture = try await workspace()
        let created = fixture.now
        await settleAfterTheLeaseWait(fixture)
        let pressed = ActRequest(requestID: "req-queued", pressID: "press-queued", target: request.target, verb: request.verb, params: request.params)
        let tower = fixture.tower
        tower.inbox.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-queued", at: created)]))
        try await pollBounded({ fixture.host.inbox.notice != nil }, "the Inbox on screen says so")
        XCTAssertEqual(fixture.host.inbox.notice, InboxPhoneText.queuedPressDropped(hub: tower.hubName ?? ""))
        try await pollBounded({ tower.inbox.actions.isEmpty }, "the tower's row dismissed")
        XCTAssertEqual(queuedInboxActs(fixture.host), 0)
        XCTAssertEqual(queuedInboxActs(tower), 0)
    }

    /// The same settle on a pair whose `press_ids` support was never confirmed (the host's heartbeat lacks it): the
    /// lease wait (`.recheckLease`, no heartbeat wait) crossing the press's time keeps the refusal with its Retry,
    /// never the "not applied" line.
    func testALeaseWaitThatSettlesOnAnUnconfirmedPairKeepsTheRefusal() async throws {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats(hostCapabilities: HeartbeatCapabilities(inbox: "on"))
        let created = fixture.now
        await settleAfterTheLeaseWait(fixture)
        XCTAssertEqual(fixture.env.pressIDsGate(), .skew)
        try await assertQueuedRefusalKept(fixture, at: created)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host's Inbox on screen")
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0)
    }

    /// A press queued on the host, refused `not_holder` after the host was removed from the workspace, on a pair whose
    /// `press_ids` support was never confirmed: the removal settles at once (not the press's time running out), so it
    /// is dropped visibly on the tower's Inbox as before, never kept on the removed host, which offers only Forget.
    func testARefusalOnARemovedHostWithAnUnconfirmedPairIsDroppedVisibly() async throws {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats(hostCapabilities: HeartbeatCapabilities(inbox: "on"))
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        fixture.removeHost()
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.workspaceListing?.removed, true)
        XCTAssertEqual(fixture.env.pressIDsGate(), .skew)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.tower, "the tower's Inbox on screen")

        let pressed = ActRequest(requestID: "req-queued", pressID: "press-queued", target: request.target, verb: request.verb, params: request.params)
        let host = fixture.host
        host.inbox.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-queued", at: fixture.now)]))
        try await pollBounded({ fixture.tower.inbox.notice != nil }, "the tower's Inbox says so")
        XCTAssertEqual(fixture.tower.inbox.notice, InboxPhoneText.queuedPressDropped(hub: host.hubName ?? ""))
        try await pollBounded({ host.inbox.actions.isEmpty }, "the removed host's row dismissed")
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0)
    }

    /// Three hubs, the holder's session not open this launch (`unopenedHubIDs`), a third hub's Inbox on screen: a
    /// resend of the queued press may sit in the holder's outbox from an earlier launch, so the tower keeps its refusal
    /// with its same-id Retry and the Inbox on screen says nothing (no invitation to press again under a new id).
    func testAQueuedRefusalWithTheHolderUnopenedStaysOnAThirdHub() async throws {
        let defaults = try makeDefaults()
        AOHWorkspaceFixture.remember(in: defaults)
        let fixture = try AOHWorkspaceFixture(self, defaults: defaults)
        try await fixture.publishHeartbeats()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        let third = try fixture.addSession(TestHub.home, test: self)
        fixture.env.dropSession(AOHWorkspaceFixture.host)
        fixture.env.activate(TestHub.home)
        XCTAssertNil(fixture.env.aohPair, "the holder's session is not open")
        XCTAssertEqual(fixture.env.inboxSession.hubID, TestHub.home, "the third hub's Inbox on screen")

        let pressed = ActRequest(requestID: "req-queued", pressID: "press-queued", target: request.target, verb: request.verb, params: request.params)
        let tower = fixture.tower
        tower.inbox.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-queued", at: fixture.now)]))
        XCTAssertFalse(tower.inbox.rerouting.isEmpty, "the reroute started")
        try await pollBounded({ tower.inbox.rerouting.isEmpty }, "the reroute ended")
        XCTAssertNil(third.inbox.notice, "no \"not applied\" line")
        XCTAssertEqual(tower.inbox.actions.map(\.id), ["act-queued"], "the refused row stays")
        guard case let .resend(kept, _)? = retry(tower, InboxPress.row(of: request)) else {
            return XCTFail("the refusal with its Retry: \(String(describing: tower.inbox.rowState(InboxPress.row(of: self.request))))")
        }
        XCTAssertEqual(kept.pressID, "press-queued")
    }

    private func assertQueuedRefusalKept(_ fixture: AOHWorkspaceFixture, at created: Date, hostActs: Int = 0) async throws {
        let pressed = ActRequest(requestID: "req-queued", pressID: "press-queued", target: request.target, verb: request.verb, params: request.params)
        let tower = fixture.tower
        tower.inbox.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-queued", at: created)]))
        XCTAssertFalse(tower.inbox.rerouting.isEmpty, "the reroute started")
        try await pollBounded({ tower.inbox.rerouting.isEmpty }, "the reroute ended")
        XCTAssertEqual(queuedInboxActs(fixture.host), hostActs, "nothing sent to the host")
        XCTAssertNil(fixture.host.inbox.notice, "no \"not applied\" line")
        XCTAssertEqual(tower.inbox.actions.map(\.id), ["act-queued"], "the refused row stays")
        guard case let .resend(kept, _)? = retry(tower, InboxPress.row(of: request)) else {
            return XCTFail("the refusal with its Retry: \(String(describing: tower.inbox.rowState(InboxPress.row(of: self.request))))")
        }
        XCTAssertEqual(kept.pressID, "press-queued")
    }

    /// A heartbeat not read yet (a cold launch with the pair remembered): the resend waits as for a lease recheck and
    /// goes once the heartbeat shows `press_ids`.
    func testAMissingHeartbeatWaitsForIt() async throws {
        let defaults = try makeDefaults()
        AOHWorkspaceFixture.remember(in: defaults)
        let fixture = try AOHWorkspaceFixture(self, defaults: defaults)
        try await fixture.publishHeartbeat(AOHWorkspaceFixture.tower)
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        XCTAssertEqual(fixture.env.pressIDsGate(), .notKnownYet)
        var pauses = 0
        fixture.env.aohRecheckPause = { @MainActor in
            pauses += 1
            if pauses == 1 { try await fixture.publishHeartbeat(AOHWorkspaceFixture.host) }
        }
        let request = request
        let resend = Task { await fixture.env.resendNotHolder(from: AOHWorkspaceFixture.tower, { _ in request }, createdAt: fixture.now) }
        addTeardownBlock { resend.cancel() }
        try await pollBounded({ self.queuedInboxActs(fixture.host) == 1 }, "sent once the heartbeat showed press_ids")
        XCTAssertGreaterThanOrEqual(pauses, 1, "it waited for the heartbeat")
        XCTAssertEqual(queuedInboxActs(fixture.tower), 0)
    }

    /// The heartbeat never arrives within the press's time: nothing is sent; the refusal stands with its Retry.
    func testAHeartbeatThatNeverArrivesSettlesTheRefusal() async throws {
        let defaults = try makeDefaults()
        AOHWorkspaceFixture.remember(in: defaults)
        let fixture = try AOHWorkspaceFixture(self, defaults: defaults)
        try await fixture.publishHeartbeat(AOHWorkspaceFixture.tower)
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        showCards(on: fixture.host)
        let created = fixture.now
        fixture.env.aohRecheckPause = { @MainActor in
            fixture.now = fixture.now.addingTimeInterval(AOHOverlayMatcher.expiry + 1)
        }
        let resent = await fixture.env.resendNotHolder(from: AOHWorkspaceFixture.tower, { [request] _ in request }, createdAt: created)
        XCTAssertFalse(resent)
        XCTAssertEqual(queuedInboxActs(fixture.host), 0)
    }

    /// #3277 case 2: both hubs hold a `not_holder` refusal of press `p`; the Retry on the tower gets `ok`, and the
    /// host's refusal goes through the wiring (`wireWorkspace` → `pressApplied` → the host's `forgetPress`): no Retry
    /// is left on the host to send `p` again.
    func testARefusalOnTheSecondHostGoesOnceTheSamePressAppliedOnTheFirst() async throws {
        let fixture = try await workspace()
        let pressID = "press-p"
        let row = InboxPress.row(of: request)
        for session in [fixture.tower, fixture.host] {
            // Kept here: neither hub sends it on (the lease moving back and forth while the phone watched).
            session.inbox.resendNotHolder = { _, _ in false }
            let request = request
            let press = Task {
                _ = await session.inbox.press {
                    ActRequest(requestID: $0, pressID: pressID, target: request.target, verb: request.verb, params: request.params)
                }
            }
            try await pollBounded({ self.queuedInboxActs(session) == 1 }, "queued on \(session.hubID)")
            let queued = try XCTUnwrap(try session.store.pendingActions().first { $0.action.kind == .inboxAct })
            try await refuseNotHolder(queued, on: session, press: press)
            try await pollBounded({ self.retry(session, row) != nil }, "\(session.hubID) keeps its refusal with Retry")
        }

        let tower = fixture.tower
        let towerRetry = try XCTUnwrap(retry(tower, row))
        let again = Task { await tower.inbox.retry(towerRetry) }
        try await pollBounded({ self.queuedInboxActs(tower) == 1 }, "the Retry queued on the tower")
        let queued = try XCTUnwrap(try tower.store.pendingActions().first { $0.action.kind == .inboxAct })
        XCTAssertEqual(InboxPress.request(of: queued)?.pressID, pressID)
        tower.inbox.transport.settle(actionID: queued.id, .applied(result: nil))
        _ = await again.value
        try await pollBounded({ fixture.host.inbox.rowState(row) == nil }, "the host's refusal of the applied press goes")
        XCTAssertEqual(queuedInboxActs(fixture.host), 0)
    }

    /// The center reports each applied press id: the live `ok` and the applied echo alike.
    func testTheCenterReportsAppliedPresses() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        var applied: [String] = []
        center.pressApplied = { applied.append($0) }
        let request = request
        let press = Task { await center.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) } }
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        _ = await press.value
        let pressID = try XCTUnwrap(hub.requests[0].pressID)
        XCTAssertEqual(applied, [pressID])

        let echoed = ActRequest(requestID: "req-echo", pressID: "press-echo", target: request.target, verb: request.verb, params: request.params)
        var echo = try FakeInboxHub.notHolderRow(echoed, id: "act-echo").action
        echo.status = .applied
        echo.result = nil
        center.receiveApplied(echo)
        XCTAssertEqual(applied, [pressID, "press-echo"])
    }

    /// `forgetPress` drops a kept refusal of that press only.
    func testForgetPressDropsOnlyThatPress() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        center.resendNotHolder = { _, _ in false }
        let request = request
        let press = Task { await center.press { ActRequest(requestID: $0, target: request.target, verb: request.verb, params: request.params) } }
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", notHolder)
        _ = await press.value
        let pressID = try XCTUnwrap(hub.requests[0].pressID)
        center.forgetPress("another-press")
        XCTAssertNotNil(center.rowState(InboxPress.row(of: request)))
        center.forgetPress(pressID)
        XCTAssertNil(center.rowState(InboxPress.row(of: request)))
    }
}

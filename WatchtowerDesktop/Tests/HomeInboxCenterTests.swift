import XCTest
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// Home's "Dismiss all older than 30 days" in `HomeInboxCenter` (Home
/// switches spec §1, D6): planned from its own fresh whole read, never the
/// shown feed; confirmed with the count; rejected one at a time, oldest
/// first, through the existing reject; skipped when decided elsewhere;
/// reported only when something failed. Times are seeded from now.
@MainActor
final class HomeInboxCenterTests: XCTestCase {
    /// What the center's closures saw.
    private final class Calls {
        var reads = 0
        var freshReads = 0
        var rejects: [Int64] = []
        var refreshesAfterDismiss = 0
        /// `dismiss` as each reject and the refresh after the run saw it.
        var progress: [(done: Int?, of: Int?)] = []
        var progressAtRefresh: [Int?] = []
        weak var center: HomeInboxCenter?
    }

    private static func iso(_ date: Date) -> String {
        ISO8601DateFormatter().string(from: date)
    }

    /// A feed read now whose pending approvals are `ages` days old (ids as given), in `folder`.
    private static func feed(_ ages: [(id: Int64, days: Double)], folder: Int64 = 2) throws -> Feed {
        let now = Date()
        let cards = try ages.map { id, days in
            var card = try InboxListFeeds.olderApproval("a\(id)", title: "Create target “Old \(id)”")
            card.folderID = folder
            card.stamp = iso(now.addingTimeInterval(-days * 86400))
            card.waitingOlder = days > 7 ? 1 : 0
            return card
        }
        var feed = InboxListFeeds.counted(InboxListFeeds.feed(cards: cards))
        feed.builtAt = iso(now)
        return feed
    }

    private func center(
        shown: Feed?,
        fresh: Feed?,
        steps: [HomeDismissStep] = [],
        calls: Calls,
        reject: ((Int64) async -> Void)? = nil
    ) -> HomeInboxCenter {
        var remaining = steps
        let center = HomeInboxCenter(
            readFeed: {
                calls.reads += 1
                if let center = calls.center, center.dismiss.progressOf != nil {
                    calls.progressAtRefresh.append(center.dismiss.progressDone)
                }
                return shown
            },
            readRecords: { _ in [:] },
            send: { _ in nil },
            readFresh: {
                calls.freshReads += 1
                return fresh
            },
            reject: { id in
                calls.rejects.append(id)
                calls.progress.append((calls.center?.dismiss.progressDone, calls.center?.dismiss.progressOf))
                await reject?(id)
                return remaining.isEmpty ? .done : remaining.removeFirst()
            },
            refreshAfterDismiss: {
                calls.refreshesAfterDismiss += 1
                if let center = calls.center { calls.progressAtRefresh.append(center.dismiss.progressDone) }
            })
        calls.center = center
        return center
    }

    /// The plan the dialog presents.
    private func plan(_ center: HomeInboxCenter) -> [Int64] {
        center.dismiss.confirm ?? []
    }

    /// #1163's order: the dialog's dismissal writes `isPresented = false`
    /// (Cancel's path, `confirm` cleared) BEFORE "Dismiss K"'s action runs.
    /// The button carries the presented plan, so every reject still goes out.
    func testDismissButtonSendsAfterTheDialogClosed() async throws {
        let calls = Calls()
        let fresh = try Self.feed([(id: 1, days: 31), (id: 2, days: 40)])
        let center = center(shown: fresh, fresh: fresh, calls: calls)
        await center.planDismiss()
        let zone = HomeWaitingZoneView(
            state: center.state(now: Date()), view: .older, onView: { _ in }, onAct: { _ in }, onOpen: { _ in },
            onRetry: {}, dismiss: center.dismiss, onConfirmDismiss: center.startDismiss,
            onCancelDismiss: center.cancelDismiss)
        let dialog = try zone.inspect().find(ViewType.ConfirmationDialog.self)
        let button = try dialog.actions().find(button: "Dismiss 2")
        try dialog.dismiss()
        XCTAssertNil(center.dismiss.confirm, "the dismissal cleared the plan first")
        try button.tap()
        let finished = await settles { center.dismiss.progressDone == nil && calls.rejects.count >= 2 }
        XCTAssertTrue(finished, "the run finished")
        XCTAssertEqual(calls.rejects, [2, 1])
        XCTAssertEqual(calls.refreshesAfterDismiss, 1)
        XCTAssertNil(center.dismiss.progressDone)
    }

    /// The Inbox open on a folder narrows Home's shown feed; the plan still
    /// covers every qualifying proposal of All, from the fresh read alone.
    func testDismissIgnoresTheInboxFolder() async throws {
        let calls = Calls()
        let narrowed = try Self.feed([(id: 1, days: 40)], folder: 10)
        var whole = try Self.feed([(id: 1, days: 40), (id: 2, days: 50)], folder: 10)
        whole.cards += try Self.feed([(id: 3, days: 35)]).cards
        let center = center(shown: narrowed, fresh: whole, calls: calls)
        await center.refresh()
        let reads = calls.reads

        await center.planDismiss()
        XCTAssertEqual(center.dismiss.confirm, [2, 1, 3])
        XCTAssertEqual(calls.freshReads, 1)
        XCTAssertEqual(calls.reads, reads, "the shown feed's read plays no part in the plan")
        XCTAssertEqual(center.feed, narrowed, "the fresh read never replaces Home's shown feed")
        XCTAssertTrue(calls.rejects.isEmpty, "nothing is sent before the confirmation")
    }

    func testDismissReadFailedSendsNothing() async throws {
        let calls = Calls()
        let shown = try Self.feed([(id: 1, days: 40)])
        let center = center(shown: shown, fresh: nil, calls: calls)
        await center.refresh()

        await center.planDismiss()
        XCTAssertTrue(center.dismiss.readFailed)
        XCTAssertNil(center.dismiss.confirm)
        XCTAssertTrue(calls.rejects.isEmpty)
        XCTAssertEqual(center.feed, shown, "Home's rows stay as last shown")
        XCTAssertFalse(center.readFailed, "Home's own read did not fail")
    }

    func testDismissPartlyFails() async throws {
        let calls = Calls()
        let fresh = try Self.feed([(id: 1, days: 31), (id: 2, days: 40), (id: 3, days: 60)])
        let center = center(shown: fresh, fresh: fresh, steps: [.done, .failed, .done], calls: calls)
        await center.planDismiss()
        await center.confirmDismiss(plan(center))
        XCTAssertEqual(calls.rejects, [3, 2, 1], "oldest first, exactly the plan")
        XCTAssertEqual(center.dismiss.resultLine, "Dismissed 2 of 3. 1 couldn't be dismissed.")
        XCTAssertNil(center.dismiss.progressDone)
        XCTAssertEqual(calls.refreshesAfterDismiss, 1)
        XCTAssertEqual(calls.reads, 1, "one read after the run")

        // Retry re-plans from a new fresh read; the line goes with it.
        await center.planDismiss()
        XCTAssertEqual(calls.freshReads, 2)
        XCTAssertNil(center.dismiss.resultLine)
        XCTAssertEqual(center.dismiss.confirm, [3, 2, 1])
    }

    /// A row decided elsewhere meanwhile comes back `changed`: skipped, never reported.
    func testDismissSkipsADecidedRow() async throws {
        let calls = Calls()
        let fresh = try Self.feed([(id: 1, days: 31), (id: 2, days: 40)])
        let center = center(shown: fresh, fresh: fresh, steps: [.done, .skipped], calls: calls)
        await center.planDismiss()
        await center.confirmDismiss(plan(center))
        XCTAssertEqual(calls.rejects.count, 2)
        XCTAssertNil(center.dismiss.resultLine)
    }

    func testDismissTwiceSendsOnce() async throws {
        let calls = Calls()
        let fresh = try Self.feed([(id: 1, days: 31), (id: 2, days: 40)])
        // Set only for the second run: a double send in the first must fail, not hang.
        let secondRun = HeldGate()
        var holds = false
        let center = center(shown: fresh, fresh: fresh, calls: calls) { _ in
            await Task.yield()
            if holds { await secondRun.pass() }
        }
        await center.planDismiss()
        let planned = plan(center)
        let first = Task { await center.confirmDismiss(planned) }
        let second = Task { await center.confirmDismiss(planned) }
        await first.value
        await second.value
        XCTAssertEqual(calls.rejects, [2, 1], "each id rejected once")
        XCTAssertEqual(calls.refreshesAfterDismiss, 1)

        // A press on the button while a run goes reads and sends nothing.
        await center.planDismiss()
        let again = plan(center)
        holds = true
        let run = Task { await center.confirmDismiss(again) }
        // Held at its first reject, or the run could end before the checks below.
        let started = await settles { secondRun.isHolding }
        XCTAssertTrue(started, "the second run sent its first reject")
        XCTAssertNotNil(center.dismiss.progressDone)
        await center.planDismiss()
        XCTAssertEqual(calls.freshReads, 2, "no read while a run goes")
        XCTAssertNil(center.dismiss.confirm)
        secondRun.release()
        await run.value
        XCTAssertEqual(calls.rejects, [2, 1, 2, 1])
    }

    /// No tower (`AppState.screenTower` nil): the reject the app wires
    /// (`rejectFromHome` → `HomeInboxCenter.reject`) fails at once, with no
    /// tower call and no CLI.
    func testDismissWithoutTowerSendsNothing() async {
        let step = await HomeInboxCenter.reject(7, tower: nil)
        XCTAssertEqual(step, .failed)
    }

    /// The press itself with no tower, as the app wires it (a test run's
    /// `screenTower` is nil, so nothing reaches the socket): nothing is read
    /// or sent, no dialog opens, and the line is `TowerText.couldNotSend`
    /// (spec failure table "Dismiss | no tower"), never "Couldn't read the
    /// Inbox.".
    func testDismissPressWithoutTowerSaysCouldNotSend() async {
        let center = AppState.isolated().homeInbox
        await center.planDismiss()
        XCTAssertTrue(center.dismiss.noTower)
        XCTAssertFalse(center.dismiss.readFailed)
        XCTAssertNil(center.dismiss.confirm)

        var reads = 0
        let wired = HomeInboxCenter(
            readFeed: { nil }, readRecords: { _ in [:] }, send: { _ in nil },
            readFresh: { reads += 1; return nil }, hasTower: { false })
        await wired.planDismiss()
        XCTAssertEqual(reads, 0, "no tower: no read")
        XCTAssertTrue(wired.dismiss.noTower)
    }

    /// A failed reject logs its cause once (Go's sentence, or a lost answer,
    /// or no tower); a done or skipped one logs nothing. The owner's line
    /// only counts the failures.
    func testRejectLogsEachFailureCause() async {
        let cases: [(TowerActOutcome<ActResult>, String?)] = [
            (.ok(ActResult()), nil),
            (.refused(Refusal(code: .changed, sentence: "It was decided elsewhere.")), nil),
            (.refused(Refusal(code: .notFound, sentence: "It is gone.")), "It is gone."),
            (.unknown, "the answer was lost"),
            (.failed(TowerFailure(kind: .down, sentence: "No answer.")), "No answer.")
        ]
        for (outcome, cause) in cases {
            var lines: [String] = []
            _ = await HomeInboxCenter.reject(7, tower: RecordingTower(outcome: outcome)) { lines.append($0) }
            if let cause {
                XCTAssertEqual(lines.count, 1, "\(outcome)")
                XCTAssertTrue(lines.first?.contains(cause) == true, "\(lines)")
                XCTAssertTrue(lines.first?.contains("a7") == true, "\(lines)")
            } else {
                XCTAssertTrue(lines.isEmpty, "\(outcome): \(lines)")
            }
        }
        var lines: [String] = []
        _ = await HomeInboxCenter.reject(7, tower: nil) { lines.append($0) }
        XCTAssertEqual(lines, ["Dismiss reject a7: no tower"])
    }

    /// Each reject is the existing `inbox.act approval reject` on `a<id>`;
    /// `already` is done, `changed` is skipped, anything else failed.
    func testRejectIsTheExistingRejectAndItsOutcomes() async throws {
        let cases: [(TowerActOutcome<ActResult>, HomeDismissStep)] = [
            (.ok(ActResult()), .done),
            (.ok(ActResult(already: true)), .done),
            (.refused(Refusal(code: .changed, sentence: "It was decided elsewhere.")), .skipped),
            (.refused(Refusal(code: .notFound, sentence: "It is gone.")), .failed),
            (.unknown, .failed),
            (.failed(TowerFailure(kind: .down, sentence: "No answer.")), .failed)
        ]
        for (outcome, expected) in cases {
            let tower = RecordingTower(outcome: outcome)
            let step = await HomeInboxCenter.reject(7, tower: tower)
            XCTAssertEqual(step, expected, "\(outcome)")
            let sent = try XCTUnwrap(tower.requests.first)
            XCTAssertEqual(tower.commands, [.inboxAct])
            XCTAssertEqual(sent.target, "a7")
            XCTAssertEqual(sent.verb, .approval)
            XCTAssertEqual(sent.params.approvalVerb, .reject)
        }
    }

    /// Review Focus 2: a large plan counts up one by one, its K fixed, and
    /// the button stays disabled (a run going) until the read after it.
    func testDismissLargePlanCountsUp() async throws {
        let calls = Calls()
        let fresh = try Self.feed((1...250).map { (id: Int64($0), days: 30.0 + Double($0)) })
        let center = center(shown: fresh, fresh: fresh, calls: calls)
        await center.planDismiss()
        XCTAssertEqual(center.dismiss.confirm?.count, 250)
        await center.confirmDismiss(plan(center))
        XCTAssertEqual(calls.progress.map(\.done), (0..<250).map { $0 }, "before each reject: the ones done")
        XCTAssertEqual(Set(calls.progress.map(\.of)), [250])
        XCTAssertEqual(calls.progressAtRefresh, [250, 250], "still going through the refresh and the read after it")
        XCTAssertNil(center.dismiss.progressDone)
        XCTAssertNil(center.dismiss.progressOf)
        XCTAssertNil(center.dismiss.resultLine)
    }

    func testZeroPlanOpensNoDialog() async throws {
        let calls = Calls()
        let fresh = try Self.feed([(id: 1, days: 29)])
        let center = center(shown: fresh, fresh: fresh, calls: calls)
        await center.planDismiss()
        XCTAssertNil(center.dismiss.confirm)
        XCTAssertEqual(calls.reads, 1, "one read, which hides the button")
        XCTAssertTrue(calls.rejects.isEmpty)
    }

    func testCancelSendsNothing() async throws {
        let calls = Calls()
        let fresh = try Self.feed([(id: 1, days: 40)])
        let center = center(shown: fresh, fresh: fresh, calls: calls)
        await center.planDismiss()
        center.cancelDismiss()
        XCTAssertNil(center.dismiss.confirm)
        XCTAssertNil(center.dismiss.progressDone)
        XCTAssertTrue(calls.rejects.isEmpty)
    }
}

/// A tower that records each `inbox.act` and answers `outcome`.
private final class RecordingTower: TowerSending, @unchecked Sendable {
    private let lock = NSLock()
    private let outcome: TowerActOutcome<ActResult>
    private var recorded: [(TowerCommand, ActRequest)] = []
    var requests: [ActRequest] { lock.withLock { recorded.map(\.1) } }
    var commands: [TowerCommand] { lock.withLock { recorded.map(\.0) } }

    init(outcome: TowerActOutcome<ActResult>) {
        self.outcome = outcome
    }

    func act<Resp: Decodable & Sendable, Params: Encodable & Sendable>(
        _ command: TowerCommand, key _: String, params: (String) -> Params
    ) async -> TowerActOutcome<Resp> {
        if let request = params("request-1") as? ActRequest { lock.withLock { recorded.append((command, request)) } }
        switch outcome {
        case let .ok(result): return (result as? Resp).map { .ok($0) } ?? .unknown
        case let .refused(refusal): return .refused(refusal)
        case .unknown: return .unknown
        case let .failed(failure): return .failed(failure)
        }
    }
}

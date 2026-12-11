import Foundation
import SwiftUI
import UIKit
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Watchman segment of the workbench screen (orchestrator spec §5, §6.6; mockup "4 · iPhone"): what it shows
/// from the two hub records and this phone's own sends and taps, and what each button sends. Failure modes named
/// per path: the Mac away, a refusal, an app restart (the client_key survives), a garbled record, a tap too old.
@MainActor
final class WorkbenchWatchmanSegmentTests: XCTestCase {
    private typealias Fixture = WatchmanFeedFixture

    /// The command's own request, nested under `params` as `watchman_act` carries it.
    private func inner(_ outbox: FakeWatchmanOutbox) -> [String: JSONValue] {
        guard case let .object(params)? = outbox.enqueued.first?.params["params"] else { return [:] }
        return params
    }

    private func state(_ inputs: WatchmanSegmentState.Inputs) -> WatchmanSegmentState { WatchmanSegmentState(inputs) }

    private func rows(_ state: WatchmanSegmentState, day: String = "2026-12-12") -> [WatchmanSegmentState.Row] {
        state.days.first { $0.id == day }?.rows ?? []
    }

    private func actions(_ state: WatchmanSegmentState) -> [WatchmanSegmentState.ActionRow] {
        state.days.flatMap(\.rows).compactMap { if case let .action(row) = $0 { row } else { nil } }
    }

    private func merges(_ state: WatchmanSegmentState) -> [WatchmanSegmentState.MergeRow] {
        state.days.flatMap(\.rows).compactMap { if case let .merge(row) = $0 { row } else { nil } }
    }

    private func messages(_ state: WatchmanSegmentState) -> [WatchmanSegmentState.MessageRow] {
        state.days.flatMap(\.rows).compactMap { if case let .message(row) = $0 { row } else { nil } }
    }

    // MARK: - The feed

    /// An unsure decision and a coach suggestion carry no OK / Correct… / Accept / Decline here: "Decide on the Mac".
    func testMacOnlyEntriesHaveNoButtons() {
        let chat = Fixture.record([Fixture.coach(4, at: "2026-12-12T13:59:00Z")], chat: true)
        let read = state(Fixture.inputs(chat: chat))
        let groups = read.days.flatMap(\.rows).compactMap { if case let .group(row) = $0 { row } else { nil } }
        let billing = try? XCTUnwrap(groups.first { $0.sessionID == 57 })
        XCTAssertEqual(billing?.title, "#57 feature/billing")
        XCTAssertEqual(billing?.summary, "decided 3 · 1 unsure")
        XCTAssertEqual(billing?.items.filter(\.decideOnMac).map(\.text), ["Drop the v1 tables?"])
        let coaches = read.days.flatMap(\.rows).compactMap { if case let .coach(row) = $0 { row } else { nil } }
        XCTAssertEqual(coaches.map(\.title), ["Run the linter before review"])
        // The view draws "Decide on the Mac" under each: no button exists for either in the state.
        XCTAssertEqual(WatchmanSegmentText.decideOnMac, "Decide on the Mac")
    }

    /// D25: under `workbench_only` the chat, its action lines, the coach and Now go; the log and merges stay.
    func testPolicyHidesComposer() {
        let chat = Fixture.record([
            Fixture.message(9, at: "2026-12-12T13:00:00Z", text: "hi"), Fixture.coach(4, at: "2026-12-12T13:59:00Z")
        ], chat: true)
        let read = state(Fixture.inputs(chat: chat, policyOff: true))
        XCTAssertEqual(read.composer, .off("Your organization turned the chat on iPhone off"))
        XCTAssertNil(read.now)
        XCTAssertTrue(messages(read).isEmpty)
        XCTAssertTrue(actions(read).isEmpty)
        XCTAssertFalse(rows(read).isEmpty, "the Watchman's log stays")
        // Policy wins over a grant that is off as well.
        XCTAssertEqual(state(Fixture.inputs(chatAllowed: false, policyOff: true)).composer, .off(WatchmanSegmentText.policyOff))
    }

    /// The chat record may be published for another phone: without this phone's grant it is not shown.
    func testChatGrantOffHidesChat() {
        let read = state(Fixture.inputs(chatAllowed: false))
        XCTAssertEqual(read.composer, .off("Chat is off for this iPhone. Turn it on in Watchtower on your Mac."))
        XCTAssertNil(read.now)
        XCTAssertTrue(messages(read).isEmpty)
        XCTAssertFalse(rows(read).isEmpty, "the log stays")
    }

    /// The setup card stands over the feed until who merges is set on this project.
    func testSetupCardUntilMergeSet() {
        XCTAssertTrue(WatchmanSetupFixture(value: "all", source: "default").model().needsSetup)
        XCTAssertFalse(WatchmanSetupFixture(value: "off", source: "project").model().needsSetup)
    }

    /// A refused action says where to go: the setup card (scrolled to) or Project setup. Only a refusal does.
    func testRefusalLeadsToCardOrSetup() {
        let chat = Fixture.record([
            Fixture.action(1, at: "2026-12-12T13:00:00Z", tool: "merge", status: "failed",
                           result: #"{"refused":"merge_unset","open":"setup_card","line":"Who merges is not set"}"#),
            Fixture.action(2, at: "2026-12-12T13:01:00Z", tool: "set_procedure", status: "failed",
                           result: #"{"refused":"policy","open":"project_setup","line":"Change it on the Mac"}"#),
            Fixture.action(3, at: "2026-12-12T13:02:00Z", result: #"{"line":"Done","open":"project_setup"}"#)
        ], chat: true)
        let lines = actions(state(Fixture.inputs(chat: chat)))
        XCTAssertEqual(lines.map(\.marker), ["⊘", "⊘", "✓"])
        XCTAssertEqual(lines.map(\.line), ["Who merges is not set", "Change it on the Mac", "Done"])
        XCTAssertEqual(lines.map(\.followUp), [.setupCard, .projectSetup, nil])
    }

    /// An interrupted action says so and is a failure; a pending one with no line falls back to its tool.
    func testInterruptedAndQueuedLines() {
        let chat = Fixture.record([
            Fixture.action(1, at: "2026-12-12T13:00:00Z", status: "failed", interrupted: "the Mac restarted"),
            Fixture.action(2, at: "2026-12-12T13:01:00Z", tool: "start_session", status: "executing")
        ], chat: true)
        let lines = actions(state(Fixture.inputs(chat: chat)))
        XCTAssertEqual(lines.map(\.marker), ["✗", "…"])
        XCTAssertEqual(lines.first?.line, "interrupted — result unknown · the Mac restarted")
        XCTAssertEqual(lines.last?.line, "start_session")
    }

    /// undo sends `watchman.undo`; while it is out the link shows progress; the new record says "undone"; a
    /// refusal ("changed after — not undone") is shown as the tower wrote it and undo is offered again.
    func testUndoSendsAction() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        let undoable = Fixture.record([
            Fixture.action(3, at: "2026-12-12T13:58:30Z", result: #"{"line":"Restarted #60","session_id":60}"#, undo: "")
        ], chat: true)
        XCTAssertEqual(actions(state(Fixture.inputs(chat: undoable))).first?.undo, .available)

        await client.tap(.undo(requestID: "u1", workbenchID: Fixture.workbenchID, actionID: 3), workbenchID: Fixture.workbenchID)
        XCTAssertEqual(outbox.enqueued.first?.kind, .watchmanAct)
        XCTAssertEqual(outbox.enqueued.first?.params["command"], .string("orchestrator.undo"))
        XCTAssertEqual(inner(outbox)["action_id"], .integer(3))
        XCTAssertEqual(actions(state(Fixture.inputs(chat: undoable, client: client))).first?.undo, .sending)

        // Refused: the tower's sentence, verbatim, and undo again.
        client.receive(rows: outbox.rows(failing: ["u1": (.invalidParams, "changed after — not undone")]))
        let refused = actions(state(Fixture.inputs(chat: undoable, client: client))).first
        XCTAssertEqual(refused?.undo, .available)
        XCTAssertEqual(refused?.tapFailure, "changed after — not undone")

        // The tower undid it: the new record carries `undone_at`.
        let undone = Fixture.record([
            Fixture.action(3, at: "2026-12-12T13:58:30Z", result: #"{"line":"Restarted #60","session_id":60}"#,
                           undo: "2026-12-12T14:00:00Z")
        ], chat: true)
        client.receive(rows: [])
        XCTAssertEqual(actions(state(Fixture.inputs(chat: undone, client: client))).first?.undo, .done)
    }

    /// A take-back's undo lasts until `undo_until`; after it the link is gone.
    func testTakeBackUndoLinkExpires() {
        let chat = Fixture.record([
            Fixture.action(5, at: "2026-12-12T14:01:00Z", tool: "take_back",
                           result: #"{"line":"Took back #57","session_id":57,"undo_until":"2026-12-12T14:01:38Z"}"#, undo: "")
        ], chat: true)
        let before = Fixture.now.addingTimeInterval(-30) // 14:01:30
        XCTAssertEqual(actions(state(Fixture.inputs(chat: chat, now: before))).first?.undo, .available)
        XCTAssertEqual(actions(state(Fixture.inputs(chat: chat))).first?.undo, WatchmanSegmentState.ActionRow.Undo.none)
    }

    /// Both forms of the merge card, "Checking…" while an ask runs or a tap is out, Settle anyway only without a
    /// PR, and the tap sends `watchman.merged` with the item.
    func testMergeCardButtons() async throws {
        let log = Fixture.record([
            Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42),
            Fixture.merge(2, at: "2026-12-12T13:01:00Z", pr: 0, base: "feature/umbrella", hasCI: false),
            Fixture.merge(3, at: "2026-12-12T13:02:00Z", pr: 0, notLanded: "2026-12-12T13:30:00Z"),
            Fixture.merge(4, at: "2026-12-12T13:03:00Z", pr: 43, notLanded: "2026-12-12T13:30:00Z"),
            Fixture.merge(5, at: "2026-12-12T13:04:00Z", pr: 44, ask: "ask-9"),
            Fixture.merge(6, at: "2026-12-12T13:05:00Z", pr: -1)
        ])
        let cards = merges(state(Fixture.inputs(log: log, chat: nil)))
        XCTAssertEqual(cards[0].line, "PR #42 is approved and green. Merging into main is yours on this project.")
        XCTAssertEqual(cards[0].buttons, [.openPR, .merged])
        XCTAssertEqual(cards[1].line, "Task Billing is approved (this repo has no CI). Merging it into feature/umbrella is yours:")
        XCTAssertEqual(
            cards[1].command, "git switch feature/umbrella && git pull --ff-only && git merge feature/billing && git push")
        XCTAssertEqual(cards[1].buttons, [.copy, .merged])
        XCTAssertEqual(cards[2].line, "Not in main yet. Watchman could not see this merge. Settle it on your word?")
        XCTAssertEqual(cards[2].buttons, [.settleAnyway, .checkAgain])
        XCTAssertEqual(cards[3].buttons, [.openPR, .merged], "a PR card has no Settle anyway")
        XCTAssertTrue(cards[4].checking)
        XCTAssertEqual(cards[4].buttons, [])
        XCTAssertEqual(cards[5].buttons, [.merged])

        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(.merged(requestID: "m1", item: 3, anyway: true), workbenchID: Fixture.workbenchID)
        XCTAssertEqual(outbox.enqueued.first?.params["command"], .string("watchman.merged"))
        XCTAssertEqual(inner(outbox)["item"], .integer(3))
        XCTAssertEqual(inner(outbox)["anyway"], .bool(true))
        XCTAssertNil(inner(outbox)["workbench_id"])
        let checking = merges(state(Fixture.inputs(log: log, chat: nil, client: client)))[2]
        XCTAssertTrue(checking.checking)
        XCTAssertEqual(checking.buttons, [])
        // A refusal brings the buttons back with the tower's words.
        client.receive(rows: outbox.rows(failing: ["m1": (.invalidParams, "Item 3 is settled already")]))
        let refused = merges(state(Fixture.inputs(log: log, chat: nil, client: client)))[2]
        XCTAssertEqual(refused.buttons, [.settleAnyway, .checkAgain])
        XCTAssertEqual(refused.failure, "Item 3 is settled already")
    }

    /// Refresh rebuilds Now; Clear chat sends `watchman.clear` (the view asks first); a refusal while a turn runs
    /// keeps the chat and says why.
    func testRefreshAndClear() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(.nowRefresh(requestID: "r1", workbenchID: Fixture.workbenchID), workbenchID: Fixture.workbenchID)
        XCTAssertEqual(outbox.enqueued.last?.params["command"], .string("orchestrator.now_refresh"))
        XCTAssertEqual(state(Fixture.inputs(client: client)).now?.refreshing, true)

        await client.tap(.clear(requestID: "c1", workbenchID: Fixture.workbenchID), workbenchID: Fixture.workbenchID)
        XCTAssertEqual(outbox.enqueued.last?.params["command"], .string("orchestrator.clear"))
        XCTAssertTrue(state(Fixture.inputs(client: client)).clearSending)
        client.receive(rows: outbox.rows(failing: ["c1": (.invalidParams, "A turn is running — clear it after")]))
        let read = state(Fixture.inputs(client: client))
        XCTAssertFalse(read.clearSending)
        XCTAssertEqual(read.clearFailure, "A turn is running — clear it after")
        XCTAssertEqual(messages(read).count, 2, "the chat stays")
        XCTAssertEqual(WatchmanSegmentText.clearQuestion, "Clear the chat with the Watchman?")
    }

    /// Confirm and Cancel answer a pending action by its hash; Cancel rejects.
    func testCancelRejects() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(.confirm(requestID: "x1", actionID: 8, approve: false, argsSHA256: "abc"), workbenchID: Fixture.workbenchID)
        XCTAssertEqual(outbox.enqueued.first?.params["command"], .string("orchestrator.confirm"))
        XCTAssertEqual(inner(outbox)["decision"], .string("reject"))
        XCTAssertEqual(inner(outbox)["args_sha256"], .string("abc"))
    }

    /// Confirm sends the hash the card showed, so an edited action is not approved unseen.
    func testConfirmSendsShownHash() async throws {
        let chat = Fixture.record([
            Fixture.action(8, at: "2026-12-12T14:00:00Z", tool: "start_session", status: "pending",
                           result: #"{"line":"Start #61 on feature/billing?"}"#, sha: "f00d")
        ], chat: true)
        let card = try XCTUnwrap(actions(state(Fixture.inputs(chat: chat))).first)
        XCTAssertEqual(card.confirm, "f00d")
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(
            .confirm(requestID: "x2", actionID: card.actionID, approve: true, argsSHA256: try XCTUnwrap(card.confirm)),
            workbenchID: Fixture.workbenchID)
        XCTAssertEqual(inner(outbox)["decision"], .string("approve"))
        XCTAssertEqual(inner(outbox)["args_sha256"], .string("f00d"))
        XCTAssertTrue(try XCTUnwrap(actions(state(Fixture.inputs(chat: chat, client: client))).first).confirmSending)
    }

    /// "Open #60" opens the session on the phone.
    func testOpenSessionLink() {
        let line = actions(state(Fixture.inputs())).first
        XCTAssertEqual(line?.line, "Restarted #60")
        XCTAssertEqual(line?.openSession, 60)
        XCTAssertEqual(WatchmanSegmentText.open(60), "Open #60")
    }

    /// A setup edit's line carries its diff as the tower wrote it.
    func testSetupEditShowsDiff() {
        let chat = Fixture.record([
            Fixture.action(9, at: "2026-12-12T14:00:00Z", tool: "set_instructions",
                           result: #"{"line":"Changed the session instructions","diff":"- Run tests\n+ Run tests and lint"}"#)
        ], chat: true)
        XCTAssertEqual(actions(state(Fixture.inputs(chat: chat))).first?.diff, "- Run tests\n+ Run tests and lint")
    }

    /// Today stays open; an earlier day is one line, "▸ Yesterday · N events, M messages".
    func testDaysFoldedExceptToday() {
        let read = state(Fixture.inputs())
        XCTAssertEqual(read.days.map(\.id), ["2026-12-11", "2026-12-12"])
        XCTAssertEqual(read.days.map(\.title), ["Yesterday", "Today"])
        XCTAssertEqual(read.days.map(\.folded), [true, false])
        XCTAssertEqual(read.days.first?.summary, "1 event, 1 message")
        var opened = Fixture.inputs()
        opened.openDays = ["2026-12-11"]
        XCTAssertEqual(state(opened).days.first?.folded, false)
    }

    /// The Mac asleep: a banner with when it was last seen, over the feed as of then.
    func testLastSeenBanner() {
        let asleep = state(Fixture.inputs(mac: .asleep(lastSeen: Fixture.now.addingTimeInterval(-12 * 60))))
        XCTAssertEqual(asleep.banner?.hasPrefix("MacBook is asleep · last seen "), true)
        XCTAssertEqual(asleep.banner?.hasSuffix(". The feed is as of then."), true)
        XCTAssertNil(state(Fixture.inputs()).banner)
        XCTAssertFalse(asleep.days.isEmpty, "the feed stays")
    }

    /// A garbled record hides only itself: the other one still shows, and the source keeps the last good one.
    func testGarbledRecordKeepsTheLast() {
        let read = state(Fixture.inputs(chat: OrchestratorRecord.decode(Data("{\"workbench_id\":".utf8))))
        XCTAssertFalse(read.days.isEmpty)
        XCTAssertNil(read.now)
        let last = Fixture.mockupChat
        XCTAssertEqual(WatchmanFeedSource.next(Data("garbage".utf8), last), last)
        XCTAssertNil(WatchmanFeedSource.next(nil, last), "a deleted record clears")
    }

    // MARK: - Taps and sends

    /// A tap the tower took after its 10 minutes changed nothing: the card stays, with the words to tap again.
    func testExpiredTapKeepsCard() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(.merged(requestID: "m2", item: 1, anyway: false), workbenchID: Fixture.workbenchID)
        client.receive(rows: outbox.rows(failing: ["m2": (.expired, nil)]))
        let log = Fixture.record([Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42)])
        let card = try XCTUnwrap(merges(state(Fixture.inputs(log: log, chat: nil, client: client))).first)
        XCTAssertEqual(card.failure, "Too old — nothing changed. Tap again.")
        XCTAssertEqual(card.buttons, [.openPR, .merged])
        XCTAssertEqual(client.taps.first?.expired, true)
    }

    /// The Mac away: the message stands in the chat with "Waiting for your Mac — sent when it wakes".
    func testMacAwayQueuesMessage() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.send(text: "stop #59", workbenchID: Fixture.workbenchID)
        XCTAssertEqual(outbox.enqueued.first?.kind, .tuneTurn)
        XCTAssertEqual(outbox.enqueued.first?.params["context_type"], .string("orchestrator"))
        XCTAssertEqual(outbox.enqueued.first?.params["context_id"], .string("7"))
        XCTAssertEqual(outbox.enqueued.first?.params["text"], .string("stop #59"))
        let away = state(Fixture.inputs(client: client, mac: .asleep(lastSeen: Fixture.now.addingTimeInterval(-720))))
        let last = try XCTUnwrap(messages(away).last)
        XCTAssertEqual(last.text, "stop #59")
        XCTAssertEqual(last.status, "Waiting for your Mac — sent when it wakes")
        XCTAssertEqual(messages(state(Fixture.inputs(client: client))).last?.status, "Sending…")
        // Answered: the row leaves the outbox and the record carries the message.
        client.receive(rows: outbox.rows())
        client.receive(rows: [])
        XCTAssertTrue(client.messages.isEmpty)
    }

    /// A refused send shows the tower's words and Send again keeps its client_key — also after an app restart,
    /// when the message comes back from the outbox row. The key is one the hub accepts.
    func testResendKeepsClientKey() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.send(text: "restart search index", workbenchID: Fixture.workbenchID)
        let first = try XCTUnwrap(outbox.enqueued.first)
        guard case let .string(key) = first.params["client_key"] else { return XCTFail("no client_key") }
        XCTAssertLessThanOrEqual(key.count, 64)
        XCTAssertFalse(key.hasPrefix("-"))
        XCTAssertTrue(key.allSatisfy { $0.isLetter || $0.isNumber || $0 == "-" })

        // The app restarts: a new client reads the failed row the outbox kept.
        let refusal = "This iPhone may not chat. Turn it on in Watchtower on your Mac."
        let restarted = WatchmanChatClient(link: outbox.link)
        restarted.receive(rows: outbox.rows(failing: [first.id: (.deviceNotAllowed, refusal)]))
        let shown = try XCTUnwrap(messages(state(Fixture.inputs(client: restarted))).last)
        XCTAssertEqual(shown.text, "restart search index")
        XCTAssertEqual(shown.status, refusal, "the refusal verbatim")
        let resendID = try XCTUnwrap(shown.resendID)

        await restarted.resend(resendID)
        XCTAssertEqual(outbox.dismissed, [first.id], "the failed row is cleared")
        XCTAssertEqual(outbox.enqueued.count, 2)
        XCTAssertNotEqual(outbox.enqueued[1].id, first.id)
        XCTAssertEqual(outbox.enqueued[1].params["client_key"], .string(key))
    }

    /// A write that fails on the phone itself fails the message, and Send again tries once more.
    func testWriteFailureOffersResend() async throws {
        let outbox = FakeWatchmanOutbox()
        outbox.failWrites = true
        let client = WatchmanChatClient(link: outbox.link)
        await client.send(text: "hi", workbenchID: Fixture.workbenchID)
        let shown = try XCTUnwrap(messages(state(Fixture.inputs(client: client))).last)
        XCTAssertEqual(shown.status, "Not saved on this iPhone")
        outbox.failWrites = false
        await client.resend(try XCTUnwrap(shown.resendID))
        XCTAssertEqual(outbox.enqueued.count, 1)
        XCTAssertEqual(client.messages.first?.state, .queued)
    }

    /// Another workbench's sends and taps stay off this one.
    func testOtherWorkbenchStaysOut() async {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.send(text: "elsewhere", workbenchID: 99)
        await client.tap(.clear(requestID: "c9", workbenchID: 99), workbenchID: 99)
        let read = state(Fixture.inputs(client: client))
        XCTAssertFalse(messages(read).contains { $0.text == "elsewhere" })
        XCTAssertFalse(read.clearSending)
    }
}

/// Project setup behind ⚙: the Watchman settings and the goal edit here, the workflow only reads.
@MainActor
final class ProjectSetupPageTests: XCTestCase {
    func testHoldsWatchmanSettings() throws {
        let model = WatchmanSetupFixture(value: "off", source: "project", goal: "Small PRs").model()
        XCTAssertTrue(model.canEdit, "who merges and the goal are editable here")
        XCTAssertEqual(ProjectSetupText.readOnlyLine(policyOff: false), "Change it on the Mac or ask the Watchman in the chat.")
        XCTAssertEqual(ProjectSetupText.readOnlyLine(policyOff: true), "Change it on the Mac.")

        let setup = try XCTUnwrap(OrchestratorSetup.decode(Data("""
        {"workbench_id":7,"instructions":"Run the tests first.","procedure":"Plan, build, review.",
        "columns":[{"id":1,"title":"To Do","status":"todo"}],"limits_truncated":true}
        """.utf8)))
        XCTAssertEqual(setup.columns.map(\.title), ["To Do"])
        XCTAssertTrue(setup.limitsTruncated)

        // The page draws them: the read-only parts, the line, the editable section.
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ProjectSetupPage(setup: setup, settings: model, policyOff: false) }
                .environment(AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults())))
        window.makeKeyAndVisible()
        defer { window.isHidden = true }
        var labels: [String] = []
        for _ in 0..<HostedStack.maxTurns where !labels.contains("Run the tests first.") {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
            labels = HostedStack.accessibilityLabels(in: window)
        }
        XCTAssertTrue(labels.contains("Run the tests first."), "the page drew: \(labels)")
        XCTAssertTrue(labels.contains("Plan, build, review."))
        XCTAssertTrue(labels.contains(ProjectSetupText.readOnly))
        XCTAssertTrue(labels.contains(ProjectSetupText.truncated))
        XCTAssertTrue(labels.contains(ProjectSetupText.footer))
    }

    /// A setup record that does not decode keeps the page's last one; a deleted one clears it.
    func testGarbledSetupKeepsTheLast() {
        let reading = ScriptedSetupReading()
        let source = ProjectSetupSource(reading: reading, workbenchID: 7)
        reading.send(Data(#"{"workbench_id":7,"instructions":"A"}"#.utf8))
        XCTAssertEqual(source.setup?.instructions, "A")
        reading.send(Data("garbage".utf8))
        XCTAssertEqual(source.setup?.instructions, "A")
        reading.send(nil)
        XCTAssertNil(source.setup)
    }
}

@MainActor
private final class ScriptedSetupReading: WatchmanSetupReading {
    private var onChange: (@MainActor (Data?) -> Void)?

    func observeSetup(workbenchID: Int64, onChange: @escaping @MainActor (Data?) -> Void) -> AnyObject {
        self.onChange = onChange
        return self
    }

    func send(_ payload: Data?) { onChange?(payload) }
}

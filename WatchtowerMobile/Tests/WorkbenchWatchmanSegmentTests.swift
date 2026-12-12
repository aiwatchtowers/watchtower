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
        XCTAssertEqual(billing?.summary, "Watchman decided 4 · 1 unsure", "the tower's words: an unsure decision is one of the decided")
        XCTAssertEqual(billing?.items.filter(\.decideElsewhere).map(\.text), ["Drop the v1 tables?"])
        let coaches = read.days.flatMap(\.rows).compactMap { if case let .coach(row) = $0 { row } else { nil } }
        XCTAssertEqual(coaches.map(\.title), ["Run the linter before review"])
        // The view draws where to decide under each: no button exists for either in the state.
        XCTAssertEqual(WatchmanTowerText.decideElsewhere(.mac), "Decide on the Mac")
        XCTAssertEqual(WatchmanTowerText.decideElsewhere(.server(device: "d1")), "Decide on your tower")
    }

    /// A journal item and a session decision with the same number are two rows: their ids keep the source.
    func testGroupItemIdsKeepTheSource() {
        let log = Fixture.record([
            Fixture.group(1, at: "2026-12-12T13:40:00Z", session: 57, title: "feature/billing", items: [
                Fixture.item(5, question: "Keep the old API?", decision: "Yes"),
                Fixture.item(5, source: "decision", question: "Retry count", decision: "3")
            ])
        ])
        let groups = state(Fixture.inputs(log: log, chat: nil)).days.flatMap(\.rows)
            .compactMap { if case let .group(row) = $0 { row } else { nil } }
        let ids = groups.first?.items.map(\.id) ?? []
        XCTAssertEqual(ids.count, 2)
        XCTAssertEqual(Set(ids).count, 2, "ForEach needs distinct ids: \(ids)")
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
        XCTAssertEqual(state(Fixture.inputs(grant: .off, policyOff: true)).composer, .off(WatchmanSegmentText.policyOff))
    }

    /// The chat record may be published for another phone: without this phone's grant it is not shown. The line
    /// names the tower the way the host reads.
    func testChatGrantOffHidesChat() {
        let read = state(Fixture.inputs(grant: .off))
        XCTAssertEqual(read.composer, .off("Chat is off for this iPhone. Turn it on in Watchtower on your Mac."))
        XCTAssertNil(read.now)
        XCTAssertTrue(messages(read).isEmpty)
        XCTAssertFalse(rows(read).isEmpty, "the log stays")
        let server = state(Fixture.inputs(grant: .off, host: .server(device: "d1")))
        guard case let .off(line) = server.composer else { return XCTFail("composer open on a server tower") }
        XCTAssertTrue(line.hasPrefix("Chat is off for this iPhone. On your tower, run:\n"), line)
        XCTAssertFalse(line.contains("Mac"), line)
    }

    /// A grant that has not reached the phone, or does not read, hides the chat as well (unlike the Chats tab,
    /// which waits): the record may be another phone's.
    func testMissingGrantHidesChat() {
        let pending = WatchmanSegmentState.grant(nil, problem: nil, hubName: "MacBook")
        XCTAssertEqual(pending, .unread("Waiting for MacBook to send this phone's permissions…"))
        let unreadable = WatchmanSegmentState.grant(nil, problem: .unreadable, hubName: "MacBook")
        XCTAssertEqual(unreadable, .unread("Couldn't read this phone's permissions from MacBook."))
        XCTAssertEqual(WatchmanSegmentState.grant(ChatFixture.grant(chat: false), problem: nil, hubName: ""), .off)
        XCTAssertEqual(WatchmanSegmentState.grant(ChatFixture.grant(chat: true), problem: nil, hubName: ""), .allowed)
        let read = state(Fixture.inputs(grant: pending))
        XCTAssertEqual(read.composer, .off("Waiting for MacBook to send this phone's permissions…"))
        XCTAssertTrue(messages(read).isEmpty)
        XCTAssertNil(read.now)
    }

    /// The tower cannot run a turn: the chat stays readable, the composer gives way to the Chats tab's line.
    func testTowerChatOffHidesComposer() {
        XCTAssertNil(WatchmanSegmentState.towerChatOff(nil, host: .mac), "no heartbeat yet: a send queues")
        XCTAssertNil(WatchmanSegmentState.towerChatOff(ChatFixture.heartbeat(), host: .mac))
        XCTAssertNil(WatchmanSegmentState.towerChatOff(ChatFixture.heartbeat(chat: "off", reason: .policy), host: .mac),
                     "the policy has its own line")
        XCTAssertEqual(WatchmanSegmentState.towerChatOff(ChatFixture.heartbeat(chat: "off", reason: .notRelay), host: .mac),
                       ChatText.relayLine)
        XCTAssertEqual(WatchmanSegmentState.towerChatOff(ChatFixture.heartbeat(chat: "off", reason: .runnerDown), host: .mac),
                       ChatText.unavailableLine(.mac))
        XCTAssertEqual(
            WatchmanSegmentState.towerChatOff(ChatFixture.heartbeat(chat: "off", reason: .desktopTooOld), host: .mac),
            ChatText.updateLine(.mac))
        XCTAssertEqual(WatchmanSegmentState.towerChatOff(ChatFixture.heartbeat(chat: nil), host: .mac), ChatText.updateLine(.mac),
                       "a tower without the capability is too old")
        let read = state(Fixture.inputs(towerChatOff: ChatText.relayLine))
        XCTAssertEqual(read.composer, .off(ChatText.relayLine))
        XCTAssertFalse(messages(read).isEmpty, "the chat stays readable")
        XCTAssertTrue(read.chatTaps, "Clear chat and Refresh are taps, not turns: they stay")
        XCTAssertFalse(state(Fixture.inputs(policyOff: true)).chatTaps)
        XCTAssertFalse(state(Fixture.inputs(grant: .off)).chatTaps)
        XCTAssertTrue(state(Fixture.inputs()).chatTaps)
        XCTAssertFalse(state(Fixture.inputs(chat: nil)).chatTaps,
                       "no chat record: a tower without the console's chat commands gets no Clear chat or Refresh")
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

    /// An undo tapped after its window closed (before the redraw hid it) sends nothing and says so.
    func testLateUndoTapSaysSo() throws {
        let until = try XCTUnwrap(ISO8601DateFormatter().date(from: "2026-12-12T14:01:38Z"))
        XCTAssertNil(WatchmanSegmentState.lateUndo(until: until, now: until.addingTimeInterval(-1)))
        XCTAssertNil(WatchmanSegmentState.lateUndo(until: nil, now: until))
        XCTAssertEqual(WatchmanSegmentState.lateUndo(until: until, now: until), "Too old — nothing changed")
    }

    /// The view wakes at the window's end, not at the next minute: the state names the nearest open deadline.
    func testNextUndoDeadline() throws {
        let chat = Fixture.record([
            Fixture.action(5, at: "2026-12-12T14:01:00Z", tool: "take_back",
                           result: #"{"line":"Took back #57","session_id":57,"undo_until":"2026-12-12T14:01:38Z"}"#, undo: ""),
            Fixture.action(6, at: "2026-12-12T14:01:10Z", tool: "take_back",
                           result: #"{"line":"Took back #58","session_id":58,"undo_until":"2026-12-12T14:01:50Z"}"#, undo: "")
        ], chat: true)
        let before = Fixture.now.addingTimeInterval(-30) // 14:01:30
        let read = state(Fixture.inputs(chat: chat, now: before))
        XCTAssertEqual(read.nextUndoDeadline, try XCTUnwrap(ISO8601DateFormatter().date(from: "2026-12-12T14:01:38Z")))
        XCTAssertEqual(actions(read).first?.undoUntil, read.nextUndoDeadline)
        let between = state(Fixture.inputs(chat: chat, now: Fixture.now.addingTimeInterval(-20))) // 14:01:40
        XCTAssertEqual(between.nextUndoDeadline, ISO8601DateFormatter().date(from: "2026-12-12T14:01:50Z"))
        XCTAssertNil(state(Fixture.inputs(chat: chat)).nextUndoDeadline, "every window closed")
    }

    /// Both forms of the merge card, "Checking…" while an ask runs or a tap is out, Settle anyway only without a
    /// PR, and the tap sends `watchman.merged` with the item.
    func testMergeCardButtons() async throws {
        let log = Fixture.record([
            Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42, prURL: "https://github.com/acme/app/pull/42"),
            Fixture.merge(2, at: "2026-12-12T13:01:00Z", pr: 0, base: "feature/umbrella", hasCI: false),
            Fixture.merge(3, at: "2026-12-12T13:02:00Z", pr: 0, notLanded: "2026-12-12T13:30:00Z"),
            Fixture.merge(4, at: "2026-12-12T13:03:00Z", pr: 43, notLanded: "2026-12-12T13:30:00Z",
                          prURL: "https://github.com/acme/app/pull/43"),
            Fixture.merge(5, at: "2026-12-12T13:04:00Z", pr: 44, ask: "ask-9"),
            Fixture.merge(6, at: "2026-12-12T13:05:00Z", pr: -1)
        ])
        let cards = merges(state(Fixture.inputs(log: log, chat: nil)))
        XCTAssertEqual(cards[0].line, "PR #42 is approved and green. Merging into main is yours on this project.")
        XCTAssertEqual(cards[0].buttons, [.openPR, .merged])
        XCTAssertEqual(cards[0].prURL?.absoluteString, "https://github.com/acme/app/pull/42")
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
        XCTAssertEqual(cards[5].line, "Billing is approved. Merging it into main is yours.", "-1 names no PR")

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

    /// Open PR needs the PR's page: a card without one (an older tower, a link gh did not give) hides it.
    func testOpenPRNeedsTheURL() {
        let log = Fixture.record([
            Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42),
            Fixture.merge(2, at: "2026-12-12T13:01:00Z", pr: 43, prURL: "javascript:alert(1)")
        ])
        let cards = merges(state(Fixture.inputs(log: log, chat: nil)))
        XCTAssertEqual(cards.map(\.buttons), [[.merged], [.merged]])
        XCTAssertEqual(cards.map(\.prURL), [nil, nil])
    }

    /// The copied command quotes a ref the shell would read: a plain one stays bare.
    func testMergeCommandQuotesRefs() {
        let log = Fixture.record([
            Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 0, base: "feature/umb;echo hi", branch: "it's$(x)")
        ])
        let card = merges(state(Fixture.inputs(log: log, chat: nil))).first
        XCTAssertEqual(
            card?.command,
            #"git switch 'feature/umb;echo hi' && git pull --ff-only && git merge 'it'\''s$(x)' && git push"#)
        XCTAssertEqual(WatchmanSegmentText.shellWord("feature/billing-2"), "feature/billing-2")
        XCTAssertEqual(WatchmanSegmentText.shellWord(""), "''")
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

        // An older tower with no Watchman chat record: the composer stays open, but Clear chat and its line go.
        let older = state(Fixture.inputs(chat: nil, client: client))
        XCTAssertEqual(older.composer, .open)
        XCTAssertFalse(older.chatTaps, "the composer's menu (Clear chat) hides with the taps")
        XCTAssertNil(older.clearFailure, "no Clear chat, no line about it")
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

    /// Confirm sends the hash the card showed, so an edited action is not approved unseen; the card shows the
    /// change the hash covers, read from the arguments, not the model's own words.
    func testConfirmSendsShownHash() async throws {
        let chat = Fixture.record([
            Fixture.action(8, at: "2026-12-12T14:00:00Z", tool: "set_watchman_setting", status: "pending",
                           result: #"{"line":"Let the Watchman merge into the umbrella?"}"#, sha: "f00d",
                           args: #"{"key":"auto_merge","value":"umbrella","from":"off","reason":"faster"}"#)
        ], chat: true)
        let card = try XCTUnwrap(actions(state(Fixture.inputs(chat: chat))).first)
        XCTAssertEqual(card.confirm, "f00d")
        XCTAssertEqual(card.change, "Who merges: you → Watchman, into the umbrella")
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.tap(
            .confirm(requestID: "x2", actionID: card.actionID, approve: true, argsSHA256: try XCTUnwrap(card.confirm)),
            workbenchID: Fixture.workbenchID)
        XCTAssertEqual(inner(outbox)["decision"], .string("approve"))
        XCTAssertEqual(inner(outbox)["args_sha256"], .string("f00d"))
        XCTAssertTrue(try XCTUnwrap(actions(state(Fixture.inputs(chat: chat, client: client))).first).confirmSending)
    }

    /// Arguments that do not read leave Confirm off (the view disables it and says why); Cancel still works.
    func testUnreadableChangeKeepsConfirmOff() throws {
        let chat = Fixture.record([
            Fixture.action(8, at: "2026-12-12T14:00:00Z", tool: "set_watchman_setting", status: "pending",
                           result: #"{"line":"Change a setting?"}"#, sha: "f00d", args: "{}"),
            Fixture.action(9, at: "2026-12-12T14:00:10Z", tool: "set_watchman_setting", status: "pending",
                           result: "", sha: "beef", args: #"{"key":"auto_merge","value":"sometimes"}"#)
        ], chat: true)
        let cards = actions(state(Fixture.inputs(chat: chat)))
        XCTAssertEqual(cards.map(\.confirm), ["f00d", "beef"], "Cancel needs the hash")
        XCTAssertEqual(cards.map(\.change), [nil, nil])
        XCTAssertEqual(WatchmanSettingChange.line(key: "review_spec", from: "", to: "me"), "Who approves the spec: not chosen yet → you",
                       "an empty from is no choice yet")
    }

    /// An undo that turns a setting back shows which change it reverses.
    func testUndoOfSettingShowsTheChange() {
        let chat = Fixture.record([
            Fixture.action(3, at: "2026-12-12T13:00:00Z", tool: "set_watchman_setting",
                           result: #"{"line":"Who merges: you"}"#, args: #"{"key":"auto_merge","value":"off","from":"all"}"#),
            Fixture.action(4, at: "2026-12-12T14:00:00Z", tool: "undo", status: "pending", sha: "c0de",
                           args: #"{"action_id":3,"reason":"back"}"#),
            Fixture.action(5, at: "2026-12-12T14:00:10Z", tool: "undo", status: "pending", sha: "c0df",
                           args: #"{"action_id":77,"reason":"gone"}"#),
            // The hub trimmed #90 from the record: the undo's own (hashed) arguments carry the change.
            Fixture.action(6, at: "2026-12-12T14:00:20Z", tool: "undo", status: "pending", sha: "c0e0",
                           args: #"{"action_id":90,"reason":"back","setting":{"key":"auto_merge","from":"umbrella","value":"all"}}"#)
        ], chat: true)
        let cards = actions(state(Fixture.inputs(chat: chat)))
        XCTAssertEqual(cards.dropFirst().map(\.change), [
            "Undo #3 · Who merges: you → Watchman, main included", nil,
            "Undo #90 · Who merges: Watchman, into the umbrella → Watchman, main included"
        ], "an undo without its change, whose action is not in the record, does not read")
    }

    /// A first choice of a setting reads as one, not "X → X"; an undo back to no choice names the default it brings.
    func testFirstChoiceIsNotXToX() {
        XCTAssertEqual(WatchmanSettingChange.line(key: "auto_merge", from: "", to: "all"),
                       "Who merges: not chosen yet → Watchman, main included")
        XCTAssertEqual(WatchmanSettingChange.line(key: "auto_merge", from: "off", to: ""),
                       "Who merges: you → not chosen (Watchman, main included)")
    }

    /// The phone's titles, labels and defaults are Go's (`internal/orchestrator/testdata/setting_labels.json`, which
    /// Go checks against its own tables). Read from the checkout through `#filePath`: the simulator only.
    func testSettingLabelsMatchTheTower() throws {
        struct Golden: Decodable {
            let titles: [String: String]
            let defaults: [String: String]
            let labels: [String: [String: String]]
        }
        let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let golden = try JSONDecoder().decode(
            Golden.self, from: Data(contentsOf: repo.appendingPathComponent("internal/orchestrator/testdata/setting_labels.json")))
        XCTAssertEqual(WatchmanSettingChange.titles, golden.titles)
        XCTAssertEqual(WatchmanSettingChange.defaults, golden.defaults)
        for (key, values) in golden.labels {
            for (value, label) in values {
                XCTAssertEqual(WatchmanSettingChange.label(key, value), label, "\(key)=\(value)")
            }
        }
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

    /// Actions whose chat was cleared fold under their own line, opened like a day.
    func testClearedActionsFold() {
        let chat = Fixture.record([
            Fixture.action(1, at: "2026-12-12T12:00:00Z", result: #"{"line":"Restarted #59"}"#, cleared: true),
            Fixture.action(2, at: "2026-12-12T12:10:00Z", result: #"{"line":"Restarted #60"}"#, cleared: true),
            Fixture.message(3, at: "2026-12-12T13:58:00Z", text: "and now?")
        ], chat: true)
        let read = state(Fixture.inputs(log: nil, chat: chat))
        let cleared = read.days.first
        XCTAssertEqual(cleared?.id, WatchmanSegmentState.clearedDayID)
        XCTAssertEqual(cleared?.title, "Earlier actions (chat cleared)")
        XCTAssertEqual(cleared?.folded, true)
        XCTAssertEqual(cleared?.rows.count, 2)
        XCTAssertEqual(rows(read).count, 1, "today keeps the message only")
        var opened = Fixture.inputs(log: nil, chat: chat)
        opened.openDays = [WatchmanSegmentState.clearedDayID]
        XCTAssertEqual(state(opened).days.first?.folded, false)
    }

    /// A send joins Today even when Today is not the last section (cleared actions sort first).
    func testSendJoinsTodayWhereverItIs() async {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.send(text: "status?", workbenchID: Fixture.workbenchID)
        let chat = Fixture.record([
            Fixture.message(3, at: "2026-12-12T13:58:00Z", text: "and now?"),
            Fixture.action(1, at: "2026-12-12T12:00:00Z", result: #"{"line":"Restarted #59"}"#, cleared: true),
            // A day after today (a tower clock ahead of the phone's): today is not the last day.
            Fixture.message(4, at: "2026-12-13T09:00:00Z", text: "from tomorrow")
        ], chat: true)
        let read = state(Fixture.inputs(log: nil, chat: chat, client: client))
        XCTAssertEqual(read.days.filter { $0.id == "2026-12-12" }.count, 1, "one Today: \(read.days.map(\.id))")
        let today = rows(read).compactMap { if case let .message(row) = $0 { row.text } else { nil } }
        XCTAssertEqual(today, ["and now?", "status?"])
    }

    /// An answer that ended on an error says so, in the failure colour, with no empty bubble to read.
    func testFailedAnswerSaysSo() throws {
        let chat = Fixture.record([
            Fixture.message(1, at: "2026-12-12T13:58:00Z", text: "restart search"),
            Fixture.message(2, at: "2026-12-12T13:58:05Z", text: "", role: "assistant", status: "error")
        ], chat: true)
        let answer = try XCTUnwrap(messages(state(Fixture.inputs(chat: chat))).last)
        XCTAssertEqual(answer.status, "The Watchman could not answer. Check what this turn did before you send it again",
                       "a turn can fail after a tool ran")
        XCTAssertTrue(answer.failed)
        XCTAssertFalse(try XCTUnwrap(messages(state(Fixture.inputs())).last).failed)
    }

    /// The Mac asleep: a banner with when it was last seen and how old the feed is, which can be older (#2811).
    func testLastSeenBanner() {
        let asleep = state(Fixture.inputs(mac: .asleep(lastSeen: Fixture.now.addingTimeInterval(-12 * 60))))
        XCTAssertEqual(asleep.banner, "MacBook is asleep · last seen 12 min ago. The feed is as of 12 min ago.")
        let older = state(Fixture.inputs(mac: .asleep(
            lastSeen: Fixture.now.addingTimeInterval(-12 * 60), dataAt: Fixture.now.addingTimeInterval(-3 * 3_600))))
        XCTAssertEqual(older.banner, "MacBook is asleep · last seen 12 min ago. The feed is as of 3 h ago.")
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
        let log = Fixture.record([
            Fixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42, prURL: "https://github.com/acme/app/pull/42")
        ])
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
        let serverAway = state(Fixture.inputs(
            client: client, mac: .asleep(lastSeen: Fixture.now.addingTimeInterval(-720)), host: .server(device: "d1")))
        XCTAssertEqual(messages(serverAway).last?.status, "Waiting for your tower — sent when it is back")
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

        // Another restart before the old row's dismissal landed: both rows, one message.
        let again = WatchmanChatClient(link: outbox.link)
        again.receive(rows: outbox.rows(failing: [first.id: (.deviceNotAllowed, refusal)]))
        XCTAssertEqual(messages(state(Fixture.inputs(chat: nil, client: again))).map(\.text), ["restart search index"])
        XCTAssertEqual(again.messages.first?.id, outbox.enqueued[1].id)
        XCTAssertTrue(outbox.dismissed.contains(first.id))
    }

    /// Send again stored, then failed too, and the old row's dismissal lost to a relaunch: two failed rows of one
    /// key, neither live. One message shows, from the newest row; the older row is cleared.
    func testTwoFailedRowsOfOneKeyShowOnce() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.send(text: "restart search index", workbenchID: Fixture.workbenchID)
        let first = try XCTUnwrap(outbox.enqueued.first)
        client.receive(rows: outbox.rows(failing: [first.id: (.deviceNotAllowed, "refused")]))
        await client.resend(first.id)
        let second = try XCTUnwrap(outbox.enqueued.last)
        let relaunched = WatchmanChatClient(link: outbox.link)
        relaunched.receive(rows: outbox.rows(failing: [first.id: (.deviceNotAllowed, "refused"), second.id: (.deviceNotAllowed, "still refused")]))
        XCTAssertEqual(relaunched.messages.map(\.id), [second.id])
        XCTAssertEqual(messages(state(Fixture.inputs(chat: nil, client: relaunched))).map(\.status), ["still refused"])
        XCTAssertEqual(outbox.dismissed.last, first.id)
    }

    /// Send again whose write fails keeps the failed row and its words: nothing is lost, it can be tried again.
    func testResendWriteFailureKeepsTheRow() async throws {
        let outbox = FakeWatchmanOutbox()
        let client = WatchmanChatClient(link: outbox.link)
        await client.send(text: "restart search index", workbenchID: Fixture.workbenchID)
        let first = try XCTUnwrap(outbox.enqueued.first)
        client.receive(rows: outbox.rows(failing: [first.id: (.deviceNotAllowed, "refused")]))
        let shown = try XCTUnwrap(messages(state(Fixture.inputs(client: client))).last)
        outbox.failWrites = true
        await client.resend(try XCTUnwrap(shown.resendID))
        XCTAssertEqual(outbox.dismissed, [], "the old row stays until a new one is written")
        XCTAssertEqual(client.messages.first?.id, first.id)
        let after = try XCTUnwrap(messages(state(Fixture.inputs(client: client))).last)
        XCTAssertTrue(after.failed)
        XCTAssertEqual(after.status, "Not saved on this iPhone")
        XCTAssertNotNil(after.resendID)
    }

    /// The composer's draft belongs to its workbench: switching projects never carries it over.
    func testDraftStaysWithItsWorkbench() {
        let client = WatchmanChatClient(link: FakeWatchmanOutbox().link)
        client.setDraft("merge #57?", workbenchID: 7)
        XCTAssertEqual(client.draft(workbenchID: 7), "merge #57?")
        XCTAssertEqual(client.draft(workbenchID: 8), "")
        client.setDraft("", workbenchID: 7)
        XCTAssertTrue(client.drafts.isEmpty)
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

    private func groups(_ state: WatchmanSegmentState) -> [WatchmanSegmentState.GroupRow] {
        state.days.flatMap(\.rows).compactMap { if case let .group(row) = $0 { row } else { nil } }
    }

    /// A park is journalled unsure like every item (D43): it reads "parked — why", never "unsure", and is no decision.
    func testParkedGroupIsNotUnsure() throws {
        let onboarding = try XCTUnwrap(groups(state(Fixture.inputs())).first { $0.sessionID == 56 })
        XCTAssertEqual(onboarding.summary, "parked — main is yours")
        XCTAssertTrue(onboarding.parked)
        XCTAssertEqual(onboarding.items.map(\.decideElsewhere), [false])
        XCTAssertEqual(onboarding.items.map(\.text), ["parked — main is yours"])
    }

    /// A group with no session is a target's: its number says so.
    func testTargetOnlyGroupSaysTarget() {
        let log = Fixture.record([Fixture.group(1, at: "2026-12-12T13:40:00Z", session: 0, title: "Billing", items: [Fixture.item(5)])])
        XCTAssertEqual(groups(state(Fixture.inputs(log: log, chat: nil))).first?.title, "target #3 Billing")
    }

    /// A day's line counts each journal item as an event, as the tower does — not one per group.
    func testDaySummaryCountsItems() {
        let log = Fixture.record([
            Fixture.group(1, at: "2026-12-11T16:00:00Z", session: 55, title: "feature/search",
                          items: [Fixture.item(1), Fixture.item(2), Fixture.item(3)])
        ])
        let read = state(Fixture.inputs(log: log))
        XCTAssertEqual(read.days.first?.summary, "3 events, 1 message")
    }

    /// Clear chat folds the done actions away; a Confirm still owed stays in its day, and a folded day pins it.
    func testPendingConfirmIsNeverFolded() throws {
        let chat = Fixture.record([
            Fixture.action(1, at: "2026-12-11T12:00:00Z", tool: "set_setting", status: "pending", sha: "abc", cleared: true),
            Fixture.action(2, at: "2026-12-11T12:05:00Z", result: #"{"line":"Restarted #59"}"#, cleared: true),
            Fixture.action(3, at: "2026-12-12T13:00:00Z", tool: "set_setting", status: "pending", sha: "def", cleared: true),
            Fixture.message(4, at: "2026-12-12T13:58:00Z", text: "and now?")
        ], chat: true)
        let read = state(Fixture.inputs(log: nil, chat: chat))
        func ids(_ rows: [WatchmanSegmentState.Row]) -> [Int64] {
            rows.compactMap { if case let .action(action) = $0 { action.actionID } else { nil } }
        }
        let cleared = try XCTUnwrap(read.days.first { $0.id == WatchmanSegmentState.clearedDayID })
        XCTAssertEqual(ids(cleared.rows), [2])
        let yesterday = try XCTUnwrap(read.days.first { $0.id == "2026-12-11" })
        XCTAssertTrue(yesterday.folded)
        XCTAssertEqual(ids(yesterday.rows), [1])
        XCTAssertEqual(ids(yesterday.pinned), [1], "a folded day still shows the Confirm owed")
        XCTAssertEqual(yesterday.summary, "2 events, 0 messages", "the day counts its cleared actions too")
        XCTAssertEqual(ids(rows(read)), [3], "today keeps its owed Confirm in place")
        XCTAssertEqual(read.days.first { $0.id == "2026-12-12" }?.pinned.count, 0, "an open day pins nothing")
    }

    /// Now's header names what rebuilt it; an event after the paragraph says it lags.
    func testNowTriggerAndStale() throws {
        let card = #"{"body":"Two sessions run.","built_at":"2026-12-12T14:00:00Z","trigger":"after #5 finished","#
            + #""error":"","paused":false,"stale":true}"#
        let now = try XCTUnwrap(state(Fixture.inputs(chat: Fixture.record([], chat: true, now: card))).now)
        let time = try XCTUnwrap(OrchestratorTime.parse("2026-12-12T14:00:00Z")).formatted(date: .omitted, time: .shortened)
        XCTAssertEqual(now.header, "Now · \(time), after #5 finished")
        XCTAssertEqual(now.line, "Summary from \(time) — the feed below has newer events. Refresh to update.")
        let fresh = card.replacingOccurrences(of: #""stale":true"#, with: #""stale":false"#)
        XCTAssertNil(try XCTUnwrap(state(Fixture.inputs(chat: Fixture.record([], chat: true, now: fresh))).now).line)
        let failed = card.replacingOccurrences(of: #""error":"""#, with: #""error":"timeout""#)
        XCTAssertEqual(try XCTUnwrap(state(Fixture.inputs(chat: Fixture.record([], chat: true, now: failed))).now).line, "timeout",
                       "a failed build outranks the lag")
    }

    /// A send while a turn runs would be refused `turn_running`: Send waits, with the line, and the draft stays.
    func testSendWaitsForTheRunningTurn() {
        let running = state(Fixture.inputs(chat: Fixture.record([], chat: true, turnRunning: true)))
        XCTAssertEqual(running.sendLine, "A turn is running — send when it finishes")
        XCTAssertNil(state(Fixture.inputs()).sendLine)
    }

    /// A tower gone asleep or offline after it published turn_running never clears it: Send does not wait on it.
    func testTurnRunningOfASilentTowerDoesNotBlockSend() {
        let record = Fixture.record([], chat: true, turnRunning: true)
        XCTAssertNil(state(Fixture.inputs(chat: record, mac: .offline)).sendLine)
        XCTAssertNil(state(Fixture.inputs(chat: record, mac: .asleep(lastSeen: Fixture.now.addingTimeInterval(-600)))).sendLine)
    }

    /// OK or Correct… given on the tower settles an unsure decision: no pointer to decide it there any more.
    func testJudgedUnsureItemHasNoPointer() throws {
        let items = [Fixture.item(5, unsure: true, question: "Owed?"), Fixture.item(6, unsure: true, feedback: "ok", question: "OK'd?"),
                     Fixture.item(7, unsure: true, feedback: "corrected", question: "Corrected?")]
        let log = Fixture.record([Fixture.group(1, at: "2026-12-12T13:40:00Z", session: 57, title: "Billing", items: items)])
        let group = try XCTUnwrap(groups(state(Fixture.inputs(log: log, chat: nil))).first)
        XCTAssertEqual(group.items.filter(\.decideElsewhere).map(\.text), ["Owed?"])
    }
}

/// Project setup behind ⚙: the Watchman settings and the goal edit here, the workflow only reads.
@MainActor
final class ProjectSetupPageTests: XCTestCase {
    func testHoldsWatchmanSettings() throws {
        let model = WatchmanSetupFixture(value: "off", source: "project", goal: "Small PRs").model()
        XCTAssertTrue(model.canEdit, "who merges and the goal are editable here")
        XCTAssertEqual(WatchmanTowerText.readOnly(.mac, policyOff: false), "Change it on the Mac or ask the Watchman in the chat")
        XCTAssertEqual(WatchmanTowerText.readOnly(.mac, policyOff: true), "Change it on the Mac")
        XCTAssertEqual(WatchmanTowerText.readOnly(.server(device: "d1"), policyOff: true), "Change it on your tower")
        XCTAssertFalse(WatchmanTowerText.truncated(.server(device: "d1")).contains("Mac"))
        let long = (1...12).map { "Step \($0): run the checks for part \($0) of the build." }.joined(separator: "\n")

        let setup = try XCTUnwrap(OrchestratorSetup.decode(Data("""
        {"workbench_id":7,"instructions":"Run the tests first.","procedure":"\(long.replacingOccurrences(of: "\n", with: "\\n"))",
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
        XCTAssertTrue(labels.contains(long), "the whole procedure, no line limit")
        XCTAssertTrue(labels.contains(WatchmanTowerText.readOnly(.mac, policyOff: false)))
        XCTAssertTrue(labels.contains(WatchmanTowerText.truncated(.mac)))
        XCTAssertTrue(labels.contains(ProjectSetupText.footer))
    }

    /// A long procedure is drawn whole: twelve lines stand taller than six (no line limit cuts them).
    func testFieldDrawsTheWholeText() {
        func height(_ lines: Int) -> CGFloat {
            let text = (1...lines).map { "Step \($0)" }.joined(separator: "\n")
            return UIHostingController(rootView: ProjectSetupField(title: ProjectSetupText.procedure, text: text))
                .sizeThatFits(in: CGSize(width: 320, height: 10_000)).height
        }
        XCTAssertGreaterThan(height(12), height(6) + 50)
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

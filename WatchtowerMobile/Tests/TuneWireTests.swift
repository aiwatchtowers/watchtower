import ChatWire
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The phone's types for the Inbox Tune kinds (`TuneWire.swift`), read from the shared fixture
/// `WatchtowerKit/Tests/Fixtures/chat/tune.json` that the hub is pinned to (`TestTuneKinds_MatchTheKitFixture`,
/// `TestTuneFeed_PayloadMatchesTheKitFixture`).
final class TuneWireTests: XCTestCase {
    private static let fixtureURL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerMobile
        .deletingLastPathComponent()
        .appendingPathComponent("WatchtowerKit/Tests/Fixtures/chat/tune.json")

    private func fixture() throws -> [String: Any] {
        try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: Self.fixtureURL)) as? [String: Any])
    }

    /// One fixture case's `params`, as the request carries them.
    private func params(kind: String) throws -> [String: JSONValue] {
        let actions = try XCTUnwrap(try fixture()["actions"] as? [[String: Any]])
        let action = try XCTUnwrap(actions.first { $0["kind"] as? String == kind }, kind)
        let data = try JSONSerialization.data(withJSONObject: try XCTUnwrap(action["params"]))
        return try JSONDecoder().decode([String: JSONValue].self, from: data)
    }

    /// One fixture case's `params` by its name (a kind with two cases).
    private func params(name: String) throws -> [String: JSONValue] {
        let actions = try XCTUnwrap(try fixture()["actions"] as? [[String: Any]])
        let action = try XCTUnwrap(actions.first { $0["name"] as? String == name }, name)
        let data = try JSONSerialization.data(withJSONObject: try XCTUnwrap(action["params"]))
        return try JSONDecoder().decode([String: JSONValue].self, from: data)
    }

    /// Each kind's params encode to the fixture's keys and values, and read back.
    func testParamsMatchTheGoFixture() throws {
        let start = TuneStartParams(folderID: 7, new: false, clientKey: "8F1C2B3A-0000-4000-8000-000000000001")
        let turn = TuneTurnParams(
            conversationID: 1, text: "Why is this card in Needs reply?", clientKey: "8F1C2B3A-0000-4000-8000-000000000002"
        )
        let cancel = TuneCancelParams(conversationID: 1, turnID: "hub-8F1C2B3A-0000-4000-8000-000000000002")
        let feed = TuneFeedRequestParams(conversationID: 1, purpose: .open)
        let edit = TuneTurnParams(
            conversationID: 2, text: "How far now?", clientKey: "8F1C2B3A-0000-4000-8000-000000000003", mode: .edit, messageID: 1
        )
        let select = TuneBranchSelectParams(conversationID: 2, messageID: 1)

        XCTAssertEqual(try start.wireParams(), try params(kind: "tune_start"))
        XCTAssertEqual(try turn.wireParams(), try params(kind: "tune_turn"))
        XCTAssertEqual(try cancel.wireParams(), try params(kind: "tune_cancel"))
        XCTAssertEqual(try feed.wireParams(), try params(kind: "tune_feed_request"))
        XCTAssertEqual(try edit.wireParams(), try params(name: "edit an owner message of a Watchman goal chat"))
        XCTAssertEqual(try select.wireParams(), try params(kind: "tune_branch_select"))

        XCTAssertEqual(try TuneStartParams(wireParams: try params(kind: "tune_start")), start)
        XCTAssertEqual(try TuneTurnParams(wireParams: try params(kind: "tune_turn")), turn)
        XCTAssertEqual(try TuneCancelParams(wireParams: try params(kind: "tune_cancel")), cancel)
        XCTAssertEqual(try TuneFeedRequestParams(wireParams: try params(kind: "tune_feed_request")), feed)
        let readEdit = try TuneTurnParams(wireParams: try params(name: "edit an owner message of a Watchman goal chat"))
        XCTAssertEqual(readEdit, edit)
        XCTAssertEqual(readEdit.turnMode, .edit)
        XCTAssertEqual(try TuneBranchSelectParams(wireParams: try params(kind: "tune_branch_select")), select)

        XCTAssertEqual(TuneStartParams.actionKind, .tuneStart)
        XCTAssertEqual(TuneTurnParams.actionKind, .tuneTurn)
        XCTAssertEqual(TuneCancelParams.actionKind, .tuneCancel)
        XCTAssertEqual(TuneFeedRequestParams.actionKind, .tuneFeedRequest)
        XCTAssertEqual(TuneBranchSelectParams.actionKind, .tuneBranchSelect)

        let actions = try XCTUnwrap(try fixture()["actions"] as? [[String: Any]])
        XCTAssertEqual(
            Set(actions.compactMap { $0["kind"] as? String }),
            ["tune_start", "tune_turn", "tune_cancel", "tune_feed_request", "tune_branch_select"],
            "a new fixture kind needs its params type here"
        )
    }

    /// The `tune_feed` record decodes through the Kit's SliceMirror, its `feed` as ChatWire's `ChatFeed`.
    func testTuneFeedDecodesTheGoFixture() throws {
        let data = try JSONSerialization.data(withJSONObject: try XCTUnwrap(try fixture()["tune_feed"]))
        let tune = try TuneFeed.decode(payload: data)

        XCTAssertEqual(TuneFeed.sliceKind, .tuneFeed)
        XCTAssertEqual(TuneFeed.recordName(conversationID: 1), "tune_feed-1")

        XCTAssertEqual(tune.feed.conversation.id, 1)
        XCTAssertEqual(tune.feed.conversation.title, "Why is this card in Needs reply?")
        XCTAssertEqual(tune.feed.messages.map(\.id), [1, 2])
        XCTAssertFalse(tune.feed.hasMore)
        let owner = tune.feed.messages[0]
        XCTAssertEqual(owner.parts?.map(\.kind), [ChatPartKind.text, ChatPartKind.rememberMark])
        XCTAssertEqual(
            owner.parts?.last?.payload,
            .object(["rule": .string("keep replies short"), "outcome": .string("added")])
        )
        XCTAssertEqual(tune.feed.messages[1].steps.map(\.name), ["inbox_overview"])

        XCTAssertTrue(tune.running)
        XCTAssertTrue(tune.stoppable)
        XCTAssertEqual(tune.turnID, "hub-8F1C2B3A-0000-4000-8000-000000000002")
        XCTAssertEqual(tune.startedBy, "AAAAAAAA-0000-4000-8000-0000000000A1")
        let proposal = try XCTUnwrap(tune.proposals.first)
        XCTAssertEqual(tune.proposals.count, 1)
        XCTAssertEqual([proposal.actionID, proposal.messageID], [1, 2])
        XCTAssertEqual([proposal.tool, proposal.status], ["propose_inbox_route", "pending"])
        let card = try XCTUnwrap(proposal.carriedCard, "a pending proposal's card decodes with the interface's keys")
        XCTAssertEqual(card.id, "a1")
        XCTAssertEqual(card.approval?.title, "Move to a folder")
        XCTAssertEqual(card.approval?.argsSHA256, card.contentHash)
        XCTAssertEqual(tune.notice, "Your Mac could not save the end of this reply")
        XCTAssertFalse(tune.more)
    }

    /// A goal chat proposal's `line` decodes and the strip shows it under "tool · status"; a proposal without one
    /// (an older tower) decodes with "" and shows the head alone.
    func testProposalLineDecodesAndShows() throws {
        let dec = JSONDecoder()
        let withLine = try dec.decode(TuneFeed.Proposal.self, from: Data(
            #"{"actionId":3,"tool":"close_session","status":"applied","messageId":2,"line":"Closed #12: worktree removed"}"#.utf8))
        XCTAssertEqual(TuneText.proposalLine(withLine), "Close a session · Done\nClosed #12: worktree removed")
        let bare = try dec.decode(TuneFeed.Proposal.self, from: Data(
            #"{"actionId":3,"tool":"close_session","status":"applied","messageId":2}"#.utf8))
        XCTAssertEqual(TuneText.proposalLine(bare), "Close a session · Done")
    }

    /// An applied goal chat goal or instruction write's `previous` decodes and the strip shows it as the Mac card's
    /// "Was:" row under "tool · status"; a proposal without one (nothing replaced, an older tower) shows no such row.
    func testProposalPreviousDecodesAndShowsAsWas() throws {
        let dec = JSONDecoder()
        let withPrevious = try dec.decode(TuneFeed.Proposal.self, from: Data(
            #"{"actionId":4,"tool":"watchman_instruction_set","status":"applied","messageId":2,"previous":"keep the tests green"}"#
                .utf8))
        XCTAssertEqual(withPrevious.previous, "keep the tests green")
        XCTAssertEqual(TuneText.proposalLine(withPrevious).components(separatedBy: "\n").last, "Was: keep the tests green")
        let bare = try dec.decode(TuneFeed.Proposal.self, from: Data(
            #"{"actionId":4,"tool":"watchman_instruction_set","status":"applied","messageId":2}"#.utf8))
        XCTAssertEqual(bare.previous, "")
        XCTAssertFalse(TuneText.proposalLine(bare).contains("Was:"))
    }

    /// A line to an agent shows what became of it in place of "Done", which only said it was queued; one from an older
    /// tower, or whose message row is gone, keeps the status.
    func testAgentLineShowsItsState() throws {
        func line(_ state: String) throws -> TuneFeed.Proposal {
            try JSONDecoder().decode(TuneFeed.Proposal.self, from: Data(
                #"{"actionId":5,"tool":"watchman_agent_line","status":"applied","messageId":2\#(state)}"#.utf8))
        }
        let title = TuneText.tool("watchman_agent_line")
        XCTAssertEqual(TuneText.proposalLine(try line(#","stateText":"delivery not confirmed""#)), "\(title) · delivery not confirmed")
        XCTAssertEqual(TuneText.proposalLine(try line("")), "\(title) · Done")
    }

    /// A record with nothing running: the optional keys are absent and `proposals` may be null (a Go nil slice).
    func testIdleFeedWithoutOptionalKeysDecodes() throws {
        let json = #"""
        {"feed":{"conversation":{"id":3,"title":"","routing":{"mode":"auto"},"actual_provider":"","actual_model":"",
        "routing_reason":""},"messages":[],"has_more":false,"artifacts":[],"actions":[]},
        "running":false,"stoppable":false,"proposals":null,"more":true}
        """#
        let tune = try TuneFeed.decode(payload: Data(json.utf8))
        XCTAssertFalse(tune.running)
        XCTAssertFalse(tune.stoppable)
        XCTAssertNil(tune.turnID)
        XCTAssertNil(tune.startedBy)
        XCTAssertNil(tune.notice)
        XCTAssertEqual(tune.proposals, [])
        XCTAssertTrue(tune.more)
    }

    /// The fixture's refusal, as the relay echo carries it, is the chat's busy reason with the hub's sentence.
    func testRefusalDecodes() throws {
        let refusal = try XCTUnwrap(try fixture()["refusal"] as? [String: Any])
        let echo: [String: Any] = [
            "created_at": 1_700_000_000, "id": "A1", "params": [String: Any](),
            "kind": try XCTUnwrap(refusal["kind"]), "status": try XCTUnwrap(refusal["status"]),
            "reason": try XCTUnwrap(refusal["reason"]), "error_message": try XCTUnwrap(refusal["message"])
        ]
        let decoded = try RelayCoder.makeDecoder().decode(
            ActionRequestPayload.self, from: try JSONSerialization.data(withJSONObject: echo)
        )
        XCTAssertEqual(decoded.kind, .tuneTurn)
        XCTAssertEqual(decoded.status, .failed)
        XCTAssertEqual(decoded.reason, .conversationBusy)
        XCTAssertEqual(ChatActionReason(decoded.reason), .conversationBusy)
        XCTAssertEqual(decoded.errorMessage, "This chat is already answering. Wait for it or stop it.")
    }

    /// A Watchman turn's files go as `attachment_ids` and read back; a turn without files has no such key (the hub
    /// and an older tower read the fixture's shape).
    func testTurnAttachmentIDsRoundTripAndAbsentWhenNone() throws {
        let withFiles = TuneTurnParams(conversationID: 9, text: "Read this", clientKey: "k", attachmentIDs: [501, 502])
        let wire = try withFiles.wireParams()
        XCTAssertEqual(wire["attachment_ids"], .array([.integer(501), .integer(502)]))
        XCTAssertEqual(try TuneTurnParams(wireParams: wire), withFiles)

        let bare = TuneTurnParams(conversationID: 9, text: "Hi", clientKey: "k", attachmentIDs: [])
        XCTAssertNil(try bare.wireParams()["attachment_ids"], "no files, no key")
        XCTAssertNil(try TuneTurnParams(wireParams: try bare.wireParams()).attachmentIDs)
    }

    /// A send carries no `mode` or `message_id` (a tower without modes reads it unchanged); a regenerate carries its
    /// mode and the reply, and reads back as one.
    func testTurnModeKeysOnlyForEditAndRegenerate() throws {
        let send = try TuneTurnParams(conversationID: 9, text: "Hi", clientKey: "k", mode: .send, messageID: 4).wireParams()
        XCTAssertNil(send["mode"])
        XCTAssertNil(send["message_id"])
        XCTAssertEqual(try TuneTurnParams(wireParams: send).turnMode, .send)

        let regenerate = TuneTurnParams(conversationID: 9, text: "", clientKey: "k", mode: .regenerate, messageID: 7)
        let wire = try regenerate.wireParams()
        XCTAssertEqual(wire["mode"], .string("regenerate"))
        XCTAssertEqual(wire["message_id"], .integer(7))
        XCTAssertEqual(try TuneTurnParams(wireParams: wire), regenerate)
    }

    /// The Watchman goal chat's record: `branches`, the reply's siblings with their ids, the running reply; the model
    /// pick (`routing`, `models`) decodes without breaking the record.
    func testWatchmanTuneFeedDecodesTheGoFixture() throws {
        let data = try JSONSerialization.data(withJSONObject: try XCTUnwrap(try fixture()["watchman_tune_feed"]))
        let tune = try TuneFeed.decode(payload: data)
        XCTAssertTrue(tune.branches)
        XCTAssertEqual(tune.runningMessageID, 3)
        XCTAssertTrue(tune.running)
        XCTAssertEqual(tune.proposals.map(\.stateText), ["waiting: the agent is busy"])
        let reply = try XCTUnwrap(tune.feed.messages.first { $0.id == 2 })
        XCTAssertEqual(reply.siblings.count, 2)
        XCTAssertEqual(reply.siblings.ids, [2, 3])
        XCTAssertEqual(reply.siblings.neighbour(1), 3)
        // Watchman's goal report after it is a note, no reply (`notes`).
        XCTAssertEqual(tune.notes, [4])
        XCTAssertEqual(tune.feed.messages.last?.id, 4)
        // The model pick: the hub's `routing` and `models` (`display_name`, `pdf`) read through the relay decoder.
        XCTAssertEqual(tune.routing, ChatRouting(mode: "pinned", provider: "codex", model: "gpt-x"))
        XCTAssertEqual(tune.models?.map(\.displayName), ["Claude", "Codex"])
        XCTAssertEqual(tune.models?.map(\.pdf), [true, false])
        XCTAssertEqual(tune.models?.map(\.model), ["sonnet", "gpt-x"])

        // The Inbox Tune record has neither key: no branches, no running reply.
        let inbox = try TuneFeed.decode(payload: JSONSerialization.data(withJSONObject: try XCTUnwrap(try fixture()["tune_feed"])))
        XCTAssertFalse(inbox.branches)
        XCTAssertNil(inbox.runningMessageID)
        XCTAssertEqual(inbox.notes, [])
    }

    /// The messages the Mac has taken and not answered: present (even empty) on a Mac that keeps them itself, absent
    /// from an older one and from the Inbox Tune record.
    func testTakenDecodesAndItsAbsenceIsAnOlderMac() throws {
        let watchman = try TuneFeed.decode(
            payload: JSONSerialization.data(withJSONObject: try XCTUnwrap(try fixture()["watchman_tune_feed"]))
        )
        let entry = try XCTUnwrap(watchman.taken?.first)
        XCTAssertEqual(watchman.taken?.count, 1)
        XCTAssertEqual(entry.turnID, "hub-9A20")
        XCTAssertEqual(entry.text, "And the docs?")
        XCTAssertEqual(entry.createdAt, Date(timeIntervalSince1970: 1_764_496_810))
        XCTAssertEqual(entry.startedBy, "2B9F6C1E")
        XCTAssertEqual(entry.error, "")
        XCTAssertTrue(entry.isOwn(deviceID: "2b9f6c1e"))
        XCTAssertFalse(entry.isOwn(deviceID: "another"))
        XCTAssertFalse(entry.isOwn(deviceID: nil))
        XCTAssertFalse(watchman.checking)

        let inbox = try TuneFeed.decode(payload: JSONSerialization.data(withJSONObject: try XCTUnwrap(try fixture()["tune_feed"])))
        XCTAssertNil(inbox.taken)
        XCTAssertEqual(try goalChat("").taken, nil)
        XCTAssertEqual(try goalChat(#","taken":[]"#).taken, [])
    }

    func testCheckingReadOnlyAndPickDroppedDecodeAndDefaultOff() throws {
        let marked = try goalChat(#","checking":true"#, message: #","read_only":true,"pick_dropped":true"#)
        XCTAssertTrue(marked.checking)
        XCTAssertEqual(marked.feed.messages.first?.readOnly, true)
        XCTAssertEqual(marked.feed.messages.first?.pickDropped, true)
        let plain = try goalChat("")
        XCTAssertFalse(plain.checking)
        XCTAssertEqual(plain.feed.messages.first?.readOnly, false)
        XCTAssertEqual(plain.feed.messages.first?.pickDropped, false)
    }

    /// `waiting` goes only with a Take back; a Stop keeps the params an older Mac knows.
    func testCancelCarriesWaitingOnlyForATakeBack() throws {
        XCTAssertNil(try TuneCancelParams(conversationID: 7, turnID: "hub-K").wireParams()["waiting"])
        let back = TuneCancelParams(conversationID: 7, turnID: "hub-K", waiting: true)
        XCTAssertEqual(try back.wireParams()["waiting"], .bool(true))
        XCTAssertEqual(try TuneCancelParams(wireParams: back.wireParams()), back)
    }

    private func goalChat(_ keys: String, message: String = "") throws -> TuneFeed {
        try TuneFeed.decode(payload: Data(#"""
        {"feed":{"conversation":{"id":3,"title":"","routing":{"mode":"auto"},"actual_provider":"","actual_model":"",
        "routing_reason":""},"messages":[{"id":1,"role":"user","text":"Hold the release","text_cut":false,"status":"complete",
        "error_code":"","error_message":"","created_at":1764496800,"siblings":{"index":1,"count":1},"attachments":[],
        "steps":[],"parts":[]\#(message)}],"has_more":false,"artifacts":[],"actions":[]},
        "running":false,"stoppable":false,"proposals":[],"more":false\#(keys)}
        """#.utf8))
    }
}

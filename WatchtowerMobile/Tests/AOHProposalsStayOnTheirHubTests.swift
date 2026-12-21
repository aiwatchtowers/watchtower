import ChatWire
import Foundation
import WatchtowerInterface
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Codex #7: while the always-on host holds the lease the Inbox tab reads the host's Inbox, but the Inbox Tune and
/// Watchman proposals are the tower's chat actions, which never ship to the host. A proposal's card is looked up and
/// decided on the hub whose chats made it (`AppEnvironment.proposalChat`), never on the Inbox the tab follows: the
/// host numbers its own actions, so the same id there is another action. Writers of the press: the tower only; a
/// `not_holder` refusal of an approval never reaches the holder (`InboxCenter.carries` carries no approval).
@MainActor
final class AOHProposalsStayOnTheirHubTests: XCTestCase {
    private static let proposal = TuneFeed.Proposal(actionID: 101, tool: "propose_inbox_route", status: "pending", messageID: 2)
    private static let towerArgs = String(repeating: "a", count: 64)
    private static let hostArgs = String(repeating: "b", count: 64)

    /// The tower holds the Tune proposal as action 101; the host has an automation's Slack send under the same id.
    private func workspace(holder: String) async throws -> AOHWorkspaceFixture {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats()
        fixture.lease(holder: holder, lastWriter: holder)
        await fixture.env.refreshWorkspace()
        fixture.tower.inbox.apply(feed(tool: Self.proposal.tool, args: Self.towerArgs))
        fixture.host.inbox.apply(feed(tool: "send_slack_message", args: Self.hostArgs))
        return fixture
    }

    private func feed(tool: String, args: String) -> Feed {
        var feed = DemoSeed.Inbox.feed(now: Date())
        if let index = feed.cards.firstIndex(where: { $0.id == DemoSeed.Inbox.slackProposal }) {
            feed.cards[index].approval?.tool = tool
            feed.cards[index].approval?.argsSHA256 = args
        }
        return feed
    }

    private func queuedInboxActs(_ session: HubSession) -> Int {
        ((try? session.store.pendingActions()) ?? []).filter { $0.action.kind == .inboxAct }.count
    }

    private func tuneChat(_ env: AppEnvironment) -> ProposalChat {
        env.proposalChat { $0.tuneSession(folderID: 7, deviceID: nil) }
    }

    func testATuneProposalIsLookedUpAndDecidedOnTheTowerWhileTheHostHolds() async throws {
        let fixture = try await workspace(holder: AOHWorkspaceFixture.piHost)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the tab reads the holder's Inbox")
        let chat = tuneChat(fixture.env)
        XCTAssertTrue(chat.chats === fixture.tower.chats, "the Tune chat is the tower's")
        XCTAssertTrue(chat.inbox === fixture.tower.inbox, "its proposals' cards are the tower's too")
        // The holder's Inbox would resolve 101 to another action: the finding this guards.
        guard case let .card(wrong)? = InboxTuneProposals.rows([Self.proposal], inbox: fixture.env.inbox).first else {
            return XCTFail("the host's card under the same id")
        }
        XCTAssertEqual(wrong.approval?.tool, "send_slack_message")

        guard case let .card(card)? = InboxTuneProposals.rows([Self.proposal], inbox: chat.inbox).first else {
            return XCTFail("the tower's Needs approval card")
        }
        XCTAssertEqual(card.approval?.tool, Self.proposal.tool)
        let services = InboxApprovalCard.services(
            center: chat.inbox, card: card, grants: .all, hubAway: false, hubName: "Acme Mac", now: fixture.now
        )
        services.decide(ChatAgentAction(inboxCard: card), .approve(patch: nil))
        try await poll({ self.queuedInboxActs(fixture.tower) == 1 }, "Approve queued on the tower")
        XCTAssertEqual(queuedInboxActs(fixture.host), 0, "the host's action under the same id is never pressed")
    }

    /// The rule does not follow the lease, and an open chat keeps the hub it was opened on: a lease moved or a hub
    /// switched while the sheet is open never splits the proposals from their cards.
    func testAnOpenChatKeepsItsHubWhenTheLeaseMovesOrTheHubSwitches() async throws {
        let fixture = try await workspace(holder: AOHWorkspaceFixture.towerHost)
        let chat = tuneChat(fixture.env)
        XCTAssertTrue(chat.inbox === fixture.tower.inbox)

        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertTrue(tuneChat(fixture.env).inbox === fixture.tower.inbox, "a new chat after the move: still the tower")

        fixture.env.activate(AOHWorkspaceFixture.host)
        XCTAssertTrue(chat.chats === fixture.tower.chats, "the open chat keeps its hub")
        XCTAssertTrue(chat.inbox === fixture.tower.inbox)

        // The zone unreadable (the holder out of reach): the tab falls back to the tower, the chat stays there.
        fixture.zone.set(.unreachable)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.tower)
        XCTAssertTrue(tuneChat(fixture.env).inbox === fixture.tower.inbox)
    }

    /// The tower refused the Approve `not_holder` (the lease moved after the tap). The holder's feed shows a card
    /// under the same id `a<id>` with the very same arguments' hash: still another action (the hash covers the
    /// arguments, not the tool, and each host numbers its own actions), so nothing is sent there, live or queued,
    /// and the refusal stands on the tower's card with its Retry.
    func testARefusedApproveIsNeverSentToTheHolderEvenWithIdenticalArgs() async throws {
        let fixture = try await workspace(holder: AOHWorkspaceFixture.piHost)
        fixture.host.inbox.apply(feed(tool: "send_slack_message", args: Self.towerArgs))
        let request = ActRequest(
            requestID: "req-tune", target: DemoSeed.Inbox.slackProposal, verb: .approval,
            params: ActParams(approvalVerb: .approve, argsSHA256: Self.towerArgs)
        )
        XCTAssertFalse(fixture.host.inbox.carries(request), "an approval is never carried to another hub")
        let resent = await fixture.env.resendNotHolder(
            from: AOHWorkspaceFixture.tower, { _ in request }, createdAt: fixture.now
        )
        XCTAssertFalse(resent)
        XCTAssertEqual(queuedInboxActs(fixture.host), 0)

        // The same press queued on the tower and refused there with nobody waiting (the outbox path, a relaunch).
        let row = try refusedRow(request, at: fixture.now)
        var dismissed: [String] = []
        fixture.tower.inbox.use(dismiss: { dismissed.append($0) }, retryUndelivered: { _ in })
        fixture.tower.inbox.receive(InboxReplicaSnapshot(actions: [row]))
        for _ in 0..<10 { await Task.yield() }
        XCTAssertEqual(queuedInboxActs(fixture.host), 0, "the outbox path never reroutes an approval")
        XCTAssertNil(fixture.host.inbox.notice, "nothing said dropped: the refusal stays where it was pressed")
        XCTAssertTrue(dismissed.isEmpty, "the tower's refused row stays")
        guard case .refused? = fixture.tower.inbox.rowState(InboxPress.row(of: request)) else {
            return XCTFail("the refusal shows on the tower's card, with Retry")
        }
    }

    private func refusedRow(_ request: ActRequest, at: Date) throws -> PendingAction {
        PendingAction(
            id: "act-tune",
            action: ActionRequestPayload(
                id: "act-tune", kind: .inboxAct, entityID: nil, params: try HubTransport.wireParams(request),
                createdAt: at, deviceID: "phone"
            ),
            entityRecordName: nil, createdAt: at, state: .failed, errorMessage: "Another host holds the workspace.",
            reason: .notSupported, result: ["code": .string("not_holder")], echoStatus: nil, actionSeq: nil, epoch: nil,
            delivery: nil, undeliveredReason: nil
        )
    }
}

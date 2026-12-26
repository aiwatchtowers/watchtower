import ChatUI
import ChatWire
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Spec §14: orange appears only on waiting-for-you and ask elements. The
/// project has no snapshot library, so this runs at the tone level: every
/// screen model the demo seed produces lists each colour it draws
/// (`ToneUse`) with a role decided from its data, and the views paint only
/// model tones. SwiftLint's `orange_outside_phone_tone` keeps views and
/// models from naming orange anywhere but `PhoneTone.swift`.
final class OrangeToneTests: XCTestCase {
    func testOrangeOnlyOnWaitingAndAskElementsAcrossTheDemoScreens() throws {
        let now = Date()
        let snapshot = try demoSnapshot(now: now)
        var uses: [ToneUse] = NowModel(snapshot: snapshot, linked: true, now: now).toneUses
        for workbench in snapshot.workbenches {
            uses += WorkbenchCardModel(workbench).toneUses
            uses += try XCTUnwrap(WorkbenchMenuModel(workbenchID: workbench.id, snapshot: snapshot, now: now, asOf: nil)).toneUses
            for filter in BoardFilter.allCases {
                uses += BoardModel(workbenchID: workbench.id, snapshot: snapshot, filter: filter).toneUses
            }
        }
        for target in snapshot.targets {
            uses += try XCTUnwrap(BoardTargetDetailModel(targetID: target.id, snapshot: snapshot, now: now)).toneUses
        }
        let target415 = try XCTUnwrap(BoardTargetDetailModel(targetID: 415, snapshot: snapshot, now: now))
        XCTAssertTrue(target415.toneUses.contains { $0.element == "target 415 waiting header" && $0.role == .waiting })
        for ask in snapshot.asks {
            uses += try XCTUnwrap(AskFormModel(
                askID: ask.id, snapshot: snapshot, draft: AskDraft(), page: 0, now: now, applied: nil, isSending: false
            )).toneUses
        }
        let details = DemoSeed.sessionDetailSlices(now: now)
        func payload(_ kind: SliceKind, _ id: Int64) -> [String: Any]? {
            details.first { $0.0 == kind && $0.1 == id }?.2
        }
        for session in snapshot.sessions {
            let report = try payload(.sessionReport, session.id).map { try mirror(SessionReport.self, $0) }
            let timeline = try payload(.sessionTimeline, session.id).map { try mirror(SessionTimeline.self, $0) }
            uses += try XCTUnwrap(SessionDetailModel(
                sessionID: session.id, snapshot: snapshot, report: report, timeline: timeline, now: now
            )).toneUses
        }

        let queued = OutboxItem(
            id: "q", kind: .sessionStop, entityRecordName: "terminal_session-10", params: [:], createdAt: now, seq: 2,
            delivery: .queued, reason: nil)
        let undelivered = OutboxItem(
            id: "a", kind: .sessionStop, entityRecordName: "terminal_session-10", params: [:], createdAt: now, seq: 1,
            delivery: .undelivered, reason: .noAnswer)
        uses += NowOutboxRows(
            lastFlushStopped: true, queued: [queued], undelivered: [undelivered], snapshot: snapshot, now: now, calendar: .current,
            parked: NowParkedRow(macName: "Acme Mac", sent: 2)
        )?.toneUses ?? []
        uses += NotDeliveredModel(
            items: [undelivered], snapshot: snapshot, macName: "Acme Mac", now: now, calendar: .current,
            retrying: ["a"], errors: ["a": NotDeliveredModel.lockedRetryError]
        ).toneUses
        // The Inbox list under every filter its menu offers (#2427).
        let inbox = DemoSeed.Inbox.feed(now: now)
        for item in InboxFilterMenu(feed: inbox, hidden: InboxHiddenRows(), now: now).items {
            uses += InboxPhoneList(
                feed: inbox, filter: item.filter, hidden: InboxHiddenRows(), now: now, expanding: [], earlierFolded: false,
                olderOpen: false
            ).toneUses
        }

        let orange = uses.filter { $0.tone == .orange }
        XCTAssertFalse(orange.isEmpty, "the demo must draw orange somewhere, or this test proves nothing")
        for use in orange {
            XCTAssertTrue(use.isWaitingOrAsk, "orange on a non-waiting element: \(use.element)")
        }
        XCTAssertTrue(uses.contains { $0.tone != .orange }, "the demo draws other tones too")
    }

    /// A session's orange counts as waiting only when the record is in one
    /// of the orange states; a mislabelled record would fail the test above.
    func testASessionDotIsWaitingOnlyInTheOrangeStates() throws {
        let waiting = try mirror(TerminalSessionState.self, DemoSeed.JSON.session(1, workbench: 1, [
            "state_kind": "needs_approval", "state_tone": "orange"
        ]))
        XCTAssertTrue(SessionRowModel(waiting, now: Date()).toneUses.allSatisfy(\.isWaitingOrAsk))
        let mislabelled = try mirror(TerminalSessionState.self, DemoSeed.JSON.session(2, workbench: 1, [
            "state_kind": "working", "state_tone": "orange"
        ]))
        XCTAssertFalse(SessionRowModel(mislabelled, now: Date()).toneUses.contains { $0.tone == .orange && $0.isWaitingOrAsk })
    }

    /// The tones the phone computes from data (target status, priority, the
    /// Mac chip) are never orange, for every known value and an unknown one.
    func testDataDrivenTonesAreNeverOrange() throws {
        let statuses = WorkbenchTargetStatus.knownValues + [WorkbenchTargetStatus(rawValue: "newer")]
        for status in statuses {
            XCTAssertNotEqual(BoardRowModel.status(status).tone, .orange, "status \(status.rawValue)")
        }
        let priorities = WorkbenchTargetPriority.knownValues + [WorkbenchTargetPriority(rawValue: "newer")]
        for priority in priorities {
            let target = try mirror(WorkbenchTarget.self, DemoSeed.JSON.target(1, workbench: 1, ["priority": priority.rawValue]))
            let row = BoardRowModel(target, snapshot: WorkbenchReplicaSnapshot())
            XCTAssertTrue(row.toneUses.allSatisfy { $0.tone != .orange }, "priority \(priority.rawValue)")
        }
        XCTAssertFalse(EventDetailModel.attendeeTones.contains(.orange), "attendee initials are never orange")
        XCTAssertFalse(EventDetailModel.attendeeTones.contains(.red), "red is the recording colour")
        var snapshot = WorkbenchReplicaSnapshot()
        let now = Date()
        for status in [MacStatus.notConnected, .online(macName: "Acme Mac"), .offline(macName: "Acme Mac", lastSeen: now)] {
            XCTAssertNotEqual(MacStatusRow(status: status, now: now).tone, .orange, "\(status)")
        }
        for status in ["ok", "error", "revoked", "expired", ""] {
            XCTAssertTrue(AccountStatusStyle(status: status).toneUses.allSatisfy { $0.tone != .orange }, "account status \(status)")
        }
        XCTAssertNotEqual(NowModel(snapshot: snapshot, linked: true, now: now).chip.tone, .orange)
        snapshot.heartbeat = HeartbeatPayload(
            updatedAt: now, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [],
            enabledAt: now, ownerUser: "_user", sharing: .none
        )
        XCTAssertNotEqual(NowModel(snapshot: snapshot, linked: true, now: now).chip.tone, .orange)
        XCTAssertNotEqual(NowModel(snapshot: snapshot, linked: true, now: now.addingTimeInterval(2_800)).chip.tone, .orange)
    }

    /// The calendar draws red (recording), purple (the Mac transcribing),
    /// green and the accent; never orange (spec §14).
    @MainActor
    func testTheCalendarScreensNeverDrawOrange() async throws {
        let now = Date()
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport, .demo)
        try await DemoSeed.load(into: hub, now: now)
        let uploader = RecordingUploader(transport: try TestPhone.transport(over: transport, .demo), store: store, deviceID: DemoSeed.device.deviceID)
        try await DemoSeed.loadRecordingDemo(uploader: uploader, store: store, transport: hub, now: now)
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        let calendar = try await store.reader.read { db in try CalendarReplicaSnapshot.read(from: db, store: store) }
        let recordings = try await store.reader.read { db in try PhoneRecordingsSnapshot.read(from: db, store: store) }

        var uses: [ToneUse] = NextMeetingCardModel(events: calendar.events, now: now, calendar: .current)?.toneUses ?? []
        for offset in -1...1 {
            let day = Calendar.current.date(byAdding: .day, value: offset, to: now) ?? now
            uses += AgendaDayModel(day: day, snapshot: calendar, recordings: recordings, now: now, calendar: .current)
                .cards.flatMap(\.toneUses)
        }
        for event in calendar.events {
            uses += try XCTUnwrap(EventDetailModel(
                eventID: event.id, snapshot: calendar, recordings: recordings, now: now, calendar: .current
            )).toneUses
        }
        XCTAssertTrue(uses.contains { $0.tone == .purple }, "the demo shows a recording the tower is transcribing")
        XCTAssertTrue(uses.contains { $0.tone == .red && $0.role == .recording })
        XCTAssertFalse(uses.contains { $0.tone == .orange })
    }

    /// Relay client Phase 3 Task 10: the link failures, the finishing and needs-owner rows of Settings → Macs and
    /// the three-slots screen never draw orange (none of them waits on an ask).
    @MainActor
    func testTheRelayLinkingScreensNeverDrawOrange() {
        let failures: [LinkFailure] = [
            .expired, .signIn, .cannotShare, .noAnswer, .refused, .updateApp, .updateMac, .iCloud("offline"), .local("disk"),
            .tooManyMacs, .needsRelay(macName: "build-box"), .relayUnreachable, .relayNotVerified, .relayFailed,
            .macOnRelay(macName: "Work Mac"), .macNotOnRelay(macName: "build-box")
        ]
        var uses = failures.flatMap(\.toneUses)
        let now = Date()
        let states: [PromotedLink.State] = [.confirmed, .promoteSent, .promoted] + PromotedLink.Reason.allCases.map { .needsOwner($0) }
        let links = states.enumerated().map { index, state in
            var link = DemoSeed.Relay.finishingLink(state, now: now)
            link.link = LinkRecord(
                hubID: "hub-\(index)", macName: "build-box", scope: .private, ownerName: "", userRecordName: "", nonce: "n",
                dataShareURL: nil, relayShareURL: nil
            )
            return link
        }
        for (running, failed) in [(Set<String>(), Set<String>()), (Set(links.map(\.hubID)), []), ([], Set(links.map(\.hubID)))] {
            uses += MacsModel.finishingRows(links, running: running, failed: failed).flatMap(\.toneUses)
        }
        let macs = [DemoSeed.Relay.workMac, DemoSeed.Relay.unknownMac, DemoSeed.Relay.finishingMac]
        for state in [
            RelaySlotsState(macs: macs), RelaySlotsState(macs: macs, removing: macs[0]), RelaySlotsState(macs: macs, failed: macs[1]),
            RelaySlotsState(macs: macs, managing: true)
        ] {
            uses += RelaySlotsModel(state: state, links: [], promoted: [DemoSeed.Relay.finishingLink(.confirmed, now: now)]).toneUses
        }
        XCTAssertFalse(uses.isEmpty)
        XCTAssertFalse(uses.contains { $0.tone == .orange }, "\(uses.filter { $0.tone == .orange }.map(\.element))")
    }

    /// iPhone chat spec §6.2: in the Chats list the waiting colour is only a chat waiting for the owner's approval;
    /// answering, unread and read never draw it. The rows are `ChatUI`'s (unified chat T9): its waiting dot is the
    /// only one in the warning tone.
    func testTheChatListIsOrangeOnlyForAChatWaitingForApproval() throws {
        let now = Date()
        let list = try DemoSeed.Chat.list(now: now)
        let waiting = list.conversations.filter { ChatListRowContent($0, now: now).dot == .waiting }
        XCTAssertFalse(waiting.isEmpty, "the demo has a waiting chat, or this test proves nothing")
        XCTAssertEqual(Set(waiting.map(\.id)), Set(list.conversations.filter { $0.state == .waiting }.map(\.id)))
        for state in [ChatList.State.answering, .unread, .read] {
            let row = ChatListRowContent(ChatList.Conversation(id: 1, title: "t", updatedAt: now, state: state), now: now)
            XCTAssertNotEqual(row.dot, .waiting, state.rawValue)
        }
    }
}

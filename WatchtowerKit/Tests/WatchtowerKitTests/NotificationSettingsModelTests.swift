import Foundation
import WatchtowerE2ETesting
import WatchtowerInterface
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerKit

/// The phone's Settings → Notifications model: what the shared rows show, when they take a change, what a write sends
/// and how a failed one goes back.
@MainActor
final class NotificationSettingsModelTests: XCTestCase {
    private struct Sent: Equatable {
        let id: String
        let command: TowerCommand
        let params: [String: JSONValue]
    }

    private struct SendFailed: Error {}

    /// A fake app: records every `send`, can make it throw, and keeps a hand-set clock.
    @MainActor
    private final class Phone {
        var sent: [Sent] = []
        var dismissed: [String] = []
        var withdrawn: [String] = []
        var failing = false
        var clock = Date(timeIntervalSince1970: 1_765_000_000)
        lazy var model = NotificationSettingsModel(
            link: .init(
                send: { [weak self] id, command, params in
                    guard let self else { return }
                    if failing { throw SendFailed() }
                    let object = try JSONDecoder().decode([String: JSONValue].self, from: params)
                    sent.append(Sent(id: id, command: command, params: object))
                },
                dismiss: { [weak self] in self?.dismissed.append($0) },
                withdraw: { [weak self] in self?.withdrawn.append($0) },
                sendError: { _ in "Couldn't reach your tower." },
                undelivered: { "Not delivered." }
            ),
            now: { [weak self] in self?.clock ?? .distantFuture },
            wait: { _ in try await Task.sleep(for: .seconds(3600)) }
        )

        init(state: NotificationsState = NotificationSettingsModelTests.defaults(), online: Bool = true, canEdit: Bool = true) {
            model.apply(record: state)
            model.online = online
            model.canEdit = canEdit
        }
    }

    // MARK: Fixture: the catalog with its defaults

    nonisolated static func defaults(
        pausedMac: Bool = false, pausedPhone: Bool = false, limited: Bool = false
    ) -> NotificationsState {
        let categories = [
            ("agents", "Agents & Workbench"), ("meetings", "Meetings"), ("briefing", "Briefing & Decisions"),
            ("automations", "Automations"), ("targets", "Targets"), ("account", "Account & System")
        ].map { NotificationCategory(id: $0.0, title: $0.1) }
        // id, category, phone capable, phone default
        let kinds: [(String, String, Bool, Bool)] = [
            ("agent.ask", "agents", true, true), ("agent.permission", "agents", true, true),
            ("agent.session_stopped", "agents", true, true), ("agent.session_failed", "agents", true, true),
            ("agent.target_done", "agents", true, false), ("agent.action_approval", "agents", true, false),
            ("agent.chat_answer", "agents", true, true),
            ("meeting.reminder", "meetings", true, false), ("meeting.still_recording", "meetings", true, false),
            ("meeting.call_audio_silent", "meetings", false, false), ("meeting.transcript", "meetings", true, false),
            ("meeting.voices_to_label", "meetings", true, false),
            ("briefing.ready", "briefing", true, false), ("briefing.decision", "briefing", true, false),
            ("automation.run", "automations", true, false), ("automation.disabled", "automations", true, false),
            ("automation.not_pushed", "automations", true, false),
            ("targets.extract", "targets", false, false),
            ("account.plan_limit", "account", true, false), ("account.purge", "account", true, false),
            ("account.update", "account", false, false)
        ]
        return NotificationsState(
            categories: categories,
            kinds: kinds.map {
                NotificationKindState(
                    id: $0.0, category: $0.1, title: $0.0, caption: "", macCapable: $0.0 != "agent.chat_answer",
                    phoneCapable: $0.2, lockedMac: false, hubNative: false, defaultMac: true, defaultPhone: $0.3,
                    mac: true, phone: $0.3)
            },
            settings: NotificationSettings(
                pausedMac: pausedMac, pausedPhone: pausedPhone, quietEnabled: false, quietStartMin: 1320,
                quietEndMin: 480, phoneMode: "away", reminderMinutes: 5),
            linkedPhones: 1, phoneLimitedToAgents: limited)
    }

    // MARK: Read-outs

    func testOfflineFooterAndDisabled() {
        let phone = Phone(online: false)
        XCTAssertFalse(phone.model.sharedEditable)
        XCTAssertEqual(phone.model.sharedFooter, "Connect to your Mac to change these.")
        XCTAssertTrue(phone.model.kinds(in: "agents").allSatisfy { !$0.enabled })
        XCTAssertEqual(phone.model.categoryRows.first?.value, "5 of 7", "the last known values still show")
        phone.model.setPauseAll(true)
        phone.model.setPhone(kindID: "agent.target_done", on: true)
        XCTAssertNil(phone.model.sending, "nothing is sent offline")
    }

    func testNoGrantFooterAndDisabled() {
        let phone = Phone(canEdit: false)
        XCTAssertFalse(phone.model.sharedEditable)
        XCTAssertEqual(phone.model.sharedFooter, "This iPhone can view these settings but not change them.")
        XCTAssertTrue(phone.model.kinds(in: "meetings").allSatisfy { !$0.enabled })
        phone.model.setCategory("meetings", on: true)
        XCTAssertNil(phone.model.sending)
        XCTAssertEqual(Phone().model.sharedFooter, "These settings are shared with your Mac.")
        XCTAssertTrue(Phone().model.sharedEditable)
    }

    /// A hub without the module publishes no record: once the replica reads none, the model says so; a record that
    /// lands later clears it.
    func testNoRecordIsMissingOnlyAfterARead() {
        let model = Phone().model
        model.apply(record: nil)
        XCTAssertTrue(model.recordMissing)
        XCTAssertNil(model.shown)
        XCTAssertEqual(model.categoryRows, [])
        model.apply(record: Self.defaults())
        XCTAssertFalse(model.recordMissing)
        let fresh = NotificationSettingsModel(link: .init(
            send: { _, _, _ in }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in "" }, undelivered: { "" }))
        XCTAssertFalse(fresh.recordMissing, "nothing read yet is not a missing record")
    }

    func testPauseAllReadsEitherFlagWithCaption() {
        let mac = Phone(state: Self.defaults(pausedMac: true))
        XCTAssertTrue(mac.model.pauseAllOn)
        XCTAssertEqual(mac.model.pauseCaption, "Paused on the Mac only.")
        let phone = Phone(state: Self.defaults(pausedPhone: true))
        XCTAssertTrue(phone.model.pauseAllOn)
        XCTAssertEqual(phone.model.pauseCaption, "Paused on iPhones only.")
        let both = Phone(state: Self.defaults(pausedMac: true, pausedPhone: true))
        XCTAssertTrue(both.model.pauseAllOn)
        XCTAssertNil(both.model.pauseCaption)
        let none = Phone()
        XCTAssertFalse(none.model.pauseAllOn)
        XCTAssertNil(none.model.pauseCaption)
    }

    func testPauseAllOffClearsBoth() async throws {
        let phone = Phone(state: Self.defaults(pausedMac: true))
        phone.model.setPauseAll(false)
        XCTAssertFalse(phone.model.pauseAllOn, "shows at once")
        await phone.model.sending?.value
        let sent = try XCTUnwrap(phone.sent.first)
        XCTAssertEqual(sent.command, .notificationsSetSettings)
        XCTAssertEqual(sent.params["paused_mac"], .bool(false))
        XCTAssertEqual(sent.params["paused_phone"], .bool(false))
        XCTAssertEqual(sent.params["request_id"], .string(sent.id))
        XCTAssertNil(sent.params["phone_mode"], "only the pause flags")
    }

    func testCategoryCount() {
        let rows = Phone().model.categoryRows
        XCTAssertEqual(rows.map(\.id), ["agents", "meetings", "briefing", "automations", "targets", "account"])
        XCTAssertEqual(rows.first?.title, "Agents & Workbench")
        XCTAssertEqual(rows.first { $0.id == "agents" }?.value, "5 of 7")
        XCTAssertEqual(rows.first { $0.id == "targets" }?.value, "Off")
        XCTAssertEqual(rows.first { $0.id == "meetings" }?.value, "Off")
    }

    func testCategoryCountFollowsAWrite() async {
        let phone = Phone()
        phone.model.setCategory("meetings", on: true)
        XCTAssertEqual(phone.model.categoryRows.first { $0.id == "meetings" }?.value, "4 of 4")
        await phone.model.sending?.value
        XCTAssertEqual(phone.sent.first?.command, .notificationsSetCategory)
        XCTAssertEqual(phone.sent.first?.params["category"], .string("meetings"))
        XCTAssertEqual(phone.sent.first?.params["device"], .string("phone"))
        XCTAssertEqual(phone.sent.first?.params["on"], .bool(true))
    }

    func testSetPhoneSendsSetRoute() async {
        let phone = Phone()
        phone.model.setPhone(kindID: "agent.target_done", on: true)
        XCTAssertEqual(phone.model.kinds(in: "agents").first { $0.id == "agent.target_done" }?.on, true)
        await phone.model.sending?.value
        XCTAssertEqual(phone.sent.first?.command, .notificationsSetRoute)
        XCTAssertEqual(phone.sent.first?.params["kind_id"], .string("agent.target_done"))
        XCTAssertEqual(phone.sent.first?.params["device"], .string("phone"))
        XCTAssertEqual(phone.sent.first?.params["on"], .bool(true))
        // A kind the phone cannot get is disabled and sends nothing.
        XCTAssertEqual(phone.model.kinds(in: "meetings").first { $0.id == "meeting.call_audio_silent" }?.enabled, false)
        phone.model.setPhone(kindID: "meeting.call_audio_silent", on: true)
        XCTAssertEqual(phone.sent.count, 1)
    }

    func testLimitedToAgentsDisablesNonAgentKinds() async {
        let phone = Phone(state: Self.defaults(limited: true))
        XCTAssertTrue(phone.model.phoneLimitedToAgents)
        XCTAssertTrue(phone.model.kinds(in: "meetings").allSatisfy { !$0.enabled })
        XCTAssertEqual(
            phone.model.limitedFooter(in: "meetings"), "Your organization limits iPhone notifications to agent alerts.")
        XCTAssertTrue(phone.model.kinds(in: "agents").allSatisfy(\.enabled))
        XCTAssertNil(phone.model.limitedFooter(in: "agents"))
        phone.model.setPhone(kindID: "meeting.reminder", on: true)
        phone.model.setCategory("briefing", on: true)
        XCTAssertNil(phone.model.sending, "nothing is sent for a limited category")
        XCTAssertNil(Phone().model.limitedFooter(in: "meetings"))
    }

    func testLimitedDefaultsToFalseWhenTheRecordLacksIt() throws {
        let json = """
            {"categories":[{"id":"agents","title":"Agents & Workbench"}],"kinds":[],"settings":{"paused_mac":false,\
            "paused_phone":false,"quiet_enabled":false,"quiet_start_min":1320,"quiet_end_min":480,"phone_mode":"away",\
            "reminder_minutes":5}}
            """
        let state = try NotificationSettingsReader.decode(Data(json.utf8))
        XCTAssertFalse(state.phoneLimitedToAgents)
        XCTAssertEqual(state.linkedPhones, 0)
        XCTAssertEqual(state.categories.map(\.id), ["agents"])
    }

    func testQuietAndPhoneModeReadOuts() async {
        let phone = Phone()
        XCTAssertEqual(phone.model.quietCaption, "In this Mac's time.")
        XCTAssertEqual(phone.model.quietStartMin, 1320)
        XCTAssertEqual(phone.model.quietEndMin, 480)
        XCTAssertEqual(phone.model.phoneModeTitle, "When away from Mac")
        phone.model.setPhoneMode(.always)
        XCTAssertEqual(phone.model.phoneModeTitle, "Always")
        await phone.model.sending?.value
        XCTAssertEqual(phone.sent.first?.params["phone_mode"], .string("always"))
    }

    // MARK: Failures

    func testFailedSendRevertsWithInlineError() async {
        let phone = Phone()
        phone.failing = true
        phone.model.setPhone(kindID: "agent.target_done", on: true)
        XCTAssertEqual(phone.model.kinds(in: "agents").first { $0.id == "agent.target_done" }?.on, true)
        await phone.model.sending?.value
        XCTAssertEqual(phone.model.kinds(in: "agents").first { $0.id == "agent.target_done" }?.on, false)
        XCTAssertEqual(phone.model.lastError, "Couldn't reach your tower.")
        phone.failing = false
        phone.model.setPauseAll(true)
        XCTAssertNil(phone.model.lastError, "a new write clears it")
        await phone.model.sending?.value
    }

    func testRefusedOutcomeRevertsWithTheHubsSentence() async throws {
        let phone = Phone()
        phone.model.setPhoneMode(.always)
        await phone.model.sending?.value
        let id = try XCTUnwrap(phone.sent.first?.id)
        phone.model.receive(rows: [row(id, state: .pending)])
        XCTAssertEqual(phone.model.phoneModeTitle, "Always")
        phone.model.receive(rows: [row(id, state: .failed, message: "This iPhone is not allowed to change notification settings")])
        XCTAssertEqual(phone.model.phoneModeTitle, "When away from Mac")
        XCTAssertEqual(phone.model.lastError, "This iPhone is not allowed to change notification settings")
        XCTAssertEqual(phone.dismissed, [id])
    }

    func testUnansweredWriteRevertsAfterTheWindow() async {
        let phone = Phone()
        phone.model.setPauseAll(true)
        await phone.model.sending?.value
        phone.clock.addTimeInterval(599)
        phone.model.receive(rows: [])
        XCTAssertTrue(phone.model.pauseAllOn)
        phone.clock.addTimeInterval(1)
        phone.model.receive(rows: [])
        XCTAssertFalse(phone.model.pauseAllOn)
        XCTAssertEqual(phone.model.lastError, NotificationSettingsModel.noAnswer)
    }

    /// A write given up at the window is taken back from the outbox; a late refusal of one the tower already had is
    /// dismissed without being shown.
    func testGivenUpWriteIsWithdrawn() async throws {
        let phone = Phone()
        phone.model.setPhoneMode(.always)
        await phone.model.sending?.value
        let id = try XCTUnwrap(phone.sent.first?.id)
        phone.clock.addTimeInterval(600)
        phone.model.receive(rows: [row(id, state: .pending)])
        await phone.model.withdrawing?.value
        XCTAssertEqual(phone.withdrawn, [id])
        XCTAssertEqual(phone.model.phoneModeTitle, "When away from Mac")
        phone.model.receive(rows: [row(id, state: .failed, message: "Refused late")])
        XCTAssertEqual(phone.dismissed, [id])
        XCTAssertEqual(phone.model.lastError, NotificationSettingsModel.noAnswer, "the late refusal is not shown")
    }

    /// A refused write's row that the Not delivered list sends again and that then leaves the outbox is not counted
    /// as applied: the value stays reverted.
    func testReturnedRowLeavingIsNotApplied() async throws {
        let phone = Phone()
        phone.model.setPauseAll(true)
        await phone.model.sending?.value
        let id = try XCTUnwrap(phone.sent.first?.id)
        phone.model.receive(rows: [row(id, state: .pending)])
        phone.model.receive(rows: [row(id, state: .failed, message: "Refused")])
        XCTAssertFalse(phone.model.pauseAllOn)
        phone.model.receive(rows: [row(id, state: .pending)])
        phone.model.receive(rows: [])
        phone.model.receiveApplied(ActionRequestPayload(
            id: id, kind: .notificationsAct, entityID: nil, createdAt: Date(timeIntervalSince1970: 1_765_000_000)))
        XCTAssertFalse(phone.model.pauseAllOn, "the record decides, not the returned row")
        XCTAssertEqual(phone.model.lastError, "Refused")
    }

    func testAppliedWriteShowsUntilTheNextRecord() async throws {
        let phone = Phone()
        phone.model.setPauseAll(true)
        await phone.model.sending?.value
        let id = try XCTUnwrap(phone.sent.first?.id)
        phone.model.receive(rows: [row(id, state: .pending)])
        phone.model.receive(rows: [])
        phone.clock.addTimeInterval(3600)
        phone.model.receive(rows: [])
        XCTAssertTrue(phone.model.pauseAllOn, "applied: no window, shows until the record")
        XCTAssertNil(phone.model.lastError)
        phone.model.apply(record: Self.defaults(pausedMac: true, pausedPhone: true))
        XCTAssertTrue(phone.model.pauseAllOn)
        phone.model.apply(record: Self.defaults())
        XCTAssertFalse(phone.model.pauseAllOn, "the record holds after it")
    }

    func testQuietEqualRefusedLocally() {
        let phone = Phone()
        phone.model.setQuiet(enabled: true, start: 600, end: 600)
        XCTAssertNil(phone.model.sending)
        XCTAssertEqual(phone.model.lastError, "Pick different start and end times.")
        XCTAssertFalse(phone.model.quietEnabled)
    }

    private func row(_ id: String, state: PendingAction.State, message: String? = nil) -> PendingAction {
        let action = ActionRequestPayload(
            id: id, kind: .notificationsAct, entityID: nil, createdAt: Date(timeIntervalSince1970: 1_765_000_000))
        return PendingAction(
            id: id, action: action, entityRecordName: nil, createdAt: action.createdAt, state: state, errorMessage: message,
            reason: nil, result: nil, echoStatus: nil, actionSeq: nil, epoch: nil, delivery: nil, undeliveredReason: nil)
    }
}

/// `NotificationSettingsReader` reads `notification_settings-tower` from the replica: the current record at once, no
/// record as nil.
@MainActor
final class NotificationSettingsReaderTests: XCTestCase {
    func testReadsTheTowerRecordAndNilWithoutOne() throws {
        let empty = try ReplicaStore.inMemory(opener: TestE2E.opener())
        var seen: [NotificationsState?] = []
        let none = NotificationSettingsReader(store: empty).observe { seen.append($0) }
        XCTAssertEqual(seen, [nil])
        withExtendedLifetime(none) {}

        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let kind = SliceKind.notificationSettings
        let state = NotificationSettingsModelTests.defaults(limited: true)
        let record = try TestE2E.sealedDataRecord(
            CloudRecord(
                recordName: kind.recordName(id: "tower"), zone: .data, kind: kind.rawValue,
                modifiedAt: Date(timeIntervalSince1970: 1_765_000_000), payload: JSONEncoder().encode(state)),
            seq: 1)
        try store.apply(CloudChangeBatch(changed: [record], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        _ = try store.indexPending()
        seen = []
        let held = NotificationSettingsReader(store: store).observe { seen.append($0) }
        XCTAssertEqual(seen, [state])
        withExtendedLifetime(held) {}
    }

    /// A record that opens but does not decode delivers nothing and is reported once, without its content.
    func testUndecodableRecordIsReportedNotDelivered() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let kind = SliceKind.notificationSettings
        let record = try TestE2E.sealedDataRecord(
            CloudRecord(
                recordName: kind.recordName(id: "tower"), zone: .data, kind: kind.rawValue,
                modifiedAt: Date(timeIntervalSince1970: 1_765_000_000), payload: Data(#"{"settings":"acme-secret"}"#.utf8)),
            seq: 1)
        try store.apply(CloudChangeBatch(changed: [record], deletedRecordNames: [], newToken: CloudChangeToken(value: 1)))
        _ = try store.indexPending()
        let lines = ReportedLines()
        var seen: [NotificationsState?] = []
        let held = NotificationSettingsReader(store: store) { lines.add($0) }.observe { seen.append($0) }
        XCTAssertEqual(seen, [], "nothing delivered")
        XCTAssertEqual(lines.all, ["notification_settings does not decode: bad value at settings"])
        withExtendedLifetime(held) {}
    }

    /// A record that stays undecodable is reported once, not again at each later replica change; a good record in
    /// between makes the next failure report again.
    func testAPersistentFailureIsReportedOnlyWhenItChanges() throws {
        let store = try ReplicaStore.inMemory(opener: TestE2E.opener())
        let bad = Data(#"{"settings":"acme"}"#.utf8)
        try Self.seal(bad, seq: 1, into: store)
        let lines = ReportedLines()
        var seen: [NotificationsState?] = []
        let held = NotificationSettingsReader(store: store) { lines.add($0) }.observe { seen.append($0) }
        try Self.seal(Data(#"{"settings":"example"}"#.utf8), seq: 2, into: store)
        try Self.seal(Data(#"{"settings":"acme-again"}"#.utf8), seq: 3, into: store)
        XCTAssertEqual(lines.all, ["notification_settings does not decode: bad value at settings"], "one line, three reads")
        XCTAssertEqual(seen, [])

        let state = NotificationSettingsModelTests.defaults()
        try Self.seal(try JSONEncoder().encode(state), seq: 4, into: store)
        // A later value reaches `onChange` on the main queue's next turn.
        let deadline = Date().addingTimeInterval(5)
        while seen.isEmpty, Date() < deadline {
            RunLoop.main.run(until: Date().addingTimeInterval(0.01))
        }
        XCTAssertEqual(seen, [state])
        try Self.seal(bad, seq: 5, into: store)
        XCTAssertEqual(lines.all.count, 2, "a failure after a good record reports again")
        try Self.seal(Data(#"{}"#.utf8), seq: 6, into: store)
        XCTAssertEqual(lines.all.last, "notification_settings does not decode: key not found: settings", "a new code reports")
        XCTAssertEqual(lines.all.count, 3)
        withExtendedLifetime(held) {}
    }

    private static func seal(_ payload: Data, seq: UInt64, into store: ReplicaStore) throws {
        let kind = SliceKind.notificationSettings
        let record = try TestE2E.sealedDataRecord(
            CloudRecord(
                recordName: kind.recordName(id: "tower"), zone: .data, kind: kind.rawValue,
                modifiedAt: Date(timeIntervalSince1970: 1_765_000_000 + Double(seq)), payload: payload),
            seq: seq)
        try store.apply(CloudChangeBatch(changed: [record], deletedRecordNames: [], newToken: CloudChangeToken(value: Int(seq))))
        _ = try store.indexPending()
    }
}

/// Lines the reader reported, from any thread.
private final class ReportedLines: @unchecked Sendable {
    private let lock = NSLock()
    private var lines: [String] = []

    var all: [String] { lock.withLock { lines } }

    func add(_ line: String) { lock.withLock { lines.append(line) } }
}

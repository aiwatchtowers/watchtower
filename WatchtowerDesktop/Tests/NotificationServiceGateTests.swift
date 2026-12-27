import Foundation
import os
import UserNotifications
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// Records the Mac's posts instead of reaching `UNUserNotificationCenter`
/// (it needs an app bundle and crashes under `swift test`).
final class RecordingNotificationCenter: NotificationPosting, @unchecked Sendable {
    private let lock = NSLock()
    private var added: [UNNotificationRequest] = []
    var requests: [UNNotificationRequest] { lock.withLock { added } }
    var identifiers: [String] { requests.map(\.identifier) }

    func add(_ request: UNNotificationRequest) { lock.withLock { added.append(request) } }
    func addConfirmed(_ request: UNNotificationRequest) async throws { add(request) }
}

/// Records every emit; throws `failure` when set; waits for `open()` when
/// built `held`.
final class RecordingNoticeEmitter: NoticeEmitting, @unchecked Sendable {
    struct Emit: Equatable {
        let key: String
        let kind: NotificationKind
        let title: String
        let body: String
        let deeplink: String
    }

    private let lock = NSLock()
    private var recorded: [Emit] = []
    private let gate: AsyncStream<Void>?
    private let opener: AsyncStream<Void>.Continuation?
    var failure: Error?

    init(held: Bool = false) {
        if held {
            let (stream, continuation) = AsyncStream<Void>.makeStream()
            gate = stream
            opener = continuation
        } else {
            gate = nil
            opener = nil
        }
    }

    var emits: [Emit] { lock.withLock { recorded } }

    func open() { opener?.finish() }

    func emit(key: String, kind: NotificationKind, title: String, body: String, deeplink: String) async throws {
        if let gate { for await _ in gate {} }
        lock.withLock { recorded.append(Emit(key: key, kind: kind, title: title, body: body, deeplink: deeplink)) }
        if let failure { throw failure }
    }
}

final class NotificationServiceGateTests: XCTestCase {
    private var defaults: UserDefaults!
    private var suiteName = ""
    private var center: RecordingNotificationCenter!
    private let now = Date(timeIntervalSince1970: 1_790_000_000)

    override func setUpWithError() throws {
        suiteName = "NotificationServiceGateTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
        center = RecordingNotificationCenter()
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suiteName)
        super.tearDown()
    }

    private func service(_ routes: NotificationRouting, emitter: NoticeEmitting? = nil) -> NotificationService {
        let at = now
        return NotificationService(routes: routes, center: center, emitter: emitter, defaults: defaults) { at }
    }

    private static var paused: NotificationSettingsSnapshot {
        var settings = NotificationSettingsSnapshot.defaults
        settings.pausedMac = true
        return settings
    }

    // MARK: - Behaviour inventory (NOTIFY-01, NOTIFY-02)

    /// NOTIFY-01: a Mac pause silences every kind on the Mac; only the test
    /// notification passes.
    func testNotify01_TestNotificationIgnoresPause() {
        let store = NotificationRoutesStore(read: { (Self.paused, [:]) }, log: { _ in })
        store.refresh()
        let service = service(store)

        service.sendTestNotification()
        service.sendDecisionNotification(ideaID: 7, title: "Ship it")
        service.sendStopRecordingNotification(eventID: "evt", title: "Retro", dedupKey: "stop|evt|0")

        XCTAssertEqual(center.identifiers.count, 1, "only the test notification is added")
        XCTAssertTrue(center.identifiers.first?.hasPrefix("test-") ?? false)
    }

    /// NOTIFY-02: a locked kind posts on the Mac whatever its route or quiet
    /// hours say.
    func testNotify02_StillRecordingPostsWithRouteOffAndQuiet() {
        let quiet = TestNotificationRoutes.quiet(covering: now)
        let off = NotificationRoute(mac: false, phone: false)
        let routes = [NotificationKind.meetingStillRecording.rawValue: off,
                      NotificationKind.accountPurge.rawValue: off,
                      NotificationKind.meetingTranscript.rawValue: NotificationRoute(mac: true, phone: false)]
        let store = NotificationRoutesStore(read: { (quiet, routes) }, log: { _ in })
        store.refresh()
        let service = service(store)

        service.sendStopRecordingNotification(eventID: "evt", title: "Retro", dedupKey: "stop|evt|0")
        service.sendAccountPurgeNotice(AccountPurgeNotice(
            identifier: "accountPurge.1:scheduled", source: "google", title: "Data removal scheduled", body: "acme"))
        service.sendTranscriptReadyNotification(title: "Retro", transcriptID: 1)

        XCTAssertEqual(center.identifiers.count, 2, "both locked kinds post; the transcript keeps quiet hours")
        XCTAssertTrue(center.identifiers.contains("accountPurge.1:scheduled"))
        XCTAssertTrue(center.identifiers.contains { $0.hasPrefix("meeting-stop-") })
    }

    // MARK: - Emit

    func testEmitsWithZeroLinkedPhones() async {
        let routes = TestNotificationRoutes()
        XCTAssertNotEqual(routes.store.phoneCount, .known(1), "no phone counted")
        let emitter = RecordingNoticeEmitter()
        let service = service(routes.store, emitter: emitter)

        service.sendDecisionNotification(ideaID: 7, title: "Ship it")
        await service.emitsSettled()

        XCTAssertEqual(emitter.emits.map(\.key), ["decision-7"])
    }

    /// The hub alone decides for the phone (deviation 13): a phone route
    /// off, or a Mac route off, never stops the emit.
    func testEmitsEvenWhenPhoneRouteOff() async {
        let routes = TestNotificationRoutes(routes: [.briefingDecision: NotificationRoute(mac: false, phone: false)])
        let emitter = RecordingNoticeEmitter()
        let service = service(routes.store, emitter: emitter)

        service.sendDecisionNotification(ideaID: 7, title: "Ship it")
        await service.emitsSettled()

        XCTAssertEqual(center.identifiers, [], "the Mac route is off")
        XCTAssertEqual(emitter.emits, [RecordingNoticeEmitter.Emit(
            key: "decision-7", kind: .briefingDecision, title: "New decision", body: "Ship it", deeplink: "tab:inbox")])
    }

    func testEmitKeyIsRequestIdentifier() async {
        let emitter = RecordingNoticeEmitter()
        let service = service(TestNotificationRoutes().store, emitter: emitter)

        service.sendMeetingReminderNotification(
            eventID: "evt", title: "Standup", body: "Starts in 3 min", conferenceURL: "", dedupKey: "pre|evt|1")
        service.sendPlanUsageNotice(PlanUsageNotice(identifier: "planUsage.session.90", title: "Plan", body: "90%"))
        await service.emitsSettled()

        // Detached emits may finish in any order: compare the two keys as a set.
        XCTAssertEqual(Set(emitter.emits.map(\.key)), Set(center.identifiers))
        XCTAssertEqual(emitter.emits.count, 2)
        let deeplinks = Dictionary(emitter.emits.map { ($0.kind, $0.deeplink) }) { first, _ in first }
        XCTAssertEqual(deeplinks, [.meetingReminder: "tab:calendar", .accountPlanLimit: "tab:inbox"])
    }

    /// A recurring title (a daily standup) or a repeated failure reason is
    /// a new notice each time: distinct identifiers, so distinct emit keys.
    func testRepeatedTranscriptTitlesAndReasonsEmitDistinctKeys() async {
        let emitter = RecordingNoticeEmitter()
        let service = service(TestNotificationRoutes().store, emitter: emitter)

        service.sendTranscriptReadyNotification(title: "Daily standup", transcriptID: 41)
        service.sendTranscriptReadyNotification(title: "Daily standup", transcriptID: 42)
        service.sendTranscriptFailedNotification(reason: "No speech recognized")
        service.sendTranscriptFailedNotification(reason: "No speech recognized")
        await service.emitsSettled()

        let keys = emitter.emits.map(\.key)
        XCTAssertEqual(keys.count, 4, "every notice is emitted")
        XCTAssertEqual(Set(keys).count, 4, "no two share a key")
        // Detached emits may finish in any order: compare the two ready keys as a set.
        XCTAssertTrue(Set(keys).isSuperset(of: ["meeting-transcript-41", "meeting-transcript-42"]))
        XCTAssertEqual(Set(keys), Set(center.identifiers), "key = identifier")
    }

    func testHubNativeAndMacOnlyKindsNeverEmit() async {
        let emitter = RecordingNoticeEmitter()
        let service = service(TestNotificationRoutes().store, emitter: emitter)
        let notice = WorkbenchNotice(
            kind: .agentAsks, projectID: 1, title: "Agent asks", body: "acme",
            route: WorkbenchRoute(projectID: 1, pane: .board), identifier: "workbench-1-asks")

        service.sendWorkbenchNotice(notice)
        service.sendTargetExtractReadyNotification(count: 1)
        await service.emitsSettled()

        XCTAssertEqual(center.identifiers.count, 2, "both post on the Mac")
        XCTAssertEqual(emitter.emits, [], "the hub pushes agent asks itself; target extracts never reach the phone")
    }

    func testEmitOnlyDoesNotPostAndEmitsAKeyOnce() async {
        let emitter = RecordingNoticeEmitter()
        let service = service(TestNotificationRoutes().store, emitter: emitter)
        let request = NotificationService.decisionRequest(ideaID: 9, title: "Ship it")

        service.emitOnly(kind: .briefingDecision, request: request)
        service.emitOnly(kind: .briefingDecision, request: request)
        service.sendDecisionNotification(ideaID: 9, title: "Ship it")
        await service.emitsSettled()

        XCTAssertEqual(center.identifiers, ["decision-9"], "only the send posts")
        XCTAssertEqual(emitter.emits.map(\.key), ["decision-9"], "a key already emitted is not emitted again")
    }

    func testEmitFailureDoesNotBlockPostAndSetsFailureTime() async {
        let emitter = RecordingNoticeEmitter(held: true)
        emitter.failure = NoticeEmitError(code: "down")
        let service = service(TestNotificationRoutes().store, emitter: emitter)

        service.sendDecisionNotification(ideaID: 7, title: "Ship it")
        XCTAssertEqual(center.identifiers, ["decision-7"], "posted while the emit still waits")
        XCTAssertNil(NotificationService.lastEmitFailure(defaults))

        emitter.open()
        await service.emitsSettled()
        XCTAssertEqual(NotificationService.lastEmitFailure(defaults), now)
    }

    func testEmitSuccessClearsFailureTime() async {
        defaults.set(now.addingTimeInterval(-60), forKey: NotificationService.lastEmitFailureKey)
        let emitter = RecordingNoticeEmitter()
        let service = service(TestNotificationRoutes().store, emitter: emitter)

        service.sendDecisionNotification(ideaID: 7, title: "Ship it")
        await service.emitsSettled()

        XCTAssertNil(NotificationService.lastEmitFailure(defaults))
        XCTAssertEqual(NotificationService.lastEmitFailureKey, "notifications.lastEmitFailureAt")
    }

    func testNoEmitterNoEmitAndPostStillLands() async {
        let service = service(TestNotificationRoutes().store)
        service.sendDecisionNotification(ideaID: 7, title: "Ship it")
        await service.emitsSettled()
        XCTAssertEqual(center.identifiers, ["decision-7"])
        XCTAssertNil(NotificationService.lastEmitFailure(defaults))
    }

    /// Automations reuse Mac identifiers so a newer banner replaces an
    /// older one; every occurrence still gets its own emit key, so the
    /// phone's outbox (`INSERT OR IGNORE`) keeps each.
    @MainActor
    func testAutomationReplaceIdentifiersEmitDistinctKeys() async {
        let clock = NoticeTestClock(now)
        let emitter = RecordingNoticeEmitter()
        let service = NotificationService(
            routes: TestNotificationRoutes().store, center: center, emitter: emitter, defaults: defaults
        ) { clock.now }
        let notifier = AutomationRunNotifier(
            send: service.sendAutomationRunFinished, sendDisabled: service.sendAutomationDisabled,
            sendSummary: service.sendAutomationsSummary)

        // A run, then its automation disabled: one Mac identifier.
        notifier.runFinished(name: "Sweep", status: .failed, summary: "", error: "boom", automationID: 4, runID: 9)
        notifier.automationDisabled(name: "Sweep", reason: "Runaway", automationID: 4, runID: 9)
        // Two disables of one automation without a run.
        notifier.automationDisabled(name: "Digest", reason: "Runaway", automationID: 5, runID: nil)
        clock.advance(60)
        notifier.automationDisabled(name: "Digest", reason: "Runaway", automationID: 5, runID: nil)
        // A disable of the same automation after a later run.
        notifier.automationDisabled(name: "Sweep", reason: "Runaway", automationID: 4, runID: 10)
        // Two summaries of each kind, one poll apart.
        notifier.automationsFailed(count: 3)
        notifier.automationsDisabled(count: 3)
        clock.advance(60)
        notifier.automationsFailed(count: 4)
        notifier.automationsDisabled(count: 4)
        await service.emitsSettled()

        XCTAssertEqual(center.identifiers, [
            "automation-run-9", "automation-run-9", "automation-disabled-5", "automation-disabled-5",
            "automation-run-10", "automation-failures", "automation-disables", "automation-failures",
            "automation-disables"
        ], "Mac identifiers stay replace-style")
        let stamp = Int64(now.timeIntervalSince1970 * 1000)
        XCTAssertEqual(Set(emitter.emits.map(\.key)), [
            "automation.run:9", "automation.disabled:4:9", "automation.disabled:5:\(stamp)",
            "automation.disabled:5:\(stamp + 60000)", "automation.disabled:4:10",
            "automation.run:summary:\(stamp + 60000)", "automation.disabled:summary:\(stamp + 60000)",
            "automation.run:summary:\(stamp + 120_000)", "automation.disabled:summary:\(stamp + 120_000)"
        ])
        XCTAssertEqual(emitter.emits.count, 9, "every occurrence is emitted")
    }

    /// "N automations were disabled" is an `automation.disabled` notice, not
    /// a run's.
    @MainActor
    func testDisabledSummaryIsAnAutomationDisabledNotice() async {
        let emitter = RecordingNoticeEmitter()
        let service = service(TestNotificationRoutes().store, emitter: emitter)
        let notifier = AutomationRunNotifier(
            send: service.sendAutomationRunFinished, sendDisabled: service.sendAutomationDisabled,
            sendSummary: service.sendAutomationsSummary)

        notifier.automationsDisabled(count: 3)
        notifier.automationsFailed(count: 3)
        await service.emitsSettled()

        let kinds = Dictionary(emitter.emits.map { ($0.title, $0.kind) }) { first, _ in first }
        XCTAssertEqual(kinds, ["3 automations were disabled": .automationDisabled, "3 automations failed": .automationRun])
    }

    // MARK: - The gate

    /// Before the import (deviation 10) the store decides with the overlay
    /// the old keys imply; here built by hand: decisions off on the Mac.
    func testGateHonoursOldKeysBeforeImport() {
        let store = NotificationRoutesStore(read: { (.defaults, [:]) }, log: { _ in })
        store.refresh()
        XCTAssertNil(store.importedAt)
        store.setOverlay((.defaults, [NotificationKind.briefingDecision.rawValue: NotificationRoute(mac: false, phone: false)]))
        let service = service(store)

        service.sendDecisionNotification(ideaID: 7, title: "Ship it")
        XCTAssertEqual(center.identifiers, [], "the old notifyDecisions=false holds before the import")

        store.setOverlay(nil)
        service.sendDecisionNotification(ideaID: 8, title: "Ship it")
        XCTAssertEqual(center.identifiers, ["decision-8"])
    }

    func testUpdateIsHeldWhilePausedAndConsumedWhenOff() async {
        let routes = TestNotificationRoutes(settings: Self.paused)
        let service = service(routes.store)

        let pausedAnswer = await service.sendUpdateAvailableNotification(version: "1.2.3")
        XCTAssertFalse(pausedAnswer, "paused: the memo stays unwritten")

        routes.pauseMac(false)
        routes.route(.accountUpdate, mac: false, phone: false)
        let offAnswer = await service.sendUpdateAvailableNotification(version: "1.2.3")
        XCTAssertTrue(offAnswer, "off: consumed")
        XCTAssertEqual(center.identifiers, [])

        routes.route(.accountUpdate, mac: true, phone: false)
        let onAnswer = await service.sendUpdateAvailableNotification(version: "1.2.3")
        XCTAssertTrue(onAnswer)
        XCTAssertEqual(center.identifiers.count, 1)
    }

    /// The launch's update check can run before the store's first read: it
    /// waits for the rules, so a paused Mac is not announced to.
    func testUpdateWaitsForTheRulesFirstRead() async throws {
        let tables = OSAllocatedUnfairLock(initialState: NotificationSettingsSnapshot?.none)
        struct NotYet: Error {}
        let store = NotificationRoutesStore(read: {
            guard let settings = tables.withLock({ $0 }) else { throw NotYet() }
            return (settings, [:])
        }, log: { _ in })
        let at = now
        let service = NotificationService(routes: store, center: center, defaults: defaults,
                                          rulesWait: .seconds(30)) { at }

        let answer = Task { await service.sendUpdateAvailableNotification(version: "1.2.3") }
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertEqual(center.identifiers, [], "nothing is decided before the rules are read")

        tables.withLock { $0 = Self.paused }
        store.refresh()
        let held = await answer.value
        XCTAssertFalse(held, "decided with the paused rules: the memo stays unwritten")
        XCTAssertEqual(center.identifiers, [])
    }

    /// Rules that never load: the update check decides with the defaults
    /// after `rulesWait` (fail open).
    func testUpdateFailsOpenWhenTheRulesNeverLoad() async {
        struct Unreadable: Error {}
        let store = NotificationRoutesStore(read: { throw Unreadable() }, log: { _ in })
        let at = now
        let service = NotificationService(routes: store, center: center, defaults: defaults,
                                          rulesWait: .milliseconds(20)) { at }

        let answer = await service.sendUpdateAvailableNotification(version: "1.2.3")

        XCTAssertTrue(answer)
        XCTAssertEqual(center.identifiers.count, 1)
    }

    func testDeeplinkFollowsTheKind() {
        XCTAssertEqual(NotificationKind.meetingTranscript.deeplink, "tab:calendar")
        XCTAssertEqual(NotificationKind.automationDisabled.deeplink, "tab:automations")
        XCTAssertEqual(NotificationKind.automationNotPushed.deeplink, "tab:automations")
        XCTAssertEqual(NotificationKind.briefingReady.deeplink, "tab:inbox")
        XCTAssertEqual(NotificationKind.agentTargetDone.deeplink, "tab:inbox")
        XCTAssertEqual(NotificationKind.agentTaskNeedsYou.deeplink, "tab:inbox")
        XCTAssertEqual(NotificationKind.agentActionApproval.deeplink, "tab:inbox")
        XCTAssertEqual(NotificationKind.accountPlanLimit.deeplink, "tab:inbox")
        XCTAssertEqual(NotificationKind.accountPurge.deeplink, "tab:inbox")
        XCTAssertEqual(NotificationKind.accountUpdate.deeplink, "tab:home")
    }

    func testWorkbenchKindsMapToTheCatalog() {
        XCTAssertEqual(WorkbenchNoticeKind.agentAsks.notificationKind, .agentAsk)
        XCTAssertEqual(WorkbenchNoticeKind.askOpened.notificationKind, .agentAsk)
        XCTAssertEqual(WorkbenchNoticeKind.targetDone.notificationKind, .agentTargetDone)
        XCTAssertEqual(WorkbenchNoticeKind.taskNeedsYou.notificationKind, .agentTaskNeedsYou)
        XCTAssertEqual(WorkbenchNoticeKind.actionAwaitsApproval.notificationKind, .agentActionApproval)
    }

    // MARK: - The live emitter

    func testTowerEmitterSendsTheNoticeAndReportsARefusalAsItsCode() async throws {
        let tower = FakeScreenTower()
        let emitter = TowerNoticeEmitter(tower: tower)

        try await emitter.emit(key: "decision-7", kind: .briefingDecision, title: "New decision",
                               body: "Ship it", deeplink: "tab:inbox")
        let call = try XCTUnwrap(tower.calls(.notificationsEmit).first)
        XCTAssertEqual(call.params["key"] as? String, "decision-7")
        XCTAssertEqual(call.params["kind_id"] as? String, "briefing.decision")
        XCTAssertEqual(call.params["deeplink"] as? String, "tab:inbox")

        tower.next(.notificationsEmit, .refused("Couldn't send this notice.", code: .notPermitted))
        do {
            try await emitter.emit(key: "decision-8", kind: .briefingDecision, title: "t", body: "b", deeplink: "tab:inbox")
            XCTFail("a refusal throws")
        } catch let error as NoticeEmitError {
            XCTAssertEqual(error, NoticeEmitError(code: RefusalCode.notPermitted.rawValue))
        }
    }
}

/// A settable clock for a service's `now`.
private final class NoticeTestClock: @unchecked Sendable {
    private let lock = NSLock()
    private var current: Date

    init(_ start: Date) { current = start }

    var now: Date { lock.withLock { current } }

    func advance(_ seconds: TimeInterval) { lock.withLock { current = current.addingTimeInterval(seconds) } }
}

import Foundation
import WatchtowerInterface
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

final class LegacyNotificationImportTests: XCTestCase {
    private var suite = ""
    private var defaults: UserDefaults!

    override func setUpWithError() throws {
        suite = "LegacyNotificationImportTests.\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suite)
        defaults = nil
        super.tearDown()
    }

    // MARK: - NOTIFY-03

    /// The pre-module answer of every kind with no old switch off:
    /// (Mac reason, iPhone reason).
    private static let preModuleDefaults: [String: (mac: NotificationReason, phone: NotificationReason)] = [
        "agent.ask": (.ok, .ok),
        "agent.permission": (.ok, .ok),
        "agent.session_stopped": (.ok, .ok),
        "agent.session_failed": (.ok, .ok),
        "agent.target_done": (.ok, .routeOff),
        "agent.task_needs_you": (.ok, .routeOff),
        "agent.action_approval": (.ok, .routeOff),
        "agent.chat_answer": (.notCapable, .ok),
        "meeting.reminder": (.ok, .routeOff),
        "meeting.still_recording": (.ok, .routeOff),
        "meeting.call_audio_silent": (.ok, .notCapable),
        "meeting.transcript": (.ok, .routeOff),
        "meeting.voices_to_label": (.ok, .routeOff),
        "briefing.ready": (.ok, .routeOff),
        "briefing.decision": (.ok, .routeOff),
        "automation.run": (.ok, .routeOff),
        "automation.disabled": (.ok, .routeOff),
        "automation.not_pushed": (.ok, .routeOff),
        "targets.extract": (.ok, .notCapable),
        "account.plan_limit": (.ok, .routeOff),
        "account.purge": (.ok, .routeOff),
        "account.update": (.ok, .notCapable),
        "account.phone_typing": (.ok, .notCapable),
        "account.board_config": (.ok, .notCapable),
        "account.local_sent": (.ok, .notCapable)
    ]

    /// Each old switch and the kinds it silenced on the Mac.
    private static let oldSwitches: [(key: String, covered: Set<String>)] = [
        ("notifyDecisions", ["briefing.decision"]),
        ("notifyDailySummary", ["briefing.ready"]),
        ("projects.notifications", [
            "agent.ask", "agent.permission", "agent.session_stopped", "agent.session_failed",
            "agent.target_done", "agent.task_needs_you", "agent.action_approval"
        ]),
        ("planUsage.notifications", ["account.plan_limit"]),
        ("notifyMeetingReminders", ["meeting.reminder"]),
        ("transcription.voiceNotifications", ["meeting.voices_to_label"])
    ]

    func testNotify03_ImportOfEveryOldKeyKeepsPreModuleRoutes() throws {
        XCTAssertEqual(Set(Self.preModuleDefaults.keys), Set(NotificationKind.allCases.map(\.rawValue)),
                       "the table names every kind")

        assertAnswers(scenario: "no key set") { kind in try XCTUnwrap(Self.preModuleDefaults[kind]) }

        for (key, covered) in Self.oldSwitches {
            defaults.removePersistentDomain(forName: suite)
            defaults.set(false, forKey: key)
            assertAnswers(scenario: "\(key) off") { kind in
                let base = try XCTUnwrap(Self.preModuleDefaults[kind])
                return (covered.contains(kind) ? .routeOff : base.mac, base.phone)
            }
        }

        // The old Pause silenced the Mac only: every Mac answer is paused,
        // the phone's agent pushes go on (agent.ask phone ok).
        defaults.removePersistentDomain(forName: suite)
        defaults.set(true, forKey: "quietHoursEnabled")
        assertAnswers(scenario: "old Pause on") { kind in
            (.paused, try XCTUnwrap(Self.preModuleDefaults[kind]).phone)
        }
        let (settings, _) = LegacyNotificationImport.overlay(defaults)
        XCTAssertFalse(settings.pausedPhone, "the old Pause never pauses the phone")
    }

    private func assertAnswers(
        scenario: String,
        expected: (String) throws -> (mac: NotificationReason, phone: NotificationReason),
        file: StaticString = #filePath,
        line: UInt = #line
    ) {
        let (settings, routes) = LegacyNotificationImport.overlay(defaults)
        for kind in NotificationKind.allCases {
            guard let want = try? expected(kind.rawValue) else {
                XCTFail("\(scenario): no expected answer for \(kind.rawValue)", file: file, line: line)
                continue
            }
            for (device, reason) in [(NotificationDevice.mac, want.mac), (.phone, want.phone)] {
                let got = NotificationRule.resolve(
                    kindID: kind.rawValue, device: device, now: Date(), calendar: .current,
                    settings: settings, routes: routes)
                XCTAssertEqual(got.reason, reason, "\(scenario): \(kind.rawValue) on \(device.rawValue)",
                               file: file, line: line)
            }
        }
    }

    // MARK: - Plan

    func testPlanOfEveryKeyOff() {
        for key in Self.oldSwitches.map(\.key) { defaults.set(false, forKey: key) }
        defaults.set(true, forKey: "quietHoursEnabled")
        defaults.set(15, forKey: "calendar.reminderMinutes")
        XCTAssertEqual(LegacyNotificationImport.plan(defaults), LegacyNotificationImport.Plan(
            pausedMac: true, reminderMinutes: 15,
            macOff: [.agentAsk, .agentPermission, .agentSessionStopped, .agentSessionFailed,
                     .agentTargetDone, .agentTaskNeedsYou, .agentActionApproval, .meetingReminder, .meetingVoicesToLabel,
                     .briefingReady, .briefingDecision, .accountPlanLimit]
        ))
    }

    /// An always-on kind is never planned off, so the import can never be
    /// refused for it and repeat forever.
    func testPlanNeverTurnsOffALockedKind() {
        for key in Self.oldSwitches.map(\.key) { defaults.set(false, forKey: key) }
        let plan = LegacyNotificationImport.plan(defaults)
        XCTAssertFalse(plan.macOff.isEmpty)
        XCTAssertEqual(plan.macOff.filter(\.info.lockedMac), [])
    }

    func testReminderMinutesClamped() {
        defaults.set(99, forKey: "calendar.reminderMinutes")
        XCTAssertEqual(LegacyNotificationImport.plan(defaults).reminderMinutes, 60)
        defaults.set(-3, forKey: "calendar.reminderMinutes")
        XCTAssertEqual(LegacyNotificationImport.plan(defaults).reminderMinutes, 0)
        XCTAssertEqual(LegacyNotificationImport.overlay(defaults).0.reminderMinutes, 0)
    }

    // MARK: - Run

    func testFreshInstallPlansNothingButMarksImported() async {
        let tower = FakeScreenTower()
        let ok = await LegacyNotificationImport.run(tower: tower, defaults: defaults, importedAt: nil)
        XCTAssertTrue(ok)
        XCTAssertEqual(describe(tower.calls), [
            "notifications.set_settings paused_mac=false reminder_minutes=5",
            "notifications.set_settings mark_imported=true"
        ])
    }

    func testFailureOnSecondCallStopsAndRetriesNextLaunch() async {
        defaults.set(false, forKey: "notifyDecisions")
        let tower = FakeScreenTower()
        tower.next(.notificationsSetRoute, .failed("Watchtower isn't running."))

        let first = await LegacyNotificationImport.run(tower: tower, defaults: defaults, importedAt: nil)
        XCTAssertFalse(first)
        XCTAssertEqual(describe(tower.calls), [
            "notifications.set_settings paused_mac=false reminder_minutes=5",
            "notifications.set_route device=mac kind_id=briefing.decision on=false"
        ], "no mark_imported after a failure")

        let second = await LegacyNotificationImport.run(tower: tower, defaults: defaults, importedAt: nil)
        XCTAssertTrue(second)
        XCTAssertEqual(describe(Array(tower.calls.dropFirst(2))), [
            "notifications.set_settings paused_mac=false reminder_minutes=5",
            "notifications.set_route device=mac kind_id=briefing.decision on=false",
            "notifications.set_settings mark_imported=true"
        ], "the next attempt sends everything again")
    }

    func testOldPauseImportsAsMacOnly() async {
        defaults.set(true, forKey: "quietHoursEnabled")
        let tower = FakeScreenTower()
        let ok = await LegacyNotificationImport.run(tower: tower, defaults: defaults, importedAt: nil)
        XCTAssertTrue(ok)
        XCTAssertEqual(describe(tower.calls), [
            "notifications.set_settings paused_mac=true reminder_minutes=5",
            "notifications.set_settings mark_imported=true"
        ])
        XCTAssertTrue(tower.calls.allSatisfy { $0.params["paused_phone"] == nil }, "paused_phone is never sent")
    }

    func testAlreadyImportedSendsNothing() async {
        defaults.set(false, forKey: "notifyDecisions")
        let tower = FakeScreenTower()
        let ok = await LegacyNotificationImport.run(tower: tower, defaults: defaults, importedAt: Date())
        XCTAssertTrue(ok)
        XCTAssertTrue(tower.calls.isEmpty)
    }

    /// Each call as "command key=value…", sorted keys, request_id left out.
    private func describe(_ calls: [FakeScreenTower.Call]) -> [String] {
        calls.map { call in
            let fields = call.params.filter { $0.key != "request_id" }
                .map { "\($0.key)=\(Self.render($0.value))" }
                .sorted()
            return ([call.command.rawValue] + fields).joined(separator: " ")
        }
    }

    private static func render(_ value: Any) -> String {
        if let number = value as? NSNumber, CFGetTypeID(number) == CFBooleanGetTypeID() {
            return number.boolValue ? "true" : "false"
        }
        return "\(value)"
    }
}

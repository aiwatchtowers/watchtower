import os
import SwiftUI
import ViewInspector
import XCTest
import DesignKit
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerInterface
import WatchtowerTestSupport

/// The Notifications screen's model (plan Task 11): it reads and writes the
/// shared rules through the tower, reverts a write the tower refused and
/// says why, and words the general card's captions.
@MainActor
final class NotificationsViewModelTests: XCTestCase {
    private var defaults: UserDefaults!
    private let suite = "NotificationsViewModelTests"

    override func setUp() {
        super.setUp()
        UserDefaults().removePersistentDomain(forName: suite)
        defaults = UserDefaults(suiteName: suite)
    }

    override func tearDown() {
        UserDefaults().removePersistentDomain(forName: suite)
        defaults = nil
        super.tearDown()
    }

    private func model(
        _ state: NotificationsState = NotificationsShotFixtures.state(),
        now: Date = Date()
    ) async -> (NotificationsViewModel, FakeScreenTower) {
        let tower = NotificationsShotFixtures.tower(state)
        let vm = NotificationsViewModel(tower: tower, defaults: defaults) { now }
        await vm.load()
        return (vm, tower)
    }

    private func kind(_ vm: NotificationsViewModel, _ id: NotificationKind) throws -> NotificationKindState {
        try XCTUnwrap(vm.state?.kinds.first { $0.id == id.rawValue })
    }

    func testLoadShowsSixCategories() async throws {
        let (vm, tower) = await model()
        XCTAssertEqual(vm.state?.categories.map(\.title), [
            "Agents & Workbench", "Meetings", "Briefing & Decisions", "Automations", "Targets", "Account & System"
        ])
        XCTAssertEqual(vm.kinds(in: "agents").count, 7)
        XCTAssertEqual(tower.calls(.notificationsGet).count, 1)
        XCTAssertNil(vm.writeError)
    }

    func testFailedSetRevertsAndShowsBanner() async throws {
        let (vm, tower) = await model()
        let refusal = "Couldn't change this notification: the daemon said no."
        tower.next(.notificationsSetRoute, .refused(refusal))
        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingReady), .mac), .on)

        await vm.setRoute(NotificationKind.briefingReady.rawValue, .mac, false)

        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingReady), .mac), .on, "the chip is back")
        XCTAssertEqual(vm.writeError, refusal)
        let call = try XCTUnwrap(tower.calls(.notificationsSetRoute).first)
        XCTAssertEqual(call.params["kind_id"] as? String, "briefing.ready")
        XCTAssertEqual(call.params["device"] as? String, "mac")
        XCTAssertEqual(call.params["on"] as? Bool, false)
        XCTAssertEqual(tower.calls(.notificationsGet).count, 2, "the state is read again")
    }

    /// A failed re-read keeps the screen and says it may be stale; the next
    /// good read clears the line (rule §9: no swallowed read).
    func testFailedRefreshKeepsTheStateAndShowsALine() async throws {
        let (vm, tower) = await model()
        tower.next(.notificationsGet, .failed("Watchtower isn't running."))

        await vm.load()

        XCTAssertNotNil(vm.state, "the last answer stays on screen")
        XCTAssertNil(vm.loadError)
        XCTAssertEqual(vm.refreshError, "Couldn't refresh notification settings.")

        await vm.load()
        XCTAssertNil(vm.refreshError, "a good read clears the line")
    }

    func testFailedFirstReadSetsLoadErrorNotRefreshError() async throws {
        let tower = FakeScreenTower()
        tower.always(.notificationsGet, .failed("Watchtower isn't running."))
        let vm = NotificationsViewModel(tower: tower, defaults: defaults)

        await vm.load()

        XCTAssertNil(vm.state)
        XCTAssertNotNil(vm.loadError)
        XCTAssertNil(vm.refreshError)
    }

    func testSuccessfulSetTakesTheAnswer() async throws {
        let (vm, tower) = await model()
        var answer = NotificationsShotFixtures.state()
        let index = try XCTUnwrap(answer.kinds.firstIndex { $0.id == "briefing.ready" })
        answer.kinds[index].phone = true
        tower.next(.notificationsSetRoute, .ok(NotificationsShotFixtures.writeJSON(answer)))

        await vm.setRoute("briefing.ready", .phone, true)

        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingReady), .phone), .on)
        XCTAssertNil(vm.writeError)
    }

    private func state(_ macOff: NotificationKind...) throws -> NotificationsState {
        var state = NotificationsShotFixtures.state()
        for kind in macOff {
            let index = try XCTUnwrap(state.kinds.firstIndex { $0.id == kind.rawValue })
            state.kinds[index].mac = false
        }
        return state
    }

    /// Runs `first`, then `second` once the first command went out, with the
    /// first answer held until the second edit ended (it arrives last).
    private func editTwiceFirstAnswerLast(
        _ fake: FakeScreenTower,
        first: @escaping @MainActor (NotificationsViewModel) async -> Void,
        second: @MainActor (NotificationsViewModel) async -> Void
    ) async -> NotificationsViewModel {
        let tower = HoldFirstAnswerTower(fake, command: .notificationsSetRoute)
        let vm = NotificationsViewModel(tower: tower, defaults: defaults)
        await vm.load()
        let older = Task { await first(vm) }
        let sent = await settles { fake.calls(.notificationsSetRoute).count == 1 }
        XCTAssertTrue(sent, "the first edit never went out")
        await second(vm)
        tower.open()
        await older.value
        return vm
    }

    /// Two quick edits of one switch whose first answer arrives last: the
    /// newer value stays.
    func testOlderAnswerNeverOverwritesANewerEdit() async throws {
        let fake = NotificationsShotFixtures.tower(try state())
        fake.next(.notificationsSetRoute, .ok(NotificationsShotFixtures.writeJSON(try state(.briefingReady))))
        fake.next(.notificationsSetRoute, .ok(NotificationsShotFixtures.writeJSON(try state())))
        let id = NotificationKind.briefingReady.rawValue

        let vm = await editTwiceFirstAnswerLast(fake, first: { await $0.setRoute(id, .mac, false) },
                                                second: { await $0.setRoute(id, .mac, true) })

        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingReady), .mac), .on, "the newer edit stays")
        XCTAssertNil(vm.writeError)
    }

    /// The first edit is refused after the second landed: its rollback does
    /// not undo the newer edit (even when the re-read fails), and its
    /// sentence still shows.
    func testOlderRollbackNeverOverwritesANewerEdit() async throws {
        let refusal = "Couldn't change this notification."
        let fake = NotificationsShotFixtures.tower(try state())
        fake.next(.notificationsSetRoute, .refused(refusal))
        fake.next(.notificationsSetRoute, .ok(NotificationsShotFixtures.writeJSON(try state(.briefingDecision))))

        let vm = await editTwiceFirstAnswerLast(fake, first: { vm in
            await vm.setRoute(NotificationKind.briefingReady.rawValue, .mac, false)
        }, second: { vm in
            // The re-read after the refusal fails: what shows is the edits' own.
            fake.always(.notificationsGet, .failed("Watchtower isn't running."))
            await vm.setRoute(NotificationKind.briefingDecision.rawValue, .mac, false)
        })

        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingDecision), .mac), .off, "the newer edit stays")
        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingReady), .mac), .on, "the refused edit is gone")
        XCTAssertEqual(vm.writeError, refusal)
    }

    /// A watch read that lands while a write is in flight is dropped, and
    /// the state is read again once the write lands: a phone's edit that
    /// read carried shows, not the write's older answer.
    func testWatchReadDroppedDuringAWriteIsRedone() async throws {
        let fake = NotificationsShotFixtures.tower(try state())
        // The write's answer predates the phone's edit of briefing.decision.
        fake.next(.notificationsSetRoute, .ok(NotificationsShotFixtures.writeJSON(try state(.briefingReady))))
        let tower = HoldFirstAnswerTower(fake, command: .notificationsSetRoute)
        let vm = NotificationsViewModel(tower: tower, defaults: defaults)
        await vm.load()

        let write = Task { await vm.setRoute(NotificationKind.briefingReady.rawValue, .mac, false) }
        let sent = await settles { fake.calls(.notificationsSetRoute).count == 1 }
        XCTAssertTrue(sent, "the edit never went out")
        // The phone edits briefing.decision; its watch event reads it now.
        fake.always(.notificationsGet, .ok(NotificationsShotFixtures.json(try state(.briefingReady, .briefingDecision))))
        await vm.load()
        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingDecision), .mac), .on, "the read was not dropped mid-write")

        tower.open()
        await write.value

        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingDecision), .mac), .off, "the dropped read was not redone")
        XCTAssertEqual(vm.kindChip(try kind(vm, .briefingReady), .mac), .off)
        XCTAssertEqual(fake.calls(.notificationsGet).count, 3)
        XCTAssertNil(vm.writeError)
    }

    func testPauseAllSetsBoth() async throws {
        let (vm, tower) = await model()
        var answer = NotificationsShotFixtures.state()
        answer.settings.pausedMac = true
        answer.settings.pausedPhone = true
        tower.next(.notificationsSetSettings, .ok(NotificationsShotFixtures.writeJSON(answer)))

        await vm.setPauseAll(true)

        let call = try XCTUnwrap(tower.calls(.notificationsSetSettings).first)
        XCTAssertEqual(call.params["paused_mac"] as? Bool, true)
        XCTAssertEqual(call.params["paused_phone"] as? Bool, true)
        XCTAssertNil(call.params["quiet_enabled"], "only the pause is sent")
        XCTAssertTrue(vm.pauseAll)
        XCTAssertNil(vm.pauseCaption)
    }

    func testMacOnlyPauseCaption() async throws {
        var state = NotificationsShotFixtures.state()
        state.settings.pausedMac = true
        let (vm, _) = await model(state)
        XCTAssertTrue(vm.pauseAll, "either device paused reads on")
        XCTAssertEqual(vm.pauseCaption, "Paused on this Mac only. Turn off, then on, to pause everywhere.")

        state.settings.pausedMac = false
        state.settings.pausedPhone = true
        let (phoneOnly, _) = await model(state)
        XCTAssertEqual(phoneOnly.pauseCaption, "Paused on iPhones only.")

        let (none, _) = await model()
        XCTAssertFalse(none.pauseAll)
        XCTAssertNil(none.pauseCaption)
    }

    func testPhonesCaption() async throws {
        let (none, _) = await model(NotificationsShotFixtures.state(linkedPhones: 0))
        XCTAssertEqual(none.phonesCaption, "No iPhone linked")
        let (one, _) = await model(NotificationsShotFixtures.state(linkedPhones: 1))
        XCTAssertEqual(one.phonesCaption, "1 iPhone linked")
        let (two, _) = await model(NotificationsShotFixtures.state(linkedPhones: 2))
        XCTAssertEqual(two.phonesCaption, "2 iPhones linked")
        // The hub could not count them: neither "none" nor a number.
        let (unknown, _) = await model(NotificationsShotFixtures.state(linkedPhones: nil))
        XCTAssertNil(unknown.linkedPhones)
        XCTAssertNil(unknown.phonesCaption)
    }

    /// The routes store's count wins over the answer's (fresher while the
    /// screen stays open); an unknown count hides the linked caption but
    /// keeps the emit-failure warning.
    func testPhoneCountFromTheStore() async throws {
        let store = NotificationRoutesStore(read: { (.defaults, [:]) }, log: { _ in })
        store.setPhoneCount(.known(3))
        defaults.set(Date(), forKey: NotificationService.lastEmitFailureKey)
        let vm = NotificationsViewModel(
            tower: NotificationsShotFixtures.tower(NotificationsShotFixtures.state(linkedPhones: 0)),
            defaults: defaults, phones: store)

        await vm.load()
        XCTAssertEqual(vm.phonesCaption, "3 iPhones linked")
        XCTAssertNotNil(vm.emitFailureCaption)

        store.setPhoneCount(.unknown)
        await vm.load()
        XCTAssertNil(vm.phonesCaption, "a failed count is not \"No iPhone linked\"")
        XCTAssertNotNil(vm.emitFailureCaption, "the warning stays while the count is unknown")

        store.setPhoneCount(.unread)
        await vm.load()
        XCTAssertEqual(vm.phonesCaption, "No iPhone linked", "not counted yet: the answer's count")
        XCTAssertNil(vm.emitFailureCaption)
    }

    /// A fixed local noon, so "today" never crosses midnight mid-test.
    private static func noon() throws -> Date {
        try XCTUnwrap(Calendar.current.date(from: DateComponents(year: 2026, month: 12, day: 20, hour: 12)))
    }

    private func captionModel(now: Date, locale: Locale) async -> NotificationsViewModel {
        let vm = NotificationsViewModel(
            tower: NotificationsShotFixtures.tower(NotificationsShotFixtures.state()), defaults: defaults, locale: locale
        ) { now }
        await vm.load()
        return vm
    }

    func testEmitFailureCaptionFromDefaults() async throws {
        let now = try Self.noon()
        defaults.set(now.addingTimeInterval(-60), forKey: NotificationService.lastEmitFailureKey)
        let vm = await captionModel(now: now, locale: Locale(identifier: "en_GB"))
        XCTAssertEqual(vm.emitFailureCaption, "Some notices could not be sent to iPhone · 11:59")
    }

    /// The caption follows the user's time format.
    func testEmitFailureCaptionUsesTheLocaleTimeFormat() async throws {
        let now = try Self.noon()
        defaults.set(now.addingTimeInterval(-60), forKey: NotificationService.lastEmitFailureKey)
        let vm = await captionModel(now: now, locale: Locale(identifier: "en_US"))
        let caption = try XCTUnwrap(vm.emitFailureCaption)
        XCTAssertTrue(caption.hasPrefix("Some notices could not be sent to iPhone · 11:59"), caption)
        XCTAssertTrue(caption.hasSuffix("AM"), caption)
    }

    /// An earlier day's failure carries its date.
    func testEmitFailureCaptionOnAnotherDayCarriesTheDate() async throws {
        let now = try Self.noon()
        defaults.set(now.addingTimeInterval(-2 * 24 * 60 * 60 - 60), forKey: NotificationService.lastEmitFailureKey)
        let vm = await captionModel(now: now, locale: Locale(identifier: "en_GB"))
        let caption = try XCTUnwrap(vm.emitFailureCaption)
        XCTAssertTrue(caption.hasPrefix("Some notices could not be sent to iPhone · 18 Dec"), caption)
        XCTAssertTrue(caption.hasSuffix("11:59"), caption)
    }

    func testQuietClockUsesTheLocaleTimeFormat() {
        XCTAssertEqual(NotificationsViewModel.clock(1320, locale: Locale(identifier: "en_GB")), "22:00")
        XCTAssertTrue(NotificationsViewModel.clock(480, locale: Locale(identifier: "en_GB")).hasSuffix("8:00"))
        XCTAssertTrue(NotificationsViewModel.clock(1320, locale: Locale(identifier: "en_US")).hasSuffix("PM"))
    }

    func testNoEmitFailureCaptionWithoutLinkedPhones() async throws {
        defaults.set(Date(), forKey: NotificationService.lastEmitFailureKey)
        let (vm, _) = await model(NotificationsShotFixtures.state(linkedPhones: 0))
        XCTAssertNil(vm.emitFailureCaption)
    }

    func testNoCaptionAfterSuccess() async throws {
        defaults.set(Date(), forKey: NotificationService.lastEmitFailureKey)
        let (vm, _) = await model()
        XCTAssertNotNil(vm.emitFailureCaption)
        // A later emit went through: the service removes the key.
        defaults.removeObject(forKey: NotificationService.lastEmitFailureKey)
        XCTAssertNil(vm.emitFailureCaption)
    }

    func testCategoryChipMixed() async throws {
        let (vm, _) = await model()
        // Agents: the hub kinds go to the phone, the others do not.
        XCTAssertEqual(vm.categoryChip("agents", .phone), .mixed)
        XCTAssertEqual(vm.categoryChip("agents", .mac), .on)
        XCTAssertEqual(vm.categoryChip("briefing", .phone), .off)
        // Targets: Mac only, so its iPhone chip does not exist.
        XCTAssertEqual(vm.categoryChip("targets", .phone), .disabled)
        // Meetings' Mac chip skips the always-on kind.
        XCTAssertEqual(vm.categoryChip("meetings", .mac), .on)
    }

    func testCategoryChipPressSetsTheCategory() async throws {
        let (vm, tower) = await model()
        tower.next(.notificationsSetCategory, .ok(NotificationsShotFixtures.writeJSON(NotificationsShotFixtures.state())))
        await vm.setCategory("agents", .phone, true)
        let call = try XCTUnwrap(tower.calls(.notificationsSetCategory).first)
        XCTAssertEqual(call.params["category"] as? String, "agents")
        XCTAssertEqual(call.params["device"] as? String, "phone")
        XCTAssertEqual(call.params["on"] as? Bool, true)
    }

    func testLockedRowHasNoMacChip() async throws {
        let (vm, _) = await model()
        XCTAssertNil(vm.kindChip(try kind(vm, .meetingStillRecording), .mac))
        XCTAssertNil(vm.kindChip(try kind(vm, .accountPurge), .mac))
        XCTAssertEqual(vm.kindChip(try kind(vm, .meetingStillRecording), .phone), .off)
        XCTAssertEqual(vm.kindChip(try kind(vm, .agentChatAnswer), .mac), .disabled, "no Mac delivery")
        XCTAssertEqual(vm.kindChip(try kind(vm, .targetsExtract), .phone), .disabled, "no iPhone delivery")

        let card = NotificationsKindCard(model: vm, categoryID: "meetings", title: "Meetings", idleCaption: nil)
        XCTAssertNoThrow(try card.inspect().find(text: NotificationsKindCard.lockedLabel))
        XCTAssertEqual(NotificationsKindCard.lockedLabel, "🔒 Always on · Mac")
    }

    func testQuietEqualRefused() async throws {
        let (vm, tower) = await model()
        XCTAssertEqual(NotificationsViewModel.quietRangeError(start: 600, end: 600), "Pick different start and end times.")
        XCTAssertNil(NotificationsViewModel.quietRangeError(start: 1320, end: 480))

        await vm.setQuiet(enabled: true, start: 600, end: 600)

        XCTAssertTrue(tower.calls(.notificationsSetSettings).isEmpty, "never sent")
        XCTAssertEqual(vm.state?.settings.quietStartMin, 1320)
    }

    /// Quiet hours carry this Mac's zone: a fresh install that sets them
    /// stamps `quiet_tz` at once.
    func testQuietSendsTheWindowAndTheZone() async throws {
        let tower = NotificationsShotFixtures.tower(NotificationsShotFixtures.state())
        let lisbon: @Sendable () -> String = { "Europe/Lisbon" }
        let vm = NotificationsViewModel(tower: tower, defaults: defaults, zone: lisbon)
        await vm.load()
        tower.next(.notificationsSetSettings, .ok(NotificationsShotFixtures.writeJSON(NotificationsShotFixtures.state())))
        await vm.setQuiet(enabled: true, start: 1380, end: 420)
        let call = try XCTUnwrap(tower.calls(.notificationsSetSettings).first)
        XCTAssertEqual(call.params["quiet_enabled"] as? Bool, true)
        XCTAssertEqual(call.params["quiet_start_min"] as? Int, 1380)
        XCTAssertEqual(call.params["quiet_end_min"] as? Int, 420)
        XCTAssertEqual(call.params["quiet_tz"] as? String, "Europe/Lisbon")
    }

    func testPhoneModeAndReminderMinutes() async throws {
        let (vm, tower) = await model()
        tower.always(.notificationsSetSettings, .ok(NotificationsShotFixtures.writeJSON(NotificationsShotFixtures.state())))
        await vm.setPhoneMode("always")
        await vm.setReminderMinutes(75)
        let calls = tower.calls(.notificationsSetSettings)
        XCTAssertEqual(calls.first?.params["phone_mode"] as? String, "always")
        XCTAssertEqual(calls.last?.params["reminder_minutes"] as? Int, 60, "clamped to 0…60")
        XCTAssertEqual(NotificationsViewModel.reminderLabel(0), "Off")
        XCTAssertEqual(NotificationsViewModel.reminderLabel(5), "5 min")
    }

    func testResetCallsReset() async throws {
        var changed = NotificationsShotFixtures.state()
        changed.kinds[0].mac = false
        let (vm, tower) = await model(changed)
        tower.next(.notificationsReset, .ok(NotificationsShotFixtures.writeJSON(NotificationsShotFixtures.state())))

        await vm.reset()

        XCTAssertEqual(tower.calls(.notificationsReset).count, 1)
        XCTAssertEqual(vm.state?.kinds[0].mac, true, "the answer's defaults show")
    }

    func testWorkbenchOnlyDisablesIPhoneChipOfNonAgentKindsWithCaption() async throws {
        let (vm, _) = await model(NotificationsShotFixtures.state(phoneLimitedToAgents: true))
        let sentence = "Your organization limits iPhone notifications to agent alerts."
        for kind in vm.state?.kinds ?? [] where kind.category != "agents" {
            XCTAssertEqual(vm.kindChip(kind, .phone), .disabled, kind.id)
        }
        for category in ["meetings", "briefing", "automations", "targets", "account"] {
            XCTAssertEqual(vm.categoryChip(category, .phone), .disabled, category)
            XCTAssertEqual(vm.categoryCaption(category), sentence, category)
        }
        XCTAssertEqual(vm.kindChip(try kind(vm, .agentAsk), .phone), .on)
        XCTAssertEqual(vm.kindChip(try kind(vm, .agentTargetDone), .phone), .off)
        XCTAssertEqual(vm.categoryChip("agents", .phone), .mixed)
        XCTAssertNil(vm.categoryCaption("agents"))
        // The Mac chips are untouched.
        XCTAssertEqual(vm.categoryChip("briefing", .mac), .on)

        let card = NotificationsKindCard(model: vm, categoryID: "briefing", title: "Briefing & Decisions", idleCaption: nil)
        XCTAssertNoThrow(try card.inspect().find(text: sentence))

        let (open, _) = await model()
        XCTAssertNil(open.categoryCaption("briefing"))
    }
}

/// Passes every call to `fake`, but holds the first answer of `command`
/// until `open()`.
private final class HoldFirstAnswerTower: TowerSending, @unchecked Sendable {
    private let fake: FakeScreenTower
    private let command: TowerCommand
    private let gate: AsyncStream<Void>
    private let opener: AsyncStream<Void>.Continuation
    private let seen = OSAllocatedUnfairLock(initialState: false)

    init(_ fake: FakeScreenTower, command: TowerCommand) {
        self.fake = fake
        self.command = command
        (gate, opener) = AsyncStream<Void>.makeStream()
    }

    func open() { opener.finish() }

    func act<Resp: Decodable & Sendable, Params: Encodable & Sendable>(
        _ command: TowerCommand,
        key: String,
        params: (String) -> Params
    ) async -> TowerActOutcome<Resp> {
        // Decided before the call goes out: a test that saw the first call may
        // send the second at once, and that one must not be the held one.
        let hold = command == self.command && seen.withLock { seen in
            defer { seen = true }
            return !seen
        }
        let outcome: TowerActOutcome<Resp> = await fake.act(command, key: key, params: params)
        if hold { for await _ in gate {} }
        return outcome
    }
}

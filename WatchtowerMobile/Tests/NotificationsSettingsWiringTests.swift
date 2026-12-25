import Foundation
import SwiftUI
import WatchtowerE2ETesting
import WatchtowerInterface
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Settings → Notifications wired to a session: the record from the demo replica, the inputs from the hub's heartbeat
/// and grant, the rows the screens draw, and a change going out as `notifications_act`.
@MainActor
final class NotificationsSettingsWiringTests: XCTestCase {
    // MARK: - The device switch

    func testDeviceSwitchEditableOffline() async throws {
        let env = try await demo()
        let center = env.notificationSettings
        center.apply(NotificationSettingsInputs(online: false, canEdit: true))
        var screen = self.screen(env)
        XCTAssertTrue(screen.device.enabled, "the device switch takes a change with the Mac away")
        XCTAssertEqual(screen.device.isOn, true)
        XCTAssertFalse(screen.pause.enabled)

        await env.setWorkAlerts(false)
        screen = self.screen(env)
        XCTAssertEqual(screen.device.isOn, false)
        XCTAssertTrue(screen.device.enabled)
        XCTAssertFalse(try env.store.pendingActions().contains { $0.action.kind == .notificationsAct },
                       "the device switch is this phone's own, not a shared write")
    }

    func testRelabelledSwitchCopy() {
        XCTAssertEqual(WorkAlertsCopy.title, "Notifications on this iPhone")
        XCTAssertEqual(WorkAlertsCopy.footer, "Off: this iPhone gets nothing. Other phones and your tower are not affected.")
        let model = NotificationSettingsModel(link: FakeLink().link)
        let screen = NotificationsSettingsScreen(model: model, workAlerts: true, anyShared: false, lastEdited: nil)
        XCTAssertEqual(screen.device.title, "Notifications on this iPhone")
        XCTAssertEqual(screen.deviceFooter, "Off: this iPhone gets nothing. Other phones and your tower are not affected.")
    }

    // MARK: - The shared rows

    func testSharedRowsDisabledOfflineWithFooter() async throws {
        let env = try await demo()
        let center = env.notificationSettings
        center.apply(NotificationSettingsInputs(online: false, canEdit: true))
        let screen = self.screen(env)
        XCTAssertEqual([screen.pause, screen.quiet, screen.sendTo].map(\.enabled), [false, false, false])
        XCTAssertEqual(screen.sharedFooter, "Connect to your Mac to change these.")
        XCTAssertEqual(screen.quiet.value, "Off")
        XCTAssertEqual(screen.quiet.caption, "In this Mac's time.")
        XCTAssertEqual(screen.sendTo.value, "When away from Mac")
        XCTAssertEqual(screen.categories.first?.value, "5 of 7", "the last known values still show")
        XCTAssertEqual(screen.categories.map(\.title), [
            "Agents & Workbench", "Meetings", "Briefing & Decisions", "Automations", "Account & System"
        ], "Targets has no kind the iPhone can get")
        XCTAssertEqual(screen.categories.last?.value, "Off", "counted over the iPhone kinds only")
        center.edit(NotificationsSettingsRowID.pause) { $0.setPauseAll(true) }
        XCTAssertFalse(center.model.pauseAllOn, "nothing changes offline")
        let meetings = NotificationsCategoryScreen(model: center.model, category: "meetings", lastEdited: nil)
        XCTAssertTrue(meetings.kinds.allSatisfy { !$0.enabled })
        XCTAssertEqual(meetings.footer, "Connect to your Mac to change these.")
    }

    /// The demo Mac is online and has not given this phone the `permissions` grant: read-only, with its footer.
    func testSharedRowsDisabledWithoutGrantWithFooter() async throws {
        let env = try await demo()
        let inputs = env.notificationSettingsInputs(now: Date())
        XCTAssertEqual(inputs, NotificationSettingsInputs(online: true, canEdit: false))
        env.notificationSettings.apply(inputs)
        let screen = self.screen(env)
        XCTAssertEqual([screen.pause, screen.quiet, screen.sendTo].map(\.enabled), [false, false, false])
        XCTAssertTrue(screen.device.enabled)
        XCTAssertEqual(screen.sharedFooter, "This iPhone can view these settings but not change them.")
        XCTAssertEqual(
            NotificationsCategoryScreen(model: env.notificationSettings.model, category: "agents", lastEdited: nil).footer,
            "This iPhone can view these settings but not change them.")

        env.notificationSettings.apply(NotificationSettingsInputs(online: true, canEdit: true))
        XCTAssertEqual(self.screen(env).sharedFooter, "These settings are shared with your Mac.")
        XCTAssertTrue(self.screen(env).pause.enabled)
    }

    func testPauseCaptionAndQuietValue() throws {
        let fake = FakeLink()
        let model = NotificationSettingsModel(link: fake.link)
        var state = DemoSeed.notificationSettings(pausedPhone: true)
        state.settings.quietEnabled = true
        model.apply(record: state)
        let screen = NotificationsSettingsScreen(
            model: model, workAlerts: true, anyShared: false, lastEdited: nil, locale: Locale(identifier: "en_GB"))
        XCTAssertEqual(screen.pause.isOn, true)
        XCTAssertEqual(screen.pause.caption, "Paused on iPhones only.")
        // The locale's own short time: en_GB may or may not pad the hour.
        let morning = NotificationsSettingsScreen.clock(480, locale: Locale(identifier: "en_GB"))
        XCTAssertTrue(morning.hasSuffix("8:00"), morning)
        XCTAssertEqual(screen.quiet.value, "22:00 – \(morning)")
        let twelveHour = NotificationsSettingsScreen(
            model: model, workAlerts: true, anyShared: false, lastEdited: nil, locale: Locale(identifier: "en_US"))
        let value = try XCTUnwrap(twelveHour.quiet.value)
        XCTAssertTrue(value.hasPrefix("10:00") && value.contains("PM") && value.hasSuffix("AM"), value)
        XCTAssertEqual(NotificationsQuietHoursView.minutes(NotificationsQuietHoursView.date(1320)), 1320)
        XCTAssertEqual(NotificationsQuietHoursView.minutes(NotificationsQuietHoursView.date(480)), 480)
    }

    /// A hub that predates the module publishes no record: the update line instead of a footer that promises
    /// sharing, and no empty "By kind" card.
    func testNoRecordShowsTheUpdateLineAndHidesByKind() {
        let model = NotificationSettingsModel(link: FakeLink().link)
        model.online = true
        model.canEdit = true
        let unread = NotificationsSettingsScreen(model: model, workAlerts: true, anyShared: false, lastEdited: nil)
        XCTAssertEqual(unread.sharedFooter, "These settings are shared with your Mac.", "nothing read yet")

        model.apply(record: nil)
        // An empty replica, nothing fetched from the hub yet: no record says nothing about its version.
        let empty = NotificationsSettingsScreen(model: model, workAlerts: true, anyShared: false, lastEdited: nil)
        XCTAssertEqual(empty.sharedFooter, "These settings are shared with your Mac.")
        XCTAssertFalse(empty.showsKinds)
        model.online = false
        let offline = NotificationsSettingsScreen(model: model, workAlerts: true, anyShared: false, lastEdited: nil)
        XCTAssertEqual(offline.sharedFooter, "Connect to your Mac to change these.")
        model.online = true

        let mac = NotificationsSettingsScreen(
            model: model, workAlerts: true, anyShared: false, lastEdited: nil, olderHub: true)
        XCTAssertEqual(mac.sharedFooter, "Update Watchtower on your Mac")
        XCTAssertFalse(mac.showsKinds)
        XCTAssertEqual([mac.pause, mac.quiet, mac.sendTo].map(\.enabled), [false, false, false])
        XCTAssertTrue(mac.device.enabled, "the device switch is this phone's own")
        let server = NotificationsSettingsScreen(
            model: model, workAlerts: true, anyShared: false, lastEdited: nil, olderHub: true,
            host: .server(device: nil))
        XCTAssertEqual(server.sharedFooter, "Update Watchtower on your tower")

        model.apply(record: DemoSeed.notificationSettings())
        let updated = NotificationsSettingsScreen(
            model: model, workAlerts: true, anyShared: false, lastEdited: nil, olderHub: true)
        XCTAssertEqual(updated.sharedFooter, "These settings are shared with your Mac.")
        XCTAssertTrue(updated.showsKinds)
    }

    /// A hub that announces the first load knows the settings record, so a missing one is late or in its `missing`,
    /// not old (#3549): the usual footer, also after Open Inbox. The same screen without the capability asks for the
    /// update.
    func testAHubWithFirstLoadIsNeverAskedToUpdate() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let update = "Update Watchtower on your Mac"
        for firstLoad in ["on", nil] {
            let (env, session) = try await withHeartbeat(firstLoad: firstLoad)
            let model = session.notificationSettings.model
            let usual = { try XCTUnwrap(model.sharedFooter) }
            let footers = { try self.hostedLabels(env) { $0.contains(update) || $0.contains(model.sharedFooter ?? "") } }

            var labels = try footers()
            guard firstLoad != nil else {
                XCTAssertTrue(labels.contains(update), "an older hub: \(labels)")
                continue
            }
            XCTAssertFalse(labels.contains(update), "\(labels)")
            XCTAssertTrue(labels.contains(try usual()), "\(labels)")
            let screen = NotificationsSettingsScreen(model: model, workAlerts: true, anyShared: false, lastEdited: nil)
            XCTAssertEqual([screen.pause, screen.quiet, screen.sendTo].map(\.enabled), [false, false, false], "no record yet")

            try session.beginFirstLoad(link: "nonce-1")
            session.finishFirstLoad()
            labels = try footers()
            XCTAssertFalse(labels.contains(update), "after Open Inbox: \(labels)")
            XCTAssertTrue(labels.contains(try usual()), "\(labels)")
        }
    }

    /// A hub switch brings a new center: the feed's value differs even when the inputs read the same.
    func testFeedValueNamesTheCenter() {
        let inputs = NotificationSettingsInputs(online: true, canEdit: true)
        let first = NSObject()
        let second = NSObject()
        XCTAssertNotEqual(
            NotificationSettingsFeed.Fed(center: ObjectIdentifier(first), inputs: inputs),
            NotificationSettingsFeed.Fed(center: ObjectIdentifier(second), inputs: inputs))
        XCTAssertEqual(
            NotificationSettingsFeed.Fed(center: ObjectIdentifier(first), inputs: inputs),
            NotificationSettingsFeed.Fed(center: ObjectIdentifier(first), inputs: inputs))
    }

    // MARK: - The drill-in

    func testCategoryDrillInSendsSetRoutePhone() async throws {
        let session = try makeSession()
        await session.waitForBoot()
        let center = session.notificationSettings
        center.model.apply(record: DemoSeed.notificationSettings())
        center.apply(NotificationSettingsInputs(online: true, canEdit: true))
        let before = NotificationsCategoryScreen(model: center.model, category: "meetings", lastEdited: nil)
        XCTAssertEqual(before.title, "Meetings")
        XCTAssertEqual(NotificationsCategoryScreen.header, "Send to iPhone")
        XCTAssertEqual(before.footer, "Where these show on the Mac is set in Watchtower on the Mac.")
        XCTAssertEqual(before.kinds.map(\.title), [
            "Meeting reminder", "Meeting ended — still recording", "Transcript ready / failed", "Voices to label"
        ], "the Mac-only Call audio silent is not listed")
        XCTAssertTrue(before.kinds.allSatisfy(\.enabled))

        center.edit(NotificationsSettingsRowID.kind("meeting.reminder")) { $0.setPhone(kindID: "meeting.reminder", on: true) }
        XCTAssertEqual(
            NotificationsCategoryScreen(model: center.model, category: "meetings", lastEdited: nil).kinds.first?.isOn, true,
            "shows at once")
        try await poll({ self.queued(session) != nil }, "the write queued")
        let row = try XCTUnwrap(queued(session))
        XCTAssertEqual(row.action.params["command"], .string("notifications.set_route"))
        guard case let .object(params)? = row.action.params["params"] else {
            return XCTFail("params is the command's request: \(row.action.params)")
        }
        XCTAssertEqual(params["kind_id"], .string("meeting.reminder"))
        XCTAssertEqual(params["device"], .string("phone"))
        XCTAssertEqual(params["on"], .bool(true))
        XCTAssertEqual(params["request_id"], .string(row.id))
        let main = NotificationsSettingsScreen(model: center.model, workAlerts: true, anyShared: false, lastEdited: center.lastEdited)
        XCTAssertEqual(main.categories.first { $0.id == "category:meetings" }?.value, "1 of 4")

        var echo = row.action
        echo.status = .applied
        try await session.outbox.applyEcho(echo)
        try await poll({ self.queued(session) == nil }, "the echo settled the row")
        XCTAssertEqual(center.model.kinds(in: "meetings").first?.on, true, "applied: shows until the next record")
        XCTAssertNil(center.model.lastError)
    }

    /// A refused write goes back, and its reason shows under the switch it was made on and under its category.
    func testARefusedWriteShowsUnderItsRow() async throws {
        let session = try makeSession()
        await session.waitForBoot()
        let center = session.notificationSettings
        center.model.apply(record: DemoSeed.notificationSettings())
        center.apply(NotificationSettingsInputs(online: true, canEdit: true))
        let kind = NotificationsSettingsRowID.kind("briefing.ready")
        center.edit(kind) { $0.setPhone(kindID: "briefing.ready", on: true) }
        try await poll({ self.queued(session) != nil }, "the write queued")
        var echo = try XCTUnwrap(queued(session)).action
        echo.status = .failed
        echo.reason = .deviceNotAllowed
        echo.errorMessage = "This iPhone is not allowed to change notification settings"
        try await session.outbox.applyEcho(echo)
        try await poll({ center.model.lastError != nil }, "the refusal shown")

        let drill = NotificationsCategoryScreen(model: center.model, category: "briefing", lastEdited: center.lastEdited)
        let row = try XCTUnwrap(drill.kinds.first { $0.id == kind })
        XCTAssertEqual(row.isOn, false, "reverted")
        XCTAssertEqual(row.error, "This iPhone is not allowed to change notification settings")
        XCTAssertNil(drill.kinds.first { $0.id != kind && $0.error != nil })
        let main = NotificationsSettingsScreen(model: center.model, workAlerts: true, anyShared: false, lastEdited: center.lastEdited)
        XCTAssertEqual(main.categories.first { $0.id == "category:briefing" }?.error,
                       "This iPhone is not allowed to change notification settings")
        XCTAssertNil(main.pause.error)
        try await poll({ self.queued(session) == nil }, "the failed row dismissed")
    }

    /// A failed record observation is dropped, so the next screen to open starts a new one, whose record arrives.
    func testTheRecordObservationRestartsAfterAnError() throws {
        let session = try makeSession()
        let center = session.notificationSettings
        var starts: [(onError: @MainActor () -> Void, onChange: @MainActor (NotificationsState?) -> Void)] = []
        center.observeRecord = { onError, onChange in
            starts.append((onError, onChange))
            return NSObject()
        }
        center.startReading()
        center.startReading()
        XCTAssertEqual(starts.count, 1, "one observation while it runs")
        starts[0].onError()
        XCTAssertNil(center.model.record)
        center.startReading()
        XCTAssertEqual(starts.count, 2, "the next screen starts a new one")
        starts[1].onChange(DemoSeed.notificationSettings())
        XCTAssertEqual(center.model.record, DemoSeed.notificationSettings())

        // A failure before the start returns leaves nothing kept either.
        let fresh = try makeSession().notificationSettings
        var calls = 0
        fresh.observeRecord = { onError, _ in
            calls += 1
            onError()
            return NSObject()
        }
        fresh.startReading()
        fresh.startReading()
        XCTAssertEqual(calls, 2)
    }

    func testWorkbenchOnlyDisablesNonAgentSwitchesWithFooter() {
        let model = NotificationSettingsModel(link: FakeLink().link)
        model.apply(record: DemoSeed.notificationSettings(limitedToAgents: true))
        model.online = true
        model.canEdit = true
        for category in ["meetings", "briefing", "automations", "targets", "account"] {
            let screen = NotificationsCategoryScreen(model: model, category: category, lastEdited: nil)
            XCTAssertTrue(screen.kinds.allSatisfy { !$0.enabled }, category)
            XCTAssertEqual(screen.footer, "Your organization limits iPhone notifications to agent alerts.", category)
        }
        let agents = NotificationsCategoryScreen(model: model, category: "agents", lastEdited: nil)
        XCTAssertTrue(agents.kinds.allSatisfy(\.enabled))
        XCTAssertEqual(agents.footer, "Where these show on the Mac is set in Watchtower on the Mac.")
        let onServer = NotificationsCategoryScreen(
            model: model, category: "agents", lastEdited: nil, host: .server(device: nil))
        XCTAssertEqual(onServer.footer, "Only the iPhone's side is set here.", "a server hub has no Mac app to point at")
        let main = NotificationsSettingsScreen(model: model, workAlerts: true, anyShared: false, lastEdited: nil)
        XCTAssertTrue(main.pause.enabled, "the shared rules are not limited")
    }

    // MARK: - The wire

    func testWireParamsCarryTheCommandAndItsRequest() throws {
        let request = NotificationsSetSettingsRequest(requestID: "r1", phoneMode: "always")
        let wire = try NotificationSettingsCenter.wireParams(
            command: .notificationsSetSettings, params: JSONEncoder().encode(request))
        XCTAssertEqual(wire["command"], .string("notifications.set_settings"))
        XCTAssertEqual(wire["params"], .object(["request_id": .string("r1"), "phone_mode": .string("always")]))
    }

    // MARK: - Fixtures

    private func screen(_ env: AppEnvironment) -> NotificationsSettingsScreen {
        let center = env.notificationSettings
        return NotificationsSettingsScreen(
            model: center.model, workAlerts: env.deviceSettings.workAlerts, anyShared: env.anyHubShared,
            lastEdited: center.lastEdited)
    }

    /// The demo hub on screen, its replica hydrated and its `notification_settings-tower` record read.
    private func demo() async throws -> AppEnvironment {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            hubID: DemoSeed.primary.hubID,
            defaults: defaults,
            recordingsDirectory: try makeRecordingsDirectory()
        )
        addTeardownBlock { @MainActor in session.stop() }
        env.add(session)
        env.activate(DemoSeed.primary.hubID)
        _ = try AppRoot.demo(env, defaults: defaults)
        try await poll({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        env.notificationSettings.startReading()
        try await poll({ env.notificationSettings.model.record != nil }, "the settings record read")
        return env
    }

    /// A linked hub on screen whose replica holds a heartbeat with `firstLoad` and no notification settings record.
    private func withHeartbeat(firstLoad: String?) async throws -> (AppEnvironment, HubSession) {
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults())
        let transport = InMemoryCloudTransport()
        let session = try makeSession(transport)
        env.add(session)
        env.activate(session.hubID)
        await session.waitForBoot()
        let now = Date(timeIntervalSince1970: Date().timeIntervalSince1970.rounded(.down))
        let beat = HeartbeatPayload(
            updatedAt: now, appVersion: "1", hubID: session.hubID, macName: "Acme Mac", flavor: .default,
            lastPublishAt: now, lastRelayAt: now, relayBacklog: 0, accounts: [], enabledAt: now, ownerUser: "",
            sharing: .none, capabilities: HeartbeatCapabilities(firstLoad: firstLoad))
        try await transport.save([
            try TestE2E.sealedDataRecord(
                CloudRecordFactory.record(for: beat, modifiedAt: now), seq: TestPhone.nextSeqBlock())
        ])
        await session.refresh(.pull)
        try await pollBounded({ env.workbenchReplica.snapshot.heartbeat != nil }, "the heartbeat read")
        env.notificationSettings.startReading()
        try await pollBounded({ env.notificationSettings.model.recordMissing }, "no settings record")
        return (env, session)
    }

    /// The labels of Settings → Notifications, drawn until `ready` holds.
    private func hostedLabels(_ env: AppEnvironment, ready: ([String]) -> Bool) throws -> [String] {
        let linking = try AppRoot.demo(env, defaults: try makeDefaults()).linking
        let host = HostedStack(NavigationStack { NotificationsSettingsView() }, env: env, linking: linking)
        defer { host.close() }
        XCTAssertTrue(host.pump { ready(HostedStack.accessibilityLabels(in: host.window)) })
        return HostedStack.accessibilityLabels(in: host.window)
    }

    private func queued(_ session: HubSession) -> PendingAction? {
        (try? session.store.pendingActions())?.first { $0.action.kind == .notificationsAct }
    }

    private func makeSession(_ transport: InMemoryCloudTransport = InMemoryCloudTransport()) throws -> HubSession {
        let session = try HubSession(
            transport: transport,
            replicaPath: try makeReplicaPath(),
            backend: .live,
            hubID: TestE2E.hubID.uuidString,
            linkedDevice: LinkedDevice(
                deviceID: TestE2E.deviceID.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0",
                scope: .private, userRecordName: "_owner-acme"),
            keys: try TestPhone.keys(),
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory()
        )
        closeAtTeardown(session)
        return session
    }

    /// A link that sends nowhere.
    @MainActor
    private final class FakeLink {
        var link: NotificationSettingsModel.Link {
            NotificationSettingsCenter.link(
                send: { _, _ in }, dismiss: { _ in }, withdraw: { _ in }, hubName: { "Acme Mac" })
        }
    }
}

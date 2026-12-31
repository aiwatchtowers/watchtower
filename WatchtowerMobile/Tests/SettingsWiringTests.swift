import ChatUI
import GRDB
import SwiftUI
import UIKit
import WatchtowerE2ETesting
import WatchtowerHostedRelay
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Settings → Your Mac, Workbench and Notifications (mobile POC spec §13 A4).
@MainActor
final class SettingsWiringTests: XCTestCase {
    private let device = LinkedDevice(
        deviceID: "device-acme-1",
        name: "Colleague A's iPhone",
        model: "iPhone",
        appVersion: "1.0",
        scope: .private,
        userRecordName: "_user-acme"
    )

    private func heartbeat(updatedAt: Date, macName: String = "Acme Mac") -> HeartbeatPayload {
        HeartbeatPayload(
            updatedAt: updatedAt,
            appVersion: "1.0",
            hubID: TestHub.acme,
            macName: macName,
            flavor: .default,
            lastPublishAt: updatedAt,
            lastRelayAt: updatedAt,
            relayBacklog: 0,
            accounts: [HeartbeatAccount(kind: .slack, label: "acme", status: "ok")],
            enabledAt: updatedAt.addingTimeInterval(-86_400),
            ownerUser: "_user-acme",
            sharing: .none
        )
    }

    /// Relay client Phase 4 Task 15 (Open decision 11): the Battery section left Settings for the Diagnostics page.
    func testBatteryLivesInDiagnostics() throws {
        let tests = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
        let sources = tests.deletingLastPathComponent().appendingPathComponent("Sources/Features/Settings")
        let settings = try String(contentsOf: sources.appendingPathComponent("SettingsView.swift"), encoding: .utf8)
        let diagnostics = try String(contentsOf: sources.appendingPathComponent("DiagnosticsView.swift"), encoding: .utf8)
        XCTAssertFalse(settings.contains("BatterySection"))
        XCTAssertTrue(diagnostics.contains("BatterySection(report:"))
        XCTAssertTrue(settings.contains("DiagnosticsView("))
        XCTAssertEqual(SettingsView.diagnosticsTitle, "Diagnostics")
    }

    /// Session speed metrics (#4099): Diagnostics reads the confirm and wake timings from the hub's own replica.
    func testLatencySourcesReadTheReplicasConfirmAndWakeSamples() throws {
        let root = try makeMacsRoot([macLink(TestHub.acme, "Acme Mac")], active: TestHub.acme)
        let store = try XCTUnwrap(root.env.session(TestHub.acme)).store
        let at = Date(timeIntervalSince1970: 1_800_000_000)
        store.recordConfirm(kind: .sessionStart, ms: 1400, transport: .cloudKit, at: at)
        store.recordWake(ms: 600, transport: .cloudKit, at: at)

        let sources = root.env.latencySources()

        XCTAssertEqual(sources.count, 1)
        let source = try XCTUnwrap(sources.first)
        XCTAssertEqual(try source.confirm(at), [ConfirmSample(at: at, transport: .cloudKit, kind: "session_start", confirmMs: 1400)])
        XCTAssertEqual(try source.wake(at), [WakeSample(at: at, transport: .cloudKit, wakeMs: 600)])
        XCTAssertEqual(try source.confirm(at.addingTimeInterval(1)), [], "the date reaches the query")
        XCTAssertEqual(try source.wake(at.addingTimeInterval(1)), [])
    }

    // MARK: - Your Mac: online / offline / never connected

    func testHeartbeat2099SecondsOldIsOnline() {
        let now = Date()
        let status = MacStatus(heartbeat: heartbeat(updatedAt: now.addingTimeInterval(-2099)), now: now)
        XCTAssertEqual(status, .online(macName: "Acme Mac"))
        XCTAssertEqual(status.title, "Online")
    }

    func testHeartbeat2100SecondsOldIsOffline() {
        let now = Date()
        let stamp = now.addingTimeInterval(-2100)
        let status = MacStatus(heartbeat: heartbeat(updatedAt: stamp), now: now)
        XCTAssertEqual(status, .offline(macName: "Acme Mac", lastSeen: stamp))
        XCTAssertEqual(status.title, "Offline")
    }

    func testNoHeartbeatShowsNotConnectedYet() {
        let status = MacStatus(heartbeat: nil, now: Date())
        XCTAssertEqual(status, .notConnected)
        XCTAssertEqual(status.title, "Your tower has not connected yet")
    }

    /// Bug 10 (design pass spec §3): the Mac's name on the left, its state
    /// on the right, in one row; green only while online.
    func testTheMacRowIsOneRowForEveryStatus() {
        let now = Date()
        let english = Locale(identifier: "en_US")
        let online = MacStatusRow(status: .online(macName: "Acme Mac"), now: now, locale: english)
        XCTAssertEqual([online.label, online.value], ["Acme Mac", "Online"])
        XCTAssertEqual(online.tone, .green)
        let offline = MacStatusRow(
            status: .offline(macName: "Acme Mac", lastSeen: now.addingTimeInterval(-180)), now: now, locale: english
        )
        XCTAssertEqual([offline.label, offline.value], ["Acme Mac", "Offline · seen 3 min. ago"])
        XCTAssertEqual(offline.tone, .secondary)
        let never = MacStatusRow(status: .notConnected, now: now, locale: english)
        XCTAssertEqual([never.label, never.value], ["Tower", "Not connected"])
        XCTAssertEqual(never.tone, .secondary)
        XCTAssertEqual(MacStatusRow(status: .online(macName: ""), now: now).label, "Tower", "an empty name reads Tower")
        XCTAssertEqual(online.toneUse.role, .mac)
    }

    /// Phases 1–2 review: a Mac name too long to share its row with
    /// "Offline · seen …" puts the status on a second line under it instead
    /// of truncating either.
    func testALongMacNameWrapsTheStatusUnderTheName() {
        let now = Date()
        func height(_ name: String) -> CGFloat {
            let row = MacStatusRow(status: .offline(macName: name, lastSeen: now.addingTimeInterval(-180)), now: now)
            return UIHostingController(rootView: MacStatusRowView(row: row))
                .sizeThatFits(in: CGSize(width: 320, height: CGFloat.greatestFiniteMagnitude)).height
        }
        XCTAssertGreaterThan(height("Acme Mac in the second-floor meeting room"), height("Acme Mac") + 10)
    }

    /// Design pass SET2: "3 min. ago", not a ticking "2 min, 39 sec".
    func testLastSyncSaysHowLongAgoInWords() {
        let english = Locale(identifier: "en_US")
        XCTAssertEqual(LastSyncText.string(Date().addingTimeInterval(-159), locale: english), "3 min. ago")
        XCTAssertEqual(LastSyncText.string(nil), "Never")
        let now = Date()
        XCTAssertEqual(LastSyncText.string(now.addingTimeInterval(-8), now: now, locale: english), "Just now")
        XCTAssertEqual(LastSyncText.string(now.addingTimeInterval(-59), now: now, locale: english), "Just now")
        XCTAssertEqual(LastSyncText.string(now.addingTimeInterval(-60), now: now, locale: english), "1 min. ago")
        let past = Date(timeIntervalSince1970: 1_000_000_000)
        XCTAssertEqual(LastSyncText.string(past.addingTimeInterval(-159), now: past, locale: english), "3 min. ago")
    }

    /// Design pass SET3: "ok" a green dot and OK, "error" a red mark and a
    /// red Error, anything else (a newer Mac's status) its own text in
    /// secondary. Role info; never orange.
    func testAnAccountStatusIsADotAMarkOrItsText() {
        let ok = AccountStatusStyle(status: "ok")
        XCTAssertEqual(ok.mark, .dot)
        XCTAssertEqual(ok.text, "OK")
        XCTAssertEqual([ok.tone, ok.textTone], [.green, .secondary])
        let error = AccountStatusStyle(status: "error")
        XCTAssertEqual(error.mark, .symbol("exclamationmark.circle.fill"))
        XCTAssertEqual(error.text, "Error")
        XCTAssertEqual([error.tone, error.textTone], [.red, .red])
        // Final review I1: the Mac writes "revoked" for a token it lost (the
        // ErrAuthRevoked writers); it needs the owner like an error does.
        let revoked = AccountStatusStyle(status: "revoked")
        XCTAssertEqual(revoked.mark, .symbol("exclamationmark.circle.fill"))
        XCTAssertEqual(revoked.text, "Revoked")
        XCTAssertEqual([revoked.tone, revoked.textTone], [.red, .red])
        let newer = AccountStatusStyle(status: "expired")
        XCTAssertEqual(newer.mark, .textOnly)
        XCTAssertEqual(newer.text, "expired")
        XCTAssertEqual([newer.tone, newer.textTone], [.secondary, .secondary])
        XCTAssertTrue(error.toneUses.allSatisfy { $0.role == .info })
    }

    /// #2574: this phone's grant record stored but not readable (a keybox whose grant does not decode) is a
    /// `GrantProblem.unreadable` in both snapshots — counted, logged, and never the spec defaults' "not allowed" —
    /// while a readable record that arrives next clears it.
    func testAGrantRecordThatDoesNotReadIsUnreadableNotAbsent() async throws {
        let store = try makePoolStore()
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport)
        let deviceID = TestPhone.deviceID()
        let now = Date()
        func read() async throws -> (WorkbenchReplicaSnapshot, SettingsSnapshot) {
            _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
            return try await store.reader.read { db in
                (try WorkbenchReplicaSnapshot.read(from: db, store: store), try SettingsSnapshot.read(from: db, store: store, deviceID: deviceID))
            }
        }
        let empty = try await read()
        XCTAssertNil(empty.0.grantProblem, "no record yet is no problem")
        XCTAssertNil(empty.1.grantProblem)

        try await hub.save([Self.corruptKeybox(deviceID: deviceID, at: now)])
        let (workbench, settings) = try await read()
        XCTAssertTrue(workbench.grants.isEmpty)
        XCTAssertEqual(workbench.grantProblem, .unreadable)
        XCTAssertNil(settings.grant)
        XCTAssertEqual(settings.grantProblem, .unreadable)
        XCTAssertGreaterThan(store.corruptCount(), 0, "the store counts the keybox that did not open")
        XCTAssertEqual(
            SettingsView.workbenchFooter(
                typing: true, start: true, permissions: false, grant: settings.grant, host: .mac,
                grantProblem: settings.grantProblem, hubName: "Acme Mac"
            ),
            "Couldn't read this phone's permissions from Acme Mac."
        )

        try await hub.save([try TestE2E.keyboxRecord(deviceID: try XCTUnwrap(UUID(uuidString: deviceID)), modifiedAt: now.addingTimeInterval(1))])
        let (fixed, fixedSettings) = try await read()
        XCTAssertEqual(fixed.grants.count, 1)
        XCTAssertNil(fixed.grantProblem)
        XCTAssertNotNil(fixedSettings.grant)
        XCTAssertNil(fixedSettings.grantProblem)
    }

    /// #2574 review: keys that are locked leave a good keybox unread, but that is no problem of the record's — the
    /// Workbench snapshot reports none (the screens keep their usual wording) and reads the grant once unlocked.
    func testLockedKeysAreNoGrantProblem() async throws {
        let keys = try TestPhone.keys()
        let opener = LockingOpener(EnvelopeReplicaOpener(
            hubID: keys.hubID, deviceID: try keys.store.identity().deviceID, keys: keys.store))
        let store = try ReplicaStore.inMemory(opener: opener)
        let transport = InMemoryCloudTransport()
        let deviceID = try XCTUnwrap(UUID(uuidString: TestPhone.deviceID()))
        try await TestPhone.hub(over: transport).save([try TestE2E.keyboxRecord(deviceID: deviceID, modifiedAt: Date())])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        // One cache across both reads, as the model keeps it: the locked read must not be kept for the unlocked one.
        let cache = ReplicaDecodeCache()
        opener.locked = true
        let locked = try await store.reader.read { db in try WorkbenchReplicaSnapshot.read(from: db, store: store, cache: cache) }
        XCTAssertTrue(locked.grants.isEmpty)
        XCTAssertNil(locked.grantProblem, "locked is not unreadable")
        opener.locked = false
        let open = try await store.reader.read { db in try WorkbenchReplicaSnapshot.read(from: db, store: store, cache: cache) }
        XCTAssertEqual(open.grants.count, 1, "the grant reads once unlocked, not the locked read's empty list")
        XCTAssertNil(open.grantProblem)
    }

    /// #2574 review: a keychain item that cannot be read (not locked: corrupt) leaves the snapshot readable, the
    /// grant unknown and the problem `.unreadable`.
    func testACorruptKeyIsAnUnreadableGrantNotAFailedSnapshot() async throws {
        let keys = try TestPhone.keys()
        let opener = LockingOpener(EnvelopeReplicaOpener(
            hubID: keys.hubID, deviceID: try keys.store.identity().deviceID, keys: keys.store))
        let store = try ReplicaStore.inMemory(opener: opener)
        let transport = InMemoryCloudTransport()
        let deviceID = try XCTUnwrap(UUID(uuidString: TestPhone.deviceID()))
        try await TestPhone.hub(over: transport).save([try TestE2E.keyboxRecord(deviceID: deviceID, modifiedAt: Date())])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        opener.failure = KeyStoreError.corrupt("test")
        let snapshot = try await store.reader.read { db in try WorkbenchReplicaSnapshot.read(from: db, store: store) }
        XCTAssertTrue(snapshot.grants.isEmpty)
        XCTAssertEqual(snapshot.grantProblem, .unreadable)
    }

    /// #2574 review: a keybox in a newer envelope format than this build opens asks for an app update (the same line
    /// as Settings' format notice), never a re-allow on the tower.
    func testANewerFormatKeyboxAsksForAnUpdate() async throws {
        let store = try makePoolStore()
        let deviceID = TestPhone.deviceID()
        let scratch = InMemoryCloudTransport()
        let now = Date()
        try await TestPhone.hub(over: scratch).save([try TestE2E.keyboxRecord(deviceID: try XCTUnwrap(UUID(uuidString: deviceID)), modifiedAt: now)])
        let changed = try await scratch.changes(in: .data, since: nil).changed
        let sealed = try XCTUnwrap(changed.first)
        var newer = sealed.payload
        newer[newer.startIndex + 3] &+= 1 // the envelope's `ver` byte, after the "WTE" magic
        let transport = InMemoryCloudTransport()
        try await transport.save([CloudRecord(
            recordName: sealed.recordName, zone: .data, kind: sealed.kind, modifiedAt: now, payload: newer)])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        let (workbench, settings) = try await store.reader.read { db in
            (try WorkbenchReplicaSnapshot.read(from: db, store: store), try SettingsSnapshot.read(from: db, store: store, deviceID: deviceID))
        }
        XCTAssertEqual(workbench.grantProblem, .newerFormat)
        XCTAssertEqual(settings.grantProblem, .newerFormat)
        XCTAssertEqual(GrantProblem.newerFormat.text("Acme Mac"), SettingsViewModel.newerFormatNotice)
        XCTAssertNil(
            SettingsView.workbenchFooter(
                typing: true, start: true, permissions: false, grant: nil, host: .mac, grantProblem: .newerFormat
            ),
            "Settings says it once, in its format row"
        )
    }

    /// A keybox whose grant lacks required fields: it does not open as a `Keybox`.
    private static func corruptKeybox(deviceID: String, at date: Date) -> CloudRecord {
        CloudRecord(
            recordName: SliceKind.deviceGrant.recordName(id: deviceID), zone: .data, kind: SliceKind.deviceGrant.rawValue,
            modifiedAt: date, payload: Data(#"{"grant":{"device_id":"\#(deviceID)"}}"#.utf8)
        )
    }

    /// The snapshot reads the DataZone heartbeat the hydrator stored, with
    /// its name and read-only accounts.
    func testSnapshotReadsTheHydratedHeartbeat() async throws {
        let store = try makePoolStore()
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport)
        let now = Date()
        try await hub.save([
            try CloudRecordFactory.record(for: heartbeat(updatedAt: now), modifiedAt: now)
        ])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        let snapshot = try await store.reader.read { db in try SettingsSnapshot.read(from: db, store: store, deviceID: nil) }
        XCTAssertEqual(snapshot.heartbeat?.macName, "Acme Mac")
        XCTAssertEqual(snapshot.heartbeat?.accounts.map(\.label), ["acme"])
        XCTAssertNil(snapshot.grant, "no linked device, so no grant to read")
    }

    /// The link flow swaps the environment (a new replica) and may keep the
    /// device id: the observation restarts on the new replica with an empty
    /// decode cache, so the old Mac's heartbeat is never served.
    func testANewReplicaForTheSameDeviceShowsItsOwnHeartbeat() async throws {
        let now = Date()
        func replica(_ macName: String) async throws -> ReplicaStore {
            let store = try makePoolStore()
            let transport = InMemoryCloudTransport()
            try await TestPhone.hub(over: transport).save(
                [try CloudRecordFactory.record(for: heartbeat(updatedAt: now, macName: macName), modifiedAt: now)])
            _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
            return store
        }
        let old = try await replica("Old Mac")
        let new = try await replica("New Mac")
        let model = SettingsViewModel()
        model.start(store: old, deviceID: device.deviceID)
        try await poll({ model.snapshot.heartbeat?.macName == "Old Mac" }, "the first replica never loaded")

        model.start(store: new, deviceID: device.deviceID)
        try await poll({ model.snapshot.heartbeat?.macName == "New Mac" }, "the old replica's heartbeat is still shown")
        XCTAssertEqual(model.decodeCache.decodes(HeartbeatPayload.recordName), 1, "decoded afresh from the new replica")
    }

    // MARK: - Your Mac: queued

    func testQueuedCountEqualsPendingOutboxRows() async throws {
        for expected in [0, 1, 25] {
            let store = try makePoolStore()
            let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: device.deviceID)
            for _ in 0..<expected {
                try await outbox.enqueue(kind: .probe, entityRecordName: nil)
            }
            let snapshot = try await store.reader.read { db in
                try SettingsSnapshot.read(from: db, store: store, deviceID: device.deviceID)
            }
            XCTAssertEqual(snapshot.queuedCount, expected, "queued count for \(expected) pending rows")
        }
    }

    /// The live view model sees a new queued row without a manual refresh.
    func testViewModelObservesTheQueuedCount() async throws {
        let store = try makePoolStore()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: device.deviceID)
        try await outbox.enqueue(kind: .probe, entityRecordName: nil)
        let model = SettingsViewModel()
        model.start(store: store, deviceID: device.deviceID)
        try await poll({ model.snapshot.queuedCount == 1 }, "the observation's first value is missing")

        try await outbox.enqueue(kind: .probe, entityRecordName: nil)
        try await poll({ model.snapshot.queuedCount == 2 }, "the observation did not re-fire on a new pending row")
    }

    // MARK: - Diagnostics

    func testNoFailedObservationShowsNoDiagnosticRows() {
        let model = SettingsViewModel(health: ObservationHealth())
        XCTAssertEqual(model.diagnostics(now: Date()), [])
    }

    func testDiagnosticsListEachFailedObservationAndMarkRecovery() {
        struct ReadError: LocalizedError {
            var errorDescription: String? { "database is locked" }
        }
        let now = Date()
        let health = ObservationHealth()
        health.recordFailure("calendar", error: ReadError(), at: now.addingTimeInterval(-120))
        health.recordFailure("calendar", error: ReadError(), at: now.addingTimeInterval(-60))
        health.recordFailure("recordings", error: ReadError(), at: now.addingTimeInterval(-300))
        health.recordValue("recordings")

        let rows = SettingsViewModel(health: health).diagnostics(now: now, locale: Locale(identifier: "en_US"))

        XCTAssertEqual(rows.map(\.name), ["calendar", "recordings"])
        XCTAssertEqual(rows[0].text, "calendar updates: failed 2×, last 1 min. ago: database is locked")
        XCTAssertEqual(rows[1].text, "recordings updates: failed 1×, last 5 min. ago: database is locked (recovered)")
    }

    // MARK: - Notifications

    func testTheAlertsSwitchFooterAddsTheSharedFootnote() {
        XCTAssertEqual(WorkAlertsCopy.title, "Notifications on this iPhone")
        XCTAssertEqual(
            WorkAlertsCopy.footer(anyShared: false),
            "Off: this iPhone gets nothing. Other phones and your tower are not affected.")
        XCTAssertEqual(
            WorkAlertsCopy.footer(anyShared: true),
            "Off: this iPhone gets nothing. Other phones and your tower are not affected. "
                + "Alerts may be late on this phone.")
    }

    // MARK: - Workbench toggles

    func testTogglesDefaultToTypingOffStartSessionsOnWorkAlertsOn() throws {
        let settings = DeviceSettings(transport: try TestPhone.transport(), defaults: try makeDefaults(), hubID: TestHub.acme)
        XCTAssertFalse(settings.typingRequested)
        XCTAssertTrue(settings.startSessions)
        XCTAssertTrue(settings.workAlerts)
    }

    /// A saved record is sent on (a relay route's save only queues); a failed save sends nothing.
    func testASavedRecordIsSentOnAndAFailedOneIsNot() async throws {
        let transport = SpyTransport(failingSaves: [1])
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device
        var sent = 0
        settings.sendAfterWrite = { sent += 1 }

        await settings.setPermissionsRequested(true)
        XCTAssertEqual(sent, 1)

        await settings.setTypingRequested(true)
        XCTAssertEqual(sent, 1, "the second save failed")
        XCTAssertFalse(settings.typingRequested)
    }

    /// A send can hang on a dead network: the choice is saved before it, and it holds no other toggle back.
    func testAToggleIsSavedBeforeItsSendAndASlowSendHoldsNoOtherToggle() async throws {
        let defaults = try makeDefaults()
        let reread: @MainActor () throws -> DeviceSettings = {
            DeviceSettings(transport: try TestPhone.transport(), defaults: defaults, hubID: TestHub.acme)
        }
        let settings = DeviceSettings(transport: try TestPhone.transport(), defaults: defaults, hubID: TestHub.acme)
        settings.linkedDevice = device
        var savedAtSend: Bool? // swiftlint:disable:this discouraged_optional_boolean
        var parked: [CheckedContinuation<Void, Never>] = []
        let sends = AsyncStream.makeStream(of: Void.self)
        settings.sendAfterWrite = {
            if savedAtSend == nil { savedAtSend = try? reread().permissionsRequested }
            await withCheckedContinuation {
                parked.append($0)
                sends.continuation.yield()
            }
        }
        var arrived = sends.stream.makeAsyncIterator()

        let first = Task { await settings.setPermissionsRequested(true) }
        _ = await arrived.next()
        XCTAssertEqual(savedAtSend, true, "saved before the send")

        // The first send stays parked: the second toggle still reaches its own send, saved.
        let second = Task { await settings.setTypingRequested(true) }
        _ = await arrived.next()
        XCTAssertTrue(try reread().typingRequested, "a slow send held the next toggle back")

        parked.forEach { $0.resume() }
        await first.value
        await second.value
    }

    /// A later toggle's record carries the switch too, and a failed write of the switch is owed to the next return.
    func testAFailedWorkAlertsWriteIsOwedToTheNextForeground() async throws {
        let transport = SpyTransport(failingSaves: [1])
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device
        settings.reportsWorkAlertsOff = true
        await settings.touchIfStale()
        var saves = await transport.saves
        XCTAssertEqual(saves.count, 1)

        settings.workAlerts = false
        await settings.sendWorkAlertsChange()
        saves = await transport.saves
        XCTAssertEqual(saves.count, 2)
        XCTAssertNil(settings.lastError, "the switch is the phone's: a failed note to the hub is no error to show")

        await settings.touchIfStale()
        saves = await transport.saves
        XCTAssertEqual(saves.count, 3, "the failed write leaves the record stale")
        let last = try await deviceWrites(transport).last
        XCTAssertEqual(last?.workAlertsOff, true)

        await settings.setTypingRequested(true)
        let typing = try await deviceWrites(transport).last
        XCTAssertEqual(typing?.workAlertsOff, true, "any later write keeps saying it")
    }

    private func linkedSettings(_ transport: SpyTransport, defaults: UserDefaults? = nil) throws -> DeviceSettings {
        let settings = DeviceSettings(
            transport: try TestPhone.transport(over: transport), defaults: try defaults ?? makeDefaults(), hubID: TestHub.acme
        )
        settings.linkedDevice = device
        return settings
    }

    /// Denied after authorized: one write saying `true`; the same status again writes nothing.
    func testNotificationsOffWrittenOnChange() async throws {
        let transport = SpyTransport()
        let settings = try linkedSettings(transport)
        await settings.noteNotificationPermission(.authorized)
        var writes = try await deviceWrites(transport)
        XCTAssertEqual(writes.map(\.notificationsOff), [false], "the first answer is written once")

        await settings.noteNotificationPermission(.denied)
        writes = try await deviceWrites(transport)
        XCTAssertEqual(writes.map(\.notificationsOff), [false, true])
        XCTAssertEqual(settings.notificationsOff, true)

        await settings.noteNotificationPermission(.denied)
        await settings.noteNotificationPermission(.denied)
        writes = try await deviceWrites(transport)
        XCTAssertEqual(writes.count, 2, "an unchanged status sends nothing")

        for status in [UNAuthorizationStatus.provisional, .ephemeral] {
            await settings.noteNotificationPermission(.denied)
            await settings.noteNotificationPermission(status)
            XCTAssertEqual(settings.notificationsOff, false, "\(status) lets alerts show")
        }
    }

    /// Never asked: unknown, so no write and no key; a relaunch with the same answer writes nothing either.
    func testNotDeterminedSendsNothing() async throws {
        let transport = SpyTransport()
        let defaults = try makeDefaults()
        let settings = try linkedSettings(transport, defaults: defaults)
        await settings.noteNotificationPermission(.notDetermined)
        let saves = await transport.saves
        XCTAssertTrue(saves.isEmpty)
        XCTAssertNil(settings.notificationsOff)
        let payload = try XCTUnwrap(settings.devicePayload())
        XCTAssertNil(payload.notificationsOff)
        let bytes = try XCTUnwrap(String(bytes: try RelayCoder.makeEncoder().encode(payload), encoding: .utf8))
        XCTAssertFalse(bytes.contains("notifications_off"))

        await settings.noteNotificationPermission(.denied)
        let relaunched = try linkedSettings(transport, defaults: defaults)
        XCTAssertEqual(relaunched.notificationsOff, true, "the last answer survives a relaunch")
        await relaunched.noteNotificationPermission(.denied)
        let after = try await deviceWrites(transport)
        XCTAssertEqual(after.count, 1, "the relaunch read the same answer: nothing to say")
    }

    /// A failed write (the hub is offline when the permission changes) is owed to the next foreground, and the
    /// phone never shows an error for it.
    func testNotificationsOffRewrittenAfterFailedWrite() async throws {
        let transport = SpyTransport(failingSaves: [1])
        let settings = try linkedSettings(transport)
        await settings.touchIfStale()
        await settings.noteNotificationPermission(.denied)
        var saves = await transport.saves
        XCTAssertEqual(saves.count, 2, "the second save failed")
        XCTAssertNil(settings.lastError)

        await settings.touchIfStale()
        saves = await transport.saves
        XCTAssertEqual(saves.count, 3, "the next foreground writes again")
        let last = try await deviceWrites(transport).last
        XCTAssertEqual(last?.notificationsOff, true)
    }

    /// Any other writer of the record (a toggle) carries the value, so a racing toggle never erases it.
    func testAToggleWriteCarriesNotificationsOff() async throws {
        let transport = SpyTransport()
        let settings = try linkedSettings(transport)
        await settings.noteNotificationPermission(.denied)
        await settings.setTypingRequested(true)
        let last = try await deviceWrites(transport).last
        XCTAssertEqual(last?.notificationsOff, true)
    }

    /// The hub reads an absent key as false: a keep-awake touch, a relink record and an unlink record all still say true.
    func testEveryRewriteWhileOffStillCarriesTheFlag() async throws {
        let transport = SpyTransport()
        let defaults = try makeDefaults()
        let settings = try linkedSettings(transport, defaults: defaults)
        await settings.noteNotificationPermission(.denied)
        defaults.removeObject(forKey: "hub.\(TestHub.acme).device.lastWriteAt")
        await settings.touchIfStale()
        let touched = try await deviceWrites(transport).last
        XCTAssertEqual(touched?.notificationsOff, true)

        let relink = settings.devicePayload(for: device, linkNonce: "nonce", unlinked: false, now: Date())
        XCTAssertEqual(relink.notificationsOff, true)
        let unlink = settings.devicePayload(for: device, linkNonce: nil, unlinked: true, now: Date())
        XCTAssertEqual(unlink.notificationsOff, true)

        let fresh = try linkedSettings(SpyTransport(), defaults: defaults)
        XCTAssertEqual(fresh.devicePayload()?.notificationsOff, true, "a relaunched app, before its read, still says it")
    }

    /// Fix 1: killed after the value was taken but before the save landed, the relaunch still owes the write.
    func testAKillBeforeTheWriteLeavesItOwedToTheNextTouch() async throws {
        let transport = SpyTransport()
        let defaults = try makeDefaults()
        let first = try linkedSettings(transport, defaults: defaults)
        await first.touchIfStale()
        XCTAssertTrue(first.applyNotificationPermission(.denied), "the reading is taken; the process dies before sending")

        let relaunched = try linkedSettings(transport, defaults: defaults)
        await relaunched.touchIfStale()
        var writes = try await deviceWrites(transport)
        XCTAssertEqual(writes.count, 2, "the Mac was never sent the value, so the touch writes")
        XCTAssertEqual(writes.last?.notificationsOff, true)
        await relaunched.noteNotificationPermission(.denied)
        writes = try await deviceWrites(transport)
        XCTAssertEqual(writes.count, 2, "once sent, the same reading is no change")
    }

    /// Fix 2: a newer reading lands while an older one's write is held; the hubs end on the newer one, and a
    /// second hub is not made to wait for the held one.
    func testANewerReadingIsNotOvertakenByAnOlderOneStillSending() async throws {
        let held = SpyTransport(holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let settingsA = try linkedSettings(held)
        let older = Task { await settingsA.noteNotificationPermission(.denied) }
        await held.untilSaves(1)

        let owed = settingsA.applyNotificationPermission(.authorized)
        XCTAssertTrue(owed, "the newer reading is taken at once, while the older write is still held")
        XCTAssertEqual(settingsA.notificationsOff, false)
        let newer = Task { await settingsA.sendNotificationChange() }
        await held.release(0, 1)
        await older.value
        await newer.value

        let writes = try await deviceWrites(held)
        XCTAssertEqual(writes.last?.notificationsOff, false, "the last write carries the newer reading")
        XCTAssertEqual(settingsA.notificationsOff, false)
    }

    /// Fix 3: a reading taken with no Mac open reaches a session added afterwards.
    func testAReadingWithNoSessionsReachesASessionAddedLater() async throws {
        let root = try makeMacsRoot([macLink(TestHub.acme, "Acme Mac")], active: TestHub.acme)
        let session = try XCTUnwrap(root.env.session(TestHub.acme))
        root.env.dropSession(TestHub.acme)
        await root.env.noteNotificationPermission(.denied)
        XCTAssertNil(session.deviceSettings.notificationsOff)
        root.env.add(session)
        XCTAssertEqual(session.deviceSettings.notificationsOff, true)
        XCTAssertTrue(SettingsView.showsNotificationsOffLine(session.deviceSettings))
        session.deviceSettings.linkedDevice = device
        let payload = try XCTUnwrap(session.deviceSettings.devicePayload())
        XCTAssertEqual(payload.notificationsOff, true)
    }

    /// Round 2, fix 1: a save already in flight when the permission changed does not stamp the record fresh, so a
    /// relaunch before the newer save lands still finds the write owed (round 4: the newer save is the older one's
    /// own re-save, held here).
    func testAnOlderSaveLandingLateLeavesTheNewerWriteOwed() async throws {
        let held = SpyTransport(holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let defaults = try makeDefaults()
        let first = try linkedSettings(held, defaults: defaults)
        let older = Task { await first.noteNotificationPermission(.denied) }
        await held.untilSaves(1)
        XCTAssertTrue(first.applyNotificationPermission(.authorized))
        await held.release(0)
        await held.untilSaves(2)

        let relaunchSpy = SpyTransport()
        let relaunched = try linkedSettings(relaunchSpy, defaults: defaults)
        await relaunched.touchIfStale()
        let writes = try await deviceWrites(relaunchSpy)
        XCTAssertEqual(writes.count, 1, "the newer write is still owed after the older save landed")
        XCTAssertEqual(writes.last?.notificationsOff, false)
        await held.releaseAll()
        await older.value
        await first.sendNotificationChange() // waits out the queued follow-up before the defaults go away
    }

    /// Round 4, fix 1: A, D, A. The Mac was sent "authorized"; a "denied" save is in flight when the reading goes
    /// back to "authorized", which matches the last-sent value and queues nothing. The landing "denied" save is
    /// followed by one more carrying "authorized".
    func testAReadingThatFlipsBackWhileASaveIsInFlightIsSentAgain() async throws {
        let held = SpyTransport(holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let defaults = try makeDefaults()
        let settings = try linkedSettings(held, defaults: defaults)
        await held.release(0)
        await settings.noteNotificationPermission(.authorized)
        let sentKey = "hub.\(TestHub.acme).device.lastSentNotificationsOff"
        XCTAssertEqual(defaults.object(forKey: sentKey) as? Bool, false)

        let denied = Task { await settings.noteNotificationPermission(.denied) }
        await held.untilSaves(2)
        XCTAssertFalse(settings.applyNotificationPermission(.authorized), "matches the last-sent value: nothing queued")
        await held.release(1, 2)
        await denied.value
        await settings.sendNotificationChange() // queued behind the follow-up; finds nothing owed and saves nothing

        let writes = try await deviceWrites(held)
        XCTAssertEqual(writes.map(\.notificationsOff), [false, true, false], "the landed denied save is followed by authorized")
        XCTAssertEqual(defaults.object(forKey: sentKey) as? Bool, false, "last-sent is authorized")
    }

    /// Round 5: a toggle save that lands after the reading changed queues the follow-up behind it; that follow-up
    /// failing is its own failure: the toggle stays set, no error is shown, and the reading is still owed.
    func testAFailedFollowUpNeitherRevertsTheToggleNorShowsAnError() async throws {
        let held = SpyTransport(failingSaves: [2, 3], holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let settings = try linkedSettings(held)
        await held.release(0)
        await settings.noteNotificationPermission(.authorized)

        let toggle = Task { await settings.setTypingRequested(true) }
        await held.untilSaves(2)
        XCTAssertTrue(settings.applyNotificationPermission(.denied))
        await held.release(1, 2, 3)
        await toggle.value
        // Queued behind the follow-up (save 2); fails too, so the reading stays owed after both ran.
        await settings.sendNotificationChange()

        let writes = try await deviceWrites(held)
        XCTAssertEqual(writes.map(\.notificationsOff), [false, false, true, true])
        XCTAssertTrue(settings.typingRequested, "the toggle the Mac took stays set")
        XCTAssertNil(settings.lastError, "the follow-up's failure is not the toggle's")
        XCTAssertNil(settings.typingError)
        XCTAssertTrue(settings.notificationWriteOwed, "the reading is still owed")
    }

    /// Round 5: "denied" applied (and its write queued) while a toggle save is held. The toggle save's follow-up
    /// is skipped once the queued permission write carried the reading: no redundant save.
    func testAQueuedPermissionWriteMakesTheFollowUpSkip() async throws {
        let held = SpyTransport(holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let settings = try linkedSettings(held)
        await held.release(0)
        await settings.noteNotificationPermission(.authorized)

        let toggle = Task { await settings.setTypingRequested(true) }
        await held.untilSaves(2)
        // Applied before the toggle save lands; whichever of the follow-up and this write queues first carries the
        // reading, and the other skips.
        XCTAssertTrue(settings.applyNotificationPermission(.denied))
        let denied = Task { await settings.sendNotificationChange() }
        await held.release(1, 2, 3)
        _ = await (toggle.value, denied.value)
        await settings.sendNotificationChange() // queued behind the follow-up; nothing owed

        let writes = try await deviceWrites(held)
        XCTAssertEqual(writes.map(\.notificationsOff), [false, false, true], "toggle, then denied once; no third save")
        XCTAssertFalse(settings.notificationWriteOwed)
    }

    /// Breaker: the follow-up queues behind a pending toggle, so it never sends the toggle's optimistic value before
    /// the toggle's own write. Denied held, a toggle queued behind it, the reading back to authorized: the toggle's
    /// save carries the reading and the follow-up skips (round 4's in-loop re-save made 4 saves, the second of them
    /// carrying the toggle early).
    func testTheFollowUpNeverSendsAPendingTogglesValueEarly() async throws {
        let held = SpyTransport(holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let settings = try linkedSettings(held)
        await held.release(0)
        await settings.noteNotificationPermission(.authorized)

        let denied = Task { await settings.noteNotificationPermission(.denied) }
        await held.untilSaves(2)
        let toggle = Task { await settings.setTypingRequested(true) }
        try await poll { settings.typingRequested }
        XCTAssertFalse(settings.applyNotificationPermission(.authorized), "matches the last-sent value")
        await held.release(1, 2, 3)
        _ = await (denied.value, toggle.value)
        await settings.sendNotificationChange() // queued behind the follow-up; nothing owed

        let writes = try await deviceWrites(held)
        XCTAssertEqual(writes.map(\.notificationsOff), [false, true, false], "the toggle's own save carries the reading")
        XCTAssertEqual(writes.map(\.typingRequested), [false, false, true])
    }

    /// Breaker: the same, the toggle's save failing: it reverts, and no save that landed carried its value.
    func testAFailedToggleBehindAFollowUpWasNeverSentEarly() async throws {
        let held = SpyTransport(failingSaves: [2], holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let settings = try linkedSettings(held)
        await held.release(0)
        await settings.noteNotificationPermission(.authorized)

        let denied = Task { await settings.noteNotificationPermission(.denied) }
        await held.untilSaves(2)
        let toggle = Task { await settings.setTypingRequested(true) }
        try await poll { settings.typingRequested }
        XCTAssertFalse(settings.applyNotificationPermission(.authorized))
        await held.release(1, 2, 3)
        _ = await (denied.value, toggle.value)
        await settings.sendNotificationChange() // queued behind the follow-up

        XCTAssertFalse(settings.typingRequested, "the failed toggle reverts")
        let writes = try await deviceWrites(held)
        // Save 2 is the toggle's own (failed) save; the follow-up after it carries the reverted value.
        XCTAssertEqual(writes.map(\.typingRequested), [false, false, true, false], "only the failed save carried the toggle")
        XCTAssertEqual(writes.last?.notificationsOff, false, "the follow-up sent the reading")
    }

    /// Breaker: a follow-up that saved sends a relay route's queue once, from its own detached flush. Callers'
    /// flushes: the denied write's one. The closing `sendNotificationChange` finds nothing owed and flushes nothing.
    func testAFollowUpThatSavedFlushesOnce() async throws {
        let held = SpyTransport(holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let settings = try linkedSettings(held)
        await held.release(0)
        await settings.noteNotificationPermission(.authorized)
        var flushes = 0
        settings.sendAfterWrite = { flushes += 1 }

        let denied = Task { await settings.noteNotificationPermission(.denied) }
        await held.untilSaves(2)
        XCTAssertFalse(settings.applyNotificationPermission(.authorized))
        await held.release(1, 2)
        await denied.value
        await settings.sendNotificationChange() // queued behind the follow-up; nothing owed, no flush

        let saves = await held.saves.count
        XCTAssertEqual(saves, 3, "the follow-up saved")
        try await poll { flushes == 2 } // the detached flush may land after the closing write returns
        XCTAssertEqual(flushes, 2, "the denied write's flush, then the follow-up's own")
    }

    /// Breaker: a follow-up that skips (the queued toggle's save carried the reading) flushes nothing. Callers'
    /// flushes: the denied write's and the toggle's.
    func testAFollowUpThatSkipsDoesNotFlush() async throws {
        let held = SpyTransport(holdSaves: true)
        addTeardownBlock { await held.releaseAll() }
        let settings = try linkedSettings(held)
        await held.release(0)
        await settings.noteNotificationPermission(.authorized)
        var flushes = 0
        settings.sendAfterWrite = { flushes += 1 }

        let denied = Task { await settings.noteNotificationPermission(.denied) }
        await held.untilSaves(2)
        let toggle = Task { await settings.setTypingRequested(true) }
        try await poll { settings.typingRequested }
        XCTAssertFalse(settings.applyNotificationPermission(.authorized))
        await held.release(1, 2, 3)
        _ = await (denied.value, toggle.value)
        await settings.sendNotificationChange() // queued behind the follow-up; nothing owed, no flush

        let saves = await held.saves.count
        XCTAssertEqual(saves, 3, "the follow-up skipped")
        XCTAssertEqual(flushes, 2, "the denied write's and the toggle's flushes only")
    }

    /// Round 4, fix 2: a save that omits the flag (the reading unknown) drops the per-Mac last-sent value, since
    /// the hub reads the omission as false; a later "denied" is then written, not skipped as equal.
    func testASaveOmittingTheFlagForgetsTheLastSentValue() async throws {
        let spy = SpyTransport()
        let defaults = try makeDefaults()
        let settings = try linkedSettings(spy, defaults: defaults)
        let sentKey = "hub.\(TestHub.acme).device.lastSentNotificationsOff"
        await settings.noteNotificationPermission(.denied)
        XCTAssertEqual(defaults.object(forKey: sentKey) as? Bool, true)

        XCTAssertFalse(settings.applyNotificationPermission(.notDetermined))
        await settings.setTypingRequested(true)
        XCTAssertNil(defaults.object(forKey: sentKey), "the omitted flag leaves no last-sent value")

        await settings.noteNotificationPermission(.denied)
        let writes = try await deviceWrites(spy)
        XCTAssertEqual(writes.map(\.notificationsOff), [true, nil, true], "denied is written again")
        XCTAssertEqual(defaults.object(forKey: sentKey) as? Bool, true)
    }

    /// Round 2, fix 2: a linked session added after a changed reading queues its record at once.
    func testALinkedSessionAddedAfterAReadingWritesTheFlag() async throws {
        let spy = SpyTransport()
        let root = try makeMacsRoot([macLink(TestHub.acme, "Acme Mac")], active: TestHub.acme, transports: [TestHub.acme: spy])
        let session = try XCTUnwrap(root.env.session(TestHub.acme))
        root.env.dropSession(TestHub.acme)
        await root.env.noteNotificationPermission(.denied)
        XCTAssertNotNil(session.deviceSettings.linkedDevice, "the session is linked")
        root.env.add(session)
        await spy.untilSaves(1)
        let count = await spy.saves.count
        XCTAssertEqual(count, 1, "one write carries the new flag")
        XCTAssertEqual(session.deviceSettings.notificationsOff, true)
    }

    /// Round 2, fix 4: two linked Macs through the environment; the second saves the latest reading while the
    /// first Mac's save is held.
    func testASecondMacSavesWhileTheFirstMacsSaveIsHeld() async throws {
        let heldA = SpyTransport(holdSaves: true)
        addTeardownBlock { await heldA.releaseAll() }
        let spyB = SpyTransport()
        let root = try makeMacsRoot(
            [macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac")], active: TestHub.acme,
            transports: [TestHub.acme: heldA, TestHub.home: spyB]
        )
        let reading = Task { await root.env.noteNotificationPermission(.denied) }
        await heldA.untilSaves(1)
        await spyB.untilSaves(1)
        let savesB = await spyB.saves.count
        XCTAssertEqual(savesB, 1, "the second Mac did not wait on the first")
        XCTAssertEqual(root.env.session(TestHub.home)?.deviceSettings.notificationsOff, true)
        await heldA.release(0)
        await reading.value
        XCTAssertEqual(root.env.session(TestHub.acme)?.deviceSettings.notificationsOff, true)
    }

    /// Round 3: a FRESH session for Mac X, built after another Mac's session persisted a new reading, still owes X
    /// the flag: the sent value is per Mac.
    func testAFreshSessionIsOwedTheFlagAnotherMacsSessionPersisted() async throws {
        let spyX = SpyTransport()
        let root = try makeMacsRoot(
            [macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac")], active: TestHub.acme,
            transports: [TestHub.home: spyX]
        )
        await root.env.noteNotificationPermission(.authorized)
        await spyX.untilSaves(1)
        // The fresh session opens the same files. A record write that fails on a lock held by the old session is
        // tried again only on a return to the foreground, which never comes here.
        await endBeforeReopening(try XCTUnwrap(root.env.session(TestHub.home)))
        root.env.dropSession(TestHub.home)
        await root.env.noteNotificationPermission(.denied)
        let other = try XCTUnwrap(root.env.session(TestHub.acme))
        XCTAssertEqual(other.deviceSettings.notificationsOff, true, "another Mac's session persisted the new reading")

        let row = try XCTUnwrap(try macsRegistry.rows().first { $0.hubID == TestHub.home })
        let fresh = try AppEnvironment.makeSession(for: row, factory: macsFactory, identity: macsIdentity)
        root.env.add(fresh)
        await spyX.untilSaves(2)
        XCTAssertEqual(fresh.deviceSettings.notificationsOff, true)
        let count = await spyX.saves.count
        XCTAssertEqual(count, 2, "the fresh session wrote the new flag once")
    }

    /// The line shows only while notifications are off; its copy is the mockup's.
    func testNotificationsOffBannerShown() async throws {
        XCTAssertEqual(
            WorkAlertsCopy.notificationsOff, "Notifications are off for Watchtower in iOS Settings, so alerts can't show."
        )
        XCTAssertEqual(WorkAlertsCopy.openSettings, "Open Settings")
        let settings = try linkedSettings(SpyTransport())
        XCTAssertFalse(SettingsView.showsNotificationsOffLine(settings))
        await settings.noteNotificationPermission(.denied)
        XCTAssertTrue(SettingsView.showsNotificationsOffLine(settings))
        await settings.noteNotificationPermission(.authorized)
        XCTAssertFalse(SettingsView.showsNotificationsOffLine(settings))
    }

    /// The permission is the phone's: every Mac's settings hear it, read when the app becomes active.
    func testBecomingActiveReadsThePermissionForEveryMac() async throws {
        let root = try makeMacsRoot([macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac")], active: TestHub.acme)
        root.notificationStatus = { .denied }
        root.becameActive()
        await root.notificationNote?.value
        for hubID in [TestHub.acme, TestHub.home] {
            XCTAssertEqual(root.env.session(hubID)?.deviceSettings.notificationsOff, true, hubID)
        }
    }

    /// The spy counts every save call: the in-memory transport collapses
    /// repeated saves of one record name, so it could not see a double write.
    func testTypeIntoSessionsWritesTypingRequestedOnceOnARepeatedToggle() async throws {
        let transport = SpyTransport()
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device

        await settings.setTypingRequested(true)
        await settings.setTypingRequested(true)

        let saves = await transport.saves
        XCTAssertEqual(saves.count, 1, "a repeated toggle to the same value must not write again")
        XCTAssertEqual(saves.first?.count, 1)
        let payloads = try await deviceWrites(transport)
        let written = try XCTUnwrap(payloads.first)
        XCTAssertTrue(written.typingRequested)
        XCTAssertTrue(written.startSessions)
        XCTAssertEqual(written.deviceID, device.deviceID)
        XCTAssertTrue(settings.typingRequested)
        XCTAssertNil(settings.lastError)
    }

    /// "Answer permission prompts from this phone" (#517): its own request,
    /// off by default, never implied by typing nor implying it.
    func testThePermissionsToggleWritesPermissionsRequested() async throws {
        let transport = SpyTransport()
        let defaults = try makeDefaults()
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme)
        XCTAssertFalse(settings.permissionsRequested, "off by default")
        settings.linkedDevice = device

        await settings.setPermissionsRequested(true)

        let payloads = try await deviceWrites(transport)
        let written = try XCTUnwrap(payloads.first)
        XCTAssertTrue(written.permissionsRequested)
        XCTAssertFalse(written.typingRequested)
        XCTAssertTrue(settings.permissionsRequested)
        XCTAssertNil(settings.lastError)
        XCTAssertTrue(
            DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme).permissionsRequested,
            "the choice must survive a relaunch"
        )
        let allowed = DeviceGrant(
            deviceID: device.deviceID, hubID: "hub", name: device.name, scope: .private, linked: true,
            typingAllowed: false, startSessionsAllowed: true, permissionsAllowed: true
        )
        XCTAssertEqual(SettingsView.permissionsCaption(grant: allowed), "Allowed")
        XCTAssertEqual(SettingsView.permissionsCaption(grant: nil), "Waiting for your tower to confirm")
    }

    /// #1790: while permission answers are off (the default stays off) the
    /// Workbench footer says what that costs; once on, the Mac's answer
    /// replaces the hint.
    func testTheWorkbenchFooterExplainsPermissionAnswersOff() {
        XCTAssertEqual(
            SettingsView.workbenchFooter(typing: false, start: false, permissions: false, grant: nil, host: .mac),
            "Permission prompts stay on the tower: a session that needs your approval waits until you answer there."
        )
        let allowed = DeviceGrant(
            deviceID: "d", hubID: "hub", name: "Phone", scope: .private, linked: true,
            typingAllowed: true, startSessionsAllowed: true, permissionsAllowed: true
        )
        XCTAssertEqual(
            SettingsView.workbenchFooter(typing: true, start: true, permissions: false, grant: allowed, host: .mac),
            "Typing: Allowed\nStarting sessions: Allowed\n" + SettingsView.permissionsOffHint
        )
        XCTAssertEqual(
            SettingsView.workbenchFooter(typing: true, start: false, permissions: true, grant: allowed, host: .mac),
            "Typing: Allowed\nPermission prompts: Allowed"
        )
    }

    /// The permission card's Turn On (#517) runs the phone's permissions
    /// toggle: it writes `permissions_requested`, and the card moves from
    /// "Turn on" to waiting for the Mac, then to Allow once and Deny once
    /// the Mac allowed. (The suite drives no SwiftUI taps: this covers the
    /// action the button runs and what the card does with it.)
    func testTheCardsTurnOnWritesTheRequestAndTheCardFollows() async throws {
        let transport = SpyTransport()
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device
        let now = Date()
        var snapshot = try demoSnapshot(now: now)
        snapshot.permissionRequests = [try mirror(PermissionRequest.self, permissionRequestJSON(7, session: 12))]
        func card(_ grant: DeviceGrant?) throws -> PermissionCardModel {
            try XCTUnwrap(PermissionCardModel.card(
                for: try XCTUnwrap(snapshot.session(12)), in: snapshot,
                access: PermissionAccess(grant: grant, requested: settings.permissionsRequested), now: now
            ))
        }
        XCTAssertEqual(try card(nil).hint, .turnOn)

        await settings.setPermissionsRequested(true)

        let written = try await deviceWrites(transport)
        XCTAssertEqual(written.first?.permissionsRequested, true)
        XCTAssertEqual(try card(nil).hint, .waitingForMac(.mac))
        let allowed = DeviceGrant(
            deviceID: device.deviceID, hubID: "hub", name: device.name, scope: .private, linked: true,
            typingAllowed: false, startSessionsAllowed: true, permissionsAllowed: true
        )
        XCTAssertNil(try card(allowed).hint)
        XCTAssertTrue(try card(allowed).canAnswer)
    }

    func testStartSessionsToggleWritesTheDeviceRecord() async throws {
        let transport = SpyTransport()
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device

        await settings.setStartSessions(false)

        let payloads = try await deviceWrites(transport)
        let written = try XCTUnwrap(payloads.first)
        XCTAssertFalse(written.startSessions)
        XCTAssertFalse(written.typingRequested)
    }

    /// Before linking there is no device record to write: the choice is kept
    /// and the link flow sends it with the link record.
    func testToggleWhileUnlinkedKeepsTheChoiceAndWritesNothing() async throws {
        let transport = SpyTransport()
        let defaults = try makeDefaults()
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme)

        await settings.setTypingRequested(true)

        let saves = await transport.saves
        XCTAssertTrue(saves.isEmpty)
        XCTAssertTrue(settings.typingRequested)
        XCTAssertTrue(
            DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme).typingRequested,
            "the choice must survive a relaunch"
        )
    }

    /// Each Mac has its own `device` record: the Workbench choices are kept
    /// per hub, the new-ask alerts once for the phone.
    func testTheWorkbenchChoicesAreKeptPerHub() async throws {
        let transport = SpyTransport()
        let defaults = try makeDefaults()
        let acme = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme)

        await acme.setTypingRequested(true)
        await acme.setStartSessions(false)
        acme.workAlerts = false

        let home = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.home)
        XCTAssertFalse(home.typingRequested, "another hub keeps its own default")
        XCTAssertTrue(home.startSessions)
        XCTAssertFalse(home.workAlerts, "the alerts choice is the phone's")
        XCTAssertTrue(DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme).typingRequested)
    }

    /// A removed link takes its shared-alert seen list along: a link made again starts with a silent first fetch.
    func testRemovingAHubsChoicesDropsItsSharedAlertSeenList() throws {
        let defaults = try makeDefaults()
        let (acme, home) = (SharedAlertPoster.postedDefaultsKey(hubID: TestHub.acme), SharedAlertPoster.postedDefaultsKey(hubID: TestHub.home))
        defaults.set(["wire-1": "ask-1"], forKey: acme)
        defaults.set(["wire-2": "ask-2"], forKey: home)
        DeviceSettings.removeChoices(of: TestHub.acme, defaults: defaults)
        XCTAssertNil(defaults.object(forKey: acme))
        XCTAssertNotNil(defaults.object(forKey: home), "another hub keeps its own")
    }

    /// The places go with the hub, and a screen that still holds its store writes no new ones.
    func testRemovingAHubRemovesItsPlaces() async throws {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let hubID = DemoSeed.primary.hubID
        env.add(try HubSession(
            transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo, hubID: hubID,
            defaults: defaults, recordingsDirectory: try makeRecordingsDirectory()))
        let root = try AppRoot.demo(env, defaults: defaults)
        let store = try XCTUnwrap(env.session(hubID)?.chats.readingPlaces)
        let other = env.readingPlaces.store(scope: TestHub.home)
        let record = ChatReadingPlaceRecord(item: "m1", hidden: 0, newest: "m2", atEnd: false, savedAt: Date())
        for each in [store, other] { each.keep(record, for: "chat:7") }
        env.setActive(false)
        let (key, otherKey) = (ChatReadingPlaceStore.defaultsKey(scope: hubID), ChatReadingPlaceStore.defaultsKey(scope: TestHub.home))
        XCTAssertNotNil(defaults.object(forKey: key))

        _ = await root.removeHub(hubID, keepRecordings: true, farewell: nil)
        XCTAssertNil(defaults.object(forKey: key))
        store.keep(record, for: "chat:8")
        store.flush()
        XCTAssertNil(defaults.object(forKey: key), "the old store writes nothing more")
        XCTAssertNotNil(defaults.object(forKey: otherKey), "another hub keeps its own")

        // A hub whose store was never made in this launch.
        DeviceSettings.removeChoices(of: TestHub.home, defaults: defaults)
        XCTAssertNil(defaults.object(forKey: otherKey))
    }

    /// A choice made while unlinked goes to the first hub with no value of
    /// its own once its link completes; a hub's own value wins, and either
    /// way the unlinked choice is used up. Ruling 5: a hub's settings read
    /// it before then (the link record carries it) without using it up.
    func testAHubAdoptsTheUnlinkedChoicesUnlessItHasItsOwn() async throws {
        let transport = SpyTransport()
        let defaults = try makeDefaults()
        let unlinked = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: DeviceSettings.unlinkedHubID)
        await unlinked.setTypingRequested(true)
        await unlinked.setStartSessions(false)
        let own = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.home)
        await own.setTypingRequested(false)

        let home = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.home)
        XCTAssertFalse(home.typingRequested, "the hub's own value wins")
        XCTAssertFalse(home.startSessions, "a key it never had comes from the unlinked choice")
        let candidate = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.studio)
        XCTAssertTrue(candidate.typingRequested, "read by every hub until a link completes")
        XCTAssertNotNil(defaults.object(forKey: "hub.unlinked.device.startSessions"), "reading uses nothing up")

        home.adoptUnlinkedChoices()
        XCTAssertEqual(defaults.object(forKey: "hub.\(TestHub.home).device.startSessions") as? Bool, false, "the hub's own now")
        XCTAssertEqual(defaults.object(forKey: "hub.\(TestHub.home).device.typingRequested") as? Bool, false)

        let acme = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme)
        XCTAssertFalse(acme.typingRequested, "used up by the first hub: defaults again")
        XCTAssertTrue(acme.startSessions)
        let again = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: DeviceSettings.unlinkedHubID)
        XCTAssertFalse(again.typingRequested)
        XCTAssertTrue(again.startSessions)
    }

    /// A failed write leaves the toggle where it was and says why.
    func testFailedWriteRevertsTheToggle() async throws {
        let transport = SpyTransport(failingSaves: [0])
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device

        await settings.setTypingRequested(true)

        XCTAssertFalse(settings.typingRequested)
        XCTAssertNotNil(settings.lastError)
        XCTAssertEqual(settings.typingError, settings.lastError)
    }

    /// Board #515: the session screen's Turn On shows only a typing failure,
    /// never the start-sessions one.
    func testAStartSessionsFailureIsNotATypingError() async throws {
        let transport = SpyTransport(failingSaves: [0])
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device

        await settings.setStartSessions(false)

        XCTAssertNotNil(settings.lastError)
        XCTAssertNil(settings.typingError)
    }

    /// #517: a failed permission-prompt write is the card's error alone,
    /// never the typing one, and the reverse.
    func testAPermissionsFailureIsItsOwnError() async throws {
        let transport = SpyTransport(failingSaves: [0, 1])
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device

        await settings.setPermissionsRequested(true)

        XCTAssertFalse(settings.permissionsRequested, "the toggle went back")
        XCTAssertNotNil(settings.permissionsError)
        XCTAssertEqual(settings.permissionsError, settings.lastError)
        XCTAssertNil(settings.typingError)

        await settings.setTypingRequested(true)
        XCTAssertNotNil(settings.typingError)
        XCTAssertNil(settings.permissionsError)
    }

    /// Two quick toggles: the writes never overlap, run in toggle order, and
    /// the first one's failure reverts only its own change before the second
    /// write reads the choices.
    func testQuickTogglesWriteOneAtATimeAndAFailedFirstWriteCannotOverwriteTheSecond() async throws {
        let transport = SpyTransport(failingSaves: [0], holdSaves: true)
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device
        addTeardownBlock { await transport.releaseAll() }

        let first = Task { await settings.setTypingRequested(true) }
        // The second toggle comes while the first write is held in flight.
        try await pollSaves(transport, 1)
        let second = Task { await settings.setStartSessions(false) }
        try await poll { !settings.startSessions }
        let held = await transport.saves.count
        XCTAssertEqual(held, 1, "the second write waits behind the first")
        await transport.release(0)
        await first.value
        try await pollSaves(transport, 2)
        await transport.release(1)
        await second.value

        let maxInFlight = await transport.maxInFlight
        XCTAssertEqual(maxInFlight, 1, "device-record writes must not overlap")
        let payloads = try await deviceWrites(transport)
        XCTAssertEqual(payloads.map(\.typingRequested), [true, false], "the second write sends the reverted typing choice")
        XCTAssertEqual(payloads.map(\.startSessions), [true, false])
        XCTAssertFalse(settings.typingRequested, "the failed typing write is reverted")
        XCTAssertFalse(settings.startSessions, "the second toggle keeps its value")
    }

    /// A-T11 N3: the newest toggle of a setting wins. On, off, on, the last
    /// two queued behind the first write: that write's failure must not
    /// revert the third toggle (the value matches it again, ABA).
    func testAFailedWriteNeverRevertsANewerToggleOfTheSameSetting() async throws {
        let transport = SpyTransport(failingSaves: [0], holdSaves: true)
        let defaults = try makeDefaults()
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme)
        settings.linkedDevice = device
        // Released on every path, so a failing assertion leaks no waiter.
        addTeardownBlock { await transport.releaseAll() }

        let first = Task { await settings.setTypingRequested(true) }
        try await pollSaves(transport, 1)
        let second = Task { await settings.setTypingRequested(false) }
        try await poll { !settings.typingRequested }
        let third = Task { await settings.setTypingRequested(true) }
        try await poll { settings.typingRequested }

        await transport.release(0, 1, 2)
        _ = await (first.value, second.value, third.value)
        XCTAssertTrue(settings.typingRequested, "the newest toggle keeps its value")
        let payloads = try await deviceWrites(transport)
        XCTAssertEqual(payloads.map(\.typingRequested), [true, true, true], "no write sends the stale revert")
        XCTAssertTrue(DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: defaults, hubID: TestHub.acme).typingRequested)
    }

    /// A-T11 N3: a reverted toggle says why until that setting saves, even
    /// when the other setting's write succeeds right behind it.
    func testARevertedToggleKeepsItsErrorUntilThatSettingSaves() async throws {
        let transport = SpyTransport(failingSaves: [0], holdSaves: true)
        let settings = DeviceSettings(transport: try TestPhone.transport(over: transport), defaults: try makeDefaults(), hubID: TestHub.acme)
        settings.linkedDevice = device
        addTeardownBlock { await transport.releaseAll() }

        let first = Task { await settings.setTypingRequested(true) }
        try await pollSaves(transport, 1)
        let second = Task { await settings.setStartSessions(false) }
        try await poll { !settings.startSessions }
        await transport.release(0, 1)
        _ = await (first.value, second.value)
        XCTAssertFalse(settings.typingRequested, "the failed typing write is reverted")
        XCTAssertFalse(settings.startSessions)
        XCTAssertNotNil(settings.lastError, "the start-sessions save must not hide why typing went back")

        await transport.release(2)
        await settings.setTypingRequested(true)
        XCTAssertNil(settings.lastError, "a typing save clears it")
    }

    /// The `device` records the phone sealed into the spy, in save order, each opened by the test hub (the
    /// in-memory transport keeps one version per name, so each is opened on its own).
    private func deviceWrites(_ spy: SpyTransport) async throws -> [DevicePayload] {
        var payloads: [DevicePayload] = []
        for record in await spy.saves.flatMap({ $0 }) {
            let mac = InMemoryCloudTransport()
            try await mac.save([record])
            let opened = try await TestPhone.hub(over: mac).changes(in: .relay, since: nil).changed
            XCTAssertEqual(opened.count, 1, "the hub opens every device write")
            payloads += try opened
                .filter { $0.kind == RelayRecordKind.device.rawValue }
                .map { try RelayCoder.makeDecoder().decode(DevicePayload.self, from: $0.payload) }
        }
        return payloads
    }

    /// The environment's toggles go through the secure transport: the Mac gets this device's sealed `device`
    /// record (the hub drops a plaintext one), its payload naming this device.
    func testAToggleWritesASealedDeviceRecordForThisDevice() async throws {
        let transport = InMemoryCloudTransport()
        let linked = LinkedDevice(
            deviceID: TestPhone.deviceID(), name: device.name, model: device.model, appVersion: device.appVersion,
            scope: .private, userRecordName: device.userRecordName
        )
        let env = try HubSession(
            transport: transport,
            replicaPath: try makeReplicaPath(),
            backend: .live,
            hubID: TestE2E.hubID.uuidString,
            linkedDevice: linked,
            keys: try TestPhone.keys(),
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory()
        )
        addTeardownBlock { @MainActor in env.stop() }

        await env.deviceSettings.setStartSessions(false)

        XCTAssertNil(env.deviceSettings.lastError)
        let raw = try await transport.changes(in: .relay, since: nil).changed
        XCTAssertFalse(raw.isEmpty)
        XCTAssertTrue(raw.allSatisfy { $0.kind == WireKind.envelope }, "nothing goes out in the clear")
        let opened = try await TestPhone.hub(over: transport)
            .changes(in: .relay, since: nil)
            .changed
            .filter { $0.kind == RelayRecordKind.device.rawValue }
            .map { try RelayCoder.makeDecoder().decode(DevicePayload.self, from: $0.payload) }
        XCTAssertEqual(opened.map(\.startSessions), [false])
        XCTAssertEqual(opened.map(\.deviceID), [TestE2E.deviceID.uuidString], "the payload names this device (the sender)")
    }

    // MARK: - Newer format

    /// An envelope of a newer format than this build reads is kept unread and Settings asks for an update.
    func testANewerFormatShowsTheUpdateRow() async throws {
        let store = try makePoolStore()
        let model = SettingsViewModel()
        model.start(store: store, deviceID: nil)
        try await poll { model.formatNotice == nil && model.snapshot.queuedCount == 0 }
        XCTAssertNil(model.formatNotice, "no notice while every record reads")

        let scratch = InMemoryCloudTransport()
        let now = Date()
        try await TestPhone.hub(over: scratch).save([CloudRecordFactory.record(
            for: SliceRecord(kind: .workbench, id: "1", modifiedAt: now, payload: Data("{}".utf8)))])
        let changed = try await scratch.changes(in: .data, since: nil).changed
        let sealed = try XCTUnwrap(changed.first)
        var newer = sealed.payload
        newer[newer.startIndex + 3] &+= 1 // the envelope's `ver` byte, after the "WTE" magic
        let transport = InMemoryCloudTransport()
        try await transport.save([CloudRecord(
            recordName: sealed.recordName, zone: .data, kind: sealed.kind, modifiedAt: now, payload: newer)])
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        model.refreshFormatNotice()
        XCTAssertEqual(model.formatNotice, "Update Watchtower on this iPhone: your tower uses a newer format.")
        XCTAssertEqual(store.newerFormatCount(), 1)
    }

    /// Waits until the spy has seen `count` save calls (no wall-clock cap).
    private func pollSaves(_ transport: SpyTransport, _ count: Int) async throws {
        await transport.untilSaves(count)
        let seen = await transport.saves.count
        XCTAssertEqual(seen, count, "the spy saw more saves than expected")
    }

    /// Settings reads the hub's grant for this phone.
    func testSnapshotReadsThisDevicesGrant() async throws {
        let store = try makePoolStore(.demo)
        let transport = InMemoryCloudTransport()
        let hub = TestPhone.hub(over: transport, .demo)
        try await DemoSeed.load(into: hub, now: Date())
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()

        let mine = try await store.reader.read { db in
            try SettingsSnapshot.read(from: db, store: store, deviceID: DemoSeed.device.deviceID)
        }
        XCTAssertEqual(mine.grant?.deviceID, DemoSeed.device.deviceID)
        let other = try await store.reader.read { db in
            try SettingsSnapshot.read(from: db, store: store, deviceID: device.deviceID)
        }
        XCTAssertNil(other.grant, "another device's grant must not show")
    }

    // MARK: - Macs (multi-hub F2, spec §5.6)

    private var macsRegistry: HubRegistry!
    private var macsDefaults: UserDefaults!
    private var macsFactory: HubSessionFactory!
    private var macsIdentity: DeviceIdentity!
    private var farewells: [String] = []
    /// The farewell stays in the send queue until the cap: an unlink in flight.
    private var farewellStuck = false

    private func macLink(_ hubID: String, _ macName: String) -> LinkRecord {
        LinkRecord(
            hubID: hubID, macName: macName, scope: .private, ownerName: "_user-acme", userRecordName: "_user-acme",
            nonce: "nonce-\(hubID)", dataShareURL: nil, relayShareURL: nil, deviceID: "device-acme-1",
            linkedAt: Date(timeIntervalSince1970: 1_800_000_000)
        )
    }

    /// A live-kind root over in-memory hubs `links` (the Mac-removed ones in
    /// `frozen`), `active` on screen.
    private func makeMacsRoot(
        _ links: [LinkRecord], active: String, frozen: Set<String> = [], transports: [String: SpyTransport] = [:]
    ) throws -> AppRoot {
        // `.live` sessions read the phone-wide permission from the shared app-group suite: keep it clean around each root.
        let shared = UserDefaults(suiteName: AppEnvironment.appGroupID)
        shared?.removeObject(forKey: "notifications.off")
        addTeardownBlock { shared?.removeObject(forKey: "notifications.off") }
        let base = FileManager.default.temporaryDirectory.appendingPathComponent("settings-macs-\(UUID().uuidString)", isDirectory: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: base) }
        let paths = HubPaths(
            groupDirectory: base.appendingPathComponent("group", isDirectory: true),
            localDirectory: base.appendingPathComponent("local", isDirectory: true),
            recordingsBase: base.appendingPathComponent("phone-recordings", isDirectory: true)
        )
        for directory in [paths.groupDirectory, paths.localDirectory, paths.recordingsBase] {
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        }
        let defaults = try makeDefaults()
        macsDefaults = defaults
        let registry = try HubRegistry(path: paths.registryPath)
        macsRegistry = registry
        for link in links {
            try registry.upsert(link, now: Date())
            if frozen.contains(link.hubID) { try registry.setState(.unlinkedByMac, for: link.hubID) }
        }
        try registry.setActive(active)
        let engine = FakeAudioEngine()
        let clock = FakeClock()
        let factory = HubSessionFactory { _, hubID, route, device in
            try paths.prepare(hubID)
            let session = try HubSession(
                transport: transports[hubID] ?? InMemoryCloudTransport(),
                replicaPath: paths.replicaPath(hubID),
                backend: .live,
                hubID: hubID,
                linkedDevice: device,
                keys: try TestHub.keys(hubID),
                defaults: defaults,
                recordingsDirectory: paths.recordingsDirectory(hubID),
                hold: RecordingHold(directory: paths.holdDirectory),
                route: route
            ) { uploader in
                PhoneRecorderController(
                    uploader: uploader, engine: engine, notificationCenter: NotificationCenter(), now: { clock.now }, tickInterval: nil
                )
            }
            return session
        }
        let identity = DeviceIdentity(deviceID: device.deviceID, name: device.name, model: device.model, appVersion: device.appVersion)
        macsFactory = factory
        macsIdentity = identity
        let env = try AppEnvironment.live(
            registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults
        ) { _ in }
        addTeardownBlock { @MainActor in for hubID in env.order { env.session(hubID)?.stop() } }
        let noSend: @MainActor (HubSession) async -> Void = { _ in }
        return AppRoot(
            env: env, registry: registry, paths: paths, factory: factory, identity: identity, defaults: defaults,
            linking: LinkingViewModel(
                access: FakeLinkAccess(log: LinkEventLog()), store: LinkStore(defaults: defaults), identity: identity,
                keys: try TestE2E.phoneStore()
            ),
            startWork: nil,
            farewellDelivery: AppRoot.FarewellDelivery(
                isPending: { [weak self] _, record in
                    self?.farewells.append(record.recordName)
                    return self?.farewellStuck ?? false
                },
                cap: .seconds(1), pause: .milliseconds(20), send: noSend
            )
        )
    }

    func testReorderingPersistsInTheRegistryAndFollowsOnScreen() throws {
        let root = try makeMacsRoot(
            [macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac"), macLink(TestHub.lab, "Lab Mac")], active: TestHub.acme
        )

        root.linking.moveHub(TestHub.lab, to: 0)

        XCTAssertEqual(try macsRegistry.rows().map(\.hubID), [TestHub.lab, TestHub.acme, TestHub.home])
        XCTAssertEqual(root.env.order, [TestHub.lab, TestHub.acme, TestHub.home])
        XCTAssertEqual(root.linking.links.map(\.hubID), [TestHub.lab, TestHub.acme, TestHub.home])
        XCTAssertEqual(root.env.activeHubID, TestHub.acme, "the tower on screen stays")
    }

    func testUnlinkingAnInactiveMacRemovesOnlyIt() async throws {
        let root = try makeMacsRoot([macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac")], active: TestHub.acme)

        await root.linking.unlink(TestHub.home)

        XCTAssertEqual(try macsRegistry.rows().map(\.hubID), [TestHub.acme])
        XCTAssertEqual(root.env.order, [TestHub.acme])
        XCTAssertEqual(root.env.activeHubID, TestHub.acme)
        XCTAssertEqual(farewells.count, 1, "a linked Mac hears the farewell")
    }

    /// Spec §5.7: the active Mac's unlink from Settings activates the next
    /// Mac in order; the last one returns to onboarding.
    func testUnlinkingTheActiveMacActivatesTheNextAndTheLastShowsOnboarding() async throws {
        let root = try makeMacsRoot([macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac")], active: TestHub.acme)

        await root.linking.unlink(TestHub.acme)

        XCTAssertEqual(root.env.activeHubID, TestHub.home)
        XCTAssertFalse(root.showsOnboarding)

        await root.linking.unlink(TestHub.home)

        XCTAssertNil(root.env.activeHubID)
        XCTAssertTrue(root.showsOnboarding)
    }

    /// A reorder during an unlink in flight does nothing.
    func testReorderingWhileAnUnlinkIsInFlightDoesNothing() async throws {
        let root = try makeMacsRoot(
            [macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac"), macLink(TestHub.lab, "Lab Mac")], active: TestHub.acme
        )
        farewellStuck = true
        let unlinking = Task { await root.linking.unlink(TestHub.lab) }
        for _ in 0 ..< 1000 where !root.linking.isBusy { await Task.yield() }
        XCTAssertTrue(root.linking.isBusy)

        root.linking.moveHub(TestHub.home, to: 0)
        XCTAssertEqual(try macsRegistry.rows().map(\.hubID).filter { $0 != TestHub.lab }, [TestHub.acme, TestHub.home])
        await unlinking.value

        root.linking.moveHub(TestHub.home, to: 0)
        XCTAssertEqual(try macsRegistry.rows().map(\.hubID), [TestHub.home, TestHub.acme], "idle again: the move goes through")
    }

    func testForgettingAFrozenMacRemovesItWithNoFarewell() async throws {
        let root = try makeMacsRoot(
            [macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac")], active: TestHub.acme, frozen: [TestHub.home]
        )

        await root.linking.forget(TestHub.home)

        XCTAssertEqual(try macsRegistry.rows().map(\.hubID), [TestHub.acme])
        XCTAssertTrue(farewells.isEmpty)
    }

    func testTheTogglesReadTheActiveMacsKeysAfterASwitch() async throws {
        let root = try makeMacsRoot([macLink(TestHub.acme, "Acme Mac"), macLink(TestHub.home, "Home Mac")], active: TestHub.acme)
        await root.env.deviceSettings.setTypingRequested(true)

        root.env.activate(TestHub.home)

        XCTAssertFalse(root.env.deviceSettings.typingRequested, "the new Mac has its own choice")
        XCTAssertEqual(macsDefaults.object(forKey: "hub.\(TestHub.acme).device.typingRequested") as? Bool, true)
        XCTAssertNil(macsDefaults.object(forKey: "hub.\(TestHub.home).device.typingRequested"))
    }

    // MARK: - Delete Relay Account (#3349, spec §4.1)

    /// Onboarding Welcome's card (E2): the Towers card while the phone holds a relay key (its Delete row), the Deleted
    /// card with the untold names and **Manage Subscription** after a deletion that unlinked the last Mac (StoreKit's
    /// answer still unknown), and no card for a phone with no key and no deletion.
    func testWelcomeShowsTheRelayCardOnlyWithAnAccountOrADeletion() async throws {
        let bed = AccountBed()
        bed.boundToOrigin = true
        try await bed.register()
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: FakeDeletionTowers([]))
        func card(subscription: StoreKitSubscription = .unknown) throws -> RelayCardModel? {
            let hasIdentity = try bed.relay.hasIdentity()
            return WelcomeView.relayCard(
                MacsView.relayCard(
                    availability: bed.relay.availability, center: center, deletion: deletion, hasIdentity: hasIdentity,
                    subscription: subscription
                ),
                deletion: deletion.state, hasIdentity: hasIdentity
            )
        }
        XCTAssertEqual(try card()?.deleteRow?.title, "Delete Relay Account")

        let last = RelayDeletionMac(relayID: RelayTestMac(seed: 9).deviceID, name: "Work Mac")
        let towers = FakeDeletionTowers([last])
        towers.delivers = []
        let lastMac = bed.makeDeletion(towers: towers)
        await lastMac.start()
        XCTAssertEqual(lastMac.state, .deleted(untold: ["Work Mac"]))
        let deleted = try XCTUnwrap(WelcomeView.relayCard(
            MacsView.relayCard(
                availability: bed.relay.availability, center: center, deletion: lastMac, hasIdentity: false,
                subscription: .unknown
            ),
            deletion: lastMac.state, hasIdentity: false
        ))
        XCTAssertEqual(deleted.line, "Relay account deleted. Work Mac wasn't told — remove this iPhone in Watchtower on that Mac.")
        XCTAssertEqual(deleted.actionTitle, "Manage Subscription")
        XCTAssertNil(deleted.deleteRow)

        lastMac.dismissDeleted()
        XCTAssertFalse(try bed.relay.hasIdentity())
        XCTAssertNil(
            WelcomeView.relayCard(
                MacsView.relayCard(
                    availability: bed.relay.availability, center: center, deletion: lastMac, hasIdentity: false,
                    subscription: .unknown
                ),
                deletion: lastMac.state, hasIdentity: false
            ),
            "no key, no deletion: no card"
        )
    }

    /// No saved Mac opens: the unopened list carries Welcome's Relay card, so Delete Relay Account and the Deleted card
    /// stay reachable.
    func testTheUnopenedListCarriesTheRelayCard() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let defaults = try makeDefaults()
        let root = try AppRoot.demo(AppEnvironment(backend: .inMemoryDemo, defaults: defaults), defaults: defaults)
        let card = try XCTUnwrap(RelayCardModel(
            availability: .available(try RelayOrigin("https://relay.example.com")), phase: .free(ended: false),
            unconfirmedPurchase: false, deletion: .deleted(untold: []), hasIdentity: false, subscription: .inactive
        ))
        let host = HostedStack(UnopenedMacsView(card: card) {}, env: root.env, linking: root.linking)
        defer { host.close() }
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains { $0.contains(RelayAccountDeletionCopy.deleted) }
        }, "the Deleted card under the unopened Macs: \(labels)")
    }

    /// The unopened list over a real deletion (C8): the Deleted card seen there ends once the list itself leaves the
    /// screen, as on Towers. No override: the card is the environment's.
    func testLeavingTheUnopenedListEndsTheDeletedCardSeenThere() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let bed = AccountBed()
        bed.boundToOrigin = true
        try await bed.register()
        let deletion = bed.makeDeletion(towers: FakeDeletionTowers([]))
        await deletion.start()
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults, relay: bed.relay)
        env.relayAccount = bed.makeCenter()
        env.relayDeletion = deletion
        let root = try AppRoot.demo(env, defaults: defaults)
        // The root swaps the unopened list for another screen (a Mac opened), as `AppRoot`'s content does.
        let shown = UnopenedListShown()
        let host = HostedStack(UnopenedListSwap(shown: shown), env: root.env, linking: root.linking)
        defer { host.close() }
        var labels: [String] = []
        XCTAssertTrue(host.pump {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains { $0.contains(RelayAccountDeletionCopy.deleted) } && deletion.deletedSeen
        }, "the Deleted card seen: \(labels)")
        XCTAssertEqual(deletion.state, .deleted(untold: []), "still on screen: the message stays")

        shown.on = false
        XCTAssertTrue(host.pump { deletion.state == .idle }, "the list left: the message ends")
    }

    /// The unopened list with no relay key and no deletion running shows no Relay card (Welcome's rule, M4): no
    /// override, the card is the environment's. Once a key exists the card is there, and adds more than its row.
    func testTheUnopenedListShowsNoCardWithNoKeyAndNoDeletion() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let bed = AccountBed()
        bed.boundToOrigin = true
        let deletion = bed.makeDeletion(towers: FakeDeletionTowers([]))
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults, relay: bed.relay)
        env.relayAccount = bed.makeCenter()
        env.relayDeletion = deletion
        let root = try AppRoot.demo(env, defaults: defaults)
        XCTAssertFalse(try bed.relay.hasIdentity())
        XCTAssertEqual(deletion.state, .idle)

        func labels() -> [String] {
            let host = HostedStack(UnopenedMacsView {}, env: root.env, linking: root.linking)
            defer { host.close() }
            var labels: [String] = []
            _ = host.pump {
                labels = HostedStack.accessibilityLabels(in: host.window)
                return labels.contains("Try Again") && (labels.contains { $0.contains(RelayAccountDeletionCopy.deleteRow) }
                    || (try? bed.relay.hasIdentity()) != true)
            }
            return labels
        }
        let without = labels()
        XCTAssertTrue(without.contains("Try Again"), "the list is on screen: \(without)")
        XCTAssertFalse(without.contains { $0.contains(RelayAccountDeletionCopy.deleteRow) })

        try await bed.register()
        let with = labels()
        let card = Set(with).subtracting(without)
        XCTAssertTrue(card.contains { $0.contains(RelayAccountDeletionCopy.deleteRow) }, "the card with a key: \(with)")
        XCTAssertTrue(
            card.contains { !$0.contains(RelayAccountDeletionCopy.deleteRow) },
            "with no key the whole card was missing, not only its row: \(card)"
        )
    }

    /// The Towers card over the real deletion: the row while the phone holds a key and only a confirmation behind it,
    /// Waiting with **Try Again** on no answer, the press running the deletion again, then the free card with no row and
    /// **Manage Subscription** while StoreKit still reports a subscription.
    func testTheTowersCardFollowsTheDeletionAndTryAgainRunsItAgain() async throws {
        let bed = AccountBed()
        bed.boundToOrigin = true
        try await bed.register()
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: FakeDeletionTowers([]))
        func card(active: Bool = false) throws -> RelayCardModel {
            try XCTUnwrap(MacsView.relayCard(
                availability: bed.relay.availability, center: center, deletion: deletion,
                hasIdentity: try bed.relay.hasIdentity(), subscription: active ? .active : .inactive
            ))
        }
        XCTAssertEqual(try card().deleteRow?.title, "Delete Relay Account")
        var asked = false
        RelaySubscriptionPress.card(.deleteAccount, center: center, deletion: deletion, open: {}, confirmDeletion: { asked = true })
        XCTAssertTrue(asked, "the row asks first")
        XCTAssertEqual(deletion.state, .idle, "nothing runs before the confirmation")

        bed.fake.crash()
        await deletion.start()
        XCTAssertEqual(try card().action, .retryDeletion)
        XCTAssertNil(try card().deleteRow, "Waiting hides the row")

        bed.fake.restart()
        await RelaySubscriptionPress.card(.retryDeletion, center: center, deletion: deletion) {}?.value
        XCTAssertEqual(deletion.state, .deleted(untold: []))
        XCTAssertEqual(try card().line, "Relay account deleted.")
        XCTAssertEqual(try card().cardAction, .openSubscription)
        let billed = try card(active: true)
        XCTAssertEqual(billed.line, "Relay account deleted. Your Apple subscription is still active.")
        XCTAssertNil(billed.deleteRow, "no identity, no account, no row")
        var managed = false
        let manage = { managed = true }
        RelaySubscriptionPress.card(.manageSubscription, center: center, deletion: deletion, open: {}, manage: manage)
        XCTAssertTrue(managed)

        // Buy or Restore ends the Deleted card's message (`dismissDeleted`).
        RelaySubscriptionPress.card(.restore, center: center, deletion: deletion) {}
        XCTAssertEqual(deletion.state, .idle)
        XCTAssertNil(bed.defaults.stringArray(forKey: RelayAccountDeletion.untoldKey))
    }

    /// The shared guard every Buy and Restore goes through (#3349): blocked while the deletion runs or waits, and a press
    /// that may buy ends the Deleted message.
    func testMayBuyBlocksWhileTheDeletionWaitsAndEndsTheDeletedMessage() async throws {
        let bed = AccountBed()
        bed.boundToOrigin = true
        try await bed.register()
        let center = bed.makeCenter()
        let deletion = bed.makeDeletion(towers: FakeDeletionTowers([]))
        XCTAssertTrue(RelaySubscriptionPress.mayBuy(nil))
        XCTAssertTrue(RelaySubscriptionPress.mayBuy(deletion))
        bed.fake.crash()
        await deletion.start()
        XCTAssertFalse(RelaySubscriptionPress.mayBuy(deletion))
        var opened = 0
        XCTAssertNil(RelaySubscriptionPress.card(.restore, center: center, deletion: deletion) { opened += 1 })
        XCTAssertEqual(opened, 0)
        XCTAssertEqual(deletion.state, .waiting)
        bed.fake.restart()
        await deletion.start()
        XCTAssertTrue(RelaySubscriptionPress.mayBuy(deletion))
        XCTAssertEqual(deletion.state, .idle)
    }

    /// D4 across a relaunch: the wipe's flag names the deletion on the row it moved (its stamp) in a new process; the
    /// first paying answer of a later account clears it, and that account's own lapse move reads "your subscription
    /// ended" again.
    func testTheRouteLineSaysTheAccountWasDeletedAcrossARelaunchUntilALaterAccountPaysAndLapses() async throws {
        let first = AccountBed()
        first.boundToOrigin = true
        try await first.register()
        await first.makeDeletion(towers: FakeDeletionTowers([])).start()
        XCTAssertTrue(first.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
        XCTAssertNotNil(first.defaults.object(forKey: RelayAccountDeletion.accountDeletedAtKey))

        let bed = AccountBed(relaunching: first)
        bed.boundToOrigin = true
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: try XCTUnwrap(UserDefaults(suiteName: "w6-\(UUID())")))
        let center = bed.makeCenter()
        env.relayAccount = center
        env.relayDeletion = bed.makeDeletion(towers: FakeDeletionTowers([]))
        var link = macLink(TestHub.acme, "Acme Mac")
        link.switchedBy = RelayAccountDeletion.deletedReason
        func line() -> String? {
            let row = HubRow(
                link: link, flavor: nil, sortOrder: 0, state: .linked, grantMissingSince: nil, lastHeartbeatAt: Date(),
                linkedOn: Date()
            )
            return env.hubListItems([row], now: Date()).first?.transportLine
        }
        XCTAssertEqual(line(), "iCloud · your Relay account was deleted")

        let token = try await bed.register()
        let account = token.uuidString.lowercased()
        try await bed.fake.setEntitlement(accountID: account, state: "active", for: .seconds(30 * 86_400))
        await center.recheck()
        guard case .paying = center.phase else { return XCTFail("\(center.phase)") }
        XCTAssertFalse(bed.defaults.bool(forKey: RelayAccountDeletion.accountDeletedKey))
        XCTAssertNil(bed.defaults.object(forKey: RelayAccountDeletion.accountDeletedAtKey))
        XCTAssertEqual(line(), "iCloud", "a paying phone is told nothing")

        try await bed.fake.setEntitlement(accountID: account, state: "revoked", for: .seconds(86_400))
        await center.recheck()
        XCTAssertEqual(center.phase, .free(ended: true))
        link.switchedBy = TransportFollowerPolicy.lapseReason
        XCTAssertEqual(line(), "iCloud · your subscription ended")
    }
}

/// Whether `UnopenedListSwap` shows the unopened list.
@MainActor @Observable
private final class UnopenedListShown {
    var on = true
}

/// The unopened list, or another screen in its place once `shown` turns off.
private struct UnopenedListSwap: View {
    let shown: UnopenedListShown

    var body: some View {
        if shown.on {
            UnopenedMacsView {}
        } else {
            Text("Another screen")
        }
    }
}

/// Records every `save` call (one entry per call), fails the calls whose
/// index is in `failingSaves`, and tracks how many saves overlap.
private actor SpyTransport: CloudSyncTransport {
    struct Failure: Error {}

    private(set) var saves: [[CloudRecord]] = []
    private(set) var maxInFlight = 0
    private var inFlight = 0
    private let failingSaves: Set<Int>
    /// With `holdSaves`, each save waits for `release(index)` (sticky: a
    /// release before the save arrives lets it straight through).
    private let holdSaves: Bool
    private var released: Set<Int> = []
    private var releaseEverything = false
    private var waiters: [Int: CheckedContinuation<Void, Never>] = [:]
    private var countWaiters: [(count: Int, continuation: CheckedContinuation<Void, Never>)] = []

    /// Returns once `count` save calls arrived.
    func untilSaves(_ count: Int) async {
        if saves.count >= count { return }
        await withCheckedContinuation { countWaiters.append((count, $0)) }
    }

    init(failingSaves: Set<Int> = [], holdSaves: Bool = false) {
        self.failingSaves = failingSaves
        self.holdSaves = holdSaves
    }

    func save(_ records: [CloudRecord]) async throws {
        let index = saves.count
        saves.append(records)
        let reached = countWaiters.filter { $0.count <= saves.count }
        countWaiters.removeAll { $0.count <= saves.count }
        reached.forEach { $0.continuation.resume() }
        inFlight += 1
        maxInFlight = max(maxInFlight, inFlight)
        defer { inFlight -= 1 }
        if holdSaves, !releaseEverything, !released.contains(index) {
            await withCheckedContinuation { waiters[index] = $0 }
        }
        if failingSaves.contains(index) { throw Failure() }
    }

    /// Lets every held save through, now and later (teardown of a test that failed before its own release).
    func releaseAll() {
        releaseEverything = true
        for waiter in waiters.values { waiter.resume() }
        waiters.removeAll()
    }

    func release(_ indexes: Int...) {
        for index in indexes {
            released.insert(index)
            waiters.removeValue(forKey: index)?.resume()
        }
    }

    func delete(recordNames: [String], in zone: CloudZoneID) async throws {}

    func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
        CloudChangeBatch(changed: [], deletedRecordNames: [], newToken: CloudChangeToken(value: 0))
    }
}

/// The test pairing's opener whose secret reads can be locked, as the Keychain is while the phone is locked.
private final class LockingOpener: ReplicaOpening, @unchecked Sendable {
    private let inner: EnvelopeReplicaOpener
    private let lock = NSLock()
    private var isLocked = false
    private var thrown: (any Error)?
    var locked: Bool {
        get { lock.withLock { isLocked } }
        set { lock.withLock { isLocked = newValue } }
    }
    /// Thrown by `open` instead of `locked`'s error when set (a keychain item that cannot be read).
    var failure: (any Error)? {
        get { lock.withLock { thrown } }
        set { lock.withLock { thrown = newValue } }
    }

    init(_ inner: EnvelopeReplicaOpener) { self.inner = inner }

    func verify(wireName: String, envelope: Data) throws -> EnvelopeHeader { try inner.verify(wireName: wireName, envelope: envelope) }
    func fixedName(_ wireName: String) -> (kind: String, plainName: String)? { inner.fixedName(wireName) }

    func open(wireName: String, envelope: Data) throws -> InnerFrame {
        if let failure { throw failure }
        if locked { throw KeyStoreError.locked }
        return try inner.open(wireName: wireName, envelope: envelope)
    }

    func openOwnRelay(wireName: String, envelope: Data) throws -> InnerFrame {
        if locked { throw KeyStoreError.locked }
        return try inner.openOwnRelay(wireName: wireName, envelope: envelope)
    }

    func openKeybox(wireName: String, envelope: Data) throws -> Keybox {
        if locked { throw KeyStoreError.locked }
        return try inner.openKeybox(wireName: wireName, envelope: envelope)
    }
}

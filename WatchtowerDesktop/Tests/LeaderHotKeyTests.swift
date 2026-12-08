import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// A registrar that registers nothing global: `refuse` makes a combo "taken".
@MainActor
private final class FakeRegistrar: HotKeyRegistering {
    final class Registration: HotKeyRegistration {
        let combo: KeyCombo
        let handler: () -> Void
        weak var owner: FakeRegistrar?

        init(combo: KeyCombo, handler: @escaping () -> Void, owner: FakeRegistrar) {
            self.combo = combo
            self.handler = handler
            self.owner = owner
        }

        func unregister() {
            owner?.live.removeAll { $0 === self }
        }
    }

    var refuse: Set<KeyCombo> = []
    private(set) var live: [Registration] = []
    private(set) var attempts: [KeyCombo] = []

    func register(_ combo: KeyCombo, handler: @escaping () -> Void) -> HotKeyRegistration? {
        attempts.append(combo)
        guard !refuse.contains(combo) else { return nil }
        let registration = Registration(combo: combo, handler: handler, owner: self)
        live.append(registration)
        return registration
    }

    func press(_ combo: KeyCombo) {
        live.first { $0.combo == combo }?.handler()
    }
}

@MainActor
private final class FakeLauncher: KeyLauncherPresenting {
    private(set) var shown: [KeyLauncherModel] = []
    private(set) var closes = 0
    var isShown = false

    func show(_ model: KeyLauncherModel, leader: KeyCombo) {
        shown.append(model)
        isShown = true
    }

    func close() {
        closes += 1
        isShown = false
    }
}

/// The leader hotkey through the app's hotkey center (spec §3.2, §6 "Leader" rows).
@MainActor
final class LeaderHotKeyTests: XCTestCase {
    private var defaults: UserDefaults!
    private var suite = ""

    override func setUp() async throws {
        try await super.setUp()
        suite = "LeaderHotKeyTests.\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suite)
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suite)
        defaults = nil
        try await super.tearDown()
    }

    private func controller(_ registrar: FakeRegistrar) -> LeaderHotKeyController {
        let keys = LeaderHotKeyController(
            registrar: registrar,
            sequences: AutomationKeySequences(defaults: defaults, databasePath: "/tmp/acme/watchtower.db"),
            defaults: defaults
        )
        keys.start()
        addTeardownBlock { @MainActor in keys.stop() }
        return keys
    }

    private func keysRowNotice(_ keys: LeaderHotKeyController) -> AutomationKeysRowState.Notice? {
        AutomationKeysRowState.make(sequence: "wr", conflict: nil, recording: false, recorded: "", error: nil,
                                    leader: keys.leaderStatus).notice
    }

    func testRegisterFailureIsShown() throws {
        let registrar = FakeRegistrar()
        registrar.refuse = [.defaultLeader]
        let keys = controller(registrar)
        XCTAssertEqual(keys.leaderStatus, .taken(.defaultLeader))
        XCTAssertEqual(keysRowNotice(keys), .warning("⌥Space is taken by another app — change the leader in Settings"))
        XCTAssertEqual(keys.leaderStatus.settingsNotice, "Taken by another app — record another")

        registrar.refuse = []
        try keys.setLeader(.defaultLeader)
        XCTAssertEqual(keys.leaderStatus, .active(.defaultLeader), "saving the same leader retries it")
        XCTAssertEqual(registrar.attempts, [.defaultLeader, .defaultLeader])
        XCTAssertNil(keysRowNotice(keys))
        XCTAssertNil(keys.leaderStatus.settingsNotice)
    }

    func testLeaderPressOpensLauncherOnce() {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        let row = QuickRunRow(id: 1, name: "Release", group: .personal, kind: .button, asksFirst: false,
                              state: .runnable, lastRun: nil)
        keys.launcherRows = { [KeyLauncherRow(row: row, sequence: "r")] }

        registrar.press(.defaultLeader)
        XCTAssertEqual(launcher.shown.count, 1)
        XCTAssertEqual(launcher.shown.first?.visible.map(\.sequence), ["r"])
        registrar.press(.defaultLeader)
        XCTAssertEqual(launcher.shown.count, 1, "the leader again closes it")
        XCTAssertEqual(launcher.closes, 1)
        XCTAssertFalse(launcher.isShown)
    }

    func testQuickCaptureStillRegistered() {
        let registrar = FakeRegistrar()
        var opened = 0
        let registration = QuickCaptureHotKey.register(on: registrar) { opened += 1 }
        let keys = controller(registrar)
        XCTAssertNotNil(registration)
        XCTAssertEqual(Set(registrar.live.map(\.combo)), [.quickCapture, .defaultLeader], "both through one center")
        registrar.press(.quickCapture)
        XCTAssertEqual(opened, 1, "⌃⌥D opens Quick Capture")
        try? keys.setLeader(nil)
        XCTAssertEqual(registrar.live.map(\.combo), [.quickCapture], "turning the leader off leaves ⌃⌥D alone")
    }

    func testLeaderOffUnregisters() throws {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        try keys.setLeader(nil)
        XCTAssertTrue(registrar.live.isEmpty, "the registration is removed")
        XCTAssertEqual(keys.leaderStatus, .off)
        keys.leaderPressed()
        XCTAssertTrue(launcher.shown.isEmpty, "no launcher without a leader")
        XCTAssertEqual(keysRowNotice(keys), .warning("The leader key is off — turn it on in Settings"))
        XCTAssertNil(keys.leaderStatus.settingsNotice, "the Settings row shows Off")
        XCTAssertNil(keys.leaderStatus.combo)
    }

    /// Another window (or a hand edit) changes the defaults: the leader is registered again.
    func testDefaultsChangeReregisters() throws {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let revision = keys.revision
        let other = AutomationKeySequences(defaults: defaults, databasePath: "/tmp/acme/watchtower.db")
        let custom = KeyCombo(keyCode: 40, modifiers: KeyCombo.control | KeyCombo.option)
        try other.setLeader(custom)
        keys.defaultsChanged()
        XCTAssertEqual(keys.leaderStatus, .active(custom))
        XCTAssertEqual(registrar.live.map(\.combo), [custom])
        XCTAssertGreaterThan(keys.revision, revision)

        let launcher = FakeLauncher()
        keys.launcher = launcher
        keys.launcherRows = {
            other.all().map { id, seq in
                KeyLauncherRow(row: QuickRunRow(id: id, name: "Deploy test", group: .personal, kind: .button,
                                                asksFirst: false, state: .runnable, lastRun: nil), sequence: seq)
            }
        }
        registrar.press(custom)
        XCTAssertEqual(launcher.shown.last?.visible.count, 0)
        let attempts = registrar.attempts.count
        try other.set("dt", for: 5, names: [:])
        keys.defaultsChanged()
        XCTAssertEqual(registrar.attempts.count, attempts, "a sequence change does not re-register the leader")
        XCTAssertEqual(launcher.shown.last?.visible.map(\.sequence), ["dt"], "the open launcher shows the new rows")
    }
}

/// The launcher's window joins the current Space and full-screen apps (spec §6).
@MainActor
final class KeyLauncherPanelTests: XCTestCase {
    func testJoinsAllSpaces() {
        let panel = KeyLauncherPanel()
        XCTAssertTrue(panel.collectionBehavior.contains(.canJoinAllSpaces))
        XCTAssertTrue(panel.collectionBehavior.contains(.fullScreenAuxiliary))
        XCTAssertTrue(panel.canBecomeKey)
        XCTAssertTrue(panel.styleMask.contains(.nonactivatingPanel))
        XCTAssertFalse(panel.isVisible, "never put on screen in a test")
    }
}

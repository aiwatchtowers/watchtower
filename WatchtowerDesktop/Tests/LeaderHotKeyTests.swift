import AppKit
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// A registrar that registers nothing global: `refuse` makes a combo "taken".
@MainActor
final class FakeRegistrar: HotKeyRegistering {
    final class Registration: HotKeyRegistration {
        let combo: KeyCombo
        let exclusive: Bool
        let handler: () -> Void
        weak var owner: FakeRegistrar?
        var isLive = true

        init(combo: KeyCombo, exclusive: Bool, handler: @escaping () -> Void, owner: FakeRegistrar) {
            self.combo = combo
            self.exclusive = exclusive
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
    private var suspensions = 0
    var isSuspended: Bool { suspensions > 0 }

    func register(_ combo: KeyCombo, exclusive: Bool, handler: @escaping () -> Void) -> HotKeyRegistration? {
        attempts.append(combo)
        guard !refuse.contains(combo) else { return nil }
        let registration = Registration(combo: combo, exclusive: exclusive, handler: handler, owner: self)
        live.append(registration)
        return registration
    }

    func suspend() {
        suspensions += 1
        live.forEach { $0.isLive = false }
    }

    /// Re-registers every hotkey; one in `refuse` by then is not live (another app took it meanwhile).
    func resume() {
        suspensions = max(0, suspensions - 1)
        guard suspensions == 0 else { return }
        live.forEach { $0.isLive = !refuse.contains($0.combo) }
    }

    /// A Carbon press: nothing reaches a handler while suspended.
    func press(_ combo: KeyCombo) {
        guard !isSuspended else { return }
        live.first { $0.combo == combo }?.handler()
    }
}

@MainActor
final class FakeLauncher: KeyLauncherPresenting {
    private(set) var shown: [KeyLauncherModel] = []
    private(set) var closes = 0
    var isShown = false
    /// The order of calls, shared with the test's row closures.
    var log: (String) -> Void = { _ in }

    func show(_ model: KeyLauncherModel) {
        log("show")
        shown.append(model)
        isShown = true
    }

    private(set) var rowsChanges = 0

    func rowsChanged() {
        rowsChanges += 1
        log("rowsChanged")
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

    /// The launcher is up (key) with the last rows before any database read,
    /// so keys typed right after the leader reach it; the rows read after
    /// replace them, what was typed kept.
    func testLauncherIsShownBeforeRowsAreRead() {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        var calls: [String] = []
        launcher.log = { calls.append($0) }
        let release = QuickRunRow(id: 1, name: "Release", group: .personal, kind: .button, asksFirst: false,
                                  state: .runnable, lastRun: nil)
        var cached: [KeyLauncherRow] = []
        keys.launcherRows = {
            calls.append("rows")
            return cached
        }
        keys.reloadLauncherRows = {
            calls.append("reload")
            cached = [KeyLauncherRow(row: release, sequence: "r")]
            return nil
        }
        registrar.press(.defaultLeader)
        XCTAssertEqual(calls, ["rows", "show", "reload", "rows", "rowsChanged"])
        XCTAssertEqual(launcher.shown.first?.visible.map(\.sequence), ["r"], "the shown model has the read rows")
    }

    /// The re-read on open may prune (a removed recipe restored), which asks
    /// the open launcher to re-read too: the rows read then still reach the
    /// model on screen, so the restored recipe appears on this open.
    func testRestoredRecipeAppearsOnThisOpen() throws {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        let report = QuickRunRow(id: 5, name: "Report", group: .personal, kind: .button, asksFirst: false,
                                 state: .runnable, lastRun: nil)
        let sequences = keys.sequences
        try sequences.set("dt", for: 5, names: [:])
        sequences.prune(keeping: [5], listed: []) // removed: inactive
        var cached: [QuickRunRow] = []
        keys.launcherRows = { KeyLauncherRow.rows(cached, sequences: sequences.all()) }
        keys.reloadLauncherRows = {
            // The list read prunes first (restored), then quick run's rows are rebuilt.
            sequences.prune(keeping: [5], listed: [5])
            cached = [report]
            return nil
        }
        registrar.press(.defaultLeader)
        XCTAssertEqual(launcher.shown.last?.visible.map(\.sequence), ["dt"], "the model on screen has the restored row")
    }

    /// The leader changes while the launcher is up: the same model shows the new one.
    func testLeaderChangeUpdatesOpenLauncher() throws {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        registrar.press(.defaultLeader)
        XCTAssertEqual(launcher.shown.first?.leader, .defaultLeader)
        let custom = KeyCombo(keyCode: 40, modifiers: KeyCombo.control | KeyCombo.option)
        try AutomationKeySequences(defaults: defaults, databasePath: "/tmp/acme/watchtower.db").setLeader(custom)
        keys.defaultsChanged()
        XCTAssertEqual(launcher.shown.count, 1, "the model on screen is kept")
        XCTAssertEqual(launcher.shown.first?.leader, custom)
    }

    /// The leader changes while the launcher is up to a chord another app
    /// holds: the launcher closes (it would show a chord that does not open it).
    func testTakenLeaderChangeClosesOpenLauncher() throws {
        let registrar = FakeRegistrar()
        let custom = KeyCombo(keyCode: 40, modifiers: KeyCombo.control | KeyCombo.option)
        registrar.refuse = [custom]
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        registrar.press(.defaultLeader)
        XCTAssertTrue(launcher.isShown)
        try AutomationKeySequences(defaults: defaults, databasePath: "/tmp/acme/watchtower.db").setLeader(custom)
        keys.defaultsChanged()
        XCTAssertEqual(keys.leaderStatus, .taken(custom))
        XCTAssertFalse(launcher.isShown, "the launcher closed")
        XCTAssertEqual(launcher.shown.first?.leader, .defaultLeader, "it never showed the taken chord")
    }

    /// A failed read shows its error in the launcher, not "No key sequences yet".
    func testFailedReadShowsError() {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        keys.reloadLauncherRows = { "Could not read automations: disk I/O error" }
        registrar.press(.defaultLeader)
        let model = launcher.shown.first
        XCTAssertEqual(model?.loadError, "Could not read automations: disk I/O error")
        XCTAssertNil(model?.confirm(), "↩ does not open Automations over an error")
    }

    /// D15: a leader press while a start form is up opens no launcher; the
    /// gate brings the form forward ("Finish this form first").
    func testLeaderWhileFormOpenBringsFormForward() {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        var formOpen = true
        var broughtForward = 0
        keys.startFormGate = {
            guard formOpen else { return false }
            broughtForward += 1
            return true
        }
        registrar.press(.defaultLeader)
        XCTAssertTrue(launcher.shown.isEmpty, "the form keeps the keys")
        XCTAssertEqual(broughtForward, 1)

        formOpen = false
        registrar.press(.defaultLeader)
        XCTAssertEqual(launcher.shown.count, 1)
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

    /// The leader asks for an exclusive registration (a chord another app
    /// holds fails and reads as taken); Quick Capture's ⌃⌥D does not.
    func testLeaderIsExclusive() {
        let registrar = FakeRegistrar()
        _ = QuickCaptureHotKey.register(on: registrar) {}
        _ = controller(registrar)
        XCTAssertEqual(registrar.live.first { $0.combo == .defaultLeader }?.exclusive, true)
        XCTAssertEqual(registrar.live.first { $0.combo == .quickCapture }?.exclusive, false)
    }

    /// A write through the real defaults re-registers the leader by itself (the change notification).
    func testDefaultsWriteIsObserved() throws {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let custom = KeyCombo(keyCode: 40, modifiers: KeyCombo.control | KeyCombo.option)
        let json = try String(data: JSONEncoder().encode(custom), encoding: .utf8)
        defaults.set(json, forKey: AutomationKeySequences.leaderKey)
        XCTAssertEqual(keys.leaderStatus, .active(custom))
        XCTAssertEqual(registrar.live.map(\.combo), [custom])
    }

    /// Another process's `defaults write` posts nothing here: the app's
    /// activation re-reads. (A second defaults object stands in for it: its
    /// change notification names that object, not the controller's.)
    func testOutsideChangeIsReadOnActivation() throws {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let outside = try XCTUnwrap(UserDefaults(suiteName: suite))
        outside.set("off", forKey: AutomationKeySequences.leaderKey)
        XCTAssertEqual(keys.leaderStatus, .active(.defaultLeader), "not seen yet")
        NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: nil)
        XCTAssertEqual(keys.leaderStatus, .off)
        XCTAssertTrue(registrar.live.isEmpty)
    }

    /// While a key recorder runs, every hotkey is suspended (the leader and
    /// ⌃⌥D reach the recorder, the launcher cannot open); after it, the
    /// leader is registered again.
    func testRecordingSuspendsHotKeys() {
        let registrar = FakeRegistrar()
        var captured = 0
        _ = QuickCaptureHotKey.register(on: registrar) { captured += 1 }
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        let monitor = LocalKeyRecorderMonitor()
        monitor.begin(windowNumber: 7, keys: keys)
        XCTAssertTrue(registrar.isSuspended)
        registrar.press(.defaultLeader)
        registrar.press(.quickCapture)
        keys.leaderPressed()
        XCTAssertTrue(launcher.shown.isEmpty, "no launcher while recording")
        XCTAssertEqual(captured, 0)

        let attempts = registrar.attempts.count
        monitor.stop()
        XCTAssertFalse(registrar.isSuspended)
        XCTAssertEqual(registrar.attempts.count, attempts, "resume() re-registers it; no second registration")
        XCTAssertEqual(keys.leaderStatus, .active(.defaultLeader))
        registrar.press(.defaultLeader)
        XCTAssertEqual(launcher.shown.count, 1)
    }

    /// The leader's status after a recording comes from the re-registration
    /// `resume()` made: taken meanwhile reads as taken, with no second attempt.
    func testEndRecordingReadsResumeResult() {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        keys.beginRecording()
        registrar.refuse = [.defaultLeader]
        let attempts = registrar.attempts.count
        keys.endRecording()
        XCTAssertEqual(registrar.attempts.count, attempts)
        XCTAssertEqual(keys.leaderStatus, .taken(.defaultLeader))
    }

    /// The default leader is checked like a recorded one: when a menu item
    /// uses ⌥Space it is not registered and the conflict is shown.
    func testDefaultLeaderUsedByMenuIsRefused() {
        let registrar = FakeRegistrar()
        let keys = LeaderHotKeyController(
            registrar: registrar,
            sequences: AutomationKeySequences(defaults: defaults, databasePath: "/tmp/acme/watchtower.db") {
                [.defaultLeader]
            },
            defaults: defaults
        )
        keys.start()
        defer { keys.stop() }
        XCTAssertTrue(registrar.attempts.isEmpty, "not registered")
        XCTAssertEqual(keys.leaderStatus, .refused(.defaultLeader, .reservedLeader))
        XCTAssertEqual(keysRowNotice(keys), .warning("⌥Space is used by Watchtower — change the leader in Settings"))
        XCTAssertEqual(keys.leaderStatus.settingsNotice, "Used by Watchtower — record another")
        XCTAssertTrue(KeyboardShortcutsView.leaderAction(keys.leaderStatus).contains("used by Watchtower"))
    }

    /// A monitor released while recording (its view torn down) resumes the hotkeys.
    func testReleasedMonitorResumes() {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        var monitor: LocalKeyRecorderMonitor? = LocalKeyRecorderMonitor()
        monitor?.begin(windowNumber: 7, keys: keys)
        XCTAssertTrue(registrar.isSuspended)
        monitor = nil
        XCTAssertFalse(registrar.isSuspended)
    }

    /// Released off the main thread, the monitor's cleanup is queued to it (no trap).
    func testReleasedOffMainResumesOnMain() async {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let monitor = LocalKeyRecorderMonitor()
        monitor.begin(windowNumber: 7, keys: keys)
        XCTAssertTrue(registrar.isSuspended)
        nonisolated(unsafe) var box: LocalKeyRecorderMonitor? = monitor
        _ = consume monitor
        await withCheckedContinuation { (done: CheckedContinuation<Void, Never>) in
            DispatchQueue.global().async {
                box = nil
                // FIFO: this runs after the cleanup the release queued.
                DispatchQueue.main.async { done.resume() }
            }
        }
        XCTAssertFalse(registrar.isSuspended)
    }

    /// A keyboard input-source change re-checks the leader: the menu
    /// shortcuts now resolve to other keys.
    func testInputSourceChangeRevalidatesLeader() throws {
        let registrar = FakeRegistrar()
        let center = NotificationCenter()
        var menu: Set<KeyCombo> = []
        let keys = LeaderHotKeyController(
            registrar: registrar,
            sequences: AutomationKeySequences(defaults: defaults, databasePath: "/tmp/acme/watchtower.db") { menu },
            defaults: defaults,
            inputSources: center
        )
        keys.start()
        defer { keys.stop() }
        XCTAssertEqual(keys.leaderStatus, .active(.defaultLeader))
        menu = [.defaultLeader]
        center.post(name: LeaderHotKeyController.inputSourceNotification, object: nil)
        XCTAssertEqual(keys.leaderStatus, .refused(.defaultLeader, .reservedLeader))
        XCTAssertTrue(registrar.live.isEmpty, "unregistered")

        // A saved custom leader a layout switch made clash shows as refused —
        // never swapped for ⌥Space.
        let custom = KeyCombo(keyCode: 40, modifiers: KeyCombo.control | KeyCombo.option) // ⌃⌥K
        menu = []
        try keys.setLeader(custom)
        XCTAssertEqual(keys.leaderStatus, .active(custom))
        menu = [custom]
        let attempts = registrar.attempts.count
        center.post(name: LeaderHotKeyController.inputSourceNotification, object: nil)
        XCTAssertEqual(keys.leaderStatus, .refused(custom, .reservedLeader))
        XCTAssertEqual(registrar.attempts.count, attempts, "nothing registered, ⌥Space neither")
        XCTAssertTrue(registrar.live.isEmpty)
    }

    /// A hand-edited stored leader the rules refuse shows as refused, as saved.
    func testInvalidStoredLeaderIsRefused() {
        defaults.set(#"{"keyCode":0,"modifiers":0}"#, forKey: AutomationKeySequences.leaderKey)
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        XCTAssertEqual(keys.leaderStatus, .refused(KeyCombo(keyCode: 0, modifiers: 0), .leaderNeedsModifier))
        XCTAssertTrue(registrar.attempts.isEmpty)
    }

    /// A prune that only changes which sequences are active (a recipe
    /// removed) rebuilds an open launcher, as a defaults change does.
    func testPruneRebuildsOpenLauncher() throws {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let launcher = FakeLauncher()
        keys.launcher = launcher
        try keys.sequences.set("dt", for: 5, names: [:])
        keys.leaderPressed()
        let revision = keys.revision
        XCTAssertEqual(launcher.shown.count, 1)
        XCTAssertEqual(launcher.shown.first?.visible.map(\.sequence), [])
        let changes = launcher.rowsChanges
        keys.launcherRows = {
            [KeyLauncherRow(row: QuickRunRow(id: 5, name: "Report", group: .personal, kind: .button, asksFirst: false,
                                             state: .runnable, lastRun: nil), sequence: "dt")]
        }
        keys.sequences.prune(keeping: [5], listed: [])
        XCTAssertEqual(launcher.shown.count, 1, "the open model is updated in place")
        XCTAssertEqual(launcher.shown.first?.visible.map(\.sequence), ["dt"])
        XCTAssertEqual(launcher.rowsChanges, changes + 1)
        XCTAssertGreaterThan(keys.revision, revision)
    }

    /// `stop()` drops the callbacks (they hold the recorder's view state);
    /// an interrupt still reaches its callback first.
    func testStopDropsCallbacks() throws {
        final class Owner {}
        let monitor = LocalKeyRecorderMonitor()
        weak var held: Owner?
        do {
            let owner = Owner()
            held = owner
            monitor.onKey = { _ in _ = owner }
            monitor.begin(windowNumber: 7, keys: nil)
            monitor.stop()
        }
        XCTAssertNil(held, "released on stop")

        var interrupted = 0
        monitor.onInterrupt = { interrupted += 1 }
        monitor.begin(windowNumber: 7, keys: nil)
        XCTAssertFalse(monitor.handle(try Self.key(2, window: 8)))
        XCTAssertEqual(interrupted, 1)
    }

    private static func key(_ code: UInt16, window: Int) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: window,
            context: nil, characters: "", charactersIgnoringModifiers: "", isARepeat: false, keyCode: code
        ))
    }

    /// The recorder takes only its own window's keys; a key in another
    /// window ends the recording and goes on to that window.
    func testRecorderTakesOnlyItsWindow() throws {
        let registrar = FakeRegistrar()
        let keys = controller(registrar)
        let monitor = LocalKeyRecorderMonitor()
        var seen: [UInt16] = []
        var interrupted = 0
        monitor.onKey = { seen.append($0.keyCode) }
        monitor.onInterrupt = { interrupted += 1 }
        monitor.begin(windowNumber: 7, keys: keys)
        XCTAssertTrue(monitor.handle(try Self.key(2, window: 7)))
        XCTAssertEqual(seen, [2])
        XCTAssertFalse(monitor.handle(try Self.key(17, window: 8)), "left to the other window")
        XCTAssertEqual(seen, [2])
        XCTAssertEqual(interrupted, 1)
        XCTAssertFalse(monitor.isRunning)
        XCTAssertFalse(registrar.isSuspended, "the hotkeys are back")
        XCTAssertFalse(monitor.handle(try Self.key(2, window: 7)), "ended")
    }

    /// An AppKit key-equivalent character (`NSLeftArrowFunctionKey`…).
    private static func char(_ code: Int) -> String {
        String(utf16CodeUnits: [UInt16(code)], count: 1)
    }

    func testMenuKeyEquivalents() {
        let menu = NSMenu()
        let copy = NSMenuItem(title: "Copy", action: nil, keyEquivalent: "c")
        let redo = NSMenuItem(title: "Redo", action: nil, keyEquivalent: "Z")
        let sub = NSMenuItem(title: "View", action: nil, keyEquivalent: "")
        sub.submenu = NSMenu()
        let column = NSMenuItem(title: "Column", action: nil, keyEquivalent: "0")
        column.keyEquivalentModifierMask = [.command, .option]
        sub.submenu?.addItem(column)
        [copy, redo, sub].forEach(menu.addItem)
        let help = NSMenuItem(title: "Help", action: nil, keyEquivalent: "?")
        let back = NSMenuItem(title: "Back", action: nil, keyEquivalent: Self.char(NSLeftArrowFunctionKey))
        let delete = NSMenuItem(title: "Delete", action: nil, keyEquivalent: Self.char(NSBackspaceCharacter))
        let pageDown = NSMenuItem(title: "Down", action: nil, keyEquivalent: Self.char(NSPageDownFunctionKey))
        [help, back, delete, pageDown].forEach(menu.addItem)
        XCTAssertEqual(MenuKeyEquivalents.combos(menu, layout: KeyboardLayoutMap([:])), [
            KeyCombo(keyCode: 8, modifiers: KeyCombo.command),
            KeyCombo(keyCode: 6, modifiers: KeyCombo.command | KeyCombo.shift),
            KeyCombo(keyCode: 29, modifiers: KeyCombo.command | KeyCombo.option),
            KeyCombo(keyCode: 44, modifiers: KeyCombo.command | KeyCombo.shift), // ⌘? = ⇧⌘/ on US
            KeyCombo(keyCode: 123, modifiers: KeyCombo.command), // ⌘←
            KeyCombo(keyCode: 51, modifiers: KeyCombo.command), // ⌘⌫
            KeyCombo(keyCode: 121, modifiers: KeyCombo.command) // ⌘Page Down
        ])
    }

    /// A menu character resolves on the active layout: on an AZERTY-like map
    /// `a` sits on the US Q key and `?` is ⇧ on the US M key.
    func testMenuKeyEquivalentsFollowTheLayout() throws {
        let azerty = KeyboardLayoutMap([
            "a": [.init(keyCode: 12, shift: false)],
            "q": [.init(keyCode: 0, shift: false)],
            "?": [.init(keyCode: 46, shift: true)]
        ])
        let all = NSMenuItem(title: "Select All", action: nil, keyEquivalent: "a")
        let help = NSMenuItem(title: "Help", action: nil, keyEquivalent: "?")
        XCTAssertEqual(MenuKeyEquivalents.combos(all, layout: azerty), [KeyCombo(keyCode: 12, modifiers: KeyCombo.command)])
        XCTAssertEqual(MenuKeyEquivalents.combos(help, layout: azerty),
                       [KeyCombo(keyCode: 46, modifiers: KeyCombo.command | KeyCombo.shift)])
        let quit = NSMenuItem(title: "Quit", action: nil, keyEquivalent: "Q")
        XCTAssertEqual(MenuKeyEquivalents.combos(quit, layout: azerty),
                       [KeyCombo(keyCode: 0, modifiers: KeyCombo.command | KeyCombo.shift)], "upper case implies ⇧")
    }

    /// Every key typing the character is reserved: `+` is ⇧= and keypad +.
    func testMenuCharacterWithTwoKeys() {
        let layout = KeyboardLayoutMap(["+": [.init(keyCode: 24, shift: true), .init(keyCode: 69, shift: false)]])
        let zoom = NSMenuItem(title: "Zoom In", action: nil, keyEquivalent: "+")
        XCTAssertEqual(MenuKeyEquivalents.combos(zoom, layout: layout), [
            KeyCombo(keyCode: 24, modifiers: KeyCombo.command | KeyCombo.shift),
            KeyCombo(keyCode: 69, modifiers: KeyCombo.command)
        ])
    }

    /// An item with ⌘ resolves on the layout's ⌘ layer (Dvorak – QWERTY ⌘
    /// types `c` on the QWERTY C key with ⌘ held); one without ⌘ on the plain layer.
    func testMenuKeyEquivalentsUseTheCommandLayer() {
        let dvorakQwerty = KeyboardLayoutMap(
            ["c": [.init(keyCode: 34, shift: false)]],
            command: ["c": [.init(keyCode: 8, shift: false)]]
        )
        let copy = NSMenuItem(title: "Copy", action: nil, keyEquivalent: "c")
        XCTAssertEqual(MenuKeyEquivalents.combos(copy, layout: dvorakQwerty), [KeyCombo(keyCode: 8, modifiers: KeyCombo.command)])
        let plainC = NSMenuItem(title: "Center", action: nil, keyEquivalent: "c")
        plainC.keyEquivalentModifierMask = [.control, .option]
        XCTAssertEqual(MenuKeyEquivalents.combos(plainC, layout: dvorakQwerty),
                       [KeyCombo(keyCode: 34, modifiers: KeyCombo.control | KeyCombo.option)])
    }

    func testBuiltinCardShowsKeysWhenRunnableByHand() throws {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("internal/automations/builtin/testdata/show_track_my_threads.json")
        let detail = try JSONDecoder().decode(BuiltinAutomationDetail.self, from: Data(contentsOf: url))
        XCTAssertTrue(detail.runNow)
        XCTAssertTrue(BuiltinAutomationCard.showsKeys(detail))
        XCTAssertFalse(BuiltinAutomationCard.showsKeys(nil), "not before its detail is read")
    }

    func testShortcutsListNotesATakenLeader() {
        XCTAssertFalse(KeyboardShortcutsView.leaderAction(.active(.defaultLeader)).contains("taken"))
        XCTAssertTrue(KeyboardShortcutsView.leaderAction(.taken(.defaultLeader)).contains("taken by another app"))
    }
}

/// A fake Carbon: registrations are recorded, nothing global is touched.
@MainActor
private final class FakeCarbon {
    var dispatch: ((UInt32) -> Bool)?
    private(set) var registered: [UInt32: KeyCombo] = [:]
    private(set) var exclusive: [UInt32: Bool] = [:]
    var refuse: Set<KeyCombo> = []

    var carbon: HotKeyCarbon {
        HotKeyCarbon(
            install: { [weak self] dispatch in
                self?.dispatch = dispatch
                return true
            },
            register: { [weak self] combo, id, exclusive in
                guard let self, !refuse.contains(combo) else { return nil }
                registered[id] = combo
                self.exclusive[id] = exclusive
                return OpaquePointer(bitPattern: Int(id))
            },
            unregister: { [weak self] ref in
                self?.registered[UInt32(Int(bitPattern: UnsafeRawPointer(ref)))] = nil
            }
        )
    }
}

/// The shared Carbon dispatcher, over a fake Carbon.
@MainActor
final class GlobalHotKeyCenterTests: XCTestCase {
    func testRegisterDispatchUnregister() throws {
        let fake = FakeCarbon()
        let center = GlobalHotKeyCenter(carbon: fake.carbon)
        var pressed = 0
        let first = try XCTUnwrap(center.register(.defaultLeader, exclusive: true) { pressed += 1 })
        let id = try XCTUnwrap(fake.registered.first { $0.value == .defaultLeader }?.key)
        XCTAssertEqual(fake.exclusive[id], true)
        XCTAssertTrue(center.dispatch(id))
        XCTAssertEqual(fake.dispatch?(id), true, "the Carbon handler reaches the same dispatch")
        XCTAssertEqual(pressed, 2)
        first.unregister()
        XCTAssertNil(fake.registered[id])
        XCTAssertFalse(center.dispatch(id))
        XCTAssertEqual(pressed, 2)

        _ = center.register(.defaultLeader, exclusive: true) {}
        let again = try XCTUnwrap(fake.registered.first { $0.value == .defaultLeader }?.key)
        XCTAssertNotEqual(again, id, "an id is never reused")
        XCTAssertFalse(center.dispatch(id), "a stale id runs nothing")
    }

    func testRefusedRegistrationIsNil() {
        let fake = FakeCarbon()
        fake.refuse = [.defaultLeader]
        let center = GlobalHotKeyCenter(carbon: fake.carbon)
        XCTAssertNil(center.register(.defaultLeader, exclusive: true) {})
    }

    func testSuspendAndResume() {
        let fake = FakeCarbon()
        let center = GlobalHotKeyCenter(carbon: fake.carbon)
        _ = center.register(.quickCapture, exclusive: false) {}
        center.suspend()
        center.suspend()
        XCTAssertTrue(fake.registered.isEmpty, "nothing reaches Carbon while suspended")
        _ = center.register(.defaultLeader, exclusive: true) {}
        XCTAssertTrue(fake.registered.isEmpty, "registered on resume")
        center.resume()
        XCTAssertTrue(center.isSuspended, "nested")
        center.resume()
        XCTAssertEqual(Set(fake.registered.values), [.quickCapture, .defaultLeader])
    }

    /// A ⌃⌥D press Carbon queued before a recorder started opens nothing
    /// while suspended, nor after a resume that found the combo taken.
    func testDispatchRejectedWhileNotLive() throws {
        let fake = FakeCarbon()
        let center = GlobalHotKeyCenter(carbon: fake.carbon)
        var captured = 0
        let binding = try XCTUnwrap(center.register(.quickCapture, exclusive: false) { captured += 1 })
        let id = try XCTUnwrap(fake.registered.first { $0.value == .quickCapture }?.key)
        center.suspend()
        XCTAssertFalse(binding.isLive)
        XCTAssertEqual(fake.dispatch?(id), false)
        fake.refuse = [.quickCapture]
        center.resume()
        XCTAssertFalse(binding.isLive, "taken meanwhile")
        XCTAssertEqual(fake.dispatch?(id), false)
        XCTAssertEqual(captured, 0)
        fake.refuse = []
        center.suspend()
        center.resume()
        XCTAssertTrue(binding.isLive)
        XCTAssertEqual(fake.dispatch?(id), true)
        XCTAssertEqual(captured, 1)
    }
}

/// The launcher's window joins the current Space and full-screen apps
/// (spec §6), and its keys route to the model.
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

    private func key(_ code: UInt16, flags: NSEvent.ModifierFlags = [], isRepeat: Bool = false) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(
            with: .keyDown, location: .zero, modifierFlags: flags, timestamp: 0, windowNumber: 0,
            context: nil, characters: "", charactersIgnoringModifiers: "", isARepeat: isRepeat, keyCode: code
        ))
    }

    private func model() -> KeyLauncherModel {
        let rows = [("Deploy stage", "ds", Int64(1)), ("Deploy test", "dt", 2)].map { name, seq, id in
            KeyLauncherRow(row: QuickRunRow(id: id, name: name, group: .personal, kind: .button, asksFirst: false,
                                            state: .runnable, lastRun: nil), sequence: seq)
        }
        return KeyLauncherModel(rows: rows)
    }

    func testRoute() throws {
        let model = model()
        typealias Route = KeyLauncherPanelController.KeyRoute
        XCTAssertEqual(KeyLauncherPanelController.route(try key(2), model: model), Route.handled(nil))
        XCTAssertEqual(model.typed, "d")
        XCTAssertEqual(KeyLauncherPanelController.route(try key(17, isRepeat: true), model: model), Route.handled(nil),
                       "a repeat is dropped")
        XCTAssertEqual(model.typed, "d")
        XCTAssertEqual(KeyLauncherPanelController.route(try key(13, flags: .command), model: model), Route.pass,
                       "⌘W goes on to the menus")
        XCTAssertEqual(KeyLauncherPanelController.route(try key(51), model: model), Route.handled(nil))
        XCTAssertEqual(model.typed, "", "⌫")
        _ = KeyLauncherPanelController.route(try key(125), model: model)
        _ = KeyLauncherPanelController.route(try key(125, isRepeat: true), model: model)
        XCTAssertEqual(model.selection, 2, "↓ repeats move")
        XCTAssertEqual(KeyLauncherPanelController.route(try key(36, isRepeat: true), model: model), Route.handled(nil))
        guard case .handled(.activate(let row)) = KeyLauncherPanelController.route(try key(36), model: model) else {
            return XCTFail("↩ activates the selected row")
        }
        XCTAssertEqual(row.id, 2)
        XCTAssertEqual(KeyLauncherPanelController.route(try key(36, flags: .control), model: model), Route.pass,
                       "⌃↩ runs nothing")
        XCTAssertEqual(KeyLauncherPanelController.route(try key(36, flags: .option), model: model), Route.pass)
        XCTAssertEqual(KeyLauncherPanelController.route(try key(125, flags: .option), model: model), Route.pass)
        XCTAssertEqual(KeyLauncherPanelController.route(try key(51, flags: .command), model: model), Route.pass)
        XCTAssertEqual(KeyLauncherPanelController.route(try key(53), model: model), Route.handled(.close), "Esc")
    }
}

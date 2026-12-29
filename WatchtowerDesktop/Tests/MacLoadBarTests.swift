import SwiftUI
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The Mac's load in the bottom bar and its two switches (mac load look spec
/// §5, §7), on real views in a window that is never ordered in.
@MainActor
final class MacLoadBarTests: XCTestCase {
    @MainActor
    private final class FakeDaemon {
        var state: MacLoadState? = MacLoadBarTests.load(cpu: 34)
        private(set) var gets = 0

        func get() async -> MacLoadState? {
            gets += 1
            return state
        }
    }

    nonisolated private static func load(cpu: Double) -> MacLoadState {
        MacLoadState(
            enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: cpu, memUsed: 41 << 30, memTotal: 64 << 30,
            memPressure: "normal", diskFree: 220_000_000_000, diskTotal: 1_000_000_000_000)
    }

    /// An answer, so the charts' loop sleeps a minute and not the 2 s of its
    /// retry: the only sleeper 2 s ahead is the live one.
    nonisolated private static let noPoints = MacLoadHistory(
        enabled: true, start: "2026-12-26T10:00:00Z", end: "2026-12-27T10:00:00Z", stepSeconds: 480, points: [])

    private static func spoken(cpu: Int) -> String { "This Mac's load: CPU \(cpu)%, memory 64%, disk 78% used" }
    private static let dashes = "This Mac's load: CPU –, memory –, disk –"

    private final class StubWindow: NSWindow {
        var shown = true
        override var isVisible: Bool { shown }
        override var occlusionState: NSWindow.OcclusionState { shown ? .visible : [] }
    }

    /// A view in a window that says it is on screen, read as VoiceOver reads it.
    @MainActor
    private final class Host {
        private let window: StubWindow
        private let view: NSView

        init(_ root: some View) {
            view = NSHostingView(rootView: root)
            window = StubWindow(contentRect: NSRect(x: 0, y: 0, width: 1100, height: 200), styleMask: [], backing: .buffered, defer: true)
            window.isReleasedWhenClosed = false
            window.contentView = view
        }

        /// Ends what the views started: `onDisappear` runs when the hosting
        /// view leaves its window (`testAClosedHostEndsItsViews`).
        func close() {
            window.contentView = nil
        }

        func resize(width: CGFloat) {
            window.setContentSize(NSSize(width: width, height: 200))
        }

        var fittingWidth: CGFloat { view.fittingSize.width }

        func show(_ shown: Bool) {
            window.shown = shown
            NotificationCenter.default.post(name: NSWindow.didChangeOcclusionStateNotification, object: window)
        }

        func layout() {
            view.layoutSubtreeIfNeeded()
        }

        /// The first element whose label starts with `prefix`.
        func element(_ prefix: String) -> AnyObject? {
            setAssistiveClient(true)
            defer { setAssistiveClient(false) }
            return search(view.accessibilityChildren()) { ($0.accessibilityLabel?() as String?)?.hasPrefix(prefix) == true }
        }

        /// Whether a text starting with `prefix` is drawn: a text is a value, not a label.
        func shows(_ prefix: String) -> Bool {
            setAssistiveClient(true)
            defer { setAssistiveClient(false) }
            return search(view.accessibilityChildren()) { (Self.value($0) as? String)?.hasPrefix(prefix) == true } != nil
        }

        /// By selector: called on AnyObject, `accessibilityValue` is ambiguous.
        static func value(_ element: AnyObject) -> Any? {
            let value = NSSelectorFromString("accessibilityValue")
            guard element.responds(to: value) else { return nil }
            return element.perform(value)?.takeUnretainedValue()
        }

        /// What VoiceOver says for the bar's group; nil when it is not drawn.
        var group: String? {
            guard let group = element("This Mac's load"), group.accessibilityRole?() == .button else { return nil }
            return group.accessibilityLabel?()
        }

        /// Presses the element as VoiceOver does.
        func press(_ prefix: String) {
            setAssistiveClient(true)
            defer { setAssistiveClient(false) }
            _ = element(prefix)?.accessibilityPerformPress?()
        }

        private func search(_ children: [Any]?, _ matches: (AnyObject) -> Bool) -> AnyObject? {
            for child in (children ?? []).map({ $0 as AnyObject }) {
                if matches(child) { return child }
                if let found = search(child.accessibilityChildren?(), matches) { return found }
            }
            return nil
        }

        /// SwiftUI builds the tree only for an assistive client.
        private func setAssistiveClient(_ isOn: Bool) {
            (NSApplication.shared as AnyObject).accessibilitySetValue?(
                isOn, forAttribute: NSAccessibility.Attribute(rawValue: "AXEnhancedUserInterface"))
        }
    }

    private let clock = TowerTestClock()
    private let daemon = FakeDaemon()
    private lazy var model = MacLoadModel(clock: clock, get: daemon.get) { _ in Self.noPoints }

    /// An empty suite of this test's own.
    private func emptyDefaults() throws -> UserDefaults {
        let name = "MacLoadBarTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: name))
        addTeardownBlock { UserDefaults().removePersistentDomain(forName: name) }
        return defaults
    }

    /// The same with the bar's switch turned on: it ships off.
    private func barOnDefaults() throws -> UserDefaults {
        let defaults = try emptyDefaults()
        defaults.set(true, forKey: "macLoad.showInStatusBar")
        return defaults
    }

    private func host(_ root: some View, _ defaults: UserDefaults) -> Host {
        let host = Host(root.defaultAppStorage(defaults))
        addTeardownBlock { @MainActor in host.close() }
        return host
    }

    /// The app with the load's saved switch in a config file of its own.
    private func app(macLoad: Bool = true) throws -> AppState {
        let path = FileManager.default.temporaryDirectory.appendingPathComponent("watchtower-macload-bar-\(UUID().uuidString).yaml")
        try "mac_load: {enabled: \(macLoad)}".write(to: path, atomically: true, encoding: .utf8)
        addTeardownBlock { try? FileManager.default.removeItem(at: path) }
        let app = AppState.isolated()
        app.sharedConfig = ConfigService(configPath: path.path)
        app.macLoad = model
        app.followMacLoadSwitch(model)
        return app
    }

    /// Lets the views and the model run until `condition` holds: it counts
    /// turns, not time.
    private func until(_ message: String, _ host: Host, line: UInt = #line, _ condition: () -> Bool) async {
        for _ in 0..<2_000 {
            host.layout()
            if condition() { return }
            await Task.yield()
        }
        XCTFail("never: \(message)", line: line)
    }

    /// Enough turns for anything that is going to happen without time moving.
    private func turns(_ host: Host) async {
        for _ in 0..<200 {
            host.layout()
            await Task.yield()
        }
    }

    // MARK: - The bar's switch

    /// The default the app ships with: no group, nobody asks, off in Settings.
    func testTheBarSwitchIsOffByDefault() async throws {
        let defaults = try emptyDefaults()
        XCTAssertNil(defaults.object(forKey: "macLoad.showInStatusBar"))
        let app = try app()
        let bar = host(StatusBarView().environment(app), defaults)
        await until("the bar", bar) { bar.shows("Daemon") }
        await turns(bar)
        XCTAssertNil(bar.group)
        XCTAssertEqual(daemon.gets, 0)
        XCTAssertEqual(clock.sleeperCount, 0)
        let settings = host(VStack { MacLoadSection(config: app.sharedConfig) }, defaults)
        await until("off in Settings", settings) { self.isOn(MacLoadSection.barTitle, settings) == .no }
    }

    func testTheGroupGoesAndComesBackWithTheSwitchWithoutARead() async throws {
        let defaults = try barOnDefaults()
        let shown = MacLoadModel(live: .answered(Self.load(cpu: 34)), clock: clock, get: daemon.get) { _ in Self.noPoints }
        let bar = host(MacLoadBarGroup(model: shown) {}, defaults)
        await until("shown", bar) { bar.group == Self.spoken(cpu: 34) }
        defaults.set(false, forKey: "macLoad.showInStatusBar")
        await until("hidden", bar) { bar.group == nil }
        defaults.set(true, forKey: "macLoad.showInStatusBar")
        await until("back", bar) { bar.group == Self.spoken(cpu: 34) }
        XCTAssertEqual(daemon.gets, 0)
    }

    /// Off, the bar asks for nothing and forgets; on, it reads at once.
    func testTheBarAsksOnlyWhileItsSwitchIsOn() async throws {
        let defaults = try barOnDefaults()
        let bar = host(StatusBarView().environment(try app()), defaults)
        await until("the numbers", bar) { bar.group == Self.spoken(cpu: 34) && clock.hasSleeper(at: .seconds(5)) }
        XCTAssertEqual(daemon.gets, 1)

        defaults.set(false, forKey: "macLoad.showInStatusBar")
        await until("hidden, nobody asks", bar) { bar.group == nil && clock.sleeperCount == 0 }
        clock.advance(by: .seconds(600))
        await turns(bar)
        XCTAssertEqual(daemon.gets, 1)
        XCTAssertEqual(model.barLine?.spoken, Self.dashes, "not the old numbers, and not nothing")

        daemon.state = Self.load(cpu: 12)
        defaults.set(true, forKey: "macLoad.showInStatusBar")
        await until("read at once, no time passed", bar) { bar.group == Self.spoken(cpu: 12) }
        XCTAssertEqual(daemon.gets, 2)
    }

    /// The tab keeps the model reading; the line stays fresh behind the switch.
    func testWithTheTabOpenTheLineStaysFreshWhileTheBarIsOff() async throws {
        let defaults = try barOnDefaults()
        let bar = host(StatusBarView().environment(try app()), defaults)
        model.appear(.tab)
        await until("the numbers", bar) { bar.group == Self.spoken(cpu: 34) && clock.hasSleeper(at: .seconds(2)) }
        defaults.set(false, forKey: "macLoad.showInStatusBar")
        await until("hidden", bar) { bar.group == nil }
        for (read, cpu) in [(1, 41), (2, 42)] {
            await until("a sleep of 2 s", bar) { clock.hasSleeper(at: .seconds(2 * read)) }
            daemon.state = Self.load(cpu: Double(cpu))
            clock.advance(by: .seconds(2))
            await until("read \(read)", bar) { model.barLine?.spoken == Self.spoken(cpu: cpu) }
        }
        defaults.set(true, forKey: "macLoad.showInStatusBar")
        await until("the fresh line", bar) { bar.group == Self.spoken(cpu: 42) }
        model.disappear(.tab)
    }

    // MARK: - The daemon and the window

    /// The group is hidden while the daemon does not measure, but the bar
    /// still asks, so it comes back by itself.
    func testADaemonThatIsOffHidesTheGroupUntilItIsOn() async throws {
        daemon.state = MacLoadState(enabled: false)
        let bar = host(StatusBarView().environment(try app()), try barOnDefaults())
        await until("hidden", bar) { bar.group == nil && clock.hasSleeper(at: .seconds(5)) }
        daemon.state = Self.load(cpu: 34)
        clock.advance(by: .seconds(5))
        await until("back", bar) { bar.group == Self.spoken(cpu: 34) }
    }

    /// Stopped, then started again: the group keeps its place with dashes.
    func testAStoppedDaemonShowsDashesUntilItAnswers() async throws {
        let bar = host(StatusBarView().environment(try app()), try barOnDefaults())
        await until("the numbers", bar) { bar.group == Self.spoken(cpu: 34) && clock.hasSleeper(at: .seconds(5)) }
        daemon.state = nil
        clock.advance(by: .seconds(5))
        await until("no old numbers", bar) { bar.group == Self.dashes && clock.hasSleeper(at: .seconds(10)) }
        daemon.state = Self.load(cpu: 7)
        clock.advance(by: .seconds(5))
        await until("back", bar) { bar.group == Self.spoken(cpu: 7) }
    }

    /// A covered window asks nothing; seen again it starts with dashes.
    func testACoveredWindowAsksNothing() async throws {
        let bar = host(StatusBarView().environment(try app()), try barOnDefaults())
        await until("the numbers", bar) { bar.group == Self.spoken(cpu: 34) && clock.sleeperCount == 1 }
        bar.show(false)
        await until("nobody asks", bar) { clock.sleeperCount == 0 }
        XCTAssertEqual(model.barLine?.spoken, Self.dashes)
        bar.show(true)
        await until("read at once", bar) { daemon.gets == 2 && bar.group == Self.spoken(cpu: 34) }
    }

    /// A window too narrow for the whole bar loses the group and its reads,
    /// not the items that were there before; widened, both are back.
    func testANarrowWindowHidesTheGroupAndAsksNothing() async throws {
        let bar = host(StatusBarView().environment(try app()), try barOnDefaults())
        await until("the numbers", bar) { bar.group == Self.spoken(cpu: 34) && clock.sleeperCount == 1 }
        bar.resize(width: 400)
        await until("hidden, nobody asks", bar) { bar.group == nil && clock.sleeperCount == 0 }
        await turns(bar)
        XCTAssertNil(bar.group, "the dashes do not fit either")
        XCTAssertTrue(bar.shows("Daemon"))
        XCTAssertEqual(daemon.gets, 1)
        bar.resize(width: 1100)
        await until("back", bar) { bar.group == Self.spoken(cpu: 34) }
        XCTAssertEqual(daemon.gets, 2)
    }

    /// The bar neither moves nor flickers when a number changes or goes.
    func testTheGroupIsAsWideForDashesAsForAnyNumber() throws {
        let defaults = try barOnDefaults()
        let widths = [.waiting, .answered(Self.load(cpu: 7)), .answered(Self.load(cpu: 34)), .answered(Self.load(cpu: 100))]
            .map { (live: MacLoadLive) in
                let shown = MacLoadModel(live: live, clock: clock, get: daemon.get) { _ in Self.noPoints }
                return host(MacLoadBarGroup(model: shown) {}.font(.caption), defaults).fittingWidth
            }
        XCTAssertGreaterThan(widths[0], 100, "drawn")
        XCTAssertEqual(Set(widths).count, 1, "\(widths)")
    }

    /// The bar's own 30 s loop ends in `onDisappear`, so a closed host must
    /// run it: no test may leave that loop behind.
    func testAClosedHostEndsItsViews() async throws {
        var appeared = false
        var gone = false
        let probe = host(Color.clear.onAppear { appeared = true }.onDisappear { gone = true }, try emptyDefaults())
        await until("appeared", probe) { appeared }
        probe.close()
        await until("gone", probe) { gone }
    }

    // MARK: - Both switches

    /// The saved switch hides the group too; an unsaved flip changes nothing.
    /// Both changed at once: the group is there only while both are on.
    func testTheGroupNeedsBothSwitches() async throws {
        let defaults = try barOnDefaults()
        let app = try app()
        let bar = host(StatusBarView().environment(app), defaults)
        await until("the numbers", bar) { bar.group == Self.spoken(cpu: 34) && clock.sleeperCount == 1 }
        app.sharedConfig.macLoadEnabled = false
        await turns(bar)
        XCTAssertEqual(bar.group, Self.spoken(cpu: 34), "not saved yet")

        try app.sharedConfig.save()
        await until("saved off", bar) { bar.group == nil && clock.sleeperCount == 0 && model.barLine == nil }
        let asked = daemon.gets

        app.sharedConfig.macLoadEnabled = true
        try app.sharedConfig.save()
        defaults.set(false, forKey: "macLoad.showInStatusBar")
        await turns(bar)
        XCTAssertNil(bar.group, "one on, one off, at once")
        XCTAssertEqual(daemon.gets, asked)

        defaults.set(true, forKey: "macLoad.showInStatusBar")
        await until("both on", bar) { bar.group == Self.spoken(cpu: 34) }
    }

    // MARK: - The click

    func testAPressOpensThisMac() async throws {
        let defaults = try barOnDefaults()
        let app = try app()
        XCTAssertIdentical(app.usageTabDefaults, UserDefaults.standard, "the defaults UsageView reads")
        app.usageTabDefaults = defaults
        let bar = host(StatusBarView().environment(app), defaults)
        await until("shown", bar) { bar.group != nil }
        bar.press("This Mac's load")
        XCTAssertEqual(app.selectedDestination, .usage)
        XCTAssertEqual(defaults.string(forKey: UsageView.selectedTabKey), UsageView.Tab.thisMac.rawValue)
    }

    // MARK: - Settings

    /// `missing` keeps a toggle that is not there from reading as "off".
    private enum Found: Equatable {
        case yes, no, missing

        init(_ value: NSNumber?) {
            guard let value else { self = .missing; return }
            self = value.boolValue ? .yes : .no
        }
    }

    private func isOn(_ title: String, _ host: Host) -> Found {
        Found(host.element(title).flatMap(Host.value) as? NSNumber)
    }

    private func isEnabled(_ title: String, _ host: Host) -> Found {
        guard let toggle = host.element(title), let enabled = toggle.isAccessibilityEnabled?() else { return .missing }
        return enabled ? .yes : .no
    }

    /// Applied at once, with nothing to save; the saved first switch, not its
    /// unsaved flip, decides whether it can be used.
    func testTheSettingsToggleWritesAtOnceAndFollowsTheSavedSwitch() async throws {
        let defaults = try barOnDefaults()
        let config = try app().sharedConfig
        let settings = host(VStack { MacLoadSection(config: config) }, defaults)
        let title = MacLoadSection.barTitle

        await until("on and enabled", settings) {
            self.isOn(title, settings) == .yes && self.isEnabled(title, settings) == .yes
        }
        settings.press(title)
        XCTAssertEqual(defaults.object(forKey: "macLoad.showInStatusBar") as? Bool, false)
        XCTAssertFalse(config.hasUnsavedEdits)

        config.macLoadEnabled = false
        await turns(settings)
        XCTAssertEqual(isEnabled(title, settings), .yes, "not saved yet")
        try config.save()
        await until("disabled", settings) { self.isEnabled(title, settings) == .no }
        config.macLoadEnabled = true
        await turns(settings)
        XCTAssertEqual(isEnabled(title, settings), .no, "not saved yet")
        try config.save()
        await until("enabled", settings) { self.isEnabled(title, settings) == .yes }
        XCTAssertEqual(defaults.object(forKey: "macLoad.showInStatusBar") as? Bool, false, "a Save does not touch it")
    }
}

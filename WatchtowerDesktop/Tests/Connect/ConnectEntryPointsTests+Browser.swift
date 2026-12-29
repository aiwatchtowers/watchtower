import AppKit
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The browser of a connect run on screen (#3904): the real session, a real
/// browser host, and the scripted CLI's calls passed on to that host.
extension ConnectEntryPointsTests {
    private struct Bench {
        let state: AppState
        let session: ConnectAssistantSession
        let run: Int64
        let page: BoundaryFixture
        let center: BrowserPanelCenter
        let panel: BrowserPanelModel
    }

    private static let claude = ConnectHarness(id: "claude", name: "Claude", capability: .browser)
    private static let codex = ConnectHarness(id: "codex", name: "Codex", capability: .browser)

    /// A run under way with its browser, which has no page yet.
    private func bench(_ harness: ConnectHarness = claude, onboarding: Bool = false) async throws -> Bench {
        let state = appState()
        state.needsOnboarding = onboarding
        let ai = ScriptedAIService()
        let runs = FakeConnectBrowserRuns()
        install(ai: ai, in: state, browsers: runs, harness: harness, secretKinds: ["slack_config_token"])
        state.openConnectAssistant(service: "company")
        let session = try XCTUnwrap(state.connectAssistantPanelSession)
        _ = try await startRun(session, ai: ai)
        let run = try XCTUnwrap(runs.registered.last)
        let page = try await BoundaryFixture(connect: run, agent: runs.agent(registered: run))
        addTeardownBlock { @MainActor in page.end() }
        let host = page.host
        host.commands.signinAddress = { URL(string: "http://\($0)/") }
        host.onConnectRunEnded = { runs.close(run: $0) }
        runs.during = { event in
            switch event {
            case .retire(let run): host.retireConnectRun(run)
            case .end(let run): host.endConnectRun(run)
            case .seal(let run): host.sealConnectRun(run)
            case .unseal(let run): host.unsealConnectRun(run)
            case .hosts, .register, .grant: break
            }
        }
        let center = BrowserPanelCenter(host: host)
        state.connectAssistant.browserPanels = center
        return Bench(state: state, session: session, run: run, page: page, center: center,
                     panel: try XCTUnwrap(state.connectBrowserPanel, "the run has a browser"))
    }

    private func openPage(_ bench: Bench) async throws {
        try await bench.page.open(html: "Your apps", at: "/apps")
        await eventually("the browser shows") { bench.panel.isOpen }
    }

    /// The assistant asks for a secret; the call is held until the card goes.
    private func askSecret(_ bench: Bench) async -> Task<ConnectWireResponse, Never> {
        let args = Data(#"{"kind":"slack_config_token","label":"Token"}"#.utf8)
        let held = Task { await bench.session.handle(ConnectWireRequest(id: 1, tool: "request_secret", args: args)) }
        await eventually("the card shows") { bench.session.presentation.card != nil }
        return held
    }

    private func giveUp(_ bench: Bench) async {
        let args = Data(#"{"host":"app.slack.com","reason":"refused"}"#.utf8)
        _ = await bench.session.handle(ConnectWireRequest(id: 2, tool: "browser_give_up", args: args))
    }

    /// The place both windows give the browser: a list stands in for the page under it.
    private func slot(_ bench: Bench) -> some View {
        ConnectBrowserSlot { Text("The list") }.environment(bench.state)
    }

    private func assistant(_ bench: Bench) -> some View {
        ConnectAssistantHost(session: bench.session).environment(bench.state)
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).compactMap { try? $0.string() }
    }

    private func button(_ title: String, in view: some View) throws -> InspectableView<ViewType.Button> {
        try view.inspect().find(ViewType.Button.self) { try $0.labelView().find(ViewType.Text.self).string() == title }
    }

    // MARK: - In place of the list

    func testBrowserTakesTheListsPlaceOnFirstOpen() async throws {
        let bench = try await bench()
        XCTAssertEqual(try texts(slot(bench)), ["The list"], "a run without a page changes nothing")
        try await openPage(bench)
        XCTAssertFalse(try texts(slot(bench)).contains("The list"))
        XCTAssertNoThrow(try slot(bench).inspect().find(BrowserPanelView<EmptyView>.self))

        bench.panel.close()
        try await bench.page.open(html: "Another", at: "/two")
        await eventually("the second page is there") { bench.panel.address?.path() == "/two" }
        XCTAssertEqual(try texts(slot(bench)), ["The list"], "it opens by itself once in a run")
    }

    func testBothWindowsShowTheBrowser() async throws {
        let tab = try await bench()
        try await openPage(tab)
        XCTAssertNoThrow(try ConnectionsTabView().environment(tab.state).inspect().find(BrowserPanelView<EmptyView>.self))

        let step = try await bench(onboarding: true)
        try await openPage(step)
        let onboarding = OnboardingV2View {}.environment(step.state)
        step.state.onboarding.goTo(.purpose)
        XCTAssertThrowsError(try onboarding.inspect().find(BrowserPanelView<EmptyView>.self), "beside the Connect step only")
        step.state.onboarding.goTo(.connect)
        XCTAssertNoThrow(try onboarding.inspect().find(BrowserPanelView<EmptyView>.self))
        XCTAssertThrowsError(try onboarding.inspect().find(OnboardingConnectStepView.self))
    }

    func testHiddenBrowserKeepsTheRun() async throws {
        let bench = try await bench()
        XCTAssertFalse(try buttonTitles(assistant(bench)).contains("Show the browser"), "no page yet")
        try await openPage(bench)
        XCTAssertFalse(try buttonTitles(assistant(bench)).contains("Show the browser"), "it shows")

        try button("Close", in: slot(bench)).tap()
        XCTAssertEqual(try texts(slot(bench)), ["The list"])
        XCTAssertEqual(bench.session.browser, .live(run: bench.run), "the run goes on")
        XCTAssertNotNil(bench.page.host.instance(for: .connect(bench.run)))

        try assistant(bench).inspect().find(button: "Show the browser").tap()
        XCTAssertTrue(bench.panel.isOpen)
        XCTAssertEqual(bench.panel.address?.path(), "/apps", "the page is the same")
    }

    // MARK: - The owner's own step

    func testSecretCardShowsAHiddenBrowser() async throws {
        let bench = try await bench()
        try await openPage(bench)
        bench.panel.close()
        let held = await askSecret(bench)
        await eventually("the browser shows with the card") { bench.panel.isOpen }

        XCTAssertTrue(try texts(slot(bench)).contains("✋ You are using the browser · hidden from Claude"))
        let giveBack = try slot(bench).inspect().find(button: "Give back to Claude")
        XCTAssertTrue(giveBack.isDisabled(), "the wheel returns with the card")

        // Hidden again by the owner, it stays hidden, one click away.
        bench.panel.close()
        XCTAssertTrue(try buttonTitles(assistant(bench)).contains("Show the browser"))
        bench.session.controller?.cancelSecret()
        _ = await held.value
    }

    func testSignInIsNamedInThePanel() async throws {
        let bench = try await bench()
        try await openPage(bench)
        XCTAssertFalse(try texts(assistant(bench)).contains("Waiting for you to sign in"))
        bench.page.proxy.serve(BoundaryFixture.allowed + "/", .html("Sign in"))
        let answer = try await bench.page.command(
            "login_open", ["host": BoundaryFixture.allowed, "ref": "connect:\(bench.run)"])
        XCTAssertNil(answer.error)
        XCTAssertTrue(try texts(assistant(bench)).contains("Waiting for you to sign in"))
    }

    // MARK: - The end

    /// A site refused the sign-in: the browser is the owner's, and both ways out of it close it.
    func testRefusedBrowserIsClosedByTheOwner() async throws {
        for way in ["Close", "Give back to Claude"] {
            let bench = try await bench()
            try await openPage(bench)
            await giveUp(bench)
            XCTAssertTrue(try texts(slot(bench)).contains("✋ You are using the browser · Claude waits"))
            XCTAssertTrue(try texts(assistant(bench)).contains(
                "app.slack.com didn't let Watchtower's browser sign in. "
                    + "I'll tell you each step instead: do them in your own browser."))
            try button(way, in: slot(bench)).tap()
            XCTAssertNil(bench.page.host.instance(for: .connect(bench.run)), way)
            XCTAssertEqual(try texts(slot(bench)), ["The list"], way)
        }
    }

    /// The site sent the first page away and then refused the sign-in: no page ever
    /// opened, and the owner still sees the browser and closes it.
    func testBrowserWithoutAPageStaysReachable() async throws {
        let bench = try await bench()
        bench.page.proxy.serve(BoundaryFixture.allowed + "/apps", .redirect(BoundaryFixture.foreignPage))
        let opened = try await bench.page.command("open", ["url": "http://\(BoundaryFixture.allowed)/apps"])
        XCTAssertNotNil(opened.error)
        try await bench.page.signinSentToForeign()
        XCTAssertFalse(bench.page.instance.facts.hasOpened)
        XCTAssertTrue(try buttonTitles(assistant(bench)).contains("Show the browser"), "he has to sign in there")

        await giveUp(bench)
        try assistant(bench).inspect().find(button: "Show the browser").tap()
        XCTAssertTrue(try texts(slot(bench)).contains { $0.hasPrefix("✋ You are using the browser") })
        try button("Close", in: slot(bench)).tap()
        XCTAssertNil(bench.page.host.instance(for: .connect(bench.run)))
        XCTAssertEqual(try texts(slot(bench)), ["The list"])
    }

    /// The assistant gives up while a secret card waits: ✕ closes the browser, and
    /// the agent gets nothing of it before or after.
    func testRefusedBrowserClosesUnderASecretCard() async throws {
        let bench = try await bench()
        try await openPage(bench)
        let held = await askSecret(bench)
        await giveUp(bench)
        XCTAssertTrue(bench.panel.isSealed && bench.panel.isRetired)
        let read = try await bench.page.command("read", [:])
        XCTAssertNotNil(read.error, "no command reaches a kept browser")

        try button("Close", in: slot(bench)).tap()
        XCTAssertNil(bench.page.host.instance(for: .connect(bench.run)))
        XCTAssertEqual(try texts(slot(bench)), ["The list"])
        let late = try await bench.page.command("read", [:])
        XCTAssertNotNil(late.error)
        XCTAssertNotNil(bench.session.presentation.card, "the card is still his to answer")
        bench.session.controller?.cancelSecret()
        _ = await held.value
    }

    func testPanelModelIsDroppedWhenTheRunEnds() async throws {
        let key = { (bench: Bench) in BrowserKey.connect(bench.run) }
        let open = try await bench()
        try await openPage(open)
        XCTAssertTrue(open.center.existingModel(for: key(open)) === open.panel)
        open.session.cancel()
        XCTAssertEqual(try texts(slot(open)), ["The list"], "the list returns at once")
        await eventually("the panel's model is gone") { open.center.existingModel(for: key(open)) == nil }
        XCTAssertNil(open.center.model(for: key(open)), "a run that is over gets no new one")
    }

    /// The run ends before its helper asked for a browser: nothing closes, and the model goes all the same.
    func testPanelModelIsDroppedWithoutABrowser() async throws {
        let space = try BrowserWorkspace()
        let host = space.host()
        try host.start()
        addTeardownBlock { @MainActor in host.stop() }
        await ending("the host's start") { await host.started() }
        host.registerConnectRun(7, token: "sample-token")
        let center = BrowserPanelCenter(host: host)
        XCTAssertNotNil(center.model(for: .connect(7)))
        host.endConnectRun(7)
        guard center.model(for: .connect(7)) == nil else { return XCTFail("a run that is over gets no panel") }
        await eventually("the panel's model is gone") { center.existingModel(for: .connect(7)) == nil }
    }

    // MARK: - Names and buttons

    func testConnectBrowserHasNoStop() async throws {
        let bench = try await bench()
        try await openPage(bench)
        XCTAssertTrue(try buttonTitles(slot(bench)).contains("Take over"))
        XCTAssertFalse(try buttonTitles(slot(bench)).contains("Stop"))
        bench.panel.takeOver()
        XCTAssertTrue(try buttonTitles(slot(bench)).contains("Give back to Claude"))
        XCTAssertFalse(try buttonTitles(slot(bench)).contains("Stop"))
    }

    func testPanelNamesTheHarness() async throws {
        for harness in [Self.claude, Self.codex] {
            let bench = try await bench(harness)
            try await openPage(bench)
            var seen = try texts(slot(bench))
            XCTAssertTrue(seen.contains("● \(harness.name) is using the browser"), "\(seen)")
            XCTAssertTrue(seen.contains { $0.hasPrefix("\(harness.name) works on: allowed.example.com") }, "\(seen)")
            bench.panel.takeOver()
            seen += try texts(slot(bench))
            XCTAssertTrue(seen.contains("✋ You are using the browser · \(harness.name) waits"))
            XCTAssertTrue(seen.contains("Give back to \(harness.name)"))
            try await bench.page.visitForeign()
            seen += try texts(slot(bench))
            XCTAssertTrue(seen.contains("✋ You are using the browser · hidden from \(harness.name)"))
            try button("Give back to \(harness.name)", in: slot(bench)).tap()
            try await bench.page.assertClosed(agent: harness.name)
            seen += try texts(slot(bench))
            XCTAssertFalse(seen.contains { $0.localizedCaseInsensitiveContains("the agent") }, "\(seen)")
        }
    }

    // MARK: - Start

    func testStartLineNamesTheSitesAndHoldsStart() async throws {
        let state = appState()
        let runs = FakeConnectBrowserRuns()
        runs.holdHosts()
        install(ai: ScriptedAIService(), in: state, browsers: runs)
        state.openConnectAssistant(service: "company")
        let session = try XCTUnwrap(state.connectAssistantPanelSession)
        let view = ConnectAssistantHost(session: session).environment(state)
        session.opened()
        XCTAssertTrue(try view.inspect().find(button: "Start").isDisabled(), "nothing to consent to yet")
        XCTAssertFalse(try view.inspect().find(button: "Set up by hand").isDisabled())
        XCTAssertFalse(try texts(view).contains { $0.hasPrefix("Start lets") })

        await eventually("the sites are asked for") { runs.isHoldingHosts }
        runs.releaseHosts(.success(ConnectStartInfo(hosts: ["one.example.com", "two.example.com"], chrome: false)))
        await session.hostsAnswered()
        XCTAssertFalse(try view.inspect().find(button: "Start").isDisabled())
        XCTAssertTrue(try texts(view).contains(
            "Start lets Claude work on one.example.com and two.example.com in Watchtower's browser."))
    }

    /// The browser did not open, before any turn: the panel says so.
    func testNoticeShowsWithoutATurn() async throws {
        let state = appState()
        let runs = FakeConnectBrowserRuns()
        runs.answerGrants(.failure(FakeConnectBrowserRuns.Refused()))
        let ai = ScriptedAIService()
        install(ai: ai, in: state, browsers: runs)
        state.openConnectAssistant(service: "company")
        let session = try XCTUnwrap(state.connectAssistantPanelSession)
        _ = try await startRun(session, ai: ai)
        let view = ConnectAssistantHost(session: session).environment(state)
        XCTAssertTrue(try texts(view).contains("Couldn't open the browser. I'll tell you each step instead."))
    }

    // MARK: - The onboarding window

    /// The real step in a real window. It lets go of the width when the browser is
    /// hidden, when the owner leaves the step and when onboarding goes.
    func testOnboardingWindowGrowsWhileTheBrowserShows() async throws {
        let bench = try await bench(onboarding: true)
        bench.state.onboarding.goTo(.connect)
        let window = Self.window(width: 1000)
        defer { window.close() }
        let width = OnboardingBrowserWidth(news: NotificationCenter()) { _ in NSRect(x: 0, y: 0, width: 1800, height: 1000) }
        let stage = OnboardingStage()
        window.contentView = NSHostingView(rootView: StagedOnboarding(stage: stage, width: width).environment(bench.state))
        // Tall enough for every step: a taller step would change the height by itself.
        window.setFrame(window.frameRect(forContentRect: NSRect(x: 750, y: 0, width: 1000, height: 960)), display: false)
        let before = window.frame
        func content(is expected: CGFloat) async -> Bool {
            await soon {
                window.contentView?.layoutSubtreeIfNeeded()
                return window.contentRect(forFrameRect: window.frame).width == expected
            }
        }

        try await openPage(bench)
        guard await content(is: 1100) else { return XCTFail("the window did not grow: \(window.frame)") }
        XCTAssertEqual(width.minimum, 1100, "and it cannot be made narrower")
        XCTAssertEqual(window.frame.height, before.height)
        XCTAssertLessThanOrEqual(window.frame.maxX, 1800, "it stays on the screen")

        let ways: [(name: String, leave: () -> Void, comeBack: () -> Void)] = [
            ("hidden", { bench.panel.close() }, { bench.panel.open() }),
            ("another step", { bench.state.onboarding.goTo(.purpose) }, { bench.state.onboarding.goTo(.connect) }),
            ("onboarding goes", { stage.isOn = false }, { stage.isOn = true })
        ]
        for way in ways {
            way.leave()
            guard await content(is: 1000) else { return XCTFail("\(way.name): still \(window.frame)") }
            XCTAssertNil(width.minimum, way.name)
            XCTAssertEqual(window.frame, before, way.name)
            way.comeBack()
            guard await content(is: 1100) else { return XCTFail("\(way.name): did not grow again") }
        }
    }

    /// The app quits with the browser on screen: the frame kept for the next launch is the former one.
    func testQuitKeepsTheFormerFrame() {
        let name = "ConnectBrowserQuitTest"
        let window = Self.window(width: 800)
        window.setFrameAutosaveName(name)
        defer {
            window.setFrameAutosaveName("")
            window.close()
            NSWindow.removeFrame(usingName: name)
        }
        let before = window.frame
        let news = NotificationCenter()
        let width = OnboardingBrowserWidth(news: news) { _ in NSRect(x: 0, y: 0, width: 1800, height: 1000) }
        width.window = window
        width.set(shown: true)
        window.saveFrame(usingName: name)
        news.post(name: NSApplication.willTerminateNotification, object: nil)

        let next = Self.window(width: 500)
        defer { next.close() }
        XCTAssertTrue(next.setFrameUsingName(name))
        XCTAssertEqual(next.frame, before)
    }

    /// Opened on a small screen and dragged to a large one, the window gets the full
    /// width there; without the browser it is as wide as before, where it is now.
    func testOnboardingWidthFollowsTheScreen() {
        let window = Self.window(width: 800)
        defer { window.close() }
        func contentWidth() -> CGFloat { window.contentRect(forFrameRect: window.frame).width }
        let small = NSRect(x: 0, y: 0, width: 1024, height: 700)
        let large = NSRect(x: 1024, y: 0, width: 2000, height: 1000)
        var screen = small
        let news = NotificationCenter()
        let width = OnboardingBrowserWidth(news: news) { _ in screen }
        width.window = window
        width.set(shown: true)
        XCTAssertEqual(width.minimum, 1024)

        func move(to next: NSRect, x: CGFloat) {
            screen = next
            window.setFrameOrigin(NSPoint(x: x, y: window.frame.minY))
            news.post(name: NSWindow.didChangeScreenNotification, object: window)
        }
        move(to: large, x: 1200)
        XCTAssertEqual(width.minimum, 1100)
        XCTAssertEqual(contentWidth(), 1100)
        move(to: small, x: 0)
        XCTAssertEqual(width.minimum, 1024, "it may be made as narrow as the small screen again")
        move(to: large, x: 1300)

        width.set(shown: false)
        XCTAssertEqual(contentWidth(), 800)
        XCTAssertEqual(window.frame.minX, 1300, "the owner moved it")
        move(to: small, x: 0)
        XCTAssertNil(width.minimum, "nothing to keep wide")
        XCTAssertEqual(contentWidth(), 800)
    }

    private static func window(width: CGFloat) -> NSWindow {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: width, height: 600),
                              styleMask: [.titled, .resizable], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        return window
    }

    /// Whether `condition` comes true within the turns of the main actor its causes need.
    private func soon(_ condition: () -> Bool) async -> Bool {
        for _ in 0..<500 {
            if condition() { return true }
            await Task.yield()
        }
        return condition()
    }

    func testOnboardingWindowKeepsWhatTheOwnerDid() {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 600),
                              styleMask: [.titled, .resizable], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        defer { window.close() }
        func contentWidth() -> CGFloat { window.contentRect(forFrameRect: window.frame).width }
        func resize(_ width: CGFloat) {
            var frame = window.frame
            frame.size.width = width
            window.setFrame(frame, display: false)
        }

        let small = OnboardingBrowserWidth { _ in NSRect(x: 0, y: 0, width: 1024, height: 700) }
        small.window = window
        small.set(shown: true)
        XCTAssertEqual(contentWidth(), 1024, "no wider than the screen")
        small.set(shown: false)
        XCTAssertEqual(contentWidth(), 800)

        let wide = OnboardingBrowserWidth { _ in NSRect(x: 0, y: 0, width: 2000, height: 1000) }
        wide.window = window
        wide.set(shown: true)
        resize(1400)
        wide.set(shown: false)
        XCTAssertEqual(contentWidth(), 1400, "the owner chose this width meanwhile")
        wide.set(shown: true)
        XCTAssertEqual(contentWidth(), 1400, "wide enough already")
        wide.set(shown: false)
        XCTAssertEqual(contentWidth(), 1400)
    }
}

@MainActor
@Observable
private final class OnboardingStage {
    var isOn = true
}

/// Onboarding, for as long as the app shows it.
private struct StagedOnboarding: View {
    let stage: OnboardingStage
    let width: OnboardingBrowserWidth

    var body: some View {
        if stage.isOn { OnboardingV2View(onRetry: {}, width: width) } else { Color.clear }
    }
}

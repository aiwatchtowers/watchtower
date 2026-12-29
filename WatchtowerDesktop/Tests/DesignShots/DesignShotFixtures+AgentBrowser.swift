import AppKit
import ChatWire
import WatchtowerChatText
import DesignKit
import SwiftUI
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The agent browser's panel, chip, start page and switches (#3215; mockups
/// docs/design/mockups/webkit-agent-browser/panel.html, states 1–9 and 11) over a real
/// browser on `example.com` / `example.net` pages of the tests' proxy.
///
/// A shot is drawn from the layer tree, where a web view's own content is missing: each
/// page is a snapshot laid into the place of its web view.
@MainActor
enum AgentBrowserShotFixtures {
    private static var browsers: [BoundaryFixture] = []
    private static var chats: [ChatViewModel] = []
    private static var kept: [AnyObject] = []
    private static var poolPaths: [String] = []

    static func cleanUp() {
        chats.forEach { $0.conversation.stop() }
        browsers.forEach { $0.end() }
        poolPaths.forEach(TestDatabase.cleanup(path:))
        (browsers, chats, kept, poolPaths) = ([], [], [], [])
    }

    static let drawer = NSSize(width: 520, height: 560)

    static var shots: [DesignShot] {
        [
            DesignShot(name: "agent-browser-1-agent", prepare: { try await agent() }, size: drawer),
            DesignShot(name: "agent-browser-2-owner", prepare: { try await owner() }, size: drawer),
            DesignShot(name: "agent-browser-3-signin", prepare: { try await signin() }, size: drawer),
            DesignShot(name: "agent-browser-4-workbench-switch", prepare: { try await switches(chats: false) },
                       size: NSSize(width: 640, height: 0)),
            DesignShot(name: "agent-browser-5-start", prepare: { try await start() }, size: drawer),
            DesignShot(name: "agent-browser-6-strip", prepare: { try await strips() }, size: NSSize(width: 760, height: 0)),
            DesignShot(name: "agent-browser-8-blocked", prepare: { try await blocked() }, size: drawer),
            DesignShot(name: "agent-browser-9-chat-inspector", prepare: { try await inspector() }, size: drawer),
            DesignShot(name: "agent-browser-11-chats-switch", prepare: { try await switches(chats: true) },
                       size: NSSize(width: 640, height: 0)),
            // docs/design/mockups/agent-browser-open-page/panel.html, states 2, 3, 4, 6, 8 and 9.
            DesignShot(name: "agent-browser-open-2-foreign", prepare: { try await foreign() }, size: drawer),
            DesignShot(name: "agent-browser-open-3-closed", prepare: { try await closedForeign() }, size: drawer),
            DesignShot(name: "agent-browser-open-4-question", prepare: { try await question(ownerHasWheel: false) },
                       size: drawer),
            DesignShot(name: "agent-browser-open-6-popup", prepare: { try await popup() }, size: drawer),
            DesignShot(name: "agent-browser-open-8-question-waits", prepare: { try await question(ownerHasWheel: true) },
                       size: drawer),
            DesignShot(name: "agent-browser-open-9-script-ran", prepare: { try await scriptRan() }, size: drawer)
        ]
    }

    // MARK: - Beside a session

    private struct Bench {
        let browser: BoundaryFixture
        let vm: WorkbenchesViewModel
        let panel: BrowserPanelModel
        let project: Workbench
    }

    private static func bench(_ domains: [String] = [BoundaryFixture.allowed]) async throws -> Bench {
        let browser = try await BoundaryFixture(domains, placement: unseen())
        browsers.append(browser)
        try browser.space.execute("""
            UPDATE terminal_sessions SET kind = 'claude', agent_session_id = '\(UUID().uuidString)', title = 'Invoices by month'
            WHERE id = \(browser.space.session)
            """)
        try browser.space.execute("UPDATE browser_grants SET cookie_source = 'logins'")
        browser.host.commands.signinAddress = { URL(string: "http://\($0)/") }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: DesignShotFixtures.defaultsSuite))
        let vm = WorkbenchesViewModel(dbPool: browser.space.pool, cli: nil, defaults: defaults)
        let center = BrowserPanelCenter(host: browser.host)
        vm.browserPanels = center
        kept += [vm, center]
        let id = browser.space.workbench
        await vm.loadSessions(projectID: id)
        let project = try await browser.space.pool.read {
            try Workbench.fetchOne($0, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id])
        }
        let panel = try XCTUnwrap(vm.browserPanel(browser.space.session, projectID: id))
        // Nobody sees this session, so its panel does not open by itself.
        panel.open()
        return Bench(browser: browser, vm: vm, panel: panel, project: try XCTUnwrap(project))
    }

    /// Any window is as good as one in sight, and none is made.
    static func unseen() -> BrowserPlacement {
        BrowserPlacement(sight: { _ in .init() }, order: { _, _ in }, hasWindowServer: { false })
    }

    private static func panel(_ bench: Bench) -> AnyView {
        AnyView(BrowserDrawerTabs(vm: bench.vm, browser: bench.panel, hasAsk: false) { EmptyView() }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading))
    }

    private static func agent() async throws -> AnyView {
        let bench = try await bench()
        try await bench.browser.open(html: invoices, at: "/invoices?from=2026-11-01&to=2026-11-30")
        await settle { bench.panel.hasPage && bench.panel.grantLine?.hasSuffix("saved logins") == true }
        let size = try await drawn(panel(bench), bench.browser.view)
        bench.browser.instance.facts.didAct("click e12", at: CGPoint(x: 120, y: 92), in: size)
        return panel(bench)
    }

    private static func owner() async throws -> AnyView {
        let bench = try await bench()
        try await bench.browser.open(html: invoices, at: "/invoices")
        await settle { bench.panel.hasPage }
        bench.panel.takeOver()
        _ = try await drawn(panel(bench), bench.browser.view)
        return panel(bench)
    }

    private static func signin() async throws -> AnyView {
        let bench = try await bench()
        bench.browser.proxy.serve(BoundaryFixture.allowed + "/", .html(signinForm))
        let answer = try await bench.browser.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"])
        XCTAssertNil(answer.error)
        await settle { bench.panel.hasPage && !bench.panel.isLoading }
        let (session, project) = (bench.browser.space.session, bench.project.id)
        _ = try await bench.browser.space.pool.write { try TestDatabase.insertOwnerAsk($0, projectID: project, sessionID: session) }
        await bench.vm.asks.load(projectID: project)
        _ = try await drawn(panel(bench), bench.browser.view)
        return panel(bench)
    }

    /// An address on the Mac, which no browser of Watchtower opens.
    private static func blocked() async throws -> AnyView {
        let bench = try await bench()
        try await bench.browser.open(html: invoices, at: "/invoices")
        XCTAssertTrue(bench.panel.go(to: "http://127.0.0.1/report"))
        await settle { bench.panel.state == .blocked("127.0.0.1") && !bench.panel.isLoading }
        _ = try await drawn(panel(bench), bench.browser.view)
        return panel(bench)
    }

    /// The start page is a web view of the panel's own: its picture lies over it.
    private static func start() async throws -> AnyView {
        let bench = try await bench([])
        let view = panel(bench)
        let frame = try await webFrame(in: view)
        let page = WKWebView(frame: NSRect(origin: .zero, size: frame.size))
        page.loadHTMLString(BrowserStartPage.html(session: "Invoices by month"), baseURL: nil)
        await settle { !page.isLoading }
        let picture = try await PagePicture(of: page)
        return AnyView(view.overlay(alignment: .topLeading) {
            PictureView(picture: picture).frame(width: frame.width, height: frame.height).offset(x: frame.minX, y: frame.minY)
        })
    }

    /// The session's strip with each chip, as the panel is closed or open.
    private static func strips() async throws -> AnyView {
        let closed = try await bench()
        try await closed.browser.open(html: invoices, at: "/invoices")
        await settle { closed.panel.hasPage }
        closed.panel.close()
        let open = try await bench()
        try await open.browser.open(html: invoices, at: "/invoices")
        await settle { open.panel.hasPage }
        let own = try await bench()
        try await own.browser.open(html: invoices, at: "/invoices")
        await settle { own.panel.hasPage }
        own.panel.takeOver()
        let signin = try await bench()
        signin.browser.proxy.serve(BoundaryFixture.allowed + "/", .html(signinForm))
        _ = try await signin.browser.command("login_open", ["host": BoundaryFixture.allowed, "ref": "ask:1"])
        await settle { signin.panel.hasPage }
        return AnyView(
            VStack(alignment: .leading, spacing: Spacing.medium) {
                ForEach(Array([closed, open, own, signin].enumerated()), id: \.offset) { _, bench in
                    WorkbenchSessionStrip(vm: bench.vm, project: bench.project, pane: .session(bench.browser.space.session),
                                          sessionID: bench.browser.space.session, isSplit: false, isExpanded: false)
                }
            }
            .padding(Spacing.medium)
            .detailBackground()
            .environment(AppState(workbenchDefaults: AppState.isolatedDefaults))
        )
    }

    // MARK: - Pages outside the grant, scripts, sign-in windows

    /// The owner on a page of another site, which the agent does not see.
    private static func foreign() async throws -> AnyView {
        let bench = try await bench()
        try await bench.browser.open(html: invoices, at: "/invoices")
        try await bench.browser.visitForeign(signinForm)
        await settle { bench.panel.statusLines.first?.hasSuffix("hidden from the agent") == true && !bench.panel.isLoading }
        _ = try await drawn(panel(bench), bench.browser.view)
        return panel(bench)
    }

    /// The wheel came back on another site: its page was closed.
    private static func closedForeign() async throws -> AnyView {
        let bench = try await bench()
        try await bench.browser.open(html: invoices, at: "/invoices")
        try await bench.browser.visitForeign(signinForm)
        bench.panel.giveBack()
        await settle { bench.panel.state == .closed(host: BoundaryFixture.foreign) && !bench.panel.isLoading }
        _ = try await drawn(panel(bench), bench.browser.view)
        return panel(bench)
    }

    private static let script = """
        [...document.querySelectorAll("tr")]
          .map(r => r.innerText).join("\\n")
        """

    /// A script of the agent's waits for the owner's answer; with his wheel it cannot run.
    private static func question(ownerHasWheel: Bool) async throws -> AnyView {
        let bench = try await bench()
        bench.browser.host.commands.asked = { _ in }
        try await bench.browser.open(html: invoices, at: "/invoices")
        await settle { bench.panel.hasPage }
        let grant = try XCTUnwrap(bench.browser.instance.grant)
        kept.append(bench.browser.instance.ask(script, host: BoundaryFixture.allowed, grantID: grant.id))
        if ownerHasWheel { bench.panel.takeOver() }
        _ = try await drawn(panel(bench), bench.browser.view)
        return panel(bench)
    }

    /// The owner takes over a page that a script of the agent's ran on.
    private static func scriptRan() async throws -> AnyView {
        let bench = try await bench()
        try await bench.browser.open(html: invoices, at: "/invoices")
        let ran = try await bench.browser.command("eval", ["js": "return document.title"])
        XCTAssertNil(ran.error)
        bench.panel.takeOver()
        await settle { bench.panel.statusLines.count == 2 }
        _ = try await drawn(panel(bench), bench.browser.view)
        return panel(bench)
    }

    /// A sign-in window over the page, on another site.
    private static func popup() async throws -> AnyView {
        let bench = try await bench()
        bench.browser.proxy.serve(BoundaryFixture.allowed + "/signin", .html(signinForm))
        try await bench.browser.open(html: signinForm, at: "/signin")
        bench.browser.proxy.serve(BoundaryFixture.foreign + "/in", .html(signinForm))
        bench.panel.takeOver()
        let boundary = try bench.browser.boundary
        let popup = bench.browser.instance.openPopup(bench.browser.view.configuration, boundary: boundary)
        popup.view.load(URLRequest(url: try BoundaryFixture.url(BoundaryFixture.foreignPage)))
        await settle { popup.host == BoundaryFixture.foreign && !popup.view.isLoading }
        _ = try await drawn(panel(bench), bench.browser.view)
        _ = try await drawn(panel(bench), popup.view)
        return panel(bench)
    }

    // MARK: - In the chat

    private static func inspector() async throws -> AnyView {
        let browser = try await BoundaryFixture(chat: true, placement: unseen())
        browsers.append(browser)
        try browser.space.execute("UPDATE browser_grants SET cookie_source = 'none'")
        guard case let .chat(id) = browser.key else { throw BrowserWire.Failure(.failed, "no chat") }
        let chat = ChatViewModel(client: RecordingChatClient(), dbPool: browser.space.pool, provider: .claude, cliRunner: FakeCLIRunner())
        chats.append(chat)
        let center = BrowserPanelCenter(host: browser.host)
        kept.append(center)
        chat.browserPanels = center
        chat.select(conversationID: id)
        chat.openSources(messageID: 1, sources: [
            ChatSource(kind: "web", title: "Invoices", url: "https://example.com/invoices", ref: "web:1")
        ])
        try await browser.open(html: invoices, at: "/invoices")
        await settle { chat.inspectorMode == .browser && chat.browserPanel?.grantLine?.hasSuffix("none") == true }
        let view = AnyView(ChatInspectorContent(chatVM: chat)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .detailBackground())
        _ = try await drawn(view, browser.view)
        return view
    }

    // MARK: - The switches

    private static func switches(chats: Bool) async throws -> AnyView {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        let workbench = try await pool.write { try TestDatabase.insertWorkbench($0) }
        if chats { try await pool.write { try $0.execute(sql: "INSERT INTO agent_browser_settings (id, chats) VALUES (1, 0)") } }
        let refusing = FakeCLIRunner()
        refusing.shouldThrow = ShotRefusal()
        let scope: BrowserSwitchModel.Scope = chats ? .chats : .workbench(workbench)
        let model = BrowserSwitchModel(scope: scope, pool: pool, runner: FakeCLIRunner())
        let failed = BrowserSwitchModel(scope: scope, pool: pool, runner: refusing)
        await model.load()
        await failed.set(chats)
        let title = chats ? ChatBrowserSettingsSection.title : ProjectSetupBrowserSection.title
        let caption = chats ? ChatBrowserSettingsSection.caption : ProjectSetupBrowserSection.caption
        return AnyView(
            VStack(alignment: .leading, spacing: Spacing.large) {
                SettingsSection(title: chats ? "Profile" : "Agent") { BrowserSwitchRow(model: model, title: title, caption: caption) }
                SettingsSection(title: "The write failed") { BrowserSwitchRow(model: failed, title: title, caption: caption) }
            }
            .padding(Spacing.page)
            .detailBackground()
        )
    }

    private struct ShotRefusal: LocalizedError {
        var errorDescription: String? { "database is locked" }
    }

    // MARK: - Pages

    private static let invoices = """
        <!doctype html><title>Invoices</title><meta name="viewport" content="width=device-width">
        <style>body{font:13px -apple-system;margin:18px 20px}h3{font-size:18px;margin:0 0 10px}
        table{width:100%;border-collapse:collapse;margin-top:14px}td{border-bottom:1px solid #ddd;padding:7px 8px}</style>
        <h3>Invoices</h3><button>October</button> <button>November</button> <button>Export</button>
        <table><tr><td>INV-1042<td>Acme<td>1 200.00<tr><td>INV-1043<td>Acme<td>860.00<tr><td>INV-1044<td>Acme<td>2 310.00</table>
        """

    private static let signinForm = """
        <!doctype html><title>Sign in</title><meta name="viewport" content="width=device-width">
        <style>body{font:13px -apple-system}form{max-width:280px;margin:40px auto}
        input,button{display:block;width:100%;height:30px;margin:10px 0}</style>
        <form><h3>Sign in to Acme</h3><input placeholder="Email"><input type="password" placeholder="Password"><button>Sign in</button></form>
        """

    static func settle(_ isThere: () -> Bool) async {
        for _ in 0..<1_000 where !isThere() { try? await Task.sleep(for: .milliseconds(10)) }
        XCTAssertTrue(isThere(), "the shot's state did not come")
    }

    /// Lays the page's picture into its web view, at the size the panel gives it.
    @discardableResult
    static func drawn(_ view: AnyView, _ page: WKWebView, in shot: NSSize = drawer) async throws -> CGSize {
        let size = try await webFrame(in: view, of: page, size: shot).size
        page.frame = NSRect(origin: .zero, size: size)
        let host = NSHostingView(rootView: PictureView(picture: try await PagePicture(of: page)))
        host.frame = page.bounds
        host.autoresizingMask = [.width, .height]
        page.addSubview(host)
        return size
    }

    /// Where the web view lies in `view` at the shot's `size`, from the top left.
    private static func webFrame(
        in view: AnyView, of target: WKWebView? = nil, size: NSSize = drawer
    ) async throws -> CGRect {
        let host = NSHostingView(rootView: view.frame(width: size.width, height: size.height))
        host.frame = NSRect(origin: .zero, size: size)
        let window = NSWindow(contentRect: host.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer {
            window.contentView = nil
            window.close()
        }
        host.layoutSubtreeIfNeeded()
        try await Task.sleep(for: .milliseconds(100))
        func web(in view: NSView) -> NSView? {
            if let page = view as? WKWebView, target == nil || page === target { return page }
            return view.subviews.lazy.compactMap(web).first
        }
        let page = try XCTUnwrap(web(in: host), "no page in the panel")
        return page.convert(page.bounds, to: host)
    }
}

/// What a page looks like, light and dark.
@MainActor
private struct PagePicture {
    let light: NSImage
    let dark: NSImage

    init(of page: WKWebView) async throws {
        light = try await Self.take(page, .aqua)
        dark = try await Self.take(page, .darkAqua)
        page.appearance = nil
    }

    private static func take(_ page: WKWebView, _ name: NSAppearance.Name) async throws -> NSImage {
        page.appearance = NSAppearance(named: name)
        try await Task.sleep(for: .milliseconds(200))
        return try await page.takeSnapshot(configuration: nil)
    }
}

private struct PictureView: View {
    let picture: PagePicture
    @Environment(\.colorScheme) private var scheme

    var body: some View {
        Image(nsImage: scheme == .dark ? picture.dark : picture.light).resizable()
    }
}

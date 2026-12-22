import SwiftUI
import ViewInspector
import WebKit
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The agent browser beside a workbench session (#3215, spec §13): the drawer's tabs
/// Browser | Asks, and what the panel covers.
@MainActor
final class BrowserDrawerTests: XCTestCase {
    private var made: [BoundaryFixture] = []

    override func tearDown() async throws {
        made.forEach { $0.end() }
        made = []
    }

    private func fixture(kind: String = "claude") async throws -> (browser: BoundaryFixture, vm: WorkbenchesViewModel) {
        let browser = try await BoundaryFixture()
        made.append(browser)
        return (browser, try await browser.workbenches(kind: kind))
    }

    private func ask(_ browser: BoundaryFixture) throws -> Int64 {
        try browser.space.pool.write {
            try TestDatabase.insertOwnerAsk($0, projectID: browser.space.workbench, sessionID: browser.space.session)
        }
    }

    private func tabs(_ vm: WorkbenchesViewModel, _ panel: BrowserPanelModel, hasAsk: Bool) -> BrowserDrawerTabs<Text> {
        BrowserDrawerTabs(vm: vm, browser: panel, hasAsk: hasAsk) { Text("the ask") }
    }

    /// A shell session has no agent and so no panel.
    func testOnlyAgentSessionsHaveAPanel() async throws {
        let (browser, vm) = try await fixture()
        XCTAssertNotNil(vm.browserPanel(browser.space.session, projectID: browser.space.workbench))
        XCTAssertNil(vm.browserPanel(browser.space.session + 1, projectID: browser.space.workbench))
        let (shell, shells) = try await fixture(kind: "shell")
        XCTAssertNil(shells.browserPanel(shell.space.session, projectID: shell.space.workbench))
    }

    func testTabsShowOnePaneAndTheWaitingAsk() async throws {
        let (browser, vm) = try await fixture()
        let project = browser.space.workbench
        let panel = try XCTUnwrap(vm.browserPanel(browser.space.session, projectID: project))
        panel.open()
        let alone = tabs(vm, panel, hasAsk: false)
        XCTAssertNoThrow(try alone.inspect().find(BrowserPanelView<OwnerAskDrawerExpandButton>.self))
        XCTAssertThrowsError(try alone.inspect().find(text: "the ask"))
        XCTAssertThrowsError(try alone.inspect().find(ViewType.Shape.self) { try $0.accessibilityLabel().string() == "An ask waits for you" })

        alone.show(.asks)
        XCTAssertFalse(panel.isInFront)
        XCTAssertTrue(panel.isOpen)
        XCTAssertNoThrow(try alone.inspect().find(text: "No asks"))

        let id = try ask(browser)
        await vm.asks.load(projectID: project)
        panel.bringToFront()
        XCTAssertNoThrow(
            try alone.inspect().find(ViewType.Shape.self) { try $0.accessibilityLabel().string() == "An ask waits for you" },
            "an ask waits behind the browser"
        )
        // The tab opens the ask that waits.
        alone.show(.asks)
        XCTAssertEqual(vm.asks.drawerAsk(projectID: project)?.id, id)
        let both = tabs(vm, panel, hasAsk: true)
        XCTAssertNoThrow(try both.inspect().find(text: "the ask"))
        XCTAssertThrowsError(try both.inspect().find(BrowserPanelView<OwnerAskDrawerExpandButton>.self))
        both.show(.browser)
        XCTAssertTrue(panel.isInFront)
    }

    /// An expanded panel covers the terminal: no keys go there. Closed, or beside it, it does not.
    func testExpandedPanelObscuresItsTerminal() async throws {
        let (browser, vm) = try await fixture()
        let (session, project) = (browser.space.session, browser.space.workbench)
        let panel = try XCTUnwrap(vm.browserPanel(session, projectID: project))
        XCTAssertFalse(vm.isObscured(sessionID: session, projectID: project))
        panel.open()
        XCTAssertFalse(vm.isObscured(sessionID: session, projectID: project))
        OwnerAskDrawerExpansion(asks: vm.asks, browser: panel, hasAsk: false).toggle()
        XCTAssertTrue(vm.isObscured(sessionID: session, projectID: project))
        panel.close()
        XCTAssertFalse(vm.isObscured(sessionID: session, projectID: project))
    }

    /// The drawer's host shows the panel without an ask and gives the place back.
    func testHostShowsThePanel() async throws {
        let (browser, vm) = try await fixture()
        let panel = try XCTUnwrap(vm.browserPanel(browser.space.session, projectID: browser.space.workbench))
        func isShown() -> Bool {
            let host = OwnerAskDrawerHost(vm: vm, ask: nil, browser: panel) { Text("the session") }
            return (try? host.inspect().find(ViewType.View<BrowserPanelView<OwnerAskDrawerExpandButton>>.self)) != nil
        }
        XCTAssertFalse(isShown())
        panel.open()
        XCTAssertTrue(isShown())
        panel.close()
        XCTAssertFalse(isShown())
    }

    // MARK: - The panel's own pieces

    func testStartPageEscapesTheSessionsName() {
        let html = BrowserStartPage.html(session: "<b>A & B</b>")
        XCTAssertTrue(html.contains("&lt;b&gt;A &amp; B&lt;/b&gt;"))
        XCTAssertFalse(html.contains("<b>A"))
        XCTAssertFalse(html.contains("{{session}}"))
        XCTAssertGreaterThan(html.count, 500, "the page of the resources, not the stand-in")
    }

    /// The panel's buttons in each state, over the real engine.
    func testPanelOffersWhatTheStateAllows() async throws {
        let (browser, vm) = try await fixture()
        let panel = try XCTUnwrap(vm.browserPanel(browser.space.session, projectID: browser.space.workbench))
        func panelView() -> BrowserPanelView<EmptyView> {
            BrowserPanelView(model: panel, title: "Invoices", onClose: {}, expand: { EmptyView() })
        }
        XCTAssertNoThrow(try panelView().inspect().find(SandboxedHTMLView.self), "the start page")
        try panelView().inspect().find(button: "Take over").tap()
        XCTAssertEqual(panel.status, .owner)
        XCTAssertNoThrow(try panelView().inspect().find(text: "✋ You are using the browser · the agent waits"))
        try panelView().inspect().find(button: "Give back to agent").tap()
        XCTAssertEqual(panel.status, .agent)
        XCTAssertNoThrow(try panelView().inspect().find(text: "● The agent is using the browser"))
        try panelView().inspect().find(button: "Stop").tap()
        await eventually("the browser stopped") { panel.browser == nil }
        XCTAssertThrowsError(try panelView().inspect().find(button: "Take over"))
    }

    /// A sign-in window stays in sight, with its Close, whatever the page under it
    /// shows: the start page included.
    func testPopupShowsOverTheStartPage() async throws {
        let (browser, vm) = try await fixture()
        let panel = try XCTUnwrap(vm.browserPanel(browser.space.session, projectID: browser.space.workbench))
        func panelView() -> BrowserPanelView<EmptyView> {
            BrowserPanelView(model: panel, title: "Invoices", onClose: {}, expand: { EmptyView() })
        }
        XCTAssertFalse(panel.hasPage)
        let popup = browser.instance.openPopup(WKWebViewConfiguration(), boundary: try browser.boundary)
        XCTAssertTrue(panel.popup === popup)
        XCTAssertNoThrow(try panelView().inspect().find(SandboxedHTMLView.self), "the start page")
        XCTAssertNoThrow(try panelView().inspect().find(BrowserPopupView.self), "the sign-in window")
        try panelView().inspect().find(BrowserPopupView.self).find(button: "Close").tap()
        XCTAssertTrue(popup.isClosed)
        XCTAssertNil(panel.popup)
        XCTAssertThrowsError(try panelView().inspect().find(BrowserPopupView.self))
    }
}

extension BoundaryFixture {
    /// The workbench page over this browser, whose session is an agent's of `kind`.
    func workbenches(kind: String = "claude") async throws -> WorkbenchesViewModel {
        try makeAgent(space.session, kind: kind)
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "BrowserDrawerTests-\(UUID().uuidString)"))
        let vm = WorkbenchesViewModel(dbPool: space.pool, cli: WorkbenchCLI(runner: FakeCLIRunner()), defaults: defaults)
        vm.browserPanels = BrowserPanelCenter(host: host)
        await vm.loadSessions(projectID: space.workbench)
        return vm
    }

    func makeAgent(_ session: Int64, kind: String = "claude") throws {
        let own = kind == "claude" ? "'\(UUID().uuidString)'" : "NULL"
        try space.execute("UPDATE terminal_sessions SET kind = '\(kind)', claude_session_id = \(own), title = 'Invoices' WHERE id = \(session)")
    }
}

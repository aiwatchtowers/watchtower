import AppKit
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// A connect run beside its browser (#3904; mockup
/// docs/design/mockups/connect-own-browser/panel.html, states 2–6): the
/// Connections tab and the onboarding step themselves, over the real session
/// and a real browser on the tests' proxy (`allowed.example.com`).
@MainActor
enum ConnectBrowserShotFixtures {
    private typealias Shots = AgentBrowserShotFixtures

    private struct Bench {
        let state: AppState
        let session: ConnectAssistantSession
        let run: Int64
        let page: BoundaryFixture
        let panel: BrowserPanelModel
    }

    private static let site = BoundaryFixture.allowed
    private static let size = NSSize(width: 1100, height: 560)
    private static var states: [AppState] = []
    private static var pages: [BoundaryFixture] = []

    static func cleanUp() {
        states.forEach { $0.connectAssistant.closeAll() }
        pages.forEach { $0.end() }
        (states, pages) = ([], [])
    }

    static var shots: [DesignShot] {
        [
            DesignShot(name: "connect-assistant-browser", prepare: { try await working(onboarding: false) }, size: size),
            DesignShot(name: "connect-assistant-browser-onboarding", prepare: { try await working(onboarding: true) },
                       size: size),
            DesignShot(name: "connect-assistant-browser-signin", prepare: { try await signin() }, size: size),
            DesignShot(name: "connect-assistant-browser-secret", prepare: { try await secret() }, size: size),
            DesignShot(name: "connect-assistant-browser-refused", prepare: { try await refused() }, size: size)
        ]
    }

    // MARK: - The states

    private static func working(onboarding: Bool) async throws -> AnyView {
        let bench = try await bench(saying: "I'm opening your Slack apps to create the Watchtower app.")
        try await open(bench, apps, at: "/apps")
        await Shots.settle { bench.panel.grantLine?.hasSuffix("Chrome") == true }
        guard onboarding else { return try await drawn(tab(bench), bench) }
        bench.state.onboarding.goTo(.connect)
        return try await drawn(AnyView(OnboardingV2View {}.detailBackground().environment(bench.state)), bench)
    }

    private static func signin() async throws -> AnyView {
        let bench = try await bench(saying: "Slack asks you to sign in. Sign in on the left, then press Done.")
        try await open(bench, form, at: "/signin")
        bench.page.proxy.serve(site + "/", .html(form))
        let answer = try await bench.page.command("login_open", ["host": site, "ref": "connect:\(bench.run)"])
        XCTAssertNil(answer.error)
        await Shots.settle { !bench.panel.isLoading }
        return try await drawn(tab(bench), bench)
    }

    private static func secret() async throws -> AnyView {
        let bench = try await bench(saying: "Copy the Client Secret from the page on the left and paste it here.")
        try await open(bench, credentials, at: "/apps/general")
        let args = Data(#"{"kind":"slack_client_secret","label":"Client Secret"}"#.utf8)
        // Held until the card goes, with the session.
        Task { _ = await bench.session.handle(ConnectWireRequest(id: 1, tool: "request_secret", args: args)) }
        await Shots.settle {
            bench.session.presentation.card != nil && bench.panel.isSealed && bench.panel.grantLine?.hasSuffix("Chrome") == true
        }
        return try await drawn(tab(bench), bench)
    }

    private static func refused() async throws -> AnyView {
        let bench = try await bench(saying: "1. Open https://\(site)/apps and sign in.")
        try await open(bench, notSecure, at: "/signin")
        let args = Data(#"{"host":"\#(site)","reason":"refused"}"#.utf8)
        _ = await bench.session.handle(ConnectWireRequest(id: 1, tool: "browser_give_up", args: args))
        await Shots.settle { bench.panel.isRetired }
        return try await drawn(tab(bench), bench)
    }

    // MARK: - A run

    private static func bench(saying text: String) async throws -> Bench {
        let state = AppState.isolated()
        states.append(state)
        state.sharedConfig = ConfigService(configPath: NSTemporaryDirectory() + "watchtower-shots-config.yaml")
        let providers = ProviderCatalogFixture.providers()
        state.connectProviders = { providers }
        state.connectReadyProviders = Set(providers.map(\.id))
        let ai = ScriptedAIService()
        let runs = FakeConnectBrowserRuns()
        runs.answerHosts(.success(ConnectStartInfo(hosts: [site], chrome: true)))
        let claude = ConnectHarness.fixture("claude")
        state.connectAssistant.center = ConnectAssistantCenter { service in
            ConnectAssistantSession(
                service: service, displayName: AppState.connectServiceName(service),
                harnesses: ConnectAssistantShotFixtures.harnesses, initial: claude,
                driver: ShotDriver(service: service), aiService: ai, browsers: runs, gate: EmbeddedStreamGate())
        }
        state.openConnectAssistant(service: "slack")
        let session = try XCTUnwrap(state.connectAssistantPanelSession)
        session.opened()
        await session.hostsAnswered()
        session.start()
        await session.prepared()
        await session.engine?.started()
        ai.emit(.text(text))
        let run = try XCTUnwrap(runs.registered.last)
        let page = try await BoundaryFixture(connect: run, placement: Shots.unseen())
        pages.append(page)
        try page.space.execute("UPDATE browser_grants SET cookie_source = 'chrome'")
        let host = page.host
        host.commands.signinAddress = { URL(string: "http://\($0)/") }
        runs.during = { event in
            switch event {
            case .retire(let run): host.retireConnectRun(run)
            case .end(let run): host.endConnectRun(run)
            case .seal(let run): host.sealConnectRun(run)
            case .unseal(let run): host.unsealConnectRun(run)
            case .hosts, .register, .grant: break
            }
        }
        state.connectAssistant.browserPanels = BrowserPanelCenter(host: host)
        return Bench(state: state, session: session, run: run, page: page, panel: try XCTUnwrap(state.connectBrowserPanel))
    }

    private static func open(_ bench: Bench, _ html: String, at path: String) async throws {
        try await bench.page.open(html: html, at: path)
        await Shots.settle { bench.panel.isOpen && bench.panel.hasPage && !bench.panel.isLoading }
    }

    private static func tab(_ bench: Bench) -> AnyView {
        AnyView(ConnectionsTabView().detailBackground().environment(bench.state))
    }

    private static func drawn(_ view: AnyView, _ bench: Bench) async throws -> AnyView {
        _ = try await Shots.drawn(view, bench.page.view, in: size)
        return view
    }

    // MARK: - Pages

    private static func html(_ body: String) -> String {
        """
        <!doctype html><title>Acme</title><meta name="viewport" content="width=device-width">
        <style>body{font:13px -apple-system;margin:20px 24px}h3{font-size:18px}form{max-width:280px;margin:40px auto}
        input,form button{display:block;width:100%;height:30px;margin:10px 0}.no{max-width:340px;margin:90px auto;text-align:center}</style>
        \(body)
        """
    }

    private static let apps = html("<h3>Your Apps</h3><button>Create New App</button><p>Acme notes</p><p>Acme reports</p>")
    private static let form = html(
        "<form><h3>Sign in to Acme</h3><input placeholder=Email><input type=password placeholder=Password><button>Sign in</button></form>")
    private static let credentials = html(
        "<h3>App Credentials</h3><p>Client ID</p><p>Client Secret &nbsp; <button>Show</button></p>")
    private static let notSecure = html(
        "<div class=no><h3>Couldn't sign you in</h3><p>This browser or app may not be secure.</p></div>")
}

/// A driver no turn asks for anything: the shots stand still.
@MainActor
private final class ShotDriver: ConnectServiceDriving {
    let service: String
    let secretKinds: Set<String> = ["slack_client_secret"]

    init(service: String) { self.service = service }

    func status() async -> ConnectStatus { ConnectStatus(service: service) }
    func start(options: [String: String]) async -> Result<String, ConnectDriverError> { .success("flow-1") }
    func wait(flowID: String) async -> ConnectWaitOutcome { .waiting }
    func cancel(flowID: String) async {}
    func submitSecret(kind: String, value: String) async -> Result<Data, ConnectDriverError> { .failure(.badArgs("no secret")) }
    func setFields(_ fields: [String: String]) async -> Result<Void, ConnectDriverError> { .success(()) }
    func choose(kind: String, select: [String]?) async -> Result<[ConnectChoice], ConnectDriverError> { .success([]) }
    func confirmNeeded(tool: String, options: [String: String]) -> ConnectAssistantConfirm? { nil }
    func policyAllows() -> Bool { true }
}
